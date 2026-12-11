package mesh

import (
	"context"
	"fmt"
	"net"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDedupTwoGenerationsNeverEvictEarly(t *testing.T) {
	now := time.Unix(1000, 0)
	cache := NewDedupCache(120*time.Second, func() time.Time { return now })
	if cache.Seen("first") || !cache.Seen("first") {
		t.Fatal("first observation was not recorded")
	}
	now = now.Add(119 * time.Second)
	if cache.Seen("late") {
		t.Fatal("new ID treated as duplicate")
	}
	now = now.Add(time.Second)
	if !cache.Seen("first") || !cache.Seen("late") {
		t.Fatal("rotation evicted a live ID")
	}
	now = now.Add(119 * time.Second)
	if !cache.Seen("late") {
		t.Fatal("late ID evicted within TTL")
	}
	now = now.Add(time.Second)
	if cache.Seen("first") || cache.Seen("late") {
		t.Fatal("expired IDs retained beyond two generations")
	}
	now = now.Add(360 * time.Second)
	if cache.Seen("late") {
		t.Fatal("idle rotations retained an expired ID")
	}
}

func TestElectionIgnoresOfflineAndExpiresLeader(t *testing.T) {
	start := time.Unix(1000, 0)
	e := NewElection(3 * time.Second)
	e.Observe(Heartbeat{NodeID: "a", Online: false, LeaseEpoch: 1, At: start})
	e.Observe(Heartbeat{NodeID: "b", Online: true, LeaseEpoch: 1, At: start})
	e.Observe(Heartbeat{NodeID: "c", Online: true, LeaseEpoch: 1, At: start})
	if got := e.Leader(start); got != "b" {
		t.Fatalf("leader = %q want b", got)
	}
	e.Observe(Heartbeat{NodeID: "c", Online: true, LeaseEpoch: 1, At: start.Add(2 * time.Second)})
	if got := e.Leader(start.Add(3 * time.Second)); got != "c" {
		t.Fatalf("leader after expiry = %q want c", got)
	}
	e.Observe(Heartbeat{NodeID: "b", Online: true, LeaseEpoch: 1, At: start})
	if got := e.Leader(start.Add(3 * time.Second)); got != "c" {
		t.Fatalf("stale relay revived b: %q", got)
	}
}

func connectNodes(t *testing.T, a, b *Node) {
	t.Helper()
	x, y := net.Pipe()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- b.Attach(ctx, NewConn(y)) }()
	if err := a.Attach(ctx, NewConn(x)); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func eventually(t *testing.T, timeout time.Duration, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if check() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !check() {
		t.Fatal("condition did not become true")
	}
}

func TestGossipPullRepairFillsGapInOrder(t *testing.T) {
	a := NewNode(Config{ID: "a"})
	defer a.Close()
	delivered := make(chan uint64, 4)
	b := NewNode(Config{ID: "b", OnDelta: func(d Delta) { delivered <- d.Seq }})
	defer b.Close()
	if err := a.BroadcastDelta("one", 1, []byte("first")); err != nil {
		t.Fatal(err)
	}
	if err := a.BroadcastDelta("two", 2, []byte("second")); err != nil {
		t.Fatal(err)
	}
	connectNodes(t, a, b)
	if err := a.BroadcastDelta("three", 3, []byte("third")); err != nil {
		t.Fatal(err)
	}
	eventually(t, time.Second, func() bool { return b.LastSequence() == 3 })
	for want := uint64(1); want <= 3; want++ {
		select {
		case got := <-delivered:
			if got != want {
				t.Fatalf("consumer received sequence %d, want %d", got, want)
			}
		case <-time.After(time.Second):
			t.Fatalf("consumer never received sequence %d", want)
		}
	}
	var got []string
	for _, d := range b.History(1, 3) {
		got = append(got, string(d.Payload))
	}
	if want := []string{"first", "second", "third"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("repair history = %v want %v", got, want)
	}
	if err := a.BroadcastDelta("two", 2, []byte("duplicate")); err != nil {
		t.Fatal(err)
	}
	if got := string(b.History(2, 2)[0].Payload); got != "second" {
		t.Fatalf("duplicate replaced history: %q", got)
	}
	select {
	case seq := <-delivered:
		t.Fatalf("duplicate delivered to consumer: %d", seq)
	default:
	}
}

func TestGossipHistoryIsBoundedToRecentSequences(t *testing.T) {
	n := NewNode(Config{ID: "a"})
	defer n.Close()
	for seq := uint64(1); seq <= 300; seq++ {
		if err := n.BroadcastDelta(fmt.Sprintf("id-%d", seq), seq, []byte("delta")); err != nil {
			t.Fatal(err)
		}
	}
	history := n.History(1, 300)
	if len(history) != HistorySize || history[0].Seq != 45 || history[len(history)-1].Seq != 300 {
		t.Fatalf("invalid bounded history: %d entries", len(history))
	}
}

func TestGossipReplenishSkipsFullPeer(t *testing.T) {
	contacted := make(chan string, 10)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	n := NewNode(Config{
		ID: "a", MinDegree: 1, MaxDegree: 2, HeartbeatInterval: 20 * time.Millisecond,
		Dial: func(_ context.Context, p PeerInfo) (*Conn, error) {
			contacted <- p.ID
			cancel()
			return nil, context.Canceled
		},
	})
	defer n.Close()
	n.Discover(PeerInfo{ID: "full", Addr: "full", Degree: 2, At: time.Now()})
	n.Discover(PeerInfo{ID: "free", Addr: "free", Degree: 1, At: time.Now()})
	select {
	case id := <-contacted:
		if id != "free" {
			t.Fatalf("dialed %s, want free", id)
		}
	case <-time.After(time.Second):
		t.Fatal("did not replenish")
	}
	<-ctx.Done()
}

func TestGossipOnlineLeaseFailoverAcrossMesh(t *testing.T) {
	cfg := func(id string, online bool) Config {
		return Config{ID: id, Online: online, LeaseTTL: 180 * time.Millisecond, HeartbeatInterval: 20 * time.Millisecond}
	}
	a, b, c, d := NewNode(cfg("a", false)), NewNode(cfg("b", true)), NewNode(cfg("c", true)), NewNode(cfg("d", true))
	defer a.Close()
	defer b.Close()
	defer c.Close()
	defer d.Close()
	connectNodes(t, a, b)
	connectNodes(t, b, c)
	connectNodes(t, c, d)
	eventually(t, time.Second, func() bool { return a.Leader() == "b" && b.Leader() == "b" && c.Leader() == "b" && d.Leader() == "b" })
	b.Close()
	eventually(t, time.Second, func() bool { return c.Leader() == "c" && d.Leader() == "c" })
	if a.IsLeader() {
		t.Fatal("offline daemon claimed leadership")
	}
}

func TestGossipSlowDiscoveryDoesNotExpireOnlineLeader(t *testing.T) {
	cfg := Config{ID: "a", Online: true, LeaseTTL: 120 * time.Millisecond, HeartbeatInterval: 40 * time.Millisecond,
		Dial: func(ctx context.Context, _ PeerInfo) (*Conn, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		},
	}
	a := NewNode(cfg)
	defer a.Close()
	b := NewNode(Config{ID: "b", Online: true, LeaseTTL: cfg.LeaseTTL, HeartbeatInterval: cfg.HeartbeatInterval})
	defer b.Close()
	connectNodes(t, a, b)
	eventually(t, time.Second, func() bool { return b.Leader() == "a" })
	// At least six unreachable advertised peers keep the dialer busy for
	// longer than a lease. Heartbeats must not share its blocking loop.
	for _, id := range []string{"c", "d", "e", "f", "g", "h", "i", "j"} {
		a.Discover(PeerInfo{ID: id, Addr: id, At: time.Now()})
	}
	until := time.Now().Add(250 * time.Millisecond)
	for time.Now().Before(until) {
		if b.Leader() != "a" {
			t.Fatal("a slow dial caused the online leader to expire")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestGossipRejectsConnectionWhenRemoteFull(t *testing.T) {
	a := NewNode(Config{ID: "a", MinDegree: 1, MaxDegree: 1})
	defer a.Close()
	b := NewNode(Config{ID: "b"})
	defer b.Close()
	c := NewNode(Config{ID: "c"})
	defer c.Close()
	connectNodes(t, a, b)
	x, y := net.Pipe()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- a.Attach(ctx, NewConn(x)) }()
	err := c.Attach(ctx, NewConn(y))
	if remoteErr := <-result; remoteErr == nil || err == nil {
		t.Fatalf("one side accepted an over-capacity connection: c=%v a=%v", err, remoteErr)
	}
	if a.Degree() != 1 || c.Degree() != 0 {
		t.Fatal("rejected connection occupied a degree slot")
	}
}

func TestGossipHelloAloneDoesNotAdmitPeer(t *testing.T) {
	n := NewNode(Config{ID: "a"})
	defer n.Close()
	a, b := net.Pipe()
	peer := NewConn(b)
	defer func() { peer.Close(); peer.Wait() }()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- n.Attach(ctx, NewConn(a)) }()
	f, err := peer.Read()
	if err != nil || f.Kind != KindHello {
		t.Fatalf("did not receive hello: %v", err)
	}
	if !peer.TrySend(jsonFrame(KindHello, PeerInfo{ID: "b", At: time.Now()})) {
		t.Fatal("failed to send hello")
	}
	// A remote peer can report its identity and still reject admission.
	// No usable connection should be returned before the remote accepts it.
	select {
	case err := <-result:
		t.Fatalf("attach returned before admission: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
	peer.Close()
	if err := <-result; err == nil {
		t.Fatal("rejected hello was treated as accepted")
	}
	if n.Degree() != 0 {
		t.Fatal("rejected handshake occupied an active slot")
	}
}

func TestGossipLeaderLeaseDoesNotRequireSynchronizedClocks(t *testing.T) {
	const ttl = 150 * time.Millisecond
	a := NewNode(Config{ID: "a", Online: true, LeaseTTL: ttl,
		Now: func() time.Time { return time.Now().Add(time.Minute) }})
	defer a.Close()
	b := NewNode(Config{ID: "b", Online: true, LeaseTTL: ttl})
	defer b.Close()
	connectNodes(t, a, b)
	eventually(t, time.Second, func() bool { return a.Leader() == "a" && b.Leader() == "a" })
	a.Close()
	eventually(t, time.Second, func() bool { return b.Leader() == "b" })
}

func TestGossipSilentConnectionReleasesDegreeSlot(t *testing.T) {
	n := NewNode(Config{ID: "a", Online: true, LeaseTTL: 100 * time.Millisecond, HeartbeatInterval: 20 * time.Millisecond})
	defer n.Close()
	a, b := net.Pipe()
	remote := NewConn(b)
	defer func() { remote.Close(); remote.Wait() }()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- n.Attach(ctx, NewConn(a)) }()
	if _, err := remote.Read(); err != nil {
		t.Fatal(err)
	}
	remote.TrySend(jsonFrame(KindHello, PeerInfo{ID: "b", At: time.Now()}))
	if f, err := remote.Read(); err != nil || f.Kind != KindAck {
		t.Fatalf("admission: %+v %v", f, err)
	}
	remote.TrySend(Frame{Kind: KindAck})
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	if n.Degree() != 1 {
		t.Fatal("connection not established")
	}
	// The other end stays connected but stops transmitting. The vacant mesh
	// slot must be released without waiting for the OS TCP keepalive timeout.
	eventually(t, 300*time.Millisecond, func() bool { return n.Degree() == 0 })
}

func TestGossipLateJoinPastHistoryWindowDoesNotStall(t *testing.T) {
	for _, resync := range []bool{false, true} {
		t.Run(fmt.Sprintf("resync=%v", resync), func(t *testing.T) {
			a := NewNode(Config{ID: "a"})
			defer a.Close()
			delivered := make(chan uint64, 4)
			requests := make(chan [2]uint64, 4)
			cfg := Config{ID: "b", OnDelta: func(d Delta) { delivered <- d.Seq }}
			if resync {
				cfg.OnResync = func(expected, available uint64) { requests <- [2]uint64{expected, available} }
			}
			b := NewNode(cfg)
			defer b.Close()
			for seq := uint64(1); seq <= HistorySize; seq++ {
				if err := a.BroadcastDelta(fmt.Sprint(seq), seq, nil); err != nil {
					t.Fatal(err)
				}
			}
			connectNodes(t, a, b)
			for seq := uint64(HistorySize + 1); seq <= HistorySize+2; seq++ {
				if err := a.BroadcastDelta(fmt.Sprint(seq), seq, nil); err != nil {
					t.Fatal(err)
				}
			}
			if resync {
				select {
				case request := <-requests:
					if request != [2]uint64{1, HistorySize + 1} {
						t.Fatalf("resync=%v", request)
					}
				case <-time.After(time.Second):
					t.Fatal("missing resync notification")
				}
			} else {
				eventually(t, time.Second, func() bool {
					pending, exp, avail := b.NeedsResync()
					return pending && exp == 1 && avail >= HistorySize+1
				})
			}
			eventually(t, time.Second, func() bool { return len(b.History(HistorySize+1, HistorySize+2)) == 2 })
			if b.LastSequence() != 0 {
				t.Fatal("advanced before snapshot")
			}
			b.ResetSequence(HistorySize)
			if pending, _, _ := b.NeedsResync(); pending {
				t.Fatal("resync still pending after ResetSequence")
			}
			for want := uint64(HistorySize + 1); want <= HistorySize+2; want++ {
				select {
				case got := <-delivered:
					if got != want {
						t.Fatalf("delivered %d want %d", got, want)
					}
				case <-time.After(time.Second):
					t.Fatal("late join stalled")
				}
			}
			select {
			case req := <-requests:
				t.Fatalf("duplicate resync %v", req)
			default:
			}
		})
	}
}

func TestGossipDiscoveryUsesReceiverClock(t *testing.T) {
	now := time.Unix(1000, 0)
	n := NewNode(Config{ID: "a", Now: func() time.Time { return now }, HeartbeatInterval: time.Hour})
	defer n.Close()
	old := PeerInfo{ID: "b", Addr: "b", At: now.Add(-time.Hour)}
	n.Discover(old)
	if got, ok := n.candidate(); !ok || got.ID != "b" {
		t.Fatalf("skewed peer unavailable: %v %v", got, ok)
	}
	now = now.Add(2 * LeaseTTL)
	n.Discover(old)
	if _, ok := n.candidate(); ok {
		t.Fatal("duplicate advertisement renewed lease")
	}
	old.At = old.At.Add(time.Second)
	n.Discover(old)
	if _, ok := n.candidate(); !ok {
		t.Fatal("new advertisement did not renew lease")
	}
}

func TestGossipPrunesExpiredMembership(t *testing.T) {
	now := time.Unix(1000, 0)
	n := NewNode(Config{ID: "a", Now: func() time.Time { return now }, HeartbeatInterval: time.Hour})
	defer n.Close()
	for i := 0; i < 100; i++ {
		id := fmt.Sprint(i)
		n.Discover(PeerInfo{ID: id, Addr: id, At: now.Add(time.Hour)})
		n.election.observeAt(Heartbeat{NodeID: id, Online: true, At: now.Add(time.Hour)}, now)
	}
	now = now.Add(4*LeaseTTL + 2*DedupTTL)
	n.Discover(PeerInfo{ID: "live", Addr: "live", At: now.Add(-time.Hour)})
	n.election.observeAt(Heartbeat{NodeID: "live", Online: true, At: now.Add(-time.Hour)}, now)
	n.pruneKnown(now)
	n.election.Prune(now)
	if len(n.known) != 1 || len(n.election.beats) != 1 {
		t.Fatalf("unpruned known=%d beats=%d", len(n.known), len(n.election.beats))
	}
}

func TestGossipHavePullsFromOtherAdvertiserIfFirstDisconnects(t *testing.T) {
	a := NewNode(Config{ID: "a", HeartbeatInterval: time.Second})
	defer a.Close()
	b := NewNode(Config{ID: "b", HeartbeatInterval: time.Second})
	defer b.Close()
	c := NewNode(Config{ID: "c", HeartbeatInterval: time.Second})
	defer c.Close()
	connectNodes(t, a, c)
	connectNodes(t, b, c)
	// Store the delta at the backup responder without delivering it
	// before the HAVE announcements.
	wire, err := encodeDelta("have", 1, []byte("payload"))
	if err != nil {
		t.Fatal(err)
	}
	d, _ := decodeDelta(wire)
	b.seqMu.Lock()
	b.history[1] = historyEntry{delta: d, wire: wire}
	b.highSeq = 1
	b.seqMu.Unlock()
	c.mu.Lock()
	first, second := c.peers["a"], c.peers["b"]
	c.mu.Unlock()
	c.receiveHave(first, wire[:10+len(d.ID)])
	c.receiveHave(second, wire[:10+len(d.ID)])
	a.Close()
	eventually(t, 500*time.Millisecond, func() bool { return c.LastSequence() == 1 })
}

func TestGossipResetStreamClearsStaleHistoryOnLowerLeaderSeq(t *testing.T) {
	var delivered []string
	var mu sync.Mutex
	n := NewNode(Config{
		ID:                "follower",
		HeartbeatInterval: time.Hour,
		OnDelta: func(d Delta) {
			mu.Lock()
			delivered = append(delivered, fmt.Sprintf("%d:%s", d.Seq, string(d.Payload)))
			mu.Unlock()
		},
	})
	defer n.Close()
	if err := n.BroadcastDelta("old-1", 1, []byte("stale1")); err != nil {
		t.Fatal(err)
	}
	if err := n.BroadcastDelta("old-2", 2, []byte("stale2")); err != nil {
		t.Fatal(err)
	}
	// New leader takes over from sequence 0; stale seq 1/2 must not replay or shadow it.
	n.ResetStream("new", 0)
	if n.LastSequence() != 0 {
		t.Fatalf("LastSequence after backwards reset = %d, want 0", n.LastSequence())
	}
	if err := n.BroadcastDelta("new-1", 1, []byte("fresh1")); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	got := append([]string(nil), delivered...)
	mu.Unlock()
	want := []string{"1:stale1", "2:stale2", "1:fresh1"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("delivered = %v, want %v", got, want)
	}
}

func TestGossipResetSequenceReplaysBufferedStepsAfterEarlierSnapshot(t *testing.T) {
	var delivered []uint64
	var mu sync.Mutex
	leader := NewNode(Config{ID: "a-leader", Online: true, HeartbeatInterval: time.Hour})
	defer leader.Close()
	follower := NewNode(Config{
		ID:                "b-follower",
		Online:            true,
		HeartbeatInterval: time.Hour,
		OnDelta: func(d Delta) {
			mu.Lock()
			delivered = append(delivered, d.Seq)
			mu.Unlock()
		},
	})
	defer follower.Close()
	connectNodes(t, leader, follower)

	// Leader broadcasts seq=1 and follower receives it before applying an earlier seq=0 snapshot.
	if err := leader.BroadcastDelta("step-1", 1, []byte("one")); err != nil {
		t.Fatal(err)
	}
	eventually(t, time.Second, func() bool { return follower.LastSequence() == 1 })

	// Applying a seq=0 snapshot replays step-1 even if no later step arrives.
	follower.ResetSequence(0)
	if follower.LastSequence() != 1 {
		t.Fatalf("LastSequence = %d, want 1", follower.LastSequence())
	}

	// New live steps continue after the replay.
	if err := leader.BroadcastDelta("step-2", 2, []byte("two")); err != nil {
		t.Fatal(err)
	}
	eventually(t, time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(delivered) == 3 && follower.LastSequence() == 2
	})
	mu.Lock()
	got := append([]uint64(nil), delivered...)
	mu.Unlock()
	if len(got) < 3 || got[len(got)-2] != 1 || got[len(got)-1] != 2 {
		t.Fatalf("expected replay of seq 1 followed by live seq 2, got %v", got)
	}
}

func TestGossipResetStreamEvictsBufferedDeltasOnSameSequenceLeaderChange(t *testing.T) {
	var delivered []string
	var mu sync.Mutex
	n := NewNode(Config{
		ID:                "follower",
		HeartbeatInterval: time.Hour,
		OnDelta: func(d Delta) {
			mu.Lock()
			delivered = append(delivered, fmt.Sprintf("%d:%s", d.Seq, string(d.Payload)))
			mu.Unlock()
		},
	})
	defer n.Close()
	// Prior leader delivered seq=1 and buffered an out-of-order seq=3.
	if err := n.BroadcastDelta("old-1", 1, []byte("old1")); err != nil {
		t.Fatal(err)
	}
	if err := n.BroadcastDelta("old-3", 3, []byte("stale-old3")); err != nil {
		t.Fatal(err)
	}
	if n.LastSequence() != 1 || len(n.History(3, 3)) != 1 {
		t.Fatalf("unexpected pre-handoff state: last=%d history3=%d", n.LastSequence(), len(n.History(3, 3)))
	}
	// A new leader installs a snapshot at the EXACT same seq=1. ResetStream must
	// evict the prior leader's buffered seq=3 so the new leader's seq=2 cannot
	// flush stale-old3 into the new stream.
	n.ResetStream("new", 1)
	if len(n.History(3, 3)) != 0 {
		t.Fatalf("stale buffered seq=3 survived ResetStream")
	}
	if err := n.BroadcastDelta("new-2", 2, []byte("new2")); err != nil {
		t.Fatal(err)
	}
	if err := n.BroadcastDelta("old-3", 3, []byte("fresh3")); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	got := append([]string(nil), delivered...)
	mu.Unlock()
	want := []string{"1:old1", "2:new2", "3:fresh3"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("delivered = %v, want %v", got, want)
	}
}

func TestGossipValidateDeltaRejectsStaleLeaderFromPoisoningStream(t *testing.T) {
	var delivered []string
	var mu sync.Mutex
	rejected := make(chan struct{}, 1)
	oldLeader := NewNode(Config{ID: "old-leader", HeartbeatInterval: time.Hour})
	defer oldLeader.Close()
	newLeader := NewNode(Config{ID: "new-leader", Online: true, HeartbeatInterval: time.Hour})
	defer newLeader.Close()
	follower := NewNode(Config{
		ID:                "follower",
		Online:            false,
		HeartbeatInterval: time.Hour,
		ValidateDelta: func(d Delta, _ string) bool {
			if strings.HasPrefix(string(d.Payload), "new:") {
				return true
			}
			select {
			case rejected <- struct{}{}:
			default:
			}
			return false
		},
		OnDelta: func(d Delta) {
			mu.Lock()
			delivered = append(delivered, fmt.Sprintf("%d:%s", d.Seq, string(d.Payload)))
			mu.Unlock()
		},
	})
	defer follower.Close()
	connectNodes(t, oldLeader, follower)
	connectNodes(t, newLeader, follower)

	// Switch follower to new leader at seq=1.
	eventually(t, time.Second, func() bool { return follower.Leader() == "new-leader" })
	follower.ResetStream("new-leader", 1)

	// Stale old leader sends delayed seq=3; ValidateDelta must reject it before
	// it can occupy history[3] or advance lastSeq when new leader sends seq=2.
	if err := oldLeader.BroadcastDelta("stale-3", 3, []byte("old:stale3")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-rejected:
	case <-time.After(time.Second):
		t.Fatal("stale frame did not reach admission")
	}
	if len(follower.History(3, 3)) != 0 {
		t.Fatal("stale leader delta entered follower history")
	}

	// New leader sends seq=2 and seq=3; both must deliver cleanly without being
	// shadowed or skipped by the stale leader's seq=3.
	if err := newLeader.BroadcastDelta("new-2", 2, []byte("new:step2")); err != nil {
		t.Fatal(err)
	}
	if err := newLeader.BroadcastDelta("new-3", 3, []byte("new:step3")); err != nil {
		t.Fatal(err)
	}
	eventually(t, time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(delivered) == 2 && follower.LastSequence() == 3
	})
	mu.Lock()
	got := append([]string(nil), delivered...)
	mu.Unlock()
	want := []string{"2:new:step2", "3:new:step3"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("delivered = %v, want %v", got, want)
	}
}

func TestStreamResetDuringDeltaAdmission(t *testing.T) {
	var n *Node
	resetDone := make(chan struct{})
	reset := func() {
		n.ResetStream("new", 1)
		close(resetDone)
	}
	n = NewNode(Config{ID: "follower", HeartbeatInterval: time.Hour, ValidateDelta: func(d Delta, _ string) bool {
		if d.ID == "old-2" {
			// The election changes just after this frame passes validation.
			// Force the reset to finish first if the admission boundary permits it.
			if n.deliveryMu.TryLock() {
				n.deliveryMu.Unlock()
				reset()
			} else {
				go reset()
			}
		}
		return true
	}})
	defer n.Close()
	n.ResetStream("old", 1)
	for _, id := range []string{"old-2", "new-2"} {
		wire, err := encodeDelta(id, 2, nil)
		if err != nil {
			t.Fatal(err)
		}
		d, _ := decodeDelta(wire)
		n.acceptDelta(d, wire, &peer{})
		<-resetDone
	}
	history := n.History(2, 2)
	if len(history) != 1 || history[0].ID != "new-2" {
		t.Fatalf("the first step after handoff must belong to the new leader, got %v", history)
	}
}

func TestConfirmedRollbackRechecksAnAmbiguousTail(t *testing.T) {
	for _, tc := range []struct {
		current   uint64
		advertise bool
	}{{1, false}, {2, false}, {1, true}, {2, true}} {
		t.Run(fmt.Sprintf("current-%d/advertise-%t", tc.current, tc.advertise), func(t *testing.T) {
			var delivered []string
			requests := 0
			n := NewNode(Config{ID: "node", HeartbeatInterval: time.Hour,
				OnDelta:  func(d Delta) { delivered = append(delivered, d.ID) },
				OnResync: func(_, _ uint64) { requests++ }})
			defer n.Close()
			n.ResetStream("a", 3)
			n.AwaitSnapshot("a", 3)
			if tc.advertise {
				wire, err := encodeDelta("in-flight-step-2", 2, nil)
				if err != nil {
					t.Fatal(err)
				}
				n.receiveHave(&peer{}, wire)
			} else if err := n.BroadcastDelta("in-flight-step-2", 2, nil); err != nil {
				t.Fatal(err)
			}
			n.ResetStream("a", 1)
			if n.LastSequence() != 1 || len(delivered) != 0 || len(n.History(2, 2)) != 0 {
				t.Fatal("a lower confirmed baseline inherited an ambiguous step")
			}
			if pending, _, _ := n.NeedsResync(); !pending || requests != 1 {
				t.Fatal("discarded step 2 may have followed the snapshot; request the publisher's current baseline")
			}
			n.ResetStream("a", tc.current)
			if pending, _, _ := n.NeedsResync(); pending || n.LastSequence() != tc.current || requests != 1 {
				t.Fatal("a quiet stream must settle whether step 2 was old or current")
			}
		})
	}
}

func TestSnapshotRetryStopsOnAQuietConnectionAfterBaseline(t *testing.T) {
	now := time.Unix(1000, 0)
	requests := 0
	n := NewNode(Config{ID: "node", Now: func() time.Time { return now }, HeartbeatInterval: time.Hour,
		OnResync: func(_, _ uint64) { requests++ }})
	defer n.Close()
	n.ResetStream("leader", 1)
	n.AwaitSnapshot("leader", 1)
	n.retryPull()
	if requests != 0 {
		t.Fatal("retry fired immediately")
	}
	now = now.Add(LeaseTTL)
	n.retryPull()
	n.retryPull()
	if requests != 1 {
		t.Fatalf("expected one retry, got %d", requests)
	}
	n.ResetStream("leader", 1)
	now = now.Add(LeaseTTL)
	n.retryPull()
	if requests != 1 {
		t.Fatalf("retry continued after installation: %d", requests)
	}
}

func TestRejectedStepIsNotReplayedByNextSnapshot(t *testing.T) {
	var delivered []string
	n := NewNode(Config{ID: "node", OnDelta: func(d Delta) { delivered = append(delivered, d.ID) }})
	defer n.Close()
	n.ResetStream("leader", 1)
	if err := n.BroadcastDelta("wrong-base", 2, nil); err != nil {
		t.Fatal(err)
	}
	n.AwaitSnapshot("leader", 1)
	n.ResetStream("leader", 1)
	if err := n.BroadcastDelta("correct-base", 2, nil); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(delivered, []string{"wrong-base", "correct-base"}) {
		t.Fatalf("fresh snapshot must not replay the rejected tail: %v", delivered)
	}
}
