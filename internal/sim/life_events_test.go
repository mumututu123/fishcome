package sim

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"testing"
	"time"
)

type lifeSnapshot struct {
	ambientSnapshot
	Life          *LifeState
	Legends       *LegendsState
	Contacts      map[string]*ContactState
	Travel        map[string]*TravelRecord
	Roots         map[string]int64
	BreedingOrder []string
}

func TestLifeShadowReplay(t *testing.T) {
	var fixtures []struct {
		Name, Root string
		Start      int64
		Terrain    Terrain
		Ambient    *bool
		Initial    lifeSnapshot
		Frames     []struct {
			Now      int64
			Action   string
			Edits    struct{ Fish, Scene map[string]float64 }
			Motions  map[string]struct{ DX, DY int }
			Expected lifeSnapshot
		}
	}
	readShadowGolden(t, "life", &fixtures)
	for _, f := range fixtures {
		t.Run(f.Name, func(t *testing.T) {
			w := f.Initial.ambientSnapshot.world(ambientReplay{Root: f.Root, Start: f.Start, Terrain: f.Terrain, Ambient: f.Ambient})
			w.Life, w.Legends, w.Contacts, w.Travel = f.Initial.Life, f.Initial.Legends, f.Initial.Contacts, f.Initial.Travel
			w.Roots, w.BreedingOrder = f.Initial.Roots, f.Initial.BreedingOrder
			for _, frame := range f.Frames {
				for id, x := range frame.Edits.Fish {
					w.Fishes[id].X = x
				}
				for id, x := range frame.Edits.Scene {
					w.Scenes[id].X = x
				}
				switch frame.Action {
				case "life":
					c := NewLifeContext(w, frame.Now)
					UpdateLife(w, frame.Now, c)
					for id, m := range frame.Motions {
						dx, dy := IdleMotion(w, w.Fishes[id], frame.Now, c)
						if dx != m.DX || dy != m.DY {
							t.Fatalf("at %d motion %s: %d,%d != %d,%d", frame.Now, id, dx, dy, m.DX, m.DY)
						}
					}
				case "legend":
					ProcessLegends(w, frame.Now)
				case "plankton":
					SpawnPlankton(w, frame.Now)
				case "step":
					w.Step(frame.Now)
				default:
					t.Fatal(frame.Action)
				}
				assertAmbient(t, w, frame.Expected.ambientSnapshot, frame.Now)
				got, want := w.Life, frame.Expected.Life
				if !reflect.DeepEqual(got.Bonds, want.Bonds) || !reflect.DeepEqual(got.Places, want.Places) || !reflect.DeepEqual(got.Haunts, want.Haunts) || !reflect.DeepEqual(got.Stories, want.Stories) || !reflect.DeepEqual(got.Events, want.Events) || !reflect.DeepEqual(got.EventThrough, want.EventThrough) || got.At != want.At || !reflect.DeepEqual(got.BloomThrough, want.BloomThrough) {
					a, _ := json.Marshal(got)
					b, _ := json.Marshal(want)
					t.Fatalf("at %d life mismatch:\n%s\n%s", frame.Now, a, b)
				}
				if !slices.Equal(got.BondOrder, want.BondOrder) {
					t.Fatalf("at %d bond order differs", frame.Now)
				}
				if !reflect.DeepEqual(w.Legends, frame.Expected.Legends) {
					a, _ := json.Marshal(w.Legends)
					b, _ := json.Marshal(frame.Expected.Legends)
					t.Fatalf("at %d legends mismatch:\n%s\n%s", frame.Now, a, b)
				}
				if !reflect.DeepEqual(w.Contacts, frame.Expected.Contacts) || !reflect.DeepEqual(w.Travel, frame.Expected.Travel) {
					t.Fatalf("at %d contacts or travel differs", frame.Now)
				}
				if f.Name == "random-events" || f.Name == "life-social-weather" || f.Name == "legends" || f.Name == "legends-godzilla" || f.Name == "legends-ship" || f.Name == "legends-ship-offline" {
					if !ValidateLife(w.Life, w, frame.Now) || !ValidLegends(w.Legends, w, frame.Now) {
						t.Fatalf("JS checkpoint rejected at %d", frame.Now)
					}
				}
			}
		})
	}
}

