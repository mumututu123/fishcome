package sim

import (
	"encoding/binary"
	"encoding/json"
	"math"
	"slices"
	"testing"
	"time"
)

func TestStepDelta5006SizeAndLatency(t *testing.T) {
	w := realisticWorld5000()
	w.RulesV2 = true
	warmup := 20
	if testing.Short() {
		warmup = 2
	}
	for i := 0; i < warmup; i++ {
		w.Step(w.Tick + 500)
	}
	prev, err := NewDeltaTracker(w)
	if err != nil {
		t.Fatal(err)
	}
	copyWorld := copyMergeRow(w)
	copyWorld.RulesV2, copyWorld.Depths, copyWorld.layoutRevision = w.RulesV2, w.Depths, w.layoutRevision
	w.Step(w.Tick + 500)
	curr, err := NewDeltaTracker(w)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	raw, err := EncodeStepDelta(prev, curr, w)
	t.Logf("mesh delta encode: %s", time.Since(start))
	if err != nil {
		t.Fatal(err)
	}
	packed, err := EncodeMeshDeltaGzip(raw)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("mesh steady-state: %d bytes compressed, %d raw; fish=%d", len(packed), len(raw), len(w.Fishes))
	if len(packed) > 15000 {
		t.Errorf("compressed delta exceeds 15 KB")
	}
	decoded, err := DecodeMeshDeltaGzip(packed)
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyStepDelta(copyWorld, decoded); err != nil {
		t.Fatal(err)
	}
	assertDeltaWorld(t, copyWorld, w)
	// Exercise removal and a topology revision, not just positions.
	prev = curr
	for id := range w.Fishes {
		delete(w.Fishes, id)
		break
	}
	w.layoutRevision++
	curr, err = NewDeltaTracker(w)
	if err != nil {
		t.Fatal(err)
	}
	raw, err = EncodeStepDelta(prev, curr, w)
	if err != nil {
		t.Fatal(err)
	}
	if err = ApplyStepDelta(copyWorld, raw); err != nil {
		t.Fatal(err)
	}
	assertDeltaWorld(t, copyWorld, w)
}

func assertDeltaWorld(t *testing.T, got, want *AmbientWorld) {
	t.Helper()
	a, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if string(a) != string(b) {
		t.Fatal("delta world does not exactly match target")
	}
	if got.layoutRevision != want.layoutRevision || got.Depths != want.Depths {
		t.Fatal("delta metadata differs")
	}
}

func TestPoseFrame(t *testing.T) {
	w := realisticWorld5000()
	order := make([]string, 0, len(w.Fishes))
	for id := range w.Fishes {
		order = append(order, id)
	}
	slices.Sort(order)
	trails := make([]uint8, len(order))
	for i := range trails {
		trails[i] = uint8(i % 9)
	}
	batches, rounds := 20, 20
	if testing.Short() {
		batches, rounds = 1, 1
	}
	samples := make([]time.Duration, batches)
	for j := range samples {
		start := time.Now()
		for range rounds {
			p := EncodePoseFrame(w, order, trails, 123)
			if len(p) != 25+16*len(order) || string(p[:4]) != "FCP1" || binary.LittleEndian.Uint64(p[5:]) != uint64(w.Tick) || binary.LittleEndian.Uint64(p[13:]) != 123 || binary.LittleEndian.Uint32(p[21:]) != uint32(len(order)) {
				t.Fatal("invalid header")
			}
			for i, id := range order {
				r := p[25+i*16:]
				f := w.Fishes[id]
				if binary.LittleEndian.Uint32(r) != uint32(i) || math.Float32frombits(binary.LittleEndian.Uint32(r[4:])) != float32(f.X) || math.Float32frombits(binary.LittleEndian.Uint32(r[8:])) != float32(f.Y) || int8(r[12]) != int8(f.Facing) || r[13] != trails[i] {
					t.Fatal("pose mismatch")
				}
			}
		}
		samples[j] = time.Since(start) / time.Duration(rounds)
	}
	slices.Sort(samples)
	t.Logf("pose encode + decode median: %s", samples[len(samples)/2])
	if !raceEnabled && !testing.Short() && samples[len(samples)/2] >= time.Millisecond {
		t.Fatal("pose latency exceeds 1ms")
	}
}

