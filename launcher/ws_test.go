package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	fishcrypto "fishcome/internal/crypto"
	"fishcome/internal/mesh"
	"fishcome/internal/profile"
	"fishcome/internal/sim"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func wsTestLauncher(t *testing.T) (*launcher, *httptest.Server) {
	t.Helper()
	app := &launcher{cfg: config{port: 39241, dataDir: t.TempDir()}, token: "test-token", ctx: t.Context(), urls: []string{"http://127.0.0.1:39241"}}
	server := httptest.NewUnstartedServer(app)
	app.cfg.port = server.Listener.Addr().(*net.TCPAddr).Port
	server.Start()
	t.Cleanup(func() { server.Close(); app.Close() })
	return app, server
}

func TestWSRejectsUntrustedOrigins(t *testing.T) {
	app := &launcher{cfg: config{port: 39241}}
	for _, c := range []struct{ host, origin, remote string }{
		{"localhost:39241", "", "127.0.0.1:1234"},
		{"localhost:39241", "http://example.invalid", "127.0.0.1:1234"},
		{"localhost:39241", "http://localhost:39241/", "127.0.0.1:1234"},
		{"example.invalid:39241", "http://localhost:39241", "127.0.0.1:1234"},
		{"localhost:39241", "http://localhost:39241", "192.168.1.2:1234"},
	} {
		r := httptest.NewRequest("GET", "http://"+c.host+"/ws", nil)
		r.RemoteAddr = c.remote
		r.Header.Set("Origin", c.origin)
		w := httptest.NewRecorder()
		app.ServeHTTP(w, r)
		if w.Code != 403 {
			t.Errorf("%+v: got %d, want 403", c, w.Code)
		}
	}
}

func TestWSInvalidProfile(t *testing.T) {
	app := &launcher{cfg: config{port: 39241}}
	r := httptest.NewRequest("GET", "http://localhost:39241/ws?profile=../bad", nil)
	r.RemoteAddr = "127.0.0.1:1234"
	r.Header.Set("Origin", "HTTP://LOCALHOST:39241")
	w := httptest.NewRecorder()
	app.ServeHTTP(w, r)
	if w.Code != 400 {
		t.Fatalf("got %d, want 400", w.Code)
	}
}

func TestWSHelloPingAndConnections(t *testing.T) {
	app, srv := wsTestLauncher(t)
	_ = app
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	dial := func() *websocket.Conn {
		c, _, err := websocket.Dial(ctx, "ws"+srv.URL[4:]+"/ws?profile=test", &websocket.DialOptions{HTTPHeader: http.Header{"Origin": []string{srv.URL}}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.CloseNow() })
		return c
	}
	read := func(c *websocket.Conn) map[string]any {
		t.Helper()
		var msg map[string]any
		if err := wsjson.Read(ctx, c, &msg); err != nil {
			t.Fatal(err)
		}
		return msg
	}
	a := dial()
	if msg := read(a); msg["kind"] != "hello" || msg["profileId"] != "test" || msg["online"] != true || msg["activeConnections"] != float64(1) {
		t.Fatal(msg)
	}
	b := dial()
	if msg := read(b); msg["activeConnections"] != float64(2) {
		t.Fatal(msg)
	}
	if err := wsjson.Write(ctx, a, map[string]string{"kind": "ping"}); err != nil {
		t.Fatal(err)
	}
	if msg := read(a); msg["kind"] != "pong" || msg["onlineSeconds"] == nil || msg["lastOnlineAt"] == nil || msg["expired"] == nil {
		t.Fatal(msg)
	}
}

func TestLauncherMeshUpgradeCoexists(t *testing.T) {
	app := &launcher{cfg: config{port: 39241, dataDir: t.TempDir()}, rules: []byte("{}"), ctx: t.Context()}
	defer app.Close()
	accepted := make(chan *mesh.Conn, 1)
	srv := httptest.NewUnstartedServer(mesh.Transport{OnConnect: func(c *mesh.Conn) { accepted <- c }}.Handler(app))
	app.cfg.port = srv.Listener.Addr().(*net.TCPAddr).Port
	srv.Start()
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	c, err := mesh.DialUpgrade(ctx, srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	peer := <-accepted
	defer peer.Close()
	if !c.TrySend(mesh.Frame{Kind: mesh.KindHello, Payload: []byte("hello")}) {
		t.Fatal("send failed")
	}
	got, err := peer.Read()
	if err != nil || string(got.Payload) != "hello" {
		t.Fatalf("%+v %v", got, err)
	}
	tab, _, err := websocket.Dial(ctx, "ws"+srv.URL[4:]+"/ws", &websocket.DialOptions{HTTPHeader: http.Header{"Origin": []string{srv.URL}}})
	if err != nil {
		t.Fatal(err)
	}
	defer tab.CloseNow()
	var hello map[string]any
	if err := wsjson.Read(ctx, tab, &hello); err != nil || hello["kind"] != "hello" {
		t.Fatalf("websocket hello: %v %v", hello, err)
	}
	res, err := http.Get(srv.URL + "/status")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatal(strconv.Itoa(res.StatusCode))
	}
}