func realisticWorld5000() *AmbientWorld {
	const n = 5006
	// Sample the ordinary steady state, not the one-off hourly growth and
	// illness sweep. Boundary behavior has its own JS shadow fixtures.
	now := int64(1795859990000)/HourMS*HourMS + 30*MinuteMS
	w := NewAmbientWorld("00000000-0000-4000-8000-000000000001", now, true)
	w.Roots[w.ID] = now - 3*DayMS
	// This checkpoint follows a recent successful NPC hunt. Predators still
	// patrol normally, while the measured steady-state roster stays at 5,006.
	w.Population.HuntAt = now - MinuteMS
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("00000000-0000-4000-a000-%012x", i)
		x, y := float64(i%200*5), float64(i/200*3)
		facing := 1.
		if i%2 != 0 {
			x += 3
			facing = -1
		}
		gender := "male"
		if i%2 != 0 {
			gender = "female"
		}
		created := now - 2*DayMS - int64(i%24)*500
		fed := now - DayMS - 500
		w.Fishes[id] = &FishState{ID: id, X: x, Y: y, Facing: facing, Created: created, LastFed: fed, HungerAt: now + DayMS, Gender: gender, CX: float64(i%5) / 5, CY: float64(i%3) / 3}
		w.Ops[id] = &InitialOp{ID: id, Kind: "fish", Gender: gender, T: created}
		for j := 0; j < i%8+5; j++ {
			ch := "-"
			if j == 0 {
				ch = "o"
			}
			w.Cells = append(w.Cells, &CharCell{ID: fmt.Sprintf("%s:%d", id, j), Kind: "fish", Entity: id, X: float64(j % 4), Y: float64(j / 4), Ch: ch, Created: created, Path: []PathEvent{}})
		}
	}
	for i := 0; i < 4; i++ {
		x := 800 + i*13
		y := int(w.Depths[x]) - 1
		id := WeedID("floor:"+itoa(x), now/HourMS-1)
		w.Cells = append(w.Cells, &CharCell{ID: id, Kind: "seaweed", Entity: id, Ch: "草", X: float64(x), Y: float64(y), Created: now - HourMS, Wild: &WildCell{Source: "floor:" + itoa(x), Hour: now/HourMS - 1, Plant: id, Index: 0, X: float64(x), Y: float64(y)}, Path: []PathEvent{}})
	}
	// Include a real previously closed legend and a current bubble source.
	w.Legends = NewLegends(now)
	for slot := now/LegendPeriod - 7; slot >= w.Roots[w.ID]/LegendPeriod; slot-- {
		if p := LegendSchedule(w.Roots, w.ID, slot); p != nil && p.Ends < now {
			minute := 0
			if p.Kind == "ship" {
				minute = 60
			}
			w.Legends.Events[p.ID] = &LegendEvent{Seed: p.Seed, Slot: p.Slot, At: p.Started, Arms: map[int]*LegendArm{}, Minute: minute, Drops: []LegendDrop{}}
			w.Legends.EventOrder = []string{p.ID}
			break
		}
	}
	for x := 800; x < 1000; x++ {
		y := int(w.Depths[x]) - 1
		id := WeedID("floor:"+itoa(x), now/HourMS-2)
		minute := now / MinuteMS
		if !BubbleRoll(id, minute, float64(y)) {
			continue
		}
		w.Cells = append(w.Cells, &CharCell{ID: id, Kind: "seaweed", Entity: id, Ch: "草", X: float64(x), Y: float64(y), Created: now - 2*HourMS, Wild: &WildCell{Source: "floor:" + itoa(x), Hour: now/HourMS - 2, Plant: id, Index: 0, X: float64(x), Y: float64(y)}, Path: []PathEvent{}})
		bubbleID := BubbleID(id, minute)
		w.Bubbles[bubbleID] = &Bubble{ID: bubbleID, Source: id, Minute: minute, Born: minute * MinuteMS, X: float64(x), Depth: float64(y)}
		break
	}
	w.Life = NewLife(now - 1000)
	UpdateLife(w, now, NewLifeContext(w, now))
	for _, bond := range w.Life.Bonds {
		bond.Seconds, bond.Run = 90, 90
	}
	return w
}
func TestFullStep5000Latency(t *testing.T) {
	// Coverage counters deliberately instrument every inner-loop branch.
	// Measure the same gate in an uninstrumented child when running -cover;
	// this still executes the complete latency test, not a relaxed threshold.
	if !testing.Short() && testing.CoverMode() != "" && !raceEnabled {
		out, err := exec.Command("go", "test", "-cover=false", "-count=1", "-v", "-run", "^TestFullStep5000Latency$", ".").CombinedOutput()
		t.Logf("production-path latency:\n%s", out)
		if err != nil {
			t.Fatal(err)
		}
		return
	}
	w := realisticWorld5000()
	warmup := 20
	if testing.Short() {
		warmup = 2
	}
	for i := 0; i < warmup; i++ {
		w.Step(w.Tick + 500)
	}
	if testing.Short() {
		for range 2 {
			w.Step(w.Tick + 500)
		}
		return
	}
	// At least 100 observations are needed for a meaningful nearest-rank P99.
	count := 100
	if raceEnabled {
		count = 10
	}
	times := make([]time.Duration, count)
	for i := range times {
		prior := w.workspace
		start := stepClockNow()
		w.Step(w.Tick + 500)
		times[i] = stepClockNow() - start
		if !raceEnabled && times[i] >= 3*time.Millisecond {
			t.Logf("slow tick %d %s fish=%d pairs=%d cache rebuild=%t", i, times[i], len(w.Fishes), len(w.Breeding), prior != w.workspace)
		}
	}
	slices.Sort(times)
	median, p99 := (times[(len(times)-1)/2]+times[len(times)/2])/2, times[(99*len(times)+99)/100-1]
	t.Logf("5,006 fish full step median %s, P99 %s", median, p99)
	if raceEnabled {
		return
	}
	maxMedian, maxP99 := 1500*time.Microsecond, 3*time.Millisecond
	if os.Getenv("CI") == "true" {
		maxMedian, maxP99 = 5*time.Millisecond, 10*time.Millisecond
	}
	if median >= maxMedian || p99 >= maxP99 {
		t.Fatalf("full step latency exceeds target (%s / %s)", maxMedian, maxP99)
	}
}
func BenchmarkFullStep5000(b *testing.B) {
	w := realisticWorld5000()
	for i := 0; i < 20; i++ {
		w.Step(w.Tick + 500)
	}
	b.ReportAllocs()
	// Record the entire timed run as well as ns/op, so longer runs expose
	// the real distribution rather than only the short latency-test window.
	times := make([]time.Duration, b.N)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		start := b.Elapsed()
		w.Step(w.Tick + 500)
		times[i] = b.Elapsed() - start
	}
	b.StopTimer()
	slices.Sort(times)
	b.ReportMetric(float64((times[(len(times)-1)/2]+times[len(times)/2])/2)/1000, "median-us/step")
	b.ReportMetric(float64(times[(99*len(times)+99)/100-1])/1000, "p99-us/step")
}

