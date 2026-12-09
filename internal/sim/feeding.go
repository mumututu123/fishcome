package sim

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// Cells retain checkpoint insertion order (including burned cells). Each
// phase builds its occupancy from the current poses and cell ownership.
type FeedingWorld struct {
	// RulesV2 opts the native world into transport-2 behavior. Legacy shadow
	// replay deliberately keeps the zero value; the mode is not checkpoint data.
	// Select it before the first tick of a native v2 world.
	RulesV2            bool                   `json:"-"`
	Depths             [WorldWidth]uint8      `json:"-"`
	ArchivedLastMeals  map[string]int64       `json:"-"`
	ArchivedGrassMeals map[string]bool        `json:"-"`
	Fishes             map[string]*FishState  `json:"fishes"`
	Cells        []*CharCell            `json:"cells"`
	Scenes       map[string]*SceneState `json:"scenes"`
	Participants map[string]string      `json:"participants"`
}

func SightRadius(y float64) int {
	if y < 60 {
		return 20
	}
	return 10
}

// As in JS, keep the raw position; occupancy and deltaX wrap it at use.
func CellPosition(f FishState, c CharCell) (float64, float64) {
	return f.X + f.Facing*c.X, f.Y + c.Y
}

// The transport-2 tie-break is lexicographical UTF-8 byte order for both
// legacy localeCompare and legacy UTF-16 comparisons. Hashing is unchanged.
func ruleComparator(legacy func(string, string) int, rulesV2 ...bool) func(string, string) int {
	if len(rulesV2) > 0 && rulesV2[0] {
		return strings.Compare
	}
	return legacy
}

func (w *FeedingWorld) compareID(a, b string) int {
	if w.RulesV2 {
		return strings.Compare(a, b)
	}
	return compareFeedingID(a, b)
}

func (w *FeedingWorld) compareOrdinal(a, b string) int {
	if w.RulesV2 {
		return strings.Compare(a, b)
	}
	return compareUTF16(a, b)
}

// Legacy generated IDs are ASCII. Reproduce the default JS locale's
// punctuation/digit/letter order and lowercase-before-uppercase ties.
const feedingIDOrder = " _-,;:!?.'\"()[]{}@*/\\&#%`^+<=>|~$0123456789abcdefghijklmnopqrstuvwxyz"

var feedingIDRank = func() [128]int16 {
	var r [128]int16
	for i := range r {
		r[i] = -1
	}
	for i, c := range []byte(feedingIDOrder) {
		r[c] = int16(i)
	}
	return r
}()

func compareFeedingID(a, b string) int {
	if a == b {
		return 0
	}
	// Most simulation IDs consist entirely of lower-case ASCII. Preserve
	// locale punctuation and casing order without allocating rune slices.
	casingASCII := 0
	for i := 0; i < min(len(a), len(b)); i++ {
		x, y := a[i], b[i]
		if x >= 128 || y >= 128 {
			goto unicodeComparator
		}
		lx, ly := x, y
		if lx >= 'A' && lx <= 'Z' {
			lx += 32
		}
		if ly >= 'A' && ly <= 'Z' {
			ly += 32
		}
		if lx != ly {
			xi, yi := feedingIDRank[lx], feedingIDRank[ly]
			if xi >= 0 && yi >= 0 {
				return int(xi - yi)
			}
			return int(lx) - int(ly)
		}
		if casingASCII == 0 && x != y {
			if x == lx {
				casingASCII = -1
			} else {
				casingASCII = 1
			}
		}
	}
	if len(a) != len(b) {
		return len(a) - len(b)
	}
	return casingASCII
unicodeComparator:
	ar, br := []rune(a), []rune(b)
	casing := 0
	for i := 0; i < min(len(ar), len(br)); i++ {
		x, y := unicode.ToLower(ar[i]), unicode.ToLower(br[i])
		if x != y {
			xi, yi := strings.IndexRune(feedingIDOrder, x), strings.IndexRune(feedingIDOrder, y)
			if xi >= 0 && yi >= 0 {
				return xi - yi
			}
			return int(x) - int(y)
		}
		if casing == 0 && ar[i] != br[i] {
			if ar[i] == x {
				casing = -1
			} else {
				casing = 1
			}
		}
	}
	if len(ar) != len(br) {
		return len(ar) - len(br)
	}
	return casing
}

