package sim

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash/crc32"
	"io"
	"math"
	"slices"
	"sort"
)

const deltaHeaderSize = 45
const maxDeltaBytes = 64 << 20

// DeltaTracker owns an immutable checkpoint representation. It must be captured
// before stepping: the simulation mutates records in place.
type DeltaTracker struct {
	Tick           int64
	LayoutRevision uint64
	data           json.RawMessage
	viewCRC        uint32
}

func NewDeltaTracker(w *AmbientWorld) (*DeltaTracker, error) {
	raw, err := json.Marshal(w)
	if err != nil {
		return nil, err
	}
	return &DeltaTracker{Tick: w.Tick, LayoutRevision: w.layoutRevision, data: raw, viewCRC: viewChecksum(w)}, nil
}

func (w *AmbientWorld) LayoutRevision() uint64 { return w.layoutRevision }

func EncodeStepDelta(prev, curr *DeltaTracker, w *AmbientWorld) ([]byte, error) {
	if prev == nil || curr == nil || curr.Tick != w.Tick || curr.LayoutRevision != w.layoutRevision {
		return nil, errors.New("invalid delta trackers")
	}
	out := make([]byte, deltaHeaderSize)
	copy(out, "FCD1")
	out[4] = 1
	binary.LittleEndian.PutUint64(out[5:], uint64(prev.Tick))
	binary.LittleEndian.PutUint64(out[13:], uint64(curr.Tick))
	binary.LittleEndian.PutUint64(out[21:], prev.LayoutRevision)
	binary.LittleEndian.PutUint64(out[29:], curr.LayoutRevision)
	binary.LittleEndian.PutUint32(out[37:], crc32.ChecksumIEEE(prev.data))
	binary.LittleEndian.PutUint32(out[41:], crc32.ChecksumIEEE(curr.data))
	return encodeWorldPatch(out, prev.data, curr.data, curr.Tick-prev.Tick, curr.Tick)
}

// A patch addresses existing map records by sorted ordinal, and inserts new
// records by key. Nested records and ordered character arrays use the same
// representation. Literal replacements preserve signed JSON and float64
// precision, including less common fractional motion.
func appendPatch(out, old, next []byte) []byte {
	if bytes.Equal(old, next) {
		return append(out, 0)
	}
	if len(old) > 0 && len(next) > 0 && old[0] == '{' && next[0] == '{' {
		var a, b map[string]json.RawMessage
		if json.Unmarshal(old, &a) == nil && json.Unmarshal(next, &b) == nil {
			keys := sortedRawKeys(a)
			var changes []byte
			count, last := 0, 0
			for i, k := range keys {
				n, ok := b[k]
				if ok && bytes.Equal(a[k], n) {
					continue
				}
				changes = binary.AppendUvarint(changes, uint64(i-last))
				last = i
				if !ok {
					changes = append(changes, 4)
				} else {
					changes = appendPatch(changes, a[k], n)
				}
				count++
			}
			out = append(out, 2)
			out = binary.AppendUvarint(out, uint64(count))
			out = append(out, changes...)
			added := make([]string, 0)
			for k := range b {
				if _, ok := a[k]; !ok {
					added = append(added, k)
				}
			}
			slices.Sort(added)
			out = binary.AppendUvarint(out, uint64(len(added)))
			for _, k := range added {
				out = appendBytes(out, []byte(k))
				out = appendBytes(out, b[k])
			}
			// Ordered object tables (bonds, illnesses, legends and signed
			// records) must retain their original JSON member order.
			expected := retainedOrder(old, b, added)
			actual := rawObjectKeys(next)
			if slices.Equal(expected, actual) {
				return binary.AppendUvarint(out, 0)
			}
			sorted := sortedRawKeys(b)
			out = binary.AppendUvarint(out, uint64(len(actual)))
			for _, key := range actual {
				i, _ := slices.BinarySearch(sorted, key)
				out = binary.AppendUvarint(out, uint64(i))
			}
			return out
		}
	}
	if len(old) > 0 && len(next) > 0 && old[0] == '[' && next[0] == '[' {
		var a, b []json.RawMessage
		if json.Unmarshal(old, &a) == nil && json.Unmarshal(next, &b) == nil {
			if keyed, ok := appendKeyedArray(out, a, b); ok {
				return keyed
			}
			if len(a) != len(b) {
				return appendBytes(append(out, 1), next)
			}
			var changes []byte
			count, last := 0, 0
			for i := range a {
				if !bytes.Equal(a[i], b[i]) {
					changes = binary.AppendUvarint(changes, uint64(i-last))
					last = i
					changes = appendPatch(changes, a[i], b[i])
					count++
				}
			}
			out = append(out, 3)
			out = binary.AppendUvarint(out, uint64(count))
			return append(out, changes...)
		}
	}
	return appendBytes(append(out, 1), next)
}

