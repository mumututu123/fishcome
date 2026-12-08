package sim

import (
	"math"
)

const (
	EcoRadius       = 15
	WeedMinLifeMS   = 72 * 3600000
	WeedLifeRangeMS = 48 * 3600000
	LooseLifeMS     = 75000
	SedimentGraceMS = 48 * 3600000
	densityScale    = 1024
)

type EcologyState struct {
	Version   int   `json:"version"`
	Activated int64 `json:"activated"`
	Legacy    bool  `json:"legacy"`
	Hour      int64 `json:"hour"`
}

func NewEcology(now int64, legacy bool) *EcologyState {
	return &EcologyState{1, now, legacy, now / HourMS}
}
func ValidEcology(s *EcologyState, now int64) bool {
	return s == nil || s.Version == 1 && s.Activated >= 0 && s.Activated <= now && s.Hour >= 0 && s.Hour <= now/HourMS
}
func MergeEcology(a, b *EcologyState) *EcologyState {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	return &EcologyState{1, min(a.Activated, b.Activated), a.Legacy || b.Legacy, max(a.Hour, b.Hour)}
}

// AmbientWorld shares the lifecycle state and ordered cell storage of the
// feeding/breeding phases. The clocks are independent checkpoint fields.
type AmbientWorld struct {
	BreedingWorld
	Life              *LifeState
	Legends           *LegendsState
	Tick              int64
	workspace         *stepWorkspace
	layoutRevision    uint64
	storyBatch        bool
	storyHeap         []string
	storyHeapReady    bool
	ID                string
	Roots             map[string]int64
	TerrainSeed       string
	Ambient           bool
	Ops               map[string]*Operation
	ArchivedLedger    map[string]int
	ArchivedOps       map[string]*Operation
	Chats             map[string]*ChatMessage
	ArchivedChats     map[string]bool
	ChatCells         map[string]bool
	ChatSources       map[string]*ChatMessage
	PendingChatGlyphs int
	NaturalScenes     map[string]bool
	Ecology           *EcologyState
	SeaweedHour       int64
	BubbleMinute      int64
	Bubbles           map[string]*Bubble
	Population        *PopulationState
	Rocks             map[string]*RockRecord
	FoodRevision      int
	Dirty             bool
}

func NewAmbientWorld(root string, now int64, ambient bool) *AmbientWorld {
	return &AmbientWorld{
		BreedingWorld: BreedingWorld{FeedingWorld: FeedingWorld{Depths: MakeTerrain(root, now).Depths, Fishes: map[string]*FishState{}, Cells: []*CharCell{}, Scenes: map[string]*SceneState{}, Participants: map[string]string{}}, Breeding: map[string]*BreedingRecord{}},
		ID:            root, Roots: map[string]int64{root: now}, TerrainSeed: root, Ambient: ambient, Ops: map[string]*InitialOp{},
		Tick:    now,
		Ecology: NewEcology(now, false), SeaweedHour: now / HourMS, BubbleMinute: now / MinuteMS, Bubbles: map[string]*Bubble{}, Population: NewPopulation(now), Rocks: map[string]*RockRecord{},
	}
}

type sceneryCell struct {
	cell    *CharCell
	scene   *SceneState
	natural bool
}

func (w *AmbientWorld) scenery(predators bool) map[FracKey]sceneryCell {
	if w.storyBatch && w.workspaceValid() {
		return w.workspace.scenery(w, predators)
	}
	m := map[FracKey]sceneryCell{}
	cells := w.Cells
	if w.workspaceValid() {
		cells = w.workspace.sceneCells
	}
	for _, c := range cells {
		if c.Kind == "scene" {
			if s := w.Scenes[c.Entity]; s != nil {
				m[fracKey(s.X+c.X, s.Y+c.Y)] = sceneryCell{c, s, w.NaturalScenes[s.ID]}
			}
		}
	}
	return PopulationScenery(w, m, predators)
}

func (w *AmbientWorld) transition(c *CharCell, kind, entity string, ev PathEvent) {
	transitionFeedingCell(c, kind, entity, ev, false, 0, 0)
	w.layoutRevision++
	w.Dirty = true
}
func (w *AmbientWorld) loose(c *CharCell, at int64, reason, id string) {
	c.Born, c.Fall, c.HasBorn, c.HasFall = at, 0, true, true
	w.transition(c, "food", "", PathEvent{ID: id, T: at, Reason: reason})
	w.FoodRevision++
}

type DensityField struct {
	totals   []uint32
	height   int
	openRows map[int][]uint16
}