type foodBin struct{ x, y int }
type foodView func(x, y float64, radius int) []*CharCell

func FoodSight(edible []*CharCell) foodView {
	if len(edible) == 0 {
		return nil
	}
	const width = WorldWidth / 10
	bins, views := make(map[foodBin][]*CharCell), make(map[foodBin][]*CharCell)
	for _, food := range edible {
		bin := foodBin{int(math.Floor(WrapXFloat(food.X) / 10)), int(math.Floor(food.Y / 10))}
		bins[bin] = append(bins[bin], food)
	}
	return func(x, y float64, radius int) []*CharCell {
		bin := foodBin{int(math.Floor(x / 10)), int(math.Floor(y / 10))}
		if view, ok := views[bin]; ok {
			return view
		}
		var view []*CharCell
		reach := radius / 10
		for i := bin.x - reach; i <= bin.x+reach; i++ {
			for j := bin.y - reach; j <= bin.y+reach; j++ {
				view = append(view, bins[foodBin{(i%width + width) % width, j}]...)
			}
		}
		views[bin] = view
		return view
	}
}

type cellBounds struct{ minX, maxX, minY, maxY float64 }

func feedingBounds(cells []*CharCell) cellBounds {
	if len(cells) == 0 {
		return cellBounds{}
	}
	b := cellBounds{cells[0].X, cells[0].X, cells[0].Y, cells[0].Y}
	for _, c := range cells[1:] {
		b.minX, b.maxX = min(b.minX, c.X), max(b.maxX, c.X)
		b.minY, b.maxY = min(b.minY, c.Y), max(b.maxY, c.Y)
	}
	return b
}

// ChooseFoodDirection returns false when the caller should use its normal
// swimming intention. Cooldown and any pair eligibility are supplied upstream.
func ChooseFoodDirection(f FishState, body []*CharCell, foodsNear foodView, canEat bool, needsRemedy func(string) bool, rulesV2 ...bool) (dx, dy int, found bool) {
	if foodsNear == nil || !canEat {
		return 0, 0, false
	}
	b := feedingBounds(body)
	midX, midY := f.X+f.Facing*(b.minX+b.maxX)/2, f.Y+(b.minY+b.maxY)/2
	remedy := needsRemedy != nil && needsRemedy(f.ID)
	var best *CharCell
	var distance float64
	for _, eye := range body {
		if !IsEyeGlyph(eye.Ch) {
			continue
		}
		x, y := CellPosition(f, *eye)
		radius := SightRadius(y)
		for _, food := range foodsNear(x, y, radius) {
			if food == best || max(math.Abs(DeltaX(food.X, x)), math.Abs(food.Y-y)) > float64(radius) {
				continue
			}
			next := math.Abs(DeltaX(food.X, midX)) + math.Abs(food.Y-midY)
			if best != nil {
				if remedy && (food.Ch == "乐") != (best.Ch == "乐") {
					if food.Ch != "乐" {
						continue
					}
				} else if next > distance || next == distance && ruleComparator(compareFeedingID, rulesV2...)(food.ID, best.ID) >= 0 {
					continue
				}
			}
			best, distance = food, next
		}
	}
	if best == nil {
		return 0, 0, false
	}
	return feedingSign(DeltaX(best.X, midX)), feedingSign(best.Y - midY), true
}

func feedingSign(n float64) int {
	if n < 0 {
		return -1
	}
	if n > 0 {
		return 1
	}
	return 0
}

func Touching(f FishState, body []*CharCell, foodX, foodY float64, hasScenery func(x, y float64) bool) bool {
	for _, c := range body {
		x, y := CellPosition(f, *c)
		dx, dy := math.Abs(DeltaX(foodX, x)), math.Abs(foodY-y)
		if dx <= 1 && dy <= 1 && (dx != 0 || dy != 0) &&
			!(dx != 0 && dy != 0 && hasScenery != nil && (hasScenery(x, foodY) || hasScenery(foodX, y))) {
			return true
		}
	}
	return false
}

