package sim

import (
	"math"
	"strconv"
)

const swimSpeed = 2.0 // CONFIG.speed units per second; a normal dt is .5.
const WanderPeriod = 12000

type Pose struct{ X, Y, Facing, CX, CY float64 }

// All live columns are allocated once. Slot zero and OwnerOverlap are never
// assigned to a fish. Callers supply the simulation's ordered intentions.
type SwimmerTable struct {
	X, Y, Facing, CX, CY []float64
	SpeedX, SpeedY       []float64
	Hull                 []*Hull
	Alive                []bool
	ID                   []string
	AvoidSeed            []uint8
	Fractional           []bool
	Created, LastFed     []int64
	free                 []uint16
	frontierReady        []bool
	frontierRevision     []uint64
}

func NewSwimmerTable(capacity int) *SwimmerTable {
	if capacity < 0 || capacity >= int(OwnerOverlap) {
		panic("swimmer capacity outside uint16 slots")
	}
	n := capacity + 1
	s := &SwimmerTable{
		X: make([]float64, n), Y: make([]float64, n), Facing: make([]float64, n), CX: make([]float64, n), CY: make([]float64, n),
		SpeedX: make([]float64, n), SpeedY: make([]float64, n), Hull: make([]*Hull, n), Alive: make([]bool, n), ID: make([]string, n),
		AvoidSeed: make([]uint8, n), Fractional: make([]bool, n), Created: make([]int64, n), LastFed: make([]int64, n), free: make([]uint16, capacity),
		frontierReady: make([]bool, n), frontierRevision: make([]uint64, n),
	}
	for i := range s.free {
		s.free[i] = uint16(capacity - i)
	}
	return s
}

func (s *SwimmerTable) Pose(slot uint16) Pose {
	return Pose{s.X[slot], s.Y[slot], s.Facing[slot], s.CX[slot], s.CY[slot]}
}
func (s *SwimmerTable) setPose(slot uint16, p Pose) {
	s.X[slot], s.Y[slot], s.Facing[slot], s.CX[slot], s.CY[slot] = p.X, p.Y, p.Facing, p.CX, p.CY
	s.Fractional[slot] = !canonicalPose(p)
}

func (s *SwimmerTable) Add(g *Grid, id string, p Pose, h *Hull, created, lastFed int64) uint16 {
	if h == nil || len(s.free) == 0 {
		return OwnerEmpty
	}
	last := len(s.free) - 1
	slot := s.free[last]
	s.free = s.free[:last]
	s.setPose(slot, p)
	s.Hull[slot], s.Alive[slot], s.ID[slot] = h, true, id
	s.frontierReady[slot] = false
	s.Created[slot], s.LastFed[slot] = created, lastFed
	s.AvoidSeed[slot] = uint8(HashString("avoid:"+id+":") & 3)
	s.SpeedX[slot] = swimSpeed * float64(h.Bounds.Width) / float64(len(h.Coords))
	s.SpeedY[slot] = swimSpeed * float64(h.Bounds.Height) / float64(len(h.Coords))
	occupy(g, h, p, slot, false)
	return slot
}

func (s *SwimmerTable) Remove(g *Grid, slot uint16) {
	if slot == OwnerEmpty || int(slot) >= len(s.Alive) || !s.Alive[slot] {
		return
	}
	occupy(g, s.Hull[slot], s.Pose(slot), slot, true)
	s.Alive[slot] = false
	s.Hull[slot] = nil
	s.ID[slot] = ""
	s.free = append(s.free, slot)
}

func occupy(g *Grid, h *Hull, p Pose, slot uint16, remove bool) {
	for _, c := range h.Coords {
		x, y := p.X+p.Facing*float64(c.X), p.Y+float64(c.Y)
		if remove {
			g.RemoveOwner(x, y, slot)
		} else {
			g.AddOwner(x, y, slot)
		}
	}
}

func floorDiv(n, d int64) int64 {
	q := n / d
	if n%d < 0 {
		q--
	}
	return q
}

func hashPhase(prefix uint32, phase int64) uint32 {
	var buf [24]byte
	for _, b := range strconv.AppendInt(buf[:0], phase, 10) {
		prefix = (prefix ^ uint32(b)) * hashPrime
	}
	return prefix
}

// WanderDirection is the hungry/idle direction, with elapsed milliseconds
// since creation. The prefix is hash(id + ":").
func WanderDirection(prefix uint32, elapsed int64) (dx, dy int) {
	r := int(hashPhase(prefix, floorDiv(elapsed, WanderPeriod)) % 9)
	return r%3 - 1, r/3 - 1
}

func AvoidanceOffset(seed uint8, now int64) uint8 {
	return uint8(hashPhase(uint32(seed), floorDiv(now, 12000)) & 3)
}

