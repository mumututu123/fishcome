package sim

import (
	"math"
	"math/bits"
	"slices"
)

// Step is the authoritative online tick; the earlier isolated phase entry
// points remain available for their offline and shadow-replay callers.
func (w *AmbientWorld) Step(now int64) {
	if w.Life == nil {
		w.Life = NewLife(w.Tick)
	}
	w.storyBatch = true
	w.storyHeapReady = false
	defer func() {
		w.storyBatch = false
		w.storyHeapReady = false
		if len(w.Life.Stories) > StoryLimit {
			rankLife(w.Life.Stories, StoryLimit, func(s *Story) int64 { return s.At }, w.RulesV2)
		}
	}()
	if !w.workspaceValid() {
		if w.Travel == nil {
			w.Travel = map[string]*TravelRecord{}
		}
		for id, f := range w.Fishes {
			if w.Travel[id] == nil {
				w.Travel[id] = &TravelRecord{Since: max(f.Created, now), Days: map[string]float64{}}
			}
		}
	}
	w.prepareWorkspace()
	ProcessLegends(w, now)
	UpdatePopulation(w, now, false)
	stepBreedingAndSwim(&w.BreedingWorld, w.Tick, now, w, true)
}

type stepWorkspace struct {
	rulesV2                                 bool
	grid                                    *Grid
	swimmers                                *SwimmerTable
	pool                                    HullPool
	slots                                   map[string]uint16
	names                                   []string
	fish                                    []*FishState
	order                                   []uint16
	insertion                               []uint16
	groups                                  map[string][]*CharCell
	cellsByID                               map[string]*CharCell
	bodies                                  [][]*CharCell
	glyphOrder                              [][]*CharCell
	sex                                     []uint8
	maleCount, femaleCount                  int
	foods, sceneCells                       []*CharCell
	weedGroups                              []weedGroup
	foodScratch, weedScratch, edibleScratch []*CharCell
	flags                                   map[FracKey]uint8
	flagScratch                             map[FracKey]uint8
	occupancy                               feedingOccupancy
	cellCount, fishCount, foodRevision      int
	layoutRevision                          uint64
	canonical                               bool
	context                                 *LifeContext
	points                                  []LifePoint
	intentSeed                              []uint32
	intentX, intentY                        []int
	wanderBuckets                           []wanderBucket
	wanderDue, wanderLast                   int64
	waiting                                 []bool
	paired                                  []bool
	prefix                                  []uint32
	densityBase                             []uint8
	travel                                  []*TravelRecord
	maxBodyExtent                           int
	contactSeen                             map[uint32]bool
	contactPairs                            []uint32
	contactScratch                          map[string]*ContactState
	contactFree                             []*ContactState
	contactKeys                             map[uint32]string
	contactCandidates                       []gridContactCandidate
	sexScratch                              []uint8
	contactBits                             [2][MaxFloor][16]uint64
	contactBitsValid                        bool
	pastMeals, pastGrass                    map[string]bool
	foodNear                                [11][100]bool
	foodBins, foodViews                     [11][100][]*CharCell
	foodViewsReady                          [11][100]bool
	hungerDeadline, healthyUntil            int64
	pairOrder                               bool
	densityField                            DensityField
	pairCache                               map[string]*pairWorkspace
	pairUnits                               []*pairWorkspace
	sceneryScratch                          [2]map[FracKey]sceneryCell
	npcCells                                [24]CharCell
	npcScenes                               [24]SceneState
}
type gridContactCandidate struct {
	pair uint32
	key  string
}
type wanderBucket struct {
	created, due int64
	slots        []uint16
}

func (s *stepWorkspace) planWander(now int64) {
	if s.wanderBuckets == nil {
		byCreated := map[int64]int{}
		for _, slot := range s.order {
			created := s.fish[slot].Created
			i, ok := byCreated[created]
			if !ok {
				i = len(s.wanderBuckets)
				byCreated[created] = i
				s.wanderBuckets = append(s.wanderBuckets, wanderBucket{created: created, due: math.MinInt64})
			}
			s.wanderBuckets[i].slots = append(s.wanderBuckets[i].slots, slot)
		}
		s.wanderDue = math.MinInt64
	}
	if now < s.wanderDue && now >= s.wanderLast {
		s.wanderLast = now
		return
	}
	s.wanderDue = math.MaxInt64
	for i := range s.wanderBuckets {
		b := &s.wanderBuckets[i]
		if now >= b.due || now < s.wanderLast {
			phase := floorDiv(now-b.created, WanderPeriod)
			for _, slot := range b.slots {
				r := hashPhase(s.intentSeed[slot], phase) % 9
				s.intentX[slot], s.intentY[slot] = int(r%3)-1, int(r/3)-1
			}
			b.due = b.created + (phase+1)*WanderPeriod
		}
		s.wanderDue = min(s.wanderDue, b.due)
	}
	s.wanderLast = now
}

type pairWorkspace struct {
	unit                                 MotionUnit
	pose                                 FishState
	members                              [2]*FishState
	slots                                [2]uint16
	cells                                []CharCell
	body                                 []*CharCell
	coords                               []CellOffset
	hull, first, second                  *Hull
	relX, relY, faceA, faceB, minX, minY float64
	wanderSeed                           uint32
	trait                                string
}

