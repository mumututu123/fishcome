package sim

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func reviewFish(w *AmbientWorld, id string, x, y float64, hunger int64) *FishState {
	f := &FishState{ID: id, X: x, Y: y, Facing: 1, Created: w.Tick, LastFed: w.Tick, HungerAt: hunger}
	w.Fishes[id] = f
	for j := 0; j < 2; j++ {
		w.Cells = append(w.Cells, &CharCell{ID: fmt.Sprintf("%s:%d", id, j), Kind: "fish", Entity: id, X: float64(j), Ch: "-"})
	}
	return f
}

func TestReviewCaptureOccupancy(t *testing.T) {
	s := LegendSchedule(map[string]int64{"test": 0}, "test", 321)
	now := s.Started + 30000
	w := NewAmbientWorld("test", now-500, true)
	w.Roots[w.ID] = 0
	for i := 0; i < 200; i++ {
		reviewFish(w, fmt.Sprintf("fish-%03d", i), float64(i*5), 10, now+DayMS)
	}
	f := reviewFish(w, "held", 400, 30, now+DayMS)
	w.Population.HuntAt = now
	w.Population.Predators["0"] = &PredatorState{ID: "0", X: 100, Y: 30, Facing: 1, Created: now - 500}
	w.Legends = NewLegends(now - 3000)
	w.Legends.Events[s.ID] = &LegendEvent{Seed: s.Seed, Slot: s.Slot, At: s.Started, Arms: map[int]*LegendArm{0: {Fish: f.ID, At: s.Started + 21000, Pose: BreedingPose{100, 30, 1}, Cells: []string{"held:0", "held:1"}}}}
	w.Step(now)
	if f.X != 100 || f.Y != 30 || w.Population.Predators["0"] != nil {
		t.Fatalf("population saw stale capture occupancy: fish=(%v,%v), predator=%+v", f.X, f.Y, w.Population.Predators["0"])
	}
}

func TestReviewFutureBondCap(t *testing.T) {
	w := NewAmbientWorld("test", 0, true)
	w.Life = NewLife(3000)
	const future = "zz-a|zz-b"
	w.Life.Bonds[future] = &Bond{A: "zz-a", B: "zz-b", At: 3000, LastNear: 3000}
	w.Life.BondOrder = []string{future}
	for i := 0; i < 100; i++ {
		id := fmt.Sprintf("fish-%03d", i)
		w.Fishes[id] = &FishState{ID: id, X: 100 + float64(i%10), Y: 20 + float64(i/10), Facing: 1}
		w.Cells = append(w.Cells, &CharCell{ID: id + ":0", Kind: "fish", Entity: id})
	}
	c := NewLifeContext(w, 2000)
	UpdateLife(w, 2000, c)
	if w.Life.Bonds[future] == nil || len(w.Life.Bonds) != BondLimit {
		t.Fatal("rollback fixture did not retain future bond")
	}
	UpdateLife(w, 3000, c)
	if len(w.Life.Bonds) != BondLimit || len(w.Life.BondOrder) != len(w.Life.Bonds) || w.Life.Bonds[future] != nil {
		t.Fatalf("future bond cap/order: %d bonds, %d keys, future=%v", len(w.Life.Bonds), len(w.Life.BondOrder), w.Life.Bonds[future])
	}
}