func TestLifeSchedules(t *testing.T) {
	for i, want := range []string{"quiet", "social", "deep", "curious"} {
		if got := Personality(string(rune('a' + i))); got != want {
			t.Fatalf("personality: %s != %s", got, want)
		}
	}
	w := NewAmbientWorld("test", 0, true)
	for i, want := range []string{"current", "light", "plankton", "calm"} {
		now := int64(i) * 180000
		if got := WeatherAt(w, now); got.Type != want {
			t.Fatalf("weather at %d: %+v", now, got)
		}
		if got := WeatherAt(w, now+55000); got.Type != "calm" {
			t.Fatalf("expired weather: %+v", got)
		}
	}
	for slot, want := range map[int64]string{3: "hiccup", 6: "blossom", 7: "bottle", 11: "radio", 15: "whale", 17: "meeting", 49: "parade", 55: "meteor"} {
		if got := EventSchedule(w.Roots, "test", slot); got == nil || got.Kind != want {
			t.Fatalf("event slot %d: %+v", slot, got)
		}
	}
	for slot, want := range map[int64]string{20: "ship", 55: "godzilla", 321: "cthulhu"} {
		if got := LegendSchedule(w.Roots, "test", slot); got == nil || got.Kind != want {
			t.Fatalf("legend slot %d: %+v", slot, got)
		}
	}
}

