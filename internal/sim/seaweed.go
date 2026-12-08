package sim

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
)

const HourMS = 3600000

var SeaweedGreens = [...]string{"#3d9854", "#48aa5d", "#55bc68", "#66cb74", "#79da84", "#92e59a"}

type WildCell struct {
	Source string  `json:"source"`
	Hour   int64   `json:"hour"`
	Plant  string  `json:"plant"`
	Index  int     `json:"index"`
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Origin string  `json:"origin,omitempty"`
}

func GrowthRoll(source string, hour int64) bool {
	return HashString("seaweed-roll:"+source+":"+stamp(hour))%10000 < 100
}
func WeedID(source string, hour int64) string {
	return fmt.Sprintf("seaweed:%d:%x-%x", hour, HashString(source), HashString("id:"+source))
}
func ValidWildCell(c *CharCell, roots map[string]int64) bool {
	if c == nil || c.Wild == nil || c.Path == nil {
		return false
	}
	v := c.Wild
	glyph := "草"
	for _, e := range c.Path {
		if e.Reason == "birth" {
			if e.Before != glyph {
				return false
			}
			glyph = e.After
		}
	}
	switch c.Kind {
	case "seaweed", "fish", "food", "scene", "burn":
	default:
		return false
	}
	if c.Kind != "scene" && c.Kind != "burn" && c.Ch != glyph {
		return false
	}
	if v.Origin != "" {
		return ValidInitialWeed(c, roots)
	}
	return (strings.HasPrefix(v.Source, "floor:") || strings.HasPrefix(v.Source, "cell:") || strings.HasPrefix(v.Source, "tip:")) &&
		v.Hour >= 0 && c.ID == WeedID(v.Source, v.Hour) && GrowthRoll(v.Source, v.Hour) && strings.HasPrefix(v.Plant, "seaweed:") &&
		v.Index >= 0 && v.Index < 120 && isIntFloat(v.X) && isIntFloat(v.Y) && v.X >= 0 && v.X < WorldWidth && v.Y >= 0 && v.Y < 120 &&
		(c.Kind == "scene" || c.Kind == "burn" || c.Color == SeaweedGreens[HashString(c.ID)%6]) &&
		c.Payer == "" && c.Created == v.Hour*HourMS && (c.Kind != "seaweed" || c.Entity == v.Plant && len(c.Path) == 0) && (v.Index != 0 || v.Plant == c.ID)
}

type weedGroup struct {
	id    string
	cells []*CharCell
}

func weedGroups(cells []*CharCell, rulesV2 ...bool) []weedGroup {
	var groups []weedGroup
	index := map[string]int{}
	for _, c := range cells {
		if c.Kind != "seaweed" || c.Wild == nil {
			continue
		}
		i, ok := index[c.Entity]
		if !ok {
			i = len(groups)
			index[c.Entity] = i
			groups = append(groups, weedGroup{id: c.Entity})
		}
		groups[i].cells = append(groups[i].cells, c)
	}
	for _, g := range groups {
		slices.SortStableFunc(g.cells, func(a, b *CharCell) int {
			if d := a.Wild.Index - b.Wild.Index; d != 0 {
				return d
			}
			return ruleComparator(compareFeedingID, rulesV2...)(a.ID, b.ID)
		})
	}
	return groups
}

func plantObstacles(w *AmbientWorld) map[FracKey]bool {
	blocked := map[FracKey]bool{}
	for _, c := range w.Cells {
		if c.Kind == "food" || c.Kind == "seaweed" {
			blocked[fracKey(c.X, c.Y)] = true
		}
	}
	m := MonumentForDepths(&w.Depths)
	for dy, row := range m.Rows {
		for dx, ch := range []rune(row) {
			if ch != ' ' {
				blocked[FracKey{float64(m.X + dx), float64(m.Y + dy)}] = true
			}
		}
	}
	return blocked
}

type weedSource struct {
	id, plant string
	x, y      float64
	created   int64
	index     int
	seed      uint32
}

