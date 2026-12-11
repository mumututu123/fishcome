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
	link := attachSnapshotPeer(t, follower.Node, peer)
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
		msg := signedSnapshot(t, leader, meshSnapshot{Data: data, Seq: seq, ReplyTo: replyTo})
		follower.mu.Lock()
		defer follower.mu.Unlock()
		if err := follower.receiveMesh(msg); err != nil {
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
	// This first persisted step includes the follower's branch records copied above.
	rawStep, err := leader.persist(true, false)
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
	install(1, zipped, &ordinary)
	initialToken := takeSnapshotRequest(t, requests)
	install(1, zipped, &initialToken)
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
	current := encodeSnapshotSave(t, leader.save())
	// Sequence and topology revision can advance independently. Model an older
	// clock at the same sender revision, so revision alone cannot settle these
	// confirmations. A legacy branch merge must then advance beyond this revision.
	var older runtimeSave
	if err := decodeRuntimeSave(rawSave, &older); err != nil {
		t.Fatal(err)
	}
	older.Revision = leader.TopologyRev
	older.Checkpoint.World.Participants[leader.Identity.Actor] = "earlier nickname"
	ambiguous := encodeSnapshotSave(t, older)
	for _, confirmedSeq := range []uint64{3, 1} {
		install(3, current, &ordinary) // Sequence 3 is known only from a snapshot.
		for len(requests) > 0 {
			<-requests
		}
		rejected := signedSnapshot(t, leader, meshSnapshot{Data: ambiguous, Seq: 1, ReplyTo: &ordinary})
		requireNoSnapshotEffects(t, follower, leader.Identity.Actor, rejected)
		if len(follower.Node.History(2, 2)) != 0 {
			t.Fatal("a possible new term must not replay the old term's step 2")
		}
		token := takeSnapshotRequest(t, requests)
		install(1, ambiguous, &ordinary) // A different, already in-flight ordinary snapshot.
		otherRequest := "other-request"
		install(1, ambiguous, &otherRequest)
		// An unrelated reply at the already-applied sequence is not an
		// answer to our pending confirmation either.
		requireNoSnapshotEffects(t, follower, leader.Identity.Actor,
			signedSnapshot(t, leader, meshSnapshot{Data: current, Seq: 3, ReplyTo: &otherRequest}))
		follower.mu.Lock()
		retained := follower.appliedStepSeq == 3 && follower.World.Tick == leader.World.Tick
		follower.mu.Unlock()
		if !retained {
			t.Fatal("a snapshot unrelated to our request rewound the live world")
		}
		if token == "" || (confirmedSeq == 3 && takeSnapshotRequest(t, requests) != token) {
			t.Fatal("a lost reply must be retried with the same confirmation token")
		}
		wantTick, reply := leader.World.Tick, current
		if confirmedSeq == 1 {
			wantTick, reply = now.UnixMilli(), ambiguous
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
	assertLegacyPending := func() {
		t.Helper()
		follower.mu.Lock()
		defer follower.mu.Unlock()
		if follower.appliedStepSeq != 3 || follower.World.Tick != leader.World.Tick || follower.snapshotConfirm == nil {
			t.Fatalf("legacy rollback must keep seq=3 tick=%d pending a newer revision, got seq=%d tick=%d pending=%t",
				leader.World.Tick, follower.appliedStepSeq, follower.World.Tick, follower.snapshotConfirm != nil)
		}
	}
	// A delayed lower revision can be the only traffic from a quiet publisher.
	install(1, zipped, nil)
	assertLegacyPending()
	var join mesh.Delta
	select {
	case join = <-joins:
	case <-time.After(5 * time.Second):
		t.Fatal("no branch exchange with the legacy leader")
	}
	install(1, zipped, nil)
	assertLegacyPending()

	var envelope struct{ Body meshSnapshot }
	if err := json.Unmarshal(join.Payload, &envelope); err != nil {
		t.Fatal(err)
	}
	branch, err := sim.DecodeMeshDeltaGzip(envelope.Body.Data)
	if err != nil {
		t.Fatal(err)
	}
	var incoming runtimeSave
	if err := decodeRuntimeSave(branch, &incoming); err != nil {
		t.Fatal(err)
	}
	if err := leader.restore(older); err != nil {
		t.Fatal(err)
	}
	if err := leader.mergeRemote(incoming.Checkpoint.World, incoming.Checkpoint.Archives); err != nil {
		t.Fatal(err)
	}
	if leader.TopologyRev <= older.Revision {
		t.Fatal("processing a legacy join must advance the sender revision")
	}
	merged := leader.save()
	stale := merged
	stale.Revision = older.Revision
	// Isolate the revision check: both payloads contain the complete merged
	// world, but only the one with a newer revision confirms our join.
	install(1, encodeSnapshotSave(t, stale), nil)
	assertLegacyPending()
	payload := encodeSnapshotSave(t, merged)
	install(1, payload, nil)
	follower.mu.Lock()
	baseline, tick, waiting := follower.appliedStepSeq, follower.World.Tick, follower.snapshotConfirm != nil
	follower.mu.Unlock()
	if waiting || baseline != 1 || tick != leader.World.Tick {
		t.Fatalf("legacy join failed to restore a common baseline: follower seq=%d sender revision=%d", baseline, leader.TopologyRev)
	}

	send := func(t *testing.T, kind string, body any) {
		t.Helper()
		id := newID()
		raw, err := leader.signEnvelope(kind, id, body)
		if err != nil {
			t.Fatal(err)
		}
		if err := peer.BroadcastSync(id, raw); err != nil {
			t.Fatal(err)
		}
	}
	waitForInbox := func(t *testing.T) {
		t.Helper()
		// A signed nickname on the same pipe proves the preceding message has
		// passed the inbox, even when the receiver correctly ignores it.
		nick := newID()[:12]
		send(t, "nick", nick)
		waitRegressionMesh(t, func() bool {
			follower.mu.Lock()
			defer follower.mu.Unlock()
			return follower.World.Participants[leader.Identity.Actor] == nick
		})
	}
	deliver := func(t *testing.T, snapshot meshSnapshot) {
		t.Helper()
		send(t, "snapshot", snapshot)
		waitForInbox(t)
	}
	t.Run("late high snapshot after legacy rollback", func(t *testing.T) {
		deliver(t, meshSnapshot{Data: current, Seq: 3})
		follower.mu.Lock()
		defer follower.mu.Unlock()
		if follower.appliedStepSeq != baseline || follower.World.Tick != tick {
			t.Fatalf("old snapshot replaced the confirmed baseline: got seq=%d tick=%d, want seq=%d tick=%d",
				follower.appliedStepSeq, follower.World.Tick, baseline, tick)
		}
	})
	t.Run("same publisher after disconnection", func(t *testing.T) {
		install(3, payload, &ordinary)
		if got := follower.Node.LastSequence(); got != 3 {
			t.Fatalf("baseline before disconnect = %d, want 3", got)
		}
		if err := link.Close(); err != nil {
			t.Fatal(err)
		}
		waitRegressionMesh(t, func() bool { return follower.Node.Degree() == 0 && peer.Degree() == 0 })
		if err := follower.Advance(now, false, 0); err != nil {
			t.Fatal(err)
		}
		attachSnapshotPeer(t, follower.Node, peer)
		waitRegressionMesh(t, func() bool { return follower.Node.Leader() == leader.nodeID })
		advanceAndSend := func(seq uint64) {
			t.Helper()
			leader.World.Step(leader.World.Tick + 500)
			raw, err := leader.persist(false, false)
			if err != nil {
				t.Fatal(err)
			}
			if seq == 4 {
				follower.mu.Lock()
				saved := *follower.World
				err := sim.ApplyStepDelta(&saved, raw)
				follower.mu.Unlock()
				if err != nil {
					t.Fatalf("first step must also fit the prior connection's world: %v", err)
				}
			}
			zip, err := sim.EncodeMeshDeltaGzip(raw)
			if err != nil {
				t.Fatal(err)
			}
			id := newID()
			wire, err := leader.signedStep(id, seq, zip)
			if err != nil {
				t.Fatal(err)
			}
			if err := peer.BroadcastDelta(id, seq, wire); err != nil {
				t.Fatal(err)
			}
		}
		// A valid contiguous step reaches the inbox before Advance observes
		// the returning leader. The previous connection's baseline is stale.
		advanceAndSend(4)
		waitForInbox(t)
		follower.mu.Lock()
		beforeSeq, beforeTick, pending := follower.appliedStepSeq, follower.World.Tick, follower.snapshotConfirm != nil
		follower.mu.Unlock()
		if beforeSeq != 3 || beforeTick != tick || !pending {
			t.Fatalf("step before reconnect confirmation: got seq=%d tick=%d pending=%t, want seq=3 tick=%d pending=true", beforeSeq, beforeTick, pending, tick)
		}
		// Same sender, revision and world. Neither a new connection nor the
		// packet's valid signature establishes that its lower sequence is current.
		deliver(t, meshSnapshot{Data: payload, Seq: 1, ReplyTo: &ordinary})
		follower.mu.Lock()
		got, confirmation := follower.appliedStepSeq, follower.snapshotConfirm
		follower.mu.Unlock()
		if got != 3 || confirmation == nil {
			t.Fatalf("uncorrelated snapshot after reconnect: got seq=%d confirm=%t, want seq=3 and confirmation", got, confirmation != nil)
		}
		var requestToken string
		deadline := time.After(5 * time.Second)
		for requestToken != confirmation.token {
			select {
			case requestToken = <-requests:
			case <-deadline:
				t.Fatal("returning publisher did not receive a fresh confirmation request")
			}
		}
		send(t, "snapshot", meshSnapshot{Data: encodeSnapshotSave(t, leader.save()), Seq: 4, ReplyTo: &requestToken})
		advanceAndSend(5)
		waitRegressionMesh(t, func() bool {
			follower.mu.Lock()
			defer follower.mu.Unlock()
			return follower.appliedStepSeq == 5 && follower.World.Tick == tick+1000
		})
	})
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
