package profile

import (
	"encoding/json"
	"slices"
	"testing"
	"time"
)

func TestLegacyJoinComparesCellRecordsWithoutChangingPublisherOrder(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	m := NewManager(t.TempDir())
	follower := openRegressionRuntime(t, m, "follower", now)
	publisher := openRegressionRuntime(t, m, "publisher", now)
	if err := publisher.mergeRemote(follower.World, follower.Archives); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(publisher.save())
	if err != nil {
		t.Fatal(err)
	}
	var reply runtimeSave
	if err = decodeRuntimeSave(raw, &reply); err != nil {
		t.Fatal(err)
	}
	cells := reply.Checkpoint.World.Cells
	if len(cells) < 2 {
		t.Fatal("fixture needs distinct cell records")
	}
	slices.Reverse(cells)
	first, last := cells[0], cells[len(cells)-1]
	matches, err := follower.legacySnapshotMatches(&reply)
	if err != nil || !matches {
		t.Fatalf("equivalent merged branch with a different cell order: match=%t, err=%v", matches, err)
	}
	if cells[0] != first || cells[len(cells)-1] != last {
		t.Fatal("admission changed the publisher's cell order")
	}
}