func TestWSGraceAndFreeze(t *testing.T) {
	app, srv := wsTestLauncher(t)
	var elapsed atomic.Int64
	start := time.Unix(1700000000, 0)
	app.leaseClock = func() (time.Time, time.Duration) { d := time.Duration(elapsed.Load()); return start.Add(d), d }
	app.leaseTickInterval = time.Millisecond
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, "ws"+srv.URL[4:]+"/ws", &websocket.DialOptions{HTTPHeader: http.Header{"Origin": []string{srv.URL}}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	var hello map[string]any
	if err := wsjson.Read(ctx, c, &hello); err != nil {
		t.Fatal(err)
	}
	elapsed.Store(int64(2 * time.Second))
	app.beginUpdateLeaseGrace(20 * time.Second)
	if err := c.Close(websocket.StatusNormalClosure, ""); err != nil {
		t.Fatal(err)
	}
	p, err := app.openNativeProfile("default")
	if err != nil {
		t.Fatal(err)
	}
	wait := func(check func() bool) {
		t.Helper()
		until := time.Now().Add(time.Second)
		for !check() {
			if time.Now().After(until) {
				t.Fatal("condition not met")
			}
			time.Sleep(time.Millisecond)
		}
	}
	wait(func() bool { p.mu.Lock(); defer p.mu.Unlock(); return p.lease.ActiveConnections == 0 })
	elapsed.Store(int64(8 * time.Second))
	time.Sleep(20 * time.Millisecond)
	path := filepath.Join(p.profile.Dir, "lease.json")
	state := readHandoffLease(t, path)
	if state.HandoffGraceUntil != start.Add(22*time.Second).UnixMilli() {
		t.Fatalf("handoff expired prematurely: %+v", state)
	}
	elapsed.Store(int64(22 * time.Second))
	wait(func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return readHandoffLease(t, path).HandoffGraceUntil == 0
	})
	elapsed.Store(int64(40 * time.Second))
	time.Sleep(20 * time.Millisecond)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.lease.OnlineSeconds != 22 || p.lease.LastOnlineAt != start.Add(22*time.Second).UnixMilli() {
		t.Fatalf("lease: %+v", p.lease)
	}
}

func readHandoffLease(t *testing.T, path string) (state struct {
	LastOnlineAt      int64   `json:"lastOnlineAt"`
	OnlineSeconds     float64 `json:"onlineSeconds"`
	HandoffGraceUntil int64   `json:"handoffGraceUntil"`
}) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	return
}

func TestWSHandoffGraceAcrossRestart(t *testing.T) {
	for _, mode := range []string{"reconnect", "expire", "expire-from-grace", "late-restart"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			start := time.Unix(1700000000, 0)
			var elapsed atomic.Int64
			setTime := func(d time.Duration) { elapsed.Store(int64(d)) }
			startApp := func() (*launcher, *httptest.Server) {
				t.Helper()
				boot := time.Duration(elapsed.Load())
				app := &launcher{cfg: config{dataDir: dir}, ctx: t.Context(), leaseTickInterval: time.Millisecond,
					leaseClock: func() (time.Time, time.Duration) { d := time.Duration(elapsed.Load()); return start.Add(d), d - boot }}
				srv := httptest.NewUnstartedServer(app)
				app.cfg.port = srv.Listener.Addr().(*net.TCPAddr).Port
				srv.Start()
				t.Cleanup(func() { srv.Close(); app.Close() })
				return app, srv
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			dial := func(srv *httptest.Server) *websocket.Conn {
				t.Helper()
				c, _, err := websocket.Dial(ctx, "ws"+srv.URL[4:]+"/ws", &websocket.DialOptions{HTTPHeader: http.Header{"Origin": []string{srv.URL}}})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { c.CloseNow() })
				var hello map[string]any
				if err := wsjson.Read(ctx, c, &hello); err != nil || hello["activeConnections"] != float64(1) {
					t.Fatalf("hello: %v %v", hello, err)
				}
				return c
			}
			app1, srv1 := startApp()
			tab := dial(srv1)
			// An inactive profile must never be put into handoff grace.
			idle, err := app1.openNativeProfile("idle")
			if err != nil {
				t.Fatal(err)
			}
			if mode == "expire-from-grace" {
				setTime(time.Second)
				if err := tab.Close(websocket.StatusNormalClosure, ""); err != nil {
					t.Fatal(err)
				}
				p, err := app1.openNativeProfile("default")
				if err != nil {
					t.Fatal(err)
				}
				until := time.Now().Add(time.Second)
				for {
					p.mu.Lock()
					active := p.lease.ActiveConnections
					p.mu.Unlock()
					if active == 0 {
						break
					}
					if time.Now().After(until) {
						t.Fatal("tab did not disconnect")
					}
					time.Sleep(time.Millisecond)
				}
			}
			setTime(2 * time.Second)
			app1.beginUpdateLeaseGrace(20 * time.Second)
			if _, err := os.Stat(filepath.Join(idle.profile.Dir, "lease.json")); !os.IsNotExist(err) {
				t.Fatalf("idle profile entered handoff grace: %v", err)
			}
			path := filepath.Join(dir, "profiles", "default", "lease.json")
			wantUntil := start.Add(22 * time.Second).UnixMilli()
			if state := readHandoffLease(t, path); state.HandoffGraceUntil != wantUntil {
				t.Fatalf("handoff not persisted: %+v", state)
			}
			if err := app1.Close(); err != nil {
				t.Fatal(err)
			}
			tab.CloseNow()
			srv1.Close()
			if state := readHandoffLease(t, path); state.HandoffGraceUntil != wantUntil {
				t.Fatalf("shutdown lost handoff: %+v", state)
			}
			if mode == "late-restart" {
				setTime(23 * time.Second)
			} else {
				setTime(4 * time.Second)
			}
			app2, srv2 := startApp()
			p, err := app2.openNativeProfile("default")
			if err != nil {
				t.Fatal(err)
			}
			if mode == "late-restart" {
				state := readHandoffLease(t, path)
				if state.HandoffGraceUntil != 0 {
					t.Fatalf("expired handoff restored: %+v", state)
				}
				setTime(40 * time.Second)
				p.mu.Lock()
				p.lease.Tick(p.clock())
				if p.lease.OnlineSeconds != state.OnlineSeconds || p.lease.LastOnlineAt != state.LastOnlineAt {
					t.Errorf("idle restart accumulated time: %+v", p.lease)
				}
				p.mu.Unlock()
				return
			}
			setTime(12 * time.Second)
			p.mu.Lock()
			p.lease.Tick(p.clock())
			if p.lease.ActiveConnections != 0 || p.lease.LastOnlineAt != start.Add(12*time.Second).UnixMilli() {
				t.Errorf("grace not tracking: %+v", p.lease)
			}
			p.mu.Unlock()
			if state := readHandoffLease(t, path); state.HandoffGraceUntil != wantUntil {
				t.Fatalf("froze before deadline: %+v", state)
			}
			if mode == "reconnect" {
				c := dial(srv2)
				defer c.CloseNow()
				if state := readHandoffLease(t, path); state.HandoffGraceUntil != 0 {
					t.Fatalf("reconnect did not consume handoff: %+v", state)
				}
				setTime(23 * time.Second)
				if err := wsjson.Write(ctx, c, map[string]string{"kind": "ping"}); err != nil {
					t.Fatal(err)
				}
				var pong map[string]any
				if err := wsjson.Read(ctx, c, &pong); err != nil || pong["lastOnlineAt"] != float64(start.Add(23*time.Second).UnixMilli()) {
					t.Fatalf("pong: %v %v", pong, err)
				}
			} else {
				setTime(23 * time.Second)
				deadline := time.Now().Add(time.Second)
				for {
					p.mu.Lock()
					state := readHandoffLease(t, path)
					p.mu.Unlock()
					if state.HandoffGraceUntil == 0 {
						if state.LastOnlineAt != wantUntil {
							t.Fatalf("wrong freeze boundary: %+v", state)
						}
						break
					}
					if time.Now().After(deadline) {
						t.Fatal("handoff did not freeze")
					}
					time.Sleep(time.Millisecond)
				}
				setTime(40 * time.Second)
				p.mu.Lock()
				p.lease.Tick(p.clock())
				if p.lease.LastOnlineAt != wantUntil {
					t.Errorf("idle advanced past grace: %+v", p.lease)
				}
				p.mu.Unlock()
			}
		})
	}
}