func NewDensityField(w *AmbientWorld) *DensityField { return buildDensity(w, w.scenery(true)) }
func buildDensity(w *AmbientWorld, scenery map[FracKey]sceneryCell) *DensityField {
	height := 0
	for _, d := range w.Depths {
		height = max(height, int(d))
	}
	occupied := make([]bool, WorldWidth*height)
	mark := func(x, y float64) {
		if y >= 0 && y < float64(height) && isIntFloat(y) {
			idx := y*WorldWidth + WrapXFloat(x)
			if isIntFloat(idx) && idx >= 0 && idx < float64(len(occupied)) {
				occupied[int(idx)] = true
			}
		}
	}
	for p := range scenery {
		mark(p.X, p.Y)
	}
	for _, c := range w.Cells {
		switch c.Kind {
		case "food", "seaweed":
			mark(c.X, c.Y)
		case "fish":
			if f := w.Fishes[c.Entity]; f != nil {
				mark(CellPosition(*f, *c))
			}
		}
	}
	m := MonumentForDepths(&w.Depths)
	for dy, row := range m.Rows {
		for dx, ch := range []rune(row) {
			if ch != ' ' {
				mark(float64(m.X+dx), float64(m.Y+dy))
			}
		}
	}
	const stride = WorldWidth + 1
	d := &DensityField{totals: make([]uint32, stride*(height+1)), height: height}
	for y := 0; y < height; y++ {
		var row uint32
		for x := 0; x < WorldWidth; x++ {
			if y < int(w.Depths[x]) {
				row++
				if occupied[y*WorldWidth+x] {
					row += densityScale
				}
			}
			d.totals[(y+1)*stride+x+1] = d.totals[y*stride+x+1] + row
		}
	}
	return d
}
func (d *DensityField) area(x, y int) uint32 {
	x = WrapX(x)
	top, bottom := max(0, y-EcoRadius), min(d.height-1, y+EcoRadius)
	if top > bottom {
		return 0
	}
	const stride = WorldWidth + 1
	r := func(l, h int) uint32 {
		return d.totals[(bottom+1)*stride+h+1] - d.totals[top*stride+h+1] - d.totals[(bottom+1)*stride+l] + d.totals[top*stride+l]
	}
	left, right := x-EcoRadius, x+EcoRadius
	if left < 0 {
		return r(left+WorldWidth, WorldWidth-1) + r(0, right)
	}
	if right >= WorldWidth {
		return r(left, WorldWidth-1) + r(0, right-WorldWidth)
	}
	return r(left, right)
}
func (d *DensityField) Counts(x, y int) (water, occupied int) {
	a := d.area(x, y)
	return int(a % densityScale), int(a / densityScale)
}
func (d *DensityField) Density(x, y float64) float64 {
	w, o := d.Counts(int(math.Floor(x+.5)), int(math.Floor(y+.5)))
	if w == 0 {
		return 1
	}
	return float64(o) / float64(w)
}
func (d *DensityField) AllowsBreedingAt(x, y int) bool { w, o := d.Counts(x, y); return o*5 < w*2 }

