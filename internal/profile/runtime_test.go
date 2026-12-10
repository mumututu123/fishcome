package profile

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	fishcrypto "fishcome/internal/crypto"
	"fishcome/internal/mesh"
	"fishcome/internal/sim"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestRuntimeLifecycleAndPersistence(t *testing.T) {
	root := t.TempDir()
	manager := NewManager(root)
	now := time.UnixMilli(1796000000000)
	p, err := manager.OpenProfile("default")
	if err != nil {
		t.Fatal(err)
	}
	r, err := NewRuntime(p, now)
	if err != nil {
		t.Fatal(err)
	}
	if !r.World.RulesV2 || len(r.World.Fishes) == 0 {
		t.Fatal("fresh world missing genesis")
	}
	actor := r.Identity.Actor
	op := &sim.Operation{Kind: "food", X: 100, Y: 0, Ch: "a", Color: "#ffffff", Cost: 1}
	if err = r.SubmitOp(op); err != nil {
		t.Fatal(err)
	}
	if err = r.SubmitChat("hello", "fish"); err != nil {
		t.Fatal(err)
	}
	if err = r.Advance(now.Add(500*time.Millisecond), true, 0); err != nil {
		t.Fatal(err)
	}
	tick := r.World.Tick
	want := r.World.Wallet(actor)
	raw, err := json.Marshal(r.World)
	if err != nil {
		t.Fatal(err)
	}
	if err = r.Close(); err != nil {
		t.Fatal(err)
	}
	if err = p.Close(); err != nil {
		t.Fatal(err)
	}
	p, err = manager.OpenProfile("default")
	if err != nil {
		t.Fatal(err)
	}
	r, err = NewRuntime(p, time.UnixMilli(tick))
	if err != nil {
		t.Fatal(err)
	}
	if r.Identity.Actor != actor || r.World.Wallet(actor) != want || len(r.World.Chats) != 1 || r.World.Ops[op.ID] == nil {
		t.Fatal("lost identity, wallet, or command")
	}
	got, _ := json.Marshal(r.World)
	if string(raw) != string(got) {
		t.Fatal("world did not recover exactly")
	}
	if err = r.Close(); err != nil {
		t.Fatal(err)
	}
	if err = p.Close(); err != nil {
		t.Fatal(err)
	}
	p, err = manager.OpenProfile("default")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	r, err = NewRuntime(p, time.UnixMilli(tick).Add(OfflineLife))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if r.PriorCheckpoint == nil || len(r.Histories) == 0 || len(r.World.ChatSources) != 1 || len(r.World.Fishes) == 0 {
		t.Fatal("offline expiration did not archive prior world")
	}
	if _, err = LoadPriorWorld(p.Dir); err != nil {
		t.Fatal(err)
	}
}

func TestRuntimeEarnAndLiveExpiration(t *testing.T) {
	p, err := NewManager(t.TempDir()).OpenProfile("default")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	now := time.UnixMilli(1796000000000)
	r, err := NewRuntime(p, now)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	actor := r.Identity.Actor
	if err = r.Advance(now.Add(time.Hour), true, 3600); err != nil {
		t.Fatal(err)
	}
	if r.World.Wallet(actor) != 21 || r.Identity.Serial != 1 {
		t.Fatal("first hour did not earn")
	}
	if err = r.Advance(now.Add(time.Hour+time.Second), true, 3601); err != nil {
		t.Fatal(err)
	}
	if r.Identity.Serial != 1 {
		t.Fatal("duplicate hourly income")
	}
	oldRoot := r.World.ID
	if err = r.Advance(now.Add(time.Hour+time.Second+OfflineLife), true, 3601); err != nil {
		t.Fatal(err)
	}
	if r.World.ID == oldRoot || r.PriorCheckpoint == nil || r.Histories[oldRoot] == nil {
		t.Fatal("live daemon failed to settle expired world")
	}
}

func TestRuntimeWALReplayAndPriorRecovery(t *testing.T) {
	m := NewManager(t.TempDir())
	p, err := m.OpenProfile("default")
	if err != nil {
		t.Fatal(err)
	}
	now := time.UnixMilli(1796000000000)
	r, err := NewRuntime(p, now)
	if err != nil {
		t.Fatal(err)
	}
	draw := []sim.DrawingCell{{X: 0, Y: 0, Ch: "o", Color: "#ffffff"}, {X: 1, Y: 0, Ch: "-", Color: "#ffffff"}}
	for _, kind := range []string{"fish", "scene"} {
		op := &sim.Operation{Kind: kind, X: 100, Y: 10, Cells: draw, Cost: 2}
		for r.PlacementCheck(kind, op.X, op.Y, draw, "", 0) != "" {
			op.X++
		}
		if err = r.SubmitOp(op); err != nil {
			t.Fatal(err)
		}
	}
	if err = r.SubmitChat("prior message", "tester"); err != nil {
		t.Fatal(err)
	}
	if err = r.Advance(now.Add(500*time.Millisecond), true, 0.5); err != nil {
		t.Fatal(err)
	}
	want, err := json.Marshal(r.World)
	if err != nil {
		t.Fatal(err)
	}
	tick := r.World.Tick
	// Flush just the store, without Runtime.Close or snapshot compaction.
	if err = p.Close(); err != nil {
		t.Fatal(err)
	}
	p, err = m.OpenProfile("default")
	if err != nil {
		t.Fatal(err)
	}
	r, err = NewRuntime(p, time.UnixMilli(tick))
	if err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(r.World)
	if string(want) != string(got) || r.Identity.Remainder != 0.5 {
		t.Fatal("WAL replay lost world or online time")
	}
	if err = r.Close(); err != nil {
		t.Fatal(err)
	}
	if err = p.Close(); err != nil {
		t.Fatal(err)
	}
	p, err = m.OpenProfile("default")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	r, err = NewRuntime(p, time.UnixMilli(tick).Add(OfflineLife))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	prior := r.PriorCheckpoint
	if prior == nil {
		t.Fatal("missing prior")
	}
	if err = r.ApplyRemoteMerge(prior.World, prior.Archives); err != nil {
		t.Fatal(err)
	}
	if r.PriorCheckpoint != nil || len(r.World.Chats) != 1 || r.Histories[prior.World.ID].Status != "corrected" {
		t.Fatal("failed to restore prior branch")
	}
}

