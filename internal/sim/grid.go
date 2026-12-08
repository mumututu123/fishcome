package sim

import (
	"math"
	"slices"
)

const (
	GridCells           = WorldWidth * WorldDepth
	FoodBitWords        = (GridCells + 63) / 64
	OwnerEmpty   uint16 = 0
	OwnerOverlap uint16 = 0xffff
)

const (
	FlagMoves   uint8 = 1 << iota // native MOVES
	FlagTurns                     // native TURNS
	FlagScenery                   // independent kinds retain shared obstacle bits
	FlagFood
	FlagSeaweed
)

type FracKey struct{ X, Y float64 }

type Grid struct {
	// Inspect these arrays directly; mutate through the methods below so the
	// sparse owners, bits and cached swimmer geometry stay in sync.
	Owner            [GridCells]uint16
	Flags            [GridCells]uint8
	SceneryDist      [GridCells]uint8
	FoodBits         [FoodBitWords]uint64
	Overlaps         map[int][]uint16
	Fractional       map[FracKey][]uint16
	Depths           [WorldWidth]uint8
	fractionalFlags  map[FracKey]uint8
	validityRevision uint64 // only changes when a previously clear body may become blocked
}

func NewGrid(depths [WorldWidth]uint8) *Grid {
	g := &Grid{Depths: depths, Overlaps: make(map[int][]uint16), Fractional: make(map[FracKey][]uint16)}
	for i := range g.SceneryDist {
		g.SceneryDist[i] = 255
	}
	return g
}

func CellIndex(x, y int) int {
	if uint(y) >= WorldDepth {
		return -1
	}
	return y*WorldWidth + WrapX(x)
}

func gridIndex(x, y float64) int {
	if y < 0 || y >= WorldDepth || y != math.Trunc(y) || x != math.Trunc(x) || math.IsInf(x, 0) || math.IsNaN(y) {
		return -1
	}
	if x < 0 || x >= WorldWidth {
		x = WrapXFloat(x)
	}
	return int(y)*WorldWidth + int(x)
}

func fracKey(x, y float64) FracKey { return FracKey{WrapXFloat(x), y} }

func (g *Grid) AddOwner(x, y float64, owner uint16) {
	if owner == OwnerEmpty || owner == OwnerOverlap {
		return
	}
	if i := gridIndex(x, y); i >= 0 {
		g.addIndex(i, owner)
		return
	}
	if g.Fractional == nil {
		g.Fractional = make(map[FracKey][]uint16)
	}
	k := fracKey(x, y)
	owners := g.Fractional[k]
	if !slices.Contains(owners, owner) {
		g.Fractional[k] = append(owners, owner)
	}
}

func (g *Grid) addIndex(i int, owner uint16) {
	switch current := g.Owner[i]; current {
	case OwnerEmpty:
		g.Owner[i] = owner
	case owner: // Duplicate body cells have set semantics.
	case OwnerOverlap:
		if owners := g.Overlaps[i]; !slices.Contains(owners, owner) {
			g.Overlaps[i] = append(owners, owner)
			g.validityRevision++
		}
	default:
		if g.Overlaps == nil {
			g.Overlaps = make(map[int][]uint16)
		}
		g.Overlaps[i] = []uint16{current, owner}
		g.Owner[i] = OwnerOverlap
		g.validityRevision++
	}
}

func (g *Grid) RemoveOwner(x, y float64, owner uint16) {
	if owner == OwnerEmpty || owner == OwnerOverlap {
		return
	}
	if i := gridIndex(x, y); i >= 0 {
		g.removeIndex(i, owner)
		return
	}
	k := fracKey(x, y)
	owners := g.Fractional[k]
	if j := slices.Index(owners, owner); j >= 0 {
		owners = slices.Delete(owners, j, j+1)
		if len(owners) == 0 {
			delete(g.Fractional, k)
		} else {
			g.Fractional[k] = owners
		}
	}
}

func (g *Grid) removeIndex(i int, owner uint16) {
	switch g.Owner[i] {
	case owner:
		g.Owner[i] = OwnerEmpty
	case OwnerOverlap:
		owners := g.Overlaps[i]
		if j := slices.Index(owners, owner); j >= 0 {
			owners = slices.Delete(owners, j, j+1)
			if len(owners) <= 1 {
				g.Owner[i] = OwnerEmpty
				if len(owners) == 1 {
					g.Owner[i] = owners[0]
				}
				delete(g.Overlaps, i)
			} else {
				g.Overlaps[i] = owners
			}
		}
	}
}