func TestLifeStoriesAndPlankton(t *testing.T) {
	w := NewAmbientWorld("test", 0, true)
	SpawnPlankton(w, 360000)
	if len(w.Cells) != 10 {
		t.Fatalf("plankton count %d", len(w.Cells))
	}
	SpawnPlankton(w, 361000)
	if len(w.Cells) != 10 {
		t.Fatal("repeated bloom")
	}
	DissolvePlankton(w, 435000)
	for _, c := range w.Cells {
		if c.Kind != "burn" || c.Path[0].Reason != "dissolve" {
			t.Fatalf("undissolved %+v", c)
		}
	}
	for i := int64(0); i < 520; i++ {
		RecordStory(w, "meal", stamp(i), i, Story{})
	}
	if len(w.Life.Stories) != 512 || w.Life.Stories["meal:0"] != nil {
		t.Fatal("story cap")
	}
	RecordStory(w, "meal", "519", 600, Story{})
	if w.Life.Stories["meal:519"].At != 519 {
		t.Fatal("story conflict selection")
	}
}

func TestLifeValidationAndEasterEggs(t *testing.T) {
	w := NewAmbientWorld("test", 0, true)
	w.Ops["a"] = &InitialOp{ID: "a", Kind: "fish"}
	w.Ops["b"] = &InitialOp{ID: "b", Kind: "fish"}
	w.Fishes["a"] = &FishState{ID: "a", X: 998, Y: 20, Facing: 1}
	w.Fishes["b"] = &FishState{ID: "b", X: 1, Y: 20, Facing: 1}
	w.Life = NewLife(0)
	b := &Bond{A: "a", B: "b", Seconds: 45, At: 1, LastNear: 1}
	w.Life.Bonds["a|b"] = b
	if !ValidateLife(w.Life, w, 1) {
		t.Fatal("valid bond rejected")
	}
	n := *b
	n.At, n.Seconds = 2, 10
	if got := MergeBonds(w.Life.Bonds, map[string]*Bond{"a|b": &n})["a|b"]; got.Seconds != 45 || got.At != 2 {
		t.Fatalf("merge %+v", got)
	}
	b.Seconds = 3601
	if ValidateLife(w.Life, w, 1) {
		t.Fatal("invalid bond accepted")
	}
	b.Seconds = 45
	w.Scenes["chat-floor"] = &SceneState{ID: "chat-floor"}
	message := "00000000-0000-4000-8000-000000000000"
	index := 1
	w.Cells = []*CharCell{{ID: "echo", Kind: "scene", Entity: "chat-floor", Chat: message, ChatIndex: &index, Ch: "👩‍🚀", X: 1, Y: 20}, {ID: "glyph", Kind: "fish", Entity: "a", Ch: "👩‍🚀", X: 1, Y: 0}}
	w.ChatSources = map[string]*ChatMemorySource{message: {ID: message, Kind: "chat", Actor: "past", Body: ChatMemoryBody{Text: "木👩‍🚀é", Nick: "旧作者", T: 0, Roots: []string{message}}}}
	if !EchoCells(w)["echo"] {
		t.Fatal("seam echo")
	}
	if m := MemoryForCell(w, "echo"); m == nil || m.Text != "木👩‍🚀é" {
		t.Fatalf("memory %+v", m)
	}
	index = 99
	if MemoryForCell(w, "echo") != nil {
		t.Fatal("invalid memory")
	}
	s := LegendSchedule(w.Roots, "test", 321)
	w.Legends = NewLegends(s.Started)
	w.Legends.Events[s.ID] = &LegendEvent{Seed: s.Seed, Slot: s.Slot, At: s.Started, Arms: map[int]*LegendArm{}, Drops: []LegendDrop{}}
	if !ValidLegends(w.Legends, w, s.Started) {
		t.Fatal("valid legend rejected")
	}
	w.Legends.Events[s.ID].Minute = 1
	if ValidLegends(w.Legends, w, s.Started) {
		t.Fatal("invalid minute accepted")
	}
}

