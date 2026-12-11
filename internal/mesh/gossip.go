package mesh

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"slices"
	"sync"
	"time"
)

const (
	DedupTTL       = 120 * time.Second
	MinDegree      = 6
	MaxDegree      = 8
	HistorySize    = 256
	peerSampleSize = 16
	eagerFanout    = 3
	haveDelay      = 10 * time.Millisecond
)

// DedupCache forgets whole generations, not individual keys. An ID lives
// until the second rotation after insertion (at least one full TTL).
type DedupCache struct {
	mu                sync.Mutex
	ttl               time.Duration
	now               func() time.Time
	start             time.Time
	current, previous map[string]struct{}
}

func NewDedupCache(ttl time.Duration, now func() time.Time) *DedupCache {
	if ttl <= 0 {
		ttl = DedupTTL
	}
	if now == nil {
		now = time.Now
	}
	return &DedupCache{ttl: ttl, now: now, start: now(), current: make(map[string]struct{})}
}

// Seen atomically checks and records an ID. Duplicate observations do not
// refresh the original insertion generation.
func (d *DedupCache) Seen(id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.rotateLocked()
	if d.containsLocked(id) {
		return true
	}
	d.current[id] = struct{}{}
	return false
}

func (d *DedupCache) contains(id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.rotateLocked()
	return d.containsLocked(id)
}

func (d *DedupCache) Forget(id string) {
	if id == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.current, id)
	delete(d.previous, id)
}

func (d *DedupCache) rotateLocked() {
	if elapsed := d.now().Sub(d.start); elapsed >= d.ttl {
		generations := elapsed / d.ttl
		if generations == 1 {
			d.previous = d.current
		} else {
			d.previous = nil
		}
		d.current = make(map[string]struct{})
		d.start = d.start.Add(generations * d.ttl)
	}
}

func (d *DedupCache) containsLocked(id string) bool {
	if _, exists := d.current[id]; exists {
		return true
	}
	if _, exists := d.previous[id]; exists {
		return true
	}
	return false
}

type PeerInfo struct {
	ID     string
	Addr   string
	Degree int
	At     time.Time
	// Direct reports carry current links. Only underconnected nodes need
	// their link lists forwarded by discovery.
	Neighbors []string `json:"neighbors,omitempty"`
}

type peerHello struct {
	PeerInfo
	OffersSlot bool `json:"offersSlot,omitempty"`
}

type Delta struct {
	ID      string
	Seq     uint64
	Payload []byte
}

type Config struct {
	ID                          string
	Addr                        string
	Online                      bool
	MinDegree, MaxDegree        int
	LeaseTTL, HeartbeatInterval time.Duration
	Now                         func() time.Time
	// Dial defaults to the HTTP upgrade transport.
	Dial func(context.Context, PeerInfo) (*Conn, error)
	// OnDelta, if provided, receives contiguous deltas in sequence order.
	// It must return promptly and not call BroadcastDelta or Close.
	OnDelta func(Delta)
	// ValidateDelta checks a previously unseen inbound frame against the
	// elected leader under the delivery lock. It must not call back into Node.
	ValidateDelta func(d Delta, leader string) bool
	// OnResync asks for a snapshot when a new leader or an unrecoverable
	// gap is observed. It runs outside locks.
	OnResync func(expectedSeq, availableSeq uint64)
	// OnSync handles unordered application messages (branch exchange, commands and resync requests).
	OnSync func(Delta)
	OnPeer func()
}

type knownEntry struct {
	info     PeerInfo
	received time.Time
}

type peer struct {
	info   PeerInfo
	conn   *Conn
	report knownEntry // Latest neighbor list received on this specific connection.
	done   chan struct{}
}

type historyEntry struct {
	delta Delta
	wire  []byte
}

type haveEntry struct {
	id             string
	seq            uint64
	sender, backup *peer
	received, due  time.Time
}

type Node struct {
	cfg       Config
	ctx       context.Context
	cancel    context.CancelFunc
	wg        sync.WaitGroup
	closeOnce sync.Once

	mu                           sync.Mutex
	closed                       bool
	peers                        map[string]*peer
	pending                      map[string]struct{}
	known                        map[string]knownEntry
	retiredSent, retiredReceived uint64
	online                       bool
	epoch                        uint64

	seen     *DedupCache
	election *Election

	deliveryMu        sync.Mutex
	seqMu             sync.Mutex
	streamLeader      string
	history           [HistorySize]historyEntry
	haves             [HistorySize]haveEntry
	haveWake          chan struct{}
	lastSeq, highSeq  uint64
	resyncPending     bool
	nextSnapshotRetry time.Time
	pendingTail       uint64 // Highest step or advertisement seen while waiting for a baseline.
}

