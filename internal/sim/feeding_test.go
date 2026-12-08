package sim

import (
	"encoding/json"
	"math"
	"reflect"
	"slices"
	"testing"
	"time"
)

func TestStatusCooldown(t *testing.T) {
	f := FishState{Created: 100, LastFed: 100}
	if s := FeedingStatus(f, 100, nil); !s.CanEat || s.HasLastMeal || s.HasNextMeal {
		t.Fatalf("creation is not a meal: %+v", s)
	}
	f.LastFed = 200
	f.LastMealAt, f.HasLastMealAt = 300, true
	recorded := int64(400)
	if s := FeedingStatus(f, recorded+MealIntervalMS-1, &recorded); s.CanEat || !s.HasLastMeal || !s.HasNextMeal || s.LastMealAt != recorded || s.NextMealAt != recorded+MealIntervalMS {
		t.Fatalf("cooldown: %+v", s)
	}
	if !FeedingStatus(f, recorded+MealIntervalMS, &recorded).CanEat {
		t.Fatal("exactly 60 minutes must permit a meal")
	}
	var epoch FishState
	if err := json.Unmarshal([]byte(`{"created":0,"lastFed":0,"lastMealAt":0}`), &epoch); err != nil {
		t.Fatal(err)
	}
	if at, ok := LastMealAt(epoch, nil); at != 0 || !ok {
		t.Fatal("explicit zero meal", at, ok)
	}
	raw, err := json.Marshal(epoch)
	if err != nil {
		t.Fatal(err)
	}
	var roundTrip FishState
	if err = json.Unmarshal(raw, &roundTrip); err != nil || !roundTrip.HasLastMealAt {
		t.Fatal("lost explicit zero meal", err, string(raw))
	}
}

func TestStatusTravelAndProfile(t *testing.T) {
	midnight := time.Date(2026, 12, 8, 16, 0, 0, 0, time.UTC).UnixMilli()
	travel := map[string]*TravelRecord{}
	RecordMovement(travel, "fish", 4, midnight-1000)
	if len(travel) != 0 {
		t.Fatal("stationary fish must not start travel")
	}
	for _, trail := range []int{1, 5, 8, 4} {
		RecordMovement(travel, "fish", trail, midnight-1)
	}
	RecordMovement(travel, "fish", 0, midnight)
	rec := travel["fish"]
	if rec.Since != midnight-1 || rec.Days["2026-12-08"] != 2+math.Sqrt2 || rec.Days["2026-12-09"] != math.Sqrt2 {
		t.Fatalf("travel: %+v", rec)
	}
	if ShanghaiDay(midnight-1) != "2026-12-08" || ShanghaiDay(midnight) != "2026-12-09" {
		t.Fatal("wrong Beijing midnight")
	}
	merged, err := MergeTravel(rec, &TravelRecord{Since: 1, Days: map[string]float64{"2026-12-08": 1, "2026-12-09": 5}})
	if err != nil || merged.Since != 1 || merged.Days["2026-12-08"] != 2+math.Sqrt2 || merged.Days["2026-12-09"] != 5 {
		t.Fatalf("merge: %+v %v", merged, err)
	}
	merged.Days["2026-12-08"] = 0
	if rec.Days["2026-12-08"] == 0 {
		t.Fatal("merge aliases input")
	}
	for _, day := range []string{"1900-02-29", "2026-04-31", "2026-2-01", "2026-01-00"} {
		if ValidTravel(TravelRecord{Days: map[string]float64{day: 1}}) {
			t.Fatalf("accepted invalid day %s", day)
		}
	}
	if !ValidTravel(TravelRecord{Days: map[string]float64{"2000-02-29": 0}}) || ValidTravel(TravelRecord{Days: map[string]float64{"2000-02-29": math.Inf(1)}}) {
		t.Fatal("invalid leap day or distance handling")
	}
	if _, err := MergeTravel(nil, &TravelRecord{Since: -1, Days: map[string]float64{}}); err == nil {
		t.Fatal("invalid right travel accepted")
	}
	s := ComputeFishStatus(FishState{Created: midnight - 2*DayMS, LastFed: midnight - DayMS}, rec, []int64{midnight - DayMS, midnight - 10, midnight + 1}, midnight)
	if !s.Hungry || s.HoursSinceFed != 24 || s.Meals24 != 1 || s.NeverFed || s.CanEat || s.Movement != math.Sqrt2 || !s.PartialMovement || s.TrackedSince != rec.Since {
		t.Fatalf("status: %+v", s)
	}
	if DefaultFishName("鱼🐟", 2, 3) != "鱼🐟的" || DefaultFishName("鱼", 2, -1) != "" {
		t.Fatal("name must count Unicode code points")
	}
	good, whitespace, long := "🐟鱼", " 鱼", "🐟鱼名"
	if FishNameError(nil, 2) != "" || FishNameError(&good, 2) != "" || FishNameError(&whitespace, 2) != "请输入不含换行的鱼名" || FishNameError(&long, 2) != "鱼名最多 2 字，不能超过鱼身鱼元数" {
		t.Fatal("name validation differs from JS")
	}
}

