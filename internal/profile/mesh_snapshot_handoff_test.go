package profile

import (
	"context"
	"encoding/json"
	"net"
	"testing"
	"time"

	fishcrypto "fishcome/internal/crypto"
	"fishcome/internal/mesh"
	"fishcome/internal/sim"
)

func attachSnapshotPeer(t *testing.T, follower, peer *mesh.Node) net.Conn {
	t.Helper()
	left, right := net.Pipe()
	attached := make(chan error, 1)
	go func() { attached <- peer.Attach(context.Background(), mesh.NewConn(left)) }()
	if err := follower.Attach(context.Background(), mesh.NewConn(right)); err != nil {
		t.Fatal(err)
	}
	if err := <-attached; err != nil {
		t.Fatal(err)
	}
	return left
}

func takeSnapshotRequest(t *testing.T, requests <-chan string) string {
	t.Helper()
	select {
	case token := <-requests:
		return token
	case <-time.After(5 * time.Second):
		t.Fatal("publisher received no snapshot request")
		return ""
	}
}

func encodeSnapshotSave(t *testing.T, saved runtimeSave) []byte {
	t.Helper()
	raw, err := json.Marshal(saved)
	if err != nil {
		t.Fatal(err)
	}
	data, err := sim.EncodeMeshDeltaGzip(raw)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func signedSnapshot(t *testing.T, sender *Runtime, body meshSnapshot) meshMessage {
	t.Helper()
	id := newID()
	wire, err := sender.signEnvelope("snapshot", id, body)
	if err != nil {
		t.Fatal(err)
	}
	return meshMessage{d: mesh.Delta{ID: id, Payload: wire}}
}

// Delivery goes through signature verification, branch merge and persistence
// in one receiver critical section, excluding unrelated heartbeat/inbox work.
func requireNoSnapshotEffects(t *testing.T, r *Runtime, actor string, msg meshMessage) {
	t.Helper()
	updates, unsubscribe := r.Subscribe()
	defer unsubscribe()
	r.mu.Lock()
	defer r.mu.Unlock()
	<-updates // Initial state; only publications made by this delivery count.
	seq, tick, nick := r.appliedStepSeq, r.World.Tick, r.World.Participants[actor]
	wal, revision := r.seq, r.TopologyRev
	if err := r.receiveMesh(msg); err != nil {
		t.Fatal(err)
	}
	if r.appliedStepSeq != seq || r.World.Tick != tick || r.World.Participants[actor] != nick ||
		r.seq != wal || r.TopologyRev != revision || len(updates) != 0 {
		t.Fatalf("unconfirmed snapshot changed state: seq %d→%d, tick %d→%d, nick %q→%q, WAL %d→%d, revision %d→%d, updates %d",
			seq, r.appliedStepSeq, tick, r.World.Tick, nick, r.World.Participants[actor], wal, r.seq, revision, r.TopologyRev, len(updates))
	}
}

func requireSingleSnapshotInstall(t *testing.T, r, publisher *Runtime, seq uint64, msg meshMessage) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	// A normal one-slot subscription coalesces updates. Keep room for a
	// second publication so an intermediate state cannot be hidden here.
	updates := make(chan RuntimeUpdate, 4)
	r.subscribers[updates] = struct{}{}
	defer delete(r.subscribers, updates)
	wal, revision := r.seq, r.TopologyRev
	if err := r.receiveMesh(msg); err != nil {
		t.Fatal(err)
	}
	if r.seq != wal+1 || r.TopologyRev != revision+1 || len(updates) != 1 {
		t.Fatalf("one snapshot must commit and publish once: WAL %d→%d, revision %d→%d, publications %d", wal, r.seq, revision, r.TopologyRev, len(updates))
	}
	u := <-updates
	var event struct {
		Kind  string
		State struct {
			TopologyRev  uint64
			Participants map[string]string
		}
	}
	if err := json.Unmarshal(u.State, &event); err != nil {
		t.Fatal(err)
	}
	actor := publisher.Identity.Actor
	if r.streamLeader != publisher.nodeID || r.appliedStepSeq != seq || r.World.Tick != publisher.World.Tick ||
		u.Revision != r.TopologyRev || event.Kind != "state" || event.State.TopologyRev != r.TopologyRev ||
		event.State.Participants[actor] != publisher.World.Participants[actor] {
		t.Fatal("subscriber must receive the installed publisher state and its final revision")
	}
}

