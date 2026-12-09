package sim

import (
	"encoding/json"
	"testing"
	"time"
)

func TestPopulationShadowReplay(t *testing.T) {
	for _, f := range readAmbientReplay(t, "population") {
		t.Run(f.Name, func(t *testing.T) {
			w := f.Initial.world(f)
			lastTick := f.Start
			for _, frame := range f.Frames {
				if frame.Cure != "" {
					if !CureFish(w, frame.Cure, &CharCell{Ch: Remedy}, frame.Now) {
						t.Fatal("cure failed")
					}
				}
				if frame.Swim {
					StepAmbientSwim(w, lastTick, frame.Now)
				} else {
					UpdatePopulation(w, frame.Now, frame.Resume)
				}
				lastTick = frame.Now
				assertAmbient(t, w, frame.Expected, frame.Now)
			}
			t.Logf("%d frames, zero population/cell/rock/eruption differences", len(f.Frames))
		})
	}
}

func TestPopulationCrowdingAndRemedy(t *testing.T) {
	w := NewAmbientWorld("crowding", 3*HourMS, true)
	for i := 0; i < 300; i++ {
		id := "fish-" + itoa(i)
		w.Fishes[id] = &FishState{ID: id, Created: 0}
	}
	CheckIllness(w, 4*HourMS)
	if len(w.Population.Illnesses) != 60 {
		t.Fatalf("patients = %d", len(w.Population.Illnesses))
	}
	for id := range w.Population.Illnesses {
		if CureFish(w, id, &CharCell{Ch: "米"}, 4*HourMS) || !CureFish(w, id, &CharCell{Ch: "乐"}, 4*HourMS) || IllnessOf(w.Population, id) != nil {
			t.Fatal("remedy failed")
		}
		break
	}
}

func TestPopulationOfflineNoBackfill(t *testing.T) {
	w := NewAmbientWorld("resume", 3*HourMS, true)
	for i := 0; i < 1000; i++ {
		id := "fish-" + itoa(i)
		w.Fishes[id] = &FishState{ID: id, Created: 0, X: float64(i), Y: 20, Facing: 1}
		w.Cells = append(w.Cells, &CharCell{ID: id + ":0", Kind: "fish", Entity: id}, &CharCell{ID: id + ":1", Kind: "fish", Entity: id, X: 1})
		w.Population.Illnesses[id] = &IllnessRecord{At: 3 * HourMS, NextLossAt: 4 * HourMS}
	}
	start := time.Now()
	UpdatePopulation(w, 4*HourMS, true)
	t.Logf("1000 illness losses: %s", time.Since(start))
	if len(w.Fishes) != 0 || len(w.Population.Illnesses) != 0 || len(w.Population.Predators) != 0 || w.Population.Eruption != nil {
		t.Fatal("offline loss or no-backfill failed")
	}
}

func TestPopulationDeathCancelsBreedingAndPositionsCells(t *testing.T) {
	w := NewAmbientWorld("death", 3*HourMS, true)
	w.Fishes["fish"] = &FishState{ID: "fish", X: 0, Y: 10, Facing: -1}
	w.Cells = []*CharCell{{ID: "fish:0", Kind: "fish", Entity: "fish", X: 1, Y: 1, Path: []PathEvent{}}}
	w.Breeding["pair"] = &BreedingRecord{ID: "pair", Male: "fish", Female: "mate", Status: "active"}
	w.Population.Illnesses["fish"] = &IllnessRecord{At: HourMS, NextLossAt: 2 * HourMS}
	KillFish(w, "fish", 4*HourMS, "predator")
	c := w.Cells[0]
	if w.Fishes["fish"] != nil || w.Population.Illnesses["fish"] != nil || c.Kind != "burn" || c.X != 999 || c.Y != 11 || c.Path[0].Reason != "ecoDeath" || c.Path[0].Cause != "predator" || w.Breeding["pair"].Status != "cancelled" || w.Breeding["pair"].Reason != "predator" {
		t.Fatal("incorrect eco death settlement")
	}
}

