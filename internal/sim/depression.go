package sim

import (
	"bytes"
	"encoding/json"
	"math"
	"slices"
	"strings"
)

const (
	Threshold         = 300
	SickRatio         = .2
	CheckMS           = HourMS
	DissolveEveryMS   = HourMS
	Remedy            = "乐"
	ImmunityMS        = 24 * HourMS
	JuvenileMS        = 2 * HourMS
	PredatorThreshold = 200
	PredatorLimit     = 4
	PreySize          = 8
	PredatorSight     = 24
	BiteCooldownMS    = 1800000
	HuntCooldownMS    = 600000
	VolcanoPeriodMS   = 1800000
	VolcanoChance     = .25
	VolcanoCooldownMS = 6 * HourMS
	WarningMS         = 30000
	EmissionMS        = 2000
	MagmaLimit        = 32
	CoolingMS         = 600000
	RockLimit         = 2000
)

type IllnessRecord struct {
	At         int64 `json:"at"`
	NextLossAt int64 `json:"nextLossAt,omitempty"`
	CuredAt    int64 `json:"curedAt"`
	Deadline   int64 `json:"deadline,omitempty"`
}
type PredatorState struct {
	ID       string  `json:"id"`
	X        int     `json:"x"`
	Y        int     `json:"y"`
	Facing   int     `json:"facing"`
	Created  int64   `json:"created"`
	LastBite int64   `json:"lastBite"`
	CX       float64 `json:"cx"`
	CY       float64 `json:"cy"`
}
type PopulationState struct {
	At          int64                     `json:"at"`
	IllnessSlot int64                     `json:"illnessSlot"`
	Illnesses   map[string]*IllnessRecord `json:"illnesses"`
	Predators   map[string]*PredatorState `json:"predators"`
	HuntAt      int64                     `json:"huntAt"`
	VolcanoSlot int64                     `json:"volcanoSlot"`
	Eruption    *VolcanoEruption          `json:"eruption"`
	// JS settles patients in checkpoint insertion order. Two patients
	// sharing an active breeding record make this order observable.
	IllnessOrder []string `json:"-"`
}

func (s *PopulationState) patientIDs(rulesV2 ...bool) []string {
	if len(s.IllnessOrder) == len(s.Illnesses) {
		complete := true
		for _, id := range s.IllnessOrder {
			if s.Illnesses[id] == nil {
				complete = false
				break
			}
		}
		if complete {
			return s.IllnessOrder
		}
	}
	var ids []string
	seen := make(map[string]bool, len(s.Illnesses))
	for _, id := range s.IllnessOrder {
		if _, ok := s.Illnesses[id]; ok && !seen[id] {
			ids = append(ids, id)
			seen[id] = true
		}
	}
	var extra []string
	for id := range s.Illnesses {
		if !seen[id] {
			extra = append(extra, id)
		}
	}
	slices.SortFunc(extra, ruleComparator(compareUTF16, rulesV2...))
	return append(ids, extra...)
}

type populationJSON PopulationState

func (s *PopulationState) UnmarshalJSON(data []byte) error {
	var row struct {
		populationJSON
		Illnesses json.RawMessage `json:"illnesses"`
	}
	if err := json.Unmarshal(data, &row); err != nil {
		return err
	}
	*s = PopulationState(row.populationJSON)
	if len(row.Illnesses) == 0 || string(row.Illnesses) == "null" {
		return nil
	}
	if err := json.Unmarshal(row.Illnesses, &s.Illnesses); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(row.Illnesses))
	if _, err := decoder.Token(); err != nil {
		return err
	}
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return err
		}
		var value json.RawMessage
		if err = decoder.Decode(&value); err != nil {
			return err
		}
		s.IllnessOrder = append(s.IllnessOrder, key.(string))
	}
	return nil
}

func (s PopulationState) MarshalJSON() ([]byte, error) {
	var illness bytes.Buffer
	if s.Illnesses == nil {
		illness.WriteString("null")
	} else {
		illness.WriteByte('{')
		for i, id := range s.patientIDs() {
			if i > 0 {
				illness.WriteByte(',')
			}
			key, err := json.Marshal(id)
			if err != nil {
				return nil, err
			}
			value, err := json.Marshal(s.Illnesses[id])
			if err != nil {
				return nil, err
			}
			illness.Write(key)
			illness.WriteByte(':')
			illness.Write(value)
		}
		illness.WriteByte('}')
	}
	// Preserve the original record's field order for merge tie-breaks.
	return json.Marshal(struct {
		At          int64                     `json:"at"`
		IllnessSlot int64                     `json:"illnessSlot"`
		Illnesses   json.RawMessage           `json:"illnesses"`
		Predators   map[string]*PredatorState `json:"predators"`
		HuntAt      int64                     `json:"huntAt"`
		VolcanoSlot int64                     `json:"volcanoSlot"`
		Eruption    *VolcanoEruption          `json:"eruption"`
	}{s.At, s.IllnessSlot, illness.Bytes(), s.Predators, s.HuntAt, s.VolcanoSlot, s.Eruption})
}

