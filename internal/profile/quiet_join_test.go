package profile

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fishcome/internal/mesh"
)

// Relay both directions, filtering only complete unordered application messages
// emitted by the follower. Election, heartbeats and the Runtime inbox stay live.
func connectQuietPeers(t *testing.T, leader, follower *Runtime, drop func(string) bool) {
	t.Helper()
	server, toLeader := net.Pipe()
	client, fromFollower := net.Pipe()
	var workers sync.WaitGroup
	workers.Add(2)
	go func() {
		defer workers.Done()
		_, _ = io.Copy(fromFollower, toLeader)
	}()
	go func() {
		defer workers.Done()
		for {
			frame, err := mesh.ReadFrame(fromFollower)
			if err != nil {
				return
			}
			if frame.Kind == mesh.KindSync {
				// A sync payload consists of sequence, ID length, ID and JSON.
				p := frame.Payload
				if len(p) < 10 {
					t.Error("short sync frame from follower")
					return
				}
				start := 10 + int(binary.BigEndian.Uint16(p[8:10]))
				var envelope struct{ Kind string }
				if start > len(p) || json.Unmarshal(p[start:], &envelope) != nil {
					t.Error("invalid sync envelope from follower")
					return
				}
				if drop(envelope.Kind) {
					continue
				}
			}
			if mesh.WriteFrame(toLeader, frame) != nil {
				return
			}
		}
	}()
	t.Cleanup(func() {
		server.Close()
		client.Close()
		toLeader.Close()
		fromFollower.Close()
		workers.Wait()
	})
	attached := make(chan error, 1)
	go func() { attached <- leader.Node.Attach(context.Background(), mesh.NewConn(server)) }()
	if err := follower.Node.Attach(context.Background(), mesh.NewConn(client)); err != nil {
		t.Fatal(err)
	}
	if err := <-attached; err != nil {
		t.Fatal(err)
	}
}

func TestQuietLeaderRecoversFollowerChatAfterLostJoin(t *testing.T) {
	now := time.UnixMilli(1796000000000)
	manager := NewManager(t.TempDir())
	leader := openRegressionRuntime(t, manager, "leader", now)
	follower := openRegressionRuntime(t, manager, "follower", now)
	leader.EnableMesh("")
	follower.EnableMesh("")
	leader.Node.SetOnline(true)

	var armed atomic.Bool
	var chats, joins, resyncs atomic.Int32
	connectQuietPeers(t, leader, follower, func(kind string) bool {
		if !armed.Load() {
			return false
		}
		switch kind {
		case "chat":
			return chats.Add(1) == 1
		case "join":
			return joins.Add(1) == 1
		case "resync":
			resyncs.Add(1)
		}
		return false
	})
	waitRegressionMesh(t, func() bool {
		follower.mu.Lock()
		defer follower.mu.Unlock()
		return follower.streamLeader == leader.nodeID && len(follower.World.Roots) == 2
	})
	armed.Store(true)
	const body = "quiet link recovered my chat"
	if err := follower.SubmitChat(body, "follower"); err != nil {
		t.Fatal(err)
	}
	waitRegressionMesh(t, func() bool { return chats.Load() == 1 })
	leader.mu.Lock()
	err := leader.broadcastSnapshot("snapshot")
	leader.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	waitRegressionMesh(t, func() bool { return joins.Load() >= 1 })
	// The first repair request was lost. No more user or simulation updates
	// will occur. The leader must learn the chat and confirm a complete world.
	waitRegressionMesh(t, func() bool {
		leader.mu.Lock()
		revision := leader.TopologyRev
		hasChat := false
		for _, chat := range leader.World.Chats {
			if chat.Body.Text == body {
				hasChat = true
				break
			}
		}
		leader.mu.Unlock()
		follower.mu.Lock()
		defer follower.mu.Unlock()
		pending, _, _ := follower.Node.NeedsResync()
		return hasChat && follower.streamRevision == revision && !pending
	})
	joinCount, resyncCount := joins.Load(), resyncs.Load()
	time.Sleep(mesh.LeaseTTL + time.Second)
	if joins.Load() != joinCount || resyncs.Load() != resyncCount {
		t.Fatalf("repair continued after the complete snapshot: joins %d -> %d, resyncs %d -> %d",
			joinCount, joins.Load(), resyncCount, resyncs.Load())
	}
}

func TestQueuedHeartbeatDoesNotRestartConfirmedRecovery(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	manager := NewManager(t.TempDir())
	leader := openRegressionRuntime(t, manager, "leader", now)
	follower := openRegressionRuntime(t, manager, "follower", now)
	if err := leader.mergeRemote(follower.World, follower.Archives); err != nil {
		t.Fatal(err)
	}
	requests := make(chan string, 16)
	peer := mesh.NewNode(mesh.Config{ID: leader.nodeID, Online: true, OnSync: func(d mesh.Delta) {
		var envelope struct {
			Kind string
			Body snapshotRequest
		}
		if json.Unmarshal(d.Payload, &envelope) == nil && envelope.Kind == "resync" {
			requests <- envelope.Body.Confirm
		}
	}})
	defer peer.Close()
	follower.EnableMesh("")
	attachSnapshotPeer(t, follower.Node, peer)
	waitRegressionMesh(t, func() bool { return follower.Node.Leader() == leader.nodeID })
	data := encodeSnapshotSave(t, leader.save())
	ordinary := ""
	announcement := signedSnapshot(t, leader, meshSnapshot{Data: data, Seq: 1, ReplyTo: &ordinary})
	if err := peer.BroadcastSync(announcement.d.ID, announcement.d.Payload); err != nil {
		t.Fatal(err)
	}
	token := takeSnapshotRequest(t, requests)
	reply := signedSnapshot(t, leader, meshSnapshot{Data: data, Seq: 1, ReplyTo: &token})
	// The retry becomes due while the matching reply waits in the inbox.
	follower.mu.Lock()
	follower.meshInbox <- reply
	follower.meshResync.signal(meshRetry)
	follower.mu.Unlock()
	waitRegressionMesh(t, func() bool {
		follower.mu.Lock()
		defer follower.mu.Unlock()
		return follower.streamLeader == leader.nodeID && follower.appliedStepSeq == 1
	})
	timer := time.NewTimer(mesh.LeaseTTL)
	defer timer.Stop()
	for {
		select {
		case next := <-requests:
			if next != token {
				t.Fatal("the queued heartbeat started a new recovery after the snapshot was installed")
			}
		case <-timer.C:
			follower.mu.Lock()
			defer follower.mu.Unlock()
			pending, _, _ := follower.Node.NeedsResync()
			if follower.snapshotConfirm != nil || pending {
				t.Fatal("the confirmed stream still needs a snapshot")
			}
			return
		}
	}
}
