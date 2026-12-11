package profile

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"math"
	"net"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	fishcrypto "fishcome/internal/crypto"
	"fishcome/internal/mesh"
	"fishcome/internal/sim"
)

const runtimeDeltaKind = 2
const runtimeCheckpointKind = 3
const runtimeImportKind = 4

type RuntimeUpdate struct {
	State    []byte
	Pose     []byte
	Revision uint64
}

type runtimeSave struct {
	Checkpoint    *sim.Checkpoint             `json:"checkpoint"`
	Histories     map[string]*sim.HistoryCard `json:"histories"`
	Revision      uint64                      `json:"revision"`
	Layout        uint64                      `json:"layoutRevision"`
	OnlineSeconds float64                     `json:"onlineSeconds"`
	Known         []string                    `json:"known"`
	Remainder     float64                     `json:"remainder"`
	Serial        int64                       `json:"serial"`
}

// Runtime serializes all mutations, disk writes and view extraction for one
// profile. The launcher owns the lease clock and passes its sampled state in.
type Runtime struct {
	meshInbox          chan meshMessage
	meshResync         *meshResyncSignal
	meshDone           chan struct{}
	meshCtx            context.Context
	meshCancel         context.CancelFunc
	meshAddr           string
	nodeID             string
	placement          atomic.Pointer[sim.PlacementSnapshot]
	mu                 sync.Mutex
	Profile            *Profile
	World              *sim.AmbientWorld
	Archives           *sim.ArchiveState
	Histories          map[string]*sim.HistoryCard
	PriorCheckpoint    *sim.Checkpoint
	Node               *mesh.Node
	Identity           Identity
	OnlineLease        *OnlineLease
	TopologyRev        uint64
	secret             *ecdsa.PrivateKey
	now                int64
	lastOnline         int64
	onlineSeconds      float64
	seq                uint64
	changes            int
	tracker            *sim.DeltaTracker
	order              []string
	subscribers        map[chan RuntimeUpdate]struct{}
	known              []string
	closed             bool
	replacementPending bool
	pendingInvite      string
	nextReconnect      time.Time
	lastLeader         string
	streamLeader       string
	appliedStepSeq     uint64 // Applied to World, independently of mesh delivery to the inbox.
	streamRevision     uint64 // Sender's revision at the last installed snapshot from streamLeader.
	snapshotConfirm    *snapshotConfirmation
	nextLeaderSeq      uint64 // First unused baseline if this process becomes leader again.
	reconnecting       atomic.Bool
	reconnectWG        sync.WaitGroup
}

