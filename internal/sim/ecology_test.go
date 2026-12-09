package sim

import (
	"encoding/json"
	"math"
	"reflect"
	"testing"
	"time"
)

// Only the checkpoint fields owned by this slice are replayed; story
// recording belongs to the next slice. Cells retain their JS insertion order.
type ambientSnapshot struct {
	FeedingWorld
	Ops           map[string]*InitialOp
	Breeding      map[string]*BreedingRecord
	Ecology       *EcologyState
	SeaweedHour   int64
	BubbleMinute  int64
	Bubbles       map[string]*Bubble
	Population    *PopulationState
	Rocks         map[string]*RockRecord
	ChatCells     map[string]bool
	NaturalScenes map[string]bool
}
type ambientFrame struct {
	Now          int64
	Resume       bool
	Swim         bool
	Cure         string
	Expected     ambientSnapshot
	Density      []float64
	BubblePoses  map[string]*BubblePose
	BubbleGlyphs map[string]string
}
type ambientReplay struct {
	Name    string
	Root    string
	Start   int64
	Ambient *bool
	Terrain Terrain
	Genesis *GenesisLife
	Initial ambientSnapshot
	Frames  []ambientFrame
}

func (s ambientSnapshot) world(f ambientReplay) *AmbientWorld {
	ambient := true
	if f.Ambient != nil {
		ambient = *f.Ambient
	}
	w := NewAmbientWorld(f.Root, f.Start, ambient)
	w.FeedingWorld = s.FeedingWorld
	w.Depths = f.Terrain.Depths
	w.Ops, w.Breeding = s.Ops, s.Breeding
	w.Ecology, w.SeaweedHour, w.BubbleMinute, w.Bubbles = s.Ecology, s.SeaweedHour, s.BubbleMinute, s.Bubbles
	w.Population, w.Rocks = s.Population, s.Rocks
	w.ChatCells, w.NaturalScenes = s.ChatCells, s.NaturalScenes
	return w
}
func ambientSnap(w *AmbientWorld) ambientSnapshot {
	f := w.FeedingWorld
	f.Depths = [WorldWidth]uint8{}
	f.ArchivedLastMeals = nil
	f.ArchivedGrassMeals = nil
	return ambientSnapshot{f, w.Ops, w.Breeding, w.Ecology, w.SeaweedHour, w.BubbleMinute, w.Bubbles, w.Population, w.Rocks, w.ChatCells, w.NaturalScenes}
}
func readAmbientReplay(t *testing.T, mode string) []ambientReplay {
	t.Helper()
	var fixtures []ambientReplay
	readShadowGolden(t, mode, &fixtures)
	if len(fixtures) == 0 {
		t.Fatal("empty replay")
	}
	return fixtures
}
func assertAmbient(t *testing.T, w *AmbientWorld, expected ambientSnapshot, now int64) {
	t.Helper()
	got := ambientSnap(w)
	if reflect.DeepEqual(got, expected) {
		return
	}
	// Identify the exact first differing checkpoint field.
	g, _ := json.Marshal(got)
	e, _ := json.Marshal(expected)
	var gm, em map[string]json.RawMessage
	json.Unmarshal(g, &gm)
	json.Unmarshal(e, &em)
	for key, v := range em {
		if string(gm[key]) != string(v) {
			if key == "cells" {
				var a, b []json.RawMessage
				json.Unmarshal(gm[key], &a)
				json.Unmarshal(v, &b)
				for i := 0; i < min(len(a), len(b)); i++ {
					if string(a[i]) != string(b[i]) {
						t.Fatalf("at %d cell %d mismatch:\n%s\n%s", now, i, a[i], b[i])
					}
				}
				t.Fatalf("at %d cell count mismatch %d vs %d", now, len(a), len(b))
			}
			t.Fatalf("at %d field %s mismatch:\n%s\n%s", now, key, gm[key], v)
		}
	}
	t.Fatal("checkpoint differs despite equivalent serialized state")
}
func TestEcologyShadowReplay(t *testing.T) {
	for _, f := range readAmbientReplay(t, "ecology") {
		t.Run(f.Name, func(t *testing.T) {
			if f.Genesis != nil && !reflect.DeepEqual(InitialLife(f.Root, f.Start), *f.Genesis) {
				t.Fatal("genesis birth records differ")
			}
			w := f.Initial.world(f)
			for _, frame := range f.Frames {
				UpdateEcology(w, frame.Now)
				UpdateSeaweed(w, frame.Now)
				UpdateBubbles(w, frame.Now)
				d := NewDensityField(w)
				points := [][2]float64{{0, 20}, {999, 89}, {610, 90}, {500, 0}}
				for i, p := range points {
					if d.Density(p[0], p[1]) != frame.Density[i] {
						t.Fatalf("density mismatch %v", p)
					}
				}
				assertAmbient(t, w, frame.Expected, frame.Now)
				for id, b := range w.Bubbles {
					if !reflect.DeepEqual(BubbleState(b, frame.Now), frame.BubblePoses[id]) || BubbleGlyph(b) != frame.BubbleGlyphs[id] {
						t.Fatalf("bubble %s pose/glyph differs at %d", id, frame.Now)
					}
				}
			}
			t.Logf("%d frames, zero ecology/cell/scene/bubble differences", len(f.Frames))
		})
	}
}