func TestFeedingSightAndContacts(t *testing.T) {
	if SightRadius(59) != 20 || SightRadius(60) != 10 {
		t.Fatal("shallow boundary is 60 in CONFIG")
	}
	for _, ch := range []string{"0", "O", "o", "。", ".", "口"} {
		if !IsEyeGlyph(ch) {
			t.Fatal("unrecognized eye:", ch)
		}
	}
	f := FishState{ID: "f", X: 999, Y: 59, Facing: 1}
	body := []*CharCell{{Ch: "o", X: 1}, {Ch: "-"}}
	if x, y := CellPosition(f, *body[0]); x != 1000 || y != 59 {
		t.Fatal("JS cellPosition is unwrapped", x, y)
	}
	near := &CharCell{ID: "near", X: 996, Y: 59}
	remedy := &CharCell{ID: "remedy", Ch: "乐", X: 19, Y: 59}
	sight := FoodSight([]*CharCell{near, remedy})
	if dx, dy, ok := ChooseFoodDirection(f, body, sight, true, nil); dx != -1 || dy != 0 || !ok {
		t.Fatal("normal fish selects nearest", dx, dy, ok)
	}
	if dx, dy, ok := ChooseFoodDirection(f, body, sight, true, func(string) bool { return true }); dx != 1 || dy != 0 || !ok {
		t.Fatal("remedy takes priority", dx, dy, ok)
	}
	f.Y = 60
	if _, _, ok := ChooseFoodDirection(f, body, FoodSight([]*CharCell{remedy}), true, nil); ok {
		t.Fatal("deep fish saw food 19 cells away")
	}
	if _, _, ok := ChooseFoodDirection(f, body, sight, false, nil); ok {
		t.Fatal("cooldown fish sought food")
	}
	f = FishState{ID: "f", X: 999, Y: 10, Facing: 1}
	if !Touching(f, []*CharCell{{}}, 0, 11, nil) || Touching(f, []*CharCell{{}}, 0, 11, func(x, y float64) bool { return WrapXFloat(x) == 999 && y == 11 }) {
		t.Fatal("wrapped diagonal contact or corner block")
	}
	if got := FoodContacts(fixtureWorld(f, []*CharCell{{ID: "a"}, {ID: "b", X: 1}}), &CharCell{X: 0, Y: 10}, 0, nil); len(got) != 0 {
		t.Fatal("fish overlapping food cannot eat", got)
	}
	f.X, f.Y = 0.9999999999999999, 10
	if got := FoodContacts(fixtureWorld(f, []*CharCell{{ID: "a"}, {ID: "b", Y: 1}}), &CharCell{X: 2, Y: 10}, 0, nil); len(got) != 0 {
		t.Fatal("legacy fractional occupancy must not alias the integer grid", got)
	}
}

func TestFeedingCheckpointOptionalFields(t *testing.T) {
	var zero CharCell
	if err := json.Unmarshal([]byte(`{"id":"zero","kind":"seaweed","born":0,"fall":0,"created":20,"path":[]}`), &zero); err != nil {
		t.Fatal(err)
	}
	if compareFood(&zero, &CharCell{ID: "food", Kind: "food", Born: 10}) >= 0 {
		t.Fatal("explicit born zero must not fall back to created")
	}
	raw, err := json.Marshal(zero)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil || fields["born"] != float64(0) || fields["fall"] != float64(0) {
		t.Fatal("checkpoint loses explicit zero food fields:", string(raw), err)
	}
}

func fixtureWorld(f FishState, body []*CharCell) *FeedingWorld {
	w := &FeedingWorld{Depths: flatDepths(), Fishes: map[string]*FishState{f.ID: &f}, Scenes: map[string]*SceneState{}, Participants: map[string]string{}}
	for _, c := range body {
		c.Kind, c.Entity = "fish", f.ID
		w.Cells = append(w.Cells, c)
	}
	return w
}