func (s *stepWorkspace) pairUnit(r *BreedingRecord, a, b uint16) *pairWorkspace {
	if s.pairCache == nil {
		s.pairCache = map[string]*pairWorkspace{}
	}
	p := s.pairCache[r.ID]
	if p == nil {
		p = &pairWorkspace{wanderSeed: HashStringSeed(":", HashString(r.ID)), trait: Personality(r.ID)}
		s.pairCache[r.ID] = p
	}
	m, f := s.fish[a], s.fish[b]
	p.slots = [2]uint16{a, b}
	ha, hb := s.swimmers.Hull[a], s.swimmers.Hull[b]
	rx, ry := DeltaX(f.X, m.X), f.Y-m.Y
	if p.first != ha || p.second != hb || p.relX != rx || p.relY != ry || p.faceA != m.Facing || p.faceB != f.Facing {
		n := len(s.bodies[a]) + len(s.bodies[b])
		if cap(p.cells) < n {
			p.cells = make([]CharCell, n)
			p.body = make([]*CharCell, n)
			p.coords = make([]CellOffset, n)
		} else {
			p.cells = p.cells[:n]
			p.body = p.body[:n]
			p.coords = p.coords[:n]
		}
		i := 0
		minX, minY := math.Inf(1), math.Inf(1)
		for _, slot := range []uint16{a, b} {
			fish := s.fish[slot]
			for _, c := range s.bodies[slot] {
				x := DeltaX(fish.X+fish.Facing*c.X, m.X)
				y := fish.Y - m.Y + c.Y
				p.cells[i] = CharCell{ID: c.ID, Ch: c.Ch, X: x, Y: y}
				minX, minY = min(minX, x), min(minY, y)
				p.body[i] = &p.cells[i]
				i++
			}
		}
		for i := range p.cells {
			c := &p.cells[i]
			c.X -= minX
			c.Y -= minY
			p.coords[i] = CellOffset{int16(c.X), int16(c.Y)}
		}
		p.hull = s.pool.Intern(p.coords)
		p.first, p.second = ha, hb
		p.relX, p.relY, p.faceA, p.faceB, p.minX, p.minY = rx, ry, m.Facing, f.Facing, minX, minY
	}
	p.members = [2]*FishState{m, f}
	p.pose = FishState{ID: r.ID, X: m.X + p.minX, Y: m.Y + p.minY, Facing: 1, Created: r.Started, CX: r.Motion.CX, CY: r.Motion.CY}
	p.unit = MotionUnit{ID: r.ID, Cells: p.body, Fish: &p.pose, Members: p.members[:], Offsets: [2]BreedingPose{{-p.minX, -p.minY, m.Facing}, {rx - p.minX, ry - p.minY, f.Facing}}, Record: r}
	return p
}
func (p *pairWorkspace) idle(w *AmbientWorld, now int64, weather Weather) (dx, dy int) {
	f := &p.pose
	phase := floorDiv(now-f.Created, WanderPeriod)
	dx, dy = WanderDirection(p.wanderSeed, now-f.Created)
	if !w.Ambient {
		return
	}
	if p.trait == "quiet" && phase%3 == 0 {
		dx, dy = 0, 0
	}
	if p.trait == "deep" && phase%3 != 0 {
		b := p.hull.Bounds
		dy = feedingSign(floorAt(&w.Depths, f.X+float64(b.MinX+b.MaxX)/2) - 10 - (f.Y + float64(b.MinY+b.MaxY)/2))
	}
	if phase%3 == 0 {
		if weather.Type == "current" {
			dx = weather.Direction
		}
		if weather.Type == "light" {
			b := p.hull.Bounds
			dy = feedingSign(LightDepth(weather) - (f.Y + float64(b.MinY+b.MaxY)/2))
		}
	}
	return
}
func (s *stepWorkspace) scenery(w *AmbientWorld, predators bool) map[FracKey]sceneryCell {
	idx := 0
	if predators {
		idx = 1
	}
	m := s.sceneryScratch[idx]
	if m == nil {
		m = map[FracKey]sceneryCell{}
		s.sceneryScratch[idx] = m
	}
	clear(m)
	for _, c := range s.sceneCells {
		if c.Kind == "scene" {
			if scene := w.Scenes[c.Entity]; scene != nil {
				m[fracKey(scene.X+c.X, scene.Y+c.Y)] = sceneryCell{c, scene, w.NaturalScenes[scene.ID]}
			}
		}
	}
	for _, r := range w.Rocks {
		addPopulationScenery(m, r.ID, r.X, r.Y, "岩", r.At)
	}
	if predators && w.Population != nil {
		for i := 0; i < PredatorLimit; i++ {
			p := w.Population.Predators[itoa(i)]
			if p == nil {
				continue
			}
			for j, g := range predatorGlyphs(p) {
				n := i*6 + j
				c, scene := &s.npcCells[n], &s.npcScenes[n]
				if c.ID == "" {
					c.ID = "npc:" + p.ID + ":" + itoa(j)
					scene.ID = c.ID
				}
				c.X, c.Y, c.Ch, c.Created = float64(g.X), float64(g.Y), g.Ch, p.Created
				m[FracKey{c.X, c.Y}] = sceneryCell{c, scene, true}
			}
		}
	}
	return m
}

func (w *AmbientWorld) workspaceValid() bool {
	s := w.workspace
	return s != nil && s.rulesV2 == w.RulesV2 && s.cellCount == len(w.Cells) && s.fishCount == len(w.Fishes) && s.foodRevision == w.FoodRevision && s.layoutRevision == w.layoutRevision && s.grid.Depths == w.Depths
}
func (w *AmbientWorld) appendLooseFood(c *CharCell) {
	valid := w.workspaceValid()
	w.Cells = append(w.Cells, c)
	if valid {
		w.workspace.foods = append(w.workspace.foods, c)
		w.workspace.cellCount++
		if w.workspace.cellsByID != nil {
			w.workspace.cellsByID[c.ID] = c
		}
	}
}