func TestWSNormalGraceIdleAndRestart(t *testing.T) {
	app, srv := wsTestLauncher(t)
	var elapsed atomic.Int64
	start := time.Unix(1700000000, 0)
	app.leaseClock = func() (time.Time, time.Duration) { d := time.Duration(elapsed.Load()); return start.Add(d), d }
	app.leaseTickInterval = time.Millisecond
	p, err := app.openNativeProfile("default")
	if err != nil {
		t.Fatal(err)
	}
	elapsed.Store(int64(20 * time.Second))
	time.Sleep(10 * time.Millisecond)
	p.mu.Lock()
	if p.lease.OnlineSeconds != 0 || p.lease.LastOnlineAt != 0 {
		t.Errorf("idle lease: %+v", p.lease)
	}
	p.mu.Unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, "ws"+srv.URL[4:]+"/ws", &websocket.DialOptions{HTTPHeader: http.Header{"Origin": []string{"HTTP://LOCALHOST:" + strconv.Itoa(app.cfg.port)}}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	var hello map[string]any
	if err = wsjson.Read(ctx, c, &hello); err != nil {
		t.Fatal(err)
	}
	elapsed.Store(int64(22 * time.Second))
	if err = c.Close(websocket.StatusNormalClosure, ""); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for {
		p.mu.Lock()
		active := p.lease.ActiveConnections
		p.mu.Unlock()
		if active == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("tab did not disconnect")
		}
		time.Sleep(time.Millisecond)
	}
	elapsed.Store(int64(27 * time.Second))
	leasePath := filepath.Join(p.profile.Dir, "lease.json")
	for {
		if _, err = os.Stat(leasePath); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("lease did not persist")
		}
		time.Sleep(time.Millisecond)
	}
	elapsed.Store(int64(45 * time.Second))
	if err = app.Close(); err != nil {
		t.Fatal(err)
	}
	// The profile lock must have been released, and a new daemon must recover
	// the last online timestamp without accruing the intervening idle period.
	next := &launcher{cfg: app.cfg, ctx: t.Context(), leaseClock: app.leaseClock}
	defer next.Close()
	restarted, err := next.openNativeProfile("default")
	if err != nil {
		t.Fatal(err)
	}
	restarted.mu.Lock()
	defer restarted.mu.Unlock()
	if restarted.lease.OnlineSeconds != 7 || restarted.lease.LastOnlineAt != start.Add(27*time.Second).UnixMilli() {
		t.Fatalf("persisted lease: %+v", restarted.lease)
	}
}

