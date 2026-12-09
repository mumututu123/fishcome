package mesh

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestMeshScale50(t *testing.T) {
	runMeshScale(t, 50)
}

func TestMeshScale200(t *testing.T) {
	if raceEnabled || testing.Short() {
		t.Skip("200-node goroutine stress runs in full non-race mode; TestMeshScale50 covers gossip/failover")
	}
	runMeshScale(t, 200)
}

func TestMeshScale500(t *testing.T) {
	if raceEnabled || testing.Short() {
		t.Skip("500-node goroutine stress runs in full non-race mode; TestMeshScale50 covers gossip/failover")
	}
	runMeshScale(t, 500)
}

func runMeshScale(t *testing.T, count int) {
	t.Helper()
	const steps = 6
	const payloadSize = 15 * 1024
	const stepInterval = 500 * time.Millisecond
	initialGoroutines := runtime.NumGoroutine()
	type arrival struct {
		node int
		seq  uint64
		at   time.Time
	}
	arrivals := make(chan arrival, count*(steps+2))
	nodes := make([]*Node, count)
	active := make([]atomic.Bool, count)
	var dialEnabled atomic.Bool
	var handshakes sync.WaitGroup
	ids := make(map[string]int, count)
	for i := range nodes {
		ids[fmt.Sprintf("n%03d", i)] = i
		active[i].Store(true)
	}
	dial := func(ctx context.Context, info PeerInfo) (*Conn, error) {
		i, ok := ids[info.Addr]
		if !dialEnabled.Load() || !ok || !active[i].Load() {
			return nil, errors.New("peer unreachable")
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		a, b := net.Pipe()
		handshakes.Add(1)
		go func() {
			defer handshakes.Done()
			_ = nodes[i].Attach(context.Background(), NewConn(b))
		}()
		return NewConn(a), nil
	}
	for i := range nodes {
		id := fmt.Sprintf("n%03d", i)
		nodes[i] = NewNode(Config{
			ID: id, Addr: id, Online: true, Dial: dial,
			OnDelta: func(d Delta) {
				arrivals <- arrival{node: i, seq: d.Seq, at: time.Now()}
			},
		})
	}
	var cleanupOnce sync.Once
	cleanup := func() {
		cleanupOnce.Do(func() {
			dialEnabled.Store(false)
			var wg sync.WaitGroup
			for _, n := range nodes {
				wg.Add(1)
				go func() { defer wg.Done(); n.Close() }()
			}
			wg.Wait()
			handshakes.Wait()
		})
	}
	defer cleanup()

	// Three independently shuffled Hamiltonian cycles make a connected
	// random degree-six mesh without parallel edges. All data and control
	// traffic, including subsequent repairs, uses real framed net.Pipe links.
	rng := rand.New(rand.NewSource(18))
	type edge struct{ a, b int }
	ordered := func(a, b int) edge {
		if a > b {
			a, b = b, a
		}
		return edge{a, b}
	}
	edges := make(map[edge]bool)
	for cycle := 0; cycle < MinDegree/2; cycle++ {
		var ring []int
		for {
			ring = rng.Perm(count)
			valid := true
			for i, a := range ring {
				if edges[ordered(a, ring[(i+1)%count])] {
					valid = false
					break
				}
			}
			if valid {
				break
			}
		}
		for i, a := range ring {
			b := ring[(i+1)%count]
			edges[ordered(a, b)] = true
			connectNodes(t, nodes[a], nodes[b])
		}
	}
	dialEnabled.Store(true)

	converged := func(leader string) bool {
		for i, n := range nodes {
			if !active[i].Load() {
				continue
			}
			if n.Degree() < MinDegree || n.Degree() > MaxDegree || n.Leader() != leader {
				return false
			}
		}
		return true
	}
	eventually(t, 3*time.Second, func() bool { return converged("n000") })

	totals := func() (uint64, uint64) {
		var sent, received uint64
		for i, n := range nodes {
			if active[i].Load() {
				s, r := n.Bytes()
				sent += s
				received += r
			}
		}
		return sent, received
	}
	payload := make([]byte, payloadSize)
	// Sequence IDs and payload are real; no compression or shared-memory
	// shortcut is used to transmit these bytes between nodes.
	_, _ = rng.Read(payload)

	var samples []time.Duration
	send := func(origin int, seq uint64, recipients int, deadline time.Time) {
		t.Helper()
		start := time.Now()
		if err := nodes[origin].BroadcastDelta(fmt.Sprintf("delta-%d", seq), seq, payload); err != nil {
			t.Fatal(err)
		}
		timer := time.NewTimer(time.Until(deadline))
		defer timer.Stop()
		seen := make(map[int]bool, recipients)
		for len(seen) < recipients {
			select {
			case a := <-arrivals:
				if a.seq != seq || !active[a.node].Load() || seen[a.node] {
					t.Fatalf("unexpected or duplicate arrival: %+v", a)
				}
				seen[a.node] = true
				samples = append(samples, a.at.Sub(start))
			case <-timer.C:
				t.Fatalf("seq %d reached %d/%d nodes before deadline", seq, len(seen), recipients)
			}
		}
	}

	s0, r0 := totals()
	loadStart := time.Now()
	for i := 0; i < steps; i++ {
		next := loadStart.Add(time.Duration(i+1) * stepInterval)
		send(0, uint64(i+1), count, next)
		if delay := time.Until(next); delay > 0 {
			time.Sleep(delay)
		}
	}
	duration := time.Since(loadStart)
	s1, r1 := totals()
	tx := float64(s1-s0) / float64(count) / duration.Seconds() / 1000
	rx := float64(r1-r0) / float64(count) / duration.Seconds() / 1000
	sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
	p99 := samples[(len(samples)*99+99)/100-1]
	t.Logf("%d nodes, %d steps over %.3fs: TX %.3f KB/s, RX %.3f KB/s, aggregate %.3f KB/s, propagation P99 %.3f ms",
		count, steps, duration.Seconds(), tx, rx, tx+rx, float64(p99)/float64(time.Millisecond))
	if tx >= 300 || rx >= 300 || tx+rx >= 300 {
		t.Errorf("bandwidth exceeds 300 KB/s: TX %.3f RX %.3f aggregate %.3f", tx, rx, tx+rx)
	}
	if p99 >= 150*time.Millisecond {
		t.Errorf("propagation P99 %s exceeds 150ms", p99)
	}

	kill := []int{0}
	for _, i := range rng.Perm(count) {
		if i != 0 && len(kill) < count/5 {
			kill = append(kill, i)
		}
	}
	startKill := time.Now()
	for _, i := range kill {
		active[i].Store(false)
	}
	var killed sync.WaitGroup
	for _, i := range kill {
		killed.Add(1)
		go func() { defer killed.Done(); nodes[i].Close() }()
	}
	killed.Wait()
	newLeader := 0
	for !active[newLeader].Load() {
		newLeader++
	}
	newLeaderID := fmt.Sprintf("n%03d", newLeader)
	eventually(t, time.Until(startKill.Add(5*time.Second)), func() bool { return converged(newLeaderID) })
	leaderTime := time.Since(startKill)
	send(newLeader, steps+1, count-len(kill), startKill.Add(5*time.Second))
	healTime := time.Since(startKill)
	t.Logf("20%% kill (%d nodes including n000): %s elected and topology healed in %.3f ms; all %d survivors reached in %.3f ms",
		len(kill), newLeaderID, float64(leaderTime)/float64(time.Millisecond), count-len(kill), float64(healTime)/float64(time.Millisecond))
	if healTime >= 5*time.Second {
		t.Fatal("failover exceeded 5 seconds")
	}

	cleanup()
	eventually(t, time.Second, func() bool { return runtime.NumGoroutine() <= initialGoroutines })
}

func TestGossipBridgeKillHealsSplitSubmeshes(t *testing.T) {
	const count = 18
	var enabled atomic.Bool
	var handshake sync.WaitGroup
	nodes := make([]*Node, count)
	alive := make([]atomic.Bool, count)
	ids := make(map[string]int)
	for i := range nodes {
		id := fmt.Sprintf("l%02d", i-2)
		if i < 2 {
			id = fmt.Sprintf("a%02d", i)
		} else if i >= 10 {
			id = fmt.Sprintf("r%02d", i-10)
		}
		ids[id] = i
		alive[i].Store(true)
	}
	dial := func(ctx context.Context, info PeerInfo) (*Conn, error) {
		i, ok := ids[info.Addr]
		if !enabled.Load() || !ok || !alive[i].Load() {
			return nil, errors.New("unreachable")
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		a, b := net.Pipe()
		handshake.Add(1)
		go func() { defer handshake.Done(); _ = nodes[i].Attach(context.Background(), NewConn(b)) }()
		return NewConn(a), nil
	}
	leaseTTL, heartbeatInterval := 500*time.Millisecond, 50*time.Millisecond
	settleTimeout, healTimeout, stepTimeout := 2*time.Second, 3*time.Second, time.Second
	if raceEnabled {
		leaseTTL, heartbeatInterval = time.Second, 100*time.Millisecond
		settleTimeout, healTimeout, stepTimeout = 4*time.Second, 6*time.Second, 2*time.Second
	}
	for id, i := range ids {
		nodes[i] = NewNode(Config{ID: id, Addr: id, Online: true, LeaseTTL: leaseTTL, HeartbeatInterval: heartbeatInterval, Dial: dial})
	}
	defer func() {
		enabled.Store(false)
		for _, n := range nodes {
			n.Close()
		}
		handshake.Wait()
	}()
	// Two complete 8-node submeshes have degree seven even if every
	// bridge node disappears. All discovery is exchanged over the mesh.
	for _, base := range []int{2, 10} {
		for i := base; i < base+8; i++ {
			for j := i + 1; j < base+8; j++ {
				connectNodes(t, nodes[i], nodes[j])
			}
		}
	}
	for i := 0; i < 2; i++ {
		connectNodes(t, nodes[i], nodes[2+i])
		connectNodes(t, nodes[i], nodes[10+i])
	}
	eventually(t, settleTimeout, func() bool {
		for _, n := range nodes {
			if n.Leader() != "a00" {
				return false
			}
		}
		// The full-degree bridge endpoints retain the opposite side's
		// advertised non-neighbors even while automatic dialing is gated.
		for _, i := range []int{2, 10} {
			n := nodes[i]
			n.mu.Lock()
			cross := false
			for id := range n.known {
				if i == 2 && strings.HasPrefix(id, "r") || i == 10 && strings.HasPrefix(id, "l") {
					cross = true
					break
				}
			}
			n.mu.Unlock()
			if !cross {
				return false
			}
		}
		return true
	})
	for i := 0; i < 2; i++ {
		alive[i].Store(false)
		nodes[i].Close()
	}
	eventually(t, stepTimeout, func() bool {
		for i := 2; i < count; i++ {
			if nodes[i].Degree() != 7 {
				return false
			}
		}
		return true
	})
	start := time.Now()
	enabled.Store(true)
	eventually(t, healTimeout, func() bool {
		for i := 2; i < count; i++ {
			if nodes[i].Leader() != "l00" {
				return false
			}
		}
		return true
	})
	if err := nodes[2].BroadcastDelta("after-bridge", 1, []byte("healed")); err != nil {
		t.Fatal(err)
	}
	eventually(t, stepTimeout, func() bool {
		for i := 2; i < count; i++ {
			if nodes[i].LastSequence() != 1 {
				return false
			}
		}
		return true
	})
	t.Logf("bridge kill: %d survivors converged and delivered in %.3f ms", count-2, float64(time.Since(start))/float64(time.Millisecond))
}

func TestMeshRealTCPClusterFailover(t *testing.T) {
	const count = 20
	nodes := make([]*Node, count)
	servers := make([]*httptest.Server, count)
	var enabled atomic.Bool
	var cleanup sync.Once
	defer func() {
		cleanup.Do(func() {
			enabled.Store(false)
			for _, n := range nodes {
				if n != nil {
					n.Close()
				}
			}
			for _, s := range servers {
				if s != nil {
					s.Close()
				}
			}
		})
	}()
	leaseTTL, heartbeatInterval := 600*time.Millisecond, 80*time.Millisecond
	connectTimeout, convergeTimeout, deltaTimeout := 5*time.Second, 3*time.Second, 2*time.Second
	if raceEnabled {
		leaseTTL, heartbeatInterval = 1200*time.Millisecond, 150*time.Millisecond
		connectTimeout, convergeTimeout, deltaTimeout = 15*time.Second, 6*time.Second, 4*time.Second
	}
	for i := range nodes {
		var n *Node
		s := httptest.NewUnstartedServer(Transport{OnConnect: func(c *Conn) { _ = n.Attach(context.Background(), c) }}.Handler(http.NotFoundHandler()))
		servers[i] = s
		n = NewNode(Config{ID: fmt.Sprintf("n%02d", i), Addr: s.Listener.Addr().String(), Online: true,
			LeaseTTL: leaseTTL, HeartbeatInterval: heartbeatInterval,
			Dial: func(ctx context.Context, p PeerInfo) (*Conn, error) {
				if p.ID != "" && !enabled.Load() {
					return nil, errors.New("setup in progress")
				}
				return DialUpgrade(ctx, p.Addr)
			},
		})
		nodes[i] = n
		s.Start()
	}
	ctx, cancel := context.WithTimeout(context.Background(), connectTimeout)
	defer cancel()
	for i, n := range nodes {
		for offset := 1; offset <= 3; offset++ {
			if err := n.Connect(ctx, nodes[(i+offset)%count].cfg.Addr); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Setup edges are now in place; allow automatic neighbor repair immediately
	// so any link dropped under race/CI scheduling jitter can self-heal instead
	// of leaving a node permanently below MinDegree.
	enabled.Store(true)
	dead := map[int]bool{0: true, 5: true, 10: true, 15: true}
	check := func(leader string, seq uint64, afterKill bool) bool {
		for i, n := range nodes {
			if afterKill && dead[i] {
				continue
			}
			if n.Degree() < MinDegree || n.Degree() > MaxDegree || n.Leader() != leader || n.LastSequence() != seq {
				return false
			}
		}
		return true
	}
	waitCluster := func(timeout time.Duration, leader string, seq uint64, afterKill bool) {
		t.Helper()
		deadline := time.Now().Add(timeout)
		for time.Now().Before(deadline) {
			if check(leader, seq, afterKill) {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		if check(leader, seq, afterKill) {
			return
		}
		var bad []string
		for i, n := range nodes {
			if afterKill && dead[i] {
				continue
			}
			if deg, ldr, last := n.Degree(), n.Leader(), n.LastSequence(); deg < MinDegree || deg > MaxDegree || ldr != leader || last != seq {
				bad = append(bad, fmt.Sprintf("%s(deg=%d,leader=%q,seq=%d)", n.cfg.ID, deg, ldr, last))
			}
		}
		t.Fatalf("cluster did not converge to leader=%q seq=%d afterKill=%v within %v: %s", leader, seq, afterKill, timeout, strings.Join(bad, ", "))
	}
	waitCluster(convergeTimeout, "n00", 0, false)
	payload := make([]byte, 15*1024)
	if err := nodes[0].BroadcastDelta("tcp-1", 1, payload); err != nil {
		t.Fatal(err)
	}
	waitCluster(deltaTimeout, "n00", 1, false)
	start := time.Now()
	var wg sync.WaitGroup
	for i := range dead {
		wg.Add(1)
		go func() { defer wg.Done(); nodes[i].Close(); servers[i].Close() }()
	}
	wg.Wait()
	waitCluster(convergeTimeout, "n01", 1, true)
	failover := time.Since(start)
	if err := nodes[1].BroadcastDelta("tcp-2", 2, payload); err != nil {
		t.Fatal(err)
	}
	waitCluster(deltaTimeout, "n01", 2, true)
	t.Logf("real TCP %d nodes: %d killed, leader and topology recovered in %.3f ms; all %d survivors delivered in %.3f ms", count, len(dead), float64(failover)/float64(time.Millisecond), count-len(dead), float64(time.Since(start))/float64(time.Millisecond))
}