func NewNode(cfg Config) *Node {
	if cfg.MinDegree <= 0 {
		cfg.MinDegree = MinDegree
	}
	if cfg.MaxDegree <= 0 {
		cfg.MaxDegree = MaxDegree
	}
	if cfg.MaxDegree < cfg.MinDegree {
		cfg.MinDegree = cfg.MaxDegree
	}
	if cfg.LeaseTTL <= 0 {
		cfg.LeaseTTL = LeaseTTL
	}
	if cfg.HeartbeatInterval <= 0 {
		cfg.HeartbeatInterval = cfg.LeaseTTL / 6
	}
	if cfg.HeartbeatInterval <= 0 {
		cfg.HeartbeatInterval = time.Nanosecond
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Dial == nil {
		cfg.Dial = func(ctx context.Context, p PeerInfo) (*Conn, error) { return DialUpgrade(ctx, p.Addr) }
	}
	ctx, cancel := context.WithCancel(context.Background())
	n := &Node{
		cfg: cfg, ctx: ctx, cancel: cancel, online: cfg.Online, epoch: uint64(cfg.Now().UnixNano()),
		peers: make(map[string]*peer), pending: make(map[string]struct{}), known: make(map[string]knownEntry),
		seen: NewDedupCache(DedupTTL, cfg.Now), election: NewElection(cfg.LeaseTTL),
		haveWake: make(chan struct{}, 1),
	}
	n.ownHeartbeat()
	n.wg.Add(2)
	go n.maintain()
	go n.repairNeighbors()
	return n
}

func jsonFrame(kind Kind, value any) Frame {
	data, _ := json.Marshal(value)
	return Frame{Kind: kind, Payload: data}
}

func (n *Node) selfInfo() PeerInfo {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.selfInfoLocked(n.cfg.Now())
}

func (n *Node) selfInfoLocked(now time.Time) PeerInfo {
	degree := min(len(n.peers)+len(n.pending), n.cfg.MaxDegree)
	info := PeerInfo{ID: n.cfg.ID, Addr: n.cfg.Addr, Degree: degree, At: now}
	for id := range n.peers {
		info.Neighbors = append(info.Neighbors, id)
	}
	return info
}

func (n *Node) Discover(info PeerInfo) {
	if info.ID == "" || info.ID == n.cfg.ID || info.Degree < 0 || info.At.IsZero() {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.discoverLocked(info)
}

func (n *Node) discoverLocked(info PeerInfo) {
	if info.Degree >= n.cfg.MinDegree || len(info.Neighbors) > info.Degree {
		info.Neighbors = nil
	}
	if old, ok := n.known[info.ID]; !ok || info.At.After(old.info.At) {
		n.known[info.ID] = knownEntry{info: info, received: n.cfg.Now()}
	}
}

func (n *Node) pruneKnown(now time.Time) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for id, entry := range n.known {
		if now.Sub(entry.received) >= 4*n.cfg.LeaseTTL {
			delete(n.known, id)
		}
	}
}

// Connect bootstraps the mesh from an address (e.g. an invitation).
func (n *Node) Connect(ctx context.Context, addr string) error {
	c, err := n.cfg.Dial(ctx, PeerInfo{Addr: addr})
	if err != nil {
		return err
	}
	return n.Attach(ctx, c)
}

// Attach exchanges hello frames and admits the connection only if there is
// space. Ownership of c transfers to Node, including on failure.
func (n *Node) Attach(ctx context.Context, c *Conn) error {
	return n.attach(ctx, c, "")
}

// Only the dialer performing neighbor repair may offer an occupied slot.
func (n *Node) attach(ctx context.Context, c *Conn, repairID string) error {
	n.mu.Lock()
	if n.closed {
		n.mu.Unlock()
		c.Close()
		c.Wait()
		return errors.New("mesh: node closed")
	}
	n.wg.Add(1)
	n.mu.Unlock()
	defer n.wg.Done()
	admitted := false
	defer func() {
		if !admitted {
			c.Close()
			c.Wait()
			n.mu.Lock()
			s, r := c.Bytes()
			n.retiredSent += s
			n.retiredReceived += r
			n.mu.Unlock()
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	stopNode := context.AfterFunc(n.ctx, cancel)
	defer stopNode()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	self := n.selfInfo()
	hello := peerHello{PeerInfo: self, OffersSlot: repairID != "" && self.Degree == n.cfg.MaxDegree}
	if !c.TrySend(jsonFrame(KindHello, hello)) {
		return errors.New("mesh: cannot send hello")
	}
	f, err := c.Read()
	if err != nil {
		return err
	}
	var remote peerHello
	if f.Kind != KindHello || json.Unmarshal(f.Payload, &remote) != nil {
		return errors.New("mesh: invalid hello")
	}
	info := remote.PeerInfo
	if info.ID == "" || info.ID == n.cfg.ID || info.Degree < 0 || info.At.IsZero() {
		return errors.New("mesh: invalid hello")
	}
	n.mu.Lock()
	n.discoverLocked(info)
	_, pending := n.pending[info.ID]
	degree := len(n.peers) + len(n.pending)
	full := degree >= n.cfg.MaxDegree
	// A full dialer is offering a transfer. Count reserved connections as
	// well, so several offers cannot spend neighbors' slots after we reach target.
	surplusOffer := remote.OffersSlot && degree >= n.cfg.MinDegree
	var replace *peer
	if full && hello.OffersSlot && repairID == info.ID && len(n.pending) == 0 {
		replace = n.sharedSurplusPeerLocked(info, n.cfg.Now())
	}
	if n.closed || surplusOffer || (full && replace == nil) || n.peers[info.ID] != nil || pending {
		n.mu.Unlock()
		return errors.New("mesh: duplicate peer or degree limit")
	}
	n.pending[info.ID] = struct{}{}
	n.mu.Unlock()
	defer func() {
		if !admitted {
			n.mu.Lock()
			delete(n.pending, info.ID)
			n.mu.Unlock()
		}
	}()
	// Both ends must reserve a slot before either starts sending data.
	if !c.TrySend(Frame{Kind: KindAck}) {
		return errors.New("mesh: cannot send admission ack")
	}
	f, err = c.Read()
	if err != nil {
		return err
	}
	if f.Kind != KindAck || len(f.Payload) != 0 {
		return errors.New("mesh: expected admission ack")
	}
	if !stop() {
		return ctx.Err()
	}
	n.mu.Lock()
	if n.closed {
		n.mu.Unlock()
		return errors.New("mesh: node closed")
	}
	// Both endpoints accepted the new link. Only now retire the redundant
	// edge. Until this point an unsuccessful handshake leaves the graph intact.
	if replace != nil && len(n.peers) == n.cfg.MaxDegree {
		replace = n.sharedSurplusPeerLocked(info, n.cfg.Now())
		if replace == nil {
			n.mu.Unlock()
			return errors.New("mesh: shared path changed during admission")
		}
		replace.conn.Close()
		n.mu.Unlock()
		<-replace.done // Its reader retires the old slot and accounts for all bytes.
		n.mu.Lock()
		if n.closed {
			n.mu.Unlock()
			return errors.New("mesh: node closed")
		}
	}
	info.Neighbors = nil // Discovery tracks current links separately from the handshake.
	p := &peer{info: info, conn: c, done: make(chan struct{})}
	delete(n.pending, info.ID)
	n.peers[info.ID] = p
	n.wg.Add(1)
	n.mu.Unlock()
	admitted = true
	go n.readPeer(p)
	// Advertise a fresh local heartbeat, never a cached remote heartbeat.
	c.TrySend(jsonFrame(KindHeartbeat, n.ownHeartbeat()))
	if n.cfg.OnPeer != nil {
		n.cfg.OnPeer()
	}
	return nil
}

func (n *Node) Degree() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.peers)
}

func (n *Node) Neighbors() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	ids := make([]string, 0, len(n.peers))
	for id := range n.peers {
		ids = append(ids, id)
	}
	return ids
}