var feedingNeighbors = [...]FracKey{{-1, -1}, {-1, 0}, {-1, 1}, {0, -1}, {0, 1}, {1, -1}, {1, 0}, {1, 1}}
var contourNeighbors = [...]FracKey{{1, 0}, {-1, 0}, {0, 1}, {0, -1}}

func feedingGroups(cells []*CharCell) map[string][]*CharCell {
	groups := make(map[string][]*CharCell)
	for _, c := range cells {
		if c.Kind == "fish" {
			groups[c.Entity] = append(groups[c.Entity], c)
		}
	}
	return groups
}

type feedingOccupancy struct {
	groups    map[string][]*CharCell
	fish      map[feedingOwnerKey][]string
	scenery   map[FracKey]string
	workspace *stepWorkspace
}

// MovementGrid keeps integer slots and legacy fractional world keys in
// separate tables, even when floating-point wrapping aliases their x values.
type feedingOwnerKey struct {
	index int
	frac  FracKey
}

func feedingFishKey(x, y float64) feedingOwnerKey {
	if i := gridIndex(x, y); i >= 0 {
		return feedingOwnerKey{index: i}
	}
	return feedingOwnerKey{index: -1, frac: fracKey(x, y)}
}

func indexFeeding(w *FeedingWorld) *feedingOccupancy {
	o := &feedingOccupancy{groups: feedingGroups(w.Cells), fish: make(map[feedingOwnerKey][]string), scenery: make(map[FracKey]string)}
	for _, c := range w.Cells {
		switch c.Kind {
		case "fish":
			if f := w.Fishes[c.Entity]; f != nil {
				x, y := CellPosition(*f, *c)
				o.addFish(x, y, c.Entity)
			}
		case "scene":
			if scene := w.Scenes[c.Entity]; scene != nil {
				o.scenery[fracKey(scene.X+c.X, scene.Y+c.Y)] = scene.ID
			}
		}
	}
	return o
}

func (o *feedingOccupancy) owners(k feedingOwnerKey) []string {
	if o.workspace == nil {
		return o.fish[k]
	}
	s := o.workspace
	if k.index < 0 {
		return nil
	}
	slot := s.grid.Owner[k.index]
	if slot == 0 {
		return nil
	}
	if slot == OwnerOverlap {
		var r []string
		for _, i := range s.grid.Overlaps[k.index] {
			r = append(r, s.swimmers.ID[i])
		}
		return r
	}
	return s.names[slot : slot+1]
}

func (o *feedingOccupancy) addFish(x, y float64, id string) {
	if o.workspace != nil {
		o.workspace.grid.AddOwner(x, y, o.workspace.slots[id])
		return
	}
	k := feedingFishKey(x, y)
	if !slices.Contains(o.fish[k], id) {
		o.fish[k] = append(o.fish[k], id)
	}
}

func (o *feedingOccupancy) hasScenery(x, y float64) bool {
	_, ok := o.scenery[fracKey(x, y)]
	return ok
}