// CrowdedRegion lazily builds a row prefix of breeding-permitted centers,
// so querying a body rectangle does not scan every potential contact.
func (d *DensityField) CrowdedRegion(minX, minY, maxX, maxY int) bool {
	if minY < 0 || maxY >= d.height {
		return false
	}
	if d.openRows == nil {
		d.openRows = map[int][]uint16{}
	}
	left := WrapX(minX)
	right := left + maxX - minX
	for y := minY; y <= maxY; y++ {
		row := d.openRows[y]
		if row == nil {
			row = make([]uint16, WorldWidth+1)
			for x := 0; x < WorldWidth; x++ {
				row[x+1] = row[x]
				if d.AllowsBreedingAt(x, y) {
					row[x+1]++
				}
			}
			d.openRows[y] = row
		}
		switch {
		case maxX-minX >= WorldWidth-1:
			if row[WorldWidth] != 0 {
				return false
			}
		case right < WorldWidth:
			if row[right+1] != row[left] {
				return false
			}
		default:
			if row[WorldWidth] != row[left] || row[right-WorldWidth+1] != 0 {
				return false
			}
		}
	}
	return true
}
func ContactTime(d float64) float64 {
	if d >= .4 {
		return math.Inf(1)
	}
	if d >= .2 {
		return 20000
	}
	return 5000
}
func GrowthChance(d float64) float64 {
	if d >= .4 {
		return 0
	}
	if d >= .2 {
		return .005
	}
	return .01
}
func WeedExpires(c *CharCell, s *EcologyState) int64 {
	ordinary := c.Created + WeedMinLifeMS + int64(HashString("weed-life:"+c.ID)%(WeedLifeRangeMS+1))
	grace := c.EcoGraceAt
	if grace == nil && s != nil && s.Legacy && c.Created < s.Activated {
		grace = &s.Activated
	}
	if grace != nil {
		ordinary = max(ordinary, *grace+24*HourMS+int64(HashString("weed-grace:"+c.ID)%(24*HourMS+1)))
	}
	return ordinary
}
func LooseWither(c *CharCell) bool {
	eat, wither := int64(math.MinInt64), int64(math.MinInt64)
	for _, ev := range c.Path {
		switch ev.Reason {
		case "eat":
			eat = max(eat, ev.T)
		case "wither-loose":
			wither = max(wither, ev.T)
		}
	}
	return wither > eat
}
func settleAt(c *CharCell) (int64, bool) {
	at, ok := int64(math.MinInt64), false
	for _, ev := range c.Path {
		if ev.Reason == "expire" {
			at = max(at, ev.T)
			ok = true
		}
	}
	return at, ok
}
func NaturalSediment(c *CharCell, ops map[string]*InitialOp) bool {
	if c.Kind != "scene" {
		return false
	}
	if _, ok := settleAt(c); !ok {
		return false
	}
	for _, op := range ops {
		if op.Kind == "sceneEdit" && op.Cell == c.ID {
			return false
		}
	}
	return true
}
func SettleWithering(w *AmbientWorld, now int64) {
	type cut struct {
		index int
		at    int64
	}
	dead := map[string][]cut{}
	cells := w.Cells
	if w.workspaceValid() {
		cells = w.workspace.foods
	}
	for _, c := range cells {
		if c.Kind == "seaweed" {
			at := WeedExpires(c, w.Ecology)
			if now < at {
				continue
			}
			if c.Wild != nil {
				dead[c.Entity] = append(dead[c.Entity], cut{c.Wild.Index, at})
			}
			w.transition(c, "burn", "", PathEvent{ID: "wither:" + c.ID, T: at, Reason: "wither"})
			w.FoodRevision++
		} else if c.Kind == "food" && LooseWither(c) && now >= c.Born+LooseLifeMS {
			w.transition(c, "burn", "", PathEvent{ID: "wither-dissolve:" + c.ID + ":" + stamp(c.Born), T: c.Born + LooseLifeMS, Reason: "wither-dissolve"})
		}
	}
	if len(dead) == 0 {
		return
	}
	for _, c := range cells {
		if c.Kind != "seaweed" || c.Wild == nil {
			continue
		}
		at := int64(math.MaxInt64)
		for _, cut := range dead[c.Entity] {
			if cut.index < c.Wild.Index {
				at = min(at, cut.at)
			}
		}
		if at == math.MaxInt64 {
			continue
		}
		w.loose(c, at, "wither-loose", "wither-loose:"+c.ID+":"+stamp(at))
		if now >= at+LooseLifeMS {
			w.transition(c, "burn", "", PathEvent{ID: "wither-dissolve:" + c.ID + ":" + stamp(at), T: at + LooseLifeMS, Reason: "wither-dissolve"})
		}
	}
}
func UpdateEcology(w *AmbientWorld, now int64) {
	if w.Ecology == nil {
		w.Ecology = NewEcology(now, false)
	}
	SettleWithering(w, now)
	hour := now / HourMS
	if hour <= w.Ecology.Hour {
		return
	}
	edited := map[string]bool{}
	for _, op := range w.Ops {
		if op.Kind == "sceneEdit" {
			edited[op.Cell] = true
		}
	}
	var density *DensityField
	remaining := map[string]bool{}
	for _, c := range w.Cells {
		if c.Kind != "scene" {
			continue
		}
		if !w.ChatCells[c.ID] && !edited[c.ID] {
			settled, ok := settleAt(c)
			s := w.Scenes[c.Entity]
			first := max(w.Ecology.Hour+1, (settled+SedimentGraceMS+HourMS-1)/HourMS)
			if ok && s != nil && first <= hour {
				if density == nil {
					density = NewDensityField(w)
				}
				prob := uint32(200)
				if density.Density(s.X+c.X, s.Y+c.Y) >= .4 {
					prob = 500
				}
				prefix := "weathering:" + c.ID + ":"
				seed := HashString(prefix)
				for h := first; h <= hour; h++ {
					if HashStringSeed(stamp(h), seed)%10000 < prob {
						w.transition(c, "burn", "", PathEvent{ID: prefix + stamp(h), T: h * HourMS, Reason: "weathering"})
						break
					}
				}
			}
		}
		if c.Kind == "scene" {
			remaining[c.Entity] = true
		}
	}
	for id := range w.Scenes {
		if !remaining[id] {
			delete(w.Scenes, id)
		}
	}
	w.Ecology.Hour = hour
}