func TestPopulationValidationAndMerge(t *testing.T) {
	w := NewAmbientWorld("merge-population", HourMS, true)
	w.Fishes["fish"] = &FishState{ID: "fish"}
	a, b := NewPopulation(3*HourMS), NewPopulation(4*HourMS)
	a.Illnesses["fish"] = &IllnessRecord{At: HourMS, NextLossAt: 2 * HourMS, CuredAt: 2 * HourMS}
	b.Illnesses["fish"] = &IllnessRecord{At: HourMS, NextLossAt: 3 * HourMS}
	if !ValidPopulation(a, w, 4*HourMS) || !ValidPopulation(b, w, 4*HourMS) {
		t.Fatal("valid population rejected")
	}
	m := MergePopulation(a, b, 4*HourMS)
	r := m.Illnesses["fish"]
	if m.At != 4*HourMS || r.CuredAt != 2*HourMS || r.NextLossAt != 3*HourMS {
		t.Fatal("lost merged illness progress")
	}
	r.NextLossAt++
	if ValidPopulation(m, w, 4*HourMS) {
		t.Fatal("accepted non-hourly illness loss")
	}
	p := &PredatorState{ID: "0", X: 100, Y: 30, Facing: 1, Created: HourMS, CX: 1.1}
	a.Predators[p.ID] = p
	if ValidPopulation(a, w, 4*HourMS) {
		t.Fatal("accepted invalid predator progress")
	}
}

func TestPopulationVolcanoResumeAndRockValidation(t *testing.T) {
	w := NewAmbientWorld("volcano-test", HourMS, true)
	slot := int64(3)
	var p *VolcanoPlanRecord
	for p == nil {
		p = VolcanoPlan(w, slot)
		if p == nil {
			slot++
		}
	}
	at := slot * VolcanoPeriodMS
	id := p.ID + ":0"
	born := at + WarningMS
	y := int(w.Depths[p.X]) - 5
	w.Population.Eruption = &VolcanoEruption{VolcanoPlanRecord: *p, At: at, Emitted: 1, NextAt: born + EmissionMS, Particles: map[string]*MagmaParticle{id: {ID: id, X: p.X, Y: y, Born: born, Rise: 3}}}
	w.Fishes["safe"] = &FishState{ID: "safe", X: float64(p.X), Y: float64(y), Facing: 1}
	w.Cells = []*CharCell{{ID: "safe:0", Kind: "fish", Entity: "safe"}}
	if !ValidPopulation(w.Population, w, born) {
		t.Fatal("valid eruption rejected")
	}
	UpdatePopulation(w, born+CoolingMS, true)
	r := w.Rocks[id]
	if w.Fishes["safe"] == nil || r == nil || r.Y != int(w.Depths[p.X])-1 || w.Population.Eruption.Emitted != 1 || len(w.Population.Eruption.Particles) != 0 {
		t.Fatal("resume replayed damage or failed cooling")
	}
	if !ValidRocks(w.Rocks, w, born+CoolingMS) {
		t.Fatal("valid rock rejected")
	}
	bad := *r
	bad.Y = 59
	if ValidRocks(map[string]*RockRecord{id: &bad}, w, born+CoolingMS) {
		t.Fatal("invalid suspended rock accepted")
	}
	later := *r
	later.At++
	if got := MergeRocks(w.Rocks, map[string]*RockRecord{id: &later}); got[id].At != later.At {
		t.Fatal("rock tie-break lost latest record")
	}
}

func TestPopulationPredatorCells(t *testing.T) {
	p := &PredatorState{ID: "0", X: 1, Y: 10, Facing: 1}
	cs := PredatorCells(p)
	if len(cs) != 6 || cs[0].Ch != "鲨" || cs[3].X != 998 || cs[4].Y != 9 {
		t.Fatalf("incorrect shark geometry: %+v", cs)
	}
}