func (n *Node) NeighborInfos() []PeerInfo {
	n.mu.Lock()
	defer n.mu.Unlock()
	infos := make([]PeerInfo, 0, len(n.peers))
	for _, p := range n.peers {
		infos = append(infos, p.info)
	}
	return infos
}

// Bytes counts both active and retired connections' framed wire traffic.
func (n *Node) Bytes() (sent, received uint64) {
	n.mu.Lock()
	defer n.mu.Unlock()
	sent, received = n.retiredSent, n.retiredReceived
	for _, p := range n.peers {
		s, r := p.conn.Bytes()
		sent += s
		received += r
	}
	return
}

func (n *Node) Close() {
	n.closeOnce.Do(func() {
		n.mu.Lock()
		n.closed = true
		n.online = false
		n.cancel()
		for _, p := range n.peers {
			p.conn.Close()
		}
		n.mu.Unlock()
		n.wg.Wait()
	})
}

func (n *Node) flood(f Frame, except string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for id, p := range n.peers {
		if id != except {
			p.conn.TrySend(f)
		}
	}
}

func (n *Node) readPeer(p *peer) {
	defer n.wg.Done()
	defer close(p.done)
	defer func() {
		p.conn.Close()
		p.conn.Wait()
		n.mu.Lock()
		s, r := p.conn.Bytes()
		n.retiredSent += s
		n.retiredReceived += r
		delete(n.peers, p.info.ID)
		delete(n.known, p.info.ID)
		n.mu.Unlock()
	}()
	for {
		// All daemons (even offline ones) heartbeat. A silent half-open
		// connection must not keep occupying a neighbor slot indefinitely.
		if err := p.conn.raw.SetReadDeadline(time.Now().Add(n.cfg.LeaseTTL)); err != nil {
			return
		}
		f, err := p.conn.Read()
		if err != nil {
			return
		}
		switch f.Kind {
		case KindDelta, KindPullResp:
			d, ok := decodeDelta(f.Payload)
			if ok {
				n.acceptDelta(d, f.Payload, p)
			}
		case KindSync:
			if d, ok := decodeDelta(f.Payload); ok && !n.seen.Seen(d.ID) {
				n.flood(f, p.info.ID)
				if n.cfg.OnSync != nil {
					n.cfg.OnSync(d)
				}
			}
		case KindPullReq:
			n.respondPull(p, f.Payload)
		case KindHave:
			n.receiveHave(p, f.Payload)
		case KindHeartbeat:
			var h Heartbeat
			if json.Unmarshal(f.Payload, &h) == nil {
				n.receiveHeartbeat(h, p.info.ID)
			}
		case KindPeerList:
			var infos []PeerInfo
			if json.Unmarshal(f.Payload, &infos) == nil && len(infos) > 0 && len(infos) <= peerSampleSize+1 {
				// The first entry is the sender's own current report. Forwarded
				// gossip may suggest a dial, but cannot authorize removing a link.
				self := infos[0]
				if self.ID == p.info.ID && len(self.Neighbors) <= self.Degree && len(self.Neighbors) <= n.cfg.MaxDegree {
					n.mu.Lock()
					p.report = knownEntry{info: self, received: n.cfg.Now()}
					n.mu.Unlock()
				}
				for _, info := range infos {
					n.Discover(info)
				}
			}
		}
	}
}