func TestReturningPublisherMustConfirmItsNewTerm(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	manager := NewManager(t.TempDir())
	a := openRegressionRuntime(t, manager, "a", now)
	b := openRegressionRuntime(t, manager, "b", now)
	f := openRegressionRuntime(t, manager, "f", now)
	// The follower stays online, so give it the largest ID in this election.
	if a.nodeID > f.nodeID {
		a, f = f, a
	}
	if b.nodeID > f.nodeID {
		b, f = f, b
	}
	merge := func(dst, src *Runtime) {
		t.Helper()
		if err := dst.mergeRemote(src.World, src.Archives); err != nil {
			t.Fatal(err)
		}
	}
	merge(a, f)
	merge(b, a)
	merge(a, b)
	requests := make(chan string, 16)
	peerA := mesh.NewNode(mesh.Config{ID: a.nodeID, Online: true, OnSync: func(d mesh.Delta) {
		h, ok := fishcrypto.VerifyEnvelopeJSON(d.Payload)
		if ok && h.Kind == "resync" && h.From == f.nodeID {
			var packet struct{ Body json.RawMessage }
			var request snapshotRequest
			if json.Unmarshal(d.Payload, &packet) == nil {
				_ = json.Unmarshal(packet.Body, &request)
				requests <- request.Confirm
			}
		}
	}})
	defer peerA.Close()
	peerB := mesh.NewNode(mesh.Config{ID: b.nodeID})
	defer peerB.Close()
	f.EnableMesh("")
	attachSnapshotPeer(t, f.Node, peerA)
	attachSnapshotPeer(t, f.Node, peerB)
	elect := func(p *Runtime) string {
		t.Helper()
		waitRegressionMesh(t, func() bool { return f.Node.Leader() == p.nodeID })
		if err := f.Advance(now, true, 0); err != nil {
			t.Fatal(err)
		}
		return takeSnapshotRequest(t, requests)
	}
	snapshot := func(p *Runtime, seq uint64, reply string) meshMessage {
		t.Helper()
		return signedSnapshot(t, p, meshSnapshot{Data: encodeSnapshotSave(t, p.save()), Seq: seq, ReplyTo: &reply})
	}
	install := func(p *Runtime, peer *mesh.Node, seq uint64, reply string) {
		t.Helper()
		msg := snapshot(p, seq, reply)
		if err := peer.BroadcastSync(msg.d.ID, msg.d.Payload); err != nil {
			t.Fatal(err)
		}
		waitRegressionMesh(t, func() bool {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.streamLeader == p.nodeID && f.appliedStepSeq == seq && f.World.Tick == p.World.Tick
		})
	}
	step := func(p *Runtime) {
		t.Helper()
		p.World.Step(p.World.Tick + 500)
		if _, err := p.persist(true, false); err != nil {
			t.Fatal(err)
		}
	}

	first := elect(a)
	a.World.Participants[a.Identity.Actor] = "earlier nickname"
	heldOrdinary, heldReply := snapshot(a, 1, ""), snapshot(a, 1, first)
	otherFollowerReply := snapshot(a, 1, newID())
	a.World.Participants[a.Identity.Actor] = "current nickname"
	step(a)
	step(a)
	install(a, peerA, 3, first)
	peerA.SetOnline(false)
	peerB.SetOnline(true)
	second := elect(b)
	merge(b, a)
	step(b)
	install(b, peerB, 4, second)
	requireNoSnapshotEffects(t, f, a.Identity.Actor, heldOrdinary)
	peerB.SetOnline(false)
	peerA.SetOnline(true)
	last := elect(a)
	// The first A reply arrives only now. Its signature is valid, but a
	// complete B baseline was installed between the two elections of A.
	requireNoSnapshotEffects(t, f, a.Identity.Actor, heldOrdinary)
	requireNoSnapshotEffects(t, f, a.Identity.Actor, heldReply)
	if pending, _, _ := f.Node.NeedsResync(); !pending {
		t.Fatal("stale reply stopped recovery before the returning publisher answered")
	}
	if first == "" || last == "" || last == first {
		t.Fatal("distinct elections of the same process must use fresh confirmations")
	}
	merge(a, b)
	step(a)
	a.World.Participants[a.Identity.Actor] = "confirmed nickname"
	requireSingleSnapshotInstall(t, f, a, 5, snapshot(a, 5, last))
	if pending, _, _ := f.Node.NeedsResync(); pending {
		t.Fatal("current reply did not complete recovery")
	}
	duplicate := snapshot(a, 5, "")
	const updatedNick = "nickname after confirmation"
	if err := a.SetNick(updatedNick); err != nil {
		t.Fatal(err)
	}
	nickID := newID()
	nickWire, err := a.signEnvelope("nick", nickID, updatedNick)
	if err != nil {
		t.Fatal(err)
	}
	if err := peerA.BroadcastSync(nickID, nickWire); err != nil {
		t.Fatal(err)
	}
	waitRegressionMesh(t, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.World.Participants[a.Identity.Actor] == updatedNick
	})
	requireNoSnapshotEffects(t, f, a.Identity.Actor, duplicate)

	// Snapshot replies are broadcast. A delayed answer to a different follower
	// must leave this live stream ready for its next contiguous step.
	requireNoSnapshotEffects(t, f, a.Identity.Actor, otherFollowerReply)
	if pending, _, _ := f.Node.NeedsResync(); pending {
		t.Fatal("another follower's older reply restarted snapshot recovery")
	}
	a.World.Step(a.World.Tick + 500)
	raw, err := a.persist(true, false)
	if err != nil {
		t.Fatal(err)
	}
	compressed, err := sim.EncodeMeshDeltaGzip(raw)
	if err != nil {
		t.Fatal(err)
	}
	id := newID()
	wire, err := a.signedStep(id, 6, compressed)
	if err != nil {
		t.Fatal(err)
	}
	if err := peerA.BroadcastDelta(id, 6, wire); err != nil {
		t.Fatal(err)
	}
	waitRegressionMesh(t, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.appliedStepSeq == 6 && f.World.Tick == a.World.Tick
	})
}