func sortedRawKeys(m map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
func appendBytes(out, b []byte) []byte {
	out = binary.AppendUvarint(out, uint64(len(b)))
	return append(out, b...)
}

type patchReader struct {
	raw []byte
	err error
}

func (r *patchReader) byte() byte {
	if len(r.raw) == 0 {
		r.err = io.ErrUnexpectedEOF
		return 255
	}
	v := r.raw[0]
	r.raw = r.raw[1:]
	return v
}
func (r *patchReader) number() int {
	v, n := binary.Uvarint(r.raw)
	if n <= 0 || v > maxDeltaBytes {
		r.err = errors.New("invalid delta integer")
		return 0
	}
	r.raw = r.raw[n:]
	return int(v)
}
func (r *patchReader) bytes() []byte {
	n := r.number()
	if n > len(r.raw) {
		r.err = io.ErrUnexpectedEOF
		return nil
	}
	v := r.raw[:n]
	r.raw = r.raw[n:]
	return v
}

func (r *patchReader) patch(old json.RawMessage, depth int) json.RawMessage {
	if depth > 64 || r.err != nil {
		r.err = errors.New("invalid delta nesting")
		return nil
	}
	switch r.byte() {
	case 0:
		return old
	case 1:
		return r.bytes()
	case 2:
		var m map[string]json.RawMessage
		if json.Unmarshal(old, &m) != nil || m == nil {
			r.err = errors.New("invalid delta map base")
			return nil
		}
		keys := sortedRawKeys(m)
		n := r.number()
		if n > len(keys) {
			r.err = errors.New("invalid delta count")
			return nil
		}
		at := 0
		for i := 0; i < n && r.err == nil; i++ {
			gap := r.number()
			at += gap
			if at >= len(keys) || (i > 0 && gap == 0) || len(r.raw) == 0 {
				r.err = errors.New("invalid delta map index")
				break
			}
			k := keys[at]
			if r.raw[0] == 4 {
				r.raw = r.raw[1:]
				delete(m, k)
			} else {
				m[k] = r.patch(m[k], depth+1)
			}
		}
		added := r.number()
		if added > len(r.raw)/2 || added > 1000000 {
			r.err = errors.New("invalid delta insert count")
			return nil
		}
		inserted := make([]string, 0, added)
		for i := 0; i < added && r.err == nil; i++ {
			k := string(r.bytes())
			if _, ok := m[k]; ok {
				r.err = errors.New("duplicate delta key")
				break
			}
			m[k] = r.bytes()
			inserted = append(inserted, k)
		}
		order := retainedOrder(old, m, inserted)
		nOrder := r.number()
		if nOrder > 0 {
			keys := sortedRawKeys(m)
			if nOrder != len(keys) {
				r.err = errors.New("invalid delta member order")
				return nil
			}
			order = make([]string, 0, nOrder)
			seen := make([]bool, nOrder)
			for i := 0; i < nOrder && r.err == nil; i++ {
				at := r.number()
				if at >= len(keys) || seen[at] {
					r.err = errors.New("duplicate delta member")
					break
				}
				seen[at] = true
				order = append(order, keys[at])
			}
		}
		if r.err != nil {
			return nil
		}
		return marshalRawObject(m, order)
	case 5:
		return r.keyedArray(old, depth)
	case 3:
		var a []json.RawMessage
		if json.Unmarshal(old, &a) != nil || a == nil {
			r.err = errors.New("invalid delta array base")
			return nil
		}
		n := r.number()
		if n > len(a) {
			r.err = errors.New("invalid delta array count")
			return nil
		}
		at := 0
		for i := 0; i < n && r.err == nil; i++ {
			gap := r.number()
			at += gap
			if at >= len(a) || (i > 0 && gap == 0) {
				r.err = errors.New("invalid delta array index")
				break
			}
			a[at] = r.patch(a[at], depth+1)
		}
		b, err := json.Marshal(a)
		if err != nil {
			r.err = err
		}
		return b
	default:
		r.err = errors.New("invalid delta opcode")
		return nil
	}
}

func ApplyStepDelta(w *AmbientWorld, raw []byte) error {
	if len(raw) < deltaHeaderSize || len(raw) > maxDeltaBytes || string(raw[:4]) != "FCD1" || raw[4] != 1 {
		return errors.New("invalid delta header")
	}
	if int64(binary.LittleEndian.Uint64(raw[5:])) != w.Tick || binary.LittleEndian.Uint64(raw[21:]) != w.layoutRevision {
		return errors.New("delta base mismatch")
	}
	old, err := json.Marshal(w)
	if err != nil {
		return err
	}
	if crc32.ChecksumIEEE(old) != binary.LittleEndian.Uint32(raw[37:]) {
		return errors.New("delta base checksum mismatch")
	}
	r := patchReader{raw: raw[deltaHeaderSize:]}
	base, err := r.poseBase(old, int64(binary.LittleEndian.Uint64(raw[13:]))-w.Tick, int64(binary.LittleEndian.Uint64(raw[13:])))
	if err != nil {
		return err
	}
	data := r.patch(base, 0)
	if r.err != nil {
		return r.err
	}
	if len(r.raw) != 0 {
		return errors.New("trailing delta data")
	}
	var next AmbientWorld
	if err = json.Unmarshal(data, &next); err != nil {
		return err
	}
	for _, f := range next.Fishes {
		if f == nil {
			return errors.New("nil fish in delta")
		}
	}
	for _, c := range next.Cells {
		if c == nil {
			return errors.New("nil cell in delta")
		}
	}
	if next.Tick != int64(binary.LittleEndian.Uint64(raw[13:])) {
		return errors.New("delta target mismatch")
	}
	next.layoutRevision = binary.LittleEndian.Uint64(raw[29:])
	next.RulesV2 = w.RulesV2
	next.Depths = MakeTerrain(next.TerrainSeed, next.Roots[next.TerrainSeed]).Depths
	if next.TerrainSeed == w.TerrainSeed {
		next.Depths = w.Depths
	}
	next.ArchivedLastMeals = w.ArchivedLastMeals
	next.ArchivedGrassMeals = w.ArchivedGrassMeals
	canonical, err := json.Marshal(&next)
	if err != nil {
		return err
	}
	if crc32.ChecksumIEEE(canonical) != binary.LittleEndian.Uint32(raw[41:]) {
		return errors.New("delta target checksum mismatch")
	}
	*w = next
	return nil
}

func EncodeMeshDeltaGzip(raw []byte) ([]byte, error) {
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	if _, err := z.Write(raw); err != nil {
		_ = z.Close()
		return nil, err
	}
	err := z.Close()
	return b.Bytes(), err
}
func DecodeMeshDeltaGzip(raw []byte) ([]byte, error) {
	z, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	defer z.Close()
	b, err := io.ReadAll(io.LimitReader(z, maxDeltaBytes+1))
	if err == nil && len(b) > maxDeltaBytes {
		err = errors.New("delta exceeds size limit")
	}
	return b, err
}

// The wire header is 25 bytes, followed by fixed 16-byte records. Index is
// always the position in the topology's fishOrder.
func EncodePoseFrame(w *AmbientWorld, order []string, trails []uint8, topologyRev uint64) []byte {
	b := make([]byte, 25+16*len(order))
	copy(b, "FCP1")
	binary.LittleEndian.PutUint64(b[5:], uint64(w.Tick))
	binary.LittleEndian.PutUint64(b[13:], topologyRev)
	binary.LittleEndian.PutUint32(b[21:], uint32(len(order)))
	for i, id := range order {
		f := w.Fishes[id]
		p := b[25+i*16:]
		binary.LittleEndian.PutUint32(p, uint32(i))
		if f == nil {
			continue
		}
		binary.LittleEndian.PutUint32(p[4:], math.Float32bits(float32(f.X)))
		binary.LittleEndian.PutUint32(p[8:], math.Float32bits(float32(f.Y)))
		p[12] = byte(int8(f.Facing))
		p[13] = 4
		if i < len(trails) {
			p[13] = trails[i]
		}
		if IllnessOf(w.Population, id) != nil {
			binary.LittleEndian.PutUint16(p[14:], 1)
		}
	}
	return b
}

// Pose records use the old hull dimensions and step duration to encode the
// ordinary accumulator update without quantizing it. Arbitrary corrections
// and fractional imported poses escape to exact IEEE 754 values.
type deltaHull struct {
	n                      int
	minX, maxX, minY, maxY float64
}

func deltaHulls(cells []*CharCell) map[string]deltaHull {
	m := map[string]deltaHull{}
	for _, c := range cells {
		if c.Kind != "fish" {
			continue
		}
		h := m[c.Entity]
		if h.n == 0 {
			h.minX, h.maxX, h.minY, h.maxY = c.X, c.X, c.Y, c.Y
		}
		h.n++
		h.minX = min(h.minX, c.X)
		h.maxX = max(h.maxX, c.X)
		h.minY = min(h.minY, c.Y)
		h.maxY = max(h.maxY, c.Y)
		m[c.Entity] = h
	}
	return m
}
func (h deltaHull) increments(dt int64) (float64, float64) {
	if h.n == 0 {
		return 0, 0
	}
	d := min(1, max(0, float64(dt)/1000))
	return (swimSpeed * (h.maxX - h.minX + 1) / float64(h.n)) * d, (swimSpeed * (h.maxY - h.minY + 1) / float64(h.n)) * d
}
func appendFloat(out []byte, v float64) []byte {
	return binary.LittleEndian.AppendUint64(out, math.Float64bits(v))
}
func (r *patchReader) float() float64 {
	if len(r.raw) < 8 {
		r.err = io.ErrUnexpectedEOF
		return 0
	}
	v := math.Float64frombits(binary.LittleEndian.Uint64(r.raw))
	r.raw = r.raw[8:]
	return v
}
func appendAxis(out []byte, a, b float64) []byte {
	d := b - a
	if d >= -127 && d <= 127 && d == math.Trunc(d) && WrapXFloat(a+d) == b {
		return append(out, byte(int8(d)))
	}
	for _, wrapped := range []float64{d + WorldWidth, d - WorldWidth} {
		if wrapped >= -127 && wrapped <= 127 && wrapped == math.Trunc(wrapped) && WrapXFloat(a+wrapped) == b {
			return append(out, byte(int8(wrapped)))
		}
	}
	return appendFloat(append(out, 128), b)
}
func (r *patchReader) axis(a float64, wrap bool) float64 {
	v := r.byte()
	if v == 128 {
		return r.float()
	}
	a += float64(int8(v))
	if wrap {
		return WrapXFloat(a)
	}
	return a
}
func advanceCredit(a, inc float64) float64 {
	v := capped(a + inc)
	if v >= 1 {
		v--
	}
	return v
}
func appendCredit(out []byte, a, b, inc float64) []byte {
	switch b {
	case 0:
		return append(out, 0)
	case advanceCredit(a, inc):
		return append(out, 1)
	case a:
		return append(out, 2)
	}
	return appendFloat(append(out, 3), b)
}
func (r *patchReader) credit(a, inc float64) float64 {
	switch r.byte() {
	case 0:
		return 0
	case 1:
		return advanceCredit(a, inc)
	case 2:
		return a
	case 3:
		return r.float()
	}
	r.err = errors.New("invalid accumulator encoding")
	return 0
}
func fishRows(raw []byte) (map[string]json.RawMessage, map[string]*FishState, map[string]deltaHull, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, nil, nil, err
	}
	var fish map[string]*FishState
	var cells []*CharCell
	if err := json.Unmarshal(m["fishes"], &fish); err != nil {
		return nil, nil, nil, err
	}
	if err := json.Unmarshal(m["cells"], &cells); err != nil {
		return nil, nil, nil, err
	}
	return m, fish, deltaHulls(cells), nil
}
func encodeWorldPatch(out, old, next []byte, dt, tick int64) ([]byte, error) {
	base, fish, hulls, err := fishRows(old)
	if err != nil {
		return nil, err
	}
	var target struct {
		Fishes map[string]*FishState `json:"fishes"`
	}
	if err = json.Unmarshal(next, &target); err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(fish))
	for id := range fish {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	var rows []byte
	last, count := 0, 0
	for i, id := range ids {
		a, b := fish[id], target.Fishes[id]
		if a == nil || b == nil {
			continue
		}
		var mask byte
		if a.X != b.X {
			mask |= 1
		}
		if a.Y != b.Y {
			mask |= 2
		}
		if a.Facing != b.Facing {
			mask |= 4
		}
		if a.CX != b.CX {
			mask |= 8
		}
		if a.CY != b.CY {
			mask |= 16
		}
		if a.PosAt != b.PosAt {
			mask |= 32
		}
		if mask == 0 {
			continue
		}
		rows = binary.AppendUvarint(rows, uint64(i-last))
		last = i
		count++
		ordinary := b.PosAt == tick
		if mask&32 != 0 && !ordinary {
			mask |= 64
		}
		rows = append(rows, mask)
		if mask&1 != 0 { // X may be an imported unwrapped fractional coordinate.
			if b.X >= 0 && b.X < WorldWidth {
				rows = appendAxis(rows, a.X, b.X)
			} else {
				rows = appendFloat(append(rows, 128), b.X)
			}
		}
		if mask&2 != 0 {
			d := b.Y - a.Y
			if d >= -127 && d <= 127 && d == math.Trunc(d) && a.Y+d == b.Y {
				rows = append(rows, byte(int8(d)))
			} else {
				rows = appendFloat(append(rows, 128), b.Y)
			}
		}
		if mask&4 != 0 {
			rows = appendFloat(rows, b.Facing)
		}
		dx, dy := hulls[id].increments(dt)
		if mask&8 != 0 {
			rows = appendCredit(rows, a.CX, b.CX, dx)
		}
		if mask&16 != 0 {
			rows = appendCredit(rows, a.CY, b.CY, dy)
		}
		if mask&64 != 0 {
			rows = binary.LittleEndian.AppendUint64(rows, uint64(b.PosAt))
		}
		a.X, a.Y, a.Facing, a.CX, a.CY, a.PosAt = b.X, b.Y, b.Facing, b.CX, b.CY, b.PosAt
	}
	out = binary.AppendUvarint(out, uint64(count))
	out = append(out, rows...)
	base["fishes"], err = json.Marshal(fish)
	if err != nil {
		return nil, err
	}
	modified, err := json.Marshal(base)
	if err != nil {
		return nil, err
	}
	return appendPatch(out, modified, next), nil
}
func (r *patchReader) poseBase(old []byte, dt, tick int64) ([]byte, error) {
	base, fish, hulls, err := fishRows(old)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(fish))
	for id := range fish {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	count := r.number()
	if count > len(ids) {
		return nil, errors.New("invalid pose count")
	}
	at := 0
	for i := 0; i < count && r.err == nil; i++ {
		gap := r.number()
		at += gap
		if at >= len(ids) || (i > 0 && gap == 0) {
			return nil, errors.New("invalid pose index")
		}
		f := fish[ids[at]]
		if f == nil {
			return nil, errors.New("missing fish pose")
		}
		mask := r.byte()
		if mask&128 != 0 {
			return nil, errors.New("invalid pose mask")
		}
		if mask&1 != 0 {
			f.X = r.axis(f.X, true)
		}
		if mask&2 != 0 {
			f.Y = r.axis(f.Y, false)
		}
		if mask&4 != 0 {
			f.Facing = r.float()
		}
		dx, dy := hulls[ids[at]].increments(dt)
		if mask&8 != 0 {
			f.CX = r.credit(f.CX, dx)
		}
		if mask&16 != 0 {
			f.CY = r.credit(f.CY, dy)
		}
		if mask&32 != 0 {
			f.PosAt = tick
		}
		if mask&64 != 0 {
			if len(r.raw) < 8 {
				return nil, io.ErrUnexpectedEOF
			}
			f.PosAt = int64(binary.LittleEndian.Uint64(r.raw))
			r.raw = r.raw[8:]
		}
	}
	if r.err != nil {
		return nil, r.err
	}
	base["fishes"], err = json.Marshal(fish)
	if err != nil {
		return nil, err
	}
	return json.Marshal(base)
}