func (n *Node) ownHeartbeat() Heartbeat {
	n.mu.Lock()
	defer n.mu.Unlock()
	h := Heartbeat{NodeID: n.cfg.ID, Online: n.online, LeaseEpoch: n.epoch, At: n.cfg.Now()}
	n.election.Observe(h)
	return h
}

func (n *Node) SetOnline(online bool) {
	n.mu.Lock()
	if n.closed || n.online == online {
		n.mu.Unlock()
		return
	}
	n.online = online
	n.epoch++
	n.mu.Unlock()
	n.flood(jsonFrame(KindHeartbeat, n.ownHeartbeat()), "")
}

func (n *Node) Leader() string { return n.election.Leader(n.cfg.Now()) }

func (n *Node) IsLeader() bool {
	n.mu.Lock()
	online := n.online && !n.closed
	n.mu.Unlock()
	return online && n.cfg.ID != "" && n.Leader() == n.cfg.ID
}

func (n *Node) receiveHeartbeat(h Heartbeat, sender string) {
	now := n.cfg.Now()
	if h.NodeID == n.cfg.ID {
		return
	}
	before := n.election.Leader(now)
	if n.election.observeAt(h, now) && (before == h.NodeID || n.election.Leader(now) == h.NodeID) {
		n.flood(jsonFrame(KindHeartbeat, h), sender)
	}
}

func (n *Node) advertisePeers() {
	now := n.cfg.Now()
	n.mu.Lock()
	list := make([]PeerInfo, 1, peerSampleSize+1)
	list[0] = n.selfInfoLocked(now)
	// Map iteration supplies a cheap bounded rotating sample; keep source
	// timestamps intact so repeated gossip cannot make dead peers fresh.
	for _, entry := range n.known {
		if entry.info.Addr != "" && now.Sub(entry.received) < 2*n.cfg.LeaseTTL {
			list = append(list, entry.info)
			if len(list) == cap(list) {
				break
			}
		}
	}
	n.mu.Unlock()
	n.flood(jsonFrame(KindPeerList, list), "")
}