func TestWSDataDirectoryForwardedDuringHandoff(t *testing.T) {
	cfg := config{port: 39241, dataDir: t.TempDir(), loopback: true, headless: true}
	u := &updater{app: &launcher{cfg: cfg}}
	for _, args := range [][]string{startupArgs(cfg), u.childCommand("fishcome.exe").Args} {
		found := false
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "--data-dir" && args[i+1] == cfg.dataDir {
				found = true
			}
		}
		if !found {
			t.Fatalf("missing data directory: %v", args)
		}
	}
}

func TestRuntimeTwoNodeTCPMeshSync(t *testing.T) {
	appA, a := wsTestLauncher(t)
	appB, b := wsTestLauncher(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	dial := func(s *httptest.Server) *websocket.Conn {
		t.Helper()
		c, _, err := websocket.Dial(ctx, "ws"+s.URL[4:]+"/ws", &websocket.DialOptions{HTTPHeader: http.Header{"Origin": []string{s.URL}}})
		if err != nil {
			t.Fatal(err)
		}
		c.SetReadLimit(32 << 20)
		t.Cleanup(func() { c.CloseNow() })
		var hello map[string]any
		if err = wsjson.Read(ctx, c, &hello); err != nil || hello["actor"] == nil {
			t.Fatalf("hello %v %v", hello, err)
		}
		return c
	}
	ca, cb := dial(a), dial(b)
	_ = ca
	if err := wsjson.Write(ctx, cb, map[string]string{"kind": "subscribe"}); err != nil {
		t.Fatal(err)
	}
	var state map[string]any
	if err := wsjson.Read(ctx, cb, &state); err != nil || state["kind"] != "state" {
		t.Fatalf("initial state: %v %v", state, err)
	}
	typ, raw, err := cb.Read(ctx)
	if err != nil || typ != websocket.MessageBinary || string(raw[:4]) != "FCP1" {
		t.Fatalf("initial pose %v %v", typ, err)
	}
	pa, _ := appA.openNativeProfile("default")
	pb, _ := appB.openNativeProfile("default")
	code, err := encodeInvite(a.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = pb.runtime.ConnectPeer(code); err != nil {
		t.Fatal(err)
	}
	op := &sim.Operation{Kind: "fish", X: 100, Y: 10, Cells: []sim.DrawingCell{{X: 0, Y: 0, Ch: "o", Color: "#ffffff"}, {X: 1, Y: 0, Ch: "-", Color: "#ffffff"}}, Cost: 2}
	for pa.runtime.PlacementCheck("fish", op.X, op.Y, op.Cells, "", 0) != "" {
		op.X++
	}
	if err = pa.runtime.SubmitOp(op); err != nil {
		t.Fatal(err)
	}
	if err = pa.runtime.SubmitChat("mesh hello", "test"); err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(time.Second)
	for {
		var world struct {
			Fishes map[string]*sim.FishState   `json:"fishes"`
			Chats  map[string]*sim.ChatMessage `json:"chats"`
		}
		if err = json.Unmarshal(pb.runtime.WorldJSON(), &world); err != nil {
			t.Fatal(err)
		}
		if world.Fishes[op.ID] != nil && len(world.Chats) > 0 {
			break
		}
		if time.Now().After(until) {
			t.Fatal("peer did not receive fish and chat")
		}
		time.Sleep(10 * time.Millisecond)
	}
	sawState, sawPose := false, false
	for !sawState || !sawPose {
		typ, raw, err = cb.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if typ == websocket.MessageBinary && string(raw[:4]) == "FCP1" {
			sawPose = true
		}
		if typ == websocket.MessageText && bytes.Contains(raw, []byte(op.ID)) && bytes.Contains(raw, []byte("mesh hello")) {
			sawState = true
		}
	}
	// A subsequent leader tick must be applied as a signed delta, not just
	// the initial join/command snapshot. Compare the same tick on both nodes.
	readWorld := func(r *profile.Runtime) (int64, map[string]*sim.FishState) {
		var row struct {
			Tick   int64                     `json:"tick"`
			Fishes map[string]*sim.FishState `json:"fishes"`
		}
		if err := json.Unmarshal(r.WorldJSON(), &row); err != nil {
			t.Fatal(err)
		}
		return row.Tick, row.Fishes
	}
	maxTick, _ := readWorld(pa.runtime)
	if tb0, _ := readWorld(pb.runtime); tb0 > maxTick {
		maxTick = tb0
	}
	seenA := map[int64]map[string]*sim.FishState{}
	seenB := map[int64]map[string]*sim.FishState{}
	until = time.Now().Add(8 * time.Second)
	for {
		ta, fa := readWorld(pa.runtime)
		tb, fb := readWorld(pb.runtime)
		if ta > maxTick {
			seenA[ta] = fa
		}
		if tb > maxTick {
			seenB[tb] = fb
		}
		if ta == tb && ta > maxTick && reflect.DeepEqual(fa, fb) {
			break
		}
		if tb > maxTick {
			if prevA, ok := seenA[tb]; ok && reflect.DeepEqual(prevA, fb) {
				break
			}
		}
		if ta > maxTick {
			if prevB, ok := seenB[ta]; ok && reflect.DeepEqual(fa, prevB) {
				break
			}
		}
		if time.Now().After(until) {
			t.Fatalf("steady leader delta not synchronized: A=%d B=%d max=%d equalFish=%v A(leader=%q isLeader=%v deg=%d seq=%d) B(leader=%q isLeader=%v deg=%d seq=%d)",
				ta, tb, maxTick, reflect.DeepEqual(fa, fb),
				pa.runtime.Node.Leader(), pa.runtime.Node.IsLeader(), pa.runtime.Node.Degree(), pa.runtime.Node.LastSequence(),
				pb.runtime.Node.Leader(), pb.runtime.Node.IsLeader(), pb.runtime.Node.Degree(), pb.runtime.Node.LastSequence())
		}
		time.Sleep(50 * time.Millisecond)
	}

}

func TestLocalWorldAuthCommandsAndQueries(t *testing.T) {
	_, srv := wsTestLauncher(t)
	request := func(method, path, body string, token bool) (int, []byte) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, srv.URL+"/local/world/"+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if token {
			req.Header.Set("X-Fishcome-Token", "test-token")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, raw
	}
	if code, _ := request("GET", "state", "", false); code != 403 {
		t.Fatalf("unauthorized query: %d", code)
	}
	code, raw := request("GET", "state", "", true)
	if code != 200 {
		t.Fatalf("%d: %s", code, raw)
	}
	var state struct {
		FishOrder []string `json:"fishOrder"`
		Wallet    int      `json:"wallet"`
	}
	if err := json.Unmarshal(raw, &state); err != nil || len(state.FishOrder) == 0 || state.Wallet != 20 {
		t.Fatalf("state: %v %v", state, err)
	}
	for _, path := range []string{"fish?id=" + state.FishOrder[0], "pedigree?id=" + state.FishOrder[0], "diagnostics", "snapshot", "peers", "backup"} {
		if code, raw = request("GET", path, "", true); code != 200 || !json.Valid(raw) {
			t.Fatalf("%s: %d %s", path, code, raw)
		}
	}
	for path, body := range map[string]string{"chat": `{"text":"hello","nick":"tester"}`, "nick": `{"nick":"tester"}`, "preview": `{"kind":"food","x":99,"y":0}`, "op": `{"kind":"food","x":99,"y":0,"ch":"a","color":"#ffffff","cost":1}`, "diagnostics/repair": `{}`} {
		if code, raw = request("POST", path, body, true); code != 200 {
			t.Fatalf("%s: %d %s", path, code, raw)
		}
	}
	code, raw = request("GET", "snapshot", "", true)
	if code != 200 || !bytes.Contains(raw, []byte("\"chars\"")) || !bytes.Contains(raw, []byte("hello")) {
		t.Fatalf("snapshot contract: %d", code)
	}
}

func TestLocalWorldArchiveAndView(t *testing.T) {
	app, srv := wsTestLauncher(t)
	p, err := app.openNativeProfile("default")
	if err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	err = p.ensureRuntime()
	p.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"version":1,"records":{}}`)
	id := fishcrypto.ArchiveHash(raw)
	var compressed bytes.Buffer
	z := gzip.NewWriter(&compressed)
	if _, err := z.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	if err := p.runtime.Profile.Store.PutArchiveRaw(id, compressed.Bytes(), len(raw)); err != nil {
		t.Fatal(err)
	}
	request := func(path string, status int) []byte {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), "GET", srv.URL+"/local/world/"+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Fishcome-Token", "test-token")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != status {
			t.Errorf("%s: got %d want %d: %s", path, res.StatusCode, status, body)
		}
		return body
	}
	request("archive", 400)
	request("archive?id=invalid", 400)
	request("archive?id="+strings.Repeat("0", 64), 404)
	var result struct {
		OK          bool
		ID, Encoded string
	}
	if err := json.Unmarshal(request("archive?id="+id, 200), &result); err != nil {
		t.Fatal(err)
	}
	if !result.OK || result.ID != id || result.Encoded != base64.StdEncoding.EncodeToString(compressed.Bytes()) {
		t.Errorf("unexpected archive result: %+v", result)
	}
	var state map[string]json.RawMessage
	if err := json.Unmarshal(request("state", 200), &state); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"roots", "ops", "breeding", "travel", "life", "origins", "archives", "archivedCatalog", "peers", "onlineSeconds", "lastOnlineAt"} {
		if _, ok := state[key]; !ok {
			t.Errorf("missing state field %s", key)
		}
	}
	var fishes []map[string]json.RawMessage
	if err := json.Unmarshal(state["fishes"], &fishes); err != nil || len(fishes) == 0 {
		t.Fatalf("fish state: %v", err)
	}
	for _, key := range []string{"created", "birth", "parents", "lastFed", "hungerAt", "posAt"} {
		if _, ok := fishes[0][key]; !ok {
			t.Errorf("missing fish field %s", key)
		}
	}
}

func TestLauncherMultiProfileAPIAndInboundMeshRouting(t *testing.T) {
	app, srv := wsTestLauncher(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Connect two distinct browser profiles to the same launcher via /ws?profile=...
	wsBase := "ws" + strings.TrimPrefix(srv.URL, "http")
	dial := func(profileID string) *websocket.Conn {
		t.Helper()
		c, _, err := websocket.Dial(ctx, wsBase+"/ws?profile="+profileID, &websocket.DialOptions{HTTPHeader: http.Header{"Origin": {srv.URL}}})
		if err != nil {
			t.Fatal(err)
		}
		var hello map[string]any
		if err := wsjson.Read(ctx, c, &hello); err != nil {
			t.Fatal(err)
		}
		return c
	}
	c1 := dial("default")
	defer c1.CloseNow()
	c2 := dial("p-second")
	defer c2.CloseNow()

	postWorld := func(profileID, action, body string) {
		t.Helper()
		path := "/local/world/" + action
		if profileID != "default" {
			path += "?profile=" + profileID
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Fishcome-Token", "test-token")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			raw, _ := io.ReadAll(resp.Body)
			t.Fatalf("%s: %d %s", path, resp.StatusCode, raw)
		}
	}
	postWorld("default", "nick", `{"nick":"一号身份"}`)
	postWorld("p-second", "nick", `{"nick":"二号身份"}`)

	// Query /local/profiles and verify both profiles are isolated, claimed, and report activeConnections=1.
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/local/profiles", nil)
	req.Header.Set("X-Fishcome-Token", "test-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("/local/profiles status: %d", resp.StatusCode)
	}
	var listed struct {
		OK       bool `json:"ok"`
		Profiles []struct {
			ProfileID         string `json:"profileId"`
			Actor             string `json:"actor"`
			Nick              string `json:"nick"`
			Claimed           bool   `json:"claimed"`
			ActiveConnections int    `json:"activeConnections"`
		} `json:"profiles"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&listed); err != nil || !listed.OK || len(listed.Profiles) != 2 {
		t.Fatalf("unexpected profiles list: %+v err=%v", listed, err)
	}
	byID := map[string]struct {
		Actor             string
		Nick              string
		Claimed           bool
		ActiveConnections int
	}{}
	for _, p := range listed.Profiles {
		byID[p.ProfileID] = struct {
			Actor             string
			Nick              string
			Claimed           bool
			ActiveConnections int
		}{p.Actor, p.Nick, p.Claimed, p.ActiveConnections}
	}
	if byID["default"].Actor == "" || byID["p-second"].Actor == "" || byID["default"].Actor == byID["p-second"].Actor {
		t.Fatalf("profiles must have distinct actors: %+v", byID)
	}
	if byID["default"].Nick != "一号身份" || byID["p-second"].Nick != "二号身份" || !byID["default"].Claimed || !byID["p-second"].Claimed || byID["default"].ActiveConnections != 1 || byID["p-second"].ActiveConnections != 1 {
		t.Fatalf("profile metadata mismatch: %+v", byID)
	}

	// Disconnect default and force it offline; inbound mesh without ?profile= must route to online p-second.
	c1.Close(websocket.StatusNormalClosure, "bye")
	app.nativeMu.Lock()
	p1 := app.nativeProfiles["default"]
	app.nativeMu.Unlock()
	p1.mu.Lock()
	p1.lease.ActiveConnections = 1
	p1.lease.GracePeriod = 0
	p1.lease.Disconnect()
	wall, mono := p1.clock()
	p1.lease.Tick(wall.Add(time.Second), mono+time.Second)
	p1.mu.Unlock()
	if got := app.pickMeshProfileID("", ""); got != "p-second" {
		t.Fatalf("pickMeshProfileID with default offline = %q, want p-second", got)
	}
	if got := app.pickMeshProfileID("default", ""); got != "default" {
		t.Fatalf("explicit pickMeshProfileID = %q, want default", got)
	}
	// Published invite without explicit actor must embed the online profile's actor.
	pub := app.publishedInvite()
	_, pubActor, err := sim.InviteDetails(pub)
	if err != nil || pubActor != byID["p-second"].Actor {
		t.Fatalf("publishedInvite actor = %q (err=%v), want %q", pubActor, err, byID["p-second"].Actor)
	}
}

