package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"fishcome/internal/profile"
	"fishcome/internal/store"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

var nativeProfileID = regexp.MustCompile("^[a-zA-Z0-9_-]{1,64}$")

func profileIDOrDefault(id string) string {
	if id == "" {
		return "default"
	}
	return id
}

type nativeProfile struct {
	mu                sync.Mutex
	profile           *profile.Profile
	runtime           *profile.Runtime
	app               *launcher
	lease             *profile.OnlineLease
	clock             profile.Clock
	ctx               context.Context
	cancel            context.CancelFunc
	done              chan struct{}
	closed            bool
	handoffGraceUntil int64
	migration         migrationMarker
	pendingMigration  store.Snapshot
}

type leaseState struct {
	LastOnlineAt      int64   `json:"lastOnlineAt"`
	OnlineSeconds     float64 `json:"onlineSeconds"`
	HandoffGraceUntil int64   `json:"handoffGraceUntil,omitempty"`
}

func (p *nativeProfile) persistLease() {
	state := leaseState{LastOnlineAt: p.lease.LastOnlineAt, OnlineSeconds: p.lease.OnlineSeconds, HandoffGraceUntil: p.handoffGraceUntil}
	raw, _ := json.Marshal(state)
	if err := writeNativeAtomic(filepath.Join(p.profile.Dir, "lease.json"), raw); err != nil {
		log.Print(err)
	}
}

const ordinaryLeaseGrace = 5 * time.Second

// The public lease API starts grace when the last connection disconnects.
// Recreate that transition without leaving a phantom active browser tab.
func (p *nativeProfile) startDisconnectedGrace(grace time.Duration) {
	p.lease.Connect()
	p.lease.BeginUpdateHandoff(grace)
	p.lease.Disconnect()
}

func (p *nativeProfile) tick() {
	wall, mono := p.clock()
	p.lease.Tick(wall, mono)
	if p.runtime != nil {
		expired := p.lease.Expired && p.lease.ActiveConnections > 0
		active := p.lease.Active() || expired
		if p.app.update != nil && !p.app.update.available() {
			active = false
		}
		if err := p.runtime.Advance(wall, active, p.lease.OnlineSeconds); err != nil {
			log.Print(err)
		} else if active && expired {
			p.lease.ResetDeadline(wall, mono)
		}
	}
	if p.handoffGraceUntil != 0 && wall.UnixMilli() >= p.handoffGraceUntil && p.lease.ActiveConnections > 0 {
		p.handoffGraceUntil = 0
		p.lease.GracePeriod = ordinaryLeaseGrace
		p.persistLease()
	}
}

func (p *nativeProfile) disconnect() {
	p.tick()
	if p.lease.ActiveConnections == 1 && p.handoffGraceUntil != 0 {
		wall, _ := p.clock()
		remaining := time.UnixMilli(p.handoffGraceUntil).Sub(wall)
		if remaining > 0 {
			p.lease.GracePeriod = remaining
		}
	}
	p.lease.Disconnect()
}