func TestFeedingFallExpireAndEat(t *testing.T) {
	now := int64(1000000)
	f := FishState{ID: "f", X: 10, Y: 20, Facing: -1, Created: 1, LastFed: 1}
	w := fixtureWorld(f, []*CharCell{{ID: "a"}, {ID: "b", X: 1}})
	meal := &CharCell{ID: "meal", Kind: "food", X: 11, Y: 20, Born: now - 1, Fall: .9}
	second := &CharCell{ID: "second", Kind: "food", X: 10, Y: 19, Born: now}
	falling := &CharCell{ID: "falling", Kind: "food", X: 30, Y: 5, Born: now, Fall: .9}
	expired := &CharCell{ID: "expired", Kind: "food", X: 40, Y: float64(w.Depths[40]) - 1, Born: now - FoodLifeMS}
	w.Cells = append(w.Cells, meal, second, falling, expired)
	edible := StepFood(w, now, .5, nil)
	if meal.Fall != 0 || meal.Y != 20 || falling.Y != 6 || math.Abs(falling.Fall-(.9+.5*WorldDepth/300-1)) > 1e-15 {
		t.Fatalf("fall/contact: %+v %+v", meal, falling)
	}
	if expired.Kind != "scene" || expired.Entity != "deposit:expired:0" || expired.Path[0].Reason != "expire" || expired.Path[0].T != now || w.Scenes[expired.Entity] == nil {
		t.Fatalf("floor settlement: %+v", expired)
	}
	ResolveEating(w, edible, now, nil)
	if meal.Kind != "fish" || meal.Entity != "f" || meal.X != -1 || meal.Y != 0 || meal.Path[0].Rank != 2 || second.Kind != "food" || w.Fishes["f"].LastMealAt != now || w.Fishes["f"].HungerAt != now+DayMS {
		t.Fatalf("eat/cooldown: %+v %+v %+v", meal, second, w.Fishes["f"])
	}
}

func TestStarvationContourAndFragments(t *testing.T) {
	if kept := SurvivingFragment(nil, nil, "empty"); kept == nil || len(kept) != 0 {
		t.Fatal("empty body has no surviving fragment")
	}
	var ring []*CharCell
	for y := 0; y < 5; y++ {
		for x := 0; x < 5; x++ {
			if x != 2 || y != 2 {
				ring = append(ring, &CharCell{X: float64(x), Y: float64(y)})
			}
		}
	}
	if got := len(LossContour(ring)); got != 16 {
		t.Fatalf("closed cavity is not exterior: %d", got)
	}
	// Step A preserves the actual eight-neighbor JS components, including seam.
	if got := len(Components([]*CharCell{{X: 999}, {X: 0, Y: 1}})); got != 1 {
		t.Fatalf("diagonal seam connectivity: %d", got)
	}
	f := FishState{ID: "f", X: 999, Y: 20, Facing: 1}
	body := []*CharCell{{ID: "a"}, {ID: "b", X: 1}, {ID: "bridge", X: 2}, {ID: "c", X: 3}, {ID: "d", X: 4}, {ID: "e", X: 5}}
	w := fixtureWorld(f, body)
	Starve(w, f.ID, DayMS, "bridge", false)
	if body[2].Kind != "burn" || body[0].Kind != "food" || body[1].Kind != "food" || body[1].X != 0 || body[3].Kind != "fish" || w.Fishes["f"].HungerAt != 2*DayMS {
		t.Fatalf("bridge loss: %+v", body)
	}
	Starve(w, f.ID, 2*DayMS, "c", false)
	Starve(w, f.ID, 3*DayMS, "d", false)
	if w.Fishes["f"] != nil || body[5].Kind != "food" || body[5].Born != 3*DayMS {
		t.Fatal("two-cell death should shed last cell")
	}
}

type feedingSnapshot struct {
	FeedingWorld
	Travel map[string]*TravelRecord
}

type feedingFixture struct {
	Name    string
	Terrain Terrain
	Start   int64
	Initial feedingSnapshot
	Frames  []struct {
		Now       int64
		Selected  string
		StarveID  string
		Illness   bool
		RemedyIDs []string
		Expected  feedingSnapshot
	}
}

