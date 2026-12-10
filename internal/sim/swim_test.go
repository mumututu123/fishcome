package sim

import (
	"fmt"
	"math"
	"reflect"
	"testing"
)

type shadowFish struct {
	ID string
	Pose
	Body             []CellOffset
	Created, LastFed int64
	NegativeZeroY    bool
}
type shadowObstacle struct {
	X, Y float64
	Kind string
}
type shadowFixture struct {
	Name      string
	Terrain   Terrain
	Fish      []shadowFish
	Obstacles []shadowObstacle
	Steps     []struct {
		Now  int64
		DT   float64
		Fish []struct {
			ID string
			Pose
			Trail         uint8
			NegativeZeroY bool
		}
	}
}

func TestSwimShadowReplay(t *testing.T) {
	var fixtures []shadowFixture
	readShadowGolden(t, "swim", &fixtures)
	if len(fixtures) != 4 {
		t.Fatalf("fixtures: %d", len(fixtures))
	}
	for _, f := range fixtures {
		t.Run(f.Name, func(t *testing.T) {
			g := NewGrid(f.Terrain.Depths)
			for _, o := range f.Obstacles {
				switch o.Kind {
				case "scenery":
					g.SetScenery(o.X, o.Y, true)
				case "food":
					g.SetFood(o.X, o.Y)
				case "seaweed":
					g.SetSeaweed(o.X, o.Y, true)
					// World.step also includes edible seaweed in foodPositions.
					g.SetFood(o.X, o.Y)
				default:
					t.Fatal(o)
				}
			}
			pool := HullPool{}
			s := NewSwimmerTable(len(f.Fish))
			slots := make(map[string]uint16)
			for _, fish := range f.Fish {
				if fish.NegativeZeroY {
					fish.Y = math.Copysign(0, -1)
				}
				slot := s.Add(g, fish.ID, fish.Pose, pool.Intern(fish.Body), fish.Created, fish.LastFed)
				if slot == OwnerEmpty {
					t.Fatal("no slot")
				}
				slots[fish.ID] = slot
			}
			if len(f.Steps) < 20 {
				t.Fatal("too few replay steps")
			}
			for step, frame := range f.Steps {
				for _, fish := range frame.Fish {
					slot := slots[fish.ID]
					dx, dy := WanderDirection(HashString(fish.ID+":"), frame.Now-s.Created[slot])
					trail := AdvanceSwimming(g, s, slot, dx, dy, true, AvoidanceOffset(s.AvoidSeed[slot], frame.Now), frame.DT, nil)
					if got := s.Pose(slot); got != fish.Pose || trail != fish.Trail {
						t.Fatalf("step %d fish %s: pose %+v trail %d, want %+v trail %d (intent %d,%d)", step, fish.ID, got, trail, fish.Pose, fish.Trail, dx, dy)
					}
					if (s.Y[slot] == 0 && math.Signbit(s.Y[slot])) != fish.NegativeZeroY {
						t.Fatalf("step %d fish %s: signed zero y differs", step, fish.ID)
					}
				}
				assertOccupancy(t, g, s)
			}
			t.Logf("%d steps x %d fish, zero pose/trail differences", len(f.Steps), len(f.Fish))
		})
	}
}

// Independently rebuild occupancy from poses, including wrapped and fractional cells.
func assertOccupancy(t *testing.T, g *Grid, s *SwimmerTable) {
	t.Helper()
	want := NewGrid(g.Depths)
	for i := 1; i < len(s.Alive); i++ {
		if s.Alive[i] {
			p := s.Pose(uint16(i))
			for _, c := range s.Hull[i].Coords {
				want.AddOwner(p.X+p.Facing*float64(c.X), p.Y+float64(c.Y), uint16(i))
			}
		}
	}
	if g.Owner != want.Owner {
		for i, owner := range g.Owner {
			if owner != want.Owner[i] {
				t.Fatalf("owner at %d,%d: %d != %d", i%WorldWidth, i/WorldWidth, owner, want.Owner[i])
			}
		}
	}
	if len(g.Overlaps) != len(want.Overlaps) || len(g.Fractional) != len(want.Fractional) {
		t.Fatal("sparse occupancy size differs")
	}
	for k, owners := range want.Overlaps {
		if !sameOwners(owners, g.Overlaps[k]) {
			t.Fatalf("overlaps %d: %v != %v", k, g.Overlaps[k], owners)
		}
	}
	for k, owners := range want.Fractional {
		if !sameOwners(owners, g.Fractional[k]) {
			t.Fatalf("fractional %v: %v != %v", k, g.Fractional[k], owners)
		}
	}
}