func TestRuntimeLoadsMigratedArchives(t *testing.T) {
	p, err := NewManager(t.TempDir()).OpenProfile("default")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	now := time.UnixMilli(1796000000000)
	r, err := NewRuntime(p, now)
	if err != nil {
		t.Fatal(err)
	}
	if err = r.SubmitChat("cold message", "tester"); err != nil {
		t.Fatal(err)
	}
	var chatID string
	var chat *sim.ChatMessage
	for id, c := range r.World.Chats {
		chatID, chat = id, c
	}
	// Construct the browser's actual archive wire record, then migrate an
	// otherwise complete checkpoint whose chat exists only in that chunk.
	raw, err := json.Marshal(map[string]any{"version": 1, "roots": r.World.Roots, "records": map[string]any{"chats": map[string]*sim.ChatMessage{chatID: chat}}})
	if err != nil {
		t.Fatal(err)
	}
	id := fishcrypto.ArchiveHash(raw)
	zipped, err := sim.EncodeMeshDeltaGzip(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err = p.Store.PutArchiveRaw(id, zipped, len(raw)); err != nil {
		t.Fatal(err)
	}
	delete(r.World.Chats, chatID)
	r.Archives.Chunks[id] = &sim.ArchiveManifest{ID: id, Version: 1, RawSize: len(raw)}
	if err = r.checkpoint(); err != nil {
		t.Fatal(err)
	}
	if err = p.Close(); err != nil {
		t.Fatal(err)
	}
	p, err = NewManager(filepath.Dir(filepath.Dir(p.Dir))).OpenProfile("default")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	r, err = NewRuntime(p, now.Add(OfflineLife))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if r.World.ChatSources[chatID] == nil {
		t.Fatal("expired archive chat was lost")
	}
}

func TestRuntimeDiagnosticsRepairsVerifiedOrigin(t *testing.T) {
	p, err := NewManager(t.TempDir()).OpenProfile("default")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	r, err := NewRuntime(p, time.UnixMilli(1796000000000))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var id, actor string
	for key, f := range r.World.Fishes {
		id, actor = key, f.Actor
		f.Actor = "invalid"
		break
	}
	if _, err = r.DiagnosticsRepair(); err != nil {
		t.Fatal(err)
	}
	if r.World.Fishes[id].Actor != actor {
		t.Fatal("verified origin not repaired")
	}
}

func TestRuntimeBackupReloadKeepsCurrentLeaseCounter(t *testing.T) {
	manager := NewManager(t.TempDir())
	pa, err := manager.OpenProfile("a")
	if err != nil {
		t.Fatal(err)
	}
	defer pa.Close()
	pb, err := manager.OpenProfile("b")
	if err != nil {
		t.Fatal(err)
	}
	defer pb.Close()
	now := time.UnixMilli(1796000000000)
	a, err := NewRuntime(pa, now)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := NewRuntime(pb, now)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if err = b.Advance(now.Add(time.Hour), true, 3600); err != nil {
		t.Fatal(err)
	}
	if err = a.SubmitChat("imported", "test"); err != nil {
		t.Fatal(err)
	}
	backup, err := a.ExportBackup()
	if err != nil {
		t.Fatal(err)
	}
	updates, unsubscribe := b.Subscribe()
	defer unsubscribe()
	<-updates
	if err = b.ImportBackup(backup); err != nil {
		t.Fatal(err)
	}
	if b.Identity.Actor != a.Identity.Actor || len(b.World.Chats) != 1 {
		t.Fatal("backup did not reload")
	}
	if err = b.Advance(now.Add(time.Hour+time.Second), true, 3601); err != nil {
		t.Fatal(err)
	}
	if b.Identity.Serial != 0 || b.World.Wallet(b.Identity.Actor) != 20 {
		t.Fatal("import replayed old lease income")
	}
	select {
	case u := <-updates:
		if len(u.State) == 0 {
			t.Fatal("reload did not publish state")
		}
	default:
		t.Fatal("reload did not notify subscriber")
	}
}

func TestRuntimePlacementDoesNotWaitForWAL(t *testing.T) {
	p, err := NewManager(t.TempDir()).OpenProfile("default")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	r, err := NewRuntime(p, time.UnixMilli(1796000000000))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	r.mu.Lock()
	result := make(chan string, 1)
	go func() { result <- r.PlacementCheck("food", 10, 0, nil, "", 0) }()
	select {
	case <-result:
		r.mu.Unlock()
	case <-time.After(100 * time.Millisecond):
		r.mu.Unlock()
		<-result
		t.Fatal("placement waited for serialized WAL work")
	}
}

func TestRuntimePriorMergeCrashRecovery(t *testing.T) {
	for _, block := range []bool{false, true} {
		t.Run(fmt.Sprint("blocked=", block), func(t *testing.T) {
			m := NewManager(t.TempDir())
			now := time.UnixMilli(1796000000000)
			p, err := m.OpenProfile("default")
			if err != nil {
				t.Fatal(err)
			}
			defer p.Close()
			r, err := NewRuntime(p, now)
			if err != nil {
				t.Fatal(err)
			}
			if err = r.SubmitChat("prior message", "tester"); err != nil {
				t.Fatal(err)
			}
			oldRoot := r.World.ID
			// Add a valid content-addressed archive directory to the prior branch.
			raw, err := json.Marshal(map[string]any{"version": 1, "roots": r.World.Roots, "records": map[string]any{}})
			if err != nil {
				t.Fatal(err)
			}
			id := fishcrypto.ArchiveHash(raw)
			zipped, err := sim.EncodeMeshDeltaGzip(raw)
			if err != nil {
				t.Fatal(err)
			}
			if err = p.Store.PutArchiveRaw(id, zipped, len(raw)); err != nil {
				t.Fatal(err)
			}
			if err = r.Advance(now.Add(OfflineLife), true, 0); err != nil {
				t.Fatal(err)
			}
			prior := r.PriorCheckpoint
			if prior == nil {
				t.Fatal("missing prior world")
			}
			archives := &sim.ArchiveState{Version: 1, Chunks: map[string]*sim.ArchiveManifest{id: {ID: id, Version: 1, RawSize: len(raw)}}}
			blocker := filepath.Join(p.Dir, "snapshot.bin.tmp")
			if block {
				if err = os.Mkdir(blocker, 0700); err != nil {
					t.Fatal(err)
				}
			}
			err = r.ApplyRemoteMerge(prior.World, archives)
			if block {
				if err == nil {
					t.Fatal("expected failed snapshot publication")
				}
				if _, e := LoadPriorWorld(p.Dir); e != nil {
					t.Fatalf("prior deleted before commit: %v", e)
				}
				if e := os.Remove(blocker); e != nil {
					t.Fatal(e)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			// Only close the store, not the runtime.
			tick := r.World.Tick
			if err = p.Close(); err != nil {
				t.Fatal(err)
			}
			p, err = m.OpenProfile("default")
			if err != nil {
				t.Fatal(err)
			}
			defer p.Close()
			r, err = NewRuntime(p, time.UnixMilli(tick))
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			if r.Archives.Chunks[id] == nil || r.Histories[oldRoot] == nil || r.Histories[oldRoot].Status != "corrected" {
				t.Fatalf("lost committed archive or corrected card: %v %v", r.Archives, r.Histories)
			}
			if r.PriorCheckpoint != nil {
				t.Fatal("corrected prior still pending after restart")
			}
			if _, e := LoadPriorWorld(p.Dir); !os.IsNotExist(e) {
				t.Fatalf("prior file not removed after snapshot recovery: %v", e)
			}
		})
	}
}

func TestRuntimeImportCrashAtomic(t *testing.T) {
	for _, phase := range []string{"before WAL", "after WAL"} {
		t.Run(phase, func(t *testing.T) {
			m := NewManager(t.TempDir())
			now := time.UnixMilli(1796000000000)
			source, err := m.OpenProfile("source")
			if err != nil {
				t.Fatal(err)
			}
			defer source.Close()
			a, err := NewRuntime(source, now)
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close()
			if err = a.SubmitChat("imported", "tester"); err != nil {
				t.Fatal(err)
			}
			archiveRaw, err := json.Marshal(map[string]any{"version": 1, "roots": a.World.Roots, "records": map[string]any{}})
			if err != nil {
				t.Fatal(err)
			}
			archiveID := fishcrypto.ArchiveHash(archiveRaw)
			compressed, err := sim.EncodeMeshDeltaGzip(archiveRaw)
			if err != nil {
				t.Fatal(err)
			}
			if err = source.Store.PutArchiveRaw(archiveID, compressed, len(archiveRaw)); err != nil {
				t.Fatal(err)
			}
			a.Archives.Chunks[archiveID] = &sim.ArchiveManifest{ID: archiveID, Version: 1, RawSize: len(archiveRaw)}
			a.Histories["imported-card"] = &sim.HistoryCard{ID: "imported-card", Status: "corrected", Archives: a.Archives}
			a.known = []string{"imported-invitation"}
			backup, err := a.ExportBackup()
			if err != nil {
				t.Fatal(err)
			}
			p, err := m.OpenProfile("default")
			if err != nil {
				t.Fatal(err)
			}
			defer p.Close()
			r, err := NewRuntime(p, now)
			if err != nil {
				t.Fatal(err)
			}
			oldActor, oldRoot := r.Identity.Actor, r.World.ID
			path := filepath.Join(p.Dir, "identity.json")
			oldIdentity, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if phase == "before WAL" {
				if err = p.Store.Close(); err != nil {
					t.Fatal(err)
				}
			} else {
				// Prevent atomic sidecar replacement, leaving the WAL writable.
				if err = os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err = os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			}
			if err = r.ImportBackup(backup); err == nil {
				t.Fatal("expected interrupted import")
			}
			if phase == "after WAL" {
				if err = r.SubmitChat("stale", "tester"); err == nil {
					t.Fatal("stale write after import commit")
				}
			}
			if phase == "after WAL" {
				if err = os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err = os.WriteFile(path, oldIdentity, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err = p.Close(); err != nil {
				t.Fatal(err)
			}
			p, err = m.OpenProfile("default")
			if err != nil {
				t.Fatal(err)
			}
			defer p.Close()
			r, err = NewRuntime(p, now)
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			if phase == "before WAL" {
				if r.Identity.Actor != oldActor || r.World.ID != oldRoot || len(r.World.Chats) != 0 || len(r.Histories) != 0 || len(r.Archives.Chunks) != 0 || len(r.known) != 0 {
					t.Fatal("uncommitted import replaced old state")
				}
			} else if r.Identity.Actor != a.Identity.Actor || r.World.ID != a.World.ID || len(r.World.Chats) != 1 || r.Archives.Chunks[archiveID] == nil || r.Histories["imported-card"] == nil || !slices.Equal(r.known, []string{"imported-invitation"}) {
				t.Fatal("durable import not recovered atomically")
			}
		})
	}
}

func TestRuntimeMeshOverflowRequestsFullResync(t *testing.T) {
	m := NewManager(t.TempDir())
	now := time.UnixMilli(1796000000000)
	aProfile, err := m.OpenProfile("leader")
	if err != nil {
		t.Fatal(err)
	}
	defer aProfile.Close()
	bProfile, err := m.OpenProfile("follower")
	if err != nil {
		t.Fatal(err)
	}
	defer bProfile.Close()
	leader, err := NewRuntime(aProfile, now)
	if err != nil {
		t.Fatal(err)
	}
	defer leader.Close()
	follower, err := NewRuntime(bProfile, now)
	if err != nil {
		t.Fatal(err)
	}
	defer follower.Close()
	leader.EnableMesh("")
	follower.EnableMesh("")
	leader.Node.SetOnline(true)
	x, y := net.Pipe()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	attached := make(chan error, 1)
	go func() { attached <- follower.AttachPeer(ctx, mesh.NewConn(y)) }()
	if err = leader.AttachPeer(ctx, mesh.NewConn(x)); err != nil {
		t.Fatal(err)
	}
	if err = <-attached; err != nil {
		t.Fatal(err)
	}
	wait := func(check func() bool) {
		t.Helper()
		until := time.Now().Add(4 * time.Second)
		for !check() {
			if time.Now().After(until) {
				t.Fatal("mesh did not converge")
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	wait(func() bool {
		return follower.Node.Leader() == leader.nodeID && bytes.Equal(leader.WorldJSON(), follower.WorldJSON())
	})
	// Fill the queue with own step messages, which the receiver ignores.
	// Only the final real leader step can change the follower's state.
	pubX, _ := base64.RawURLEncoding.DecodeString(follower.Identity.Pub.X)
	pubY, _ := base64.RawURLEncoding.DecodeString(follower.Identity.Pub.Y)
	own := append([]byte("FCS1"+follower.nodeID), pubX...)
	own = append(own, pubY...)
	own = append(own, make([]byte, 64)...)
	follower.mu.Lock()
	follower.meshInbox <- meshMessage{step: true, d: mesh.Delta{Payload: own}}
	waiting := time.Now().Add(time.Second)
	for len(follower.meshInbox) > 0 && time.Now().Before(waiting) {
		time.Sleep(time.Millisecond)
	}
	if len(follower.meshInbox) > 0 {
		follower.mu.Unlock()
		t.Fatal("consumer did not block on runtime lock")
	}
	for len(follower.meshInbox) < cap(follower.meshInbox) {
		follower.meshInbox <- meshMessage{step: true, d: mesh.Delta{Payload: own}}
	}
	if err = leader.Advance(now.Add(500*time.Millisecond), true, 0); err != nil {
		follower.mu.Unlock()
		t.Fatal(err)
	}
	until := time.Now().Add(time.Second)
	for follower.Node.LastSequence() != leader.Node.LastSequence() && time.Now().Before(until) {
		time.Sleep(time.Millisecond)
	}
	if follower.Node.LastSequence() != leader.Node.LastSequence() {
		follower.mu.Unlock()
		t.Fatal("step not confirmed by mesh")
	}
	// Delivery has advanced its sequence, but Runtime.mu prevents consumption.
	time.Sleep(20 * time.Millisecond)
	if len(follower.meshInbox) != cap(follower.meshInbox) {
		follower.mu.Unlock()
		t.Fatal("inbox did not remain saturated")
	}
	follower.meshResync.mu.Lock()
	pending := follower.meshResync.pending
	follower.meshResync.mu.Unlock()
	if !pending {
		follower.mu.Unlock()
		t.Fatal("confirmed delta overflow did not retain pending resync")
	}
	// An explicit mesh history gap from the active leader while the queue is
	// still full must also retain the wake; the authoritative snapshot must
	// reset that sequence.
	gapID, gapSeq := newID(), leader.Node.LastSequence()+mesh.HistorySize+1
	leaderGap, err := leader.signedStep(gapID, gapSeq, nil)
	if err == nil {
		err = leader.Node.BroadcastDelta(gapID, gapSeq, leaderGap)
	}
	if err != nil {
		follower.mu.Unlock()
		t.Fatal(err)
	}
	waiting = time.Now().Add(time.Second)
	for {
		pending, _, _ := follower.Node.NeedsResync()
		if pending {
			break
		}
		if time.Now().After(waiting) {
			follower.mu.Unlock()
			t.Fatal("mesh gap did not trigger OnResync")
		}
		time.Sleep(time.Millisecond)
	}
	follower.mu.Unlock()
	wait(func() bool {
		pending, _, _ := follower.Node.NeedsResync()
		return !pending && bytes.Equal(leader.WorldJSON(), follower.WorldJSON()) && follower.Node.LastSequence() == leader.Node.LastSequence()
	})
}

func TestRuntimeArchiveMergeCrashRecovery(t *testing.T) {
	m := NewManager(t.TempDir())
	now := time.UnixMilli(1796000000000)
	p, err := m.OpenProfile("default")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	r, err := NewRuntime(p, now)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{"version": 1, "roots": r.World.Roots, "records": map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	id := fishcrypto.ArchiveHash(raw)
	zipped, err := sim.EncodeMeshDeltaGzip(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err = p.Store.PutArchiveRaw(id, zipped, len(raw)); err != nil {
		t.Fatal(err)
	}
	archives := &sim.ArchiveState{Version: 1, Chunks: map[string]*sim.ArchiveManifest{id: {ID: id, Version: 1, RawSize: len(raw)}}}
	// A merge can add a manifest without any prior-world correction.
	otherRaw, err := json.Marshal(r.World)
	if err != nil {
		t.Fatal(err)
	}
	other, err := sim.DecodeWorld(otherRaw)
	if err != nil {
		t.Fatal(err)
	}
	if err = r.ApplyRemoteMerge(other, archives); err != nil {
		t.Fatal(err)
	}
	tick := r.World.Tick
	if err = p.Close(); err != nil {
		t.Fatal(err)
	}
	p, err = m.OpenProfile("default")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	r, err = NewRuntime(p, time.UnixMilli(tick))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if r.Archives.Chunks[id] == nil {
		t.Fatal("ordinary merge lost archive manifest after unclean shutdown")
	}
}

func TestRuntimeLeaderOverflowRecoversFollowerCommand(t *testing.T) {
	now := time.UnixMilli(1796000000000)
	var nodes []*Runtime
	for i := 0; i < 2; i++ {
		m := NewManager(t.TempDir())
		p, err := m.OpenProfile("default")
		if err != nil {
			t.Fatal(err)
		}
		defer p.Close()
		r, err := NewRuntime(p, now)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		nodes = append(nodes, r)
	}
	a, b := nodes[0], nodes[1]
	a.EnableMesh("")
	b.EnableMesh("")
	a.Node.SetOnline(true)
	c1, c2 := net.Pipe()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	attached := make(chan error, 1)
	go func() { attached <- b.AttachPeer(ctx, mesh.NewConn(c2)) }()
	if err := a.AttachPeer(ctx, mesh.NewConn(c1)); err != nil {
		t.Fatal(err)
	}
	if err := <-attached; err != nil {
		t.Fatal(err)
	}
	wait := func(fn func() bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if fn() {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("condition not met before timeout")
	}
	wait(func() bool {
		return a.Node.Degree() == 1 && b.Node.Degree() == 1 && a.Node.Leader() != "" && a.Node.Leader() == b.Node.Leader()
	})
	leader, follower := a, b
	if b.Node.IsLeader() {
		leader, follower = b, a
	}
	wait(func() bool {
		return bytes.Equal(leader.WorldJSON(), follower.WorldJSON())
	})
	pubX, _ := base64.RawURLEncoding.DecodeString(leader.Identity.Pub.X)
	pubY, _ := base64.RawURLEncoding.DecodeString(leader.Identity.Pub.Y)
	own := append([]byte("FCS1"+leader.nodeID), pubX...)
	own = append(own, pubY...)
	own = append(own, make([]byte, 64)...)
	leader.mu.Lock()
	leader.meshInbox <- meshMessage{step: true, d: mesh.Delta{Payload: own}}
	waiting := time.Now().Add(time.Second)
	for len(leader.meshInbox) > 0 && time.Now().Before(waiting) {
		time.Sleep(time.Millisecond)
	}
	if len(leader.meshInbox) > 0 {
		leader.mu.Unlock()
		t.Fatal("leader consumer did not block on runtime lock")
	}
	for len(leader.meshInbox) < cap(leader.meshInbox) {
		leader.meshInbox <- meshMessage{step: true, d: mesh.Delta{Payload: own}}
	}
	if err := follower.SubmitChat("leader-overflow-recovered", "follower"); err != nil {
		leader.mu.Unlock()
		t.Fatal(err)
	}
	waiting = time.Now().Add(time.Second)
	for time.Now().Before(waiting) {
		leader.meshResync.mu.Lock()
		pending := leader.meshResync.pending
		leader.meshResync.mu.Unlock()
		if pending {
			break
		}
		time.Sleep(time.Millisecond)
	}
	leader.meshResync.mu.Lock()
	pending := leader.meshResync.pending
	leader.meshResync.mu.Unlock()
	leader.mu.Unlock()
	if !pending {
		t.Fatal("leader overflow did not set pending resync")
	}
	wait(func() bool {
		return bytes.Contains(leader.WorldJSON(), []byte("leader-overflow-recovered")) &&
			bytes.Contains(follower.WorldJSON(), []byte("leader-overflow-recovered"))
	})
}

func TestRuntimeTopologyTickPreservesSwimTrails(t *testing.T) {
	m := NewManager(t.TempDir())
	now := time.UnixMilli(1796000000000)
	p, err := m.OpenProfile("default")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	r, err := NewRuntime(p, now)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	// Use a deterministic fish ID verified to have Personality == "curious"
	// and non-zero horizontal WanderDirection on phase 0 so step 1 always swims.
	cells := []sim.DrawingCell{{X: 0, Y: 0, Ch: "o", Color: "#ffffff"}, {X: 1, Y: 0, Ch: ">", Color: "#ffffff"}}
	fx := 380
	for r.PlacementCheck("fish", fx, 20, cells, "", 0) != "" {
		fx = (fx + 3) % sim.WorldWidth
	}
	if err = r.SubmitOp(&sim.Operation{
		ID: "00000000-0000-4000-8000-000000000266", Kind: "fish", Name: "快鱼", Gender: "male", X: fx, Y: 20, Cost: 2,
		Cells: cells,
	}); err != nil {
		t.Fatal(err)
	}
	// Drop a surface food cell so every 500ms step triggers a view topology change.
	x := 10
	for r.PlacementCheck("food", x, 0, nil, "", 0) != "" {
		x++
	}
	if err = r.SubmitOp(&sim.Operation{Kind: "food", X: x, Y: 0, Ch: "粒", Color: "#ff9933", Cost: 1}); err != nil {
		t.Fatal(err)
	}
	ch, unsub := r.Subscribe()
	defer unsub()
	<-ch // initial snapshot
	order := sim.FishOrder(r.World)
	before := sim.CapturePoses(r.World, order)
	if err = r.Advance(now.Add(500*time.Millisecond), true, 0.5); err != nil {
		t.Fatal(err)
	}
	u := <-ch
	if len(u.State) == 0 || len(u.Pose) < 25 {
		t.Fatalf("expected topology state and pose frame on step 1, got state=%d pose=%d", len(u.State), len(u.Pose))
	}
	count := int(binary.LittleEndian.Uint32(u.Pose[21:25]))
	want := sim.PoseTrails(r.World, order, before)
	if !slices.ContainsFunc(want, func(trail uint8) bool { return trail != 4 }) {
		t.Fatal("fixture must exercise real fish movement during the topology change")
	}
	if count != len(order) || len(u.Pose) != 25+16*count {
		t.Fatalf("invalid pose frame for %d fish", len(order))
	}
	for i, id := range order {
		if got := u.Pose[25+i*16+13]; got != want[i] {
			t.Errorf("topology frame lost movement of %s: trail %d, want %d", id, got, want[i])
		}
	}
}

func TestRuntimeLeaderHandoffResetsStreamAfterAdvanceUpdatesLastLeader(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	m := NewManager(t.TempDir())
	a := openRegressionRuntime(t, m, "node-a", now)
	defer a.Close()
	b := openRegressionRuntime(t, m, "node-b", now)
	defer b.Close()
	leader, follower := a, b
	// Drive snapshots explicitly so automatic join replies cannot race the
	// handoff under test. Only the sending node is eligible for election.
	requests := make(chan struct{}, 16)
	peer := mesh.NewNode(mesh.Config{ID: leader.nodeID, Online: true, OnSync: func(d mesh.Delta) {
		if h, ok := fishcrypto.VerifyEnvelopeJSON(d.Payload); ok && h.Kind == "resync" {
			requests <- struct{}{}
		}
	}})
	defer peer.Close()
	follower.EnableMesh("node-b-addr")
	c1, c2 := net.Pipe()
	attachErr := make(chan error, 1)
	go func() { attachErr <- peer.Attach(context.Background(), mesh.NewConn(c1)) }()
	if err := follower.Node.Attach(context.Background(), mesh.NewConn(c2)); err != nil {
		t.Fatal(err)
	}
	if err := <-attachErr; err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && follower.Node.Leader() != leader.nodeID {
		time.Sleep(10 * time.Millisecond)
	}
	if follower.Node.Leader() != leader.nodeID {
		t.Fatalf("follower leader = %q, want %q", follower.Node.Leader(), leader.nodeID)
	}

	// Simulate follower having previously streamed from an old leader with an
	// out-of-order seq=3 buffered, while Advance() already moved lastLeader to
	// the new leader before the new leader's seq=1 snapshot arrives.
	follower.mu.Lock()
	follower.streamLeader = "old-leader"
	follower.appliedStepSeq = 12
	follower.lastLeader = leader.nodeID
	if err := follower.Node.BroadcastDelta("old-1", 1, []byte("old1")); err != nil {
		follower.mu.Unlock()
		t.Fatal(err)
	}
	if err := follower.Node.BroadcastDelta("old-3", 3, []byte("old3")); err != nil {
		follower.mu.Unlock()
		t.Fatal(err)
	}
	if len(follower.Node.History(3, 3)) != 1 {
		follower.mu.Unlock()
		t.Fatal("expected buffered stale seq=3 before handoff")
	}
	follower.mu.Unlock()

	leader.mu.Lock()
	follower.mu.Lock()
	for root, created := range follower.World.Roots {
		leader.World.Roots[root] = created
	}
	for id, op := range follower.World.Ops {
		leader.World.Ops[id] = op
	}
	follower.mu.Unlock()
	rawSave, err := json.Marshal(leader.save())
	leader.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	zipped, err := sim.EncodeMeshDeltaGzip(rawSave)
	if err != nil {
		t.Fatal(err)
	}
	install := func(seq uint64, data []byte) {
		t.Helper()
		id := newID()
		raw, err := leader.signEnvelope("snapshot", id, struct {
			Data []byte `json:"data"`
			Seq  uint64 `json:"seq"`
		}{Data: data, Seq: seq})
		follower.mu.Lock()
		defer follower.mu.Unlock()
		if err == nil {
			err = follower.receiveMesh(meshMessage{d: mesh.Delta{ID: id, Payload: raw}})
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	// The last step from the new leader can arrive before its snapshot.
	// With no subsequent traffic it must still reach the follower's World.
	leader.tracker, err = sim.NewDeltaTracker(leader.World)
	if err != nil {
		t.Fatal(err)
	}
	leader.World.Step(now.Add(500 * time.Millisecond).UnixMilli())
	rawStep, err := leader.persist(false, false)
	if err != nil {
		t.Fatal(err)
	}
	compressed, err := sim.EncodeMeshDeltaGzip(rawStep)
	if err != nil {
		t.Fatal(err)
	}
	id := newID()
	wire, err := leader.signedStep(id, 2, compressed)
	if err != nil {
		t.Fatal(err)
	}
	step := mesh.Delta{ID: id, Seq: 2, Payload: wire}
	if validLeaderStep(step, "") || validLeaderStep(step, follower.nodeID) || !validLeaderStep(step, leader.nodeID) {
		t.Fatal("only the elected sender's signed step may enter mesh history")
	}
	step.Seq++
	if validLeaderStep(step, leader.nodeID) {
		t.Fatal("admission must verify the signature for this sequence")
	}
	if err = peer.BroadcastDelta(id, 2, wire); err != nil {
		t.Fatal(err)
	}
	waitRegressionMesh(t, func() bool {
		history := follower.Node.History(2, 2)
		return len(history) == 1 && history[0].ID == id
	})
	install(1, zipped)
	if len(follower.Node.History(3, 3)) != 0 {
		t.Fatal("ResetStream did not evict stale seq=3 when Advance had already updated lastLeader")
	}
	caughtUp := func() bool {
		follower.mu.Lock()
		defer follower.mu.Unlock()
		return follower.streamLeader == leader.nodeID && follower.appliedStepSeq == 2 && follower.World.Tick == leader.World.Tick
	}
	waitRegressionMesh(t, caughtUp)
	// A lower snapshot from the same process could be delayed, or the
	// node could have been re-elected. Ask the sender even if no steps follow.
	latest, err := json.Marshal(leader.save())
	if err != nil {
		t.Fatal(err)
	}
	current, err := sim.EncodeMeshDeltaGzip(latest)
	if err != nil {
		t.Fatal(err)
	}
	for _, confirmedSeq := range []uint64{3, 1} {
		install(3, current) // Sequence 3 is known only from a snapshot.
		for len(requests) > 0 {
			<-requests
		}
		install(1, zipped)
		if len(follower.Node.History(2, 2)) != 0 {
			t.Fatal("a possible new term must not replay the old term's step 2")
		}
		select {
		case <-requests:
		case <-time.After(2 * time.Second):
			t.Fatal("no request for a current snapshot after an ambiguous rollback")
		}
		wantTick, reply := leader.World.Tick, current
		if confirmedSeq == 1 {
			wantTick, reply = now.UnixMilli(), zipped
		}
		install(confirmedSeq, reply)
		follower.mu.Lock()
		gotTick, gotSeq := follower.World.Tick, follower.appliedStepSeq
		follower.mu.Unlock()
		if gotTick != wantTick || gotSeq != confirmedSeq || follower.Node.LastSequence() != confirmedSeq {
			t.Fatalf("current snapshot confirmed %d/%d, follower has %d/%d", wantTick, confirmedSeq, gotTick, gotSeq)
		}
	}
}

func openRegressionRuntime(t *testing.T, m *Manager, id string, now time.Time) *Runtime {
	t.Helper()
	p, err := m.OpenProfile(id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	r, err := NewRuntime(p, now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	return r
}

func closeRegressionRuntime(t *testing.T, r *Runtime) {
	t.Helper()
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if err := r.Profile.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestRuntimeIdentityOnlyBackupPreservesCurrentWorld(t *testing.T) {
	m := NewManager(t.TempDir())
	now := time.UnixMilli(1796000000000)
	r := openRegressionRuntime(t, m, "default", now)
	if err := r.SetNick("old"); err != nil {
		t.Fatal(err)
	}
	draw := []sim.DrawingCell{{X: 0, Y: 0, Ch: "o", Color: "#ffffff"}, {X: 1, Y: 0, Ch: "-", Color: "#ffffff"}}
	for _, kind := range []string{"fish", "scene"} {
		op := &sim.Operation{Kind: kind, X: 100, Y: 10, Cells: draw, Cost: 2}
		for r.PlacementCheck(kind, op.X, op.Y, draw, "", 0) != "" {
			op.X++
		}
		if err := r.SubmitOp(op); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.SubmitChat("live chat", ""); err != nil {
		t.Fatal(err)
	}
	r.known = []string{"known-invite"}
	historyID := newID()
	r.Histories[historyID] = &sim.HistoryCard{ID: historyID, Roots: []string{historyID}, Status: "ended"}
	archiveRaw, err := json.Marshal(map[string]any{"version": 1, "roots": r.World.Roots, "records": map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	id, gz := gzipChunk(t, archiveRaw)
	if err = r.Profile.Store.PutArchiveRaw(id, gz, len(archiveRaw)); err != nil {
		t.Fatal(err)
	}
	r.Archives.Chunks[id] = &sim.ArchiveManifest{ID: id, Version: 1, RawSize: len(archiveRaw)}
	worldRecords := func(r *Runtime) []byte {
		t.Helper()
		raw, err := json.Marshal([]any{r.World.Roots, r.World.Fishes, r.World.Scenes, r.World.Chats, r.World.Ops})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	want := worldRecords(r)
	oldActor, wallet := r.Identity.Actor, r.World.Wallet(r.Identity.Actor)
	newIdentity := makeIdentity(t, "new")
	identityOnly := func(identity Identity) []byte {
		raw, err := json.Marshal(map[string]any{"format": backupFormat, "identity": identity})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	bad := newIdentity
	bad.Actor = oldActor
	beforeState := r.Profile.state
	if err := r.ImportBackup(identityOnly(bad)); err == nil {
		t.Fatal("invalid identity backup accepted")
	}
	if r.Identity.Actor != oldActor || !bytes.Equal(want, worldRecords(r)) || !bytes.Equal(beforeState.Checkpoint, r.Profile.state.Checkpoint) {
		t.Fatal("rejected backup mutated live or saved state")
	}
	if err := r.ImportBackup(identityOnly(newIdentity)); err != nil {
		t.Fatal(err)
	}
	check := func(r *Runtime) {
		t.Helper()
		if r.Identity.Actor != newIdentity.Actor || r.Identity.Nick != "new" {
			t.Fatal("new identity not loaded")
		}
		if !bytes.Equal(want, worldRecords(r)) || r.World.Wallet(oldActor) != wallet {
			t.Fatal("identity-only import erased or changed live world records or ledger")
		}
		if r.World.Tick != now.UnixMilli() || r.lastOnline != now.UnixMilli() || r.Histories[historyID] == nil || !slices.Equal(r.known, []string{"known-invite"}) || r.Archives.Chunks[id] == nil {
			t.Fatal("identity-only import lost live metadata")
		}
		if got, err := r.GetArchiveEncoded(id); err != nil || got != base64.StdEncoding.EncodeToString(gz) {
			t.Fatalf("preserved archive missing or changed: %v", err)
		}
	}
	check(r)
	closeRegressionRuntime(t, r)
	check(openRegressionRuntime(t, m, "default", now))
}

// Use the same HTTP upgrade and TCP transport as the native launcher.
func serveRegressionMesh(t *testing.T, r *Runtime) string {
	t.Helper()
	server := httptest.NewServer(mesh.Transport{OnConnect: func(c *mesh.Conn) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = r.AttachPeer(ctx, c)
	}}.Handler(http.NotFoundHandler()))
	t.Cleanup(server.Close)
	r.EnableMesh(server.Listener.Addr().String())
	return server.URL
}

func waitRegressionMesh(t *testing.T, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !check() {
		if time.Now().After(deadline) {
			t.Fatal("mesh state did not converge")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRuntimeReferralRewardEndToEnd(t *testing.T) {
	for _, mode := range []string{"actor-bound", "legacy", "self", "passive", "failed invite then passive", "migrated", "migrated null", "prior operations"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			m := NewManager(t.TempDir())
			now := time.UnixMilli(1796000000000)
			a := openRegressionRuntime(t, m, "a", now)
			b := openRegressionRuntime(t, m, "b", now)
			if mode == "migrated" || mode == "migrated null" {
				b.Identity.Nick = "existing"
				if mode == "migrated null" {
					b.Identity.Registration = json.RawMessage("null")
				}
				if err := b.Profile.SaveIdentity(b.Identity); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "prior operations" {
				op := &sim.Operation{Kind: "food", X: 100, Y: 0, Ch: "a", Color: "#ffffff", Cost: 1}
				if err := b.SubmitOp(op); err != nil {
					t.Fatal(err)
				}
			}
			if err := b.SetNick("new"); err != nil {
				t.Fatal(err)
			}
			award := mode == "actor-bound" || mode == "legacy"
			bBalance := b.World.Wallet(b.Identity.Actor)
			if a.World.Wallet(a.Identity.Actor) != 20 || (award && bBalance != 20) {
				t.Fatal("incorrect starting balances")
			}
			if err := b.SubmitOp(&sim.Operation{Kind: "referral"}); err == nil {
				t.Fatal("browser can submit referral")
			}
			aURL := serveRegressionMesh(t, a)
			bURL := serveRegressionMesh(t, b)
			inviter := a.Identity.Actor
			if mode == "legacy" {
				inviter = ""
			} else if mode == "self" {
				inviter = b.Identity.Actor
			}
			invite, err := sim.EncodeInvite(aURL, inviter)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "failed invite then passive" {
				// Connecting to our own node fails the handshake. The failed
				// invitation must not be used to reward a later passive join.
				failedInvite, err := sim.EncodeInvite(bURL, a.Identity.Actor)
				if err != nil {
					t.Fatal(err)
				}
				if err = b.ConnectPeer(failedInvite); err == nil {
					t.Fatal("self connection unexpectedly succeeded")
				}
			}
			if mode == "passive" || mode == "failed invite then passive" {
				passiveInvite, err := sim.EncodeInvite(bURL, b.Identity.Actor)
				if err != nil {
					t.Fatal(err)
				}
				if err = a.ConnectPeer(passiveInvite); err != nil {
					t.Fatal(err)
				}
			} else if err = b.ConnectPeer(invite); err != nil {
				t.Fatal(err)
			}
			check := func(r *Runtime) bool {
				r.mu.Lock()
				defer r.mu.Unlock()
				op := r.World.Ops[b.Identity.Actor+":referral"]
				if award {
					return op != nil && op.Inviter == a.Identity.Actor && op.Invitation == invite && op.RegisteredAt == now.UnixMilli() && len(op.Proof) > 0 && sim.VerifyReferral(op) && sim.VerifyOperationProof(op, r.World.Roots) == nil && r.World.Wallet(a.Identity.Actor) == 30 && r.World.Wallet(b.Identity.Actor) == bBalance
				}
				return len(r.World.Roots) == 2 && op == nil && r.World.Wallet(a.Identity.Actor) == 20 && r.World.Wallet(b.Identity.Actor) == bBalance
			}
			waitRegressionMesh(t, func() bool { return check(a) && check(b) })
			b.mu.Lock()
			var reg struct {
				At     int64
				Joined bool
			}
			regRaw := bytes.Clone(b.Identity.Registration)
			b.mu.Unlock()
			if mode == "migrated" || mode == "prior operations" {
				if len(regRaw) != 0 {
					t.Fatal("existing account received registration")
				}
			} else if mode == "migrated null" {
				if string(regRaw) != "null" {
					t.Fatal("null registration on a migrated account changed")
				}
			} else if err := json.Unmarshal(regRaw, &reg); err != nil || !reg.Joined || reg.At != now.UnixMilli() {
				t.Fatalf("first join did not consume registration: %s (%v)", regRaw, err)
			}
			closeRegressionRuntime(t, b)
			b = openRegressionRuntime(t, m, "b", now)
			serveRegressionMesh(t, b)
			waitRegressionMesh(t, func() bool { return a.Node.Degree() == 0 })
			if err := b.ConnectPeer(invite); err != nil {
				t.Fatal(err)
			}
			waitRegressionMesh(t, func() bool { return a.Node.Degree() == 1 && check(a) && check(b) })
			// Exchange another signed snapshot in both directions.
			for _, r := range []*Runtime{a, b} {
				r.mu.Lock()
				err := r.broadcastSnapshot("join")
				r.mu.Unlock()
				if err != nil {
					t.Fatal(err)
				}
			}
			// The command follows the snapshots on the connection. Wait
			// until it arrives so we verify an actual second exchange.
			if err := a.SubmitChat("after reconnect", "inviter"); err != nil {
				t.Fatal(err)
			}
			waitRegressionMesh(t, func() bool {
				b.mu.Lock()
				defer b.mu.Unlock()
				for _, chat := range b.World.Chats {
					if chat.Body.Text == "after reconnect" {
						return true
					}
				}
				return false
			})
			closeRegressionRuntime(t, b)
			b = openRegressionRuntime(t, m, "b", now)
			if !check(b) || !check(a) {
				t.Fatal("referral changed after reconnect and reload")
			}
		})
	}
}

func TestRuntimeMeshSyncsHistoriesAndArchives(t *testing.T) {
	m := NewManager(t.TempDir())
	now := time.UnixMilli(1796000000000)
	a := openRegressionRuntime(t, m, "a", now)
	if err := a.SubmitChat("archived conversation", "old"); err != nil {
		t.Fatal(err)
	}
	endedRoot := a.World.ID
	raw, err := json.Marshal(map[string]any{"version": 1, "roots": a.World.Roots, "records": map[string]any{"chats": a.World.Chats}})
	if err != nil {
		t.Fatal(err)
	}
	id, gz := gzipChunk(t, raw)
	if err := a.Profile.Store.PutArchiveRaw(id, gz, len(raw)); err != nil {
		t.Fatal(err)
	}
	a.Archives = &sim.ArchiveState{Version: 1, Chunks: map[string]*sim.ArchiveManifest{id: {ID: id, Version: 1, RawSize: len(raw)}}}
	if err := a.checkpoint(); err != nil {
		t.Fatal(err)
	}
	// Trigger a real 240h+ native expiry on a so the history card is produced by
	// production restore() without an image.
	closeRegressionRuntime(t, a)
	expiredNow := now.Add(241 * time.Hour)
	a = openRegressionRuntime(t, m, "a", expiredNow)
	if a.Histories[endedRoot] == nil || a.Histories[endedRoot].Image != "" || a.Histories[endedRoot].Status != "ended" {
		t.Fatalf("expected real native imageless history card after 240h expiry, got %+v", a.Histories[endedRoot])
	}

	b := openRegressionRuntime(t, m, "b", expiredNow)
	if err := b.SubmitChat("restored conversation", "live"); err != nil {
		t.Fatal(err)
	}
	liveRoot := b.World.ID
	a.Histories[liveRoot] = &sim.HistoryCard{ID: liveRoot, Roots: []string{liveRoot}, Status: "ended", At: expiredNow.UnixMilli(), Chats: b.World.Chats, ChatCount: 1}
	// The chat exists only on the historical card until the live root is seen.
	b.World.Chats = map[string]*sim.ChatMessage{}
	if err := b.checkpoint(); err != nil {
		t.Fatal(err)
	}
	aURL := serveRegressionMesh(t, a)
	serveRegressionMesh(t, b)
	a.Node.SetOnline(true)
	invite, err := sim.EncodeInvite(aURL, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = b.ConnectPeer(invite); err != nil {
		t.Fatal(err)
	}
	checkB := func() bool {
		b.mu.Lock()
		defer b.mu.Unlock()
		card, corrected := b.Histories[endedRoot], b.Histories[liveRoot]
		if card == nil || card.Status != "ended" || card.Image != "" || len(card.Chats) != 1 || card.Archives == nil || card.Archives.Chunks[id] == nil || corrected == nil || corrected.Status != "corrected" || len(corrected.Chats) != 1 || len(b.World.Chats) != 1 {
			return false
		}
		for chatID := range corrected.Chats {
			if b.World.Chats[chatID] == nil {
				return false
			}
		}
		got, err := b.GetArchiveEncoded(id)
		return err == nil && got == base64.StdEncoding.EncodeToString(gz)
	}
	waitRegressionMesh(t, func() bool {
		a.mu.Lock()
		corrected := a.Histories[liveRoot].Status == "corrected"
		a.mu.Unlock()
		return corrected && checkB()
	})
	closeRegressionRuntime(t, b)
	b = openRegressionRuntime(t, m, "b", expiredNow)
	if !checkB() {
		t.Fatal("history card, restored chat or cold archive lost after restart")
	}
	closeRegressionRuntime(t, a)
	a = openRegressionRuntime(t, m, "a", expiredNow)
	if a.Histories[liveRoot].Status != "corrected" {
		t.Fatal("correction lost on originating node after restart")
	}
}

func TestRuntimeAutoReconnectsKnownPeersOnOnline(t *testing.T) {
	now := time.UnixMilli(1764000000000)
	m := NewManager(t.TempDir())
	a := openRegressionRuntime(t, m, "a", now)
	defer closeRegressionRuntime(t, a)
	b := openRegressionRuntime(t, m, "b", now)
	urlA := serveRegressionMesh(t, a)
	b.EnableMesh("127.0.0.1:0")
	if err := a.SetNick("节点A"); err != nil {
		t.Fatal(err)
	}
	if err := b.SetNick("节点B"); err != nil {
		t.Fatal(err)
	}
	if err := a.Advance(now, true, 0); err != nil {
		t.Fatal(err)
	}
	if err := b.Advance(now, true, 0); err != nil {
		t.Fatal(err)
	}
	inviteA, err := sim.EncodeInvite(urlA, a.Identity.Actor)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.ConnectPeer(inviteA); err != nil {
		t.Fatal(err)
	}
	waitRegressionMesh(t, func() bool {
		return b.Node.Degree() >= 1 && a.Node.Degree() >= 1
	})
	if err := a.SubmitChat("before-restart", "节点A"); err != nil {
		t.Fatal(err)
	}
	waitRegressionMesh(t, func() bool {
		b.mu.Lock()
		defer b.mu.Unlock()
		for _, c := range b.World.Chats {
			if c.Body.Text == "before-restart" {
				return true
			}
		}
		return false
	})
	// Stop B completely, send new chat on A while B is offline.
	closeRegressionRuntime(t, b)
	if err := a.SubmitChat("after-restart-auto", "节点A"); err != nil {
		t.Fatal(err)
	}
	// Reopen B on the same profile directory and transition online WITHOUT calling ConnectPeer.
	b = openRegressionRuntime(t, m, "b", now.Add(2*time.Second))
	defer closeRegressionRuntime(t, b)
	b.EnableMesh("127.0.0.1:0")
	if err := b.Advance(now.Add(2*time.Second), true, 0); err != nil {
		t.Fatal(err)
	}
	waitRegressionMesh(t, func() bool {
		b.mu.Lock()
		defer b.mu.Unlock()
		for _, c := range b.World.Chats {
			if c.Body.Text == "after-restart-auto" {
				return true
			}
		}
		return false
	})
}

func TestRuntimeIncompleteLeaderSnapshotTriggersJoinAndConverges(t *testing.T) {
	now := time.UnixMilli(1796000000000)
	m := NewManager(t.TempDir())
	a := openRegressionRuntime(t, m, "leader-a", now)
	defer closeRegressionRuntime(t, a)
	b := openRegressionRuntime(t, m, "follower-b", now)
	defer closeRegressionRuntime(t, b)

	// Force deterministic leader/follower roles.
	a.mu.Lock()
	b.mu.Lock()
	if a.nodeID > b.nodeID {
		a, b = b, a
	}
	b.mu.Unlock()
	a.mu.Unlock()

	urlA := serveRegressionMesh(t, a)
	b.EnableMesh("127.0.0.1:0")
	if err := a.Advance(now, true, 0); err != nil {
		t.Fatal(err)
	}
	if err := b.Advance(now, true, 0); err != nil {
		t.Fatal(err)
	}
	inviteA, err := sim.EncodeInvite(urlA, a.Identity.Actor)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.ConnectPeer(inviteA); err != nil {
		t.Fatal(err)
	}
	waitRegressionMesh(t, func() bool {
		return a.Node.Degree() >= 1 && b.Node.Degree() >= 1 && a.Node.IsLeader() && b.Node.Leader() == a.nodeID
	})

	// Inject a follower-only signed chat directly (simulating a dropped command)
	// and have the leader broadcast an incomplete snapshot without it.
	b.mu.Lock()
	roots := make([]string, 0, len(b.World.Roots))
	for id := range b.World.Roots {
		roots = append(roots, id)
	}
	slices.Sort(roots)
	rawChat, err := b.signEnvelope("chat", newID(), sim.ChatBody{Text: "follower-only-msg", Nick: "节点B", T: b.now, Roots: roots})
	if err != nil {
		b.mu.Unlock()
		t.Fatal(err)
	}
	var localOnly sim.ChatMessage
	if err := json.Unmarshal(rawChat, &localOnly); err != nil {
		b.mu.Unlock()
		t.Fatal(err)
	}
	if err := b.World.AddChat(&localOnly); err != nil {
		b.mu.Unlock()
		t.Fatal(err)
	}
	if _, err := b.persist(true, true); err != nil {
		b.mu.Unlock()
		t.Fatal(err)
	}
	b.mu.Unlock()

	a.mu.Lock()
	err = a.broadcastSnapshot("snapshot")
	a.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}

	// Follower must respond with "join" so leader merges the missing chat and
	// replies with a complete baseline, allowing steady-state step sync.
	waitRegressionMesh(t, func() bool {
		a.mu.Lock()
		_, hasChat := a.World.Chats[localOnly.ID]
		a.mu.Unlock()
		return hasChat
	})
	stepAt := now.Add(time.Second)
	if err := a.Advance(stepAt, true, 1); err != nil {
		t.Fatal(err)
	}
	waitRegressionMesh(t, func() bool {
		a.mu.Lock()
		ta := a.World.Tick
		a.mu.Unlock()
		b.mu.Lock()
		tb := b.World.Tick
		b.mu.Unlock()
		return ta == stepAt.UnixMilli() && tb == ta
	})
}
