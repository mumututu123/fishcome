package sim

import (
	"math"
	"strconv"
)

const (
	WorldWidth  = 1000
	WorldDepth  = 101
	MinFloor    = 80
	MaxFloor    = 100
	TerrainSpan = 50
)

func WrapX(x int) int {
	if uint(x) < WorldWidth {
		return x
	}
	x %= WorldWidth
	if x < 0 {
		x += WorldWidth
	}
	return x
}

// Preserve the JS arithmetic order for legacy fractional coordinates.
func WrapXFloat(x float64) float64 {
	if x < -WorldWidth || x >= 2*WorldWidth {
		return math.Mod(math.Mod(x, WorldWidth)+WorldWidth, WorldWidth)
	}
	if x >= WorldWidth {
		x -= WorldWidth
	}
	x += WorldWidth
	if x >= 2*WorldWidth {
		return x - 2*WorldWidth
	}
	if x >= WorldWidth {
		return x - WorldWidth
	}
	return x
}

func DeltaX(x, ref float64) float64 { return WrapXFloat(x-ref+WorldWidth/2) - WorldWidth/2 }

type Terrain struct {
	Version   int               `json:"version"`
	Seed      string            `json:"seed"`
	CreatedAt int64             `json:"createdAt"`
	Depths    [WorldWidth]uint8 `json:"depths"`
}

func MakeTerrain(seed string, createdAt int64) Terrain {
	t := Terrain{Version: 1, Seed: seed, CreatedAt: createdAt}
	var anchors [WorldWidth / TerrainSpan]float64
	for i := range anchors {
		anchors[i] = float64(MinFloor + HashString("seabed:"+seed+":"+strconv.Itoa(i))%(MaxFloor-MinFloor+1))
	}
	for x := range t.Depths {
		i, f := x/TerrainSpan, float64(x%TerrainSpan)/TerrainSpan
		v := float64(anchors[i]*(1-f)) + float64(anchors[(i+1)%len(anchors)]*f)
		t.Depths[x] = uint8(math.Floor(v + .5))
	}
	return t
}

func ChooseTerrain(left, right Terrain, rulesV2 ...bool) Terrain {
	if left.CreatedAt < right.CreatedAt || left.CreatedAt == right.CreatedAt && ruleComparator(compareUTF16, rulesV2...)(left.Seed, right.Seed) <= 0 {
		return left
	}
	return right
}

func WaterAt(depths *[WorldWidth]uint8, x, y float64) bool {
	return !math.IsNaN(x) && !math.IsInf(x, 0) && y >= 0 && y < float64(depths[int(WrapXFloat(x))])
}

type Monument struct {
	X, Y int
	Rows [5]string
}

const MonumentWidth = 8

func MonumentForDepths(depths *[WorldWidth]uint8) Monument {
	m := Monument{X: 610, Rows: [5]string{"  ____  ", " /记忆\\ ", " | 口 | ", " |____| ", "________"}}
	floor := int(depths[m.X])
	for x := m.X + 1; x < m.X+MonumentWidth; x++ {
		floor = min(floor, int(depths[WrapX(x)]))
	}
	m.Y = floor - len(m.Rows)
	return m
}
