package sim

import (
	"bytes"
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"strings"
)

type VolcanoPlanRecord struct {
	ID   string `json:"id"`
	Seed string `json:"seed"`
	Slot int64  `json:"slot"`
	X    int    `json:"x"`
}
type VolcanoEruption struct {
	VolcanoPlanRecord
	At        int64                     `json:"at"`
	Emitted   int                       `json:"emitted"`
	NextAt    int64                     `json:"nextAt"`
	Particles map[string]*MagmaParticle `json:"particles"`
	// JS compares serialized eruptions on timestamp ties in particle insertion order.
	ParticleOrder []string `json:"-"`
}

func (e *VolcanoEruption) deleteParticle(id string) {
	delete(e.Particles, id)
	if len(e.Particles) == 0 {
		e.ParticleOrder = nil
		return
	}
	if i := slices.Index(e.ParticleOrder, id); i >= 0 {
		e.ParticleOrder = slices.Delete(e.ParticleOrder, i, i+1)
	}
}

func (e *VolcanoEruption) particleIDs(rulesV2 ...bool) []string {
	var ids []string
	seen := make(map[string]bool, len(e.Particles))
	for _, id := range e.ParticleOrder {
		if _, ok := e.Particles[id]; ok && !seen[id] {
			ids = append(ids, id)
			seen[id] = true
		}
	}
	var extra []string
	for id := range e.Particles {
		if !seen[id] {
			extra = append(extra, id)
		}
	}
	slices.SortFunc(extra, func(a, b string) int {
		ia, oka := particleIndex(e.ID, a)
		ib, okb := particleIndex(e.ID, b)
		if oka && okb && ia != ib {
			return ia - ib
		}
		return ruleComparator(compareUTF16, rulesV2...)(a, b)
	})
	return append(ids, extra...)
}

type volcanoEruptionJSON VolcanoEruption

func (e *VolcanoEruption) UnmarshalJSON(data []byte) error {
	var row struct {
		volcanoEruptionJSON
		Particles json.RawMessage `json:"particles"`
	}
	if err := json.Unmarshal(data, &row); err != nil {
		return err
	}
	*e = VolcanoEruption(row.volcanoEruptionJSON)
	if len(row.Particles) == 0 || string(row.Particles) == "null" {
		return nil
	}
	if err := json.Unmarshal(row.Particles, &e.Particles); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(row.Particles))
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
		e.ParticleOrder = append(e.ParticleOrder, key.(string))
	}
	return nil
}

func (e VolcanoEruption) MarshalJSON() ([]byte, error) {
	var particles bytes.Buffer
	if e.Particles == nil {
		particles.WriteString("null")
	} else {
		particles.WriteByte('{')
		for i, id := range e.particleIDs() {
			if i > 0 {
				particles.WriteByte(',')
			}
			key, err := json.Marshal(id)
			if err != nil {
				return nil, err
			}
			value, err := json.Marshal(e.Particles[id])
			if err != nil {
				return nil, err
			}
			particles.Write(key)
			particles.WriteByte(':')
			particles.Write(value)
		}
		particles.WriteByte('}')
	}
	return json.Marshal(struct {
		VolcanoPlanRecord
		At        int64           `json:"at"`
		Emitted   int             `json:"emitted"`
		NextAt    int64           `json:"nextAt"`
		Particles json.RawMessage `json:"particles"`
	}{e.VolcanoPlanRecord, e.At, e.Emitted, e.NextAt, particles.Bytes()})
}

// RepairLocalMagma fixes vertical particles saved by legacy writers that
// accumulated horizontal progress without ever leaving their emission column.
// Network replicas are never repaired and must still satisfy ValidPopulation.
func RepairLocalMagma(p *PopulationState) bool {
	if p == nil || p.Eruption == nil || len(p.Eruption.Particles) == 0 {
		return false
	}
	e := p.Eruption
	repaired := false
	for id, c := range e.Particles {
		if c == nil || c.Drift != 0 || math.IsNaN(c.CX) || math.IsInf(c.CX, 0) || c.CX <= 1 {
			continue
		}
		idx, ok := particleIndex(e.ID, id)
		if !ok || idx < 0 || idx >= e.Emitted || id != e.ID+":"+itoa(idx) {
			continue
		}
		roll := HashString(id)
		srcX := WrapX(e.X + int(roll%5) - 2)
		srcDrift := int(roll%3) - 1
		age := min(p.At-c.Born, int64(CoolingMS))
		if srcDrift != 0 || srcX != c.X || age < 0 || c.CX > (float64(age)/1000+1)*0.25 {
			continue
		}
		c.CX = 0
		repaired = true
	}
	return repaired
}