func sourceSeed(id string) uint32 { return HashString("seaweed-roll:" + id + ":") }
func UpdateSeaweed(w *AmbientWorld, now int64) {
	current := now / HourMS
	var groups []weedGroup
	if w.workspaceValid() {
		groups = w.workspace.weedGroups
	} else {
		groups = weedGroups(w.Cells, w.RulesV2)
	}
	growing := w.SeaweedHour < current
	if !growing && len(groups) == 0 {
		return
	}
	scenery := w.scenery(true)
	var occupied *feedingOccupancy
	var blocked map[FracKey]bool
	fits := func(x, y float64) bool {
		if !WaterAt(&w.Depths, x, y) {
			return false
		}
		k := fracKey(x, y)
		if v, ok := blocked[k]; ok {
			return !v
		}
		if _, ok := scenery[k]; ok {
			return false
		}
		if occupied == nil {
			if w.workspaceValid() && w.workspace.usable() {
				occupied = &w.workspace.occupancy
			} else {
				occupied = indexFeeding(&w.FeedingWorld)
			}
		}
		return len(occupied.owners(feedingFishKey(x, y))) == 0
	}
	var density *DensityField
	if w.Ambient && growing {
		density = buildDensity(w, scenery)
	}
	byID := map[string]*CharCell{}
	scenes := w.Cells
	if !growing && w.workspaceValid() {
		scenes = w.workspace.sceneCells
	}
	for _, c := range scenes {
		if growing || c.Kind == "scene" {
			byID[c.ID] = c
		}
	}
	adjacent := func(x, y, a, b float64) bool { return max(math.Abs(DeltaX(x, a)), math.Abs(y-b)) == 1 }
	for _, g := range groups {
		root := g.cells[0]
		source := root.Wild.Source
		connected := false
		if root.Wild.Index == 0 {
			if strings.HasPrefix(source, "floor:") {
				x, err := strconv.Atoi(source[6:])
				connected = err == nil && adjacent(root.X, root.Y, float64(x), floorAt(&w.Depths, float64(x))) && WaterAt(&w.Depths, root.X, root.Y)
			} else if strings.HasPrefix(source, "cell:") {
				if s := byID[source[5:]]; s != nil && s.Kind == "scene" {
					if scene := w.Scenes[s.Entity]; scene != nil {
						connected = adjacent(root.X, root.Y, scene.X+s.X, scene.Y+s.Y)
					}
				}
			}
		}
		for i, c := range g.cells {
			if i > 0 {
				prev := g.cells[i-1]
				if c.Wild.Index != prev.Wild.Index+1 || !adjacent(c.X, c.Y, prev.X, prev.Y) {
					connected = false
				}
			}
			if _, ok := scenery[fracKey(c.X, c.Y)]; ok {
				connected = false
			}
			if !connected {
				w.loose(c, now, "uproot", "uproot:"+c.ID)
			}
		}
	}
	if growing {
		blocked = plantObstacles(w)
		base := make([]weedSource, 0, WorldWidth+len(scenery))
		for x := 0; x < WorldWidth; x++ {
			id := "floor:" + itoa(x)
			base = append(base, weedSource{id: id, x: float64(x), y: float64(w.Depths[x]), seed: sourceSeed(id)})
		}
		for _, s := range scenery {
			if !s.natural {
				id := "cell:" + s.cell.ID
				base = append(base, weedSource{id: id, x: s.scene.X + s.cell.X, y: s.scene.Y + s.cell.Y, created: max(s.cell.Created, s.scene.PosAt), seed: sourceSeed(id)})
			}
		}
		// Source IDs contain only the fixed prefixes and ASCII generated IDs.
		// Static sources are sorted once, then merged with the current tips.
		compare := func(a, b weedSource) int { return w.compareID(a.id, b.id) }
		slices.SortFunc(base, compare)
		// A successful sprout changes exactly one tip. Keep that index
		// incrementally instead of regrouping every historical cell per hour.
		var tipSources, trials []weedSource
		tipIndex := map[string]int{}
		setTip := func(c *CharCell) {
			id := "tip:" + c.ID
			source := weedSource{id: id, plant: c.Entity, x: c.X, y: c.Y, created: c.Created, index: c.Wild.Index + 1, seed: sourceSeed(id)}
			if i, ok := tipIndex[c.Entity]; ok {
				tipSources[i] = source
			} else {
				tipIndex[c.Entity] = len(tipSources)
				tipSources = append(tipSources, source)
			}
		}
		for _, g := range weedGroups(w.Cells, w.RulesV2) {
			setTip(g.cells[len(g.cells)-1])
		}
		first := w.SeaweedHour + 1
		if w.Ambient && (w.Ecology == nil || !w.Ecology.Legacy || now >= w.Ecology.Activated+48*HourMS) {
			first = max(first, (now-WeedMinLifeMS-WeedLifeRangeMS)/HourMS+1)
		}
		for hour := first; hour <= current; hour++ {
			at := hour * HourMS
			hs := stamp(hour)
			trials = trials[:0]
			for _, tip := range tipSources {
				if tip.created <= at-HourMS && HashStringSeed(hs, tip.seed)%10000 < 100 {
					trials = append(trials, tip)
				}
			}
			slices.SortFunc(trials, compare)
			// Prefix ordering places every cell/floor source before every tip.
			for _, sources := range [][]weedSource{base, trials} {
				for _, s := range sources {
					if s.created > at-HourMS {
						continue
					}
					roll := HashStringSeed(hs, s.seed) % 10000
					if roll >= 100 || density != nil && float64(roll) >= GrowthChance(density.Density(s.x, s.y))*10000 {
						continue
					}
					id := WeedID(s.id, hour)
					if byID[id] != nil {
						continue
					}
					c := &CharCell{ID: id, Created: at}
					if w.Ambient && WeedExpires(c, w.Ecology) <= now {
						continue
					}
					neighbors := feedingNeighbors[:]
					if s.plant != "" {
						neighbors = []FracKey{{-1, -1}, {0, -1}, {1, -1}}
					}
					var choices [8]FracKey
					n := 0
					for _, d := range neighbors {
						x, y := WrapXFloat(s.x+d.X), s.y+d.Y
						if fits(x, y) {
							choices[n] = FracKey{x, y}
							n++
						}
					}
					if n == 0 {
						continue
					}
					p := choices[HashString("seaweed-place:"+id)%uint32(n)]
					plant := s.plant
					if plant == "" {
						plant = id
					}
					*c = CharCell{ID: id, Ch: "草", Color: SeaweedGreens[HashString(id)%6], Kind: "seaweed", Entity: plant, X: p.X, Y: p.Y, Created: at, MoveAt: now, Path: []PathEvent{}, Wild: &WildCell{Source: s.id, Hour: hour, Plant: plant, Index: s.index, X: p.X, Y: p.Y}}
					w.Cells = append(w.Cells, c)
					setTip(c)
					byID[id] = c
					blocked[p] = true
					w.Dirty = true
				}
			}
		}
		groups = weedGroups(w.Cells, w.RulesV2)
	}
	w.SeaweedHour = max(w.SeaweedHour, current)
	phase := stamp(now / 2000)
	for _, g := range groups {
		var cells []*CharCell
		for _, c := range g.cells {
			if c.Kind == "seaweed" {
				cells = append(cells, c)
			}
		}
		if len(cells) <= 2 {
			continue
		}
		if blocked == nil {
			blocked = plantObstacles(w)
		}
		for _, c := range cells {
			blocked[fracKey(c.X, c.Y)] = false
		}
		root := cells[0]
		direction := int(HashString("seaweed-sway:"+g.id+":"+phase)%3) - 1
		proposed := []float64{root.X}
		safe := fits(root.X, root.Y)
		for i, c := range cells[1:] {
			index := i + 1
			prev := proposed[i]
			target := root.X + math.Floor(float64(direction*min(3, index))/2+.5)
			from := NearX(c.X, root.X)
			x := max(prev-1, min(prev+1, from+float64(feedingSign(target-from))))
			for swept := min(from, x); swept <= max(from, x); swept++ {
				if !fits(swept, c.Y) {
					safe = false
				}
			}
			proposed = append(proposed, x)
		}
		if safe {
			for i, c := range cells {
				if x := WrapXFloat(proposed[i]); c.X != x {
					old := c.X
					at := now
					c.SwayFromX = &old
					c.SwayAt = &at
					c.X = x
					c.MoveAt = now
					w.Dirty = true
				}
			}
		}
		for _, c := range cells {
			blocked[fracKey(c.X, c.Y)] = true
		}
	}
}