// Cell identities survive layout transitions. Only the retained roster's size
// and append operations matter for the legend index.
func (w *AmbientWorld) legendCellIndex() map[string]*CharCell {
	s := w.workspace
	if s != nil && s.cellCount == len(w.Cells) && s.cellsByID != nil {
		return s.cellsByID
	}
	cells := make(map[string]*CharCell, len(w.Cells))
	for _, c := range w.Cells {
		cells[c.ID] = c
	}
	if s != nil && s.cellCount == len(w.Cells) {
		s.cellsByID = cells
	}
	return cells
}
func (w *AmbientWorld) prepareWorkspace() *stepWorkspace {
	if w.workspaceValid() {
		s := w.workspace
		for _, slot := range s.order {
			s.syncPose(slot)
		}
		return s
	}
	if len(w.Fishes)+1 >= int(OwnerOverlap) {
		w.workspace = nil
		return nil
	}
	n := len(w.Fishes) + 1
	s := &stepWorkspace{rulesV2: w.RulesV2, grid: NewGrid(w.Depths), swimmers: NewSwimmerTable(n), slots: map[string]uint16{}, names: make([]string, n), fish: make([]*FishState, n), groups: feedingGroups(w.Cells), bodies: make([][]*CharCell, n), sex: make([]uint8, n), flags: map[FracKey]uint8{}, flagScratch: map[FracKey]uint8{}, cellCount: len(w.Cells), fishCount: len(w.Fishes), foodRevision: w.FoodRevision, layoutRevision: w.layoutRevision, canonical: true, points: make([]LifePoint, n), intentSeed: make([]uint32, n), intentX: make([]int, n), intentY: make([]int, n), waiting: make([]bool, n), travel: make([]*TravelRecord, n)}
	s.glyphOrder = make([][]*CharCell, n)
	s.hungerDeadline = math.MaxInt64
	ApplyMealClaims(&w.FeedingWorld)
	if w.Origins == nil {
		w.Origins = map[string]FishOriginInfo{}
	}
	for _, op := range w.Ops {
		if op.Kind == "fish" {
			w.Origins[op.ID] = FishOriginInfo{ID: op.ID, Actor: op.Actor, Nick: op.Nick, Name: op.Name, Gender: op.Gender, Created: op.T, Size: len(op.Cells)}
		}
	}
	s.pastMeals, s.pastGrass = map[string]bool{}, map[string]bool{}
	for id := range w.ArchivedLastMeals {
		s.pastMeals[id] = true
	}
	for id := range w.ArchivedGrassMeals {
		s.pastGrass[id] = true
	}
	for _, c := range w.Cells {
		for _, p := range c.Path {
			if p.Reason == "eat" {
				s.pastMeals[p.Target] = true
				if c.Wild != nil {
					s.pastGrass[p.Target] = true
				}
			}
		}
		switch c.Kind {
		case "food", "seaweed":
			s.foods = append(s.foods, c)
		case "scene":
			s.sceneCells = append(s.sceneCells, c)
		case "fish":
			if s.slots[c.Entity] != 0 {
				continue
			}
			f := w.Fishes[c.Entity]
			if f == nil {
				continue
			}
			body := s.groups[c.Entity]
			coords := make([]CellOffset, len(body))
			for i, b := range body {
				if !isIntFloat(b.X) || !isIntFloat(b.Y) || b.X < -32768 || b.X > 32767 || b.Y < -32768 || b.Y > 32767 {
					s.canonical = false
					break
				}
				coords[i] = CellOffset{int16(b.X), int16(b.Y)}
			}
			if !s.canonical {
				continue
			}
			h := s.pool.Intern(coords)
			if h == nil || h.Duplicate {
				s.canonical = false
				continue
			}
			p := Pose{f.X, f.Y, f.Facing, f.CX, f.CY}
			if !canonicalPose(p) || p.Y+float64(h.Bounds.MinY) < 0 || p.Y+float64(h.Bounds.MaxY) >= MaxFloor {
				s.canonical = false
				continue
			}
			slot := s.swimmers.Add(s.grid, f.ID, p, h, f.Created, f.LastFed)
			if slot == 0 {
				s.canonical = false
				continue
			}
			s.slots[f.ID] = slot
			s.names[slot] = f.ID
			s.fish[slot] = f
			s.bodies[slot] = body
			s.insertion = append(s.insertion, slot)
			s.order = append(s.order, slot)
			gender := f.Gender
			if o, ok := FishOrigin(&w.BreedingWorld, f.ID); ok && o.Gender != "" {
				gender = o.Gender
			}
			if op := w.Ops[f.ID]; op != nil && op.Gender != "" {
				gender = op.Gender
			}
			if gender == "male" {
				s.sex[slot] = 1
				s.maleCount++
			} else if gender == "female" {
				s.sex[slot] = 2
				s.femaleCount++
			}
			s.orderGlyphs(slot)
			s.hungerDeadline = min(s.hungerDeadline, f.HungerAt)
			s.healthyUntil = max(s.healthyUntil, f.LastFed+DayMS)
			s.intentSeed[slot] = HashString(f.ID + ":")
			s.travel[slot] = w.Travel[f.ID]
			s.points[slot] = LifePoint{ID: f.ID, HalfWidth: float64(h.Bounds.MaxX-h.Bounds.MinX) / 2, HalfHeight: float64(h.Bounds.MaxY-h.Bounds.MinY) / 2, order: len(s.insertion) - 1}
			s.maxBodyExtent = max(s.maxBodyExtent, abs(h.Bounds.MinX), abs(h.Bounds.MaxX), abs(h.Bounds.MinY), abs(h.Bounds.MaxY))
		}
	}
	slices.SortFunc(s.order, func(a, b uint16) int { return w.compareID(s.names[a], s.names[b]) })
	s.weedGroups = weedGroups(s.foods, w.RulesV2)
	s.pairOrder = true
	if len(s.order) > 0 {
		first, last := s.names[s.order[0]], s.names[s.order[len(s.order)-1]]
		for i, slot := range s.order {
			s.points[slot].rank = i
			if i > 0 && w.compareID(s.names[s.order[i-1]]+"|"+last, s.names[slot]+"|"+first) >= 0 {
				s.pairOrder = false
			}
		}
	}
	s.rebuildContactBits()
	s.occupancy = feedingOccupancy{groups: s.groups, scenery: map[FracKey]string{}, workspace: s}
	w.workspace = s
	return s
}
func (s *stepWorkspace) syncPose(slot uint16) {
	if slot == 0 {
		return
	}
	f := s.fish[slot]
	if s.swimmers.Created[slot] != f.Created {
		s.swimmers.Created[slot] = f.Created
		s.wanderBuckets = nil
	}
	if f.LastFed > f.Created && (!f.HasLastMealAt || f.LastFed > f.LastMealAt) {
		f.LastMealAt, f.HasLastMealAt = f.LastFed, true
	}
	s.swimmers.LastFed[slot] = f.LastFed
	s.hungerDeadline = min(s.hungerDeadline, f.HungerAt)
	s.healthyUntil = max(s.healthyUntil, f.LastFed+DayMS)
	p := Pose{f.X, f.Y, f.Facing, f.CX, f.CY}
	old := s.swimmers.Pose(slot)
	if p != old {
		if !samePosition(p, old) {
			if !canonicalPose(p) || !canonicalPose(old) {
				s.contactBitsValid = false
			}
			s.moveContactBits(slot, old, p)
			occupy(s.grid, s.swimmers.Hull[slot], old, slot, true)
			occupy(s.grid, s.swimmers.Hull[slot], p, slot, false)
			s.swimmers.frontierReady[slot] = false
		}
		s.swimmers.setPose(slot, p)
		if !canonicalPose(p) {
			s.canonical = false
		}
	}
}
func (s *stepWorkspace) orderGlyphs(slot uint16) {
	if s.sex[slot] == 0 {
		return
	}
	out := append(s.glyphOrder[slot][:0], s.bodies[slot]...)
	compare := ruleComparator(compareFeedingID, s.rulesV2)
	if s.sex[slot] == 1 {
		compare = ruleComparator(compareUTF16, s.rulesV2)
	}
	slices.SortStableFunc(out, func(a, b *CharCell) int { return compare(a.ID, b.ID) })
	s.glyphOrder[slot] = out
}
func (s *stepWorkspace) contactBit(sex uint8, x, y int, present bool) {
	if sex == 0 || uint(y) >= MaxFloor {
		return
	}
	x = WrapX(x)
	word := &s.contactBits[sex-1][y][x>>6]
	mask := uint64(1) << uint(x&63)
	if present {
		*word |= mask
	} else {
		*word &^= mask
	}
}
func (s *stepWorkspace) rebuildContactBits() {
	clear(s.contactBits[:])
	if !s.usable() {
		s.contactBitsValid = false
		return
	}
	for y := 0; y < MaxFloor; y++ {
		row := y * WorldWidth
		for x, owner := range s.grid.Owner[row : row+WorldWidth] {
			if sex := s.sex[owner]; sex != 0 {
				s.contactBits[sex-1][y][x>>6] |= uint64(1) << uint(x&63)
			}
		}
	}
	s.contactBitsValid = true
}
func (s *stepWorkspace) moveContactBits(slot uint16, before, after Pose) {
	sex := s.sex[slot]
	if !s.contactBitsValid || sex == 0 || samePosition(before, after) {
		return
	}
	h := s.swimmers.Hull[slot]
	x, y := int(before.X), int(before.Y)
	nx, ny := int(after.X), int(after.Y)
	dx, dy := nx-x, ny-y
	if dx > 1 || dx < -1 {
		dx = WrapX(dx+WorldWidth/2) - WorldWidth/2
	}
	if before.Facing == after.Facing && abs(dx) <= 1 && abs(dy) <= 1 {
		delta := h.Delta(int(before.Facing), dx, dy)
		for _, c := range delta.Leave {
			s.contactBit(sex, x+int(c.X), y+int(c.Y), false)
		}
		for _, c := range delta.Enter {
			s.contactBit(sex, nx+int(c.X), ny+int(c.Y), true)
		}
		return
	}
	for _, c := range h.Coords {
		s.contactBit(sex, x+int(before.Facing)*int(c.X), y+int(c.Y), false)
	}
	for _, c := range h.Coords {
		s.contactBit(sex, nx+int(after.Facing)*int(c.X), ny+int(c.Y), true)
	}
}
func (s *stepWorkspace) usable() bool {
	return s != nil && s.canonical && len(s.grid.Overlaps) == 0 && len(s.grid.Fractional) == 0
}
func (s *stepWorkspace) removeFish(w *AmbientWorld, id string) {
	slot := s.slots[id]
	if slot == 0 {
		return
	}
	p := s.swimmers.Pose(slot)
	for _, c := range s.swimmers.Hull[slot].Coords {
		s.contactBit(s.sex[slot], int(p.X)+int(p.Facing)*int(c.X), int(p.Y)+int(c.Y), false)
	}
	s.swimmers.Remove(s.grid, slot)
	delete(s.slots, id)
	delete(s.groups, id)
	s.fish[slot] = nil
	s.names[slot] = ""
	s.bodies[slot] = nil
	s.wanderBuckets = nil
	if s.sex[slot] == 1 {
		s.maleCount--
	} else if s.sex[slot] == 2 {
		s.femaleCount--
	}
	s.sex[slot] = 0
	s.order = slices.DeleteFunc(s.order, func(i uint16) bool { return i == slot })
	s.insertion = slices.DeleteFunc(s.insertion, func(i uint16) bool { return i == slot })
	s.fishCount = len(w.Fishes)
	s.foodRevision = w.FoodRevision
	s.layoutRevision = w.layoutRevision
	if c := s.context; c != nil {
		clear(c.bondRefs)
		delete(c.Points, id)
		c.Ordered = slices.DeleteFunc(c.Ordered, func(p *LifePoint) bool { return p.ID == id })
		c.insertion = slices.DeleteFunc(c.insertion, func(p *LifePoint) bool { return p.ID == id })
		for i, p := range c.Ordered {
			p.rank = i
		}
	}
	clear(s.contactKeys)
}
func (s *stepWorkspace) setObstacles(sc map[FracKey]string, foods []*CharCell) {
	next := s.flagScratch
	clear(next)
	for k := range sc {
		next[k] |= FlagScenery
	}
	for _, f := range foods {
		if f.Kind == "food" {
			next[fracKey(f.X, f.Y)] |= FlagFood
		} else if f.Kind == "seaweed" {
			next[fracKey(f.X, f.Y)] |= FlagFood | FlagSeaweed
		}
	}
	for k, before := range s.flags {
		after := next[k]
		for _, flag := range [...]uint8{FlagScenery, FlagFood, FlagSeaweed} {
			if before&flag != 0 && after&flag == 0 {
				s.grid.setKind(k.X, k.Y, flag, false)
			}
		}
	}
	for k, after := range next {
		before := s.flags[k]
		for _, flag := range [...]uint8{FlagScenery, FlagFood, FlagSeaweed} {
			if after&flag != 0 && before&flag == 0 {
				s.grid.setKind(k.X, k.Y, flag, true)
			}
		}
	}
	s.flags, s.flagScratch = next, s.flags
}
func (s *stepWorkspace) foodSight(edible []*CharCell) foodView {
	if len(edible) == 0 {
		return nil
	}
	for y := range s.foodBins {
		for x := range s.foodBins[y] {
			s.foodBins[y][x] = s.foodBins[y][x][:0]
		}
	}
	clear(s.foodViewsReady[:])
	for _, food := range edible {
		row := int(math.Floor(food.Y / 10))
		if row < 0 || row >= 11 {
			return FoodSight(edible)
		}
		col := int(WrapXFloat(food.X)) / 10
		s.foodBins[row][col] = append(s.foodBins[row][col], food)
	}
	return func(x, y float64, radius int) []*CharCell {
		row, col := int(math.Floor(y/10)), int(WrapXFloat(x))/10
		if row < 0 || row >= 11 {
			return nil
		}
		if s.foodViewsReady[row][col] {
			return s.foodViews[row][col]
		}
		view := s.foodViews[row][col][:0]
		reach := radius / 10
		for i := col - reach; i <= col+reach; i++ {
			for j := max(0, row-reach); j <= min(10, row+reach); j++ {
				view = append(view, s.foodBins[j][(i+100)%100]...)
			}
		}
		s.foodViews[row][col], s.foodViewsReady[row][col] = view, true
		return view
	}
}