func TestGenesisDeterministic(t *testing.T) {
	a := InitialLife("slice-three", HourMS)
	b := InitialLife("slice-three", HourMS)
	if len(a.Ops) < 2 || len(a.Ops) > 10 || len(a.Ops) != len(b.Ops) {
		t.Fatal("invalid initial fish count")
	}
	for _, op := range a.Ops {
		if op.Name != "默默无名的鱼" || !ValidInitialOp(op, map[string]int64{"slice-three": HourMS}) {
			t.Fatal("invalid genesis operation", op)
		}
	}
	for _, c := range a.Chars {
		if !ValidInitialWeed(c, map[string]int64{"slice-three": HourMS}) {
			t.Fatal("invalid initial grass", c)
		}
	}
}

func TestEcologyDensityWrap(t *testing.T) {
	w := NewAmbientWorld("density", 0, true)
	for x := range w.Depths {
		w.Depths[x] = 90
	}
	w.Cells = []*CharCell{{Kind: "food", X: 999, Y: 20}, {Kind: "food", X: 0, Y: 20}, {Kind: "food", X: 0, Y: 20}}
	d := NewDensityField(w)
	if got := d.Density(0, 20); got != 2.0/961 {
		t.Fatalf("wrapped unique occupancy = %v", got)
	}
	if !d.AllowsBreedingAt(0, 20) || ContactTime(.2) != 20000 || !math.IsInf(ContactTime(.4), 1) || GrowthChance(.4) != 0 {
		t.Fatal("incorrect density thresholds")
	}
}

func TestEcologyCrowdedRegion(t *testing.T) {
	w := NewAmbientWorld("crowded", HourMS, true)
	for x := -15; x <= 15; x++ {
		for y := 5; y <= 35; y++ {
			w.Cells = append(w.Cells, &CharCell{Kind: "food", X: float64(WrapX(x)), Y: float64(y)})
		}
	}
	d := NewDensityField(w)
	if !d.CrowdedRegion(998, 19, 1002, 21) || d.CrowdedRegion(998, 19, 1050, 21) || d.CrowdedRegion(998, -1, 1002, 0) {
		t.Fatal("incorrect crowded range")
	}
}

