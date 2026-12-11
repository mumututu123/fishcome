package profile

import (
	"bytes"
	"encoding/json"
	"fishcome/internal/sim"
)

func (r *Runtime) observeLeader(leader string) {
	if leader == r.lastLeader {
		return
	}
	// End our publishing term, but keep a follower's applied baseline across
	// a disconnect. A returning sender still has to confirm a lower sequence.
	if r.streamLeader == r.nodeID {
		r.streamLeader = ""
	}
	r.lastLeader, r.snapshotConfirm = leader, nil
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
	token    string
	revision uint64
	legacy   bool
}

func (c *snapshotConfirmation) matches(b meshSnapshot, revision uint64, merged, incoming *sim.AmbientWorld) (bool, error) {
	if c == nil {
		return false, nil
	}
	if b.ReplyTo != nil {
		return *b.ReplyTo == c.token, nil
	}
	if !c.legacy || revision <= c.revision || incoming.Tick != merged.Tick {
		return false, nil
	}
	// A tokenless reply may reset sequence only when it already represents
	// the entire retained world. Even a delayed packet cannot undo a step.
	// Each merge bumps the local food index even when all food records match.
	comparable := *merged
	comparable.FoodRevision = incoming.FoodRevision
	want, err := json.Marshal(&comparable)
	if err != nil {
		return false, err
	}
	got, err := json.Marshal(incoming)
	return bytes.Equal(want, got), err
}

type snapshotRequest struct {
	Confirm string `json:"confirm"`
}

func (r *Runtime) requestSnapshot(leader string) error {
	if leader == "" || leader == r.nodeID {
		return nil
	}
	r.Node.ExpectSnapshot(leader)
	if c := r.snapshotConfirm; c != nil && r.streamLeader == leader {
		if c.legacy {
			return r.broadcastSnapshot("join")
		}
		return r.broadcast("resync", snapshotRequest{Confirm: c.token})
	}
	return r.broadcast("resync", "follower")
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

func (r *Runtime) confirmLowerSnapshot(leader string, b meshSnapshot, revision uint64) {
	if r.snapshotConfirm != nil {
		return
	}
	r.snapshotConfirm = &snapshotConfirmation{
		token: newID(), revision: max(revision, r.streamRevision), legacy: b.ReplyTo == nil,
	}
	r.Node.AwaitSnapshot(leader, r.appliedStepSeq)
	r.meshResync.signal()
}

func (r *Runtime) installLeaderSnapshot(leader string, b meshSnapshot, saved *runtimeSave) error {
	remote := saved.Checkpoint.World
	if leader == r.streamLeader && b.Seq < r.appliedStepSeq {
		confirmed, err := r.snapshotConfirm.matches(b, saved.Revision, r.World, remote)
		if err != nil {
			return err
		}
		if !confirmed {
			r.confirmLowerSnapshot(leader, b, saved.Revision)
			return nil
		}
	}
	r.World = remote
	r.order = sim.FishOrder(remote)
	r.TopologyRev++
	if err := r.checkpoint(); err != nil {
		return err
	}
	r.lastLeader, r.streamLeader, r.snapshotConfirm = leader, leader, nil
	r.appliedStepSeq, r.streamRevision = b.Seq, saved.Revision
	r.Node.ResetStream(leader, b.Seq)
	r.publish(true, nil)
	return nil
}
