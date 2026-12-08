package sim

import (
	"math"
	"reflect"
	"testing"
)

func TestBreedingIDAndOwnerChoice(t *testing.T) {
	id := BreedingID("fish-m", "fish-f", 1700000000000)
	if id == "" || id[:6] != "breed:" {
		t.Fatalf("unexpected breeding id: %q", id)
	}
	rec := &BreedingRecord{ID: id, Male: "fish-m", Female: "fish-f"}
	if got := ChooseOwner(rec, 3, 2, 2, 5); got != "fish-m" {
		t.Fatalf("more donated cells should win: got %q", got)
	}
	if got := ChooseOwner(rec, 2, 2, 3, 5); got != "fish-f" {
		t.Fatalf("more remaining cells should win tie: got %q", got)
	}
	tie := ChooseOwner(rec, 2, 2, 3, 3)
	if tie != "fish-m" && tie != "fish-f" {
		t.Fatalf("deterministic hash tie should pick one parent: got %q", tie)
	}
}

func TestBreedingContactGestationSplitAndEyeGuarantee(t *testing.T) {
	w := &BreedingWorld{
		FeedingWorld: FeedingWorld{
			Depths: flatDepths(),
			Fishes: map[string]*FishState{
				"m1": {ID: "m1", Actor: "a1", Nick: "小蓝", Gender: "male", X: 10, Y: 10, Facing: 1, Created: 1000, LastFed: 1000, HungerAt: 1000 + DayMS, PosAt: 1000},
				"f1": {ID: "f1", Actor: "a2", Nick: "小红", Gender: "female", X: 13, Y: 10, Facing: 1, Created: 1000, LastFed: 1000, HungerAt: 1000 + DayMS, PosAt: 1000},
			},
			Cells: []*CharCell{
				// Male 3-cell body (left 2 cells remain, rightmost cell x=2 touches female x=0)
				{ID: "m1:0", Payer: "a1", Ch: "o", Color: "#8be7df", Kind: "fish", Entity: "m1", X: 0, Y: 0, Created: 1000},
				{ID: "m1:1", Payer: "a1", Ch: "=", Color: "#8be7df", Kind: "fish", Entity: "m1", X: 1, Y: 0, Created: 1000},
				{ID: "m1:2", Payer: "a1", Ch: ">", Color: "#8be7df", Kind: "fish", Entity: "m1", X: 2, Y: 0, Created: 1000},
				// Female 3-cell body (leftmost cell x=0 touches male x=2, right 2 cells remain)
				{ID: "f1:0", Payer: "a2", Ch: "<", Color: "#ef9fa8", Kind: "fish", Entity: "f1", X: 0, Y: 0, Created: 1000},
				{ID: "f1:1", Payer: "a2", Ch: "=", Color: "#ef9fa8", Kind: "fish", Entity: "f1", X: 1, Y: 0, Created: 1000},
				{ID: "f1:2", Payer: "a2", Ch: "o", Color: "#ef9fa8", Kind: "fish", Entity: "f1", X: 2, Y: 0, Created: 1000},
			},
			Scenes:       map[string]*SceneState{},
			Participants: map[string]string{"a1": "小蓝", "a2": "小红"},
		},
		Origins: map[string]FishOriginInfo{
			"m1": {ID: "m1", Actor: "a1", Nick: "小蓝", Gender: "male", Created: 1000, Size: 3},
			"f1": {ID: "f1", Actor: "a2", Nick: "小红", Gender: "female", Created: 1000, Size: 3},
		},
		Breeding: map[string]*BreedingRecord{},
		Contacts: map[string]*ContactState{},
		Travel:   map[string]*TravelRecord{},
	}

	// Touch continuously for 5s (steps of 500ms from 2000 to 7000).
	for now := int64(2000); now <= 7000; now += WorldStepMS {
		UpdateContacts(w, now, nil, nil)
	}
	if len(w.Breeding) != 1 {
		t.Fatalf("expected 1 active breeding record after 5s contact, got %d", len(w.Breeding))
	}
	var rec *BreedingRecord
	for _, r := range w.Breeding {
		rec = r
	}
	if rec.Status != "active" || rec.Started != 7000 || rec.Ends != 7000+BreedingTimeMS {
		t.Fatalf("unexpected active breeding record: %+v", rec)
	}
	if !ValidBreedingRecord(rec, w) {
		t.Fatal("active breeding record failed validation")
	}

	// Advance past gestation end (1h).
	birthAt := rec.Ends
	FinishBreeding(w, birthAt)
	if rec.Status != "born" || rec.Baby == nil {
		t.Fatalf("expected born status with baby, got %+v", rec)
	}
	if !ValidBreedingRecord(rec, w) {
		t.Fatal("born breeding record failed validation")
	}
	baby := w.Fishes[rec.Baby.ID]
	if baby == nil {
		t.Fatalf("baby fish %s not created", rec.Baby.ID)
	}
	// Neither donated cell ('>' and '<') was an eye; eye guarantee must convert one to an EyeGlyph.
	hasEye := false
	for _, c := range w.Cells {
		if c.Kind == "fish" && c.Entity == baby.ID && IsEyeGlyph(c.Ch) {
			hasEye = true
		}
	}
	if !hasEye {
		t.Fatal("baby born without eye cell despite eye guarantee")
	}
	// Inherited glyph check on both donated cells.
	for _, bc := range rec.Baby.Cells {
		var cell *CharCell
		for _, c := range w.Cells {
			if c.ID == bc.ID {
				cell = c
				break
			}
		}
		if g, ok := InheritedGlyph(cell, bc.Before, w.Breeding); !ok || g != bc.After {
			t.Fatalf("InheritedGlyph(%s) = (%q, %v), want (%q, true)", bc.ID, g, ok, bc.After)
		}
	}
	// FamilyTree includes baby and both parents across 2 generations.
	cat := FishCatalog(w)
	tree := FamilyTree(cat, baby.ID)
	if tree.Generations != 2 || len(tree.Nodes) != 3 || tree.Error != "" {
		t.Fatalf("unexpected family tree: %+v", tree)
	}
}