// Optional callbacks implement scalar legacy/custom occupancy predicates.
// They see the candidate pose and run against pre-step occupancy, as in C.
type SwimProbes struct{ Fits, Turns func(Pose) bool }

func canonicalPose(p Pose) bool {
	return p.X >= -2*WorldWidth && p.X <= 2*WorldWidth && p.X == float64(int(p.X)) &&
		p.Y >= -9007199254740991 && p.Y <= 9007199254740991 && p.Y == math.Trunc(p.Y) && (p.Facing == 1 || p.Facing == -1)
}

func samePosition(a, b Pose) bool { return a.X == b.X && a.Y == b.Y && a.Facing == b.Facing }

type swimGeometry struct {
	g      *Grid
	h      *Hull
	slot   uint16
	before Pose
	probes *SwimProbes
	// Integer hulls can share the native sweep and occupancy rules. Frontier
	// checks additionally require a valid start: old overlaps/obstacles are
	// tested in full, since retained cells may themselves block a move.
	integer, frontier bool
}

func (m *swimGeometry) clearOffsets(x, y int, coords []CellOffset, mask uint8) bool {
	g := m.g
	for _, c := range coords {
		col := WrapX(x + int(c.X))
		row := y + int(c.Y)
		if uint(row) >= uint(g.Depths[col]) || !g.clearIndex(row*WorldWidth+col, m.slot, mask) {
			return false
		}
	}
	return true
}

func (m *swimGeometry) fits(p Pose) bool {
	if m.probes != nil && m.probes.Fits != nil {
		return m.probes.Fits(p)
	}
	h := m.h
	if h.Duplicate {
		return false
	}
	if m.integer {
		coords := h.oriented[facingIndex(int(p.Facing))]
		if m.frontier {
			turned := p.Facing != m.before.Facing
			dx, dy := int(p.X-m.before.X), int(p.Y-m.before.Y)
			if turned {
				dx -= int(m.before.Facing) * (h.Bounds.MinX + h.Bounds.MaxX)
			}
			if dx >= -1 && dx <= 1 && dy >= -1 && dy <= 1 {
				coords = h.poseDelta(int(m.before.Facing), dx, dy, turned).Enter
			}
		}
		return m.clearOffsets(int(p.X), int(p.Y), coords, FlagMoves)
	}
	return m.fitsLegacy(p, FlagMoves)
}

func (m *swimGeometry) fitsLegacy(p Pose, mask uint8) bool {
	h := m.h
	if h.Duplicate {
		return false
	}
	for i, c := range h.Coords {
		x, y := p.X+p.Facing*float64(c.X), p.Y+float64(c.Y)
		if !m.g.clearCell(x, y, m.slot, mask) {
			return false
		}
		// Legacy world keys can alias after wrapping or rounding an unsafe x.
		k := fracKey(x, y)
		for _, prev := range h.Coords[:i] {
			if fracKey(p.X+p.Facing*float64(prev.X), p.Y+float64(prev.Y)) == k {
				return false
			}
		}
	}
	return true
}

func (m *swimGeometry) turns(p Pose) bool {
	if m.probes != nil && m.probes.Turns != nil {
		return m.probes.Turns(p)
	}
	h, g := m.h, m.g
	if h.Duplicate {
		return false
	}
	if m.integer {
		x, y, facing := int(p.X), int(p.Y), int(p.Facing)
		for _, sweep := range h.Sweeps {
			row := y + int(sweep.Y)
			if uint(row) >= MaxFloor {
				return false
			}
			base := row * WorldWidth
			for j := int(sweep.First); j <= int(sweep.Last); j++ {
				col := WrapX(x + facing*j)
				if row >= int(g.Depths[col]) || !g.clearIndex(base+col, m.slot, FlagTurns) {
					return false
				}
			}
		}
		return true
	}
	// The JS legacy turn sweeps each original cell to its reflected endpoint,
	// then checks the reflected shape (against turning, not moving, obstacles).
	next := p
	next.X += p.Facing * float64(h.Bounds.MinX+h.Bounds.MaxX)
	next.Facing = -p.Facing
	for _, c := range h.Coords {
		a, z := p.X+p.Facing*float64(c.X), next.X+next.Facing*float64(c.X)
		y := p.Y + float64(c.Y)
		for x, end := min(a, z), max(a, z); x <= end; {
			if !g.clearCell(x, y, m.slot, FlagTurns) {
				return false
			}
			if x == end {
				break
			}
			if x+1 == x {
				return false
			}
			x++
		}
	}
	return m.fitsLegacy(next, FlagTurns)
}

func (m *swimGeometry) probe(p Pose, pivot float64, dx, dy int) int {
	result := 0
	if dx != 0 && float64(dx) != p.Facing && m.turns(p) {
		p.X, p.Facing = pivot, -p.Facing
		result = 2
	}
	p.X += float64(dx)
	p.Y += float64(dy)
	if m.fits(p) {
		result |= 1
	}
	return result
}

