package sim

import (
	"encoding/binary"
	"slices"
)

type CellOffset struct{ X, Y int16 }
type SweepSpan struct{ First, Last, Y int16 }

// Both slices use world-facing offsets: Leave relative to the old origin,
// Enter relative to the new origin. They contain only changed cells.
type MoveDelta struct{ Enter, Leave []CellOffset }

// All four immutable lists for a direction share one right-sized allocation.
// The compiler reuses its working slices across directions and both facings.
func storeDeltas(move, turn MoveDelta) (MoveDelta, MoveDelta) {
	cells := make([]CellOffset, len(move.Enter)+len(move.Leave)+len(turn.Enter)+len(turn.Leave))
	take := func(src []CellOffset) []CellOffset {
		if len(src) == 0 {
			return nil
		}
		n := copy(cells, src)
		dst := cells[:n:n]
		cells = cells[n:]
		return dst
	}
	return MoveDelta{Enter: take(move.Enter), Leave: take(move.Leave)},
		MoveDelta{Enter: take(turn.Enter), Leave: take(turn.Leave)}
}

type Bounds struct{ MinX, MaxX, MinY, MaxY, Width, Height int }

type Hull struct {
	Coords    []CellOffset
	Sweeps    []SweepSpan
	Bounds    Bounds
	Duplicate bool
	// Indexed by facing (-1 = 0, +1 = 1) and trail code (4 is stationary).
	MoveDeltas [2][9]MoveDelta
	turnDeltas [2][9]MoveDelta
	oriented   [2][]CellOffset
	legacy     bool
}

func facingIndex(facing int) int {
	if facing == 1 {
		return 1
	}
	return 0
}
func trailCode(dx, dy int) uint8 { return uint8((dy+1)*3 + dx + 1) }
func (h *Hull) Delta(facing, dx, dy int) *MoveDelta {
	return &h.MoveDeltas[facingIndex(facing)][trailCode(dx, dy)]
}

// dx and dy are the movement after the optional pivot about the body's centre.
func (h *Hull) poseDelta(facing, dx, dy int, turned bool) *MoveDelta {
	if turned {
		return &h.turnDeltas[facingIndex(facing)][trailCode(dx, dy)]
	}
	return h.Delta(facing, dx, dy)
}

// Intern compiles each distinct coordinate multiset only once, independently
// of glyph order/appearance. The pool owns the immutable copy of the shape.
type HullPool struct{ hulls map[string]*Hull }

func (p *HullPool) Intern(coords []CellOffset) *Hull {
	if len(coords) == 0 {
		return nil
	}
	xy := slices.Clone(coords)
	slices.SortFunc(xy, func(a, b CellOffset) int {
		if a.Y != b.Y {
			return int(a.Y) - int(b.Y)
		}
		return int(a.X) - int(b.X)
	})
	sig := make([]byte, 4*len(xy))
	for i, c := range xy {
		binary.LittleEndian.PutUint16(sig[i*4:], uint16(c.X))
		binary.LittleEndian.PutUint16(sig[i*4+2:], uint16(c.Y))
	}
	key := string(sig)
	if h := p.hulls[key]; h != nil {
		return h
	}
	h := compileHull(xy)
	if p.hulls == nil {
		p.hulls = make(map[string]*Hull)
	}
	p.hulls[key] = h
	return h
}

func compileHull(xy []CellOffset) *Hull {
	h := &Hull{Coords: xy}
	b := Bounds{MinX: int(xy[0].X), MaxX: int(xy[0].X), MinY: int(xy[0].Y), MaxY: int(xy[0].Y)}
	for i, c := range xy {
		x, y := int(c.X), int(c.Y)
		b.MinX = min(b.MinX, x)
		b.MaxX = max(b.MaxX, x)
		b.MinY = min(b.MinY, y)
		b.MaxY = max(b.MaxY, y)
		if i > 0 && c == xy[i-1] {
			h.Duplicate = true
		}
		if x <= -WorldWidth || x >= WorldWidth || y < -MaxFloor || y > MaxFloor {
			h.legacy = true
		}
	}
	b.Width = b.MaxX - b.MinX + 1
	b.Height = b.MaxY - b.MinY + 1
	h.Bounds = b
	if b.Width > WorldWidth {
		h.legacy = true
	}
	if h.legacy || h.Duplicate {
		return h
	}
	for start := 0; start < len(xy); {
		end := start + 1
		for end < len(xy) && xy[end].Y == xy[start].Y {
			end++
		}
		first := min(int(xy[start].X), b.MinX+b.MaxX-int(xy[end-1].X))
		h.Sweeps = append(h.Sweeps, SweepSpan{int16(first), int16(b.MinX + b.MaxX - first), xy[start].Y})
		start = end
	}
	move := MoveDelta{Enter: make([]CellOffset, 0, len(xy)), Leave: make([]CellOffset, 0, len(xy))}
	var turn MoveDelta
	if b.Width < WorldWidth {
		turn = MoveDelta{Enter: make([]CellOffset, 0, len(xy)), Leave: make([]CellOffset, 0, len(xy))}
	}
	for _, facing := range []int16{-1, 1} {
		fi := facingIndex(int(facing))
		oriented := make([]CellOffset, len(xy))
		used := make(map[CellOffset]bool, len(xy))
		for i, c := range xy {
			c.X *= facing
			oriented[i] = c
			used[c] = true
		}
		h.oriented[fi] = oriented
		for dy := int16(-1); dy <= 1; dy++ {
			for dx := int16(-1); dx <= 1; dx++ {
				move.Enter, move.Leave = move.Enter[:0], move.Leave[:0]
				turn.Enter, turn.Leave = turn.Enter[:0], turn.Leave[:0]
				pivot := facing * int16(b.MinX+b.MaxX)
				canTurn := b.Width < WorldWidth && dx != facing
				for _, c := range oriented {
					if !used[CellOffset{c.X - dx, c.Y - dy}] {
						move.Leave = append(move.Leave, c)
					}
					if !used[CellOffset{c.X + dx, c.Y + dy}] {
						move.Enter = append(move.Enter, c)
					}
					if !canTurn {
						continue
					}
					// Reflection is its own inverse. Resolve membership in the
					// old coordinate set, but store Enter relative to the new origin.
					if !used[CellOffset{pivot + dx - c.X, c.Y - dy}] {
						turn.Leave = append(turn.Leave, c)
					}
					if !used[CellOffset{pivot + dx - c.X, c.Y + dy}] {
						turn.Enter = append(turn.Enter, CellOffset{-c.X, c.Y})
					}
				}
				dir := trailCode(int(dx), int(dy))
				h.MoveDeltas[fi][dir], h.turnDeltas[fi][dir] = storeDeltas(move, turn)
			}
		}
	}
	return h
}