func TestReviewFinishedLegendCost(t *testing.T) {
	w := NewAmbientWorld("test", 322*LegendPeriod+300000, false)
	w.Roots[w.ID] = 0
	w.Legends = NewLegends(w.Tick)
	s := LegendSchedule(w.Roots, w.ID, 321)
	g := LegendSchedule(w.Roots, w.ID, 55)
	e := &LegendEvent{Seed: s.Seed, Slot: s.Slot, At: s.Started, Arms: map[int]*LegendArm{}, Drops: []LegendDrop{}}
	w.Legends.Events[s.ID] = e
	w.Legends.Events[g.ID] = &LegendEvent{Seed: g.Seed, Slot: g.Slot, At: g.Started, Arms: map[int]*LegendArm{}, Drops: []LegendDrop{}}
	for i := 0; i < 8; i++ {
		id := fmt.Sprintf("held-%d", i)
		w.Ops[id] = &InitialOp{ID: id, Kind: "fish"}
		ids := []string{id + ":0", id + ":1"}
		for _, cid := range ids {
			w.Cells = append(w.Cells, &CharCell{ID: cid, Kind: "fish", Entity: id})
		}
		e.Arms[i] = &LegendArm{Fish: id, At: s.Started + 21000, Pose: BreedingPose{Facing: 1}, Cells: ids}
	}
	atomic := &CharCell{ID: "atomic", Kind: "fish", Entity: "atomic-fish"}
	w.Ops[atomic.Entity] = &InitialOp{ID: atomic.Entity, Kind: "fish"}
	w.Cells = append(w.Cells, atomic)
	attack := AtomicPhase(30).Attack
	w.Legends.Burns[atomic.ID] = &LegendBurn{Seed: g.Seed, Slot: g.Slot, At: g.Started + 30000, Reason: "atomic", Fish: atomic.Entity, Attack: &attack}
	const affected = 17
	if !ValidLegends(w.Legends, w, w.Tick) {
		t.Fatal("invalid historical checkpoint fixture")
	}
	archives, ticks := 200000, 100
	if testing.Short() {
		archives, ticks = 5000, 5
	}
	for i := 0; i < archives; i++ {
		w.Cells = append(w.Cells, &CharCell{ID: fmt.Sprintf("archive-%d", i), Kind: "burn"})
	}
	w.Step(w.Tick)
	w.Step(w.Tick + 500) // warm the retained cache after initial settlement
	start := time.Now()
	for i := 0; i < ticks; i++ {
		w.Step(w.Tick + 500)
	}
	avg := time.Since(start) / time.Duration(ticks)
	for _, c := range w.Cells[:affected] {
		if c.Kind != "burn" || len(c.Path) != 1 || c.Path[0].Reason != "legendBurn" {
			t.Fatalf("incorrect historical settlement: %+v", c)
		}
	}
	if len(w.Legends.Deaths) != 8 || len(w.Legends.Burns) != affected || !ValidLegends(w.Legends, w, w.Tick) {
		t.Fatal("historical records changed")
	}
	// A checkpoint can reintroduce a cell that has an existing burn proof.
	// The retained index must still enforce that proof rather than skipping
	// all historical records indiscriminately.
	atomic.Kind, atomic.Entity, atomic.Path = "fish", "atomic-fish", nil
	w.Step(w.Tick + 500)
	if atomic.Kind != "burn" || len(atomic.Path) != 1 || atomic.Path[0].T != g.Started+30000 {
		t.Fatalf("historical burn was not reapplied: %+v", atomic)
	}
	t.Logf("finished legends: %v/step", avg)
	if !raceEnabled && !testing.Short() && avg >= 2*time.Millisecond {
		t.Fatalf("finished legends scanned the archive: %v/step", avg)
	}
}

func TestReviewMassStarvation(t *testing.T) {
	n, archives := 1500, 20000
	if testing.Short() {
		n, archives = 600, 2000
	}
	w := NewAmbientWorld("test", 100000, false)
	now := w.Tick + 500
	for i := 0; i < n; i++ {
		reviewFish(w, fmt.Sprintf("fish-%04d", i), float64(i%200*5), float64(i/200*3+10), now)
	}
	for i := 0; i < archives; i++ {
		w.Cells = append(w.Cells, &CharCell{ID: fmt.Sprintf("archive-%d", i), Kind: "burn"})
	}
	w.Step(w.Tick)
	start := time.Now()
	w.Step(now)
	elapsed := time.Since(start)
	if len(w.Fishes) != 0 || len(w.Life.Stories) != StoryLimit || w.workspaceValid() {
		t.Fatalf("incorrect starvation: fish=%d stories=%d cache=%v", len(w.Fishes), len(w.Life.Stories), w.workspaceValid())
	}
	for i := 0; i < 2*n; i += 2 {
		a, b := w.Cells[i], w.Cells[i+1]
		id := fmt.Sprintf("fish-%04d", i/2)
		prefix := HashString(id + ":" + stamp(now) + ":")
		want := a.ID
		if HashStringSeed(b.ID, prefix) < HashStringSeed(a.ID, prefix) {
			want = b.ID
		}
		if a.Kind == "food" {
			a, b = b, a
		}
		if a.ID != want || a.Kind != "burn" || b.Kind != "food" || len(a.Path) != 1 || a.Path[0].Reason != "starve" || a.Path[0].T != now || len(b.Path) != 1 || b.Path[0].Reason != "shed" || b.Path[0].T != now {
			t.Fatalf("wrong starved body: %+v %+v", a, b)
		}
	}
	t.Logf("%d simultaneous losses: %v", n, elapsed)
	if !raceEnabled && !testing.Short() && elapsed >= 15*time.Millisecond {
		t.Fatalf("mass starvation took %v", elapsed)
	}
}