var horizontal = [4]int{0, 0, -1, 1}
var vertical = [4]int{-1, 1, 0, 0}

// AdvanceSwimming ports native/swimming.c: avoidance probes precede turning,
// then at most one horizontal and one vertical cell are attempted. Failed
// attempts consume a remainder too. Occupancy commits only the final pose.
// avoidOffset is the per-phase 0..3 offset, not the cached fish seed.
func AdvanceSwimming(g *Grid, s *SwimmerTable, slot uint16, dx, dy int, avoid bool, avoidOffset uint8, dt float64, probes *SwimProbes) uint8 {
	return advanceSwimmingTrace(g, s, slot, dx, dy, avoid, avoidOffset, dt, probes) & 15
}

// The scalar JS kernel additionally returns whether a turn was attempted.
// Full-world magma contact uses that bit without changing the public trail.
func advanceSwimmingTrace(g *Grid, s *SwimmerTable, slot uint16, dx, dy int, avoid bool, avoidOffset uint8, dt float64, probes *SwimProbes) uint8 {
	if slot == OwnerEmpty || int(slot) >= len(s.Alive) || !s.Alive[slot] {
		return 4
	}
	if dx == 0 && dy == 0 && !s.Fractional[slot] && probes == nil {
		s.CX[slot], s.CY[slot] = 0, 0
		s.X[slot] = float64(WrapX(int(s.X[slot])))
		return 4
	}
	before := s.Pose(slot)
	p := before
	h := s.Hull[slot]
	m := swimGeometry{g: g, h: h, slot: slot, before: before, probes: probes, integer: !s.Fractional[slot] && !h.legacy && !h.Duplicate}
	useFrontier := m.integer && probes == nil && h.Bounds.Width < WorldWidth
	if useFrontier {
		// A valid integer body stays valid across normal moves. Only newly
		// introduced obstacles/overlap invalidate the cached start geometry.
		m.frontier = s.frontierReady[slot] && s.frontierRevision[slot] == g.validityRevision ||
			m.clearOffsets(int(p.X), int(p.Y), h.oriented[facingIndex(int(p.Facing))], FlagMoves)
	}
	pivot := before.X + before.Facing*float64(h.Bounds.MinX+h.Bounds.MaxX)
	hx, vy := -1, -1
	if avoid && (dx != 0 || dy != 0) {
		if dx != 0 {
			hx = m.probe(before, pivot, dx, 0)
		}
		if hx == -1 || hx&1 == 0 {
			if dy != 0 {
				vy = m.probe(before, pivot, 0, dy)
			}
			if vy == -1 || vy&1 == 0 {
				for i := 0; i < 4; i++ {
					direction := (int(avoidOffset) + i) & 3
					x, y := horizontal[direction], vertical[direction]
					if x != 0 && x == dx && hx != -1 || y != 0 && y == dy && vy != -1 {
						continue
					}
					result := m.probe(before, pivot, x, y)
					if result&1 == 0 {
						continue
					}
					dx, dy = x, y
					hx, vy = -1, -1
					if x != 0 {
						hx = result
					}
					if y != 0 {
						vy = result
					}
					break
				}
			}
		}
	}
	if dx != 0 && float64(dx) != before.Facing && (hx == -1 && m.turns(before) || hx != -1 && hx&2 != 0) {
		p.X, p.Facing = pivot, -before.Facing
	}
	p.CX, p.CY = 0, 0
	if dx != 0 {
		p.CX = capped(before.CX + float64(s.SpeedX[slot]*dt))
	}
	if dy != 0 {
		p.CY = capped(before.CY + float64(s.SpeedY[slot]*dt))
	}
	moveX, moveY := 0, 0
	if p.CX >= 1 && dx != 0 {
		next := p
		next.X += float64(dx)
		if hx == -1 && m.fits(next) || hx != -1 && hx&1 != 0 {
			p.X = next.X
			moveX = dx
		}
		p.CX--
	}
	if p.CY >= 1 && dy != 0 {
		next := p
		next.Y += float64(dy)
		if vy != -1 && p.X == before.X && p.Facing == before.Facing {
			if vy&1 != 0 {
				p.Y = next.Y
				moveY = dy
			}
		} else if m.fits(next) {
			p.Y = next.Y
			moveY = dy
		}
		p.CY--
	}
	// Keep the unwrapped result for incremental deltas; the table stores the
	// same normalized x that the JS scalar and packed engines publish.
	unwrapped := p.X
	if m.integer {
		p.X = float64(WrapX(int(p.X)))
	} else {
		p.X = WrapXFloat(p.X)
	}
	if !samePosition(before, p) {
		origin := before.X
		turned := p.Facing != before.Facing
		if turned {
			origin = pivot
		}
		if m.integer && probes == nil && h.Bounds.Width < WorldWidth && (!turned || m.frontier) &&
			before.Y+float64(h.Bounds.MinY) >= 0 && before.Y+float64(h.Bounds.MaxY) < WorldDepth &&
			p.Y+float64(h.Bounds.MinY) >= 0 && p.Y+float64(h.Bounds.MaxY) < WorldDepth &&
			unwrapped-origin == float64(moveX) && p.Y-before.Y == float64(moveY) {
			d := h.poseDelta(int(before.Facing), moveX, moveY, turned)
			for _, c := range d.Leave {
				g.removeIndex((int(before.Y)+int(c.Y))*WorldWidth+WrapX(int(before.X)+int(c.X)), slot)
			}
			for _, c := range d.Enter {
				g.addIndex((int(p.Y)+int(c.Y))*WorldWidth+WrapX(int(p.X)+int(c.X)), slot)
			}
		} else {
			occupy(g, h, before, slot, true)
			occupy(g, h, p, slot, false)
		}
	}
	s.X[slot], s.Y[slot], s.Facing[slot], s.CX[slot], s.CY[slot] = p.X, p.Y, p.Facing, p.CX, p.CY
	if m.integer {
		s.Fractional[slot] = false
	} else {
		s.Fractional[slot] = !canonicalPose(p)
	}
	// A successful full/edge move proves the final body fits. A turn alone
	// does not: turning permits food, so recheck it before enabling frontier
	// probes on that new orientation. Invalid starts are rechecked next step.
	s.frontierReady[slot] = useFrontier && (moveX != 0 || moveY != 0 || m.frontier && p.Facing == before.Facing ||
		p.Facing != before.Facing && m.clearOffsets(int(p.X), int(p.Y), h.oriented[facingIndex(int(p.Facing))], FlagMoves))
	s.frontierRevision[slot] = g.validityRevision
	result := trailCode(moveX, moveY)
	if dx != 0 && float64(dx) != before.Facing {
		result |= 16
	}
	return result
}