// RestoreLayoutRevision restores the wire revision after loading a checkpoint.
func (w *AmbientWorld) RestoreLayoutRevision(rev uint64) { w.layoutRevision = rev; w.workspace = nil }

// DecodeWorld accepts native checkpoints and browser migration checkpoints.
// Browser character tables are objects; their insertion order is significant.
func DecodeWorld(raw []byte) (*AmbientWorld, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	if chars := fields["chars"]; len(chars) > 0 && string(chars) != "null" {
		d := json.NewDecoder(bytes.NewReader(chars))
		if _, err := d.Token(); err != nil {
			return nil, err
		}
		cells := make([]*CharCell, 0)
		for d.More() {
			if _, err := d.Token(); err != nil {
				return nil, err
			}
			var c CharCell
			if err := d.Decode(&c); err != nil {
				return nil, err
			}
			cells = append(cells, &c)
		}
		if _, err := d.Token(); err != nil {
			return nil, err
		}
		var err error
		fields["cells"], err = json.Marshal(cells)
		if err != nil {
			return nil, err
		}
	}
	normalized, err := json.Marshal(fields)
	if err != nil {
		return nil, err
	}
	var w AmbientWorld
	if err = json.Unmarshal(normalized, &w); err != nil {
		return nil, err
	}
	for _, f := range w.Fishes {
		if f == nil {
			return nil, errors.New("nil checkpoint fish")
		}
	}
	for _, c := range w.Cells {
		if c == nil {
			return nil, errors.New("nil checkpoint cell")
		}
	}
	for _, op := range w.Ops {
		if op == nil {
			return nil, errors.New("nil checkpoint operation")
		}
	}
	if len(w.Roots) == 0 {
		return nil, errors.New("missing world roots")
	}
	if t := fields["terrain"]; len(t) > 0 {
		var terrain Terrain
		if json.Unmarshal(t, &terrain) == nil && terrain.Seed != "" {
			w.TerrainSeed = terrain.Seed
		}
	}
	if w.ID == "" {
		ids := make([]string, 0, len(w.Roots))
		for id := range w.Roots {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		w.ID = ids[0]
	}
	if w.TerrainSeed == "" {
		w.TerrainSeed = worldTerrain(&w).Seed
	}
	w.Depths = MakeTerrain(w.TerrainSeed, w.Roots[w.TerrainSeed]).Depths
	w.RulesV2 = true
	if w.Cells == nil {
		w.Cells = []*CharCell{}
	}
	if w.Fishes == nil {
		w.Fishes = map[string]*FishState{}
	}
	if w.Scenes == nil {
		w.Scenes = map[string]*SceneState{}
	}
	if w.Ops == nil {
		w.Ops = map[string]*Operation{}
	}
	if w.Participants == nil {
		w.Participants = map[string]string{}
	}
	if w.Breeding == nil {
		w.Breeding = map[string]*BreedingRecord{}
	}
	w.Ambient = true
	return &w, nil
}

func FishOrder(w *AmbientWorld) []string {
	ids := make([]string, 0, len(w.Fishes))
	for id := range w.Fishes {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

func BuildViewState(w *AmbientWorld, actor string) map[string]any {
	order := FishOrder(w)
	bodies := feedingGroups(w.Cells)
	fishes := make([]map[string]any, 0, len(order))
	mine := make([]*FishState, 0)
	sick := make([]string, 0)
	for _, id := range order {
		f := w.Fishes[id]
		if f == nil {
			continue
		}
		body := bodies[id]
		bounds := map[string]float64{}
		if len(body) > 0 {
			b := feedingBounds(body)
			bounds = map[string]float64{"minX": b.minX, "maxX": b.maxX, "minY": b.minY, "maxY": b.maxY}
		}
		fish := map[string]any{"id": id, "x": f.X, "y": f.Y, "facing": f.Facing, "cx": f.CX, "cy": f.CY, "cells": body, "bounds": bounds, "actor": f.Actor, "name": f.Name, "nick": f.Nick, "gender": f.Gender, "created": f.Created, "birth": f.Birth, "parents": f.Parents, "lastFed": f.LastFed, "hungerAt": f.HungerAt, "posAt": f.PosAt}
		if f.HasLastMealAt {
			fish["lastMealAt"] = f.LastMealAt
		}
		fishes = append(fishes, fish)
		if f.Actor == actor {
			mine = append(mine, f)
		}
		if IllnessOf(w.Population, id) != nil {
			sick = append(sick, id)
		}
	}
	sceneCells, food := []CharCell{}, []*CharCell{}
	weed := []map[string]any{}
	for _, c := range w.Cells {
		switch c.Kind {
		case "scene":
			if s := w.Scenes[c.Entity]; s != nil {
				p := *c
				p.X += s.X
				p.Y += s.Y
				sceneCells = append(sceneCells, p)
			}
		case "food":
			food = append(food, c)
		case "seaweed":
			raw, _ := json.Marshal(c)
			var row map[string]any
			_ = json.Unmarshal(raw, &row)
			row["alpha"] = max(.25, min(1, .25+float64(WeedExpires(c, w.Ecology)-w.Tick)/float64(12*HourMS)*.75))
			weed = append(weed, row)
		}
	}
	predators := []map[string]any{}
	var eruption *VolcanoEruption
	if w.Population != nil {
		eruption = w.Population.Eruption
		for _, p := range w.Population.Predators {
			for _, c := range PredatorCells(p) {
				predators = append(predators, map[string]any{"x": c.X, "y": c.Y, "ch": c.Ch, "color": c.Color, "glow": c.Ch == "鲨"})
			}
		}
	}
	bubbles := []map[string]any{}
	for _, b := range w.Bubbles {
		if p := BubbleState(b, w.Tick); p != nil {
			bubbles = append(bubbles, map[string]any{"id": b.ID, "x": p.X, "y": p.Y, "size": p.Size, "rise": p.Rise, "ch": BubbleGlyph(b), "color": "#ffffff"})
		}
	}
	echo := []string{}
	for id := range EchoCells(w) {
		echo = append(echo, id)
	}
	slices.Sort(echo)
	monument := MonumentForDepths(&w.Depths)
	depths := make([]int, WorldWidth)
	for i, d := range w.Depths {
		depths[i] = int(d)
	}
	weather := WeatherAt(w, w.Tick)
	weatherView := map[string]any{"seed": weather.Seed, "slot": weather.Slot, "started": weather.Started, "type": weather.Type, "active": weather.Active, "direction": weather.Direction, "label": weather.Label}
	if weather.Type == "light" {
		weatherView["depth"] = LightDepth(weather)
	}
	var legend any
	if l := ActiveLegend(w, w.Tick); l != nil {
		legend = map[string]any{"id": l.ID, "kind": l.Kind, "seed": l.Seed, "started": l.Started, "duration": l.Duration, "slot": l.Slot, "ends": l.Ends, "x": l.X, "floor": l.Floor, "direction": l.Direction, "cells": legendViewCells(LegendGeometry(w, w.Legends.Events[l.ID], w.Tick, w.scenery(true)))}
	}
	event, plan := ActiveEvent(w, w.Tick)
	var eventView any
	if event != nil && plan != nil {
		x, y := EventPosition(event, plan, w.Tick)
		eventView = map[string]any{"id": event.ID, "seed": event.Seed, "slot": event.Slot, "kind": event.Kind, "at": event.At, "started": plan.Started, "duration": plan.Duration, "direction": plan.Direction, "rare": plan.Rare, "x": event.X, "y": event.Y, "position": map[string]float64{"x": x, "y": y}, "fishes": event.Fishes, "plants": event.Plants, "glyphs": eventViewGlyphs(w, event, plan, bodies)}
	}
	rocks := make([]*RockRecord, 0, len(w.Rocks))
	for _, rock := range w.Rocks {
		rocks = append(rocks, rock)
	}
	slices.SortFunc(rocks, func(a, b *RockRecord) int { return compareUTF16(a.ID, b.ID) })
	characters := 0
	for _, c := range w.Cells {
		if c.Kind != "burn" {
			characters++
		}
	}
	slices.SortFunc(mine, func(a, b *FishState) int {
		if a.Created < b.Created {
			return -1
		}
		if a.Created > b.Created {
			return 1
		}
		return compareUTF16(a.ID, b.ID)
	})
	return map[string]any{"roots": w.Roots, "ops": w.Ops, "breeding": w.Breeding, "contacts": w.Contacts, "contactAt": w.ContactAt, "seaweedHour": w.SeaweedHour, "bubbleMinute": w.BubbleMinute, "notices": []any{}, "travel": w.Travel, "life": w.Life, "origins": w.Origins, "archivedCatalog": w.ArchivedCatalog, "tick": w.Tick, "topologyRev": w.layoutRevision, "terrainSeed": w.TerrainSeed, "terrainCreatedAt": w.Roots[w.TerrainSeed], "fishOrder": order, "terrainDepths": depths, "monument": map[string]any{"x": monument.X, "y": monument.Y, "rows": monument.Rows}, "fishes": fishes, "cells": w.Cells, "scenes": w.Scenes, "sceneCells": sceneCells, "foodCells": food, "seaweedCells": weed, "rocks": rocks, "predators": predators, "eruption": eruption, "bubbles": bubbles, "weather": weatherView, "event": eventView, "legend": legend, "echoIds": echo, "sickFishIds": sick, "friendSignals": FriendSignals(w, w.Tick), "counts": map[string]int{"fish": len(w.Fishes), "scene": w.SceneryCount(), "food": len(food), "characters": characters}, "wallet": w.Wallet(actor), "myFishes": mine, "chats": w.Chats, "chatSources": w.ChatSources, "pendingChatGlyphs": w.PendingChatGlyphs, "participants": w.Participants, "histories": map[string]any{}, "bubbleSources": w.Bubbles, "ecology": w.Ecology, "population": w.Population, "legends": w.Legends, "stories": StoriesFor(w.Life, FishCatalog(&w.BreedingWorld), actor), "rules": map[string]int{"genesis": 1, "life": 4, "legends": 1, "feeding": 1, "ecology": 1, "population": 2, "archives": 1, "transport": 2}}
}

// PlacementSnapshot is an immutable view of the same occupancy used by Apply.
// It lets a pointer-move preview read the last committed tick while WAL
// encoding or disk IO is in progress.
type PlacementSnapshot struct {
	depths           [WorldWidth]uint8
	balance          int
	fish, food, weed map[FracKey]bool
	scenery          map[FracKey]string
	scenes           map[string]SceneState
	shapes           map[string][]placementOffset
	surface          [WorldWidth]bool
}
type placementOffset struct{ X, Y float64 }

func NewPlacementSnapshot(w *AmbientWorld, actor string) *PlacementSnapshot {
	p := &PlacementSnapshot{depths: w.Depths, balance: w.Wallet(actor), fish: map[FracKey]bool{}, food: map[FracKey]bool{}, weed: map[FracKey]bool{}, scenery: map[FracKey]string{}, scenes: map[string]SceneState{}, shapes: map[string][]placementOffset{}}
	for id, s := range w.Scenes {
		if s != nil {
			p.scenes[id] = *s
		}
	}
	for _, c := range w.Cells {
		switch c.Kind {
		case "fish":
			if f := w.Fishes[c.Entity]; f != nil {
				x, y := CellPosition(*f, *c)
				k := fracKey(x, y)
				p.fish[k] = true
				if y == 0 && isIntFloat(k.X) {
					p.surface[int(k.X)] = true
				}
			}
		case "scene":
			if s, ok := p.scenes[c.Entity]; ok {
				p.shapes[c.Entity] = append(p.shapes[c.Entity], placementOffset{c.X, c.Y})
				k := fracKey(s.X+c.X, s.Y+c.Y)
				if k.Y == 0 && isIntFloat(k.X) {
					p.surface[int(k.X)] = true
				}
			}
		case "food":
			p.food[fracKey(c.X, c.Y)] = true
		case "seaweed":
			p.weed[fracKey(c.X, c.Y)] = true
		}
	}
	for k, row := range w.scenery(true) {
		if row.scene != nil {
			p.scenery[k] = row.scene.ID
		}
	}
	return p
}
func (p *PlacementSnapshot) fits(x, y float64, ignore string, food bool) bool {
	k := fracKey(x, y)
	return WaterAt(&p.depths, x, y) && !p.fish[k] && !p.weed[k] && (!food || !p.food[k]) && (p.scenery[k] == "" || p.scenery[k] == ignore)
}
func (p *PlacementSnapshot) Check(kind string, x, y int, cells []DrawingCell, sceneID string, factor float64) string {
	if x < 0 || x >= WorldWidth {
		return "invalid position"
	}
	if kind == "food" {
		if p.balance < 1 {
			return "insufficient balance"
		}
		if y != 0 || p.surface[x] {
			return "surface blocked"
		}
		return ""
	}
	if kind == "fish" || kind == "scene" {
		if e := ValidateDrawing(cells, kind, p.balance); e != "" {
			return e
		}
		for _, c := range cells {
			if !p.fits(float64(x)+float64(c.X), float64(y)+float64(c.Y), "", kind == "fish") {
				return "position occupied"
			}
		}
		return ""
	}
	s, ok := p.scenes[sceneID]
	if !ok || sceneID == ChatFloor {
		return "scene cannot be changed"
	}
	body := p.shapes[sceneID]
	if len(body) == 0 {
		return "empty scene"
	}
	if kind == "sceneMove" {
		for _, c := range body {
			if !p.fits(float64(x)+c.X, float64(y)+c.Y, sceneID, false) {
				return "position occupied"
			}
		}
		return ""
	}
	minX, minY, maxY := body[0].X, body[0].Y, body[0].Y
	for _, c := range body {
		minX = min(minX, c.X)
		minY = min(minY, c.Y)
		maxY = max(maxY, c.Y)
	}
	seen := map[FracKey]bool{}
	fits := func(x, y float64) bool {
		k := fracKey(s.X+x, s.Y+y)
		if seen[k] {
			return false
		}
		seen[k] = true
		return p.fits(s.X+x, s.Y+y, sceneID, false)
	}
	switch {
	case kind == "sceneRotate":
		for _, c := range body {
			if !fits(minX+maxY-c.Y, minY+c.X-minX) {
				return "position occupied"
			}
		}
	case kind == "sceneScale" && factor == 2:
		if len(body)*3 > p.balance {
			return "insufficient balance"
		}
		for _, c := range body {
			for dx := 0; dx < 2; dx++ {
				for dy := 0; dy < 2; dy++ {
					if !fits(minX+(c.X-minX)*2+float64(dx), minY+(c.Y-minY)*2+float64(dy)) {
						return "position occupied"
					}
				}
			}
		}
	case kind == "sceneScale" && factor == .5:
		// Merge only identical local offsets; distinct offsets which wrap onto
		// the same world position must still be rejected.
		local := map[FracKey]bool{}
		for _, c := range body {
			cx, cy := minX+math.Floor((c.X-minX)/2), minY+math.Floor((c.Y-minY)/2)
			k := fracKey(cx, cy)
			if local[k] {
				continue
			}
			local[k] = true
			if !fits(cx, cy) {
				return "position occupied"
			}
		}
	default:
		return "unsupported placement"
	}
	return ""
}
func (w *AmbientWorld) PlacementCheck(kind string, x, y int, cells []DrawingCell, sceneID, actor string, factor float64) string {
	return NewPlacementSnapshot(w, actor).Check(kind, x, y, cells, sceneID, factor)
}

// BrowserWorldJSON preserves the legacy world.data contract, including ordered
// character records and the archive manifest directory (not archive bodies).
func BrowserWorldJSON(w *AmbientWorld, archives *ArchiveState) ([]byte, error) {
	var chars bytes.Buffer
	chars.WriteByte('{')
	for i, c := range w.Cells {
		if i > 0 {
			chars.WriteByte(',')
		}
		key, err := json.Marshal(c.ID)
		if err != nil {
			return nil, err
		}
		row, err := json.Marshal(c)
		if err != nil {
			return nil, err
		}
		chars.Write(key)
		chars.WriteByte(':')
		chars.Write(row)
	}
	chars.WriteByte('}')
	return json.Marshal(map[string]any{
		"protocol": 1, "roots": w.Roots, "terrain": worldTerrain(w), "tick": w.Tick,
		"seaweedHour": w.SeaweedHour, "bubbleMinute": w.BubbleMinute, "bubbles": w.Bubbles,
		"chars": json.RawMessage(chars.Bytes()), "fishes": w.Fishes, "breeding": w.Breeding, "contacts": w.Contacts,
		"contactAt": w.ContactAt, "scenes": w.Scenes, "ops": w.Ops, "participants": w.Participants,
		"notices": []any{}, "chats": w.Chats, "chatSources": w.ChatSources, "pendingChatGlyphs": w.PendingChatGlyphs,
		"travel": w.Travel, "ecology": w.Ecology, "population": w.Population, "rocks": w.Rocks, "life": w.Life,
		"legends": w.Legends, "archives": archives,
	})
}

func ValidateRemoteWorld(base, next *AmbientWorld, options MergeOptions) error {
	_, err := validateMerge(base, next, options)
	return err
}

// RebuildOrigins rehydrates the derived catalog after a browser checkpoint,
// whose original format contains operations but not the native origin cache.
func RebuildOrigins(w *AmbientWorld) {
	if w.Origins == nil {
		w.Origins = map[string]FishOriginInfo{}
	}
	for _, table := range []map[string]*Operation{w.ArchivedOps, w.Ops} {
		for id, op := range table {
			if op != nil && op.Kind == "fish" {
				w.Origins[id] = FishOriginInfo{ID: id, Actor: op.Actor, Nick: op.Nick, Name: op.Name, Gender: op.Gender, Created: op.T, Size: len(op.Cells)}
			}
		}
	}
}

func rawObjectKeys(raw []byte) []string {
	d := json.NewDecoder(bytes.NewReader(raw))
	_, _ = d.Token()
	var keys []string
	for d.More() {
		v, err := d.Token()
		if err != nil {
			return nil
		}
		key, ok := v.(string)
		if !ok {
			return nil
		}
		keys = append(keys, key)
		var skip json.RawMessage
		if d.Decode(&skip) != nil {
			return nil
		}
	}
	return keys
}
func retainedOrder(old []byte, next map[string]json.RawMessage, inserted []string) []string {
	keys := rawObjectKeys(old)
	keys = slices.DeleteFunc(keys, func(k string) bool { _, ok := next[k]; return !ok })
	return append(keys, inserted...)
}
func marshalRawObject(m map[string]json.RawMessage, order []string) []byte {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, key := range order {
		if i > 0 {
			b.WriteByte(',')
		}
		name, _ := json.Marshal(key)
		b.Write(name)
		b.WriteByte(':')
		b.Write(m[key])
	}
	b.WriteByte('}')
	return b.Bytes()
}

func recordID(raw json.RawMessage) string {
	var row struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(raw, &row) != nil {
		return ""
	}
	return row.ID
}

// Ordered character records can be inserted, removed or moved without
// rewriting the remainder of the character table.
func appendKeyedArray(out []byte, old, next []json.RawMessage) ([]byte, bool) {
	if len(old) == 0 || len(next) == 0 {
		return nil, false
	}
	// The ordinary equal-length case is usually an indexed mutation.
	if len(old) == len(next) && recordID(old[0]) == recordID(next[0]) && recordID(old[len(old)-1]) == recordID(next[len(next)-1]) {
		// Even if a middle record changed identity, the ordinal patch is
		// valid and compact for isolated replacements.
		return nil, false
	}
	indices := make(map[string]int, len(old))
	for i, row := range old {
		id := recordID(row)
		if id == "" {
			return nil, false
		}
		if _, dup := indices[id]; dup {
			return nil, false
		}
		indices[id] = i
	}
	target := make([]int, len(next))
	for i, row := range next {
		id := recordID(row)
		if id == "" {
			return nil, false
		}
		n, ok := indices[id]
		target[i] = -1
		if ok {
			target[i] = n
		}
	}
	out = append(out, 5)
	out = binary.AppendUvarint(out, uint64(len(next)))
	for i := 0; i < len(next); {
		at := target[i]
		if at < 0 {
			out = appendBytes(append(out, 2), next[i])
			i++
			continue
		}
		if bytes.Equal(old[at], next[i]) {
			count := 1
			for i+count < len(next) && target[i+count] == at+count && bytes.Equal(old[at+count], next[i+count]) {
				count++
			}
			out = append(out, 0)
			out = binary.AppendUvarint(out, uint64(at))
			out = binary.AppendUvarint(out, uint64(count))
			i += count
		} else {
			out = append(out, 1)
			out = binary.AppendUvarint(out, uint64(at))
			out = appendPatch(out, old[at], next[i])
			i++
		}
	}
	return out, true
}
func (r *patchReader) keyedArray(old json.RawMessage, depth int) json.RawMessage {
	var base []json.RawMessage
	if json.Unmarshal(old, &base) != nil {
		r.err = errors.New("invalid delta record array")
		return nil
	}
	n := r.number()
	if n > GridCells*4 {
		r.err = errors.New("too many delta records")
		return nil
	}
	rows := make([]json.RawMessage, 0, n)
	for len(rows) < n && r.err == nil {
		switch r.byte() {
		case 0:
			at, count := r.number(), r.number()
			if count == 0 || at > len(base) || count > len(base)-at || count > n-len(rows) {
				r.err = errors.New("invalid copied delta records")
				break
			}
			rows = append(rows, base[at:at+count]...)
		case 1:
			at := r.number()
			if at >= len(base) {
				r.err = errors.New("invalid delta record index")
				break
			}
			rows = append(rows, r.patch(base[at], depth+1))
		case 2:
			rows = append(rows, r.bytes())
		default:
			r.err = errors.New("invalid delta record opcode")
		}
	}
	if r.err != nil {
		return nil
	}
	b, err := json.Marshal(rows)
	if err != nil {
		r.err = err
	}
	return b
}

func viewChecksum(w *AmbientWorld) uint32 {
	// Side layers are small; fish pose and daily travel stay exclusively in
	// the binary stream. Food fall and scenery changes invalidate the view.
	loose := make([]*CharCell, 0)
	for _, c := range w.Cells {
		if c.Kind == "food" || c.Kind == "seaweed" || c.Kind == "scene" {
			loose = append(loose, c)
		}
	}
	var stories map[string]*Story
	if w.Life != nil {
		stories = w.Life.Stories
	}
	e, plan := ActiveEvent(w, w.Tick)
	value := []any{w.layoutRevision, len(w.Fishes), w.FoodRevision, loose, w.Scenes, w.Rocks, w.Bubbles, w.Population, w.Ecology, WeatherAt(w, w.Tick), ActiveLegend(w, w.Tick), e, plan, stories, w.Chats, w.ChatSources, len(w.Ops), w.Participants}
	raw, _ := json.Marshal(value)
	return crc32.ChecksumIEEE(raw)
}

func ViewChangedWorld(prev *DeltaTracker, w *AmbientWorld) bool {
	return prev == nil || prev.viewCRC != viewChecksum(w)
}

func ViewRecordsChanged(prev, curr *DeltaTracker) bool {
	return prev == nil || curr == nil || prev.viewCRC != curr.viewCRC
}

func legendViewCells(cells []LegendCell) []map[string]any {
	out := make([]map[string]any, 0, len(cells))
	for _, c := range cells {
		out = append(out, map[string]any{"index": c.Index, "x": c.X, "y": c.Y, "ch": c.Ch, "role": c.Role, "arm": c.Arm, "attack": c.Attack})
	}
	return out
}

func eventViewGlyphs(w *AmbientWorld, e *RandomEvent, p *EventPlan, bodies map[string][]*CharCell) []map[string]any {
	out := []map[string]any{}
	age := float64(w.Tick-p.Started) / 1000
	fade := min(1, age/1.5, (float64(p.Duration)/1000-age)/2)
	x, y := EventPosition(e, p, w.Tick)
	add := func(ch string, x, y float64, color string, alpha float64, glow bool) {
		if ch != " " {
			out = append(out, map[string]any{"ch": ch, "x": WrapXFloat(x), "y": y, "color": color, "alpha": max(0, min(1, alpha*fade)), "glow": glow})
		}
	}
	caption := func(text string, x, y float64, color string) {
		r := []rune(text)
		width := float64(min(12, len(r)))
		for i, ch := range r {
			add(string(ch), x-width/2+float64(i%12), y+float64(i/12), color, .9, true)
		}
	}
	head := func(id string) (float64, float64, bool) {
		f := w.Fishes[id]
		body := bodies[id]
		if f == nil || len(body) == 0 {
			return 0, 0, false
		}
		b := feedingBounds(body)
		return WrapXFloat(f.X + f.Facing*(b.minX+b.maxX)/2), f.Y + b.minY - 1.7, true
	}
	living := []string{}
	for _, id := range e.Fishes {
		if w.Fishes[id] != nil {
			living = append(living, id)
		}
	}
	plant := map[string]*CharCell{}
	if len(e.Plants) > 0 {
		for _, c := range w.Cells {
			if c.Kind == "seaweed" {
				plant[c.ID] = c
			}
		}
	}
	switch e.Kind {
	case "whale":
		paint := func(rows []string, x, y, alpha float64) {
			width := float64(len([]rune(rows[0])))
			mirror := map[rune]rune{'/': '\\', '\\': '/', '<': '>', '>': '<', '(': ')', ')': '('}
			for j, row := range rows {
				for i, ch := range []rune(row) {
					dx := float64(i)
					if p.Direction > 0 {
						dx = width - 1 - dx
						if m, ok := mirror[ch]; ok {
							ch = m
						}
					}
					add(string(ch), x+dx-width/2, y+float64(j), "#8cafb4", alpha, false)
				}
			}
		}
		paint([]string{"        .~~~~~~~~~~~~~~~~~.       ", "    ___/····················\\___   ", "<==/··························· )  ", "   \\····················o··· /   ", "    `~~~~\\····___·····___.~~~~     ", "          `~~~   `~~~~             "}, x, y, .28)
		if p.Rare {
			paint([]string{"   .~~~~~~.   ", "<=/······o·)  ", "   `~~~~~~~   "}, x-float64(p.Direction)*19, y+8, .35)
		}
	case "hiccup":
		for index, id := range e.Plants {
			if c := plant[id]; c != nil {
				for i := 0; i < 6; i++ {
					rise := age - float64(i)*1.2 - float64(index)*.25
					if rise >= 0 && rise < 9 {
						ch := "泡"
						if i%2 != 0 {
							ch = "咕"
						}
						add(ch, c.X+math.Sin(rise+float64(index))*.5, c.Y-.8-rise*1.8, "#d5ecea", (1-rise/9)*.75, false)
					}
				}
			}
		}
		if age > 8 {
			add("嗝", x, y-2-(age-8)*.65, "#def0de", min(1, (22-age)/5), true)
		}
	case "bottle":
		for i, ch := range []string{"[", "信", "]"} {
			add(ch, x+float64(i-1), y, "#e5d7ac", 1, true)
		}
		add("·", x, y-1, "#c5dfd2", .7, false)
	case "meeting":
		if len(living) >= 3 {
			if age < 12 {
				i := min(len(living)-1, int(age/(12/float64(len(living)))))
				if hx, hy, ok := head(living[i]); ok {
					ch := "嗯"
					if i == len(living)-1 {
						ch = "？"
					}
					add(ch, hx, hy, "#e2e6c3", .95, true)
				}
			} else if hx, hy, ok := head(living[0]); ok {
				caption("散会，没结论。", hx, hy, "#d7dec5")
			}
		}
	case "blossom":
		for i, id := range e.Plants {
			if c := plant[id]; c != nil {
				opened := age - float64(i)*.55
				if opened < 0 {
					continue
				}
				if opened < 23 {
					color := "#e9dfb7"
					if i%2 != 0 {
						color = "#e6d6e7"
					}
					add("花", c.X, c.Y-.9, color, min(1, opened/3)*(.7+.2*math.Sin(age*1.4+float64(i))), true)
				} else {
					for j := 0; j < 3; j++ {
						drift := opened - 23
						add("·", c.X+float64(j-1)*drift*.25, c.Y-1-drift*.3, "#e1ead7", (1-drift/9)*.8, true)
					}
				}
			}
		}
	case "meteor":
		for i := 7; i >= 0; i-- {
			if age < float64(i)*.35 {
				continue
			}
			px, py := EventPosition(e, p, w.Tick-int64(i)*350)
			ch := "·"
			if i == 0 {
				ch = "✦"
			} else if i < 3 {
				ch = "＊"
			}
			add(ch, px, py, "#e3e8c9", 1-float64(i)/9, true)
		}
	case "radio":
		lines := RadioTranscript(p, w.Tick)
		if len(lines) > 0 {
			caption(lines[min(len(lines)-1, int(age/7))], x, y-4, "#b9ded8")
		}
		add("≈", x-8, y-3, "#9fc7cf", .6+.25*math.Sin(age*3), false)
		add("≈", x+7, y-3, "#9fc7cf", .6-.25*math.Sin(age*3), false)
	case "parade":
		if len(living) >= 3 {
			if hx, hy, ok := head(living[0]); ok {
				txt := "刚才的方向不算。"
				if age < 6 {
					txt = "往这边游。"
				}
				caption(txt, hx, hy-1, "#d9e6c9")
			}
		}
	}
	return out
}

func CapturePoses(w *AmbientWorld, order []string) []Pose {
	out := make([]Pose, len(order))
	for i, id := range order {
		if f := w.Fishes[id]; f != nil {
			out[i] = Pose{X: f.X, Y: f.Y, Facing: f.Facing}
		}
	}
	return out
}

// PoseTrails undo the horizontal pivot of a turn before measuring the actual
// one-cell motion; a turn alone has the stationary trail (4).
func PoseTrails(w *AmbientWorld, order []string, prior []Pose) []uint8 {
	trails := make([]uint8, len(order))
	var hulls map[string]deltaHull
	for i, id := range order {
		trails[i] = 4
		f := w.Fishes[id]
		if f == nil || i >= len(prior) {
			continue
		}
		before := prior[i]
		x := before.X
		if before.Facing != f.Facing {
			if w.workspaceValid() && w.workspace.slots[id] != 0 {
				b := w.workspace.swimmers.Hull[w.workspace.slots[id]].Bounds
				x += before.Facing * float64(b.MinX+b.MaxX)
			} else {
				if hulls == nil {
					hulls = deltaHulls(w.Cells)
				}
				h := hulls[id]
				x += before.Facing * (h.minX + h.maxX)
			}
		}
		dx, dy := DeltaX(f.X, x), f.Y-before.Y
		if dx >= -1 && dx <= 1 && dy >= -1 && dy <= 1 && dx == math.Trunc(dx) && dy == math.Trunc(dy) {
			trails[i] = uint8((int(dy)+1)*3 + int(dx) + 1)
		}
	}
	return trails
}

// RepairVerifiedOrigins aligns live metadata only when a signed operation or
// valid birth certificate supplies the original facts. Orphans remain visible
// to diagnostics; no artwork is deleted by this repair.
func RepairVerifiedOrigins(w *AmbientWorld) int {
	count := 0
	for id, f := range w.Fishes {
		if f == nil {
			continue
		}
		if op := w.Ops[id]; op != nil && op.Kind == "fish" && VerifyOperationProof(op, w.Roots) == nil {
			oldCreated := f.Created
			if f.ID != id || f.Actor != op.Actor || f.Created != op.T || f.Gender != op.Gender || f.Nick != op.Nick || f.Name != op.Name {
				f.ID, f.Actor, f.Created, f.Gender, f.Nick, f.Name = id, op.Actor, op.T, op.Gender, op.Nick, op.Name
				if !f.HasLastMealAt && f.LastFed == oldCreated {
					f.LastFed = f.Created
					if f.HungerAt == oldCreated+DayMS {
						f.HungerAt = f.Created + DayMS
					}
				}
				count++
			}
		}
	}
	RebuildOrigins(w)
	for id, f := range w.Fishes {
		if f == nil {
			continue
		}
		if f.Birth != "" {
			if rec := w.Breeding[f.Birth]; rec != nil && ValidBreedingRecord(rec, &w.BreedingWorld) {
				next := CanonicalBirthFish(f, rec)
				if next != f {
					w.Fishes[id] = next
					count++
				}
			}
		}
		if r := w.Travel[id]; r != nil && r.Since < f.Created {
			r.Since = f.Created
			count++
		}
	}
	if count > 0 {
		w.invalidatePlayerLayout()
	}
	return count
}