// If the requester P and this full node N both connect to V, replacing N–V
// with N–P keeps V reachable via P. Require a recent surplus at V so the
// transfer can bring P to the target without taking V below it.
func (n *Node) sharedSurplusPeerLocked(info PeerInfo, now time.Time) *peer {
	if info.Degree >= n.cfg.MinDegree || len(info.Neighbors) > info.Degree {
		return nil
	}
	var choice *peer
	bestDegree := n.cfg.MinDegree
	for _, id := range info.Neighbors {
		p := n.peers[id]
		if p == nil || p.report.info.Degree <= bestDegree || now.Sub(p.report.received) >= 2*n.cfg.LeaseTTL {
			continue
		}
		if slices.Contains(p.report.info.Neighbors, info.ID) {
			choice, bestDegree = p, p.report.info.Degree
		}
	}
	return choice
}

func (n *Node) candidate() (PeerInfo, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	full := len(n.peers)+len(n.pending) >= n.cfg.MaxDegree
	if n.closed || (full && len(n.pending) != 0) {
		return PeerInfo{}, false
	}
	now := n.cfg.Now()
	var choice PeerInfo
	count := 0
	for id, entry := range n.known {
		info := entry.info
		_, pending := n.pending[id]
		if info.Addr == "" || info.Degree >= n.cfg.MaxDegree || n.peers[id] != nil ||
			pending || now.Sub(entry.received) >= 2*n.cfg.LeaseTTL {
			continue
		}
		if full && n.sharedSurplusPeerLocked(info, now) == nil {
			continue
		}
		count++
		if rand.Intn(count) == 0 {
			choice = info
		}
	}
	return choice, count > 0
}

func (n *Node) replenish() {
	for i := 0; i < n.cfg.MinDegree; i++ {
		// Below the minimum repair aggressively; above it attempt only one
		// spare-slot connection per tick to bridge disconnected submeshes.
		if i > 0 && n.Degree() >= n.cfg.MinDegree {
			return
		}
		p, ok := n.candidate()
		if !ok {
			return
		}
		ctx, cancel := context.WithTimeout(n.ctx, n.cfg.HeartbeatInterval)
		c, err := n.cfg.Dial(ctx, p)
		if err == nil {
			err = n.attach(ctx, c, p.ID)
		}
		cancel()
		if err != nil {
			n.mu.Lock()
			if old := n.known[p.ID]; !old.info.At.After(p.At) {
				delete(n.known, p.ID)
			}
			n.mu.Unlock()
		}
	}
}

func (n *Node) maintain() {
	defer n.wg.Done()
	ticker := time.NewTicker(n.cfg.HeartbeatInterval)
	defer ticker.Stop()
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	var haveTick <-chan time.Time
	for {
		select {
		case <-n.ctx.Done():
			return
		case <-n.haveWake:
			if haveTick == nil {
				timer.Reset(haveDelay)
				haveTick = timer.C
			}
		case <-haveTick:
			if n.requestHaves() {
				timer.Reset(haveDelay)
			} else {
				haveTick = nil
			}
		case <-ticker.C:
			h := n.ownHeartbeat()
			n.flood(jsonFrame(KindHeartbeat, h), "")
			n.pruneKnown(n.cfg.Now())
			n.election.Prune(n.cfg.Now())
			n.advertisePeers()
			n.retryPull()
		}
	}
}

func (n *Node) repairNeighbors() {
	defer n.wg.Done()
	ticker := time.NewTicker(n.cfg.HeartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-n.ctx.Done():
			return
		case <-ticker.C:
			n.replenish()
		}
	}
}

func encodeDelta(id string, seq uint64, payload []byte) ([]byte, error) {
	if id == "" || len(id) > 65535 || seq == 0 || len(payload) > MaxFrameSize-11-len(id) {
		return nil, fmt.Errorf("mesh: invalid delta ID, sequence or length")
	}
	wire := make([]byte, 10+len(id)+len(payload))
	binary.BigEndian.PutUint64(wire, seq)
	binary.BigEndian.PutUint16(wire[8:], uint16(len(id)))
	copy(wire[10:], id)
	copy(wire[10+len(id):], payload)
	return wire, nil
}

func decodeDelta(wire []byte) (Delta, bool) {
	if len(wire) < 10 {
		return Delta{}, false
	}
	seq := binary.BigEndian.Uint64(wire)
	size := int(binary.BigEndian.Uint16(wire[8:]))
	if seq == 0 || size == 0 || 10+size > len(wire) {
		return Delta{}, false
	}
	return Delta{ID: string(wire[10 : 10+size]), Seq: seq, Payload: wire[10+size:]}, true
}