func (app *launcher) openNativeProfile(id string) (*nativeProfile, error) {
	deadline := time.Now().Add(1500 * time.Millisecond)
	var opened *profile.Profile
	for {
		app.nativeMu.Lock()
		if app.nativeClosed || app.nativeSuspended {
			app.nativeMu.Unlock()
			return nil, os.ErrClosed
		}
		if p := app.nativeProfiles[id]; p != nil {
			app.nativeMu.Unlock()
			return p, nil
		}
		if app.nativeManager == nil {
			root, err := profile.ResolveDataRoot(app.cfg.dataDir, app.cfg.port)
			if err != nil {
				app.nativeMu.Unlock()
				return nil, err
			}
			app.nativeManager = profile.NewManager(root)
		}
		if app.nativeProfiles == nil {
			app.nativeProfiles = make(map[string]*nativeProfile)
		}
		var err error
		opened, err = app.nativeManager.OpenProfile(id)
		if err == nil {
			break
		}
		app.nativeMu.Unlock()
		if errors.Is(err, profile.ErrProfileLocked) && time.Now().Before(deadline) {
			ctx := app.ctx
			if ctx == nil {
				ctx = context.Background()
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(50 * time.Millisecond):
				continue
			}
		}
		return nil, err
	}
	defer app.nativeMu.Unlock()
	ctx := app.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithCancel(ctx)
	clock := app.leaseClock
	if clock == nil {
		start := time.Now()
		clock = func() (time.Time, time.Duration) { now := time.Now(); return now, now.Sub(start) }
	}
	p := &nativeProfile{app: app, profile: opened, clock: clock, ctx: ctx, cancel: cancel, done: make(chan struct{})}
	p.lease = profile.NewOnlineLease(clock, func(int64) {
		p.handoffGraceUntil = 0
		p.persistLease()
	})
	raw, err := os.ReadFile(filepath.Join(opened.Dir, "lease.json"))
	if err == nil {
		var state leaseState
		if err = json.Unmarshal(raw, &state); err == nil {
			p.lease.LastOnlineAt = state.LastOnlineAt
			p.lease.OnlineSeconds = state.OnlineSeconds
			if state.HandoffGraceUntil != 0 {
				wall, _ := p.clock()
				remaining := time.UnixMilli(state.HandoffGraceUntil).Sub(wall)
				if state.LastOnlineAt > 0 && remaining > 0 && !profile.IsExpired(time.UnixMilli(state.LastOnlineAt), wall) {
					p.handoffGraceUntil = state.HandoffGraceUntil
					p.startDisconnectedGrace(remaining)
					// Recreating the transition must not manufacture online
					// time or overwrite the timestamp saved by the old daemon.
					p.lease.LastOnlineAt = state.LastOnlineAt
				} else {
					p.persistLease()
				}
			}
		}
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		cancel()
		opened.Close()
		return nil, err
	}
	interval := app.leaseTickInterval
	if interval <= 0 {
		interval = 100 * time.Millisecond
	}
	app.nativeProfiles[id] = p
	go p.tickLease(interval)
	return p, nil
}

func (p *nativeProfile) tickLease(interval time.Duration) {
	defer close(p.done)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-p.ctx.Done():
			return
		case <-ticker.C:
			p.mu.Lock()
			p.tick()
			p.mu.Unlock()
		}
	}
}

func (app *launcher) beginUpdateLeaseGrace(grace time.Duration) {
	app.nativeMu.Lock()
	defer app.nativeMu.Unlock()
	for _, p := range app.nativeProfiles {
		p.mu.Lock()
		p.lease.BeginUpdateHandoff(grace)
		// BeginUpdateHandoff leaves an idle, frozen lease unchanged.
		if grace > ordinaryLeaseGrace && !p.lease.Expired && p.lease.GracePeriod == grace {
			wall, _ := p.clock()
			p.handoffGraceUntil = wall.Add(grace).UnixMilli()
			if p.lease.ActiveConnections == 0 {
				// Align an already-disconnected lease with the new handoff
				// deadline, measured from the start of the handoff.
				p.startDisconnectedGrace(grace)
			}
			p.persistLease()
		}
		p.mu.Unlock()
	}
}

func (app *launcher) closeNativeProfilesLocked() error {
	var err error
	for _, p := range app.nativeProfiles {
		p.cancel()
		<-p.done
		p.mu.Lock()
		p.closed = true
		p.tick()
		if p.lease.LastOnlineAt > 0 {
			p.persistLease()
		}
		if p.runtime != nil {
			err = errors.Join(err, p.runtime.Close())
		}
		err = errors.Join(err, p.profile.Close())
		p.mu.Unlock()
	}
	app.nativeProfiles = nil
	return err
}

func (app *launcher) suspendNativeProfiles() error {
	app.nativeMu.Lock()
	defer app.nativeMu.Unlock()
	app.nativeSuspended = true
	if err := app.closeNativeProfilesLocked(); err != nil {
		log.Print(err)
		return err
	}
	return nil
}

func (app *launcher) resumeNativeProfiles() {
	app.nativeMu.Lock()
	defer app.nativeMu.Unlock()
	if !app.nativeClosed {
		app.nativeSuspended = false
	}
}

func (app *launcher) Close() error {
	app.closeListener()
	app.nativeMu.Lock()
	defer app.nativeMu.Unlock()
	app.nativeClosed = true
	app.nativeSuspended = true
	return app.closeNativeProfilesLocked()
}