func (o *feedingOccupancy) contact(w *FeedingWorld, food *CharCell, now int64, eligible func(string) bool) []string {
	if o.hasScenery(food.X, food.Y) {
		return nil
	}
	center := o.owners(feedingFishKey(food.X, food.Y))
	var ids []string
	for _, n := range feedingNeighbors {
		for _, id := range o.owners(feedingFishKey(food.X+n.X, food.Y+n.Y)) {
			if slices.Contains(ids, id) || slices.Contains(center, id) || eligible != nil && !eligible(id) {
				continue
			}
			f := w.Fishes[id]
			if f != nil && FeedingStatus(*f, now, nil).CanEat && Touching(*f, o.groups[id], food.X, food.Y, o.hasScenery) {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

// ApplyMealClaims restores FishState.LastMealAt from cell.Path eat events and
// existing lastFed/lastMealAt fields, matching www/engine.js applyMealClaims().
func ApplyMealClaims(w *FeedingWorld) {
	recorded := make(map[string]int64, len(w.ArchivedLastMeals))
	for id, at := range w.ArchivedLastMeals {
		recorded[id] = at
	}
	for _, c := range w.Cells {
		for _, ev := range c.Path {
			if ev.Reason != "eat" || ev.Target == "" {
				continue
			}
			if prev, ok := recorded[ev.Target]; !ok || ev.T > prev {
				recorded[ev.Target] = ev.T
			}
		}
	}
	for id, f := range w.Fishes {
		var recPtr *int64
		if t, ok := recorded[id]; ok {
			recPtr = &t
		}
		if latest, ok := LastMealAt(*f, recPtr); ok {
			f.LastMealAt, f.HasLastMealAt = latest, true
		}
	}
}

// FoodContacts excludes captured/ineligible fish through the optional predicate.
func FoodContacts(w *FeedingWorld, food *CharCell, now int64, eligible func(string) bool) []string {
	ApplyMealClaims(w)
	return indexFeeding(w).contact(w, food, now, eligible)
}

func compareFood(a, b *CharCell) int { return (&FeedingWorld{}).compareFood(a, b) }

func (w *FeedingWorld) compareFood(a, b *CharCell) int {
	at, bt := a.Born, b.Born
	if a.Kind == "seaweed" && at == 0 && !a.HasBorn {
		at = a.Created
	}
	if b.Kind == "seaweed" && bt == 0 && !b.HasBorn {
		bt = b.Created
	}
	if at < bt {
		return -1
	}
	if at > bt {
		return 1
	}
	return w.compareID(a.ID, b.ID)
}

func floorAt(depths *[WorldWidth]uint8, x float64) float64 {
	return float64(depths[int(WrapXFloat(x))])
}

func transitionFeedingCell(c *CharCell, kind, entity string, event PathEvent, positioned bool, x, y float64) {
	c.Kind, c.Entity = kind, entity
	event.Target = entity
	if positioned {
		c.X, c.Y = x, y
		event.X, event.Y = &x, &y
	}
	c.Path = append(c.Path, event)
}

// StepFood advances loose food, then returns the ordered surviving edible
// foods and seaweed (the same list to use for sight and post-motion eating).
func StepFood(w *FeedingWorld, now int64, dt float64, eligible func(string) bool) []*CharCell {
	ApplyMealClaims(w)
	return stepFoodIndexed(w, now, dt, eligible, indexFeeding(w), w.Cells)
}
func stepFoodIndexed(w *FeedingWorld, now int64, dt float64, eligible func(string) bool, o *feedingOccupancy, cells []*CharCell) []*CharCell {
	var foods, weeds []*CharCell
	if o.workspace != nil {
		foods = o.workspace.foodScratch[:0]
		weeds = o.workspace.weedScratch[:0]
	}
	positions := make(map[FracKey]int)
	for _, c := range cells {
		switch c.Kind {
		case "food":
			foods = append(foods, c)
			positions[fracKey(c.X, c.Y)]++
		case "seaweed":
			weeds = append(weeds, c)
		}
	}
	slices.SortStableFunc(foods, w.compareFood)
	leave := func(k FracKey) {
		if positions[k] <= 1 {
			delete(positions, k)
		} else {
			positions[k]--
		}
	}
	for _, c := range foods {
		age := now - c.Born
		if age >= FoodLifeMS && o.hasScenery(c.X, c.Y) {
			// Preserve the legacy radius, left-to-right and up-before-down
			// search for a free, supported cell.
			found := false
			maxRadius := WorldDepth + WorldWidth
			if w.RulesV2 {
				maxRadius = 32
			}
			for r := 1; r <= maxRadius && !found; r++ {
				for dx := -r; dx <= r && !found; dx++ {
					dy := r - abs(dx)
					for _, sy := range [2]int{-dy, dy} {
						x, y := WrapXFloat(c.X+float64(dx)), c.Y+float64(sy)
						k := fracKey(x, y)
						if WaterAt(&w.Depths, x, y) && !o.hasScenery(x, y) && len(o.owners(feedingFishKey(x, y))) == 0 && positions[k] == 0 &&
							(y == floorAt(&w.Depths, x)-1 || o.hasScenery(x, y+1)) {
							leave(fracKey(c.X, c.Y))
							c.X, c.Y, c.MoveAt = x, y, now
							positions[k]++
							found = true
							break
						}
						if dy == 0 {
							break
						}
					}
				}
			}
		}
		x, y := c.X, c.Y
		floor := floorAt(&w.Depths, x)
		below := fracKey(x, y+1)
		blocked := y >= floor-1 || o.hasScenery(x, y+1)
		eatContact := age < FoodLifeMS && len(o.contact(w, c, now, eligible)) != 0
		if age >= FoodLifeMS && blocked && len(o.owners(feedingFishKey(x, y))) == 0 && !o.hasScenery(x, y) {
			leave(fracKey(x, y))
			id := o.scenery[below]
			scene := w.Scenes[id]
			if scene == nil {
				id = "deposit:" + c.ID + ":" + strconv.Itoa(len(c.Path))
				nick := w.Participants[c.Payer]
				if nick == "" {
					nick = "自然沉积"
				}
				if w.Scenes == nil {
					w.Scenes = make(map[string]*SceneState)
				}
				scene = w.Scenes[id]
				if scene == nil {
					scene = &SceneState{ID: id, Actor: c.Payer, Nick: nick, X: x, Y: y, PosAt: now, PoseID: id}
					w.Scenes[id] = scene
				}
			}
			transitionFeedingCell(c, "scene", id, PathEvent{ID: "settle:" + c.ID + ":" + strconv.Itoa(len(c.Path)), T: c.Born + FoodLifeMS, Reason: "expire"}, true, DeltaX(x, scene.X), y-scene.Y)
			o.scenery[fracKey(x, y)] = id
			continue
		}
		fall := 0.0
		if !blocked && !eatContact && len(o.owners(feedingFishKey(x, y+1))) == 0 && positions[below] == 0 {
			fall = c.Fall + dt*WorldDepth/300
		}
		for fall >= 1 && y+1 < floor && !o.hasScenery(x, y+1) && len(o.owners(feedingFishKey(x, y+1))) == 0 && positions[fracKey(x, y+1)] == 0 {
			leave(fracKey(x, y))
			y++
			fall--
			positions[fracKey(x, y)]++
		}
		c.Y, c.Fall, c.HasFall, c.MoveAt = y, fall, true, now
	}
	var edible []*CharCell
	if o.workspace != nil {
		edible = o.workspace.edibleScratch[:0]
	} else {
		edible = make([]*CharCell, 0, len(foods)+len(weeds))
	}
	for _, c := range foods {
		if c.Kind == "food" && now-c.Born < FoodLifeMS {
			edible = append(edible, c)
		}
	}
	edible = append(edible, weeds...)
	if len(weeds) > 0 {
		slices.SortStableFunc(edible, w.compareFood)
	}
	if o.workspace != nil {
		o.workspace.foodScratch, o.workspace.weedScratch, o.workspace.edibleScratch = foods, weeds, edible
	}
	return edible
}

func ResolveEating(w *FeedingWorld, edible []*CharCell, now int64, eligible func(string) bool) {
	resolveEating(w, edible, now, eligible, nil)
}
func resolveEating(w *FeedingWorld, edible []*CharCell, now int64, eligible func(string) bool, ambient *AmbientWorld) {
	ApplyMealClaims(w)
	resolveEatingIndexed(w, edible, now, eligible, ambient, indexFeeding(w))
}
func resolveEatingIndexed(w *FeedingWorld, edible []*CharCell, now int64, eligible func(string) bool, ambient *AmbientWorld, o *feedingOccupancy) {
	if len(edible) == 0 {
		return
	}
	pastMeals, pastGrass := map[string]bool{}, map[string]bool{}
	if ambient != nil {
		if o.workspace == nil {
			for k, s := range PopulationScenery(ambient, nil, true) {
				o.scenery[k] = s.scene.ID
			}
		}
		if o.workspace != nil {
			pastMeals, pastGrass = o.workspace.pastMeals, o.workspace.pastGrass
		} else {
			for id := range w.ArchivedLastMeals {
				pastMeals[id] = true
			}
			for id := range w.ArchivedGrassMeals {
				pastGrass[id] = true
			}
			for _, c := range w.Cells {
				for _, p := range c.Path {
					if p.Reason == "eat" {
						pastMeals[p.Target] = true
						if c.Wild != nil {
							pastGrass[p.Target] = true
						}
					}
				}
			}
		}
	}
	ordered := edible
	if o.workspace == nil {
		ordered = slices.Clone(edible)
		slices.SortStableFunc(ordered, w.compareFood)
	}
	for _, food := range ordered {
		if food.Kind != "food" && food.Kind != "seaweed" || food.Kind == "food" && now-food.Born >= FoodLifeMS ||
			!WaterAt(&w.Depths, food.X, food.Y) || len(o.owners(feedingFishKey(food.X, food.Y))) > 0 {
			continue
		}
		candidates := o.contact(w, food, now, eligible)
		slices.SortStableFunc(candidates, func(a, b string) int {
			if d := len(o.groups[b]) - len(o.groups[a]); d != 0 {
				return d
			}
			ha, hb := HashString(food.ID+":"+a), HashString(food.ID+":"+b)
			if ha > hb {
				return -1
			}
			if ha < hb {
				return 1
			}
			return w.compareID(a, b)
		})
		if len(candidates) == 0 {
			continue
		}
		id := candidates[0]
		grass := food.Kind == "seaweed"
		f := w.Fishes[id]
		o.addFish(food.X, food.Y, id)
		transitionFeedingCell(food, "fish", id, PathEvent{
			ID: "eat:" + food.ID + ":" + strconv.Itoa(len(food.Path)), T: now, Reason: "eat", Rank: len(o.groups[id]),
		}, true, DeltaX(food.X, f.X)*f.Facing, food.Y-f.Y)
		o.groups[id] = append(o.groups[id], food)
		f.LastFed, f.LastMealAt, f.HasLastMealAt, f.HungerAt = now, now, true, now+DayMS
		if ambient != nil {
			ambient.FoodRevision++
			ambient.Dirty = true
			if ambient.Life != nil {
				if grass && !pastGrass[id] {
					RecordStory(ambient, "grass", id, now, Story{})
				} else if !grass && !pastMeals[id] {
					RecordStory(ambient, "meal", id, now, Story{})
				}
				pastMeals[id] = true
				if grass {
					pastGrass[id] = true
				}
			}
			CureFish(ambient, id, food, now)
			if food.Ghost != nil {
				if s := LegendSchedule(ambient.Roots, food.Ghost.Seed, food.Ghost.Slot); s != nil {
					legendStory(ambient, "shipMeal", id, now, s)
				}
			}
		}
	}
}

// Step A deliberately retains the current engine's eight-neighbor components
// and wrapped key semantics. Only the exterior flood fill uses four neighbors.
func Components(cells []*CharCell) [][]*CharCell {
	remaining := make(map[FracKey]*CharCell, len(cells))
	for _, c := range cells {
		remaining[fracKey(c.X, c.Y)] = c
	}
	var groups [][]*CharCell
	for _, c := range cells {
		k := fracKey(c.X, c.Y)
		start := remaining[k]
		if start == nil {
			continue
		}
		delete(remaining, k)
		group := []*CharCell{start}
		for i := 0; i < len(group); i++ {
			for _, n := range feedingNeighbors {
				k := fracKey(group[i].X+n.X, group[i].Y+n.Y)
				if next := remaining[k]; next != nil {
					group = append(group, next)
					delete(remaining, k)
				}
			}
		}
		groups = append(groups, group)
	}
	return groups
}

func LossContour(cells []*CharCell) []*CharCell {
	b := feedingBounds(cells)
	occupied := make(map[FracKey]bool, len(cells))
	for _, c := range cells {
		occupied[FracKey{c.X, c.Y}] = true
	}
	start := FracKey{b.minX - 1, b.minY - 1}
	outside := map[FracKey]bool{start: true}
	queue := []FracKey{start}
	for i := 0; i < len(queue); i++ {
		for _, n := range contourNeighbors {
			p := FracKey{queue[i].X + n.X, queue[i].Y + n.Y}
			if p.X < b.minX-1 || p.X > b.maxX+1 || p.Y < b.minY-1 || p.Y > b.maxY+1 || occupied[p] || outside[p] {
				continue
			}
			outside[p] = true
			queue = append(queue, p)
		}
	}
	var rim []*CharCell
	for _, c := range cells {
		for _, n := range feedingNeighbors {
			if outside[FracKey{c.X + n.X, c.Y + n.Y}] {
				rim = append(rim, c)
				break
			}
		}
	}
	return rim
}

func withoutCell(cells []*CharCell, removed *CharCell) []*CharCell {
	remaining := make([]*CharCell, 0, len(cells))
	for _, c := range cells {
		if c != removed {
			remaining = append(remaining, c)
		}
	}
	return remaining
}

// nil means no additional loss; an empty non-nil set means the fish dies.
func SurvivingFragment(cells []*CharCell, removed *CharCell, eventID string, rulesV2 ...bool) map[string]bool {
	remaining := withoutCell(cells, removed)
	parts := Components(remaining)
	if len(parts) == 1 && len(parts[0]) == len(remaining) && len(remaining) >= 2 {
		return nil
	}
	score := func(part []*CharCell) uint32 {
		first := part[0].ID
		for _, c := range part[1:] {
			if ruleComparator(compareUTF16, rulesV2...)(c.ID, first) < 0 {
				first = c.ID
			}
		}
		return HashString(eventID + ":" + first)
	}
	var best []*CharCell
	for _, part := range parts {
		if len(part) > len(best) || len(part) == len(best) && score(part) < score(best) {
			best = part
		}
	}
	kept := make(map[string]bool)
	if len(best) >= 2 {
		for _, c := range best {
			kept[c.ID] = true
		}
	}
	return kept
}

func Starve(w *FeedingWorld, id string, at int64, selectedID string, illness bool) {
	if w.Fishes[id] == nil {
		return
	}
	var cells []*CharCell
	for _, c := range w.Cells {
		if c.Kind == "fish" && c.Entity == id {
			cells = append(cells, c)
		}
	}
	starveWithCells(w, id, at, selectedID, illness, cells)
}

func starveWithCells(w *FeedingWorld, id string, at int64, selectedID string, illness bool, cells []*CharCell) bool {
	f := w.Fishes[id]
	if f == nil {
		return false
	}
	if len(cells) < 2 {
		return false
	}
	var rim []*CharCell
	if illness {
		for _, c := range cells {
			if len(Components(withoutCell(cells, c))) == 1 {
				rim = append(rim, c)
			}
		}
	}
	if len(rim) == 0 {
		rim = LossContour(cells)
	}
	stamp := strconv.FormatInt(at, 10)
	prefix := HashString(id + ":" + stamp + ":")
	var removed *CharCell
	var best uint32
	for _, c := range rim {
		if c.ID == selectedID {
			removed = c
			break
		}
		score := HashStringSeed(c.ID, prefix)
		if removed == nil || score < best || score == best && w.compareID(c.ID, removed.ID) < 0 {
			removed, best = c, score
		}
	}
	if removed == nil {
		return false
	}
	loss := PathEvent{ID: "hunger:" + id + ":" + stamp, T: at, Reason: "starve"}
	if illness {
		loss.ID, loss.Reason, loss.Fish, loss.Cause = "illness:"+id+":"+stamp, "ecoDissolve", id, "depression"
	}
	transitionFeedingCell(removed, "burn", "", loss, false, 0, 0)
	kept := SurvivingFragment(cells, removed, loss.ID, w.RulesV2)
	if kept != nil {
		for _, c := range cells {
			if c == removed || kept[c.ID] {
				continue
			}
			if illness {
				transitionFeedingCell(c, "burn", "", loss, false, 0, 0)
			} else {
				x, y := CellPosition(*f, *c)
				c.Born, c.Fall, c.HasBorn, c.HasFall = at, 0, true, true
				transitionFeedingCell(c, "food", "", PathEvent{ID: loss.ID, T: at, Reason: "shed"}, true, WrapXFloat(x), y)
			}
		}
	}
	if kept != nil && len(kept) == 0 {
		delete(w.Fishes, id)
	} else if !illness {
		f.HungerAt = at + DayMS
	}
	return true
}