func sameOwners(a, b []uint16) bool {
	if len(a) != len(b) {
		return false
	}
	for _, x := range a {
		found := false
		for _, y := range b {
			if x == y {
				found = true
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func TestSwimHullDeltas(t *testing.T) {
	pool := HullPool{}
	coords := []CellOffset{{0, 0}, {1, 0}, {0, 1}, {-1, 2}, {2, 2}}
	h := pool.Intern(coords)
	if h != pool.Intern([]CellOffset{{2, 2}, {-1, 2}, {0, 1}, {1, 0}, {0, 0}}) {
		t.Fatal("identical shape not interned")
	}
	if !pool.Intern([]CellOffset{{0, 0}, {0, 0}}).Duplicate {
		t.Fatal("duplicate missing")
	}
	if h.Bounds.Width != 4 || h.Bounds.Height != 3 {
		t.Fatal(h.Bounds)
	}
	wide := pool.Intern([]CellOffset{{0, 0}, {WorldWidth - 1, 0}})
	for _, facing := range wide.turnDeltas {
		for _, delta := range facing {
			if len(delta.Enter)+len(delta.Leave) != 0 {
				t.Fatal("full-width bodies use full occupancy; omit their turn deltas")
			}
		}
	}
	for _, turned := range []bool{false, true} {
		checkPoseDeltas(t, h, coords, turned)
	}
}

func checkPoseDeltas(t *testing.T, h *Hull, coords []CellOffset, turned bool) {
	t.Helper()
	for _, face := range []int{-1, 1} {
		for dy := -1; dy <= 1; dy++ {
			for dx := -1; dx <= 1; dx++ {
				if turned && dx == face {
					d := h.poseDelta(face, dx, dy, true)
					if len(d.Enter)+len(d.Leave) != 0 {
						t.Fatalf("unreachable forward movement after turning: facing %d, dy %d", face, dy)
					}
					continue
				}
				origin, nextFace := dx, face
				if turned {
					origin += face * (h.Bounds.MinX + h.Bounds.MaxX)
					nextFace = -face
				}
				old, next := map[CellOffset]bool{}, map[CellOffset]bool{}
				for _, c := range coords {
					old[CellOffset{c.X * int16(face), c.Y}] = true
					next[CellOffset{c.X*int16(nextFace) + int16(origin), c.Y + int16(dy)}] = true
				}
				d := h.poseDelta(face, dx, dy, turned)
				for _, c := range d.Leave {
					if !old[c] || next[c] {
						t.Fatalf("wrong leave %d,%d,%d: %v", face, dx, dy, c)
					}
					delete(old, c)
				}
				for _, c := range d.Enter {
					p := CellOffset{c.X + int16(origin), c.Y + int16(dy)}
					if old[p] || !next[p] {
						t.Fatalf("wrong enter %d,%d,%d: %v", face, dx, dy, c)
					}
					old[p] = true
				}
				if !reflect.DeepEqual(old, next) {
					t.Fatalf("incomplete delta %d,%d,%d", face, dx, dy)
				}
			}
		}
	}
}

func TestSwimOverlapsAndBounds(t *testing.T) {
	pool := HullPool{}
	one := pool.Intern([]CellOffset{{0, 0}})
	g := NewGrid(flatDepths())
	s := NewSwimmerTable(4)
	a := s.Add(g, "a", Pose{X: 0, Y: 0, Facing: 1, CX: 1}, one, 0, 0)
	b := s.Add(g, "b", Pose{X: 0, Y: 0, Facing: -1}, one, 0, 0)
	if g.Owner[0] != OwnerOverlap {
		t.Fatal("missing overlap")
	}
	if tr := AdvanceSwimming(g, s, a, 1, -1, false, 0, .5, nil); tr != 5 || s.X[a] != 1 || s.Y[a] != 0 {
		t.Fatalf("surface move %d %+v", tr, s.Pose(a))
	}
	if g.Owner[0] != b || g.Owner[1] != a || len(g.Overlaps) != 0 {
		t.Fatal("overlap did not separate")
	}
	c := s.Add(g, "c", Pose{X: 999, Y: 100, Facing: 1, CY: 1}, one, 0, 0)
	if g.Owner[CellIndex(999, 100)] != c {
		t.Fatal("bottom occupancy")
	}
	if tr := AdvanceSwimming(g, s, c, 0, -1, false, 0, .5, nil); tr != 1 || s.Y[c] != 99 {
		t.Fatalf("bottom recovery %d %+v", tr, s.Pose(c))
	}
	assertOccupancy(t, g, s)
	s.Remove(g, b)
	if g.Owner[0] != OwnerEmpty || s.Add(g, "reused", Pose{X: 5, Y: 5, Facing: 1}, one, 0, 0) != b {
		t.Fatal("free list not recycled")
	}
	for _, kind := range []string{"seaweed", "scenery", "food"} {
		t.Run(kind, func(t *testing.T) {
			g := NewGrid(flatDepths())
			s := NewSwimmerTable(1)
			h := pool.Intern([]CellOffset{{0, 0}, {2, 0}, {0, 1}})
			slot := s.Add(g, "turn", Pose{X: 20, Y: 20, Facing: 1}, h, 0, 0)
			switch kind {
			case "seaweed":
				g.SetSeaweed(21, 20, true)
			case "scenery":
				g.SetScenery(21, 20, true)
			case "food":
				g.SetFood(21, 20)
			}
			AdvanceSwimming(g, s, slot, -1, 0, false, 0, 0, nil)
			want := float64(1)
			if kind == "food" {
				want = -1
			}
			if s.Facing[slot] != want {
				t.Fatalf("turn facing %v want %v", s.Facing[slot], want)
			}
			assertOccupancy(t, g, s)
		})
	}
}

func TestSwimColdProbesAndNearest(t *testing.T) {
	pool := HullPool{}
	h := pool.Intern([]CellOffset{{0, 0}, {1, 0}})
	g := NewGrid(flatDepths())
	s := NewSwimmerTable(2)
	a := s.Add(g, "fractional", Pose{X: 999.25, Y: 10, Facing: 1, CX: 1}, h, 0, 0)
	g.SetFood(.25, 10)
	// Legacy current-cell food must be checked too, even if a new cell is clear.
	if tr := AdvanceSwimming(g, s, a, 1, 0, false, 0, 0, nil); tr != 4 {
		t.Fatal("fractional blocked move", tr)
	}
	g.ClearFood(.25, 10)
	s.CX[a] = 1
	if tr := AdvanceSwimming(g, s, a, 1, 0, false, 0, 0, nil); tr != 5 || s.X[a] != .25 {
		t.Fatal("fractional wrap", tr, s.Pose(a))
	}
	assertOccupancy(t, g, s)
	// Explicit predicates override default movement/turn probes.
	s.CX[a] = 1
	probes := &SwimProbes{Fits: func(Pose) bool { return false }, Turns: func(Pose) bool { return false }}
	if tr := AdvanceSwimming(g, s, a, -1, 0, false, 0, 0, probes); tr != 4 || s.Facing[a] != 1 {
		t.Fatal("custom probes", tr, s.Pose(a))
	}
	b := s.Add(g, "duplicate", Pose{X: 10, Y: 10, Facing: 1, CX: 1}, pool.Intern([]CellOffset{{0, 0}, {0, 0}}), 0, 0)
	if tr := AdvanceSwimming(g, s, b, 1, 0, false, 0, 0, nil); tr != 4 {
		t.Fatal("duplicate moved", tr)
	}
	if _, ok := FindNearestFreeSlot(g, s.Hull[b], s.Pose(b), b); ok {
		t.Fatal("duplicate cannot be placed")
	}
	g.SetScenery(50, 50, true)
	p, ok := FindNearestFreeSlot(g, h, Pose{X: 50, Y: 50, Facing: 1}, 0)
	if !ok || p.X != 50 || p.Y != 49 {
		t.Fatalf("nearest tie order %+v %v", p, ok)
	}
	// Fractional coordinates that wrap to an integer column (like 0.9999999999999999 -> 1)
	// must collide with integer placement searches (JS worldKey()) while keeping
	// normal swimming occupancy faithful to JS MovementGrid.index().
	g2 := NewGrid(flatDepths())
	one := pool.Intern([]CellOffset{{0, 0}})
	g2.AddOwner(0.9999999999999999, 10, 7)
	g2.SetScenery(2, 9, true)
	g2.SetScenery(2, 11, true)
	g2.SetScenery(3, 10, true)
	p2, ok := FindNearestFreeSlot(g2, one, Pose{X: 2, Y: 10, Facing: 1}, 8)
	if !ok || (p2.X == 1 && p2.Y == 10) {
		t.Fatalf("nearest free slot overlapped wrapped fractional owner: %+v %v", p2, ok)
	}
	s2 := NewSwimmerTable(2)
	sw := s2.Add(g2, "int-swimmer", Pose{X: 2, Y: 10, Facing: -1, CX: 1}, one, 0, 0)
	if tr := AdvanceSwimming(g2, s2, sw, -1, 0, false, 0, 0, nil); tr != 3 || s2.X[sw] != 1 {
		t.Fatalf("integer swimmer should match JS MovementGrid.index(): trail=%d pose=%+v", tr, s2.Pose(sw))
	}
}

func TestSwimRetainedCellsAndRemainders(t *testing.T) {
	g := NewGrid(flatDepths())
	s := NewSwimmerTable(3)
	pool := HullPool{}
	h := pool.Intern([]CellOffset{{0, 0}, {1, 0}, {2, 0}})
	a := s.Add(g, "a", Pose{X: 10, Y: 10, Facing: 1}, h, 0, 0)
	// Establish ordinary swimming, then introduce a food obstacle in a cell
	// that the next move would retain, not in its precompiled frontier.
	AdvanceSwimming(g, s, a, 0, 0, false, 0, 0, nil)
	g.SetFood(12, 10)
	if tr := AdvanceSwimming(g, s, a, 1, 0, false, 0, 10, nil); tr != 4 || s.CX[a] != 1 {
		t.Fatalf("retained food must block and consume one capped remainder: %d %+v", tr, s.Pose(a))
	}
	g.ClearFood(12, 10)
	if tr := AdvanceSwimming(g, s, a, 1, 0, false, 0, 0, nil); tr != 5 || s.X[a] != 11 || s.CX[a] != 0 {
		t.Fatalf("cleared food must permit exactly one step: %d %+v", tr, s.Pose(a))
	}
	b := s.Add(g, "b", Pose{X: 13, Y: 10, Facing: 1}, pool.Intern([]CellOffset{{0, 0}}), 0, 0)
	s.CX[a] = 1
	if tr := AdvanceSwimming(g, s, a, 1, 0, false, 0, 0, nil); tr != 4 {
		t.Fatal("new overlap in retained cell must block", tr)
	}
	s.Remove(g, b)
	s.CX[a], s.CY[a] = 1, 1
	if tr := AdvanceSwimming(g, s, a, 1, 1, false, 0, 0, nil); tr != 8 || s.X[a] != 12 || s.Y[a] != 11 {
		t.Fatalf("diagonal after overlap drained: %d %+v", tr, s.Pose(a))
	}
	assertOccupancy(t, g, s)
}

func BenchmarkSwim5000(b *testing.B) {
	const n = 5006
	d := flatDepths()
	g := NewGrid(d)
	s := NewSwimmerTable(n)
	pool := HullPool{}
	var shapes [8]*Hull
	for j := range shapes {
		body := make([]CellOffset, 0, j+5)
		for i := 0; i < j+5; i++ {
			body = append(body, CellOffset{int16(i % 4), int16(i / 4)})
		}
		shapes[j] = pool.Intern(body)
	}
	for i := 0; i < n; i++ {
		x, y := float64(i%200*5), float64(i/200*3)
		face := float64(1)
		if i%2 != 0 {
			x += 3
			face = -1
		}
		s.Add(g, fmt.Sprint(i), Pose{X: x, Y: y, Facing: face, CX: float64(i%5) / 5, CY: float64(i%3) / 3}, shapes[i%8], 0, 0)
	}
	for i := 0; i < 200; i += 3 {
		g.SetScenery(float64(i*5+4), float64(i%75), true)
	}
	var intents [n][2]int
	for i := range intents {
		intents[i] = [2]int{i%3 - 1, (i/3)%3 - 1}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for step := 0; step < b.N; step++ {
		for i := uint16(1); i <= n; i++ {
			d := intents[i-1]
			dx, dy := d[0], d[1]
			if step/24%2 != 0 {
				dx, dy = -dx, -dy
			}
			AdvanceSwimming(g, s, i, dx, dy, true, (s.AvoidSeed[i]+uint8(step/24))&3, .5, nil)
		}
	}
}