func TestBreedingShadowReplay(t *testing.T) {
	var fixtures []struct {
		Name    string `json:"name"`
		Depths  []int  `json:"depths"`
		Initial struct {
			Fishes        map[string]*FishState      `json:"fishes"`
			Cells         []*CharCell                `json:"cells"`
			Scenes        map[string]*SceneState     `json:"scenes"`
			Participants  map[string]string          `json:"participants"`
			Origins       map[string]FishOriginInfo  `json:"origins"`
			Breeding      map[string]*BreedingRecord `json:"breeding"`
			BreedingOrder []string                   `json:"breedingOrder"`
			Contacts      map[string]*ContactState   `json:"contacts"`
			Travel        map[string]*TravelRecord   `json:"travel"`
			Tick          int64                      `json:"tick"`
		} `json:"initial"`
		Steps []struct {
			Now      int64                      `json:"now"`
			Fishes   map[string]*FishState      `json:"fishes"`
			Cells    []*CharCell                `json:"cells"`
			Breeding map[string]*BreedingRecord `json:"breeding"`
			Contacts map[string]*ContactState   `json:"contacts"`
			Travel   map[string]*TravelRecord   `json:"travel"`
		} `json:"steps"`
	}
	readShadowGolden(t, "breeding", &fixtures)
	if len(fixtures) == 0 {
		t.Fatal("no breeding shadow fixtures exported")
	}
	for _, fx := range fixtures {
		t.Run(fx.Name, func(t *testing.T) {
			var depths [WorldWidth]uint8
			for i, d := range fx.Depths {
				depths[i] = uint8(d)
			}
			w := &BreedingWorld{
				FeedingWorld: FeedingWorld{
					Depths:       depths,
					Fishes:       fx.Initial.Fishes,
					Cells:        fx.Initial.Cells,
					Scenes:       fx.Initial.Scenes,
					Participants: fx.Initial.Participants,
				},
				Origins:       fx.Initial.Origins,
				Breeding:      fx.Initial.Breeding,
				BreedingOrder: fx.Initial.BreedingOrder,
				Contacts:      fx.Initial.Contacts,
				Travel:        fx.Initial.Travel,
			}
			if w.Breeding == nil {
				w.Breeding = map[string]*BreedingRecord{}
			}
			if w.Contacts == nil {
				w.Contacts = map[string]*ContactState{}
			}
			if w.Travel == nil {
				w.Travel = map[string]*TravelRecord{}
			}
			lastTick := fx.Initial.Tick
			for stepIdx, st := range fx.Steps {
				StepBreedingAndSwim(w, lastTick, st.Now)
				lastTick = st.Now
				if len(w.Fishes) != len(st.Fishes) {
					t.Fatalf("step %d fish count got %d want %d", stepIdx, len(w.Fishes), len(st.Fishes))
				}
				for id, want := range st.Fishes {
					got := w.Fishes[id]
					if got == nil {
						t.Fatalf("step %d missing fish %s", stepIdx, id)
					}
					if got.X != want.X || got.Y != want.Y || got.Facing != want.Facing ||
						math.Abs(got.CX-want.CX) > 1e-12 || math.Abs(got.CY-want.CY) > 1e-12 ||
						got.Name != want.Name || got.Gender != want.Gender || got.Actor != want.Actor ||
						got.Birth != want.Birth || !reflect.DeepEqual(got.Parents, want.Parents) ||
						got.LastFed != want.LastFed || got.HasLastMealAt != want.HasLastMealAt ||
						got.LastMealAt != want.LastMealAt || got.HungerAt != want.HungerAt {
						t.Fatalf("step %d fish %s mismatch:\ngot  %+v\nwant %+v", stepIdx, id, got, want)
					}
				}
				if len(w.Cells) != len(st.Cells) {
					t.Fatalf("step %d cell count got %d want %d", stepIdx, len(w.Cells), len(st.Cells))
				}
				for i, want := range st.Cells {
					got := w.Cells[i]
					if got.ID != want.ID || got.Kind != want.Kind || got.Entity != want.Entity ||
						got.Ch != want.Ch || got.X != want.X || got.Y != want.Y ||
						len(got.Path) != len(want.Path) {
						t.Fatalf("step %d cell %s mismatch:\ngot  %+v\nwant %+v", stepIdx, want.ID, got, want)
					}
					for j, wp := range want.Path {
						gp := got.Path[j]
						if gp.ID != wp.ID || gp.T != wp.T || gp.Reason != wp.Reason || gp.Target != wp.Target ||
							gp.Birth != wp.Birth || gp.From != wp.From || gp.Before != wp.Before || gp.After != wp.After ||
							!reflect.DeepEqual(gp.X, wp.X) || !reflect.DeepEqual(gp.Y, wp.Y) {
							t.Fatalf("step %d cell %s path[%d] mismatch:\ngot  %+v\nwant %+v", stepIdx, want.ID, j, gp, wp)
						}
					}
				}
				if len(w.Breeding) != len(st.Breeding) {
					t.Fatalf("step %d breeding count got %d want %d", stepIdx, len(w.Breeding), len(st.Breeding))
				}
				for id, want := range st.Breeding {
					got := w.Breeding[id]
					if got == nil || got.Status != want.Status || got.Reason != want.Reason ||
						got.Started != want.Started || got.Ends != want.Ends || got.At != want.At ||
						!reflect.DeepEqual(got.Contact, want.Contact) ||
						!reflect.DeepEqual(got.InitialPose, want.InitialPose) ||
						!reflect.DeepEqual(got.Pose, want.Pose) ||
						!reflect.DeepEqual(got.Baby, want.Baby) {
						t.Fatalf("step %d breeding %s mismatch:\ngot  %+v\nwant %+v", stepIdx, id, got, want)
					}
				}
				if !reflect.DeepEqual(w.Contacts, st.Contacts) {
					t.Fatalf("step %d contacts mismatch:\ngot  %+v\nwant %+v", stepIdx, w.Contacts, st.Contacts)
				}
				for id, want := range st.Travel {
					got := w.Travel[id]
					if got == nil || got.Since != want.Since || len(got.Days) != len(want.Days) {
						t.Fatalf("step %d travel %s mismatch: got %+v want %+v", stepIdx, id, got, want)
					}
					for d, wd := range want.Days {
						if math.Abs(got.Days[d]-wd) > 1e-11 {
							t.Fatalf("step %d travel %s day %s got %v want %v", stepIdx, id, d, got.Days[d], wd)
						}
					}
				}
			}
		})
	}
}