func TestPopulationVolcanoMergeOrder(t *testing.T) {
	w := NewAmbientWorld("volcano-merge-order", HourMS, true)
	slot := int64(3)
	var p *VolcanoPlanRecord
	for p == nil {
		p = VolcanoPlan(w, slot)
		if p == nil {
			slot++
		}
	}
	at := slot * VolcanoPeriodMS
	born2 := at + WarningMS + 2*EmissionMS
	born10 := at + WarningMS + 10*EmissionMS
	id2, id10 := p.ID+":2", p.ID+":10"
	makeState := func(y2, y10 int) *PopulationState {
		s := NewPopulation(born10 + 1000)
		s.VolcanoSlot = slot
		s.Eruption = &VolcanoEruption{
			VolcanoPlanRecord: *p, At: at, Emitted: 11, NextAt: born10 + EmissionMS,
			Particles: map[string]*MagmaParticle{
				id2:  {ID: id2, X: p.X, Y: y2, Born: born2, Rise: 3},
				id10: {ID: id10, X: p.X, Y: y10, Born: born10, Rise: 3},
			},
			ParticleOrder: []string{id2, id10},
		}
		return s
	}
	a, b := makeState(77, 80), makeState(78, 79)
	if !ValidPopulation(a, w, born10+1000) || !ValidPopulation(b, w, born10+1000) {
		t.Fatal("valid eruptions rejected")
	}
	// In emission/insertion order (":2" before ":10"), copy B ("y":78 > "y":77) must win.
	merged := MergePopulation(a, b, born10+1000)
	if merged.Eruption == nil || merged.Eruption.Particles[id2].Y != 78 || merged.Eruption.Particles[id10].Y != 79 {
		t.Fatalf("wrong eruption won tie-break: %+v", merged.Eruption.Particles[id2])
	}
	// JSON round-trip must preserve insertion order (":2" before ":10").
	raw, err := json.Marshal(merged)
	if err != nil {
		t.Fatal(err)
	}
	var decoded PopulationState
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded.Eruption.ParticleOrder) != 2 || decoded.Eruption.ParticleOrder[0] != id2 || decoded.Eruption.ParticleOrder[1] != id10 {
		t.Fatalf("particle insertion order lost across JSON round-trip: %v", decoded.Eruption.ParticleOrder)
	}
}

func TestPopulationRepairLocalMagma(t *testing.T) {
	w := NewAmbientWorld("volcano-repair", HourMS, true)
	slot := int64(3)
	var p *VolcanoPlanRecord
	for p == nil {
		p = VolcanoPlan(w, slot)
		if p == nil {
			slot++
		}
	}
	// Find an emitted particle index whose deterministic origin has drift == 0.
	idx := -1
	var srcX int
	for i := 0; i < MagmaLimit; i++ {
		roll := HashString(p.ID + ":" + itoa(i))
		if int(roll%3)-1 == 0 {
			idx = i
			srcX = WrapX(p.X + int(roll%5) - 2)
			break
		}
	}
	if idx < 0 {
		t.Fatal("no vertical particle index found")
	}
	at := slot * VolcanoPeriodMS
	born := at + WarningMS + int64(idx)*EmissionMS
	id := p.ID + ":" + itoa(idx)
	now := born + 4000 // age=4s -> max allowed legacy cx = (4+1)*0.25 = 1.25
	w.Population = NewPopulation(now)
	w.Population.VolcanoSlot = slot
	w.Population.Eruption = &VolcanoEruption{
		VolcanoPlanRecord: *p, At: at, Emitted: idx + 1, NextAt: born + EmissionMS,
		Particles: map[string]*MagmaParticle{
			id: {ID: id, X: srcX, Y: 80, Born: born, Rise: 5, Drift: 0, CX: 1.125},
		},
		ParticleOrder: []string{id},
	}
	if ValidPopulation(w.Population, w, now) {
		t.Fatal("unrepaired legacy vertical particle should fail network validation")
	}
	if !RepairLocalMagma(w.Population) || w.Population.Eruption.Particles[id].CX != 0 {
		t.Fatal("RepairLocalMagma failed to zero legacy vertical cx")
	}
	if !ValidPopulation(w.Population, w, now) {
		t.Fatal("repaired legacy vertical particle should pass validation")
	}
	// Forged cx above the historical accumulation bound must NOT be repaired.
	w.Population.Eruption.Particles[id].CX = 2.0
	if RepairLocalMagma(w.Population) || ValidPopulation(w.Population, w, now) {
		t.Fatal("forged cx above legacy bound must not be repaired")
	}
	// Shifted x away from emission column must NOT be repaired.
	w.Population.Eruption.Particles[id].CX = 1.125
	w.Population.Eruption.Particles[id].X = WrapX(srcX + 1)
	if RepairLocalMagma(w.Population) || ValidPopulation(w.Population, w, now) {
		t.Fatal("shifted vertical particle must not be repaired")
	}
}