func TestFriendSignalsAndAncestry(t *testing.T) {
	w := NewAmbientWorld("test", 0, true)
	w.Life = NewLife(0)
	w.Fishes["a"] = &FishState{ID: "a"}
	w.Fishes["b"] = &FishState{ID: "b"}
	at := int64(600000)
	for HashString("greeting:reunion:a:b:"+stamp(at/600000))%3 != 0 {
		at += 600000
	}
	RecordStory(w, "reunion", "a", at, Story{Other: "b"})
	w.Life.Bonds["a|b"] = &Bond{A: "a", B: "b", Seconds: 45, At: at, LastNear: at}
	for i, ch := range []string{"好", "久", "不", "见"} {
		now := at + int64(i)*1500
		w.Life.Bonds["a|b"].LastNear = now
		got := FriendSignals(w, now)
		fish := "a"
		if i%2 != 0 {
			fish = "b"
		}
		if len(got) != 1 || got[0].Fish != fish || got[0].Ch != ch || got[0].Alpha != 1 {
			t.Fatalf("beat %d %+v", i, got)
		}
	}
	if len(FriendSignals(w, at+6000)) != 0 || len(FriendSignals(w, at-1)) != 0 {
		t.Fatal("greeting replayed outside its window")
	}
	parent := "founder"
	var history []PathEvent
	for i := 1; i <= 3; i++ {
		id := "receipt-" + itoa(i)
		baby := "born:" + id
		w.Breeding[id] = &BreedingRecord{ID: id, Status: "born", Baby: &BabyOrigin{ID: baby, Parents: []string{parent, "partner"}, Cells: []BornCell{{ID: "same-cell", Parent: parent, Before: "木", After: "木"}}}}
		history = append(history, PathEvent{Reason: "birth", Birth: id, Target: baby, From: parent, Before: "木", After: "木"})
		parent = baby
	}
	w.Fishes[parent] = &FishState{ID: parent}
	c := &CharCell{ID: "same-cell", Ch: "木", Kind: "fish", Entity: parent, Path: history}
	w.Cells = append(w.Cells, c)
	glyph := AncestralGlyph(w, parent)
	if glyph == nil || glyph.Generations != 4 || glyph.Ancestor != "founder" {
		t.Fatalf("ancestry %+v", glyph)
	}
	c.Path = append(c.Path, PathEvent{Reason: "eat", Target: parent})
	if AncestralGlyph(w, parent) != nil {
		t.Fatal("broken inheritance accepted")
	}
}

func TestLifeAndLegendMerge(t *testing.T) {
	w := NewAmbientWorld("test", 0, true)
	w.Fishes["a"] = &FishState{ID: "a"}
	w.Scenes["home"] = &SceneState{ID: "home"}
	a, b := NewLife(100), NewLife(200)
	a.Places["a"] = &Place{Scene: "home", Seconds: 45, At: 100}
	b.Places["a"] = &Place{Scene: "home", Seconds: 10, At: 200}
	a.Bonds["a|b"] = &Bond{A: "a", B: "b", Seconds: 90, At: 100, LastNear: 100}
	b.Bonds["a|b"] = &Bond{A: "a", B: "b", Seconds: 10, At: 200, LastNear: 200}
	r := MergeLife(a, b, w)
	if r.At != 200 || r.Places["a"].Seconds != 45 || r.Bonds["a|b"].Seconds != 90 || !reflect.DeepEqual(r, MergeLife(b, a, w)) {
		t.Fatal("life merge counters or order")
	}
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var decoded LifeState
	if err = json.Unmarshal(raw, &decoded); err != nil || !slices.Equal(decoded.BondOrder, r.BondOrder) {
		t.Fatal("bond insertion order lost")
	}
	p := LegendSchedule(w.Roots, "test", 321)
	left, right := NewLegends(p.Started+22000), NewLegends(p.Started+23000)
	migrated := p.Started + 23000
	arm := &LegendArm{Fish: "a", At: p.Started + 21000, X: 20, Y: 30, Pose: BreedingPose{X: 20, Y: 30, Facing: 1}, Cells: []string{"a:0", "a:1"}}
	later := *arm
	later.X = 21
	later.MigratedAt = &migrated
	left.Events[p.ID] = &LegendEvent{Seed: p.Seed, Slot: p.Slot, At: p.Started, Arms: map[int]*LegendArm{0: arm}, Drops: []LegendDrop{}}
	right.Events[p.ID] = &LegendEvent{Seed: p.Seed, Slot: p.Slot, At: p.Started, Arms: map[int]*LegendArm{0: &later, 1: &later}, Drops: []LegendDrop{}}
	merged := MergeLegends(left, right, migrated)
	if merged.Events[p.ID].Arms[0].X != 21 || len(merged.Events[p.ID].Arms) != 1 || !reflect.DeepEqual(merged, MergeLegends(right, left, migrated)) {
		t.Fatal("legend migration merge")
	}
	w.Legends = merged
	w.Fishes["a"].X = 22
	w.Fishes["a"].Y = 30
	w.Fishes["a"].Facing = 1
	RetargetCapture(w, "a", migrated+500)
	if merged.Events[p.ID].Arms[0].X != 23 {
		t.Fatal("capture retarget")
	}
}