func NewPopulation(at int64) *PopulationState {
	return &PopulationState{At: at, IllnessSlot: at / CheckMS, Illnesses: map[string]*IllnessRecord{}, Predators: map[string]*PredatorState{}, VolcanoSlot: at / VolcanoPeriodMS}
}
func IllnessOf(s *PopulationState, id string) *IllnessRecord {
	if s != nil {
		if r := s.Illnesses[id]; r != nil && r.CuredAt == 0 {
			return r
		}
	}
	return nil
}
func CureFish(w *AmbientWorld, id string, food *CharCell, now int64) bool {
	r := IllnessOf(w.Population, id)
	if r == nil || w.Fishes[id] == nil || food == nil || food.Ch != Remedy {
		return false
	}
	r.CuredAt = now
	if w.Life != nil {
		RecordStory(w, "recovered", id, now, Story{Visit: &r.At})
	}
	return true
}
func KillFish(w *AmbientWorld, id string, now int64, cause string) {
	killFishGroup(w, id, now, cause, feedingGroups(w.Cells)[id])
}
func killFishGroup(w *AmbientWorld, id string, now int64, cause string, cells []*CharCell) {
	f := w.Fishes[id]
	if f == nil {
		return
	}
	var workspace *stepWorkspace
	if w.workspaceValid() && w.workspace.usable() {
		workspace = w.workspace
	}
	if pair := ActiveBreedingFor(w.Breeding, id, w.RulesV2); pair != nil {
		CancelBreeding(pair, now, cause)
	}
	for _, c := range cells {
		x, y := CellPosition(*f, *c)
		transitionFeedingCell(c, "burn", "", PathEvent{ID: "eco-death:" + id + ":" + stamp(now), T: now, Reason: "ecoDeath", Fish: id, Cause: cause}, true, WrapXFloat(x), y)
	}
	delete(w.Fishes, id)
	if w.Life != nil {
		RecordStory(w, "depart", id, now, Story{Cause: cause})
	}
	if w.Population != nil {
		delete(w.Population.Illnesses, id)
		w.Population.IllnessOrder = slices.DeleteFunc(w.Population.IllnessOrder, func(v string) bool { return v == id })
		if len(w.Population.IllnessOrder) == 0 {
			w.Population.IllnessOrder = nil
		}
	}
	w.FoodRevision++
	w.Dirty = true
	if workspace != nil {
		workspace.removeFish(w, id)
	}
}
func SettleIllness(w *AmbientWorld, now int64) {
	if w.Population == nil {
		return
	}
	var groups map[string][]*CharCell
	for _, id := range w.Population.patientIDs(w.RulesV2) {
		r := w.Population.Illnesses[id]
		if w.Fishes[id] == nil {
			delete(w.Population.Illnesses, id)
			continue
		}
		if r.CuredAt != 0 {
			continue
		}
		if r.NextLossAt == 0 {
			r.NextLossAt = r.At + DissolveEveryMS
		}
		r.Deadline = 0
		for w.Fishes[id] != nil && now >= r.NextLossAt {
			at := r.NextLossAt
			if groups == nil {
				groups = feedingGroups(w.Cells)
			}
			// Starve sees only this fish's original group, just as the JS
			// hourly group snapshot does. No whole-ocean scan per patient.
			body := groups[id]
			live := body[:0]
			for _, c := range body {
				if c.Kind == "fish" {
					live = append(live, c)
				}
			}
			groups[id] = live
			if len(live) >= 2 {
				if pair := ActiveBreedingFor(w.Breeding, id, w.RulesV2); pair != nil {
					CancelBreeding(pair, at, "illness")
				}
				local := FeedingWorld{RulesV2: w.RulesV2, Fishes: w.Fishes, Cells: live}
				Starve(&local, id, at, "", true)
				if w.Life != nil && w.Fishes[id] == nil {
					story := Story{}
					if w.RulesV2 {
						story.Cause = "depression"
					}
					RecordStory(w, "depart", id, at, story)
				}
				w.FoodRevision++
				w.Dirty = true
			}
			r.NextLossAt = at + DissolveEveryMS
		}
		if w.Fishes[id] == nil {
			delete(w.Population.Illnesses, id)
		}
	}
	w.Population.IllnessOrder = w.Population.patientIDs(w.RulesV2)
}
func CheckIllness(w *AmbientWorld, now int64) {
	s := w.Population
	slot := now / CheckMS
	if s == nil || slot <= s.IllnessSlot || !w.Ambient {
		return
	}
	s.IllnessSlot = slot
	if len(w.Fishes) < Threshold {
		return
	}
	active := 0
	for _, p := range s.Illnesses {
		if p.CuredAt == 0 {
			active++
		}
	}
	quota := max(0, int(math.Ceil(float64(len(w.Fishes))*SickRatio))-active)
	if quota == 0 {
		return
	}
	type rank struct {
		id    string
		score uint32
	}
	ranked := make([]rank, 0, len(w.Fishes))
	seed := HashString("crowding:" + stamp(slot) + ":")
	for id, f := range w.Fishes {
		if now-f.Created < JuvenileMS {
			continue
		}
		p := s.Illnesses[id]
		if p == nil || p.CuredAt != 0 && now-p.CuredAt >= ImmunityMS {
			ranked = append(ranked, rank{id, HashStringSeed(id, seed)})
		}
	}
	slices.SortFunc(ranked, func(a, b rank) int {
		if a.score < b.score {
			return -1
		}
		if a.score > b.score {
			return 1
		}
		return w.compareID(a.id, b.id)
	})
	for _, r := range ranked[:min(quota, len(ranked))] {
		if s.Illnesses[r.id] == nil {
			s.IllnessOrder = append(s.IllnessOrder, r.id)
		}
		s.Illnesses[r.id] = &IllnessRecord{At: now, NextLossAt: now + DissolveEveryMS}
		if w.Life != nil {
			RecordStory(w, "depressed", r.id, now, Story{Visit: &now})
		}
	}
}

