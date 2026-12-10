package sim

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"testing"
	"time"
)

// Full replay includes the checkpoint fields owned by sim and the archive
// directory owned by the merge caller. Cells and ordered tables retain order.
type fullShadowSnapshot struct {
	lifeSnapshot
	Tick, ContactAt    int64
	Terrain            Terrain
	Archives           *ArchiveState
	Chats, ChatSources map[string]*ChatMessage
	PendingChatGlyphs  int
}

func (s fullShadowSnapshot) restore() *AmbientWorld {
	ids := make([]string, 0, len(s.Roots))
	for id := range s.Roots {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, compareUTF16)
	w := s.ambientSnapshot.world(ambientReplay{Root: ids[0], Start: s.Tick, Terrain: s.Terrain})
	w.TerrainSeed, w.Roots = s.Terrain.Seed, s.Roots
	w.Life, w.Legends, w.Contacts, w.Travel = s.Life, s.Legends, s.Contacts, s.Travel
	w.BreedingOrder, w.ContactAt = s.BreedingOrder, s.ContactAt
	w.Chats, w.ChatSources, w.PendingChatGlyphs = s.Chats, s.ChatSources, s.PendingChatGlyphs
	return w
}

func fullShadowSnap(w *AmbientWorld, archives *ArchiveState) fullShadowSnapshot {
	return fullShadowSnapshot{
		lifeSnapshot: lifeSnapshot{ambientSnap(w), w.Life, w.Legends, w.Contacts, w.Travel, w.Roots, w.BreedingOrder},
		Tick:         w.Tick, ContactAt: w.ContactAt, Terrain: worldTerrain(w), Archives: archives,
		Chats: w.Chats, ChatSources: w.ChatSources, PendingChatGlyphs: w.PendingChatGlyphs,
	}
}

func equalPtr[T comparable](a, b *T) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func equalPathEvent(a, b PathEvent) bool {
	return a.ID == b.ID && a.T == b.T && a.Reason == b.Reason && a.Target == b.Target &&
		a.Rank == b.Rank && a.Birth == b.Birth && a.From == b.From && a.Before == b.Before &&
		a.After == b.After && a.Fish == b.Fish && a.Cause == b.Cause && a.Seed == b.Seed &&
		a.LegendReason == b.LegendReason &&
		equalPtr(a.Slot, b.Slot) && equalPtr(a.At, b.At) && equalPtr(a.Arm, b.Arm) &&
		equalPtr(a.Attack, b.Attack) && equalPtr(a.X, b.X) && equalPtr(a.Y, b.Y)
}

func equalGhostOrigin(a, b *GhostOrigin) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Seed == b.Seed && a.Slot == b.Slot && a.Minute == b.Minute && a.Index == b.Index &&
		(a.Prior == nil) == (b.Prior == nil) && slices.Equal(a.Prior, b.Prior)
}

func equalCharCell(a, b *CharCell) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if a.ID != b.ID || a.Payer != b.Payer || a.Ch != b.Ch || a.Color != b.Color ||
		a.Kind != b.Kind || a.Entity != b.Entity || a.X != b.X || a.Y != b.Y ||
		a.Created != b.Created || a.MoveAt != b.MoveAt || a.EditAt != b.EditAt || a.Chat != b.Chat {
		return false
	}
	aBorn := a.HasBorn || a.Born != 0 || a.Kind == "food"
	bBorn := b.HasBorn || b.Born != 0 || b.Kind == "food"
	if aBorn != bBorn || (aBorn && a.Born != b.Born) {
		return false
	}
	aFall := a.HasFall || a.Fall != 0 || a.Kind == "food"
	bFall := b.HasFall || b.Fall != 0 || b.Kind == "food"
	if aFall != bFall || (aFall && a.Fall != b.Fall) {
		return false
	}
	if (a.Path == nil) != (b.Path == nil) || len(a.Path) != len(b.Path) {
		return false
	}
	for i := range a.Path {
		if !equalPathEvent(a.Path[i], b.Path[i]) {
			return false
		}
	}
	return equalPtr(a.Wild, b.Wild) && equalPtr(a.SwayFromX, b.SwayFromX) &&
		equalPtr(a.SwayAt, b.SwayAt) && equalPtr(a.EcoGraceAt, b.EcoGraceAt) &&
		equalPtr(a.Plankton, b.Plankton) && equalGhostOrigin(a.Ghost, b.Ghost) &&
		equalPtr(a.ChatIndex, b.ChatIndex)
}