// Run the existing swimming kernel between the two feeding phases, exactly
// as World.step does. Compare every represented cell (including its path),
// scene, fish and travel record, not only the chosen target.
func TestFeedingShadowReplay(t *testing.T) {
	var fixtures []feedingFixture
	readShadowGolden(t, "feeding", &fixtures)
	if len(fixtures) != 7 {
		t.Fatalf("expected all seven feeding scenarios, got %d", len(fixtures))
	}
	totalFrames := 0
	for _, fixture := range fixtures {
		totalFrames += len(fixture.Frames)
		t.Run(fixture.Name, func(t *testing.T) {
			state := fixture.Initial
			state.Depths = fixture.Terrain.Depths
			previous := fixture.Start
			for i, frame := range fixture.Frames {
				if frame.StarveID != "" {
					Starve(&state.FeedingWorld, frame.StarveID, frame.Now, frame.Selected, frame.Illness)
				} else {
					replayFeedingStep(&state, previous, frame.Now, frame.RemedyIDs)
				}
				previous = frame.Now
				frame.Expected.Depths = state.Depths
				if !reflect.DeepEqual(state, frame.Expected) {
					got, _ := json.Marshal(state)
					want, _ := json.Marshal(frame.Expected)
					t.Fatalf("frame %d at %d differs\ngot %s\nwant %s", i, frame.Now, got, want)
				}
			}
			t.Logf("%d frames, zero fish/cell/path/scene/travel differences", len(fixture.Frames))
		})
	}
	if totalFrames != 16 {
		t.Fatalf("expected 16 replay frames, got %d", totalFrames)
	}
}

func replayFeedingStep(s *feedingSnapshot, prev, now int64, remedyIDs []string) {
	w := &s.FeedingWorld
	for id, f := range w.Fishes {
		if s.Travel[id] == nil {
			s.Travel[id] = &TravelRecord{Since: max(f.Created, now), Days: map[string]float64{}}
		}
		if at, ok := LastMealAt(*f, nil); ok {
			f.LastMealAt, f.HasLastMealAt = at, true
		}
	}
	dt := min(1, max(0, float64(now-prev)/1000))
	edible := StepFood(w, now, dt, nil)
	waiting := map[string]bool{}
	for _, food := range edible {
		for _, id := range FoodContacts(w, food, now, nil) {
			waiting[id] = true
		}
	}
	g := NewGrid(w.Depths)
	pool := HullPool{}
	swimmers := NewSwimmerTable(len(w.Fishes))
	groups := feedingGroups(w.Cells)
	ids := make([]string, 0, len(w.Fishes))
	for id := range groups {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, compareFeedingID)
	slots := map[string]uint16{}
	for _, id := range ids {
		f := w.Fishes[id]
		var coords []CellOffset
		for _, c := range groups[id] {
			coords = append(coords, CellOffset{int16(c.X), int16(c.Y)})
		}
		slots[id] = swimmers.Add(g, id, Pose{f.X, f.Y, f.Facing, f.CX, f.CY}, pool.Intern(coords), f.Created, f.LastFed)
	}
	for _, c := range w.Cells {
		switch c.Kind {
		case "scene":
			scene := w.Scenes[c.Entity]
			g.SetScenery(scene.X+c.X, scene.Y+c.Y, true)
		case "food":
			g.SetFood(c.X, c.Y)
		case "seaweed":
			g.SetSeaweed(c.X, c.Y, true)
			g.SetFood(c.X, c.Y)
		}
	}
	sight := FoodSight(edible)
	for _, id := range ids {
		f, slot := w.Fishes[id], slots[id]
		if !waiting[id] {
			dx, dy, ok := ChooseFoodDirection(*f, groups[id], sight, FeedingStatus(*f, now, nil).CanEat, func(id string) bool { return slices.Contains(remedyIDs, id) })
			if !ok {
				dx, dy = WanderDirection(HashString(id+":"), now-f.Created)
			}
			trail := AdvanceSwimming(g, swimmers, slot, dx, dy, false, 0, dt, nil)
			p := swimmers.Pose(slot)
			f.X, f.Y, f.Facing, f.CX, f.CY = p.X, p.Y, p.Facing, p.CX, p.CY
			RecordMovement(s.Travel, id, int(trail), now)
		}
		f.PosAt = now
	}
	ResolveEating(w, edible, now, nil)
	for _, id := range ids {
		if f := w.Fishes[id]; f != nil && now >= f.HungerAt {
			Starve(w, id, f.HungerAt, "", false)
		}
	}
}
