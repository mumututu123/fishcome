package profile

import (
	"context"
	"encoding/json"
	fishcrypto "fishcome/internal/crypto"
	"fishcome/internal/mesh"
	"fishcome/internal/sim"
	"net"
	"testing"
	"time"
)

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
	requests := make(chan string, 16)
	joins := make(chan mesh.Delta, 16)
	peer := mesh.NewNode(mesh.Config{ID: leader.nodeID, Online: true, OnSync: func(d mesh.Delta) {
		h, ok := fishcrypto.VerifyEnvelopeJSON(d.Payload)
		if ok && h.Kind == "join" {
			joins <- d
		}
		if ok && h.Kind == "resync" {
			var packet struct{ Body json.RawMessage }
			var request struct{ Confirm string }
			if json.Unmarshal(d.Payload, &packet) == nil {
				_ = json.Unmarshal(packet.Body, &request)
			}
			requests <- request.Confirm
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
	ordinary := ""
	install := func(seq uint64, data []byte, replyTo *string) {
		t.Helper()
		id := newID()
		raw, err := leader.signEnvelope("snapshot", id, meshSnapshot{Data: data, Seq: seq, ReplyTo: replyTo})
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
	install(1, zipped, nil)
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
		install(3, current, &ordinary) // Sequence 3 is known only from a snapshot.
		for len(requests) > 0 {
			<-requests
		}
		install(1, zipped, &ordinary)
		if len(follower.Node.History(2, 2)) != 0 {
			t.Fatal("a possible new term must not replay the old term's step 2")
		}
		takeRequest := func() string {
			t.Helper()
			select {
			case token := <-requests:
				return token
			case <-time.After(5 * time.Second):
				t.Fatal("no snapshot request while confirmation was pending")
				return ""
			}
		}
		token := takeRequest()
		install(1, zipped, &ordinary) // A different, already in-flight ordinary snapshot.
		otherRequest := "other-request"
		install(1, zipped, &otherRequest)
		follower.mu.Lock()
		retained := follower.appliedStepSeq == 3 && follower.World.Tick == leader.World.Tick
		follower.mu.Unlock()
		if !retained {
			t.Fatal("a snapshot unrelated to our request rewound the live world")
		}
		if token == "" || (confirmedSeq == 3 && takeRequest() != token) {
			t.Fatal("a lost reply must be retried with the same confirmation token")
		}
		wantTick, reply := leader.World.Tick, current
		if confirmedSeq == 1 {
			wantTick, reply = now.UnixMilli(), zipped
		}
		install(confirmedSeq, reply, &token)
		follower.mu.Lock()
		gotTick, gotSeq := follower.World.Tick, follower.appliedStepSeq
		follower.mu.Unlock()
		if gotTick != wantTick || gotSeq != confirmedSeq || follower.Node.LastSequence() != confirmedSeq {
			t.Fatalf("current snapshot confirmed %d/%d, follower has %d/%d", wantTick, confirmedSeq, gotTick, gotSeq)
		}
	}

	// Legacy leaders reply to a join with their merged world and no replyTo.
	install(3, current, nil)
	for len(joins) > 0 {
		<-joins
	}
	install(1, zipped, nil)
	var join mesh.Delta
	select {
	case join = <-joins:
	case <-time.After(5 * time.Second):
		t.Fatal("no branch exchange with the legacy leader")
	}
	install(1, zipped, nil)
	follower.mu.Lock()
	retained := follower.appliedStepSeq == 3 && follower.World.Tick == leader.World.Tick
	follower.mu.Unlock()
	if !retained {
		t.Fatal("old ordinary snapshots rewound the legacy follower")
	}

	var envelope struct{ Body meshSnapshot }
	if err := json.Unmarshal(join.Payload, &envelope); err != nil {
		t.Fatal(err)
	}
	branch, err := sim.DecodeMeshDeltaGzip(envelope.Body.Data)
	if err != nil {
		t.Fatal(err)
	}
	var incoming, older runtimeSave
	if err := decodeRuntimeSave(branch, &incoming); err != nil {
		t.Fatal(err)
	}
	if err := decodeRuntimeSave(rawSave, &older); err != nil {
		t.Fatal(err)
	}
	if err := leader.restore(older); err != nil {
		t.Fatal(err)
	}
	if err := leader.mergeRemote(incoming.Checkpoint.World, incoming.Checkpoint.Archives); err != nil {
		t.Fatal(err)
	}
	merged, err := json.Marshal(leader.save())
	if err != nil {
		t.Fatal(err)
	}
	payload, err := sim.EncodeMeshDeltaGzip(merged)
	if err != nil {
		t.Fatal(err)
	}
	install(1, payload, nil)
	follower.mu.Lock()
	defer follower.mu.Unlock()
	if follower.snapshotConfirm != nil || follower.appliedStepSeq != 1 || follower.World.Tick != leader.World.Tick {
		t.Fatalf("legacy join failed to restore a common baseline: follower seq=%d sender revision=%d", follower.appliedStepSeq, leader.TopologyRev)
	}
}

func TestLeaderRepliesToTheRequestedSnapshotConfirmation(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	manager := NewManager(t.TempDir())
	leader := openRegressionRuntime(t, manager, "publisher", now)
	defer leader.Close()
	requester := openRegressionRuntime(t, manager, "requester", now)
	defer requester.Close()
	leader.EnableMesh("leader")
	leader.Node.SetOnline(true)
	replies := make(chan string, 8)
	peer := mesh.NewNode(mesh.Config{ID: requester.nodeID, OnSync: func(d mesh.Delta) {
		h, ok := fishcrypto.VerifyEnvelopeJSON(d.Payload)
		if !ok || h.Kind != "snapshot" || h.From != leader.nodeID {
			return
		}
		var response struct{ Body meshSnapshot }
		if json.Unmarshal(d.Payload, &response) == nil && response.Body.ReplyTo != nil {
			replies <- *response.Body.ReplyTo
		}
	}})
	defer peer.Close()
	left, right := net.Pipe()
	attached := make(chan error, 1)
	go func() { attached <- peer.Attach(context.Background(), mesh.NewConn(left)) }()
	if err := leader.Node.Attach(context.Background(), mesh.NewConn(right)); err != nil {
		t.Fatal(err)
	}
	if err := <-attached; err != nil {
		t.Fatal(err)
	}
	token, id := newID(), newID()
	raw, err := requester.signEnvelope("resync", id, snapshotRequest{Confirm: token})
	if err != nil {
		t.Fatal(err)
	}
	if err = peer.BroadcastSync(id, raw); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(3 * time.Second)
	for {
		select {
		case reply := <-replies:
			if reply == token {
				return
			}
		case <-deadline:
			t.Fatal("the elected publisher did not echo the requested token")
		}
	}
}

func TestReelectedPublisherStartsAfterEveryPreviouslyAdvertisedBaseline(t *testing.T) {
	r := openRegressionRuntime(t, NewManager(t.TempDir()), "publisher", time.Unix(1_700_000_000, 0))
	defer r.Close()
	r.EnableMesh("publisher")
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, old := range []uint64{0, 3} {
		r.Node.ResetSequence(old)
		if got := r.establishLeaderStream(); got != old {
			t.Fatalf("current baseline = %d, want %d", got, old)
		}
		r.streamLeader = "another-leader"
		r.Node.ResetStream(r.streamLeader, 0)
		if got := r.establishLeaderStream(); got != old+1 || r.Node.LastSequence() != got {
			t.Fatalf("re-election reused a previous baseline: old %d new %d", old, got)
		}
	}
}
