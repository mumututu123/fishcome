package profile

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"fishcome/internal/sim"
)

func (r *Runtime) changeLeader(leader string) bool {
	if leader == r.lastLeader {
		return false
	}
	// Keep the installed world until the next publisher confirms its baseline.
	if r.streamLeader == r.nodeID {
		r.streamLeader = ""
	}
	r.lastLeader, r.snapshotConfirm = leader, nil
	return true
}

func (r *Runtime) observeLeader(leader string) {
	if !r.changeLeader(leader) {
		return
	}
	if leader == r.nodeID {
		_ = r.broadcastSnapshot("snapshot")
	} else if leader != "" {
		_ = r.requestSnapshot(leader)
	}
}

// A re-elected process must not reuse a sequence it already advertised.
func (r *Runtime) establishLeaderStream() uint64 {
	seq := r.Node.LastSequence()
	if r.streamLeader != r.nodeID || seq+1 < r.nextLeaderSeq {
		seq = max(seq, r.nextLeaderSeq)
		r.Node.ResetStream(r.nodeID, seq)
		r.lastLeader, r.streamLeader, r.snapshotConfirm = r.nodeID, r.nodeID, nil
	}
	r.nextLeaderSeq = seq + 1
	return seq
}

type meshSnapshot struct {
	Data    []byte            `json:"data"`
	Seq     uint64            `json:"seq"`
	Chunks  map[string][]byte `json:"chunks,omitempty"`
	ReplyTo *string           `json:"replyTo,omitempty"`
}

// A legacy leader answers a join with its merged world and a newer revision.
type snapshotConfirmation struct {
	leader   string
	token    string
	revision uint64 // Sender-local lower bound for a tokenless join response.
	legacy   bool
	needJoin bool
}

// A tokenless reply must already contain the result of merging our retained
// world. Evaluate this on a detached checkpoint, before any writes or events.
func (r *Runtime) legacySnapshotMatches(saved *runtimeSave) (bool, error) {
	raw, err := json.Marshal(r.save())
	if err != nil {
		return false, err
	}
	var retained runtimeSave
	if err = decodeRuntimeSave(raw, &retained); err != nil {
		return false, err
	}
	if err = r.hydrateArchives(retained.Checkpoint); err != nil {
		return false, err
	}
	merged, incoming := retained.Checkpoint.World, saved.Checkpoint.World
	if err = sim.MergeWorld(merged, incoming, sim.MergeOptions{Now: r.now, Archives: retained.Checkpoint.Archives, OtherArchives: saved.Checkpoint.Archives}); err != nil {
		return false, err
	}
	if incoming.Tick != merged.Tick {
		return false, nil
	}
	// Merge increments the local food index even for identical food records.
	merged.FoodRevision = incoming.FoodRevision
	// Branches append cells in different orders. Compare their records by ID,
	// preserving the publisher's actual cell order for subsequent step deltas.
	comparable := *incoming
	comparable.Cells = slices.Clone(incoming.Cells)
	byID := func(a, b *sim.CharCell) int { return strings.Compare(a.ID, b.ID) }
	slices.SortFunc(merged.Cells, byID)
	slices.SortFunc(comparable.Cells, byID)
	want, err := json.Marshal(merged)
	if err != nil {
		return false, err
	}
	got, err := json.Marshal(&comparable)
	return bytes.Equal(want, got), err
}

type snapshotRequest struct {
	Confirm string `json:"confirm"`
}

func (r *Runtime) beginSnapshotRecovery(leader string) *snapshotConfirmation {
	if c := r.snapshotConfirm; c != nil && c.leader == leader {
		return c
	}
	c := &snapshotConfirmation{leader: leader, token: newID()}
	if r.streamLeader == leader {
		c.revision = r.streamRevision
	}
	r.snapshotConfirm = c
	return c
}

func (r *Runtime) requestSnapshot(leader string) error {
	if leader == "" || leader == r.nodeID {
		return nil
	}
	r.changeLeader(leader)
	c := r.beginSnapshotRecovery(leader)
	r.Node.ExpectSnapshot(leader)
	if c.legacy {
		return r.broadcastSnapshot("join")
	}
	var joinErr error
	if c.needJoin {
		joinErr = r.broadcastSnapshot("join")
	}
	return errors.Join(joinErr, r.broadcast("resync", snapshotRequest{Confirm: c.token}))
}

func (r *Runtime) broadcastSnapshot(kind string) error {
	return r.sendSnapshot(kind, "")
}

func (r *Runtime) sendSnapshot(kind, replyTo string) error {
	if r.Node == nil || r.Node.Degree() == 0 {
		return nil
	}
	raw, err := json.Marshal(r.save())
	if err != nil {
		return err
	}
	zipped, err := sim.EncodeMeshDeltaGzip(raw)
	if err != nil {
		return err
	}
	chunks := map[string][]byte{}
	for id := range snapshotArchiveManifests(r.Archives, r.Histories) {
		gz, err := r.Profile.Store.GetArchiveRaw(id)
		if err != nil {
			return err
		}
		chunks[id] = gz
	}
	seq := r.Node.LastSequence()
	if kind == "snapshot" {
		seq = r.establishLeaderStream()
	}
	return r.broadcast(kind, meshSnapshot{Data: zipped, Seq: seq, Chunks: chunks, ReplyTo: &replyTo})
}

// admitSnapshot checks sender, term and sequence before archive writes, branch
// merges, WAL appends or publications. Only a matching response ends recovery.
func (r *Runtime) admitSnapshot(leader string, b meshSnapshot, revision uint64) bool {
	if leader != r.Node.Leader() || leader == r.nodeID {
		return false
	}
	r.observeLeader(leader)
	c := r.snapshotConfirm
	sameStream := r.streamLeader == leader
	currentRevision := !sameStream || revision >= r.streamRevision
	if b.ReplyTo != nil && *b.ReplyTo != "" {
		// Directed replies are broadcast. An unrelated reply cannot even start
		// recovery, regardless of how old its sequence looks.
		return c != nil && c.leader == leader && c.token == *b.ReplyTo && currentRevision
	}
	if c == nil {
		if !sameStream || b.Seq >= r.appliedStepSeq {
			return sameStream && currentRevision
		}
		// A lower ordinary sequence can be the only notice of a quiet restart.
		c = r.beginSnapshotRecovery(leader)
		r.Node.AwaitSnapshot(leader, r.appliedStepSeq)
		r.meshResync.signal(meshRetry)
	}
	if b.ReplyTo != nil {
		return false // Modern ordinary broadcasts cannot confirm a pending request.
	}
	if !c.legacy {
		c.legacy = true
		c.revision = max(c.revision, revision)
		r.meshResync.signal(meshRetry)
		return false
	}
	return currentRevision && revision > c.revision
}

func (r *Runtime) requestBranchMerge(leader string) error {
	c := r.beginSnapshotRecovery(leader)
	if c.needJoin {
		return nil // The mesh heartbeat owns retries until a complete reply arrives.
	}
	c.needJoin = true
	return r.requestSnapshot(leader)
}

func snapshotCovers(incoming, retained *sim.AmbientWorld) bool {
	for id := range retained.Roots {
		if _, ok := incoming.Roots[id]; !ok {
			return false
		}
	}
	for id := range retained.Ops {
		if incoming.Ops[id] == nil && incoming.ArchivedOps[id] == nil {
			return false
		}
	}
	for id := range retained.Chats {
		if incoming.Chats[id] == nil && !incoming.ArchivedChats[id] {
			return false
		}
	}
	return true
}
