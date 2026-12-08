package sim

import (
	"math"
	"slices"
)

func PredatorCells(p *PredatorState) []InitialGlyph {
	cells := predatorGlyphs(p)
	return cells[:]
}
func predatorGlyphs(p *PredatorState) [6]InitialGlyph {
	return [6]InitialGlyph{
		{WrapX(p.X), p.Y, "鲨", "#d9ab86"},
		{WrapX(p.X - p.Facing), p.Y, "食", "#d9ab86"},
		{WrapX(p.X - 2*p.Facing), p.Y, "肉", "#d9ab86"},
		{WrapX(p.X - 3*p.Facing), p.Y, "鱼", "#d9ab86"},
		{WrapX(p.X - p.Facing), p.Y - 1, "鳍", "#d9ab86"},
		{WrapX(p.X - p.Facing), p.Y + 1, "鳍", "#d9ab86"},
	}
}
func addPopulationScenery(m map[FracKey]sceneryCell, id string, x, y int, ch string, created int64) {
	m[FracKey{float64(x), float64(y)}] = sceneryCell{&CharCell{ID: id, X: float64(x), Y: float64(y), Ch: ch, Created: created}, &SceneState{ID: id}, true}
}
func PopulationScenery(w *AmbientWorld, m map[FracKey]sceneryCell, predators bool) map[FracKey]sceneryCell {
	if m == nil {
		m = map[FracKey]sceneryCell{}
	}
	for _, r := range w.Rocks {
		addPopulationScenery(m, r.ID, r.X, r.Y, "岩", r.At)
	}
	if predators && w.Population != nil {
		for _, p := range w.Population.Predators {
			for i, c := range predatorGlyphs(p) {
				addPopulationScenery(m, "npc:"+p.ID+":"+itoa(i), c.X, c.Y, c.Ch, p.Created)
			}
		}
	}
	return m
}
func lineClear(w *AmbientWorld, x, y, a, b float64, scenery map[FracKey]sceneryCell) bool {
	dx, dy := DeltaX(a, x), b-y
	n := int(math.Ceil(max(math.Abs(dx), math.Abs(dy))))
	for i := 1; i <= n; i++ {
		p, q := math.Floor(x+dx*float64(i)/float64(n)+.5), math.Floor(y+dy*float64(i)/float64(n)+.5)
		if !WaterAt(&w.Depths, p, q) {
			return false
		}
		if _, ok := scenery[fracKey(p, q)]; ok {
			return false
		}
	}
	return true
}
func UpdatePredators(w *AmbientWorld, now int64, dt float64) {
	s := w.Population
	wanted := min(PredatorLimit, max(0, int(math.Ceil(float64(len(w.Fishes)-PredatorThreshold)/100))))
	for id := range s.Predators {
		if id >= itoa(wanted) {
			delete(s.Predators, id)
		}
	}
	if wanted == 0 {
		return
	}
	var o *feedingOccupancy
	if w.workspaceValid() && w.workspace.usable() {
		o = &w.workspace.occupancy
	} else {
		o = indexFeeding(&w.FeedingWorld)
	}
	scenery := w.scenery(false)
	clear := func(x, y int) bool {
		p, q := float64(x), float64(y)
		if !WaterAt(&w.Depths, p, q) {
			return false
		}
		if _, ok := scenery[fracKey(p, q)]; ok {
			return false
		}
		return len(o.owners(feedingFishKey(p, q))) == 0
	}
	fits := func(p *PredatorState) bool {
		for _, c := range predatorGlyphs(p) {
			if !clear(c.X, c.Y) {
				return false
			}
		}
		return true
	}
	free := func(p *PredatorState) bool {
		if !fits(p) {
			return false
		}
		for _, other := range s.Predators {
			if other.ID == p.ID {
				continue
			}
			for _, a := range predatorGlyphs(other) {
				for _, b := range predatorGlyphs(p) {
					if a.X == b.X && a.Y == b.Y {
						return false
					}
				}
			}
		}
		return true
	}
	for i := 0; i < wanted; i++ {
		id := itoa(i)
		if s.Predators[id] != nil {
			continue
		}
		for attempt := 0; attempt < 32; attempt++ {
			x := int(HashString("predator:"+w.ID+":"+id+":"+itoa(attempt)) % WorldWidth)
			p := &PredatorState{ID: id, X: x, Y: max(3, int(w.Depths[x])-12-i*4), Facing: 1, Created: now}
			if free(p) {
				s.Predators[id] = p
				break
			}
		}
	}
	type target struct {
		id             string
		x, y, distance float64
		sick           bool
	}
	for i := 0; i < wanted; i++ {
		p := s.Predators[itoa(i)]
		if p == nil || now < p.Created {
			continue
		}
		if !fits(p) {
			delete(s.Predators, p.ID)
			continue
		}
		mx, my := float64(p.X), float64(p.Y)
		var targets []target
		if now-p.LastBite >= BiteCooldownMS && now-s.HuntAt >= HuntCooldownMS {
			visit := func(id string, body []*CharCell) {
				f := w.Fishes[id]
				if f == nil || now-f.Created < JuvenileMS || len(body) == 0 || len(body) > PreySize {
					return
				}
				for _, c := range body {
					x, y := CellPosition(*f, *c)
					dx, dy := math.Abs(DeltaX(x, mx)), math.Abs(y-my)
					if max(dx, dy) <= PredatorSight && lineClear(w, mx, my, x, y, scenery) {
						targets = append(targets, target{id, x, y, dx + dy, IllnessOf(s, id) != nil})
					}
				}
			}
			if ws := o.workspace; ws != nil {
				var slots [2500]uint16
				count := 0
				for y := max(0, p.Y-PredatorSight); y <= min(MaxFloor-1, p.Y+PredatorSight); y++ {
					for x := p.X - PredatorSight; x <= p.X+PredatorSight; x++ {
						slot := ws.grid.Owner[y*WorldWidth+WrapX(x)]
						if slot == 0 || len(ws.bodies[slot]) > PreySize || slices.Contains(slots[:count], slot) {
							continue
						}
						slots[count] = slot
						count++
					}
				}
				for _, slot := range slots[:count] {
					visit(ws.names[slot], ws.bodies[slot])
				}
			} else {
				for id, body := range o.groups {
					visit(id, body)
				}
			}
		}
		slices.SortStableFunc(targets, func(a, b target) int {
			if a.sick != b.sick {
				if a.sick {
					return -1
				}
				return 1
			}
			if a.distance < b.distance {
				return -1
			}
			if a.distance > b.distance {
				return 1
			}
			return w.compareID(a.id, b.id)
		})
		var t *target
		if len(targets) > 0 {
			t = &targets[0]
		}
		bite := func() bool {
			if t == nil || w.Fishes[t.id] == nil || math.Abs(DeltaX(t.x, float64(p.X)))+math.Abs(t.y-float64(p.Y)) != 1 {
				return false
			}
			f := w.Fishes[t.id]
			for _, c := range o.groups[t.id] {
				x, y := CellPosition(*f, *c)
				if o.workspace != nil {
					o.workspace.grid.RemoveOwner(x, y, o.workspace.slots[t.id])
				} else {
					delete(o.fish, feedingFishKey(x, y))
				}
			}
			killFishGroup(w, t.id, now, "predator", o.groups[t.id])
			p.LastBite = now
			s.HuntAt = now
			t = nil
			return true
		}
		if bite() {
			continue
		}
		phase := HashString("patrol:" + p.ID + ":" + stamp(now/15000))
		dx, dy := int(phase%3)-1, int((phase>>4)%3)-1
		if t != nil {
			dx, dy = feedingSign(DeltaX(t.x, mx)), feedingSign(t.y-my)
		}
		if dx != 0 && dx != p.Facing {
			next := *p
			next.X = WrapX(p.X - 3*p.Facing)
			next.Facing = -p.Facing
			swept := true
			for _, c := range predatorGlyphs(p) {
				for x := p.X - 3; x <= p.X+3; x++ {
					if !clear(x, c.Y) {
						swept = false
					}
				}
			}
			if swept && free(&next) {
				p.X, p.Facing = next.X, next.Facing
			}
		}
		if dx != 0 {
			p.CX = min(1, p.CX+dt)
		} else {
			p.CX = 0
		}
		if dy != 0 {
			p.CY = min(1, p.CY+dt*.6)
		} else {
			p.CY = 0
		}
		if p.CX >= 1 {
			next := *p
			next.X = WrapX(p.X + dx)
			if free(&next) {
				p.X = next.X
			}
			p.CX = 0
		}
		if p.CY >= 1 {
			next := *p
			next.Y = p.Y + dy
			if free(&next) {
				p.Y = next.Y
			}
			p.CY = 0
		}
		bite()
	}
}