// Meals affect just one fish's hull. Keep the stable roster, owner slots,
// spatial buckets and meal claims; the grid already received the new cell.
func (s *stepWorkspace) retainFoodChanges(w *AmbientWorld) {
	foods := s.foods[:0]
	changed := false
	for _, c := range s.foods {
		switch c.Kind {
		case "food", "seaweed":
			foods = append(foods, c)
		case "scene":
			s.sceneCells = append(s.sceneCells, c)
			changed = true
		case "fish":
			slot := s.slots[c.Entity]
			body := s.groups[c.Entity]
			f := s.fish[slot]
			s.swimmers.LastFed[slot] = f.LastFed
			x, y := CellPosition(*f, *c)
			s.contactBit(s.sex[slot], int(x), int(y), true)
			s.bodies[slot] = body
			s.orderGlyphs(slot)
			s.healthyUntil = max(s.healthyUntil, f.LastFed+DayMS)
			coords := make([]CellOffset, len(body))
			for i, b := range body {
				if !isIntFloat(b.X) || !isIntFloat(b.Y) || b.X < -32768 || b.X > 32767 || b.Y < -32768 || b.Y > 32767 {
					s.canonical = false
					return
				}
				coords[i] = CellOffset{int16(b.X), int16(b.Y)}
			}
			h := s.pool.Intern(coords)
			s.swimmers.Hull[slot] = h
			s.swimmers.SpeedX[slot] = swimSpeed * float64(h.Bounds.Width) / float64(len(body))
			s.swimmers.SpeedY[slot] = swimSpeed * float64(h.Bounds.Height) / float64(len(body))
			s.swimmers.frontierReady[slot] = false
			p := &s.points[slot]
			p.HalfWidth, p.HalfHeight = float64(h.Bounds.MaxX-h.Bounds.MinX)/2, float64(h.Bounds.MaxY-h.Bounds.MinY)/2
			if s.context != nil {
				s.context.maxRadius = max(s.context.maxRadius, p.HalfWidth, p.HalfHeight)
			}
			s.maxBodyExtent = max(s.maxBodyExtent, abs(h.Bounds.MinX), abs(h.Bounds.MaxX), abs(h.Bounds.MinY), abs(h.Bounds.MaxY))
			changed = true
		case "burn":
			changed = true
		}
	}
	s.foods = foods
	s.foodRevision = w.FoodRevision
	s.layoutRevision = w.layoutRevision
	if changed {
		s.weedGroups = weedGroups(s.foods, w.RulesV2)
		s.setObstacles(s.occupancy.scenery, s.foods)
	}
}
func (s *stepWorkspace) lifeContext(w *AmbientWorld, now int64, scenery map[FracKey]sceneryCell) *LifeContext {
	// The public context remains an independent snapshot. The full loop lends
	// its points and bucket arrays to the next tick.
	if s.context == nil {
		s.context = &LifeContext{Points: make(map[string]*LifePoint, len(s.order)), Scenes: map[string]*LifePoint{}, Memories: map[string]lifeMemory{}, w: w}
		c := s.context
		for _, slot := range s.insertion {
			p := &s.points[slot]
			c.insertion = append(c.insertion, p)
			c.Points[p.ID] = p
			c.maxRadius = max(c.maxRadius, p.HalfWidth, p.HalfHeight)
		}
		for _, slot := range s.order {
			c.Ordered = append(c.Ordered, &s.points[slot])
		}
		c.setOrder()
	}
	c := s.context
	c.now = now
	c.Weather = WeatherAt(w, now)
	c.Event, c.EventPlan = ActiveEvent(w, now)
	c.blocked = scenery
	c.prepareWalls(scenery)
	c.prepareBreeding(w)
	c.neighborTick++
	clear(c.Scenes)
	clear(c.Memories)
	c.schoolFull = false
	c.halfGrid = true
	c.schoolReady = false
	for i := range c.bins {
		for j := range c.bins[i] {
			c.bins[i][j] = c.bins[i][j][:0]
		}
	}
	for _, slot := range s.insertion {
		p := &s.points[slot]
		f := s.fish[slot]
		b := s.swimmers.Hull[slot].Bounds
		p.X = WrapXFloat(f.X + f.Facing*float64(b.MinX+b.MaxX)/2)
		p.Y = f.Y + float64(b.MinY+b.MaxY)/2
		p.nearObstacle = c.nearObstacle(p)
		p.breeding = s.paired[slot]
		p.x2, p.y2, p.binX, p.binY = int(2*p.X), int(2*p.Y), int(p.X)/5, int(math.Floor(p.Y/5))
		row := int(math.Floor(p.Y / 5))
		if row >= 0 && row < len(c.bins) {
			col := int(p.X) / 5
			c.bins[row][col] = append(c.bins[row][col], p)
		}
	}
	c.refreshScenery(w, scenery)
	return c
}