func TestReviewDuplicateCapture(t *testing.T) {
	w := NewAmbientWorld("test", 0, true)
	s := LegendSchedule(w.Roots, w.ID, 321)
	now := s.Started + 21000
	w.Legends = NewLegends(now - 1)
	e := &LegendEvent{Seed: s.Seed, Slot: s.Slot, At: s.Started, Arms: map[int]*LegendArm{7: {Fish: "held", At: now + 1000}}}
	w.Legends.Events[s.ID] = e
	w.Legends.Through[w.ID] = s.Slot
	for _, c := range LegendGeometry(w, e, now, w.scenery(true)) {
		if c.Role == "arm" && c.Arm != 7 {
			f := reviewFish(w, "held", c.X, c.Y, now+DayMS)
			e.Arms[7].Pose = BreedingPose{f.X, f.Y, f.Facing}
			e.Arms[7].Cells = []string{"held:0", "held:1"}
			break
		}
	}
	if w.Fishes["held"] == nil {
		t.Fatal("no free arm geometry")
	}
	ProcessLegends(w, now)
	if len(e.Arms) != 1 {
		t.Fatalf("fish captured by %d arms", len(e.Arms))
	}
}

func TestReviewRequiredJSONFields(t *testing.T) {
	w := NewAmbientWorld("test", 0, true)
	for _, id := range []string{"a", "b"} {
		w.Ops[id] = &InitialOp{ID: id, Kind: "fish"}
	}
	w.Ops["home"] = &InitialOp{ID: "home", Kind: "scene"}
	l := NewLife(1)
	l.Bonds["a|b"] = &Bond{A: "a", B: "b", At: 1, LastNear: 1}
	l.Haunts["a"] = &Haunt{Scene: "home", At: 1}
	raw, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"", `"run":0`, `"away":false`, `"visited":false`, `"found":false`} {
		t.Run(field, func(t *testing.T) {
			data := string(raw)
			if field != "" {
				data = strings.Replace(data, ","+field, "", 1)
			}
			var decoded LifeState
			if err := json.Unmarshal([]byte(data), &decoded); err != nil {
				t.Fatal(err)
			}
			if ValidateLife(&decoded, w, 1) != (field == "") {
				t.Fatalf("unexpected validation for %q: %s", field, data)
			}
		})
	}
	s := LegendSchedule(w.Roots, w.ID, 321)
	legends := NewLegends(s.Started)
	legends.Events[s.ID] = &LegendEvent{Seed: s.Seed, Slot: s.Slot, At: s.Started, Arms: map[int]*LegendArm{}, Drops: []LegendDrop{}}
	raw, err = json.Marshal(legends)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"", `,"minute":0`} {
		var decoded LegendsState
		data := strings.Replace(string(raw), field, "", 1)
		if err := json.Unmarshal([]byte(data), &decoded); err != nil {
			t.Fatal(err)
		}
		if ValidLegends(&decoded, w, s.Started) != (field == "") {
			t.Errorf("unexpected legend validation for %q: %s", field, data)
		}
	}
}