func equalCharCells(a, b []*CharCell) bool {
	if (a == nil) != (b == nil) || len(a) != len(b) {
		return false
	}
	for i := range a {
		if !equalCharCell(a[i], b[i]) {
			return false
		}
	}
	return true
}

func equalFishState(a, b *FishState) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if a.ID != b.ID || a.Actor != b.Actor || a.Nick != b.Nick || a.Name != b.Name ||
		a.Gender != b.Gender || a.Birth != b.Birth || a.X != b.X || a.Y != b.Y ||
		a.Facing != b.Facing || a.Created != b.Created || a.LastFed != b.LastFed ||
		a.HungerAt != b.HungerAt || a.CX != b.CX || a.CY != b.CY || a.PosAt != b.PosAt {
		return false
	}
	if a.HasLastMealAt != b.HasLastMealAt || (a.HasLastMealAt && a.LastMealAt != b.LastMealAt) {
		return false
	}
	return slices.Equal(a.Parents, b.Parents)
}

func equalFishes(a, b map[string]*FishState) bool {
	if len(a) != len(b) {
		return false
	}
	for id, fa := range a {
		fb, ok := b[id]
		if !ok || !equalFishState(fa, fb) {
			return false
		}
	}
	return true
}

func checkFullShadow(t *testing.T, got, want fullShadowSnapshot) {
	t.Helper()
	// Marshal the typed checkpoint, excluding transient caches. Compare every
	// persisted field and report the first differing row, not megabytes of JSON.
	tick := want.Tick
	var compare func(reflect.Value, reflect.Value)
	compare = func(g, e reflect.Value) {
		for i := 0; i < e.NumField(); i++ {
			name := e.Type().Field(i).Name
			left, right := g.Field(i), e.Field(i)
			if e.Type().Field(i).Anonymous {
				compare(left, right)
				continue
			}
			// Fast zero-allocation exact checks for the 45k-cell / 5k-fish hot
			// tables; any mismatch falls through to the JSON diff path below.
			switch l := left.Interface().(type) {
			case []*CharCell:
				if r, ok := right.Interface().([]*CharCell); ok && equalCharCells(l, r) {
					continue
				}
			case map[string]*FishState:
				if r, ok := right.Interface().(map[string]*FishState); ok && equalFishes(l, r) {
					continue
				}
			default:
				if reflect.DeepEqual(l, right.Interface()) {
					continue
				}
			}
			// Internal order caches/optional-field markers are not serialized.
			a, err := json.Marshal(left.Interface())
			if err != nil {
				t.Fatal(err)
			}
			b, err := json.Marshal(right.Interface())
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Equal(a, b) {
				continue
			}
			var l, r any
			if err = json.Unmarshal(a, &l); err != nil {
				t.Fatal(err)
			}
			if err = json.Unmarshal(b, &r); err != nil {
				t.Fatal(err)
			}
			if reflect.DeepEqual(l, r) {
				continue
			}
			switch want := r.(type) {
			case map[string]any:
				if actual, ok := l.(map[string]any); ok {
					for id, v := range want {
						if !reflect.DeepEqual(actual[id], v) {
							t.Fatalf("tick %d %s[%s]: got %v want %v", tick, name, id, actual[id], v)
						}
					}
					if len(actual) != len(want) {
						t.Fatalf("tick %d %s count: got %d want %d", tick, name, len(actual), len(want))
					}
				}
			case []any:
				if actual, ok := l.([]any); ok {
					for i := 0; i < min(len(actual), len(want)); i++ {
						if !reflect.DeepEqual(actual[i], want[i]) {
							t.Fatalf("tick %d %s[%d]: got %v want %v", tick, name, i, actual[i], want[i])
						}
					}
					t.Fatalf("tick %d %s count: got %d want %d", tick, name, len(actual), len(want))
				}
			}
			t.Fatalf("tick %d %s differs: got %s want %s", tick, name, a, b)
		}
	}
	compare(reflect.ValueOf(got), reflect.ValueOf(want))
	if !slices.Equal(got.Life.BondOrder, want.Life.BondOrder) ||
		!slices.Equal(got.Population.IllnessOrder, want.Population.IllnessOrder) ||
		!slices.Equal(got.Legends.EventOrder, want.Legends.EventOrder) ||
		!slices.Equal(got.Legends.BurnOrder, want.Legends.BurnOrder) ||
		!slices.Equal(got.Legends.DeathOrder, want.Legends.DeathOrder) {
		t.Fatalf("tick %d ordered records differ", want.Tick)
	}
}

