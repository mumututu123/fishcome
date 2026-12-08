package mesh

import (
	"sync"
	"time"
)

const LeaseTTL = 3 * time.Second

// Heartbeat.At orders heartbeats from the same daemon, rather than comparing
// the independent wall clocks of different machines. Relays preserve it.
type Heartbeat struct {
	NodeID     string
	Online     bool
	LeaseEpoch uint64
	At         time.Time
}

// Election selects the lowest live online ID from the observed heartbeats.
// Like any lease election without quorum, it converges within a connected
// mesh; it cannot guarantee mutual exclusion across network partitions.
type Election struct {
	mu    sync.Mutex
	ttl   time.Duration
	beats map[string]observation
}

type observation struct {
	Heartbeat
	received time.Time
}

func NewElection(ttl time.Duration) *Election {
	if ttl <= 0 {
		ttl = LeaseTTL
	}
	return &Election{ttl: ttl, beats: make(map[string]observation)}
}

// Observe records a locally generated heartbeat at its own timestamp.
func (e *Election) Observe(h Heartbeat) bool {
	return e.observeAt(h, h.At)
}

// Relayed heartbeats are timed using the receiving machine's clock. Duplicate
// or older observations cannot renew a lease.
func (e *Election) observeAt(h Heartbeat, now time.Time) bool {
	if h.NodeID == "" || h.At.IsZero() {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if old, ok := e.beats[h.NodeID]; ok &&
		(h.LeaseEpoch < old.LeaseEpoch || (h.LeaseEpoch == old.LeaseEpoch && !h.At.After(old.At))) {
		return false
	}
	e.beats[h.NodeID] = observation{Heartbeat: h, received: now}
	return true
}

func (e *Election) best(now time.Time) Heartbeat {
	e.mu.Lock()
	defer e.mu.Unlock()
	var best Heartbeat
	for _, h := range e.beats {
		if h.Online && now.Sub(h.received) >= 0 && now.Sub(h.received) < e.ttl &&
			(best.NodeID == "" || h.NodeID < best.NodeID) {
			best = h.Heartbeat
		}
	}
	return best
}

func (e *Election) Leader(now time.Time) string {
	return e.best(now).NodeID
}

// Prune discards expired observations after their replay-retention window.
func (e *Election) Prune(now time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for id, h := range e.beats {
		if now.Sub(h.received) >= 4*e.ttl {
			delete(e.beats, id)
		}
	}
}