func offlineEcologyWorld() *AmbientWorld {
	w := NewAmbientWorld("offline", HourMS, true)
	life := InitialLife(w.ID, HourMS)
	for _, c := range life.Chars {
		w.Cells = append(w.Cells, c)
	}
	for i := 0; i < 50; i++ {
		id := WeedID("floor:"+itoa(i), 1)
		w.Cells = append(w.Cells, &CharCell{ID: id, Kind: "seaweed", Entity: id, X: float64(i), Y: float64(w.Depths[i] - 1), Created: HourMS, Wild: &WildCell{Source: "floor:" + itoa(i), Plant: id}})
	}
	for id, op := range life.Ops {
		w.Fishes[id] = &FishState{ID: id, X: float64(op.X), Y: float64(op.Y), Facing: 1, Created: op.T}
		for i, g := range op.Cells {
			w.Cells = append(w.Cells, &CharCell{ID: id + ":" + itoa(i), Kind: "fish", Entity: id, X: float64(g.X), Y: float64(g.Y), Ch: g.Ch, Color: g.Color})
		}
	}
	for i := 100; i < 150; i++ {
		id := "deposit:" + itoa(i)
		w.Scenes[id] = &SceneState{ID: id, X: float64(i), Y: float64(w.Depths[i] - 1), PosAt: HourMS}
		w.Cells = append(w.Cells, &CharCell{ID: id + ":0", Kind: "scene", Entity: id, Path: []PathEvent{{Reason: "expire", T: HourMS, Target: id}}})
	}
	return w
}
func TestSeaweedOfflineSettle(t *testing.T) {
	w := offlineEcologyWorld()
	now := int64(201 * HourMS)
	start := time.Now()
	UpdateEcology(w, now)
	UpdateSeaweed(w, now)
	UpdateBubbles(w, now)
	elapsed := time.Since(start)
	t.Logf("200h settle: %s", elapsed)
	if !raceEnabled && !testing.Short() && elapsed >= 15*time.Millisecond {
		t.Fatalf("offline settlement too slow: %s", elapsed)
	}
	for _, c := range w.Cells {
		if c.Kind == "seaweed" && WeedExpires(c, w.Ecology) <= now {
			t.Fatal("expired plant survived", c.ID)
		}
	}
	for _, b := range w.Bubbles {
		if BubbleState(b, now) == nil {
			t.Fatal("surfaced bubble survived")
		}
	}
	if len(w.Scenes) >= 50 {
		t.Fatal("natural sediment did not weather")
	}
	if len(w.Fishes) == 0 {
		t.Fatal("ecology unexpectedly removed fish")
	}
}

func BenchmarkEcologyOffline200h(b *testing.B) {
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		w := offlineEcologyWorld()
		b.StartTimer()
		UpdateEcology(w, 201*HourMS)
		UpdateSeaweed(w, 201*HourMS)
		UpdateBubbles(w, 201*HourMS)
	}
}

func TestEcologyWeedGraceAndLooseWither(t *testing.T) {
	w := NewAmbientWorld("grace", 200*HourMS, true)
	w.Ecology = NewEcology(200*HourMS, true)
	root := &CharCell{ID: "root", Created: HourMS, Kind: "seaweed", Entity: "root", Wild: &WildCell{Index: 0}, Path: []PathEvent{}}
	tip := &CharCell{ID: "tip", Created: 201 * HourMS, Kind: "seaweed", Entity: "root", Wild: &WildCell{Index: 1}, Path: []PathEvent{}}
	w.Cells = []*CharCell{root, tip}
	expires := WeedExpires(root, w.Ecology)
	if expires < 224*HourMS || expires > 248*HourMS {
		t.Fatal("incorrect legacy grace", expires)
	}
	SettleWithering(w, expires-1)
	if root.Kind != "seaweed" {
		t.Fatal("legacy seaweed withered prematurely")
	}
	SettleWithering(w, expires)
	if root.Kind != "burn" || tip.Kind != "food" || tip.Born != expires || !LooseWither(tip) {
		t.Fatal("cut stem did not wither/drop")
	}
	SettleWithering(w, expires+LooseLifeMS-1)
	if tip.Kind != "food" {
		t.Fatal("loose stem dissolved early")
	}
	SettleWithering(w, expires+LooseLifeMS)
	if tip.Kind != "burn" || tip.Path[1].Reason != "wither-dissolve" {
		t.Fatal("loose stem did not dissolve")
	}
}

func TestEcologyValidationAndMerge(t *testing.T) {
	a := NewEcology(2*HourMS, false)
	b := NewEcology(HourMS, true)
	b.Hour = 3
	if !ValidEcology(a, 3*HourMS) || ValidEcology(b, 2*HourMS) {
		t.Fatal("ecology clock validation")
	}
	m := MergeEcology(a, b)
	if m.Activated != HourMS || m.Hour != 3 || !m.Legacy || m.Version != 1 {
		t.Fatal("ecology merge", m)
	}
}

func TestSeaweedValidation(t *testing.T) {
	root := "valid"
	life := InitialLife(root, HourMS)
	for _, c := range life.Chars {
		if !ValidWildCell(c, map[string]int64{root: HourMS}) {
			t.Fatal("valid genesis plant rejected")
		}
		fake := *c
		fake.Payer = "owner"
		if ValidWildCell(&fake, map[string]int64{root: HourMS}) {
			t.Fatal("forged genesis plant accepted")
		}
	}
	source := "floor:42"
	h := int64(1)
	for !GrowthRoll(source, h) {
		h++
	}
	id := WeedID(source, h)
	c := &CharCell{ID: id, Kind: "seaweed", Entity: id, Ch: "草", Color: SeaweedGreens[HashString(id)%6], Created: h * HourMS, Wild: &WildCell{Source: source, Hour: h, Plant: id, X: 42, Y: 89}, Path: []PathEvent{}}
	if !ValidWildCell(c, nil) {
		t.Fatal("valid naturally grown plant rejected")
	}
	c.Wild.Index = 120
	if ValidWildCell(c, nil) {
		t.Fatal("invalid plant index accepted")
	}
}