func ActiveMagma(w *AmbientWorld, now int64) map[FracKey]bool {
	if w == nil || w.Population == nil || w.Population.Eruption == nil {
		return nil
	}
	var hot map[FracKey]bool
	for _, c := range w.Population.Eruption.Particles {
		if c != nil && now < c.Born+CoolingMS {
			if hot == nil {
				hot = map[FracKey]bool{}
			}
			hot[FracKey{float64(WrapX(c.X)), float64(c.Y)}] = true
		}
	}
	return hot
}

func NoteMagmaContact(magma map[FracKey]bool, victims map[string]bool, groups map[string][]*CharCell, u *MotionUnit, x, y, facing float64) {
	if len(magma) == 0 {
		return
	}
	if u.Record == nil {
		for _, cell := range u.Cells {
			if magma[fracKey(x+facing*cell.X, y+cell.Y)] {
				victims[u.Fish.ID] = true
			}
		}
		return
	}
	for i, member := range u.Members {
		off := u.Offsets[i]
		mx, my, mf := WrapXFloat(x+facing*off.X), y+off.Y, facing*off.Facing
		for _, cell := range groups[member.ID] {
			if magma[fracKey(mx+mf*cell.X, my+cell.Y)] {
				victims[member.ID] = true
			}
		}
	}
}

// StepAmbientSwim advances population (including volcano magma & cooling),
// breeding, food, swimming with intermediate/turn magma contact checks,
// magma deaths before eating, eating, starvation, and contacts.
func StepAmbientSwim(w *AmbientWorld, lastTick, now int64) {
	UpdatePopulation(w, now, false)
	stepBreedingAndSwim(&w.BreedingWorld, lastTick, now, w, false)
}

type MagmaParticle struct {
	ID      string  `json:"id"`
	X       int     `json:"x"`
	Y       int     `json:"y"`
	Born    int64   `json:"born"`
	Rise    int     `json:"rise"`
	Drift   int     `json:"drift"`
	CX      float64 `json:"cx"`
	CY      float64 `json:"cy"`
	Settled bool    `json:"settled"`
}
type RockRecord struct {
	ID    string `json:"id"`
	Seed  string `json:"seed"`
	Slot  int64  `json:"slot"`
	Index int    `json:"index"`
	X     int    `json:"x"`
	Y     int    `json:"y"`
	At    int64  `json:"at"`
}

