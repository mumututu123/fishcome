package sim

import (
	"encoding/json"
	"math"
	"os/exec"
	"reflect"
	"strings"
	"testing"
)

func nodeJSON(t *testing.T, dst any, args ...string) {
	t.Helper()
	cmd := exec.Command("node", args...)
	cmd.Dir = "../.."
	out, err := cmd.Output()
	if err != nil {
		if e, ok := err.(*exec.ExitError); ok {
			t.Fatalf("node: %v\n%s", err, e.Stderr)
		}
		t.Fatal(err)
	}
	if err := json.Unmarshal(out, dst); err != nil {
		t.Fatal(err)
	}
}

// Go strings carry lone UTF-16 surrogates as WTF-8 bytes, without replacing
// them with U+FFFD (as encoding/json or unicode/utf8 normally would).
func wtf8(units []uint16) string {
	var b strings.Builder
	for i := 0; i < len(units); i++ {
		u := units[i]
		if u >= 0xd800 && u <= 0xdbff && i+1 < len(units) && units[i+1] >= 0xdc00 && units[i+1] <= 0xdfff {
			b.WriteRune(0x10000 + (rune(u)-0xd800)*1024 + rune(units[i+1]) - 0xdc00)
			i++
		} else if u >= 0xd800 && u <= 0xdfff {
			b.Write([]byte{byte(0xe0 | u>>12), byte(0x80 | (u>>6)&63), byte(0x80 | u&63)})
		} else {
			b.WriteRune(rune(u))
		}
	}
	return b.String()
}

const sampleJS = `
const samples = ['', 'fish', '\u6c34\u9c7c', '\u{1f469}\u200d\u{1f4bb}', '\u{1f420}', '\ud800', '\udfff', '\ud800A\udc00'];
for (let i = 0; i < 1000; i++) samples.push(samples[i % 8] + ':' + i + String.fromCharCode((i * 317) & 65535));
const units = s => Array.from({length:s.length}, (_,i) => s.charCodeAt(i));
`

func TestHashNodeParity(t *testing.T) {
	var rows []struct {
		Units  []uint16
		Hashes []uint32
	}
	nodeJSON(t, &rows, "--input-type=module", "-e", `import {hash} from './www/world-hash.js';`+sampleJS+`
console.log(JSON.stringify(samples.map(s => ({units:units(s), hashes:[hash(s), ...[0,1,2,3].map(seed=>hash(s,seed))]}))));`)
	if len(rows) < 1000 {
		t.Fatal("insufficient samples")
	}
	for i, row := range rows {
		s := wtf8(row.Units)
		if got := EncodeWTF16(s); !reflect.DeepEqual(got, row.Units) {
			t.Fatalf("sample %d: UTF-16 %x != %x", i, got, row.Units)
		}
		if got := HashString(s); got != row.Hashes[0] {
			t.Fatalf("sample %d default: %d != %d", i, got, row.Hashes[0])
		}
		if got := WorldHashUTF16(row.Units, DefaultHashSeed); got != row.Hashes[0] {
			t.Fatalf("sample %d UTF-16 default: %d != %d", i, got, row.Hashes[0])
		}
		for seed := uint32(0); seed < 4; seed++ {
			if got := WorldHashUTF16(row.Units, seed); got != row.Hashes[seed+1] {
				t.Fatalf("sample %d seed %d: %d != %d", i, seed, got, row.Hashes[seed+1])
			}
			if got := HashStringSeed(s, seed); got != row.Hashes[seed+1] {
				t.Fatalf("string sample %d seed %d: %d != %d", i, seed, got, row.Hashes[seed+1])
			}
		}
	}
	t.Logf("%d JS hash samples, five seeds each", len(rows))
}

func TestTerrainNodeParity(t *testing.T) {
	var rows []struct {
		Units  []uint16
		Depths [WorldWidth]uint8
		Y      int
	}
	nodeJSON(t, &rows, "--input-type=module", "-e", `import {makeTerrain} from './www/geography.js'; import {monumentForDepths} from './www/world-constants.js';`+sampleJS+`
console.log(JSON.stringify(samples.map(s=>{const {depths}=makeTerrain(s,123);return {units:units(s),depths,y:monumentForDepths(depths).y}})));`)
	if len(rows) < 1000 {
		t.Fatal("insufficient samples")
	}
	for i, row := range rows {
		seed := wtf8(row.Units)
		got := MakeTerrain(seed, 123)
		if got.Version != 1 || got.Seed != seed || got.CreatedAt != 123 || got.Depths != row.Depths {
			t.Fatalf("terrain %d differs", i)
		}
		if m := MonumentForDepths(&got.Depths); m.X != 610 || m.Y != row.Y || len(m.Rows) != 5 {
			t.Fatalf("monument %d: %+v", i, m)
		}
	}
	// JS string ordering is by UTF-16 code units, not UTF-8 or code points.
	a, b := MakeTerrain("\U00010000", 1), MakeTerrain("\ue000", 1)
	if ChooseTerrain(b, a) != a || ChooseTerrain(a, b) != a {
		t.Fatal("UTF-16 tie break")
	}
	b.CreatedAt = 0
	if ChooseTerrain(a, b) != b {
		t.Fatal("earliest creation wins")
	}
	t.Logf("%d JS terrain samples (1,000 depths each)", len(rows))
}

