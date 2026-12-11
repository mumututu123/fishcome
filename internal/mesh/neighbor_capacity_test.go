package mesh

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

// Send current adjacency on each direct link and wait for the receiver to
// process it before advancing the repair cycle or the test clock.
func advertiseCapacityNeighbors(t *testing.T, nodes ...*Node) {
	t.Helper()
	sent := make(map[string]time.Time, len(nodes))
	for _, n := range nodes {
		sent[n.cfg.ID] = n.cfg.Now()
		n.advertisePeers()
	}
	for _, n := range nodes {
		eventually(t, time.Second, func() bool {
			n.mu.Lock()
			defer n.mu.Unlock()
			for id, p := range n.peers {
				at, sentHere := sent[id]
				if sentHere && (p.report.received.IsZero() || p.report.info.At.Before(at)) {
					return false
				}
			}
			return true
		})
	}
}

func TestUnderconnectedNodeCanRecoverWhenEveryNonNeighborIsFull(t *testing.T) {
	const count = 10
	var nodes [count]*Node
	for i := range nodes {
		var node *Node
		server := httptest.NewServer(Transport{OnConnect: func(c *Conn) {
			_ = node.Attach(context.Background(), c)
		}}.Handler(http.NotFoundHandler()))
		t.Cleanup(server.Close)
		node = NewNode(Config{ID: fmt.Sprint(i), Addr: server.Listener.Addr().String(),
			Online: true, LeaseTTL: time.Hour, HeartbeatInterval: time.Hour,
		})
		nodes[i] = node
		t.Cleanup(node.Close)
	}
	// A nine-node clique loses three edges; node 9 is already adjacent to
	// every endpoint of those edges, including the only other free slot.
	for i := 0; i < 9; i++ {
		for j := i + 1; j < 9; j++ {
			if i == 0 && j == 1 || i == 2 && j == 3 || i == 3 && j == 4 {
				continue
			}
			connectNodes(t, nodes[i], nodes[j])
		}
	}
	for i := 0; i < 5; i++ {
		connectNodes(t, nodes[9], nodes[i])
	}
	healthy := func() bool {
		for _, n := range nodes {
			if d := n.Degree(); d < MinDegree || d > MaxDegree {
				return false
			}
		}
		return true
	}
	// Drive complete and current discovery to exclude scheduling and sampling
	// as causes. Each pass gives every node an opportunity to repair.
	for round := 0; round < count && !healthy(); round++ {
		advertiseCapacityNeighbors(t, nodes[:]...)
		for _, n := range nodes {
			for _, other := range nodes {
				n.Discover(other.selfInfo())
			}
			n.replenish()
		}
	}
	if !healthy() {
		var degrees []int
		for _, n := range nodes {
			degrees = append(degrees, n.Degree())
		}
		t.Fatalf("fresh discovery could not restore neighbor counts: %v; require all in [%d,%d]", degrees, MinDegree, MaxDegree)
	}
}

func TestFullNodeKeepsItsNeighborsUntilRepairIsAcknowledged(t *testing.T) {
	const lease = time.Minute
	var clock atomic.Int64
	clock.Store(time.Now().UnixMilli())
	newNode := func(id string) *Node {
		n := NewNode(Config{ID: id, Addr: id, MinDegree: 2, MaxDegree: 3,
			LeaseTTL: lease, HeartbeatInterval: time.Hour,
			Now: func() time.Time { return time.UnixMilli(clock.Load()) },
		})
		t.Cleanup(n.Close)
		return n
	}
	full, shared := newNode("full"), newNode("shared")
	requester, a, b := newNode("requester"), newNode("a"), newNode("b")
	connectNodes(t, full, shared)
	connectNodes(t, full, a)
	connectNodes(t, full, b)
	connectNodes(t, shared, requester)
	connectNodes(t, shared, a)
	connectNodes(t, a, b)
	clock.Add(1)
	advertiseCapacityNeighbors(t, full, shared, a)
	checkNeighbors := func(want ...string) {
		t.Helper()
		got := full.Neighbors()
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) || full.selfInfo().Degree > full.cfg.MaxDegree {
			t.Fatalf("neighbors %v (advertised degree %d), want %v", got, full.selfInfo().Degree, want)
		}
	}
	startHandshake := func(hello PeerInfo, repairID string) (*Conn, <-chan error) {
		t.Helper()
		x, y := net.Pipe()
		outcome := make(chan error, 1)
		go func() { outcome <- full.attach(context.Background(), NewConn(x), repairID) }()
		remote := NewConn(y)
		t.Cleanup(func() { remote.Close(); remote.Wait() })
		if f, err := remote.Read(); err != nil || f.Kind != KindHello {
			t.Fatalf("missing hello: %v", err)
		}
		if !remote.TrySend(jsonFrame(KindHello, hello)) {
			t.Fatal("failed to send hello")
		}
		return remote, outcome
	}
	reject := func(reason string, hello PeerInfo, repairID string) {
		t.Helper()
		remote, outcome := startHandshake(hello, repairID)
		if f, err := remote.Read(); err == nil {
			t.Fatalf("%s admitted a replacement (frame %v)", reason, f.Kind)
		}
		if <-outcome == nil {
			t.Fatalf("%s completed a replacement", reason)
		}
		checkNeighbors("a", "b", "shared")
	}
	hello := requester.selfInfo()
	reject("unsolicited connection", hello, "")
	reject("different dial target", hello, "unknown-id")
	legacy := hello
	legacy.Neighbors = nil
	reject("legacy peer without neighbor list", legacy, legacy.ID)
	unknown := hello
	unknown.Neighbors = []string{"unknown-neighbor"}
	reject("no known shared neighbor", unknown, unknown.ID)
	oneSided := hello
	oneSided.Neighbors = []string{a.cfg.ID}
	reject("only the requester reports the other surplus neighbor", oneSided, oneSided.ID)
	duplicate := hello
	duplicate.ID = a.cfg.ID
	reject("already connected peer", duplicate, duplicate.ID)
	clock.Add((2 * lease).Milliseconds())
	reject("expired shared-neighbor degree", requester.selfInfo(), requester.cfg.ID)
	advertiseCapacityNeighbors(t, full, shared, a)
	for _, disconnect := range []bool{true, false} {
		remote, outcome := startHandshake(requester.selfInfo(), requester.cfg.ID)
		if f, err := remote.Read(); err != nil || f.Kind != KindAck {
			t.Fatalf("missing admission acknowledgement: %v", err)
		}
		checkNeighbors("a", "b", "shared")
		if disconnect {
			reject("duplicate pending connection", requester.selfInfo(), requester.cfg.ID)
			second := requester.selfInfo()
			second.ID = "second-requester"
			reject("another repair while a slot is reserved", second, second.ID)
			remote.Close()
			if <-outcome == nil {
				t.Fatal("the incomplete handshake succeeded")
			}
			checkNeighbors("a", "b", "shared")
			continue
		}
		if !remote.TrySend(Frame{Kind: KindAck}) {
			t.Fatal("failed to confirm admission")
		}
		if err := <-outcome; err != nil {
			t.Fatal(err)
		}
		checkNeighbors("a", "b", "requester")
		eventually(t, time.Second, func() bool {
			return shared.Degree() == shared.cfg.MinDegree && slices.Contains(shared.Neighbors(), requester.cfg.ID)
		})
	}
}