func (n *Node) BroadcastDelta(msgID string, seq uint64, payload []byte) error {
	wire, err := encodeDelta(msgID, seq, payload)
	if err != nil {
		return err
	}
	d, _ := decodeDelta(wire)
	n.acceptDelta(d, wire, nil)
	return nil
}

func (n *Node) acceptDelta(d Delta, wire []byte, sender *peer) {
	n.deliveryMu.Lock()
	var leader string
	if sender != nil && n.cfg.ValidateDelta != nil {
		leader = n.Leader()
		if n.seen.contains(d.ID) || !n.cfg.ValidateDelta(d, leader) {
			n.deliveryMu.Unlock()
			return
		}
	}
	if n.seen.Seen(d.ID) {
		n.deliveryMu.Unlock()
		return
	}
	n.seqMu.Lock()
	newStream := leader != "" && leader != n.streamLeader
	if newStream {
		// A step may beat its leader's snapshot. Buffer in that leader's
		// own history and wait for the baseline before delivering anything.
		n.evictHistoryLocked(0)
		n.streamLeader, n.lastSeq = leader, 0
		n.waitForSnapshotLocked()
	}
	next := n.lastSeq + 1
	if h := &n.haves[d.Seq%HistorySize]; h.seq == d.Seq && h.id == d.ID {
		*h = haveEntry{}
	}
	slot := &n.history[d.Seq%HistorySize]
	if slot.delta.Seq < d.Seq {
		*slot = historyEntry{delta: d, wire: wire}
	}
	if d.Seq > n.highSeq {
		n.highSeq = d.Seq
	}
	resync := newStream && n.cfg.OnResync != nil
	if n.highSeq > n.lastSeq && n.highSeq-n.lastSeq > HistorySize && !n.resyncPending {
		n.waitForSnapshotLocked()
		resync = n.cfg.OnResync != nil
	}
	if n.resyncPending {
		n.pendingTail = max(n.pendingTail, d.Seq)
	}
	ready := n.drainReadyLocked()
	waiting := n.resyncPending
	available := n.highSeq
	n.seqMu.Unlock()

	except := ""
	if sender != nil {
		except = sender.info.ID
		if !waiting && d.Seq > next {
			sender.conn.TrySend(pullFrame(next, d.Seq-1))
		}
	}
	n.forwardDelta(d, wire, except)
	for _, d := range ready {
		n.cfg.OnDelta(d)
	}
	n.deliveryMu.Unlock()
	if resync {
		n.cfg.OnResync(next, available)
	}
}

// Every neighbor hears about each new delta, but only three get the eager
// full payload. Lazy neighbors pull once if eager delivery didn't reach them.
func (n *Node) forwardDelta(d Delta, wire []byte, except string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	peers := make([]*peer, 0, len(n.peers))
	for id, p := range n.peers {
		if id != except {
			peers = append(peers, p)
		}
	}
	rand.Shuffle(len(peers), func(i, j int) { peers[i], peers[j] = peers[j], peers[i] })
	have := Frame{Kind: KindHave, Payload: wire[:10+len(d.ID)]}
	for i, p := range peers {
		if i < eagerFanout {
			p.conn.TrySend(Frame{Kind: KindDelta, Payload: wire})
		} else {
			p.conn.TrySend(have)
		}
	}
}

func (n *Node) receiveHave(p *peer, wire []byte) {
	d, ok := decodeDelta(wire)
	if !ok || len(d.Payload) != 0 || n.seen.contains(d.ID) {
		return
	}
	n.seqMu.Lock()
	defer n.seqMu.Unlock()
	if n.resyncPending {
		n.pendingTail = max(n.pendingTail, d.Seq)
	}
	if d.Seq <= n.lastSeq {
		return
	}
	h := &n.haves[d.Seq%HistorySize]
	if h.seq > d.Seq {
		return
	}
	if h.seq == d.Seq && h.id == d.ID {
		if h.sender != p {
			h.backup = p
		}
		return
	}
	now := time.Now()
	*h = haveEntry{id: d.ID, seq: d.Seq, sender: p, received: now, due: now.Add(haveDelay)}
	select {
	case n.haveWake <- struct{}{}:
	default:
	}
}