func TestStepDeltaRejectsWrongBaseAndPreservesFractionalPose(t *testing.T) {
	w := NewAmbientWorld(ledgerRoot, 1000, false)
	w.Fishes["f"] = &FishState{ID: "f", X: 10.1234567890123, Y: 3.5, Facing: 1, CX: .234567890123}
	w.Cells = append(w.Cells, &CharCell{ID: "c", Kind: "fish", Entity: "f"})
	prev, err := NewDeltaTracker(w)
	if err != nil {
		t.Fatal(err)
	}
	replica := copyMergeRow(w)
	replica.Depths = w.Depths
	w.Fishes["f"].X += 1
	w.Tick += 500
	curr, err := NewDeltaTracker(w)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := EncodeStepDelta(prev, curr, w)
	if err != nil {
		t.Fatal(err)
	}
	wrong := copyMergeRow(replica)
	wrong.Fishes["f"].Y = 99
	if err = ApplyStepDelta(wrong, raw); err == nil {
		t.Fatal("accepted wrong baseline with identical clock and revision")
	}
	if err = ApplyStepDelta(replica, raw); err != nil {
		t.Fatal(err)
	}
	assertDeltaWorld(t, replica, w)
}

func TestStepDeltaOrderedRecordsAndCellChanges(t *testing.T) {
	w := NewAmbientWorld(ledgerRoot, 1000, true)
	w.Life = NewLife(w.Tick)
	w.Life.Bonds["z"] = &Bond{A: "z", B: "b"}
	w.Life.Bonds["a"] = &Bond{A: "a", B: "b"}
	w.Life.BondOrder = []string{"z", "a"}
	for i := 0; i < 100; i++ {
		w.Cells = append(w.Cells, &CharCell{ID: ledgerID(i), Kind: "food", X: float64(i), Y: 1, Ch: "a"})
	}
	copyWorld := copyMergeRow(w)
	copyWorld.Depths = w.Depths
	prev, err := NewDeltaTracker(w)
	if err != nil {
		t.Fatal(err)
	}
	w.Life.Bonds["z"].Seconds = 5
	w.Cells = append(w.Cells[:50], w.Cells[51:]...)
	w.Cells = append(w.Cells, &CharCell{ID: "new", Kind: "food", X: 99, Y: 5, Ch: "b"})
	w.Cells[5].Y = 2
	w.Tick += 500
	w.layoutRevision++
	curr, err := NewDeltaTracker(w)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := EncodeStepDelta(prev, curr, w)
	if err != nil {
		t.Fatal(err)
	}
	if err = ApplyStepDelta(copyWorld, raw); err != nil {
		t.Fatal(err)
	}
	assertDeltaWorld(t, copyWorld, w)
}

func TestPoseFrameRejectsCorruptStepWithoutMutation(t *testing.T) {
	w := NewAmbientWorld(ledgerRoot, 1000, true)
	before, err := NewDeltaTracker(w)
	if err != nil {
		t.Fatal(err)
	}
	clone := copyMergeRow(w)
	clone.Depths = w.Depths
	w.Tick += 500
	after, err := NewDeltaTracker(w)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := EncodeStepDelta(before, after, w)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][]byte{raw[:len(raw)-1], append(slices.Clone(raw), 0), []byte("FCD1")} {
		if err = ApplyStepDelta(clone, bad); err == nil {
			t.Fatal("accepted corrupt delta")
		}
		if clone.Tick != before.Tick {
			t.Fatal("failed frame mutated world")
		}
	}
}

func TestPlacementSnapshot5006Latency(t *testing.T) {
	w := realisticWorld5000()
	p := NewPlacementSnapshot(w, "local")
	drawing := []DrawingCell{{X: 0, Y: 0, Ch: "o", Color: "#ffffff"}, {X: 1, Y: 0, Ch: "-", Color: "#ffffff"}}
	checks := 5000
	if testing.Short() {
		checks = 100
	}
	start := time.Now()
	for i := 0; i < checks; i++ {
		_ = p.Check("fish", i%WorldWidth, 10, drawing, "", 0)
	}
	mean := time.Since(start) / time.Duration(checks)
	t.Logf("5006 fish placement average: %s", mean)
	if !raceEnabled && !testing.Short() && mean >= time.Second/60 {
		t.Fatal("placement exceeds display frame budget")
	}
}

func TestStepDeltaFractionalCrossSeam(t *testing.T) {
	for _, pair := range [][2]float64{{999.5, 0.25}, {0.25, 999.5}} {
		w := NewAmbientWorld(ledgerRoot, 1000, false)
		w.Fishes["f"] = &FishState{ID: "f", X: pair[0], Y: 3, Facing: 1}
		w.Cells = append(w.Cells, &CharCell{ID: "c", Kind: "fish", Entity: "f"})
		prev, err := NewDeltaTracker(w)
		if err != nil {
			t.Fatal(err)
		}
		replica := copyMergeRow(w)
		replica.Depths = w.Depths
		w.Fishes["f"].X = pair[1]
		w.Tick += 500
		curr, err := NewDeltaTracker(w)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := EncodeStepDelta(prev, curr, w)
		if err != nil {
			t.Fatal(err)
		}
		if err = ApplyStepDelta(replica, raw); err != nil {
			t.Fatalf("%v: %v", pair, err)
		}
		assertDeltaWorld(t, replica, w)
	}
}