func (w *AmbientWorld) fastSwimming(now int64, dt float64, captured map[string]bool) bool {
	s := w.workspace
	if !w.workspaceValid() {
		s = w.prepareWorkspace()
	}
	if s != nil {
		for id := range captured {
			s.syncPose(s.slots[id])
		}
		for _, r := range w.Breeding {
			if r.Status == "active" {
				s.syncPose(s.slots[r.Male])
				s.syncPose(s.slots[r.Female])
			}
		}
	}
	if !s.usable() {
		if s != nil {
			s.contactBitsValid = false
		}
		return false
	}
	magma := ActiveMagma(w, now)
	var victims map[string]bool
	var victimOrder []string
	if len(magma) > 0 {
		victims = map[string]bool{}
	}
	noteMagma := func(u *MotionUnit, before, after Pose, result uint8) {
		if len(magma) == 0 {
			return
		}
		record := func(x, y, facing float64) {
			var prior [2]bool
			for i, m := range u.Members {
				prior[i] = victims[m.ID]
			}
			NoteMagmaContact(magma, victims, s.groups, u, x, y, facing)
			for i, m := range u.Members {
				if !prior[i] && victims[m.ID] {
					victimOrder = append(victimOrder, m.ID)
				}
			}
		}
		if result&16 != 0 {
			turnX := before.X
			if after.Facing != before.Facing {
				b := feedingBounds(u.Cells)
				turnX += before.Facing * (b.minX + b.maxX)
			}
			record(turnX, before.Y, after.Facing)
		}
		if (result&15)%3 != 1 {
			record(after.X, before.Y, after.Facing)
		}
		record(after.X, after.Y, after.Facing)
	}
	active := w.BreedingWorld.activeRecords()
	if len(s.paired) != len(s.names) {
		s.paired = make([]bool, len(s.names))
	}
	clear(s.paired)
	pairs := s.pairUnits[:0]
	for _, r := range active {
		m, f := w.Fishes[r.Male], w.Fishes[r.Female]
		if m == nil || f == nil {
			continue
		}
		mc, fc := s.slots[m.ID], s.slots[f.ID]
		if mc == 0 || fc == 0 {
			return false
		}
		p := s.pairUnit(r, mc, fc)
		p.pose.LastFed = now
		pairs = append(pairs, p)
		s.paired[mc], s.paired[fc] = true, true
	}
	s.pairUnits = pairs
	comparePair := func(a, b *pairWorkspace) int { return w.compareID(a.unit.ID, b.unit.ID) }
	if !slices.IsSortedFunc(pairs, comparePair) {
		slices.SortFunc(pairs, comparePair)
	}
	for id := range s.pairCache {
		if r := w.Breeding[id]; r == nil || r.Status != "active" {
			delete(s.pairCache, id)
		}
	}
	scenery := w.scenery(true)
	o := &s.occupancy
	clear(o.scenery)
	for k, v := range scenery {
		o.scenery[k] = v.scene.ID
	}
	var c *LifeContext
	var weather Weather
	if w.Ambient {
		elapsed := now - w.Life.At
		if elapsed >= 1000 || elapsed < 0 || now < s.healthyUntil {
			c = s.lifeContext(w, now, scenery)
			weather = c.Weather
			UpdateLife(w, now, c)
		} else if len(pairs) > 0 {
			weather = WeatherAt(w, now)
		}
	}
	for _, cell := range s.foods {
		if cell.Kind == "food" && cell.Plankton != nil && now-cell.Born >= PlanktonLife && FreshPlankton(cell) {
			w.transition(cell, "burn", "", PathEvent{ID: "dissolve:" + cell.ID, T: cell.Born + PlanktonLife, Reason: "dissolve"})
		}
	}
	eligible := func(id string) bool { return !captured[id] }
	var edible []*CharCell
	if len(s.foods) > 0 {
		edible = stepFoodIndexed(&w.FeedingWorld, now, dt, eligible, o, s.foods)
	}
	s.setObstacles(o.scenery, s.foods)
	clear(s.waiting)
	for _, food := range edible {
		for _, id := range o.contact(&w.FeedingWorld, food, now, eligible) {
			s.waiting[s.slots[id]] = true
		}
	}
	sight := s.foodSight(edible)
	clear(s.foodNear[:])
	if len(edible) > 0 {
		reach := 20 + s.maxBodyExtent
		for _, food := range edible {
			lo, hi := max(0, int(math.Floor((food.Y-float64(reach))/10))), min(10, int(math.Floor((food.Y+float64(reach))/10)))
			for x := int(math.Floor((WrapXFloat(food.X) - float64(reach)) / 10)); x <= int(math.Floor((WrapXFloat(food.X)+float64(reach))/10)); x++ {
				col := (x%100 + 100) % 100
				for y := lo; y <= hi; y++ {
					s.foodNear[y][col] = true
				}
			}
		}
	}
	phase := floorDiv(now, WanderPeriod)
	s.planWander(now)
	var avoid [4]uint8
	for i := range avoid {
		avoid[i] = uint8(hashPhase(uint32(i), phase) & 3)
	}
	day := ShanghaiDay(now)
	movePair := func(pair *pairWorkspace) {
		u := &pair.unit
		a, b := pair.slots[0], pair.slots[1]
		if captured[u.Members[0].ID] || captured[u.Members[1].ID] {
			return
		}
		if s.waiting[a] || s.waiting[b] {
			CommitUnit(u, now)
			return
		}
		p := u.Fish
		near := func(f *FishState) bool { return f.Y >= 0 && f.Y < 110 && s.foodNear[int(f.Y)/10][WrapX(int(f.X))/10] }
		eligible := sight != nil && (near(u.Members[0]) || near(u.Members[1])) && (FeedingStatus(*u.Members[0], now, nil).CanEat || FeedingStatus(*u.Members[1], now, nil).CanEat)
		dx, dy, found := ChooseFoodDirection(*p, u.Cells, sight, eligible, func(string) bool {
			return IllnessOf(w.Population, u.Members[0].ID) != nil || IllnessOf(w.Population, u.Members[1].ID) != nil
		}, w.RulesV2)
		if !found {
			dx, dy = pair.idle(w, now, weather)
		}
		h := pair.hull
		// One reserved row belongs to the currently moving pair. Its hull and
		// geometry are already compiled; no ID hash or free-list churn needed.
		slot := uint16(len(s.swimmers.Alive) - 1)
		sw := s.swimmers
		sw.Alive[slot] = true
		sw.Hull[slot] = h
		sw.setPose(slot, Pose{p.X, p.Y, p.Facing, p.CX, p.CY})
		sw.SpeedX[slot] = swimSpeed * float64(h.Bounds.Width) / float64(len(h.Coords))
		sw.SpeedY[slot] = swimSpeed * float64(h.Bounds.Height) / float64(len(h.Coords))
		sw.frontierReady[slot] = false
		// The integer member cells can be relabelled as one pair owner.
		// Occupancy changes only when the combined hull moves.
		for _, member := range []uint16{a, b} {
			pose := sw.Pose(member)
			for _, cell := range sw.Hull[member].Coords {
				i := (int(pose.Y)+int(cell.Y))*WorldWidth + WrapX(int(pose.X)+int(pose.Facing)*int(cell.X))
				s.grid.Owner[i] = slot
			}
		}
		before := Pose{p.X, p.Y, p.Facing, p.CX, p.CY}
		result := advanceSwimmingTrace(s.grid, s.swimmers, slot, dx, dy, false, 0, dt, nil)
		trail := result & 15
		newPose := s.swimmers.Pose(slot)
		noteMagma(u, before, newPose, result)
		sw.Alive[slot] = false
		sw.Hull[slot] = nil
		p.X, p.Y, p.Facing, p.CX, p.CY = newPose.X, newPose.Y, newPose.Facing, newPose.CX, newPose.CY
		CommitUnit(u, now)
		for _, slot := range []uint16{a, b} {
			f := s.fish[slot]
			s.moveContactBits(slot, s.swimmers.Pose(slot), Pose{f.X, f.Y, f.Facing, f.CX, f.CY})
			s.swimmers.setPose(slot, Pose{f.X, f.Y, f.Facing, f.CX, f.CY})
			s.swimmers.frontierReady[slot] = false
			for _, cell := range s.swimmers.Hull[slot].Coords {
				i := (int(f.Y)+int(cell.Y))*WorldWidth + WrapX(int(f.X)+int(f.Facing)*int(cell.X))
				s.grid.Owner[i] = slot
			}
			if trail != 4 {
				rec := w.Travel[f.ID]
				dist := DiagonalSwim
				if trail&1 != 0 {
					dist = 1
				}
				rec.Days[day] += dist
			}
		}
	}
	pairIndex := 0
	sw := s.swimmers
	hasCaptured := len(captured) > 0
	for _, slot := range s.order {
		id := s.names[slot]
		for pairIndex < len(pairs) && w.compareID(pairs[pairIndex].unit.ID, id) < 0 {
			movePair(pairs[pairIndex])
			pairIndex++
		}
		if s.paired[slot] {
			continue
		}
		if hasCaptured && captured[id] {
			continue
		}
		if s.waiting[slot] {
			sw.X[slot] = WrapXFloat(sw.X[slot])
			continue
		}
		var dx, dy int
		found := false
		if sight != nil && sw.Y[slot] >= 0 && sw.Y[slot] < 110 && s.foodNear[int(sw.Y[slot])/10][WrapX(int(sw.X[slot]))/10] && FeedingStatus(*s.fish[slot], now, nil).CanEat {
			dx, dy, found = ChooseFoodDirection(*s.fish[slot], s.bodies[slot], sight, true, func(id string) bool { return IllnessOf(w.Population, id) != nil }, w.RulesV2)
		}
		if !found {
			if w.Ambient && now-sw.LastFed[slot] < DayMS {
				dx, dy = IdleMotion(w, s.fish[slot], now, c)
			} else {
				dx, dy = s.intentX[slot], s.intentY[slot]
			}
		}
		before := Pose{X: sw.X[slot], Y: sw.Y[slot], Facing: sw.Facing[slot]}
		result := advanceSwimmingTrace(s.grid, sw, slot, dx, dy, w.Ambient, avoid[sw.AvoidSeed[slot]], dt, nil)
		trail := result & 15
		p := Pose{X: sw.X[slot], Y: sw.Y[slot], Facing: sw.Facing[slot]}
		if len(magma) > 0 {
			f := s.fish[slot]
			u := MotionUnit{ID: id, Fish: f, Cells: s.bodies[slot], Members: []*FishState{f}}
			noteMagma(&u, before, p, result)
		}
		if !samePosition(before, p) {
			s.moveContactBits(slot, before, p)
		}
		if trail != 4 {
			r := s.travel[slot]
			if r == nil {
				r = w.Travel[id]
				s.travel[slot] = r
			}
			distance := DiagonalSwim
			if trail&1 != 0 {
				distance = 1
			}
			r.Days[day] += distance
		}
	}
	for pairIndex < len(pairs) {
		movePair(pairs[pairIndex])
		pairIndex++
	}
	for _, slot := range s.insertion {
		if hasCaptured && captured[s.names[slot]] {
			continue
		}
		f := s.fish[slot]
		f.X, f.Y, f.Facing, f.CX, f.CY, f.PosAt = sw.X[slot], sw.Y[slot], sw.Facing[slot], sw.CX[slot], sw.CY[slot], now
	}
	for _, id := range victimOrder {
		killFishGroup(w, id, now, "magma", s.groups[id])
	}
	if len(edible) > 0 {
		resolveEatingIndexed(&w.FeedingWorld, edible, now, eligible, w, o)
	}
	s.retainFoodChanges(w)
	if now >= s.hungerDeadline {
		s.hungerDeadline = math.MaxInt64
		for _, slot := range s.insertion {
			f := s.fish[slot]
			if f != nil && now >= f.HungerAt {
				at := f.HungerAt
				w.starveBody(f.ID, at, s.bodies[slot])
				if len(s.bodies[slot]) >= 2 {
					w.layoutRevision++
					w.FoodRevision++
					w.Dirty = true
				}
				if w.Fishes[f.ID] == nil {
					RecordStory(w, "depart", f.ID, at, Story{})
				}
			}
			if f != nil && w.Fishes[f.ID] != nil {
				s.hungerDeadline = min(s.hungerDeadline, f.HungerAt)
			}
		}
	}
	NormalizeBreeding(&w.BreedingWorld, now)
	if w.workspaceValid() && s.usable() {
		w.updateGridContacts(s, now, captured)
	} else {
		w.updateAmbientContacts(now, captured)
	}
	return true
}