// A short grace period lets the eager paths win before any redundant pull.
// At most one outstanding HAVE request per sequence is retained.
func (n *Node) requestHaves() bool {
	n.seqMu.Lock()
	defer n.seqMu.Unlock()
	now := time.Now()
	pending := false
	for i := range n.haves {
		h := &n.haves[i]
		if h.sender == nil {
			continue
		}
		if h.seq <= n.lastSeq || n.seen.contains(h.id) || now.Sub(h.received) >= 2*n.cfg.LeaseTTL {
			*h = haveEntry{}
			continue
		}
		if !peerOpen(h.sender) {
			h.sender, h.backup = h.backup, nil
			h.due = now
			if !peerOpen(h.sender) {
				*h = haveEntry{}
				continue
			}
		}
		pending = true
		if !now.Before(h.due) && h.sender.conn.TrySend(pullFrame(h.seq, h.seq)) {
			h.due = now.Add(n.cfg.HeartbeatInterval)
			if peerOpen(h.backup) {
				h.sender, h.backup = h.backup, h.sender
			}
		}
	}
	return pending
}

func peerOpen(p *peer) bool {
	if p == nil {
		return false
	}
	select {
	case <-p.conn.Done():
		return false
	default:
		return true
	}
}

// drainReadyLocked consumes the contiguous buffered sequence after a delta
// or an applied snapshot. Both deliveryMu and seqMu must be held.
func (n *Node) drainReadyLocked() []Delta {
	var ready []Delta
	if n.resyncPending {
		return ready
	}
	for n.lastSeq < n.highSeq {
		entry := n.history[(n.lastSeq+1)%HistorySize]
		if entry.delta.Seq != n.lastSeq+1 {
			break
		}
		n.lastSeq++
		if n.cfg.OnDelta != nil {
			ready = append(ready, cloneDelta(entry.delta))
		}
	}
	return ready
}

func (n *Node) evictHistoryLocked(seq uint64) {
	for i := range n.history {
		if id := n.history[i].delta.ID; id != "" {
			n.seen.Forget(id)
		}
	}
	for i := range n.haves {
		if id := n.haves[i].id; id != "" {
			n.seen.Forget(id)
		}
	}
	clear(n.history[:])
	clear(n.haves[:])
	n.pendingTail = 0
	n.highSeq = seq
}

// ResetSequence acknowledges a snapshot applied through seq on the current
// leader stream and delivers any following contiguous buffered deltas.
func (n *Node) ResetSequence(seq uint64) {
	n.resetSequence("", seq)
}

// ResetStream installs a leader snapshot. Retain steps already buffered from
// that leader, including those that arrived before the snapshot.
func (n *Node) ResetStream(leader string, seq uint64) {
	n.resetSequence(leader, seq)
}

func (n *Node) resetSequence(leader string, seq uint64) {
	n.deliveryMu.Lock()
	n.seqMu.Lock()
	// A step received during confirmation may belong to either baseline.
	// Discard its payload, but a current snapshot must account for it.
	var discardedThrough uint64
	if leader != "" && n.streamLeader == leader && n.resyncPending && seq < n.lastSeq {
		discardedThrough = n.pendingTail
		n.evictHistoryLocked(seq)
	} else if leader != "" && n.streamLeader != leader {
		n.evictHistoryLocked(seq)
		n.streamLeader = leader
	}
	n.lastSeq = seq
	if seq > n.highSeq {
		n.highSeq = seq
	}
	high := n.highSeq
	// If the tail no longer fits in history, ask for a current snapshot.
	// Forget that unreachable tail so the reply can also establish a lower
	// baseline when the same node has become leader again.
	gap := high-seq > HistorySize
	if gap {
		n.evictHistoryLocked(seq)
	}
	request := gap || discardedThrough > seq
	n.pendingTail = 0
	if request {
		n.waitForSnapshotLocked()
	} else {
		n.resyncPending = false
	}
	ready := n.drainReadyLocked()
	n.seqMu.Unlock()
	for _, d := range ready {
		n.cfg.OnDelta(d)
	}
	n.deliveryMu.Unlock()
	if request && n.cfg.OnResync != nil {
		n.cfg.OnResync(seq+1, max(high, discardedThrough))
	}
}

func (n *Node) waitForSnapshotLocked() {
	n.resyncPending = true
	n.nextSnapshotRetry = n.cfg.Now().Add(n.cfg.LeaseTTL)
}