func TestDenseBondsAndBatchedStories(t *testing.T) {
	w := NewAmbientWorld("test", 0, true)
	w.Life = NewLife(0)
	for i := 0; i < 100; i++ {
		id := fmt.Sprintf("fish-%03d", i)
		w.Fishes[id] = &FishState{ID: id, X: 100 + float64(i%10), Y: 20 + float64(i/10), Facing: 1}
		w.Cells = append(w.Cells, &CharCell{ID: id + ":0", Kind: "fish", Entity: id})
	}
	c := NewLifeContext(w, 1000)
	UpdateLife(w, 1000, c)
	if len(w.Life.Bonds) != BondLimit || len(w.Life.BondOrder) != BondLimit || w.Life.BondOrder[0] != "fish-000|fish-001" {
		t.Fatal("dense pair cap or order")
	}
	c = NewLifeContext(w, 2000)
	UpdateLife(w, 2000, c)
	if w.Life.Bonds["fish-000|fish-001"].Seconds != 2 || len(w.Life.Bonds) != BondLimit {
		t.Fatal("dense pair observation")
	}
	a, b := NewAmbientWorld("test", 0, true), NewAmbientWorld("test", 0, true)
	b.storyBatch = true
	for i := 0; i < 1200; i++ {
		id := fmt.Sprintf("fish-%04d", (i*7919)%997)
		at := int64(i % 400)
		RecordStory(a, "meal", id, at, Story{})
		RecordStory(b, "meal", id, at, Story{})
	}
	if !reflect.DeepEqual(a.Life.Stories, b.Life.Stories) {
		t.Fatal("batch differs from sequential story retention")
	}
}
func TestEventValidationRejectsMalformedRecords(t *testing.T) {
	w := NewAmbientWorld("test", 0, true)
	p := EventSchedule(w.Roots, "test", 7)
	e := &RandomEvent{ID: p.ID, Seed: p.Seed, Slot: p.Slot, Kind: p.Kind, At: p.Started, X: 0, Y: 5, Fishes: []string{}, Plants: []string{}}
	if !ValidEvent(e, w, p.Started) {
		t.Fatal("valid bottle rejected")
	}
	raw, _ := json.Marshal(e)
	var invalid RandomEvent
	modified := append(raw[:len(raw)-1], []byte(`,"extra":true}`)...)
	if err := json.Unmarshal(modified, &invalid); err != nil || ValidEvent(&invalid, w, p.Started) {
		t.Fatal("unknown event field accepted")
	}
	w.Ops["a"] = &InitialOp{ID: "a", Kind: "fish"}
	e.Fishes = []string{"a", "a"}
	if ValidEvent(e, w, p.Started) {
		t.Fatal("duplicate event fish accepted")
	}
	e.Fishes = []string{}
	e.Kind = "whale"
	if ValidEvent(e, w, p.Started) {
		t.Fatal("wrong event kind accepted")
	}
}