func capped(v float64) float64 {
	if v > 2 {
		return 2
	}
	return v
}

// FindNearestFreeSlot uses the old engine's Manhattan distance and tie order
// (leftmost dx, then upwards before downwards). One horizontal revolution and
// the legal vertical extent bound the search; the origin itself is excluded.
func FindNearestFreeSlot(g *Grid, h *Hull, p Pose, slot uint16) (Pose, bool) {
	if h == nil || h.Duplicate || math.IsNaN(p.X) || math.IsInf(p.X, 0) || math.IsNaN(p.Y) || math.IsInf(p.Y, 0) {
		return Pose{}, false
	}
	minDY := math.Ceil(-p.Y - float64(h.Bounds.MinY))
	maxDY := math.Ceil(MaxFloor-p.Y-float64(h.Bounds.MaxY)) - 1
	if minDY > maxDY || max(math.Abs(minDY), math.Abs(maxDY)) > 9007199254740491 {
		return Pose{}, false
	}
	lo, hi := int(minDY), int(maxDY)
	half := WorldWidth / 2
	last := half + max(abs(lo), abs(hi))
	var probes *SwimProbes
	if len(g.Fractional) > 0 {
		probes = &SwimProbes{
			Fits: func(cand Pose) bool {
				if h.Duplicate {
					return false
				}
				for i, c := range h.Coords {
					x, y := cand.X+cand.Facing*float64(c.X), cand.Y+float64(c.Y)
					if !g.clearPlacementCell(x, y, slot, FlagMoves) {
						return false
					}
					k := fracKey(x, y)
					for _, prev := range h.Coords[:i] {
						if fracKey(cand.X+cand.Facing*float64(prev.X), cand.Y+float64(prev.Y)) == k {
							return false
						}
					}
				}
				return true
			},
		}
	}
	m := swimGeometry{g: g, h: h, slot: slot, probes: probes, integer: canonicalPose(p) && !h.legacy && probes == nil}
	// Skip empty rings for positions far outside the sea.
	for radius := max(1, lo, -hi); radius <= last; radius++ {
		for dx := max(-half, -radius); dx <= min(radius, WorldWidth-half-1); dx++ {
			dy := radius - abs(dx)
			for _, offset := range [2]int{-dy, dy} {
				if offset < lo || offset > hi {
					continue
				}
				candidate := p
				candidate.X += float64(dx)
				candidate.Y += float64(offset)
				if m.fits(candidate) {
					candidate.X = WrapXFloat(candidate.X)
					return candidate, true
				}
				if dy == 0 {
					break
				}
			}
		}
	}
	return Pose{}, false
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
