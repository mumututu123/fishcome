package sim

import (
	"fmt"
	"reflect"
	"strconv"
)

const InitialFishName = "默默无名的鱼"

var initialDrawings = [3][3]string{{" /\\ ", "<==o>", " \\/ "}, {" /\\ ", "<oo>", " \\/ "}, {"  __ ", "<===o>", "  -- "}}
var initialColors = [...]string{"#8be7df", "#f7ca79", "#c3a6ef", "#ef9fa8", "#97d899"}

func itoa(i int) string    { return strconv.Itoa(i) }
func stamp(i int64) string { return strconv.FormatInt(i, 10) }

type InitialGlyph = DrawingCell
type InitialOp = Operation

type GenesisLife struct {
	Chars map[string]*CharCell  `json:"chars"`
	Ops   map[string]*InitialOp `json:"ops"`
}

func GenesisUUID(seed string) string {
	hex := fmt.Sprintf("%08x%08x%08x%08x", HashString(seed+":0"), HashString(seed+":1"), HashString(seed+":2"), HashString(seed+":3"))
	return hex[:8] + "-" + hex[8:12] + "-4" + hex[13:16] + "-8" + hex[17:20] + "-" + hex[20:]
}

func InitialLife(root string, at int64) GenesisLife {
	t := MakeTerrain(root, at)
	result := GenesisLife{map[string]*CharCell{}, map[string]*InitialOp{}}
	var occupied [GridCells]bool
	m := MonumentForDepths(&t.Depths)
	for dy, row := range m.Rows {
		for dx, ch := range []rune(row) {
			if ch != ' ' {
				occupied[CellIndex(m.X+dx, m.Y+dy)] = true
			}
		}
	}
	for x := 0; x < WorldWidth; x++ {
		if HashString("initial-grass:"+root+":"+itoa(x))%10000 >= 100 {
			continue
		}
		y := int(t.Depths[x]) - 1
		if occupied[CellIndex(x, y)] {
			continue
		}
		id := "seaweed:initial:" + root + ":" + itoa(x)
		result.Chars[id] = &CharCell{ID: id, Ch: "草", Color: SeaweedGreens[HashString(id)%uint32(len(SeaweedGreens))], Kind: "seaweed", Entity: id, X: float64(x), Y: float64(y), Created: at, MoveAt: at, Path: []PathEvent{}, Wild: &WildCell{Source: "floor:" + itoa(x), Hour: at / HourMS, Plant: id, X: float64(x), Y: float64(y), Origin: root}}
		occupied[CellIndex(x, y)] = true
	}
	for i := 0; i < 2+int(HashString("initial-fish-count:"+root)%9); i++ {
		seed := "initial-fish:" + root + ":" + itoa(i)
		id := GenesisUUID(seed)
		rows := initialDrawings[HashString(seed+":body")%3]
		color := initialColors[HashString(seed+":color")%5]
		var cells []InitialGlyph
		for y, row := range rows {
			for x, ch := range []rune(row) {
				if ch != ' ' {
					cells = append(cells, InitialGlyph{x, y, string(ch), color})
				}
			}
		}
		x0, y0 := int(HashString(seed+":x")%WorldWidth), 5+int(HashString(seed+":y")%68)
		for attempt := 0; attempt < WorldWidth*74; attempt++ {
			x, y := WrapX(x0+attempt), 1+(y0-1+attempt/WorldWidth)%74
			fits := true
			for _, c := range cells {
				if y+c.Y >= int(t.Depths[WrapX(x+c.X)]) || occupied[CellIndex(x+c.X, y+c.Y)] {
					fits = false
					break
				}
			}
			if !fits {
				continue
			}
			gender := "female"
			if HashString(seed+":gender")%2 != 0 {
				gender = "male"
			}
			result.Ops[id] = &InitialOp{ID: id, Actor: "ocean:" + root + ":" + itoa(i), Nick: "海洋", Name: InitialFishName, Gender: gender, T: at, Roots: []string{root}, Kind: "fish", X: x, Y: y, Cells: cells, Cost: len(cells), Genesis: root}
			for _, c := range cells {
				occupied[CellIndex(x+c.X, y+c.Y)] = true
			}
			break
		}
		if result.Ops[id] == nil {
			panic("初始鱼没有可用水域")
		}
	}
	return result
}

func ValidInitialOp(op *InitialOp, roots map[string]int64) bool {
	if op == nil {
		return false
	}
	at, ok := roots[op.Genesis]
	return ok && reflect.DeepEqual(op, InitialLife(op.Genesis, at).Ops[op.ID])
}

func ValidInitialWeed(c *CharCell, roots map[string]int64) bool {
	if c == nil || c.Wild == nil {
		return false
	}
	at, ok := roots[c.Wild.Origin]
	if !ok {
		return false
	}
	e := InitialLife(c.Wild.Origin, at).Chars[c.ID]
	return e != nil && c.Payer == "" && c.Created == e.Created && *c.Wild == *e.Wild && (c.Kind == "scene" || c.Kind == "burn" || c.Color == e.Color) && (c.Kind != "seaweed" || c.Entity == e.Entity && c.Path != nil && len(c.Path) == 0)
}