func withKind(flags, kind uint8, present bool) uint8 {
	if present {
		flags |= kind
	} else {
		flags &^= kind
	}
	flags &^= FlagMoves | FlagTurns
	if flags&(FlagScenery|FlagFood) != 0 {
		flags |= FlagMoves
	}
	if flags&(FlagScenery|FlagSeaweed) != 0 {
		flags |= FlagTurns
	}
	return flags
}

func (g *Grid) setKind(x, y float64, kind uint8, present bool) {
	k := fracKey(x, y)
	if i := gridIndex(k.X, k.Y); i >= 0 {
		before := g.Flags[i]
		g.Flags[i] = withKind(before, kind, present)
		if g.Owner[i] != OwnerEmpty && before&FlagMoves == 0 && g.Flags[i]&FlagMoves != 0 {
			g.validityRevision++
		}
		if kind == FlagFood {
			mask := uint64(1) << uint(i%64)
			if present {
				g.FoodBits[i/64] |= mask
			} else {
				g.FoodBits[i/64] &^= mask
			}
		}
		return
	}
	f := withKind(g.fractionalFlags[k], kind, present)
	if f == 0 {
		delete(g.fractionalFlags, k)
		return
	}
	if g.fractionalFlags == nil {
		g.fractionalFlags = make(map[FracKey]uint8)
	}
	g.fractionalFlags[k] = f
}

func (g *Grid) SetScenery(x, y float64, present bool) { g.setKind(x, y, FlagScenery, present) }
func (g *Grid) SetSeaweed(x, y float64, present bool) { g.setKind(x, y, FlagSeaweed, present) }
func (g *Grid) SetFood(x, y float64)                  { g.setKind(x, y, FlagFood, true) }
func (g *Grid) ClearFood(x, y float64)                { g.setKind(x, y, FlagFood, false) }
func (g *Grid) HasFood(x, y float64) bool {
	k := fracKey(x, y)
	if i := gridIndex(k.X, k.Y); i >= 0 {
		return g.FoodBits[i/64]&(uint64(1)<<uint(i%64)) != 0
	}
	return g.fractionalFlags[k]&FlagFood != 0
}

// RecomputeSceneryDist batches scenery changes into one four-neighbor,
// horizontally periodic BFS. 255 represents distances >=255 or no scenery.
func (g *Grid) RecomputeSceneryDist() {
	queue := make([]int, 0, GridCells)
	for i, f := range g.Flags {
		g.SceneryDist[i] = 255
		if f&FlagScenery != 0 {
			g.SceneryDist[i] = 0
			queue = append(queue, i)
		}
	}
	for head := 0; head < len(queue); head++ {
		i := queue[head]
		d := g.SceneryDist[i] + 1
		if d == 255 {
			continue
		}
		x, y := i%WorldWidth, i/WorldWidth
		for _, j := range [4]int{CellIndex(x-1, y), CellIndex(x+1, y), CellIndex(x, y-1), CellIndex(x, y+1)} {
			if j >= 0 && g.SceneryDist[j] == 255 {
				g.SceneryDist[j] = d
				queue = append(queue, j)
			}
		}
	}
}

// All overlap owners must be this swimmer, not merely one of them.
func ownersClear(owners []uint16, slot uint16) bool {
	for _, owner := range owners {
		if owner != slot {
			return false
		}
	}
	return true
}

func (g *Grid) clearIndex(i int, slot uint16, mask uint8) bool {
	if g.Flags[i]&mask != 0 {
		return false
	}
	owner := g.Owner[i]
	return owner == OwnerEmpty || owner == slot || owner == OwnerOverlap && ownersClear(g.Overlaps[i], slot)
}

func (g *Grid) clearCell(x, y float64, slot uint16, mask uint8) bool {
	if !WaterAt(&g.Depths, x, y) {
		return false
	}
	if i := gridIndex(x, y); i >= 0 {
		return g.clearIndex(i, slot, mask)
	}
	k := fracKey(x, y)
	flags := g.fractionalFlags[k]
	if i := gridIndex(k.X, k.Y); i >= 0 {
		flags = g.Flags[i]
	}
	return flags&mask == 0 && ownersClear(g.Fractional[k], slot)
}

// clearPlacementCell matches JS worldKey() occupancy for placement searches,
// checking both integer occupancy and normalized fractional occupancy.
func (g *Grid) clearPlacementCell(x, y float64, slot uint16, mask uint8) bool {
	if !g.clearCell(x, y, slot, mask) {
		return false
	}
	k := fracKey(x, y)
	if len(g.Fractional) > 0 && !ownersClear(g.Fractional[k], slot) {
		return false
	}
	if i := gridIndex(k.X, k.Y); i >= 0 {
		return g.clearIndex(i, slot, mask)
	}
	return true
}