// These files contain the original JS-engine output, including the full
// replay's consecutive JSON values. Never regenerate them from Go.
func openShadowGolden(t *testing.T, path string) io.Reader {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	r, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	return r
}

func readShadowGolden(t *testing.T, mode string, dst any) {
	t.Helper()
	dec := json.NewDecoder(openShadowGolden(t, "testdata/shadow-"+mode+".json.gz"))
	if err := dec.Decode(dst); err != nil {
		t.Fatal(err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		t.Fatalf("unexpected trailing replay data: %v", err)
	}
}

func TestShadowReplay100Steps5006(t *testing.T) {
	// Optional external checkpoint must be a frozen JS-exported gzip stream,
	// not a raw world checkpoint (the historical exporter is retired).
	checkpoint := os.Getenv("FISHCOME_SHADOW_CHECKPOINT")
	short := testing.Short() && checkpoint == ""
	golden := "testdata/shadow-full.json.gz"
	if path := checkpoint; path != "" {
		if !filepath.IsAbs(path) {
			path = filepath.Join("..", "..", path)
		}
		golden = path
	}
	dec := json.NewDecoder(openShadowGolden(t, golden))
	var err error
	counts := map[string]int{}
	dense := map[string]*AmbientWorld{}
	for {
		var header struct {
			Name               string
			Steps              int
			Initial            fullShadowSnapshot
			ArchivedLastMeals  map[string]int64
			ArchivedGrassMeals map[string]bool
		}
		if err = dec.Decode(&header); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		w := header.Initial.restore()
		w.ArchivedLastMeals = header.ArchivedLastMeals
		w.ArchivedGrassMeals = header.ArchivedGrassMeals
		archives := header.Initial.Archives
		if header.Name != "full" && len(w.Fishes) != 5006 {
			t.Fatalf("expected 5006 fish, got %d", len(w.Fishes))
		}
		steps := header.Steps
		if short && header.Name == "5006" {
			steps = min(steps, 10)
		}
		for i := 0; i < steps; i++ {
			var frame struct {
				Now      int64
				Merged   *fullShadowSnapshot
				Merge    *fullShadowSnapshot
				Archived *MergeArchiveData
				Expected fullShadowSnapshot
			}
			if err := dec.Decode(&frame); err != nil {
				t.Fatal(err)
			}
			if frame.Merge != nil {
				if err := MergeWorld(w, frame.Merge.restore(), MergeOptions{AllowUnsigned: true, Archives: archives, OtherArchives: frame.Merge.Archives, Archived: frame.Archived}); err != nil {
					t.Fatal(err)
				}
				ReconcileGeometry(w, w.Tick)
				if frame.Merged == nil {
					t.Fatal("missing merged checkpoint")
				}
				if header.Name == "full" {
					f1 := w.Fishes["resident-001"]
					if f1 == nil || !f1.HasLastMealAt || f1.LastMealAt != frame.Archived.LastMeals["resident-001"] || f1.LastFed != frame.Archived.LastMeals["resident-001"] {
						t.Fatalf("merged real archive meal not restored on resident-001: %+v", f1)
					}
				}
				checkFullShadow(t, fullShadowSnap(w, archives), *frame.Merged)
			}
			w.Step(frame.Now)
			if header.Name == "full" && i == 0 {
				f0 := w.Fishes["resident-000"]
				if f0 == nil || !f0.HasLastMealAt || f0.LastMealAt != header.ArchivedLastMeals["resident-000"] {
					t.Fatalf("initial real archive meal not applied on resident-000: %+v", f0)
				}
			}
			checkFullShadow(t, fullShadowSnap(w, archives), frame.Expected)
		}
		if header.Name != "full" {
			dense[header.Name] = w
		}
		counts[header.Name] = steps
		t.Logf("%s: %d consecutive steps, zero checkpoint differences", header.Name, steps)
		if short && header.Name == "5006" {
			break // Short replay intentionally leaves the rest of the stream unread.
		}
	}
	if short {
		if counts["full"] != 100 || counts["5006"] != 10 {
			t.Fatalf("incomplete short replay: %v", counts)
		}
		return
	}
	if counts["full"] != 100 || counts["5006"] != 100 {
		t.Fatalf("incomplete replay: %v", counts)
	}
	if checkpoint != "" && counts["checkpoint"] != 100 {
		t.Fatal("external checkpoint not replayed")
	}
	if testing.CoverMode() != "" {
		// Measure uninstrumented ticks, just as the existing full-step gate
		// does. Coverage counters otherwise measure instrumentation overhead.
		out, err := exec.Command("go", "test", "-cover=false", "-count=1", "-v", "-run", "^TestShadowReplay100Steps5006$", ".").CombinedOutput()
		t.Logf("uninstrumented replay and latency:\n%s", out)
		if err != nil {
			t.Fatal(err)
		}
		return
	}
	if raceEnabled {
		t.Log("skipping uninstrumented microsecond latency gate under -race")
		return
	}
	for name, w := range dense {
		t.Run(name+"-latency", func(t *testing.T) {
			for i := 0; i < 20; i++ {
				w.Step(w.Tick + 500)
			}
			runtime.GC()
			times := make([]time.Duration, 100)
			for i := range times {
				start := stepClockNow()
				w.Step(w.Tick + 500)
				times[i] = stepClockNow() - start
			}
			slices.Sort(times)
			median, p99 := (times[49]+times[50])/2, times[98]
			t.Logf("5,006 fish full step median %s, P99 %s", median, p99)
			maxMedian, maxP99 := 1500*time.Microsecond, 3*time.Millisecond
			if os.Getenv("CI") == "true" {
				maxMedian, maxP99 = 5*time.Millisecond, 10*time.Millisecond
			}
			if median >= maxMedian || p99 >= maxP99 {
				t.Fatalf("full step latency exceeds target (%s / %s)", maxMedian, maxP99)
			}
		})
	}
}

func TestEcology30DayStress(t *testing.T) {
	w := NewAmbientWorld("stress", HourMS, true)
	var plan *VolcanoPlanRecord
	for slot := w.Tick / VolcanoPeriodMS; plan == nil; slot++ {
		plan = VolcanoPlan(w, slot)
	}
	born := plan.Slot*VolcanoPeriodMS + WarningMS
	w.Tick = (born/HourMS + 1) * HourMS
	w.Population = NewPopulation(w.Tick)
	id := plan.ID + ":0"
	w.Population.Eruption = &VolcanoEruption{VolcanoPlanRecord: *plan, At: plan.Slot * VolcanoPeriodMS, Emitted: 1, NextAt: born + EmissionMS, Particles: map[string]*MagmaParticle{id: {ID: id, X: plan.X, Y: int(w.Depths[plan.X]) - 5, Born: born, Rise: 3}}}
	for i := 0; i < 320; i++ {
		id := fmt.Sprintf("resident-%04d", i)
		w.Fishes[id] = &FishState{ID: id, X: float64(i % 80 * 12), Y: float64(i/80*10 + 10), Facing: 1, Created: 0, LastFed: 0, HungerAt: DayMS}
		size := 6
		if i%10 == 0 {
			size = 48
		}
		for j := 0; j < size; j++ {
			w.Cells = append(w.Cells, &CharCell{ID: fmt.Sprintf("%s:%d", id, j), Kind: "fish", Entity: id, X: float64(j % 8), Y: float64(j / 8), Ch: "o", Path: []PathEvent{}})
		}
	}
	heap := func() uint64 { runtime.GC(); var m runtime.MemStats; runtime.ReadMemStats(&m); return m.HeapAlloc }
	w.Step(w.Tick)
	if len(w.Rocks) == 0 {
		t.Fatal("stress must exercise cooled volcanic rocks")
	}
	base := heap()
	var maxCells, maxBubbles, maxBonds, maxStories, maxRocks int
	var peak uint64
	hours := 720
	if testing.Short() {
		hours = 72 // Thirty-day cumulative equilibrium is covered by the full test.
	}
	for h := 1; h <= hours; h++ {
		w.Step(w.Tick + HourMS)
		maxCells = max(maxCells, len(w.Cells))
		maxBubbles = max(maxBubbles, len(w.Bubbles))
		maxBonds = max(maxBonds, len(w.Life.Bonds))
		maxStories = max(maxStories, len(w.Life.Stories))
		maxRocks = max(maxRocks, len(w.Rocks))
		if len(w.Life.Bonds) > 4096 || len(w.Life.Stories) > 512 || len(w.Rocks) > 2000 || len(w.Bubbles) > 2000 || len(w.Cells) > 100000 {
			t.Fatalf("hour %d: limits exceeded: cells=%d bubbles=%d bonds=%d stories=%d rocks=%d", h, len(w.Cells), len(w.Bubbles), len(w.Life.Bonds), len(w.Life.Stories), len(w.Rocks))
		}
		if h%24 == 0 {
			peak = max(peak, heap())
			if peak > base+32*1024*1024 {
				t.Fatalf("hour %d: live heap grew from %d to %d", h, base, peak)
			}
		}
	}
	if len(w.Fishes) == 0 {
		t.Fatal("stress world became unpopulated")
	}
	t.Logf("%d hours: remaining fish=%d, peak cells=%d bubbles=%d bonds=%d stories=%d rocks=%d, live heap=%d (baseline %d)", hours, len(w.Fishes), maxCells, maxBubbles, maxBonds, maxStories, maxRocks, peak, base)
	runtime.KeepAlive(w)
}

func TestV2Rules(t *testing.T) {
	for _, v2 := range []bool{false, true} {
		t.Run(fmt.Sprintf("v2=%t", v2), func(t *testing.T) {
			const now = 2 * HourMS
			newWorld := func() *AmbientWorld {
				w := NewAmbientWorld("rules", now, false)
				w.RulesV2 = v2
				w.Life = NewLife(now)
				return w
			}
			addFish := func(w *AmbientWorld, id string, x, y float64, size int) {
				w.Fishes[id] = &FishState{ID: id, X: x, Y: y, Facing: 1, Created: now - HourMS, LastFed: now - HourMS, HungerAt: now + DayMS}
				for i := 0; i < size; i++ {
					w.Cells = append(w.Cells, &CharCell{ID: fmt.Sprintf("%s:%d", id, i), Kind: "fish", Entity: id, Ch: "o", X: float64(i % 2), Y: float64(i / 2), Path: []PathEvent{}})
				}
			}
			t.Run("starvation cancels breeding", func(t *testing.T) {
				for _, x := range []float64{10, 10.5} {
					for _, size := range []int{2, 4} {
						w := newWorld()
						addFish(w, "male", x, 10, size)
						addFish(w, "female", x+2, 10, 4)
						w.Fishes["male"].HungerAt = now + 500
						id := BreedingID("male", "female", now)
						pose := PairPose{Male: BreedingPose{X: x, Y: 10, Facing: 1}, Female: BreedingPose{X: x + 2, Y: 10, Facing: 1}}
						record := &BreedingRecord{ID: id, Male: "male", Female: "female", Started: now, Ends: now + HourMS, At: now, Status: "active", InitialPose: pose, Pose: pose}
						w.Breeding[id] = record
						w.Step(now + 500)
						if v2 {
							if record.Status != "cancelled" || record.Reason != "starve" || record.At != now+500 {
								t.Fatalf("size=%d x=%g: %+v", size, x, record)
							}
						} else if size == 4 {
							if record.Status != "active" {
								t.Fatalf("legacy pair unexpectedly cancelled: %+v", record)
							}
						} else if record.Reason != "parent-gone" {
							t.Fatalf("legacy death reason: %+v", record)
						}
					}
				}
			})
			t.Run("depression death story", func(t *testing.T) {
				w := newWorld()
				addFish(w, "sick", 10, 10, 2)
				w.Population.Illnesses["sick"] = &IllnessRecord{At: now - HourMS, NextLossAt: now}
				SettleIllness(w, now)
				s := w.Life.Stories["depart:sick"]
				if w.Fishes["sick"] != nil || s == nil {
					t.Fatal("illness did not kill fish and record departure")
				}
				want := ""
				if v2 {
					want = "depression"
				}
				if s.Cause != want {
					t.Fatalf("cause %q, want %q", s.Cause, want)
				}
			})
			t.Run("expired food search has fixed radius", func(t *testing.T) {
				for _, nearby := range []bool{false, true} {
					w := newWorld()
					for i := range w.Depths {
						w.Depths[i] = 90
					}
					w.Scenes["rock"] = &SceneState{ID: "rock", X: 50, Y: 0}
					w.Cells = append(w.Cells, &CharCell{ID: "rock:0", Kind: "scene", Entity: "rock"})
					if nearby {
						w.Cells = append(w.Cells, &CharCell{ID: "rock:1", Kind: "scene", Entity: "rock", X: 1, Y: 1})
					}
					food := &CharCell{ID: "expired", Kind: "food", X: 50, Y: 0, Born: now - FoodLifeMS, Path: []PathEvent{}}
					w.Cells = append(w.Cells, food)
					StepFood(&w.FeedingWorld, now, 0, nil)
					if v2 && !nearby {
						if food.Kind != "food" || food.X != 50 || food.Y != 0 {
							t.Fatalf("out-of-radius placement: %+v", food)
						}
					} else if food.Kind != "scene" {
						t.Fatalf("supported slot not found: %+v", food)
					}
				}
			})
			t.Run("UTF8 tie breaking", func(t *testing.T) {
				w := newWorld()
				addFish(w, "eye", 50, 20, 2)
				body := w.Cells
				food := []*CharCell{{ID: "a", X: 45, Y: 20}, {ID: "Z", X: 56, Y: 20}}
				dx, _, found := ChooseFoodDirection(*w.Fishes["eye"], body, FoodSight(food), true, nil, w.RulesV2)
				want := -1
				if v2 {
					want = 1
				}
				if !found || dx != want {
					t.Fatalf("food tie direction=%d want=%d", dx, want)
				}
				for _, c := range food {
					c.Kind = "food"
					c.Born = now
					c.Path = []PathEvent{}
					w.Cells = append(w.Cells, c)
				}
				w.Step(now + 500)
				if w.Fishes["eye"].Facing != float64(want) {
					t.Fatalf("world tick chose wrong food tie: %v", w.Fishes["eye"])
				}

				// U+10000 sorts before U+E000 in UTF-16, but after it in UTF-8.
				male := []*CharCell{{ID: "\U00010000", X: 0, Y: 0}, {ID: "\uE000", X: 0, Y: 1}}
				female := []*CharCell{{ID: "other", X: 0, Y: 0}}
				ids := ContactCells(FishState{X: 10, Y: 10, Facing: 1}, male, FishState{X: 11, Y: 10, Facing: 1}, female, func(float64, float64) bool { return false }, w.RulesV2)
				first := "\U00010000"
				if v2 {
					first = "\uE000"
				}
				if len(ids.Male) != 2 || ids.Male[0] != first {
					t.Fatalf("contact tie order: %q want first %q", ids.Male, first)
				}
				// Equal-timestamp story retention must use the same mode.
				w.Life.Stories = map[string]*Story{}
				for i := 0; i < StoryLimit-1; i++ {
					id := fmt.Sprintf("new-%04d", i)
					w.Life.Stories[id] = &Story{ID: id, At: now + 1}
				}
				RecordStory(w, "arrive", "a", now, Story{})
				RecordStory(w, "arrive", "Z", now, Story{})
				retained := "arrive:a"
				if v2 {
					retained = "arrive:Z"
				}
				if len(w.Life.Stories) != StoryLimit || w.Life.Stories[retained] == nil {
					t.Fatalf("story tie did not retain %s", retained)
				}

			})
		})
	}
}