func VolcanoPlan(w *AmbientWorld, slot int64) *VolcanoPlanRecord {
	seed := w.TerrainSeed
	if seed == "" {
		for root := range w.Roots {
			if seed == "" || w.compareOrdinal(root, seed) < 0 {
				seed = root
			}
		}
	}
	return volcanoPlan(w.Roots, seed, slot)
}
func volcanoPlan(roots map[string]int64, seed string, slot int64) *VolcanoPlanRecord {
	id := "volcano:" + seed + ":" + stamp(slot)
	at, ok := roots[seed]
	if !ok || slot < 0 || slot*VolcanoPeriodMS < at || HashString(id)%10000 >= 2500 {
		return nil
	}
	return &VolcanoPlanRecord{id, seed, slot, int(HashString("vent:"+id) % WorldWidth)}
}
func particleIndex(eruption, id string) (int, bool) {
	if !strings.HasPrefix(id, eruption+":") {
		return 0, false
	}
	i, err := strconv.Atoi(id[len(eruption)+1:])
	return i, err == nil
}
func UpdateVolcano(w *AmbientWorld, now int64, dt float64, resume bool) {
	s := w.Population
	slot := now / VolcanoPeriodMS
	if !resume && w.Ambient && slot > s.VolcanoSlot {
		s.VolcanoSlot = slot
		p := VolcanoPlan(w, slot)
		if p != nil && (s.Eruption == nil || now-s.Eruption.At >= VolcanoCooldownMS) && len(w.Rocks) <= RockLimit-MagmaLimit {
			m := MonumentForDepths(&w.Depths)
			if math.Abs(DeltaX(float64(p.X), float64(m.X+4))) > 24 {
				s.Eruption = &VolcanoEruption{VolcanoPlanRecord: *p, At: now, NextAt: now + WarningMS, Particles: map[string]*MagmaParticle{}}
			}
		}
	}
	e := s.Eruption
	if e == nil {
		return
	}
	emitting := !resume && now >= e.NextAt && e.Emitted < MagmaLimit && now-e.At <= WarningMS+EmissionMS*MagmaLimit+2000
	if !emitting && len(e.Particles) == 0 {
		return
	}
	o := indexFeeding(&w.FeedingWorld)
	scenery := w.scenery(true)
	key := func(x, y int) FracKey { return FracKey{float64(WrapX(x)), float64(y)} }
	water := func(x, y int) bool { return y >= 0 && y < int(w.Depths[WrapX(x)]) }
	blocked := func(x, y int) bool { _, ok := scenery[key(x, y)]; return ok }
	hit := func(c *MagmaParticle) {
		for _, id := range o.fish[feedingFishKey(float64(c.X), float64(c.Y))] {
			if w.Fishes[id] != nil {
				killFishGroup(w, id, now, "magma", o.groups[id])
			}
		}
	}
	if emitting {
		id := e.ID + ":" + itoa(e.Emitted)
		e.Emitted++
		roll := HashString(id)
		x := WrapX(e.X + int(roll%5) - 2)
		y := int(w.Depths[x]) - 1
		e.NextAt = now + EmissionMS
		if !blocked(x, y) {
			e.Particles[id] = &MagmaParticle{ID: id, X: x, Y: y, Born: now, Rise: 8 + int(roll%8), Drift: int(roll%3) - 1}
			e.ParticleOrder = append(e.ParticleOrder, id)
		}
	}
	hot := map[FracKey]bool{}
	for _, c := range e.Particles {
		hot[key(c.X, c.Y)] = true
	}
	ids := e.particleIDs(w.RulesV2)
	for _, id := range ids {
		c := e.Particles[id]
		if now < c.Born {
			continue
		}
		if w.Rocks[id] != nil {
			e.deleteParticle(id)
			continue
		}
		cooled := now >= c.Born+CoolingMS
		moving := !resume && !cooled && !c.Settled
		if c.Drift == 0 {
			c.CX = 0
		} else if moving {
			c.CX += dt * .25
		}
		if !resume && !cooled {
			hit(c)
		}
		if moving {
			if c.Rise > 0 {
				c.CY += dt * 2
			} else {
				c.CY += dt * .25
			}
			if c.CX >= 1 {
				x := WrapX(c.X + c.Drift)
				if water(x, c.Y) && !blocked(x, c.Y) && !hot[key(x, c.Y)] {
					delete(hot, key(c.X, c.Y))
					c.X = x
					hot[key(c.X, c.Y)] = true
					hit(c)
				}
				c.CX = 0
			}
			for c.CY >= 1 && !c.Settled {
				y := c.Y + 1
				if c.Rise > 0 {
					y = c.Y - 1
				}
				if !water(c.X, y) || blocked(c.X, y) || hot[key(c.X, y)] {
					if c.Rise > 0 {
						c.Rise = 0
					} else {
						c.Settled = true
					}
					c.CY = 0
					break
				}
				delete(hot, key(c.X, c.Y))
				c.Y = y
				hot[key(c.X, c.Y)] = true
				c.CY--
				if c.Rise > 0 {
					c.Rise--
				}
				hit(c)
			}
		}
		if !cooled {
			continue
		}
		y := c.Y
		for water(c.X, y+1) && !blocked(c.X, y+1) {
			y++
		}
		if len(w.Rocks) < RockLimit && y >= 60 && !blocked(c.X, y) {
			if len(o.fish[feedingFishKey(float64(c.X), float64(y))]) != 0 {
				c.Settled = true
				continue
			}
			i, _ := particleIndex(e.ID, id)
			r := &RockRecord{id, e.Seed, e.Slot, i, c.X, y, c.Born + CoolingMS}
			w.Rocks[id] = r
			addPopulationScenery(scenery, id, c.X, y, "岩", r.At)
		}
		e.deleteParticle(id)
		w.Dirty = true
	}
}
func UpdatePopulation(w *AmbientWorld, now int64, resume bool) {
	if w.Population == nil {
		w.Population = NewPopulation(now)
	}
	if w.Rocks == nil {
		w.Rocks = map[string]*RockRecord{}
	}
	s := w.Population
	dt := min(1, max(0, float64(now-s.At)/1000))
	SettleIllness(w, now)
	if resume {
		s.IllnessSlot = max(s.IllnessSlot, now/CheckMS)
		s.VolcanoSlot = max(s.VolcanoSlot, now/VolcanoPeriodMS)
	} else {
		CheckIllness(w, now)
		if w.Ambient {
			UpdatePredators(w, now, dt)
		}
	}
	UpdateVolcano(w, now, dt, resume)
	s.At = max(s.At, now)
}