func ValidPopulation(s *PopulationState, w *AmbientWorld, latest int64) bool {
	if s == nil {
		return true
	}
	timeOK := func(t int64) bool { return t >= 0 && t <= latest }
	progress := func(v, limit float64) bool { return v >= 0 && v <= limit }
	if !timeOK(s.At) || !timeOK(s.HuntAt) || s.IllnessSlot < 0 || s.IllnessSlot > latest/CheckMS || s.VolcanoSlot < 0 || s.VolcanoSlot > latest/VolcanoPeriodMS || s.Illnesses == nil || s.Predators == nil || len(s.Illnesses) > 100000 || len(s.Predators) > PredatorLimit {
		return false
	}
	for id, r := range s.Illnesses {
		if r == nil || !timeOK(r.At) || r.Deadline != 0 && r.Deadline != r.At+8*HourMS || r.NextLossAt == 0 && r.Deadline == 0 || r.NextLossAt != 0 && (r.NextLossAt < r.At+DissolveEveryMS || r.NextLossAt > latest+DissolveEveryMS || (r.NextLossAt-r.At)%DissolveEveryMS != 0) || !timeOK(r.CuredAt) || r.CuredAt != 0 && r.CuredAt < r.At {
			return false
		}
		if w.Fishes[id] == nil && w.Ops[id] == nil && w.Breeding[strings.TrimPrefix(id, "born:")] == nil {
			return false
		}
	}
	for id, p := range s.Predators {
		if p == nil || p.ID != id || len(id) != 1 || id < "0" || id > "3" || !populationPoint(p.X, p.Y) || p.Facing != 1 && p.Facing != -1 || !timeOK(p.Created) || !timeOK(p.LastBite) || !progress(p.CX, 1) || !progress(p.CY, 1) {
			return false
		}
	}
	e := s.Eruption
	if e == nil {
		return true
	}
	plan := volcanoPlan(w.Roots, e.Seed, e.Slot)
	if plan == nil || e.ID != plan.ID || e.X != plan.X || !timeOK(e.At) || e.At < e.Slot*VolcanoPeriodMS || e.At >= (e.Slot+1)*VolcanoPeriodMS || e.Emitted < 0 || e.Emitted > MagmaLimit || e.NextAt < e.At+WarningMS || e.Particles == nil || len(e.Particles) > e.Emitted {
		return false
	}
	for id, c := range e.Particles {
		i, ok := particleIndex(e.ID, id)
		if c == nil || c.ID != id || !ok || i < 0 || i >= e.Emitted || !populationPoint(c.X, c.Y) || !timeOK(c.Born) || c.Born < e.At+WarningMS || c.Born > e.At+WarningMS+EmissionMS*MagmaLimit+2000 || c.Rise < 0 || c.Rise > 15 || c.Drift < -1 || c.Drift > 1 || !progress(c.CX, 1) || !progress(c.CY, 2) {
			return false
		}
	}
	return true
}
func populationPoint(x, y int) bool { return x >= 0 && x < WorldWidth && y >= 0 && y < WorldDepth }