func TestBubblesValidationAndMerge(t *testing.T) {
	c := &CharCell{ID: "source", Kind: "seaweed", X: 10, Y: 60, Wild: &WildCell{}, Created: 0}
	minute := int64(1)
	for !BubbleRoll(c.ID, minute, 60) {
		minute++
	}
	b := &Bubble{ID: BubbleID(c.ID, minute), Source: c.ID, Minute: minute, Born: minute * MinuteMS, X: 10, Depth: 60}
	chars := map[string]*CharCell{c.ID: c}
	if !ValidBubble(b, chars, true) {
		t.Fatal("valid bubble rejected")
	}
	other := *b
	other.X = 20
	merged := MergeBubbles(map[string]*Bubble{b.ID: b}, map[string]*Bubble{b.ID: &other}, b.Born, chars)
	if merged[b.ID] == nil || merged[b.ID].X != 10 {
		t.Fatal("incorrect bubble tie break")
	}
	c.Path = []PathEvent{{Reason: "uproot", T: b.Born - 1}}
	if ValidBubble(b, chars, true) || !ValidBubble(b, chars, false) {
		t.Fatal("source history ignored")
	}
	if len(MergeBubbles(merged, nil, b.Born+100000, nil)) != 0 {
		t.Fatal("surfaced bubble merged")
	}
}

func TestBubblesGrowth(t *testing.T) {
	b := &Bubble{ID: "bubble:test:1", Source: "test", Minute: 1, Born: MinuteMS, X: 0, Depth: 90}
	if s := BubbleState(b, MinuteMS+50000); s == nil || s.X != 999 || s.Size != 3 || s.Y != 38 {
		t.Fatalf("unexpected bubble: %+v", s)
	}
	if BubbleState(b, MinuteMS+90000) != nil {
		t.Fatal("bubble did not surface")
	}
}

func TestEcologyDensityLegacyFractionalWrap(t *testing.T) {
	w := NewAmbientWorld("frac-density", HourMS, true)
	// Fill 384 integer cells inside the 31x31 window centered at (0, 20) (961 water cells).
	// 384/961 < 2/5 (allows breeding), while 385/961 >= 2/5 (blocks breeding).
	count := 0
	for dy := -15; dy <= 15 && count < 384; dy++ {
		for dx := -15; dx <= 15 && count < 384; dx++ {
			if dx == 0 && dy == 0 {
				continue
			}
			w.Cells = append(w.Cells, &CharCell{
				ID: "fill:" + itoa(count), Kind: "food", X: float64(WrapX(dx)), Y: float64(20 + dy), Born: HourMS,
			})
			count++
		}
	}
	// Truly fractional x=0.5 is ignored by JS Uint8Array indexing (384/961 < 0.4).
	w.Fishes["half"] = &FishState{ID: "half", X: 0.5, Y: 20, Facing: 1}
	w.Cells = append(w.Cells, &CharCell{ID: "half:0", Kind: "fish", Entity: "half", X: 0, Y: 0})
	if !NewDensityField(w).AllowsBreedingAt(0, 20) {
		t.Fatal("non-integer wrapped coordinate should not be counted in density")
	}
	// Legacy x=1e-12 keeps a non-zero wrapped X, yet y*WorldWidth + WrapXFloat(x)
	// rounds to exact integer index 20000 in float64, pushing density to 385/961 >= 0.4.
	w.Fishes["tiny"] = &FishState{ID: "tiny", X: 1e-12, Y: 20, Facing: 1}
	w.Cells = append(w.Cells, &CharCell{ID: "tiny:0", Kind: "fish", Entity: "tiny", X: 0, Y: 0})
	if NewDensityField(w).AllowsBreedingAt(0, 20) {
		t.Fatal("legacy x=1e-12 rounding y*WorldWidth+wrapX(x) to integer index must count toward density threshold")
	}
}