func compareJSON(a, b any, rulesV2 ...bool) int {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return ruleComparator(compareFeedingID, rulesV2...)(string(x), string(y))
}
func latestRecord[T any](a, b *T, at func(*T) int64, rulesV2 ...bool) *T {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	if at(a) > at(b) || at(a) == at(b) && compareJSON(a, b, rulesV2...) > 0 {
		return a
	}
	return b
}
func MergePopulation(a, b *PopulationState, now int64, rulesV2 ...bool) *PopulationState {
	if a == nil {
		a = NewPopulation(now)
	}
	if b == nil {
		b = NewPopulation(now)
	}
	winner := latestRecord(a, b, func(s *PopulationState) int64 { return s.At }, rulesV2...)
	r := *winner
	r.At = max(a.At, b.At)
	r.IllnessSlot = max(a.IllnessSlot, b.IllnessSlot)
	r.VolcanoSlot = max(a.VolcanoSlot, b.VolcanoSlot)
	r.HuntAt = max(a.HuntAt, b.HuntAt)
	r.Illnesses = map[string]*IllnessRecord{}
	r.IllnessOrder = nil
	next := func(p *IllnessRecord) int64 {
		if p.NextLossAt != 0 {
			return p.NextLossAt
		}
		return p.At + DissolveEveryMS
	}
	for _, id := range append(a.patientIDs(rulesV2...), b.patientIDs(rulesV2...)...) {
		if r.Illnesses[id] != nil {
			continue
		}
		x, y := a.Illnesses[id], b.Illnesses[id]
		p := *latestRecord(x, y, func(i *IllnessRecord) int64 { return i.At }, rulesV2...)
		p.NextLossAt = next(&p)
		if x != nil && y != nil && x.At == y.At {
			p.CuredAt = max(x.CuredAt, y.CuredAt)
			p.NextLossAt = max(next(x), next(y))
		}
		r.Illnesses[id] = &p
		r.IllnessOrder = append(r.IllnessOrder, id)
	}
	e := latestRecord(a.Eruption, b.Eruption, func(e *VolcanoEruption) int64 { return e.At }, rulesV2...)
	if e != nil && (winner.Eruption == nil || winner.Eruption.ID != e.ID) {
		r.Eruption = e
	}
	return &r
}
func ValidRocks(rocks map[string]*RockRecord, w *AmbientWorld, latest int64) bool {
	if len(rocks) > RockLimit {
		return false
	}
	positions := map[FracKey]bool{}
	for id, r := range rocks {
		if r == nil {
			return false
		}
		p := volcanoPlan(w.Roots, r.Seed, r.Slot)
		if p == nil || r.ID != id || id != p.ID+":"+itoa(r.Index) || r.Index < 0 || r.Index >= MagmaLimit || r.X < 0 || r.X >= WorldWidth || math.Abs(DeltaX(float64(r.X), float64(p.X))) > 24 || r.Y < 60 || r.Y >= 100 || r.At < r.Slot*VolcanoPeriodMS+WarningMS+CoolingMS || r.At > (r.Slot+1)*VolcanoPeriodMS+WarningMS+EmissionMS*MagmaLimit+CoolingMS+2000 || r.At > latest {
			return false
		}
		pos := FracKey{float64(r.X), float64(r.Y)}
		if positions[pos] {
			return false
		}
		positions[pos] = true
	}
	return true
}
func MergeRocks(a, b map[string]*RockRecord, rulesV2 ...bool) map[string]*RockRecord {
	ids := map[string]bool{}
	for id := range a {
		ids[id] = true
	}
	for id := range b {
		ids[id] = true
	}
	keys := make([]string, 0, len(ids))
	for id := range ids {
		keys = append(keys, id)
	}
	slices.SortFunc(keys, ruleComparator(compareFeedingID, rulesV2...))
	r := map[string]*RockRecord{}
	positions := map[FracKey]bool{}
	for _, id := range keys {
		c := latestRecord(a[id], b[id], func(r *RockRecord) int64 { return r.At }, rulesV2...)
		p := FracKey{float64(c.X), float64(c.Y)}
		if positions[p] || len(r) >= RockLimit {
			continue
		}
		r[id] = c
		positions[p] = true
	}
	return r
}