func (app *launcher) serveWS(w http.ResponseWriter, r *http.Request) {
	port := strconv.Itoa(app.cfg.port)
	a, b := "127.0.0.1:"+port, "localhost:"+port
	origins := r.Header.Values("Origin")
	if !remoteIP(r).IsLoopback() || !(strings.EqualFold(r.Host, a) || strings.EqualFold(r.Host, b)) ||
		len(origins) != 1 || !(strings.EqualFold(origins[0], "http://"+a) || strings.EqualFold(origins[0], "http://"+b)) {
		failure(w, http.StatusForbidden, "local websocket origin required")
		return
	}
	id := profileIDOrDefault(r.URL.Query().Get("profile"))
	if !nativeProfileID.MatchString(id) {
		failure(w, http.StatusBadRequest, "invalid profile ID")
		return
	}
	p, err := app.openNativeProfile(id)
	if err != nil {
		failure(w, http.StatusInternalServerError, "cannot open profile")
		return
	}
	_ = p.profile.MarkClaimed()
	// The exact scheme, port, host and loopback checks above are stricter than
	// the library's hostname-only origin matching.
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(512 * 1024)
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	if err := p.ensureRuntime(); err != nil {
		p.mu.Unlock()
		log.Print(err)
		return
	}
	wasDisconnected := p.lease.ActiveConnections == 0
	p.lease.Connect()
	p.tick()
	if wasDisconnected && p.handoffGraceUntil != 0 {
		p.handoffGraceUntil = 0
		p.persistLease()
	}
	hello := map[string]any{"kind": "hello", "profileId": id, "online": true, "activeConnections": p.lease.ActiveConnections, "lastOnlineAt": p.lease.LastOnlineAt, "expired": p.lease.Expired}
	maps.Copy(hello, p.runtime.Hello())
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if !p.closed {
			p.disconnect()
		}
	}()
	if err := wsjson.Write(p.ctx, conn, hello); err != nil {
		return
	}
	ctx, cancel := context.WithCancel(p.ctx)
	defer cancel()
	var updates <-chan profile.RuntimeUpdate
	var unsubscribe func()
	defer func() {
		if unsubscribe != nil {
			unsubscribe()
		}
	}()
	messages := make(chan worldWSMessage, 1)
	go func() {
		defer close(messages)
		for {
			var msg worldWSMessage
			if err := wsjson.Read(ctx, conn, &msg); err != nil {
				return
			}
			select {
			case messages <- msg:
			case <-ctx.Done():
				return
			}
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case u, ok := <-updates:
			if !ok {
				return
			}
			writeCtx, stop := context.WithTimeout(ctx, 5*time.Second)
			var err error
			if len(u.State) > 0 {
				err = conn.Write(writeCtx, websocket.MessageText, u.State)
			}
			if err == nil {
				err = conn.Write(writeCtx, websocket.MessageBinary, u.Pose)
			}
			stop()
			if err != nil {
				return
			}
		case msg, ok := <-messages:
			if !ok {
				return
			}
			switch msg.Kind {
			case "subscribe":
				if unsubscribe == nil {
					updates, unsubscribe = p.runtime.Subscribe()
				}
			case "ping":
				p.mu.Lock()
				if p.closed {
					p.mu.Unlock()
					return
				}
				p.tick()
				pong := map[string]any{"kind": "pong", "onlineSeconds": p.lease.OnlineSeconds, "lastOnlineAt": p.lease.LastOnlineAt, "expired": p.lease.Expired}
				p.mu.Unlock()
				if err := wsjson.Write(ctx, conn, pong); err != nil {
					return
				}
			case "command":
				result, err := worldCommand(p.runtime, msg.Command, msg.Body)
				reply := map[string]any{"kind": "reply", "id": msg.ID, "ok": err == nil, "result": result}
				if err != nil {
					reply["error"] = err.Error()
				}
				if err := wsjson.Write(ctx, conn, reply); err != nil {
					return
				}
			}
		}
	}
}

type worldWSMessage struct {
	Kind    string          `json:"kind"`
	ID      json.RawMessage `json:"id"`
	Command string          `json:"command"`
	Body    json.RawMessage `json:"body"`
}

func (p *nativeProfile) ensureRuntime() error {
	if p.runtime != nil {
		return nil
	}
	if p.closed {
		return os.ErrClosed
	}
	if _, err := readMigrationMarker(p); err != nil {
		return err
	}
	now, _ := p.clock()
	r, err := profile.NewRuntime(p.profile, now)
	if err != nil {
		return err
	}
	r.OnlineLease = p.lease
	addresses := p.app.currentURLs()
	addr := "127.0.0.1:" + strconv.Itoa(p.app.cfg.port)
	if len(addresses) > 0 {
		if u, e := url.Parse(addresses[0]); e == nil && u.Host != "" && (p.app.cfg.port == 0 || u.Port() == strconv.Itoa(p.app.cfg.port)) {
			addr = u.Host
		}
	}
	addr += "?profile=" + p.profile.ID
	r.EnableMesh(addr)
	p.runtime = r
	return nil
}