// ExpectSnapshot also covers a lost initial request before any step arrives.
func (n *Node) ExpectSnapshot(leader string) {
	n.deliveryMu.Lock()
	defer n.deliveryMu.Unlock()
	if leader == "" || leader != n.Leader() {
		return
	}
	n.seqMu.Lock()
	defer n.seqMu.Unlock()
	if n.streamLeader != leader {
		n.evictHistoryLocked(0)
		n.streamLeader, n.lastSeq = leader, 0
	}
	n.waitForSnapshotLocked()
}

// AwaitSnapshot discards an ambiguous or incompatible tail and suspends
// delivery until the consumer installs a fresh baseline.
func (n *Node) AwaitSnapshot(leader string, seq uint64) {
	n.deliveryMu.Lock()
	defer n.deliveryMu.Unlock()
	n.seqMu.Lock()
	defer n.seqMu.Unlock()
	if n.streamLeader == leader {
		n.evictHistoryLocked(seq)
		n.lastSeq = seq
		n.waitForSnapshotLocked()
	}
}

func cloneDelta(d Delta) Delta {
	d.Payload = append([]byte(nil), d.Payload...)
	return d
}

func (n *Node) LastSequence() uint64 {
	n.seqMu.Lock()
	defer n.seqMu.Unlock()
	return n.lastSeq
}

// NeedsResync reports whether delivery is waiting for a snapshot baseline.
func (n *Node) NeedsResync() (pending bool, expectedSeq, availableSeq uint64) {
	n.seqMu.Lock()
	defer n.seqMu.Unlock()
	if !n.resyncPending {
		return false, 0, 0
	}
	return true, n.lastSeq + 1, n.highSeq
}

func (n *Node) History(from, to uint64) []Delta {
	n.seqMu.Lock()
	defer n.seqMu.Unlock()
	var deltas []Delta
	for _, entry := range n.historyRange(from, to) {
		deltas = append(deltas, cloneDelta(entry.delta))
	}
	return deltas
}

// historyRange is called with seqMu held and returns entries in sequence order.
func (n *Node) historyRange(from, to uint64) []historyEntry {
	if from == 0 {
		from = 1
	}
	if n.highSeq >= HistorySize && from <= n.highSeq-HistorySize {
		from = n.highSeq - HistorySize + 1
	}
	if to > n.highSeq {
		to = n.highSeq
	}
	var entries []historyEntry
	if from > to {
		return entries
	}
	for seq := from; ; seq++ {
		entry := n.history[seq%HistorySize]
		if entry.delta.Seq == seq {
			entries = append(entries, entry)
		}
		if seq == to {
			break
		}
	}
	return entries
}

func pullFrame(from, to uint64) Frame {
	if to-from >= HistorySize {
		to = from + HistorySize - 1
	}
	var wire [16]byte
	binary.BigEndian.PutUint64(wire[:8], from)
	binary.BigEndian.PutUint64(wire[8:], to)
	return Frame{Kind: KindPullReq, Payload: wire[:]}
}

func (n *Node) respondPull(p *peer, wire []byte) {
	if len(wire) != 16 {
		return
	}
	from, to := binary.BigEndian.Uint64(wire), binary.BigEndian.Uint64(wire[8:])
	if from == 0 || from > to || to-from >= HistorySize {
		return
	}
	n.seqMu.Lock()
	entries := n.historyRange(from, to)
	n.seqMu.Unlock()
	for _, entry := range entries {
		if !p.conn.TrySend(Frame{Kind: KindPullResp, Payload: entry.wire}) {
			break
		}
	}
}

func (n *Node) retryPull() {
	n.seqMu.Lock()
	from, high := n.lastSeq+1, n.highSeq
	if n.resyncPending {
		now := n.cfg.Now()
		retry := !now.Before(n.nextSnapshotRetry)
		if retry {
			n.nextSnapshotRetry = now.Add(n.cfg.LeaseTTL)
		}
		n.seqMu.Unlock()
		if retry && n.cfg.OnResync != nil {
			n.cfg.OnResync(from, high)
		}
		return
	}
	n.seqMu.Unlock()
	if from >= high || high-from >= HistorySize {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	// Different map iteration order gives other neighbors a chance to repair.
	for _, p := range n.peers {
		if p.conn.TrySend(pullFrame(from, high-1)) {
			return
		}
	}
}

// BroadcastSync carries unordered, deduplicated application messages, separate
// from the single leader's contiguous step sequence.
func (n *Node) BroadcastSync(id string, payload []byte) error {
	wire, err := encodeDelta(id, 1, payload)
	if err != nil {
		return err
	}
	if !n.seen.Seen(id) {
		n.flood(Frame{Kind: KindSync, Payload: wire}, "")
	}
	return nil
}