func TestLauncherNonDefaultProfileMeshAndInviteRouting(t *testing.T) {
	_, srvA := wsTestLauncher(t)
	_, srvB := wsTestLauncher(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	dialProfile := func(srvURL, profileID string) (*websocket.Conn, string) {
		t.Helper()
		wsBase := "ws" + strings.TrimPrefix(srvURL, "http")
		c, _, err := websocket.Dial(ctx, wsBase+"/ws?profile="+profileID, &websocket.DialOptions{HTTPHeader: http.Header{"Origin": {srvURL}}})
		if err != nil {
			t.Fatal(err)
		}
		var hello map[string]any
		if err := wsjson.Read(ctx, c, &hello); err != nil {
			t.Fatal(err)
		}
		actor, _ := hello["actor"].(string)
		if actor == "" {
			t.Fatalf("missing actor in hello for %s", profileID)
		}
		return c, actor
	}
	postWorld := func(srvURL, profileID, action, body string) {
		t.Helper()
		path := "/local/world/" + action
		if profileID != "default" {
			path += "?profile=" + profileID
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, srvURL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Fishcome-Token", "test-token")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			raw, _ := io.ReadAll(resp.Body)
			t.Fatalf("%s %s: %d %s", srvURL, path, resp.StatusCode, raw)
		}
	}
	getState := func(srvURL, profileID string) (int, []string) {
		t.Helper()
		path := "/local/world/state"
		if profileID != "default" {
			path += "?profile=" + profileID
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srvURL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Fishcome-Token", "test-token")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			raw, _ := io.ReadAll(resp.Body)
			t.Fatalf("GET %s: %d %s", path, resp.StatusCode, raw)
		}
		var state struct {
			Roots map[string]int64            `json:"roots"`
			Chats map[string]*sim.ChatMessage `json:"chats"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&state); err != nil {
			t.Fatal(err)
		}
		chats := make([]string, 0, len(state.Chats))
		for _, m := range state.Chats {
			chats = append(chats, m.Body.Text)
		}
		return len(state.Roots), chats
	}
	waitUntil := func(check func() bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if check() {
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatal("timed out waiting for multi-profile mesh convergence")
	}

	cA1, actorA1 := dialProfile(srvA.URL, "default")
	defer cA1.CloseNow()
	cA2, actorA2 := dialProfile(srvA.URL, "p-second")
	defer cA2.CloseNow()
	cB1, _ := dialProfile(srvB.URL, "default")
	defer cB1.CloseNow()
	cB2, _ := dialProfile(srvB.URL, "p-b2")
	defer cB2.CloseNow()

	postWorld(srvA.URL, "default", "nick", `{"nick":"A默认"}`)
	postWorld(srvA.URL, "p-second", "nick", `{"nick":"A副号"}`)
	postWorld(srvB.URL, "default", "nick", `{"nick":"B默认"}`)
	postWorld(srvB.URL, "p-b2", "nick", `{"nick":"B副号"}`)

	invA1, err := encodeInvite(srvA.URL, actorA1)
	if err != nil {
		t.Fatal(err)
	}
	invA2, err := encodeInvite(srvA.URL, actorA2)
	if err != nil {
		t.Fatal(err)
	}

	// Non-default B/p-b2 connects outbound to A/p-second's actor-bound invite while A/default is also online.
	postWorld(srvB.URL, "p-b2", "connect", fmt.Sprintf(`{"invite":%q}`, invA2))
	postWorld(srvA.URL, "p-second", "chat", `{"text":"副号世界暗号"}`)

	waitUntil(func() bool {
		rA2, _ := getState(srvA.URL, "p-second")
		rB2, chatsB2 := getState(srvB.URL, "p-b2")
		return rA2 == 2 && rB2 == 2 && slices.Contains(chatsB2, "副号世界暗号")
	})

	// Default profiles on both launchers must stay completely isolated from the p-second/p-b2 merge.
	if rA1, chatsA1 := getState(srvA.URL, "default"); rA1 != 1 || len(chatsA1) != 0 {
		t.Fatalf("A/default leaked into p-second world: roots=%d chats=%v", rA1, chatsA1)
	}
	if rB1, chatsB1 := getState(srvB.URL, "default"); rB1 != 1 || len(chatsB1) != 0 {
		t.Fatalf("B/default leaked into p-b2 world: roots=%d chats=%v", rB1, chatsB1)
	}

	// Default B/default connects to A/default's invite and merges independently of p-second/p-b2.
	postWorld(srvB.URL, "default", "connect", fmt.Sprintf(`{"invite":%q}`, invA1))
	postWorld(srvA.URL, "default", "chat", `{"text":"主号世界暗号"}`)

	waitUntil(func() bool {
		rA1, _ := getState(srvA.URL, "default")
		rB1, chatsB1 := getState(srvB.URL, "default")
		return rA1 == 2 && rB1 == 2 && slices.Contains(chatsB1, "主号世界暗号")
	})
	if rA2, chatsA2 := getState(srvA.URL, "p-second"); rA2 != 2 || slices.Contains(chatsA2, "主号世界暗号") {
		t.Fatalf("A/p-second mixed with default world: roots=%d chats=%v", rA2, chatsA2)
	}
}

func TestLauncherDefaultOfflineAutoReconnectStaysIsolatedFromSecondary(t *testing.T) {
	appA, srvA := wsTestLauncher(t)
	bDataDir := t.TempDir()
	startLauncher := func(dataDir string) (*launcher, *httptest.Server) {
		t.Helper()
		app := &launcher{cfg: config{port: 39241, dataDir: dataDir}, token: "test-token", ctx: t.Context(), urls: []string{"http://127.0.0.1:39241"}}
		srv := httptest.NewUnstartedServer(app)
		app.cfg.port = srv.Listener.Addr().(*net.TCPAddr).Port
		srv.Start()
		t.Cleanup(func() {
			srv.Close()
			app.Close()
		})
		return app, srv
	}
	appB, srvB := startLauncher(bDataDir)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	dialProfile := func(srvURL, profileID string) (*websocket.Conn, string) {
		t.Helper()
		wsBase := "ws" + strings.TrimPrefix(srvURL, "http")
		c, _, err := websocket.Dial(ctx, wsBase+"/ws?profile="+profileID, &websocket.DialOptions{HTTPHeader: http.Header{"Origin": {srvURL}}})
		if err != nil {
			t.Fatal(err)
		}
		var hello map[string]any
		if err := wsjson.Read(ctx, c, &hello); err != nil {
			t.Fatal(err)
		}
		actor, _ := hello["actor"].(string)
		return c, actor
	}
	postWorld := func(srvURL, profileID, action, body string) {
		t.Helper()
		path := "/local/world/" + action
		if profileID != "default" {
			path += "?profile=" + profileID
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, srvURL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Fishcome-Token", "test-token")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			raw, _ := io.ReadAll(resp.Body)
			t.Fatalf("%s %s: %d %s", srvURL, path, resp.StatusCode, raw)
		}
	}
	getState := func(srvURL, profileID string) (int, []string) {
		t.Helper()
		path := "/local/world/state"
		if profileID != "default" {
			path += "?profile=" + profileID
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srvURL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Fishcome-Token", "test-token")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			raw, _ := io.ReadAll(resp.Body)
			t.Fatalf("GET %s: %d %s", path, resp.StatusCode, raw)
		}
		var state struct {
			Roots map[string]int64            `json:"roots"`
			Chats map[string]*sim.ChatMessage `json:"chats"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&state); err != nil {
			t.Fatal(err)
		}
		chats := make([]string, 0, len(state.Chats))
		for _, m := range state.Chats {
			chats = append(chats, m.Body.Text)
		}
		return len(state.Roots), chats
	}
	getKnown := func(srvURL, profileID string) []string {
		t.Helper()
		path := "/local/world/peers"
		if profileID != "default" {
			path += "?profile=" + profileID
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srvURL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Fishcome-Token", "test-token")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			raw, _ := io.ReadAll(resp.Body)
			t.Fatalf("GET %s: %d %s", path, resp.StatusCode, raw)
		}
		var peers struct {
			Known []string `json:"known"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&peers); err != nil {
			t.Fatal(err)
		}
		return peers.Known
	}
	waitUntil := func(check func() bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if check() {
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatal("timed out waiting for expected mesh state")
	}

	cA1, actorA1 := dialProfile(srvA.URL, "default")
	cA2, _ := dialProfile(srvA.URL, "p-second")
	defer cA2.CloseNow()
	cB2, actorB2 := dialProfile(srvB.URL, "p-b2")

	postWorld(srvA.URL, "default", "nick", `{"nick":"A默认"}`)
	postWorld(srvA.URL, "p-second", "nick", `{"nick":"A副号"}`)
	postWorld(srvB.URL, "p-b2", "nick", `{"nick":"B副号"}`)

	// A/default dials outbound to B/p-b2 so B learns A/default strictly via rememberNeighbors().
	invB2, err := encodeInvite(srvB.URL, actorB2)
	if err != nil {
		t.Fatal(err)
	}
	postWorld(srvA.URL, "default", "connect", fmt.Sprintf(`{"invite":%q}`, invB2))
	waitUntil(func() bool {
		rA1, _ := getState(srvA.URL, "default")
		rB2, _ := getState(srvB.URL, "p-b2")
		knownB2 := getKnown(srvB.URL, "p-b2")
		if rA1 != 2 || rB2 != 2 || len(knownB2) == 0 {
			return false
		}
		for _, inv := range knownB2 {
			if _, actor, err := sim.InviteDetails(inv); err == nil && actor == actorA1 {
				return true
			}
		}
		return false
	})

	// Take A/default offline while A/p-second remains online.
	cA1.Close(websocket.StatusNormalClosure, "offline")
	appA.nativeMu.Lock()
	pA1 := appA.nativeProfiles["default"]
	appA.nativeMu.Unlock()
	pA1.mu.Lock()
	pA1.lease.ActiveConnections = 1
	pA1.lease.GracePeriod = 0
	pA1.lease.Disconnect()
	wall, mono := pA1.clock()
	pA1.lease.Tick(wall.Add(time.Second), mono+time.Second)
	pA1.mu.Unlock()

	// Restart launcher B from disk; B/p-b2 auto-reconnects from known invites with zero manual connect.
	cB2.CloseNow()
	srvB.Close()
	appB.Close()

	appB2, srvB2 := startLauncher(bDataDir)
	cB2Restart, _ := dialProfile(srvB2.URL, "p-b2")
	defer cB2Restart.CloseNow()

	// Wait for B/p-b2 to auto-reconnect to A/default (even though A/default is offline) and deliver chat.
	waitUntil(func() bool {
		appB2.nativeMu.Lock()
		p := appB2.nativeProfiles["p-b2"]
		appB2.nativeMu.Unlock()
		if p == nil {
			return false
		}
		p.mu.Lock()
		rt := p.runtime
		p.mu.Unlock()
		return rt != nil && rt.Node != nil && rt.Node.Degree() > 0
	})
	postWorld(srvB2.URL, "p-b2", "chat", `{"text":"主号离线后自动重连消息"}`)
	waitUntil(func() bool {
		rA1, chatsA1 := getState(srvA.URL, "default")
		return rA1 == 2 && slices.Contains(chatsA1, "主号离线后自动重连消息")
	})

	// A/p-second (online on the same launcher) must remain strictly isolated.
	if rA2, chatsA2 := getState(srvA.URL, "p-second"); rA2 != 1 || len(chatsA2) != 0 {
		t.Fatalf("B/p-b2 auto-reconnect leaked into online A/p-second: roots=%d chats=%v", rA2, chatsA2)
	}
}

func TestSuspendAndResumeNativeProfilesReleasesLock(t *testing.T) {
	app, _ := wsTestLauncher(t)
	p, err := app.openNativeProfile("p-handoff")
	if err != nil {
		t.Fatal(err)
	}
	dir := p.profile.Dir
	other := profile.NewManager(filepath.Dir(filepath.Dir(dir)))
	if _, err := other.OpenProfile("p-handoff"); !errors.Is(err, profile.ErrProfileLocked) {
		t.Fatalf("expected ErrProfileLocked while open, got %v", err)
	}
	if err := app.suspendNativeProfiles(); err != nil {
		t.Fatalf("suspendNativeProfiles failed: %v", err)
	}
	if _, err := app.openNativeProfile("p-handoff"); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("expected os.ErrClosed while suspended, got %v", err)
	}
	child, err := other.OpenProfile("p-handoff")
	if err != nil {
		t.Fatalf("child launcher could not open profile after suspend: %v", err)
	}
	if err := child.Close(); err != nil {
		t.Fatal(err)
	}
	app.resumeNativeProfiles()
	reopened, err := app.openNativeProfile("p-handoff")
	if err != nil {
		t.Fatalf("could not reopen profile after resume: %v", err)
	}
	if reopened.profile.Dir != dir {
		t.Fatalf("reopened dir = %q, want %q", reopened.profile.Dir, dir)
	}
}