func TestTerrainCoordinates(t *testing.T) {
	var rows []struct{ X, Ref, Wrap, Delta float64 }
	nodeJSON(t, &rows, "--input-type=module", "-e", `import {wrapX,deltaX} from './www/geography.js';const xs=[-3000,-2000.25,-1000,-999.9,-0.1,-0,0,0.1,0.25,999.75,1000,1999.9,2000,3000.25,Number.MAX_SAFE_INTEGER-2099]; console.log(JSON.stringify(xs.flatMap(x=>xs.map(ref=>({x,ref,wrap:wrapX(x),delta:deltaX(x,ref)})))));`)
	for _, row := range rows {
		if got := WrapXFloat(row.X); got != row.Wrap {
			t.Fatalf("wrap(%v)=%v want %v", row.X, got, row.Wrap)
		}
		if got := DeltaX(row.X, row.Ref); got != row.Delta {
			t.Fatalf("delta(%v,%v)=%v want %v", row.X, row.Ref, got, row.Delta)
		}
	}
	depths := flatDepths()
	depths[999] = 80
	if !WaterAt(&depths, -0.25, 79.9) || WaterAt(&depths, -0.25, 80) || WaterAt(&depths, 0, 100) || !WaterAt(&depths, 0, math.Copysign(0, -1)) || WaterAt(&depths, math.NaN(), 1) || WaterAt(&depths, 0, math.Inf(1)) {
		t.Fatal("water bounds")
	}
	if WrapX(-3001) != 999 || WrapX(3001) != 1 {
		t.Fatal("integer wrapping")
	}
}

func flatDepths() (d [WorldWidth]uint8) {
	for i := range d {
		d[i] = MaxFloor
	}
	return
}

func TestGridOverlapAndBounds(t *testing.T) {
	g := NewGrid(flatDepths())
	if GridCells != 101000 || FoodBitWords != 1579 {
		t.Fatal("grid dimensions")
	}
	for y := 0; y < WorldDepth; y++ {
		g.AddOwner(-1, float64(y), 1)
		idx := CellIndex(999, y)
		if g.Owner[idx] != 1 {
			t.Fatal(y)
		}
		g.RemoveOwner(999, float64(y), 1)
		if g.Owner[idx] != OwnerEmpty {
			t.Fatal(y)
		}
	}
	idx := CellIndex(0, 100)
	for slot := uint16(1); slot <= 300; slot++ {
		g.AddOwner(1000, 100, slot)
		g.AddOwner(0, 100, slot)
	}
	if g.Owner[idx] != OwnerOverlap || len(g.Overlaps[idx]) != 300 {
		t.Fatal("lost owners or duplicate owners")
	}
	for slot := uint16(300); slot > 1; slot-- {
		g.RemoveOwner(0, 100, slot)
		g.RemoveOwner(0, 100, slot)
	}
	if g.Owner[idx] != 1 || len(g.Overlaps) != 0 {
		t.Fatal("overlap did not downgrade")
	}
	g.RemoveOwner(0, 100, 1)
	if g.Owner[idx] != OwnerEmpty {
		t.Fatal("overlap did not drain")
	}
	g.AddOwner(-0.25, -1, 1)
	g.AddOwner(999.75, -1, 2)
	if got := g.Fractional[FracKey{999.75, -1}]; !reflect.DeepEqual(got, []uint16{1, 2}) {
		t.Fatal(got)
	}
	g.RemoveOwner(999.75, -1, 1)
	g.RemoveOwner(999.75, -1, 2)
	if len(g.Fractional) != 0 {
		t.Fatal("fractional occupancy did not drain")
	}
}

func TestGridFlagsAndDistance(t *testing.T) {
	g := NewGrid(flatDepths())
	g.SetScenery(999, 100, true)
	g.SetFood(999, 100)
	g.SetSeaweed(999, 100, true)
	i := CellIndex(999, 100)
	if !g.HasFood(999, 100) || g.Flags[i]&(FlagMoves|FlagTurns) != FlagMoves|FlagTurns || g.FoodBits[i/64]&(uint64(1)<<uint(i%64)) == 0 {
		t.Fatal("last cell food/flags")
	}
	g.SetScenery(999, 100, false)
	g.ClearFood(999, 100)
	if g.HasFood(999, 100) || g.Flags[i]&(FlagMoves|FlagTurns) != FlagTurns {
		t.Fatal("seaweed should block turning only")
	}
	g.SetSeaweed(999, 100, false)
	if g.Flags[i] != 0 {
		t.Fatal("flags did not clear")
	}
	g.SetScenery(999, 100, true)
	g.SetScenery(10, 10, true)
	g.RecomputeSceneryDist()
	for _, c := range []struct {
		x, y int
		d    uint8
	}{{999, 100, 0}, {0, 100, 1}, {1, 99, 3}, {10, 10, 0}, {12, 9, 3}, {500, 50, 255}} {
		if got := g.SceneryDist[CellIndex(c.x, c.y)]; got != c.d {
			t.Fatalf("distance %d,%d=%d want %d", c.x, c.y, got, c.d)
		}
	}
	g.SetScenery(999, 100, false)
	g.SetScenery(10, 10, false)
	g.RecomputeSceneryDist()
	if g.SceneryDist[i] != 255 {
		t.Fatal("removed scenery still in distance field")
	}
}