func newID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	b[6] = b[6]&15 | 64
	b[8] = b[8]&63 | 128
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func NewRuntime(p *Profile, now time.Time) (*Runtime, error) {
	r := &Runtime{Profile: p, now: now.UnixMilli(), subscribers: map[chan RuntimeUpdate]struct{}{}, Histories: map[string]*sim.HistoryCard{}, Archives: &sim.ArchiveState{Version: 1, Chunks: map[string]*sim.ArchiveManifest{}}}
	s := p.Store.RecoveredSnapshot()
	r.seq = s.CommitSeq
	var saved runtimeSave
	// Migration snapshots contain the checkpoint under the same member.
	if len(s.Payload) > 0 {
		if err := decodeRuntimeSave(s.Payload, &saved); err != nil {
			return nil, err
		}
	} else if len(p.state.Checkpoint) > 0 {
		raw, err := json.Marshal(p.state)
		if err != nil {
			return nil, err
		}
		if err = decodeRuntimeSave(raw, &saved); err != nil {
			return nil, err
		}
	}
	for _, f := range p.Store.RecoveredFrames() {
		r.seq = f.Seq
		switch f.Kind {
		case runtimeImportKind:
			if err := materializeRuntimeImport(p, f.Payload); err != nil {
				return nil, err
			}
			if err := decodeRuntimeSave(f.Payload, &saved); err != nil {
				return nil, err
			}
		case 1, runtimeCheckpointKind:
			if err := decodeRuntimeSave(f.Payload, &saved); err != nil {
				return nil, err
			}
		case runtimeDeltaKind:
			if saved.Checkpoint == nil || saved.Checkpoint.World == nil {
				return nil, errors.New("delta without runtime checkpoint")
			}
			if len(f.Payload) < 40 {
				return nil, errors.New("short runtime WAL frame")
			}
			meta := f.Payload[:40]
			saved.Checkpoint.LastOnlineAt = int64(binary.LittleEndian.Uint64(meta))
			saved.OnlineSeconds = math.Float64frombits(binary.LittleEndian.Uint64(meta[8:]))
			saved.Remainder = math.Float64frombits(binary.LittleEndian.Uint64(meta[16:]))
			saved.Serial = int64(binary.LittleEndian.Uint64(meta[24:]))
			saved.Revision = binary.LittleEndian.Uint64(meta[32:])
			if err := sim.ApplyStepDelta(saved.Checkpoint.World, f.Payload[40:]); err != nil {
				return nil, err
			}
			saved.Checkpoint.At = saved.Checkpoint.World.Tick

			saved.Layout = saved.Checkpoint.World.LayoutRevision()
		}
	}
	if err := r.loadIdentity(); err != nil {
		return nil, err
	}
	if err := r.restore(saved); err != nil {
		return nil, err
	}
	if raw, err := LoadPriorWorld(p.Dir); err == nil {
		var prior runtimeSave
		if err = decodeRuntimeSave(raw, &prior); err != nil {
			return nil, err
		}
		if err = r.hydrateArchives(prior.Checkpoint); err != nil {
			return nil, err
		}
		r.PriorCheckpoint = prior.Checkpoint
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := r.checkpoint(); err != nil {
		return nil, err
	}
	if r.PriorCheckpoint != nil {
		_, rootPresent := r.World.Roots[r.PriorCheckpoint.World.ID]
		if card := r.Histories[r.PriorCheckpoint.World.ID]; rootPresent && card != nil && card.Status == "corrected" {
			if err := ClearPriorWorld(p.Dir); err != nil {
				return nil, err
			}
			r.PriorCheckpoint = nil
		}
	}
	return r, nil
}

func (r *Runtime) loadIdentity() error {
	identity, err := r.Profile.LoadIdentity()
	if errors.Is(err, os.ErrNotExist) {
		pub, priv, key, e := fishcrypto.GenerateKeyJWK()
		if e != nil {
			return e
		}
		actor, e := fishcrypto.ActorID(pub)
		if e != nil {
			return e
		}
		identity = Identity{Pub: pub, Secret: priv, Actor: actor}
		if e = r.Profile.SaveIdentity(identity); e != nil {
			return e
		}
		r.secret = key
	} else if err != nil {
		return err
	} else {
		r.secret, err = fishcrypto.ParsePrivateKeyJWK(identity.Secret)
		if err != nil {
			return err
		}
	}
	if r.nodeID == "" || r.Identity.Actor != identity.Actor {
		r.nodeID = identity.Actor[:16] + "-" + strings.ReplaceAll(newID(), "-", "")[:19]
	}
	r.Identity = identity
	return nil
}

func decodeRuntimeSave(raw []byte, out *runtimeSave) error {
	var envelope struct {
		Checkpoint    json.RawMessage             `json:"checkpoint"`
		Histories     map[string]*sim.HistoryCard `json:"histories"`
		Revision      uint64                      `json:"revision"`
		Layout        uint64                      `json:"layoutRevision"`
		OnlineSeconds float64                     `json:"onlineSeconds"`
		Known         []string                    `json:"known"`
		Remainder     float64                     `json:"remainder"`
		Serial        int64                       `json:"serial"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return err
	}
	*out = runtimeSave{Histories: envelope.Histories, Revision: envelope.Revision, Layout: envelope.Layout, OnlineSeconds: envelope.OnlineSeconds, Known: envelope.Known, Remainder: envelope.Remainder, Serial: envelope.Serial}
	if len(envelope.Checkpoint) == 0 || string(envelope.Checkpoint) == "null" {
		return nil
	}
	var cp struct {
		World         json.RawMessage             `json:"world"`
		At            int64                       `json:"at"`
		LastOnlineAt  int64                       `json:"lastOnlineAt"`
		Archives      *sim.ArchiveState           `json:"archives"`
		ArchivedChats map[string]*sim.ChatMessage `json:"archivedChats"`
		Archived      *sim.MergeArchiveData       `json:"archived"`
	}
	if err := json.Unmarshal(envelope.Checkpoint, &cp); err != nil {
		return err
	}
	if len(cp.World) == 0 || string(cp.World) == "null" {
		return nil
	}
	w, err := sim.DecodeWorld(cp.World)
	if err != nil {
		return err
	}
	w.RestoreLayoutRevision(envelope.Layout)
	if cp.Archives == nil {
		var owner struct {
			Archives *sim.ArchiveState `json:"archives"`
		}
		if err = json.Unmarshal(cp.World, &owner); err != nil {
			return err
		}
		cp.Archives = owner.Archives
	}
	out.Checkpoint = &sim.Checkpoint{World: w, At: cp.At, LastOnlineAt: cp.LastOnlineAt, Archives: cp.Archives, ArchivedChats: cp.ArchivedChats, Archived: cp.Archived}
	return nil
}

func (r *Runtime) restore(saved runtimeSave) error {
	cp := saved.Checkpoint
	r.Archives = &sim.ArchiveState{Version: 1, Chunks: map[string]*sim.ArchiveManifest{}}
	if err := r.hydrateArchives(cp); err != nil {
		return err
	}
	r.Histories = saved.Histories
	if r.Histories == nil {
		r.Histories = map[string]*sim.HistoryCard{}
	}
	r.known = saved.Known
	r.TopologyRev = saved.Revision
	r.onlineSeconds = saved.OnlineSeconds
	if saved.Revision > 0 {
		r.Identity.Remainder = saved.Remainder
		r.Identity.Serial = max(r.Identity.Serial, saved.Serial)
	}
	if cp != nil {
		r.lastOnline = cp.LastOnlineAt
		if r.lastOnline == 0 {
			r.lastOnline = cp.At
		}
		if cp.Archives != nil {
			r.Archives = cp.Archives
		}
		for _, op := range cp.World.Ops {
			if op.Kind == "earn" && op.Actor == r.Identity.Actor {
				r.Identity.Serial = max(r.Identity.Serial, int64(op.Serial))
			}
		}
	}
	if cp != nil && cp.World.Tick == r.now && r.now-r.lastOnline < sim.OfflineLifeMS {
		r.World = cp.World
	} else {
		result := sim.RestoreCheckpoint(cp, r.now, newID())
		r.World = result.World
		if result.Expired && cp != nil {
			prior, err := json.Marshal(saved)
			if err != nil {
				return err
			}
			if err = SavePriorWorld(r.Profile.Dir, prior); err != nil {
				return err
			}
			r.PriorCheckpoint = cp
			roots := slices.Collect(maps.Keys(cp.World.Roots))
			slices.Sort(roots)
			chats := maps.Clone(cp.World.Chats)
			if chats == nil {
				chats = map[string]*sim.ChatMessage{}
			}
			maps.Copy(chats, cp.ArchivedChats)
			cardID := cp.World.ID
			if len(roots) > 0 {
				cardID = roots[0]
			}
			card := &sim.HistoryCard{ID: cardID, Roots: roots, At: r.now, ExpiresAt: result.ExpiresAt, Status: "ended", Chats: chats, ChatCount: len(chats), Archives: cp.Archives, ArchiveRoots: maps.Clone(cp.World.Roots)}
			r.Histories[card.ID] = card
			r.Archives = &sim.ArchiveState{Version: 1, Chunks: map[string]*sim.ArchiveManifest{}}
			r.lastOnline = r.now
		}
		r.TopologyRev++
	}
	r.World.RulesV2 = true
	if cp != nil && r.World.ID == cp.World.ID {
		r.World.ArchivedLastMeals = cp.World.ArchivedLastMeals
		r.World.ArchivedGrassMeals = cp.World.ArchivedGrassMeals
	} else if cp != nil {
		r.World.ArchivedLastMeals = nil
		r.World.ArchivedGrassMeals = nil
	}
	if cp != nil && (r.World != cp.World || r.World.Origins == nil) {
		sim.RebuildOrigins(r.World)
	}
	if r.lastOnline == 0 {
		r.lastOnline = r.now
	}
	if r.World.Life == nil {
		r.World.Life = sim.NewLife(r.now)
	}
	r.order = sim.FishOrder(r.World)
	return nil
}
func (r *Runtime) save() runtimeSave {
	return runtimeSave{Checkpoint: &sim.Checkpoint{World: r.World, At: r.World.Tick, LastOnlineAt: r.lastOnline, Archives: r.Archives}, Histories: r.Histories, Revision: r.TopologyRev, Layout: r.World.LayoutRevision(), OnlineSeconds: r.onlineSeconds, Known: r.known, Remainder: r.Identity.Remainder, Serial: r.Identity.Serial}
}
func (r *Runtime) checkpoint() error {
	r.placement.Store(sim.NewPlacementSnapshot(r.World, r.Identity.Actor))
	raw, err := json.Marshal(r.save())
	if err != nil {
		return err
	}
	seq, err := r.Profile.Store.Append(runtimeCheckpointKind, raw, true)
	if err != nil {
		return err
	}
	r.seq = seq
	r.tracker, err = sim.NewDeltaTracker(r.World)
	if err != nil {
		return err
	}
	r.changes = 0
	return r.Profile.Store.Compact(r.seq, raw)
}
func (r *Runtime) persist(topology bool, durable bool) ([]byte, error) {
	r.placement.Store(sim.NewPlacementSnapshot(r.World, r.Identity.Actor))
	curr, err := sim.NewDeltaTracker(r.World)
	if err != nil {
		return nil, err
	}
	topology = topology || sim.ViewRecordsChanged(r.tracker, curr)
	raw, err := sim.EncodeStepDelta(r.tracker, curr, r.World)
	if err != nil {
		return nil, err
	}
	rev := r.TopologyRev
	if topology {
		rev++
	}
	payload := make([]byte, 40, 40+len(raw))
	binary.LittleEndian.PutUint64(payload, uint64(r.lastOnline))
	binary.LittleEndian.PutUint64(payload[8:], math.Float64bits(r.onlineSeconds))
	binary.LittleEndian.PutUint64(payload[16:], math.Float64bits(r.Identity.Remainder))
	binary.LittleEndian.PutUint64(payload[24:], uint64(r.Identity.Serial))
	binary.LittleEndian.PutUint64(payload[32:], rev)
	seq, err := r.Profile.Store.Append(runtimeDeltaKind, append(payload, raw...), durable)
	if err != nil {
		return nil, err
	}
	r.seq = seq
	r.tracker = curr
	r.changes++
	if topology {
		r.TopologyRev++
		r.order = sim.FishOrder(r.World)
	}
	if r.changes >= 120 {
		if err = r.checkpoint(); err != nil {
			return nil, err
		}
	}
	return raw, nil
}

func (r *Runtime) Advance(now time.Time, active bool, onlineSeconds float64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.writable(); err != nil {
		return err
	}
	r.now = now.UnixMilli()
	if r.Node != nil {
		r.Node.SetOnline(active)
		isolated := r.Node.Degree() == 0
		if !active || !isolated {
			r.nextReconnect = time.Time{}
		}
		if isolated {
			r.observeLeader("")
			if active && len(r.known) > 0 && !now.Before(r.nextReconnect) {
				r.nextReconnect = now.Add(mesh.LeaseTTL)
				r.startReconnectKnownLocked()
			}
		} else if active {
			r.observeLeader(r.Node.Leader())
		}
	}
	if !active {
		r.onlineSeconds = onlineSeconds
		return nil
	}
	if r.lastOnline > 0 && r.now-r.lastOnline >= sim.OfflineLifeMS {
		if err := r.restore(r.save()); err != nil {
			return err
		}
		if err := r.checkpoint(); err != nil {
			return err
		}
		r.publish(true, nil)
	}
	r.lastOnline = r.now
	elapsed := onlineSeconds - r.onlineSeconds
	if elapsed > 0 {
		r.Identity.Remainder += elapsed
	}
	r.onlineSeconds = onlineSeconds
	var earned []*sim.Operation
	for r.Identity.Remainder >= 3600 {
		op := &sim.Operation{Kind: "earn", Serial: int(r.Identity.Serial + 1)}
		if err := r.signAndApply(op); err != nil {
			return err
		}
		r.Identity.Serial++
		r.Identity.Remainder -= 3600
		earned = append(earned, op)
	}
	if (r.Node != nil && r.Node.Degree() > 0 && !r.Node.IsLeader()) || r.now-r.World.Tick < 500 {
		if len(earned) > 0 {
			if _, err := r.persist(true, true); err != nil {
				return err
			}
			r.publish(true, nil)
			for _, op := range earned {
				r.broadcastCommand("op", op)
			}
		}
		return nil
	}
	oldRev := r.World.LayoutRevision()
	viewRev := r.TopologyRev
	oldOrder := r.order
	prior := sim.CapturePoses(r.World, oldOrder)
	r.World.Step(r.now)
	topology := oldRev != r.World.LayoutRevision()
	trails := sim.PoseTrails(r.World, oldOrder, prior)
	topology = topology || len(earned) > 0 || sim.ViewChangedWorld(r.tracker, r.World)
	// Pure motion is visible immediately. Tick WAL writes are group-committed.
	if !topology {
		r.publish(false, trails)
	}
	raw, err := r.persist(topology, false)
	if err != nil {
		return err
	}
	topology = r.TopologyRev != viewRev
	if topology {
		r.publish(true, poseTrailsForOrder(r.World, oldOrder, prior, r.order, trails))
	}
	r.broadcastStep(raw)
	return nil
}

func poseTrailsForOrder(w *sim.AmbientWorld, oldOrder []string, prior []sim.Pose, newOrder []string, oldTrails []uint8) []uint8 {
	if slices.Equal(oldOrder, newOrder) {
		return oldTrails
	}
	byID := make(map[string]sim.Pose, len(oldOrder))
	for i, id := range oldOrder {
		if i < len(prior) {
			byID[id] = prior[i]
		}
	}
	aligned := make([]sim.Pose, len(newOrder))
	for i, id := range newOrder {
		if p, ok := byID[id]; ok {
			aligned[i] = p
		} else if f := w.Fishes[id]; f != nil {
			aligned[i] = sim.Pose{X: f.X, Y: f.Y, Facing: f.Facing}
		}
	}
	return sim.PoseTrails(w, newOrder, aligned)
}

func (r *Runtime) signEnvelope(kind, id string, body any) ([]byte, error) {
	value := struct {
		ID    string         `json:"id"`
		Kind  string         `json:"kind"`
		From  string         `json:"from"`
		Actor string         `json:"actor"`
		Key   fishcrypto.JWK `json:"key"`
		Body  any            `json:"body"`
	}{id, kind, r.nodeID, r.Identity.Actor, r.Identity.Pub, body}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return nil, err
	}
	raw := bytes.TrimSpace(b.Bytes())
	sig, err := fishcrypto.SignRaw(r.secret, raw)
	if err != nil {
		return nil, err
	}
	return append(raw[:len(raw)-1], []byte(`,"signature":"`+base64.StdEncoding.EncodeToString(sig)+`"}`)...), nil
}
func (r *Runtime) signAndApply(op *sim.Operation) error {
	// Decode a proof-free command into a new typed operation so rawBody from
	// browser JSON cannot be retained across server-owned field changes.
	v := sim.Operation{ID: op.ID, Kind: op.Kind, Nick: r.Identity.Nick, Name: op.Name, Gender: op.Gender, X: op.X, Y: op.Y, Cells: op.Cells, Cost: op.Cost, Cell: op.Cell, Scene: op.Scene, Ch: op.Ch, Color: op.Color, Factor: op.Factor, Serial: op.Serial, Inviter: op.Inviter, RegisteredAt: op.RegisteredAt, Invitation: op.Invitation, Actor: r.Identity.Actor, T: r.now}
	if v.ID == "" {
		v.ID = newID()
	}
	if v.Kind == "earn" {
		v.ID = fmt.Sprintf("%s:hour:%d", v.Actor, v.Serial)
	}
	if v.Kind == "referral" {
		v.ID = v.Actor + ":referral"
		v.Cost = 0
		v.T = max(r.now, v.RegisteredAt)
	}
	v.Roots = slices.Collect(maps.Keys(r.World.Roots))
	slices.Sort(v.Roots)
	proof, err := r.signEnvelope("op", newID(), &v)
	if err != nil {
		return err
	}
	v.Proof = proof
	if err = r.World.Apply(&v, r.now); err != nil {
		return err
	}
	*op = v
	return nil
}
func (r *Runtime) SubmitOp(op *sim.Operation) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.writable(); err != nil {
		return err
	}
	if op == nil {
		return errors.New("missing operation")
	}
	if op.Kind == "earn" || op.Kind == "referral" || op.Genesis != "" {
		return errors.New("reserved operation")
	}
	if err := r.signAndApply(op); err != nil {
		return err
	}
	if _, err := r.persist(true, true); err != nil {
		return err
	}
	r.publish(true, nil)
	r.broadcastCommand("op", op)
	return nil
}
func (r *Runtime) SubmitChat(text, nick string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.writable(); err != nil {
		return err
	}
	if nick == "" {
		nick = r.Identity.Nick
	}
	roots := slices.Collect(maps.Keys(r.World.Roots))
	slices.Sort(roots)
	raw, err := r.signEnvelope("chat", newID(), sim.ChatBody{Text: text, Nick: nick, T: r.now, Roots: roots})
	if err != nil {
		return err
	}
	var msg sim.ChatMessage
	if err = json.Unmarshal(raw, &msg); err != nil {
		return err
	}
	if err = r.World.AddChat(&msg); err != nil {
		return err
	}
	if _, err = r.persist(true, true); err != nil {
		return err
	}
	r.publish(true, nil)
	r.broadcastCommand("chat", &msg)
	return nil
}

func (r *Runtime) viewState() map[string]any {
	state := sim.BuildViewState(r.World, r.Identity.Actor)
	state["topologyRev"] = r.TopologyRev
	state["histories"] = r.Histories
	state["actor"] = r.Identity.Actor
	state["nick"] = r.Identity.Nick
	state["remainder"] = r.Identity.Remainder
	state["archives"] = r.Archives
	state["peers"] = r.peersStatusLocked()
	state["onlineSeconds"] = r.onlineSeconds
	state["lastOnlineAt"] = r.lastOnline
	return state
}
func (r *Runtime) ViewState() json.RawMessage {
	r.mu.Lock()
	defer r.mu.Unlock()
	raw, _ := json.Marshal(r.viewState())
	return raw
}
func (r *Runtime) update(full bool, trails []uint8) RuntimeUpdate {
	u := RuntimeUpdate{Revision: r.TopologyRev, Pose: sim.EncodePoseFrame(r.World, r.order, trails, r.TopologyRev)}
	if full {
		u.State, _ = json.Marshal(map[string]any{"kind": "state", "state": r.viewState()})
	}
	return u
}
func (r *Runtime) Subscribe() (chan RuntimeUpdate, func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ch := make(chan RuntimeUpdate, 1)
	if r.closed {
		close(ch)
		return ch, func() {}
	}
	r.subscribers[ch] = struct{}{}
	ch <- r.update(true, nil)
	return ch, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if _, ok := r.subscribers[ch]; ok {
			delete(r.subscribers, ch)
			close(ch)
		}
	}
}
func (r *Runtime) publish(full bool, trails []uint8) {
	if len(r.subscribers) == 0 {
		return
	}
	u := r.update(full, trails)
	for ch := range r.subscribers {
		select {
		case ch <- u:
		default:
			var old RuntimeUpdate
			select {
			case old = <-ch:
			default:
			}
			next := u
			if len(next.State) == 0 && len(old.State) > 0 && old.Revision == next.Revision {
				next.State = old.State
			}
			ch <- next
		}
	}
}
func (r *Runtime) FishDetail(id string) any {
	r.mu.Lock()
	defer r.mu.Unlock()
	f := r.World.Fishes[id]
	if f == nil {
		return nil
	}
	catalog := sim.FishCatalog(&r.World.BreedingWorld)
	meals := []int64{}
	for _, c := range r.World.Cells {
		for _, ev := range c.Path {
			if ev.Reason == "eat" && ev.Target == id {
				meals = append(meals, ev.T)
			}
		}
	}
	if at, ok := r.World.ArchivedLastMeals[id]; ok {
		meals = append(meals, at)
	}
	slices.Sort(meals)
	meals = slices.Compact(meals)
	value := map[string]any{"fish": f, "status": sim.ComputeFishStatus(*f, r.World.Travel[id], meals, r.World.Tick), "life": sim.FishLifeText(r.World, id, r.World.Tick), "origin": catalog[id], "breeding": sim.ActiveBreedingFor(r.World.Breeding, id, true), "travel": r.World.Travel[id], "stories": sim.StoriesFor(r.World.Life, catalog, f.Actor)}
	raw, _ := json.Marshal(value)
	return json.RawMessage(raw)
}
func (r *Runtime) Pedigree(id string) any {
	r.mu.Lock()
	defer r.mu.Unlock()
	return sim.FamilyTree(sim.FishCatalog(&r.World.BreedingWorld), id)
}
func (r *Runtime) PlacementCheck(kind string, x, y int, cells []sim.DrawingCell, sceneID string, factor float64) string {
	p := r.placement.Load()
	if p == nil {
		return "runtime unavailable"
	}
	return p.Check(kind, x, y, cells, sceneID, factor)
}
func (r *Runtime) WorldJSON() json.RawMessage {
	r.mu.Lock()
	defer r.mu.Unlock()
	raw, _ := sim.BrowserWorldJSON(r.World, r.Archives)
	return raw
}
func (r *Runtime) DiagnosticsScan() any {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.diagnostics()
}
func (r *Runtime) diagnostics() any {
	catalog := sim.FishCatalog(&r.World.BreedingWorld)
	invalid := []string{}
	for id, f := range r.World.Fishes {
		if o := catalog[id]; o == nil || o.Actor != f.Actor || o.Created != f.Created {
			invalid = append(invalid, id)
		}
	}
	slices.Sort(invalid)
	return map[string]any{"fishCount": len(r.World.Fishes), "invalidOrigins": invalid}
}
func (r *Runtime) DiagnosticsRepair() (any, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.writable(); err != nil {
		return nil, err
	}
	repaired := sim.RepairVerifiedOrigins(r.World)
	sim.RepairLocalMagma(r.World.Population)
	result := sim.ReconcileGeometry(r.World, r.now)
	if _, err := r.persist(true, true); err != nil {
		return nil, err
	}
	r.publish(true, nil)
	return map[string]any{"repairedOrigins": repaired, "geometry": result, "scan": r.diagnostics()}, nil
}
func (r *Runtime) SetNick(nick string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.writable(); err != nil {
		return err
	}
	if len(sim.EncodeWTF16(nick)) > 30 {
		return errors.New("nickname too long")
	}
	if r.Identity.Nick == "" && len(r.Identity.Registration) == 0 {
		prior := false
		for _, ops := range []map[string]*sim.Operation{r.World.Ops, r.World.ArchivedOps} {
			for _, op := range ops {
				if op.Actor == r.Identity.Actor && op.Genesis == "" {
					prior = true
					break
				}
			}
		}
		if !prior {
			r.Identity.Registration, _ = json.Marshal(registrationState{At: r.now})
		}
	}
	r.Identity.Nick = nick
	if err := r.Profile.SaveIdentity(r.Identity); err != nil {
		return err
	}
	r.World.Participants[r.Identity.Actor] = nick
	if _, err := r.persist(true, true); err != nil {
		return err
	}
	r.publish(true, nil)
	return r.broadcast("nick", nick)
}
func (r *Runtime) Hello() map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	leader := ""
	if r.Node != nil {
		leader = r.Node.Leader()
	}
	return map[string]any{"actor": r.Identity.Actor, "nick": r.Identity.Nick, "nodeId": r.nodeID, "leaderId": leader, "topologyRev": r.TopologyRev}
}
func (r *Runtime) GetArchiveEncoded(id string) (string, error) {
	raw, err := r.Profile.Store.GetArchiveRaw(id)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(raw), nil
}
func (r *Runtime) ExportBackup() ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.writable(); err != nil {
		return nil, err
	}
	if err := r.syncBackupState(); err != nil {
		return nil, err
	}
	var b bytes.Buffer
	err := r.Profile.ExportBackup(&b)
	return b.Bytes(), err
}
func (r *Runtime) syncBackupState() error {
	p := r.Profile
	p.mu.Lock()
	defer p.mu.Unlock()
	next, err := r.backupState()
	if err != nil {
		return err
	}
	_, err = p.saveState(next)
	return err
}

func (r *Runtime) backupState() (profileState, error) {
	var next profileState
	var err error
	next.Identity, err = json.Marshal(r.Identity)
	if err != nil {
		return profileState{}, err
	}
	world, err := sim.BrowserWorldJSON(r.World, r.Archives)
	if err != nil {
		return profileState{}, err
	}
	next.Checkpoint, err = json.Marshal(map[string]any{"world": json.RawMessage(world), "at": r.World.Tick, "lastOnlineAt": r.lastOnline})
	if err != nil {
		return profileState{}, err
	}
	next.Histories, err = json.Marshal(r.Histories)
	if err != nil {
		return profileState{}, err
	}
	next.Known, err = json.Marshal(r.known)
	if err != nil {
		return profileState{}, err
	}
	return next, nil
}
func (r *Runtime) ImportBackup(raw []byte) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.writable(); err != nil {
		return err
	}
	var preflight runtimeSave
	if err := decodeRuntimeSave(raw, &preflight); err != nil {
		return err
	}
	if preflight.Checkpoint != nil {
		w := preflight.Checkpoint.World
		for _, op := range w.Ops {
			if err := sim.VerifyOperationProof(op, w.Roots); err != nil {
				return err
			}
		}
		for _, table := range []map[string]*sim.ChatMessage{w.Chats, w.ChatSources} {
			for _, m := range table {
				if err := sim.VerifyChatProof(m); err != nil {
					return err
				}
			}
		}
	}
	var live *profileState
	if preflight.Checkpoint == nil {
		state, err := r.backupState()
		if err != nil {
			return err
		}
		live = &state
	}
	if err := r.Profile.importBackup(bytes.NewReader(raw), live, r.commitImport); err != nil {
		return err
	}
	return r.reload()
}

// The immutable archive chunks are already safely installed by importBackup.
// The WAL stores the whole profile state and its archive directory, rather
// than duplicating content-addressed chunk bodies.
func (r *Runtime) commitImport(next profileState) (bool, error) {
	var payload bytes.Buffer
	enc := json.NewEncoder(&payload)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(next); err != nil {
		return false, err
	}
	seq, err := r.Profile.Store.Append(runtimeImportKind, payload.Bytes(), true)
	if err != nil {
		return false, err
	}
	r.replacementPending = true
	if _, err = r.Profile.saveState(next); err != nil {
		return true, err
	}
	return true, r.Profile.Store.Compact(seq, payload.Bytes())
}

// Replaying an import WAL frame must replace identity.json before the
// runtime loads its key. Compaction occurs only after materialization.
func materializeRuntimeImport(p *Profile, payload []byte) error {
	var next profileState
	if err := json.Unmarshal(payload, &next); err != nil {
		return err
	}
	if _, err := decodeIdentity(next.Identity); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	_, err := p.saveState(next)
	return err
}

func (r *Runtime) writable() error {
	if r.closed {
		return os.ErrClosed
	}
	if r.replacementPending {
		return errors.New("profile replacement committed; reload required")
	}
	return nil
}

// ReplaceState serializes the durable replacement and reload with every
// runtime writer. The callback reports whether the replacement WAL boundary
// was reached even if materialization or compaction subsequently failed.
func (r *Runtime) ReplaceState(commit func() (bool, error)) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return os.ErrClosed
	}
	committed, err := commit()
	if committed {
		r.replacementPending = true
	}
	if err != nil {
		return err
	}
	if !committed {
		return nil
	}
	return r.reload()
}

func (r *Runtime) ReplacementPending() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.replacementPending
}

func (r *Runtime) CompleteReplacement() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return os.ErrClosed
	}
	if !r.replacementPending {
		return nil
	}
	return r.reload()
}

func (r *Runtime) Reload() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.writable(); err != nil {
		return err
	}
	return r.reload()
}
func (r *Runtime) reload() error {
	oldActor := r.Identity.Actor
	leaseSeconds := r.onlineSeconds
	if err := r.loadIdentity(); err != nil {
		return err
	}
	raw, err := json.Marshal(r.Profile.state)
	if err != nil {
		return err
	}
	var saved runtimeSave
	if err = decodeRuntimeSave(raw, &saved); err != nil {
		return err
	}
	nextRevision := r.TopologyRev + 1
	if err = r.restore(saved); err != nil {
		return err
	}
	r.TopologyRev = nextRevision
	r.onlineSeconds = leaseSeconds
	if oldActor != r.Identity.Actor {
		r.pendingInvite = ""
	}
	if oldActor != r.Identity.Actor && r.Node != nil {
		r.meshCancel()
		r.Node.Close()
		r.Node = nil
		r.lastLeader = ""
		r.streamLeader, r.snapshotConfirm = "", nil
		r.nextLeaderSeq = 0
		r.enableMeshLocked(r.meshAddr)
	}
	if err = r.checkpoint(); err != nil {
		return err
	}
	r.replacementPending = false
	r.publish(true, nil)
	return nil
}
func (r *Runtime) Close() error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil
	}
	r.closed = true
	node := r.Node
	if r.meshCancel != nil {
		r.meshCancel()
	}
	for ch := range r.subscribers {
		close(ch)
		delete(r.subscribers, ch)
	}
	var err error
	if !r.replacementPending {
		err = r.checkpoint()
		err = errors.Join(err, r.syncBackupState())
	}
	r.mu.Unlock()
	if node != nil {
		node.Close()
		<-r.meshDone
	}
	r.reconnectWG.Wait()
	return err
}

type meshMessage struct {
	d          mesh.Delta
	step, join bool
	resync     meshResyncCause
}

type meshResyncCause uint8

const (
	meshRetry         meshResyncCause = iota + 1
	meshInboxOverflow                 // Lost input must be recovered even if a snapshot just arrived.
)

// The callback runs under mesh.Node's delivery lock. Never acquire
// Runtime.mu here: a retained wake is independent of the bounded inbox.
type meshResyncSignal struct {
	mu      sync.Mutex
	pending meshResyncCause
	wake    chan struct{}
}

func (s *meshResyncSignal) signal(cause meshResyncCause) {
	s.mu.Lock()
	s.pending = max(s.pending, cause)
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}
func (s *meshResyncSignal) take() meshResyncCause {
	s.mu.Lock()
	defer s.mu.Unlock()
	pending := s.pending
	s.pending = 0
	return pending
}

func (r *Runtime) EnableMesh(addr string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.enableMeshLocked(addr)
}
func (r *Runtime) enableMeshLocked(addr string) {
	if r.Node != nil || r.closed {
		return
	}
	r.meshAddr = addr
	r.meshInbox = make(chan meshMessage, 128)
	r.meshDone = make(chan struct{})
	inbox, done := r.meshInbox, r.meshDone
	resync := &meshResyncSignal{wake: make(chan struct{}, 1)}
	r.meshResync = resync
	ctx, cancel := context.WithCancel(context.Background())
	r.meshCtx = ctx
	r.meshCancel = cancel
	enqueue := func(m meshMessage) {
		select {
		case inbox <- m:
		case <-ctx.Done():
		default:
			resync.signal(meshInboxOverflow)
		}
	}
	advertisedAddr := addr
	if strings.Contains(addr, "?profile=") && r.Identity.Actor != "" {
		advertisedAddr = addr + "&actor=" + r.Identity.Actor
	}
	localID := r.nodeID
	r.Node = mesh.NewNode(mesh.Config{ID: localID, Addr: advertisedAddr, Dial: func(ctx context.Context, p mesh.PeerInfo) (*mesh.Conn, error) {
		address, err := localMeshAddr(ctx, p.Addr)
		if err != nil {
			return nil, err
		}
		return mesh.DialUpgrade(ctx, address)
	}, ValidateDelta: func(d mesh.Delta, leader string) bool {
		return leader != localID && validLeaderStep(d, leader)
	}, OnPeer: func() { enqueue(meshMessage{join: true}) }, OnDelta: func(d mesh.Delta) { enqueue(meshMessage{d: d, step: true}) }, OnSync: func(d mesh.Delta) { enqueue(meshMessage{d: d}) }, OnResync: func(_, _ uint64) { resync.signal(meshRetry) }})
	go func() {
		defer close(done)
		handle := func(m meshMessage) {
			r.mu.Lock()
			defer r.mu.Unlock()
			if r.writable() == nil && ctx.Err() == nil {
				if err := r.receiveMesh(m); err != nil {
					log.Printf("profile mesh: %v", err)
				}
			}
		}
		for {
			select {
			case <-ctx.Done():
				return
			case m := <-inbox:
				handle(m)
			case <-resync.wake:
				// Drain the already queued batch before asking for the new
				// baseline. Bound the batch so continuous traffic cannot
				// indefinitely starve the resynchronization request.
				for n := len(inbox); n > 0; n-- {
					handle(<-inbox)
				}
				if cause := resync.take(); cause != 0 {
					handle(meshMessage{resync: cause})
				}
			}
		}
	}()
}
func localMeshAddr(ctx context.Context, address string) (string, error) {
	hostPort, rawQuery, hasQuery := strings.Cut(address, "?")
	host, port, err := net.SplitHostPort(hostPort)
	if err != nil {
		return "", err
	}
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
	if err != nil || len(ips) == 0 {
		return "", errors.New("peer address unavailable")
	}
	for _, ip := range ips {
		v := ip.To4()
		if !ip.IsLoopback() && !ip.IsPrivate() && !ip.IsLinkLocalUnicast() && !(v != nil && v[0] == 100 && v[1] >= 64 && v[1] <= 127) {
			return "", errors.New("peer must be on LAN")
		}
	}
	resolved := net.JoinHostPort(ips[0].String(), port)
	if hasQuery && rawQuery != "" {
		return resolved + "?" + rawQuery, nil
	}
	return resolved, nil
}
func (r *Runtime) startReconnectKnownLocked() {
	if r.closed || r.Node == nil || r.meshCtx == nil || len(r.known) == 0 {
		return
	}
	if !r.reconnecting.CompareAndSwap(false, true) {
		return
	}
	node := r.Node
	ctx := r.meshCtx
	invites := slices.Clone(r.known)
	if len(invites) > 12 {
		invites = invites[len(invites)-12:]
	}
	r.reconnectWG.Add(1)
	go func() {
		defer r.reconnectWG.Done()
		defer r.reconnecting.Store(false)
		for i := len(invites) - 1; i >= 0; i-- {
			if ctx.Err() != nil || node.Degree() > 0 {
				return
			}
			endpoint, inviterActor, err := sim.InviteDetails(invites[i])
			if err != nil {
				continue
			}
			u, err := url.Parse(endpoint)
			if err != nil || u.Host == "" {
				continue
			}
			dialTarget := u.Host
			if inviterActor != "" {
				dialTarget += "?actor=" + inviterActor
			}
			dialCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			err = node.Connect(dialCtx, dialTarget)
			cancel()
			if err == nil || node.Degree() > 0 {
				return
			}
		}
	}()
}

func (r *Runtime) AttachPeer(ctx context.Context, c *mesh.Conn) error {
	r.mu.Lock()
	node := r.Node
	r.mu.Unlock()
	if node == nil {
		c.Close()
		return errors.New("mesh disabled")
	}
	return node.Attach(ctx, c)
}
func (r *Runtime) ConnectPeer(invite string) error {
	endpoint, inviterActor, err := sim.InviteDetails(invite)
	if err != nil {
		return err
	}
	// Keep the canonical invitation in the signed referral, including its
	// optional bound actor, even when the pasted code contains whitespace.
	invite, err = sim.EncodeInvite(endpoint, inviterActor)
	if err != nil {
		return err
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r.mu.Lock()
	if err := r.writable(); err != nil {
		r.mu.Unlock()
		return err
	}
	node := r.Node
	if node == nil {
		r.mu.Unlock()
		return errors.New("mesh disabled")
	}
	r.pendingInvite = invite
	r.mu.Unlock()
	dialTarget := u.Host
	if inviterActor != "" {
		dialTarget += "?actor=" + inviterActor
	}
	if err = node.Connect(ctx, dialTarget); err != nil {
		r.mu.Lock()
		if r.Node == node && r.pendingInvite == invite {
			r.pendingInvite = ""
		}
		r.mu.Unlock()
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.writable(); err != nil {
		return err
	}
	if node != r.Node {
		return errors.New("mesh identity changed during connect")
	}
	if !slices.Contains(r.known, invite) {
		r.known = append(r.known, invite)
	}
	return r.checkpoint()
}

type registrationState struct {
	At     int64 `json:"at"`
	Joined bool  `json:"joined,omitempty"`
}

func (r *Runtime) completeReferral(peerActor string) error {
	var reg *registrationState
	if len(r.Identity.Registration) == 0 {
		return nil
	}
	if err := json.Unmarshal(r.Identity.Registration, &reg); err != nil {
		return err
	}
	if reg == nil || reg.Joined {
		return nil
	}
	invite := r.pendingInvite
	var op sim.Operation
	if invite != "" {
		_, inviter, err := sim.InviteDetails(invite)
		if inviter == "" {
			inviter = peerActor
		}
		if err == nil && inviter != "" && inviter != r.Identity.Actor {
			op = sim.Operation{Kind: "referral", Inviter: inviter, RegisteredAt: reg.At, Invitation: invite}
			if err := r.signAndApply(&op); err != nil {
				return err
			}
			// Persist the signed reward before recording the consumed registration.
			if _, err := r.persist(true, true); err != nil {
				return err
			}
		}
	}
	reg.Joined = true
	r.pendingInvite = ""
	r.Identity.Registration, _ = json.Marshal(reg)
	if err := r.Profile.SaveIdentity(r.Identity); err != nil {
		return err
	}
	if op.ID != "" {
		r.publish(true, nil)
		r.broadcastCommand("op", &op)
	}
	return nil
}

func (r *Runtime) PeersStatus() any {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.peersStatusLocked()
}
func (r *Runtime) peersStatusLocked() map[string]any {
	status := map[string]any{"nodeId": r.nodeID, "leaderId": "", "peers": []string{}, "peerUrls": map[string]string{}, "known": slices.Clone(r.known)}
	if r.Node != nil {
		sent, received := r.Node.Bytes()
		infos := r.Node.NeighborInfos()
		peers := make([]string, 0, len(infos))
		peerURLs := make(map[string]string, len(infos))
		for _, info := range infos {
			peers = append(peers, info.ID)
			if info.Addr != "" {
				hostPort, _, _ := strings.Cut(info.Addr, "?")
				if strings.Contains(hostPort, "://") {
					peerURLs[info.ID] = hostPort
				} else {
					peerURLs[info.ID] = "http://" + hostPort
				}
			}
		}
		status["leaderId"] = r.Node.Leader()
		status["peers"] = peers
		status["peerUrls"] = peerURLs
		status["sent"] = sent
		status["received"] = received
	}
	return status
}
func (r *Runtime) broadcast(kind string, body any) error {
	if r.Node == nil || r.Node.Degree() == 0 {
		return nil
	}
	id := newID()
	raw, err := r.signEnvelope(kind, id, body)
	if err != nil {
		return err
	}
	return r.Node.BroadcastSync(id, raw)
}
func snapshotArchiveManifests(archives *sim.ArchiveState, histories map[string]*sim.HistoryCard) map[string]*sim.ArchiveManifest {
	chunks := map[string]*sim.ArchiveManifest{}
	for _, id := range slices.Sorted(maps.Keys(histories)) {
		if card := histories[id]; card != nil && card.Archives != nil {
			maps.Copy(chunks, card.Archives.Chunks)
		}
	}
	if archives != nil {
		maps.Copy(chunks, archives.Chunks)
	}
	return chunks
}

// Step frames carry the 64-byte P-256 public key and raw signature directly.
// Base64 would add one third to the measured compressed mesh frame.
func stepSignatureInput(nodeID, id string, seq uint64, payload []byte) []byte {
	b := make([]byte, 0, len(nodeID)+len(id)+8+len(payload))
	b = append(b, nodeID...)
	b = append(b, id...)
	b = binary.LittleEndian.AppendUint64(b, seq)
	return append(b, payload...)
}
func (r *Runtime) broadcastStep(raw []byte) {
	if r.Node == nil || r.Node.Degree() == 0 || !r.Node.IsLeader() {
		return
	}
	zip, err := sim.EncodeMeshDeltaGzip(raw)
	if err != nil {
		log.Print(err)
		return
	}
	id, seq := newID(), r.establishLeaderStream()+1
	wire, err := r.signedStep(id, seq, zip)
	if err == nil {
		err = r.Node.BroadcastDelta(id, seq, wire)
		if err == nil {
			r.nextLeaderSeq = seq + 1
		}
	}
	if err != nil {
		log.Print(err)
	}
}
func (r *Runtime) signedStep(id string, seq uint64, zip []byte) ([]byte, error) {
	sig, err := fishcrypto.SignRaw(r.secret, stepSignatureInput(r.nodeID, id, seq, zip))
	if err != nil {
		return nil, err
	}
	x, err := base64.RawURLEncoding.DecodeString(r.Identity.Pub.X)
	if err != nil {
		return nil, err
	}
	y, err := base64.RawURLEncoding.DecodeString(r.Identity.Pub.Y)
	if err != nil {
		return nil, err
	}
	wire := make([]byte, 0, 168+len(zip))
	wire = append(wire, "FCS1"...)
	wire = append(wire, r.nodeID...)
	wire = append(wire, x...)
	wire = append(wire, y...)
	wire = append(wire, sig...)
	wire = append(wire, zip...)
	return wire, nil
}
func validLeaderStep(d mesh.Delta, leader string) bool {
	b := d.Payload
	if len(b) < 168 || string(b[:4]) != "FCS1" || string(b[4:40]) != leader {
		return false
	}
	jwk := fishcrypto.JWK{Kty: "EC", Crv: "P-256", X: base64.RawURLEncoding.EncodeToString(b[40:72]), Y: base64.RawURLEncoding.EncodeToString(b[72:104])}
	actor, err := fishcrypto.ActorID(jwk)
	if err != nil || !strings.HasPrefix(leader, actor[:16]+"-") {
		return false
	}
	key, err := fishcrypto.ParsePublicKeyJWK(jwk)
	return err == nil && fishcrypto.VerifyRaw(key, stepSignatureInput(leader, d.ID, d.Seq, b[168:]), b[104:168])
}
func (r *Runtime) broadcastCommand(kind string, body any) {
	if err := r.broadcast(kind, body); err != nil {
		log.Print(err)
	}
	if r.Node != nil && r.Node.IsLeader() {
		if err := r.broadcastSnapshot("snapshot"); err != nil {
			log.Print(err)
		}
	}
}
func (r *Runtime) ApplyRemoteMerge(other *sim.AmbientWorld, archives *sim.ArchiveState) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.writable(); err != nil {
		return err
	}
	return r.mergeRemote(other, archives)
}
func (r *Runtime) mergeRemote(other *sim.AmbientWorld, archives *sim.ArchiveState) error {
	change, err := r.mergeBranch(other, archives)
	if err != nil {
		return err
	}
	if err = r.persistBranch(change); err != nil {
		return err
	}
	r.publish(true, nil)
	return nil
}

type branchChanges struct {
	checkpoint bool
	recovered  bool
}

func (r *Runtime) mergeBranch(other *sim.AmbientWorld, archives *sim.ArchiveState) (branchChanges, error) {
	if archives != nil {
		for id, m := range archives.Chunks {
			if m == nil {
				return branchChanges{}, errors.New("invalid remote archive manifest")
			}
			gz, err := r.Profile.Store.GetArchiveRaw(id)
			if err != nil {
				return branchChanges{}, err
			}
			if _, err = fishcrypto.VerifyArchiveGzip(gz, id, m.RawSize); err != nil {
				return branchChanges{}, err
			}
		}
	}
	before, err := json.Marshal(r.Archives)
	if err != nil {
		return branchChanges{}, err
	}
	if err := sim.MergeWorld(r.World, other, sim.MergeOptions{Now: r.now, Archives: r.Archives, OtherArchives: archives}); err != nil {
		return branchChanges{}, err
	}
	recovered := false
	if r.PriorCheckpoint != nil {
		recovered, err = sim.RecoverPriorWorld(r.World, r.PriorCheckpoint, r.Histories, r.now, r.Archives)
		if err != nil {
			return branchChanges{}, err
		}
	}
	if r.Node == nil || r.Node.IsLeader() {
		sim.ReconcileGeometry(r.World, r.now)
	}
	after, err := json.Marshal(r.Archives)
	if err != nil {
		return branchChanges{}, err
	}
	historiesChanged := sim.ReconcileHistory(r.World, r.Histories)
	return branchChanges{checkpoint: recovered || historiesChanged || !bytes.Equal(before, after), recovered: recovered}, nil
}

func (r *Runtime) persistBranch(change branchChanges) error {
	if change.checkpoint {
		r.TopologyRev++
		r.order = sim.FishOrder(r.World)
		if err := r.checkpoint(); err != nil {
			return err
		}
		if change.recovered {
			if err := ClearPriorWorld(r.Profile.Dir); err != nil {
				return err
			}
			r.PriorCheckpoint = nil
		}
	} else if _, err := r.persist(true, true); err != nil {
		return err
	}
	return nil
}
func (r *Runtime) rememberNeighbors() bool {
	if r.Node == nil {
		return false
	}
	changed := false
	for _, info := range r.Node.NeighborInfos() {
		if info.Addr == "" {
			continue
		}
		hostPort, rawQuery, _ := strings.Cut(info.Addr, "?")
		rawURL := hostPort
		if !strings.Contains(rawURL, "://") {
			rawURL = "http://" + rawURL
		}
		peerActor := ""
		if rawQuery != "" {
			if q, qErr := url.ParseQuery(rawQuery); qErr == nil {
				peerActor = q.Get("actor")
			}
		}
		invite, err := sim.EncodeInvite(rawURL, peerActor)
		if err != nil && peerActor != "" {
			invite, err = sim.EncodeInvite(rawURL, "")
		}
		if err != nil || invite == "" || slices.Contains(r.known, invite) {
			continue
		}
		r.known = append(r.known, invite)
		if len(r.known) > 32 {
			r.known = r.known[len(r.known)-32:]
		}
		changed = true
	}
	return changed
}
func (r *Runtime) receiveMesh(m meshMessage) error {
	if m.join {
		if r.rememberNeighbors() {
			if err := r.checkpoint(); err != nil {
				return err
			}
			r.publish(true, nil)
		}
		return r.broadcastSnapshot("join")
	}
	if m.resync != 0 {
		pending, _, seq := r.Node.NeedsResync()
		if m.resync == meshRetry && !pending && r.snapshotConfirm == nil {
			return nil // The queued reply satisfied the heartbeat before this wake ran.
		}
		if r.Node.IsLeader() {
			if pending {
				r.Node.ResetSequence(seq)
			}
			// Also ask followers to send their current snapshot so any follower
			// op or chat dropped during a leader inbox overflow is recovered.
			return errors.Join(r.broadcastSnapshot("snapshot"), r.broadcast("resync", "leader"))
		}
		return r.requestSnapshot(r.Node.Leader())
	}
	if m.step {
		// Inbound signatures were checked on admission. Leadership or the
		// snapshot baseline may have changed while this step was queued.
		leader := r.Node.Leader()
		if len(m.d.Payload) < 168 || leader == r.nodeID || string(m.d.Payload[4:40]) != leader {
			return nil
		}
		r.observeLeader(leader)
		if leader != r.streamLeader || r.snapshotConfirm != nil || m.d.Seq <= r.appliedStepSeq {
			return nil
		}
		if m.d.Seq != r.appliedStepSeq+1 {
			return r.requestSnapshot(leader)
		}
		old := r.World.LayoutRevision()
		viewRev := r.TopologyRev
		oldOrder := r.order
		prior := sim.CapturePoses(r.World, oldOrder)
		candidate := *r.World
		raw, err := sim.DecodeMeshDeltaGzip(m.d.Payload[168:])
		if err == nil {
			err = sim.ApplyStepDelta(&candidate, raw)
		}
		topology := old != candidate.LayoutRevision() || len(r.World.Ops) != len(candidate.Ops) || len(r.World.Chats) != len(candidate.Chats)
		if err == nil && topology {
			err = sim.ValidateRemoteWorld(r.World, &candidate, sim.MergeOptions{Now: r.now, Archives: r.Archives})
		}
		if err != nil {
			r.Node.AwaitSnapshot(leader, r.appliedStepSeq)
			return errors.Join(err, r.requestSnapshot(leader))
		}
		r.World = &candidate
		if _, err = r.persist(topology, false); err != nil {
			return err
		}
		r.appliedStepSeq = m.d.Seq
		topology = r.TopologyRev != viewRev
		trails := poseTrailsForOrder(r.World, oldOrder, prior, r.order, sim.PoseTrails(r.World, oldOrder, prior))
		r.publish(topology, trails)
		return nil
	}
	h, ok := fishcrypto.VerifyEnvelopeJSON(m.d.Payload)
	if !ok || h.ID != m.d.ID {
		return errors.New("invalid mesh signature")
	}
	if h.From == r.nodeID {
		return nil
	}
	var envelope struct {
		Body json.RawMessage `json:"body"`
	}
	if err := json.Unmarshal(m.d.Payload, &envelope); err != nil {
		return err
	}
	switch h.Kind {
	case "op":
		var op sim.Operation
		if err := json.Unmarshal(envelope.Body, &op); err != nil {
			return err
		}
		if op.Actor != h.Actor {
			return errors.New("mesh command actor mismatch")
		}
		if r.World.Ops[op.ID] != nil {
			return nil
		}
		if err := r.World.Apply(&op, r.now); err != nil {
			return err
		}
		if _, err := r.persist(true, true); err != nil {
			return err
		}
		r.publish(true, nil)
		if r.Node.IsLeader() {
			return r.broadcastSnapshot("snapshot")
		}
	case "chat":
		var chat sim.ChatMessage
		if err := json.Unmarshal(envelope.Body, &chat); err != nil {
			return err
		}
		if chat.Actor != h.Actor {
			return errors.New("mesh chat actor mismatch")
		}
		if r.World.Chats[chat.ID] != nil {
			return nil
		}
		if err := r.World.AddChat(&chat); err != nil {
			return err
		}
		if _, err := r.persist(true, true); err != nil {
			return err
		}
		r.publish(true, nil)
		if r.Node.IsLeader() {
			return r.broadcastSnapshot("snapshot")
		}
	case "join", "snapshot":
		var b meshSnapshot
		if err := json.Unmarshal(envelope.Body, &b); err != nil {
			return err
		}
		raw, err := sim.DecodeMeshDeltaGzip(b.Data)
		if err != nil {
			return err
		}
		var saved runtimeSave
		if err = decodeRuntimeSave(raw, &saved); err != nil {
			return err
		}
		if saved.Checkpoint == nil {
			return errors.New("missing mesh world")
		}
		authority := h.Kind == "snapshot"
		if authority && !r.admitSnapshot(h.From, b, saved.Revision) {
			return nil
		}
		remote := saved.Checkpoint.World
		if err = r.hydrateSnapshotArchives(saved.Checkpoint, b.Chunks); err != nil {
			return err
		}
		if authority {
			if c := r.snapshotConfirm; c != nil && b.ReplyTo == nil {
				ok, err := r.legacySnapshotMatches(&saved)
				if err != nil || !ok {
					return err
				}
			}
			if !snapshotCovers(remote, r.World) {
				return r.requestBranchMerge(h.From)
			}
			if r.snapshotConfirm == nil && b.Seq == r.appliedStepSeq && saved.Revision == r.streamRevision {
				// Replaying the installed baseline must preserve subsequent local
				// events, including signed nicknames received outside the step stream.
				return nil
			}
		}
		if len(b.Chunks) > 0 {
			manifests := snapshotArchiveManifests(saved.Checkpoint.Archives, saved.Histories)
			for id, gz := range b.Chunks {
				m := manifests[id]
				if m == nil {
					return errors.New("unreferenced archive chunk")
				}
				if _, err = fishcrypto.VerifyArchiveGzip(gz, id, m.RawSize); err != nil {
					return err
				}
			}
			if err = sim.ValidateRemoteWorld(r.World, remote, sim.MergeOptions{Now: r.now, Archives: r.Archives, OtherArchives: saved.Checkpoint.Archives}); err != nil {
				return err
			}
			for id, gz := range b.Chunks {
				if _, err = r.Profile.Store.GetArchiveRaw(id); errors.Is(err, os.ErrNotExist) {
					if err = r.Profile.Store.PutArchiveRaw(id, gz, manifests[id].RawSize); err != nil {
						return err
					}
				} else if err != nil {
					return err
				}
			}
		}
		change, err := r.mergeBranch(remote, saved.Checkpoint.Archives)
		if err != nil {
			return err
		}
		before, err := json.Marshal(r.Histories)
		if err != nil {
			return err
		}
		chats := len(r.World.Chats)
		for _, id := range slices.Sorted(maps.Keys(saved.Histories)) {
			if err = sim.AcceptHistory(r.World, r.Histories, saved.Histories[id]); err != nil {
				return err
			}
		}
		sim.ReconcileHistory(r.World, r.Histories)
		after, err := json.Marshal(r.Histories)
		if err != nil {
			return err
		}
		// Recovery and history reconciliation can reveal another retained branch.
		// Select the final world before writing it or notifying any subscriber.
		complete := authority && snapshotCovers(remote, r.World)
		if complete {
			r.World = remote
		}
		change.checkpoint = change.checkpoint || complete || !bytes.Equal(before, after) || chats != len(r.World.Chats)
		if err = r.persistBranch(change); err != nil {
			return err
		}
		if complete {
			r.lastLeader, r.streamLeader, r.snapshotConfirm = h.From, h.From, nil
			r.appliedStepSeq, r.streamRevision = b.Seq, saved.Revision
			r.Node.ResetStream(h.From, b.Seq)
		}
		r.publish(true, nil)
		if authority && !complete {
			return r.requestBranchMerge(h.From)
		}
		if h.Actor != "" {
			if err = r.completeReferral(h.Actor); err != nil {
				return err
			}
		}
		if r.Node.IsLeader() && h.Kind == "join" {
			return r.broadcastSnapshot("snapshot")
		}
	case "nick":
		var nick string
		if err := json.Unmarshal(envelope.Body, &nick); err != nil || len(sim.EncodeWTF16(nick)) > 30 {
			return errors.New("invalid nickname")
		}
		r.World.Participants[h.Actor] = nick
		if _, err := r.persist(true, true); err != nil {
			return err
		}
		r.publish(true, nil)
	case "resync":
		var origin string
		_ = json.Unmarshal(envelope.Body, &origin)
		if origin == "leader" {
			if !r.Node.IsLeader() {
				return r.broadcastSnapshot("join")
			}
			return nil
		}
		if r.Node.IsLeader() {
			var request snapshotRequest
			_ = json.Unmarshal(envelope.Body, &request) // Legacy peers send the string "follower".
			return r.sendSnapshot("snapshot", request.Confirm)
		}
	}
	return nil
}

type coldRecords struct {
	Ops      map[string]*sim.Operation      `json:"ops"`
	Chars    map[string]*sim.CharCell       `json:"chars"`
	Breeding map[string]*sim.BreedingRecord `json:"breeding"`
	Chats    map[string]*sim.ChatMessage    `json:"chats"`
	Travel   map[string]*sim.TravelRecord   `json:"travel"`
}

func (r *Runtime) hydrateArchives(cp *sim.Checkpoint) error {
	return r.hydrateSnapshotArchives(cp, nil)
}

func (r *Runtime) hydrateSnapshotArchives(cp *sim.Checkpoint, chunks map[string][]byte) error {
	if cp == nil || cp.Archives == nil || len(cp.Archives.Chunks) == 0 {
		return nil
	}
	if !sim.ValidArchiveState(cp.Archives) {
		return errors.New("invalid archive manifest directory")
	}
	rows := map[string]map[string]json.RawMessage{}
	type fragmentPart struct {
		Field, ID, Hash string
		Index, Total    int
		Data            []byte
	}
	fragments := map[string][]fragmentPart{}
	roots := maps.Clone(cp.World.Roots)
	for id, m := range cp.Archives.Chunks {
		gz, supplied := chunks[id]
		if !supplied {
			var err error
			gz, err = r.Profile.Store.GetArchiveRaw(id)
			if err != nil {
				return err
			}
		}
		raw, err := fishcrypto.VerifyArchiveGzip(gz, id, m.RawSize)
		if err != nil {
			return err
		}
		var chunk struct {
			Version  int
			Roots    map[string]int64
			Records  map[string]map[string]json.RawMessage
			Fragment *fragmentPart
		}
		if err = json.Unmarshal(raw, &chunk); err != nil {
			return err
		}
		if chunk.Version != 1 {
			return errors.New("unsupported archive version")
		}
		for root, at := range chunk.Roots {
			if old, ok := roots[root]; ok && old != at {
				return errors.New("archive root mismatch")
			}
			roots[root] = at
		}
		for field, records := range chunk.Records {
			if rows[field] == nil {
				rows[field] = map[string]json.RawMessage{}
			}
			maps.Copy(rows[field], records)
		}
		if f := chunk.Fragment; f != nil {
			if f.Total < 1 || f.Total > 86 || f.Index < 0 || f.Index >= f.Total || len(f.Data) > 384*1024 {
				return errors.New("invalid archive fragment")
			}
			key := f.Field + ":" + f.ID + ":" + f.Hash
			fragments[key] = append(fragments[key], *f)
		}
	}
	for _, parts := range fragments {
		first := parts[0]
		slices.SortFunc(parts, func(a, b fragmentPart) int { return a.Index - b.Index })
		if len(parts) != first.Total {
			return errors.New("incomplete archive fragments")
		}
		var data []byte
		for i, f := range parts {
			if f.Index != i || f.Total != first.Total {
				return errors.New("inconsistent archive fragments")
			}
			data = append(data, f.Data...)
		}
		if len(data) > 32<<20 || fishcrypto.ArchiveHash(data) != first.Hash || !json.Valid(data) {
			return errors.New("invalid reconstructed archive")
		}
		if rows[first.Field] == nil {
			rows[first.Field] = map[string]json.RawMessage{}
		}
		rows[first.Field][first.ID] = data
	}
	raw, err := json.Marshal(rows)
	if err != nil {
		return err
	}
	var cold coldRecords
	if err = json.Unmarshal(raw, &cold); err != nil {
		return err
	}
	w := cp.World
	w.ArchivedOps = map[string]*sim.Operation{}
	w.ArchivedLedger = map[string]int{}
	for id, op := range cold.Ops {
		if op == nil || id != op.ID || sim.VerifyOperationProof(op, roots) != nil {
			return errors.New("invalid archived operation")
		}
		w.ArchivedOps[id] = op
		w.ArchivedLedger[op.Actor] += sim.OperationValue(op, op.Actor)
		if op.Kind == "referral" && op.Inviter != op.Actor {
			w.ArchivedLedger[op.Inviter] += sim.OperationValue(op, op.Inviter)
		}
	}
	w.ArchivedChats = map[string]bool{}
	cp.ArchivedChats = cold.Chats
	for id, msg := range cold.Chats {
		if msg == nil || msg.ID != id || sim.VerifyChatProof(msg) != nil {
			return errors.New("invalid archived chat")
		}
		w.ArchivedChats[id] = true
	}
	w.ArchivedLastMeals = map[string]int64{}
	w.ArchivedGrassMeals = map[string]bool{}
	for _, c := range cold.Chars {
		if c == nil {
			return errors.New("invalid archived cell")
		}
		for _, ev := range c.Path {
			if ev.Reason == "eat" {
				w.ArchivedLastMeals[ev.Target] = max(w.ArchivedLastMeals[ev.Target], ev.T)
				if c.Wild != nil {
					w.ArchivedGrassMeals[ev.Target] = true
				}
			}
		}
	}
	cp.Archived = &sim.MergeArchiveData{Ops: cold.Ops, Chars: cold.Chars, Breeding: cold.Breeding, LastMeals: w.ArchivedLastMeals}
	// The catalog includes ended fish and archived birth certificates.
	catalogWorld := sim.BreedingWorld{Origins: map[string]sim.FishOriginInfo{}, Breeding: cold.Breeding}
	for id, op := range cold.Ops {
		if op.Kind == "fish" {
			catalogWorld.Origins[id] = sim.FishOriginInfo{ID: id, Actor: op.Actor, Name: op.Name, Nick: op.Nick, Gender: op.Gender, Created: op.T, Size: len(op.Cells)}
		}
	}
	w.ArchivedCatalog = map[string]sim.FishOriginInfo{}
	for id, origin := range sim.FishCatalog(&catalogWorld) {
		w.ArchivedCatalog[id] = *origin
	}
	if w.Travel == nil {
		w.Travel = map[string]*sim.TravelRecord{}
	}
	for id, travel := range cold.Travel {
		if w.Fishes[id] != nil {
			merged, err := sim.MergeTravel(w.Travel[id], travel)
			if err != nil {
				return err
			}
			w.Travel[id] = merged
		}
	}
	return nil
}