func (s *stepWorkspace) density(w *AmbientWorld) *DensityField {
	const stride = WorldWidth + 1
	size := stride * (MaxFloor + 1)
	if len(s.prefix) != size {
		s.prefix = make([]uint32, size)
	}
	totals, g := s.prefix, s.grid
	if s.densityBase == nil {
		s.densityBase = make([]uint8, MaxFloor*WorldWidth)
		for x, d := range g.Depths {
			for y := 0; y < int(d); y++ {
				s.densityBase[y*WorldWidth+x] = 1
			}
		}
		monument := MonumentForDepths(&w.Depths)
		for y, row := range monument.Rows {
			for x, ch := range []rune(row) {
				if ch != ' ' {
					i := (monument.Y+y)*WorldWidth + WrapX(monument.X+x)
					s.densityBase[i] |= 2
				}
			}
		}
	}
	for y := 0; y < MaxFloor; y++ {
		var total uint32
		start, prev := y*WorldWidth, y*stride
		next := prev + stride
		owners, flags := (*[WorldWidth]uint16)(g.Owner[start:start+WorldWidth]), (*[WorldWidth]uint8)(g.Flags[start:start+WorldWidth])
		base := (*[WorldWidth]uint8)(s.densityBase[start : start+WorldWidth])
		before, out := (*[WorldWidth]uint32)(totals[prev+1:prev+stride]), (*[WorldWidth]uint32)(totals[next+1:next+stride])
		for x, owner := range owners {
			water := uint32(base[x])
			occupied := uint32(owner) | uint32(flags[x]&(FlagFood|FlagScenery)) | water>>1
			total += (water & 1) * (1 + ((occupied+65535)>>16)*densityScale)
			out[x] = before[x] + total
		}
	}
	s.densityField = DensityField{totals: totals, height: MaxFloor}
	return &s.densityField
}
func (w *AmbientWorld) updateGridContacts(s *stepWorkspace, now int64, captured map[string]bool) {
	if w.Contacts == nil {
		w.Contacts = map[string]*ContactState{}
	}
	w.ContactAt = now
	if s.maleCount == 0 || s.femaleCount == 0 {
		clear(w.Contacts)
		return
	}
	sex := s.sex
	clear(s.paired)
	if len(w.Breeding) > 0 || len(captured) > 0 {
		if len(s.sexScratch) != len(s.sex) {
			s.sexScratch = make([]uint8, len(s.sex))
		}
		copy(s.sexScratch, s.sex)
		sex = s.sexScratch
		for _, r := range w.Breeding {
			if r.Status == "active" {
				a, b := s.slots[r.Male], s.slots[r.Female]
				s.paired[a], s.paired[b] = true, true
				sex[a], sex[b] = 0, 0
			}
		}
		for id := range captured {
			sex[s.slots[id]] = 0
		}
	}
	// The four edges visited at their rounded midpoint cover all eight
	// neighbor directions. A candidate needs at least one uncrowded edge;
	// its canonical male/female glyph order decides the actual wait.
	var density *DensityField
	if w.Ambient {
		density = s.density(w)
	}
	g := s.grid
	if s.contactSeen == nil {
		s.contactSeen = map[uint32]bool{}
	}
	seen := s.contactSeen
	clear(seen)
	pairs := s.contactPairs[:0]
	add := func(a, b uint16) {
		if a == 0 || b == 0 || sex[a]^sex[b] != 3 {
			return
		}
		if sex[a] == 2 {
			a, b = b, a
		}
		key := uint32(a)<<16 | uint32(b)
		if !seen[key] {
			seen[key] = true
			pairs = append(pairs, key)
		}
	}
	if !s.contactBitsValid {
		s.rebuildContactBits()
	}
	for y := 0; y < MaxFloor; y++ {
		row := y * WorldWidth
		top, bottom := 0, 0
		if density != nil {
			top = max(0, y-EcoRadius) * (WorldWidth + 1)
			bottom = (min(density.height-1, y+EcoRadius) + 1) * (WorldWidth + 1)
		}
		for word := 0; word < 16; word++ {
			leftWord := word - 1
			shift := 63
			if leftWord < 0 {
				leftWord = 15
				shift = 39
			}
			m, f := s.contactBits[0][y][word], s.contactBits[1][y][word]
			ml, fl := m<<1|s.contactBits[0][y][leftWord]>>shift&1, f<<1|s.contactBits[1][y][leftWord]>>shift&1
			var mu, fu, mul, ful uint64
			if y > 0 {
				mu, fu = s.contactBits[0][y-1][word], s.contactBits[1][y-1][word]
				mul, ful = mu<<1|s.contactBits[0][y-1][leftWord]>>shift&1, fu<<1|s.contactBits[1][y-1][leftWord]>>shift&1
			}
			hits := m&(fl|fu|ful) | f&(ml|mu|mul) | ml&fu | fl&mu
			for hits != 0 {
				x := word*64 + bits.TrailingZeros64(hits)
				hits &= hits - 1
				if x >= WorldWidth {
					continue
				}
				i := row + x
				owner := g.Owner[i]
				left := x - 1
				if left < 0 {
					left = WorldWidth - 1
				}
				a := g.Owner[row+left]
				var b, c, d uint16
				if y > 0 {
					b = g.Owner[i-WorldWidth]
					c = g.Owner[row-WorldWidth+left]
					d = g.Owner[i-WorldWidth]
				}
				d = a
				if density != nil {
					if x >= EcoRadius && x < WorldWidth-EcoRadius {
						l, r := x-EcoRadius, x+EcoRadius+1
						totals := density.totals
						area := totals[bottom+r] - totals[top+r] - totals[bottom+l] + totals[top+l]
						if (area/densityScale)*5 >= (area%densityScale)*2 {
							continue
						}
					} else if !density.AllowsBreedingAt(x, y) {
						continue
					}
				}
				add(owner, a)
				if y > 0 {
					add(owner, b)
					if g.Flags[row+left]&FlagScenery == 0 && g.Flags[i-WorldWidth]&FlagScenery == 0 {
						add(owner, c)
					}
					if g.Flags[i]&FlagScenery == 0 && g.Flags[row-WorldWidth+left]&FlagScenery == 0 {
						add(b, d)
					}
				}
			}
		}
	}
	s.contactPairs = pairs
	if len(pairs) == 0 {
		clear(w.Contacts)
		return
	}
	if s.contactKeys == nil {
		s.contactKeys = map[uint32]string{}
	}
	candidates := s.contactCandidates[:0]
	for _, pair := range pairs {
		key := s.contactKeys[pair]
		if key == "" {
			if len(s.contactKeys) >= 8192 {
				clear(s.contactKeys)
			}
			key = s.names[pair>>16] + "|" + s.names[uint16(pair)]
			s.contactKeys[pair] = key
		}
		candidates = append(candidates, gridContactCandidate{pair, key})
	}
	s.contactCandidates = candidates
	if s.pairOrder {
		slices.SortFunc(candidates, func(a, b gridContactCandidate) int {
			if d := s.points[a.pair>>16].rank - s.points[b.pair>>16].rank; d != 0 {
				return d
			}
			return s.points[uint16(a.pair)].rank - s.points[uint16(b.pair)].rank
		})
	} else {
		slices.SortFunc(candidates, func(a, b gridContactCandidate) int { return w.compareID(a.key, b.key) })
	}
	if s.contactScratch == nil {
		s.contactScratch = make(map[string]*ContactState, len(pairs))
	}
	contacts := s.contactScratch
	for k, r := range contacts {
		if w.Contacts[k] != r && len(s.contactFree) < BondLimit {
			s.contactFree = append(s.contactFree, r)
		}
	}
	clear(contacts)
	for _, candidate := range candidates {
		pair := candidate.pair
		male, female := uint16(pair>>16), uint16(pair)
		if s.paired[male] || s.paired[female] {
			continue
		}
		m, f := s.fish[male], s.fish[female]
		mc, fc := s.bodies[male], s.bodies[female]
		wait := float64(ContactTimeMS)
		if density != nil {
			var p, q *CharCell
			var midX, midY int
			for _, cell := range s.glyphOrder[male] {
				px, py := int(m.X+m.Facing*cell.X), int(m.Y+cell.Y)
				for _, other := range s.glyphOrder[female] {
					qx, qy := int(f.X+f.Facing*other.X), int(f.Y+other.Y)
					dy := qy - py
					if abs(dy) > 1 {
						continue
					}
					dx := qx - px
					if dx > 1 || dx < -1 {
						dx = WrapX(dx+WorldWidth/2) - WorldWidth/2
					}
					if abs(dx) > 1 || dx == 0 && dy == 0 {
						continue
					}
					if dx != 0 && dy != 0 && (g.Flags[py*WorldWidth+WrapX(qx)]&FlagScenery != 0 || g.Flags[qy*WorldWidth+WrapX(px)]&FlagScenery != 0) {
						continue
					}
					p, q = cell, other
					midX, midY = WrapX(px+max(0, dx)), max(py, qy)
					break
				}
				if p != nil {
					break
				}
			}
			if p == nil || q == nil {
				continue
			}
			water, occupied := density.Counts(midX, midY)
			switch {
			case water == 0 || occupied*5 >= water*2:
				wait = math.Inf(1)
			case occupied*5 >= water:
				wait = 20000
			default:
				wait = 5000
			}
		}
		if math.IsInf(wait, 0) {
			continue
		}
		key := candidate.key
		since := now
		prior := w.Contacts[key]
		if prior != nil && now >= prior.LastAt && now-prior.LastAt <= WorldStepMS*2 {
			since = prior.Since
		}
		if float64(now-since) < wait {
			if prior == nil {
				if len(s.contactFree) > 0 {
					idx := len(s.contactFree) - 1
					prior = s.contactFree[idx]
					s.contactFree = s.contactFree[:idx]
					*prior = ContactState{Male: m.ID, Female: f.ID}
				} else {
					prior = &ContactState{Male: m.ID, Female: f.ID}
				}
			}
			prior.Since, prior.LastAt = since, now
			contacts[key] = prior
			continue
		}
		id := BreedingID(m.ID, f.ID, now)
		pose := PairPose{Male: BreedingPose{m.X, m.Y, m.Facing}, Female: BreedingPose{f.X, f.Y, f.Facing}}
		w.Breeding[id] = &BreedingRecord{ID: id, Male: m.ID, Female: f.ID, Started: now, Ends: now + BreedingTimeMS, At: now, Status: "active", Contact: ContactCells(*m, mc, *f, fc, s.occupancy.hasScenery, w.RulesV2), InitialPose: pose, Pose: pose}
		w.BreedingOrder = append(w.BreedingOrder, id)
		s.paired[male], s.paired[female] = true, true
		w.Dirty = true
	}
	for k, r := range contacts {
		if s.paired[s.slots[r.Male]] || s.paired[s.slots[r.Female]] {
			delete(contacts, k)
		}
	}
	s.contactScratch = w.Contacts
	w.Contacts = contacts
}
func (w *AmbientWorld) updateAmbientContacts(now int64, captured map[string]bool) {
	scenery := w.scenery(true)
	var density *DensityField
	var wait func(FishState, []*CharCell, FishState, []*CharCell, string) float64
	if w.Ambient {
		wait = func(m FishState, mc []*CharCell, f FishState, fc []*CharCell, first string) float64 {
			if density == nil {
				density = buildDensity(w, scenery)
			}
			hasScenery := func(x, y float64) bool { _, ok := scenery[fracKey(x, y)]; return ok }
			if first == "" {
				ids := ContactCells(m, mc, f, fc, hasScenery, w.RulesV2).Male
				if len(ids) > 0 {
					first = ids[0]
				}
			}
			for _, c := range mc {
				if c.ID != first {
					continue
				}
				var q *CharCell
				for _, d := range fc {
					x, y := CellPosition(f, *d)
					if Touching(m, []*CharCell{c}, x, y, hasScenery) && (q == nil || w.compareID(d.ID, q.ID) < 0) {
						q = d
					}
				}
				if q != nil {
					x, y := CellPosition(m, *c)
					a, b := CellPosition(f, *q)
					return ContactTime(density.Density((x+NearX(a, x))/2, (y+b)/2))
				}
			}
			return ContactTimeMS
		}
	}
	updateContacts(&w.BreedingWorld, now, captured, wait, scenery)
}
