package sim

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strings"
)

// CompareTransition returns a positive value when a wins. Earlier transitions
// win; expiry beats simultaneous eating and larger eat claims win ties.
func CompareTransition(a, b PathEvent, rulesV2 ...bool) int {

	if a.T < b.T {
		return 1
	}
	if a.T > b.T {
		return -1
	}
	if a.Reason == "expire" && b.Reason == "eat" {
		return 1
	}
	if b.Reason == "expire" && a.Reason == "eat" {
		return -1
	}
	if a.Reason == "eat" && b.Reason == "eat" && a.Rank != b.Rank {
		if a.Rank > b.Rank {
			return 1
		}
		return -1
	}
	left, right := transitionJSON(a), transitionJSON(b)
	if left == right {
		return 0
	}
	ha, hb := HashString(left), HashString(right)
	if ha > hb {
		return 1
	}
	if ha < hb {
		return -1
	}
	return ruleComparator(compareUTF16, rulesV2...)(left, right)
}

// JS transition() appends target and coordinates after the reason-specific
// fields. Its member order participates in the FNV tie-break.
func transitionJSON(e PathEvent) string {
	type field struct {
		name  string
		value any
	}
	var fields []field
	if e.Reason == "legendBurn" {
		fields = append(fields, field{"seed", e.Seed}, field{"slot", e.Slot}, field{"at", e.At}, field{"reason", e.Reason})
		if e.Arm != nil {
			fields = append(fields, field{"arm", e.Arm})
		}
		if e.Attack != nil {
			fields = append(fields, field{"attack", e.Attack})
		}
	}
	if e.Reason == "legendBurn" {
		fields = append(fields, field{"fish", e.Fish})
		if e.X != nil {
			fields = append(fields, field{"x", e.X})
		}
		if e.Y != nil {
			fields = append(fields, field{"y", e.Y})
		}
		fields = append(fields, field{"id", e.ID}, field{"t", e.T})
	} else {
		fields = append(fields, field{"id", e.ID}, field{"t", e.T}, field{"reason", e.Reason})
	}
	if e.Rank != 0 {
		fields = append(fields, field{"rank", e.Rank})
	}
	if e.Birth != "" {
		fields = append(fields, field{"birth", e.Birth}, field{"from", e.From}, field{"before", e.Before}, field{"after", e.After})
	}
	if e.Reason != "legendBurn" {
		if e.Fish != "" {
			fields = append(fields, field{"fish", e.Fish})
		}
		if e.Cause != "" {
			fields = append(fields, field{"cause", e.Cause})
		}
	} else {
		fields = append(fields, field{"legendReason", e.LegendReason})
	}
	fields = append(fields, field{"target", e.Target})
	if e.Reason != "legendBurn" {
		if e.X != nil {
			fields = append(fields, field{"x", e.X})
		}
		if e.Y != nil {
			fields = append(fields, field{"y", e.Y})
		}
	}
	var s strings.Builder
	s.WriteByte('{')
	for i, f := range fields {
		if i > 0 {
			s.WriteByte(',')
		}
		s.WriteString("\"" + f.name + "\":")
		raw, _ := signedJSON(f.value)
		s.Write(raw)
	}
	s.WriteByte('}')
	return s.String()
}

func claimPriority(c *CharCell) int {
	p := 0
	// Independent bits: a death claim may also contain a legendary burn.
	for _, e := range c.Path {
		switch e.Reason {
		case "ecoDeath", "ecoDissolve":
			p |= 2
		case "legendBurn":
			p |= 1
		}
	}
	return p
}
func ChooseClaim(a, b *CharCell, rulesV2 ...bool) *CharCell {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	if x, y := claimPriority(a), claimPriority(b); x != y {
		if x > y {
			return a
		}
		return b
	}
	for i := 0; i < min(len(a.Path), len(b.Path)); i++ {
		if d := CompareTransition(a.Path[i], b.Path[i], rulesV2...); d != 0 {
			if d > 0 {
				return a
			}
			return b
		}
	}
	if len(a.Path) != len(b.Path) {
		if len(a.Path) > len(b.Path) {
			return a
		}
		return b
	}
	if a.MoveAt != b.MoveAt {
		if a.MoveAt > b.MoveAt {
			return a
		}
		return b
	}
	if a.EditAt != b.EditAt {
		if a.EditAt > b.EditAt {
			return a
		}
		return b
	}
	if ruleComparator(compareUTF16, rulesV2...)(claimJSON(a), claimJSON(b)) >= 0 {
		return a
	}
	return b
}

type ArchiveManifest struct {
	ID       string           `json:"id"`
	Version  int              `json:"version"`
	RawSize  int              `json:"rawSize"`
	Counts   map[string]int   `json:"counts,omitempty"`
	ChatMin  *int64           `json:"chatMin"`
	ChatMax  *int64           `json:"chatMax"`
	Fragment *ArchiveFragment `json:"fragment,omitempty"`
}
type ArchiveFragment struct {
	Field string `json:"field"`
	ID    string `json:"id"`
	Hash  string `json:"hash"`
	Index int    `json:"index"`
	Total int    `json:"total"`
}
type ArchiveState struct {
	Version int                         `json:"version"`
	At      int64                       `json:"at"`
	Chunks  map[string]*ArchiveManifest `json:"chunks"`
}

var archiveIDPattern = regexp.MustCompile("^[0-9a-f]{64}$")

func ValidArchiveState(s *ArchiveState) bool {
	if s == nil {
		return true
	}
	if s.Version != 1 || s.At < 0 || s.Chunks == nil || len(s.Chunks) > 100000 {
		return false
	}
	for id, m := range s.Chunks {
		if m == nil || id != m.ID || !archiveIDPattern.MatchString(id) || m.Version != 1 || m.RawSize <= 0 || m.RawSize > 1024*1024 {
			return false
		}
	}
	return true
}
func MergeArchiveState(a, b *ArchiveState) (*ArchiveState, error) {
	if !ValidArchiveState(a) || !ValidArchiveState(b) {
		return nil, errors.New("invalid archive state")
	}
	r := &ArchiveState{Version: 1, Chunks: map[string]*ArchiveManifest{}}
	for _, s := range []*ArchiveState{a, b} {
		if s == nil {
			continue
		}
		r.At = max(r.At, s.At)
		for id, m := range s.Chunks {
			if old := r.Chunks[id]; old != nil && !sameMergeJSON(old, m) {
				return nil, errors.New("immutable archive manifest changed")
			}
			r.Chunks[id] = copyMergeRow(m)
		}
	}
	return r, nil
}

func sameMergeJSON(a, b any) bool {
	x, e := signedJSON(a)
	y, f := signedJSON(b)
	return e == nil && f == nil && string(x) == string(y)
}

// These records have the same typed checkpoint representation on both sides.
func copyMergeRow[T any](v *T) *T {
	if v == nil {
		return nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	var r T
	if err = json.Unmarshal(raw, &r); err != nil {
		panic(err)
	}
	return &r
}

// Match the creation order of the JS record and its late-appended baby name.
func breedingMergeJSON(r *BreedingRecord) string {
	var baby json.RawMessage
	if r.Baby != nil {
		baby = json.RawMessage(orderedMergeJSON(r.Baby, "id actor nick gender created parents owner fatherCount motherCount fatherRemaining motherRemaining cells name nameAuto nameOrdinal"))
	}
	return orderedMergeJSON(struct {
		*BreedingRecord
		Baby json.RawMessage `json:"baby,omitempty"`
	}{r, baby}, "id male female started ends at status contact initialPose pose motion reason baby")
}
func MergeBreeding(w, other *BreedingWorld, archived map[string]*BreedingRecord) {
	if w.Breeding == nil {
		w.Breeding = map[string]*BreedingRecord{}
	}
	for _, id := range orderedMapKeys(other.Breeding, other.BreedingOrder, w.RulesV2) {
		r := other.Breeding[id]
		old := w.Breeding[id]
		if old == nil {
			old = archived[id]
		}
		born, terminal := r.Status == "born", r.Status != "active"
		win := old == nil
		if old != nil {
			ob, ot := old.Status == "born", old.Status != "active"
			win = born && !ob || !ob && terminal && !ot || born == ob && terminal == ot && (born && r.At < old.At || !born && r.At > old.At || r.At == old.At && w.compareID(breedingMergeJSON(r), breedingMergeJSON(old)) > 0)
		}
		if win {
			if w.Breeding[id] == nil {
				w.BreedingOrder = append(w.BreedingOrder, id)
			}
			w.Breeding[id] = copyMergeRow(r)
		}
	}
	if other.ContactAt > w.ContactAt {
		w.ContactAt = other.ContactAt
		w.Contacts = map[string]*ContactState{}
		for id, r := range other.Contacts {
			w.Contacts[id] = copyMergeRow(r)
		}
	}
}
func CanonicalBirthFish(f *FishState, r *BreedingRecord) *FishState {
	if f == nil || r == nil || r.Status != "born" || r.Baby == nil || r.Baby.ID != f.ID {
		return f
	}
	b := r.Baby
	if f.Created == b.Created && f.Actor == b.Actor && f.Birth == r.ID && f.Gender == b.Gender && f.Nick == b.Nick && slices.Equal(f.Parents, b.Parents) {
		return f
	}
	next := *f
	next.Actor, next.Created, next.Gender, next.Nick, next.Birth = b.Actor, b.Created, b.Gender, b.Nick, r.ID
	next.Parents = slices.Clone(b.Parents)
	if f.LastFed == f.Created && !f.HasLastMealAt {
		next.LastFed = b.Created
		if f.HungerAt == f.Created+DayMS {
			next.HungerAt = b.Created + DayMS
		}
	}
	return &next
}
func inheritedCell(r *BreedingRecord, id string) *BornCell {
	if r == nil || r.Status != "born" || r.Baby == nil {
		return nil
	}
	for i := range r.Baby.Cells {
		if r.Baby.Cells[i].ID == id {
			return &r.Baby.Cells[i]
		}
	}
	return nil
}
func birthShape(e PathEvent, c *BornCell) bool {
	return c != nil && e.X != nil && e.Y != nil && *e.X == float64(c.X) && *e.Y == float64(c.Y) && e.After == c.After
}
func CanonicalBirthPath(c *CharCell, breeding, alternatives map[string]*BreedingRecord) *CharCell {
	result := c
	for i, e := range c.Path {
		if e.Reason != "birth" {
			continue
		}
		r := breeding[e.Birth]
		inherit := inheritedCell(r, c.ID)
		if inherit == nil || e.ID != "birth:"+r.ID+":"+c.ID || e.Target != r.Baby.ID || e.From != inherit.Parent || e.Before != inherit.Before || e.T < r.Baby.Created || i > 0 && r.Baby.Created < c.Path[i-1].T || i+1 < len(c.Path) && e.T > c.Path[i+1].T {
			continue
		}
		same := birthShape(e, inherit)
		if !same {
			alt := alternatives[e.Birth]
			old := inheritedCell(alt, c.ID)
			if old == nil || e.T != alt.Baby.Created || old.Parent != e.From || old.Before != e.Before || !birthShape(e, old) {
				continue
			}
		} else if e.T == r.Baby.Created {
			continue
		}
		if result == c {
			next := *c
			next.Path = slices.Clone(c.Path)
			result = &next
		}
		if !same && result.Ch == e.After && (c.Kind == "fish" || c.Kind == "food") {
			later := false
			for _, p := range c.Path[i+1:] {
				if p.Reason == "birth" {
					later = true
					break
				}
			}
			if !later {
				result.Ch = inherit.After
			}
		}
		x, y := float64(inherit.X), float64(inherit.Y)
		e.T, e.X, e.Y, e.After = r.Baby.Created, &x, &y, inherit.After
		result.Path[i] = e
	}
	return result
}
func NormalizeBirthCells(w *BreedingWorld, cells []*CharCell) {
	if cells == nil {
		cells = w.Cells
	}
	for _, c := range cells {
		if c.Kind != "fish" || len(c.Path) == 0 {
			continue
		}
		e := c.Path[len(c.Path)-1]
		if e.Reason != "birth" {
			continue
		}
		r := w.Breeding[e.Birth]
		if v := inheritedCell(r, c.ID); v != nil && c.Entity == r.Baby.ID {
			c.X, c.Y, c.Ch = float64(v.X), float64(v.Y), v.After
		}
	}
}

// Enumerate the cylindrical Manhattan rings in the original JS tie order.
func nearestWaterAnchor(x, y float64, cells []*CharCell, fits func(float64, float64) bool) (float64, float64, bool) {
	b := feedingBounds(cells)
	minDY, maxDY := math.Ceil(-y-b.minY), math.Ceil(MaxFloor-y-b.maxY)-1
	last := WorldWidth/2 + max(math.Abs(minDY), math.Abs(maxDY))
	if minDY > maxDY || math.IsNaN(last) || math.IsInf(last, 0) || last > 9007199254740991 || math.IsNaN(x) || math.IsInf(x, 0) {
		return 0, 0, false
	}
	for radius := int(max(1, minDY, -maxDY)); radius <= int(last); radius++ {
		for dx := max(-WorldWidth/2, -radius); dx <= min(radius, WorldWidth-WorldWidth/2-1); dx++ {
			dy := radius - abs(dx)
			if float64(-dy) >= minDY && float64(-dy) <= maxDY && fits(x+float64(dx), y-float64(dy)) {
				return x + float64(dx), y - float64(dy), true
			}
			if dy != 0 && float64(dy) >= minDY && float64(dy) <= maxDY && fits(x+float64(dx), y+float64(dy)) {
				return x + float64(dx), y + float64(dy), true
			}
		}
	}
	return 0, 0, false
}

type GeometryRepairResult struct{ Waiting, FishWaiting, FishMoved int }

func SeparateFish(w *AmbientWorld, now int64) (moved, waiting int) {
	NormalizeBreeding(&w.BreedingWorld, now)
	w.invalidatePlayerLayout()
	rocks := map[FracKey]bool{}
	for _, r := range w.Rocks {
		rocks[fracKey(float64(r.X), float64(r.Y))] = true
	}
	groups := feedingGroups(w.Cells)
	occupants := map[FracKey]map[string]bool{}
	conflict := false
	for id, cells := range groups {
		f := w.Fishes[id]
		if f == nil {
			continue
		}
		for _, c := range cells {
			x, y := CellPosition(*f, *c)
			k := fracKey(x, y)
			if len(occupants[k]) != 0 || !WaterAt(&w.Depths, x, y) || rocks[k] || !isIntFloat(k.X) || !isIntFloat(y) {
				conflict = true
			}
			if occupants[k] == nil {
				occupants[k] = map[string]bool{}
			}
			occupants[k][id] = true
		}
	}
	if !conflict {
		return 0, 0
	}
	blocked := map[FracKey]bool{}
	for k := range w.scenery(true) {
		blocked[k] = true
	}
	for _, c := range w.Cells {
		if c.Kind == "food" || c.Kind == "seaweed" {
			blocked[fracKey(c.X, c.Y)] = true
		}
	}
	processed := map[string]bool{}
	impossible := map[string]bool{}
	for _, u := range MotionOrder(&w.BreedingWorld) {
		f := u.Fish
		overlaps := false
		for _, c := range u.Cells {
			x, y := CellPosition(*f, *c)
			k := fracKey(x, y)
			if !WaterAt(&w.Depths, x, y) || rocks[k] {
				overlaps = true
				break
			}
			for id := range occupants[k] {
				if processed[id] {
					overlaps = true
					break
				}
			}
			if overlaps {
				break
			}
		}
		if overlaps {
			members := map[string]bool{}
			for _, m := range u.Members {
				members[m.ID] = true
			}
			offsets := make([]FracKey, 0, len(u.Cells))
			seen := map[FracKey]bool{}
			integer := isIntFloat(f.X) && isIntFloat(f.Y)
			duplicate := false
			for _, c := range u.Cells {
				p := FracKey{f.Facing * c.X, c.Y}
				integer = integer && isIntFloat(p.X) && isIntFloat(p.Y)
				k := fracKey(p.X, p.Y)
				if seen[k] {
					duplicate = true
				}
				seen[k] = true
				offsets = append(offsets, p)
			}
			shapeParts := make([]string, 0, len(seen))
			if integer {
				for k := range seen {
					shapeParts = append(shapeParts, fmt.Sprintf("%g,%g", k.X, k.Y))
				}
				slices.Sort(shapeParts)
			}
			shape := strings.Join(shapeParts, ";")
			staticFits := func(x, y float64) bool {
				for _, o := range offsets {
					px, py := x+o.X, y+o.Y
					if !WaterAt(&w.Depths, px, py) || blocked[fracKey(px, py)] {
						return false
					}
				}
				return true
			}
			hasWater := staticFits(f.X, f.Y)
			fits := func(x, y float64) bool {
				if !staticFits(x, y) {
					return false
				}
				hasWater = true
				if duplicate {
					return false
				}
				for _, o := range offsets {
					for id := range occupants[fracKey(x+o.X, y+o.Y)] {
						if !members[id] {
							return false
						}
					}
				}
				return true
			}
			var x, y float64
			var found bool
			if !integer || !duplicate && !impossible[shape] {
				x, y, found = nearestWaterAnchor(f.X, f.Y, u.Cells, fits)
				if integer && !hasWater {
					impossible[shape] = true
				}
			}
			if found {
				at := now
				for _, m := range u.Members {
					at = max(at, m.PosAt+1)
					for _, c := range groups[m.ID] {
						px, py := CellPosition(*m, *c)
						k := fracKey(px, py)
						delete(occupants[k], m.ID)
						if len(occupants[k]) == 0 {
							delete(occupants, k)
						}
					}
				}
				f.X, f.Y, f.CX, f.CY = x, y, 0, 0
				CommitUnit(&u, at)
				for _, m := range u.Members {
					RetargetCapture(w, m.ID, now)
					for _, c := range groups[m.ID] {
						px, py := CellPosition(*m, *c)
						k := fracKey(px, py)
						if occupants[k] == nil {
							occupants[k] = map[string]bool{}
						}
						occupants[k][m.ID] = true
					}
				}
				moved++
			} else {
				waiting++
			}
		}
		for _, m := range u.Members {
			processed[m.ID] = true
		}
	}
	return
}
func ReconcileGeometry(w *AmbientWorld, now int64) GeometryRepairResult {
	w.invalidatePlayerLayout()
	for _, c := range w.Cells {
		if (c.Kind == "food" || c.Kind == "seaweed") && !WaterAt(&w.Depths, c.X, c.Y) {
			c.X = WrapXFloat(c.X)
			c.Y = max(0, min(c.Y, float64(w.Depths[int(c.X)])-1))
			if c.Kind == "seaweed" {
				w.loose(c, now, "uproot", "terrain-uproot:"+c.ID)
			} else {
				w.FoodRevision++
			}
			c.MoveAt = now
		}
	}
	moved, waiting := SeparateFish(w, now)
	w.ReconcileChatFloor(now)
	r := GeometryRepairResult{FishMoved: moved, FishWaiting: waiting}
	if len(w.Scenes) == 0 {
		return r
	}
	occupied := w.fishPositions()
	for _, rock := range w.Rocks {
		occupied[fracKey(float64(rock.X), float64(rock.Y))] = true
	}
	groups := map[string][]*CharCell{}
	for _, c := range w.Cells {
		if c.Kind == "food" {
			occupied[fracKey(c.X, c.Y)] = true
		}
		if c.Kind == "scene" {
			groups[c.Entity] = append(groups[c.Entity], c)
		}
	}
	ids := slices.Collect(maps.Keys(w.Scenes))
	slices.SortFunc(ids, w.compareID)
	for _, id := range ids {
		s, cells := w.Scenes[id], groups[id]
		fits := func(x, y float64) bool {
			for _, c := range cells {
				if !WaterAt(&w.Depths, x+c.X, y+c.Y) || occupied[fracKey(x+c.X, y+c.Y)] {
					return false
				}
			}
			return true
		}
		if id != ChatFloor && !fits(s.X, s.Y) {
			if x, y, ok := nearestWaterAnchor(s.X, s.Y, cells, fits); ok {
				s.X, s.Y = x, y
				s.PosAt = max(now, s.PosAt+1)
				s.PoseID = "merge-place:" + id + ":" + stamp(s.PosAt)
			} else {
				r.Waiting++
			}
		}
		for _, c := range cells {
			occupied[fracKey(s.X+c.X, s.Y+c.Y)] = true
		}
	}
	return r
}

func ValidTerrain(t Terrain, roots map[string]int64) bool {
	at, ok := roots[t.Seed]
	return ok && t.Version == 1 && t.CreatedAt == at && t == MakeTerrain(t.Seed, at)
}

func worldTerrain(w *AmbientWorld) Terrain {
	if w.TerrainSeed != "" {
		return Terrain{Version: 1, Seed: w.TerrainSeed, CreatedAt: w.Roots[w.TerrainSeed], Depths: w.Depths}
	}
	ids := slices.Collect(maps.Keys(w.Roots))
	slices.SortFunc(ids, func(a, b string) int {
		if w.Roots[a] < w.Roots[b] {
			return -1
		}
		if w.Roots[a] > w.Roots[b] {
			return 1
		}
		return w.compareID(a, b)
	})
	if len(ids) == 0 {
		return MakeTerrain("legacy-sea", 0)
	}
	return MakeTerrain(ids[0], w.Roots[ids[0]])
}

// MergeArchiveData carries cold dependencies supplied by the archive reader.
type MergeArchiveData struct {
	Ops       map[string]*Operation
	Breeding  map[string]*BreedingRecord
	Chars     map[string]*CharCell
	LastMeals map[string]int64
}

// The typed simulation world is protocol 1. The optional protocol is the
// incoming wire version; archives are the caller's manifest directory.
type MergeOptions struct {
	// AllowUnsigned is exclusively for synthetic test fixtures without real
	// operations. Signed operations and origin checks are never bypassed.
	AllowUnsigned           bool
	Now                     int64
	Protocol                int
	Archives, OtherArchives *ArchiveState
	Archived                *MergeArchiveData
	ArchivedChars           map[string]*CharCell
	ArchivedBreeding        map[string]*BreedingRecord
	ArchivedLastMeals       map[string]int64
}

func overlay[K comparable, V any](tables ...map[K]V) map[K]V {
	out := map[K]V{}
	for _, m := range tables {
		maps.Copy(out, m)
	}
	return out
}
func mergeClock(opts MergeOptions, a, b *AmbientWorld) int64 {
	if opts.Now != 0 {
		return opts.Now
	}
	return max(a.Tick, b.Tick)
}
func validateMergeOperations(dst, other *AmbientWorld, roots map[string]int64, opts MergeOptions) error {
	known := overlay(dst.ArchivedOps, dst.Ops)
	now := mergeClock(opts, dst, other)
	var archivedOps map[string]*Operation
	if opts.Archived != nil {
		archivedOps = opts.Archived.Ops
	}
	for _, table := range []map[string]*Operation{archivedOps, other.ArchivedOps, other.Ops} {
		for id, op := range table {
			if op == nil || id != op.ID {
				return errors.New("invalid operation identity")
			}
			if old := known[id]; old != nil && !(old.Kind == "referral" && op.Kind == "referral") {
				left, e := old.bodyBytes()
				right, f := op.bodyBytes()
				if e != nil || f != nil || string(left) != string(right) {
					return errors.New("immutable operation changed")
				}
			}
			if op.Genesis != "" {
				if !ValidInitialOp(op, roots) {
					return errors.New("invalid genesis operation")
				}
			} else if !opts.AllowUnsigned || len(op.Proof) != 0 || op.Kind == "referral" {
				if problem := ValidateOperation(op, roots, now); problem != "" {
					return errors.New(problem)
				}
				if err := VerifyOperationProof(op, roots); err != nil {
					return err
				}
			}
			known[id] = op
		}
	}
	return nil
}

func validateMergeChats(dst, other *AmbientWorld, roots map[string]int64) error {
	known := overlay(dst.Chats)
	for _, table := range []map[string]*ChatMessage{dst.ChatSources, other.Chats, other.ChatSources} {
		for id, m := range table {
			if old := known[id]; old != nil && !sameMergeJSON(old, m) {
				return errors.New("immutable chat changed")
			}
			known[id] = m
		}
	}
	for i, table := range []map[string]*ChatMessage{other.Chats, other.ChatSources} {
		for id, m := range table {
			if m == nil || id != m.ID {
				return errors.New("invalid chat identity")
			}
			if err := VerifyChatProof(m); err != nil {
				return err
			}
			if i == 0 && !hasRoot(roots, m.Body.Roots) {
				return errors.New("chat does not belong to merged roots")
			}
		}
	}
	return nil
}
func validateMerge(dst, other *AmbientWorld, opts MergeOptions) (*ArchiveState, error) {
	if dst == nil || other == nil || opts.Protocol != 0 && opts.Protocol != 1 || other.Cells == nil || other.Fishes == nil || other.Scenes == nil || other.Ops == nil {
		return nil, errors.New("incompatible world protocol")
	}
	if other.TerrainSeed != "" && !ValidTerrain(worldTerrain(other), other.Roots) {
		return nil, errors.New("invalid immutable terrain")
	}
	for id, at := range other.Roots {
		if old, ok := dst.Roots[id]; ok && old != at {
			return nil, errors.New("immutable root timestamp changed")
		}
	}
	latest := max(mergeClock(opts, dst, other)+60000, other.Tick)
	if !ValidEcology(other.Ecology, latest) {
		return nil, errors.New("invalid ecology")
	}
	var archivedOps map[string]*Operation
	if opts.Archived != nil {
		archivedOps = opts.Archived.Ops
	}
	sources := &AmbientWorld{BreedingWorld: BreedingWorld{FeedingWorld: FeedingWorld{RulesV2: dst.RulesV2}}, Roots: overlay(dst.Roots, other.Roots), Ops: overlay(archivedOps, dst.ArchivedOps, other.ArchivedOps, dst.Ops, other.Ops)}
	if err := validateMergeOperations(dst, other, sources.Roots, opts); err != nil {
		return nil, err
	}
	sources.Fishes = overlay(dst.Fishes, other.Fishes)
	sources.Breeding = overlay(opts.ArchivedBreeding, dst.Breeding, other.Breeding)
	// Replicas resolve the current incoming row before the local or archived
	// copy, including when life records reference a historical plant.
	cells := overlay(opts.ArchivedChars)
	for _, table := range [][]*CharCell{dst.Cells, other.Cells} {
		for _, c := range table {
			if c == nil {
				return nil, errors.New("nil character record")
			}
			cells[c.ID] = c
		}
	}
	sources.Cells = slices.Collect(maps.Values(cells))
	if !ValidPopulation(other.Population, sources, latest) || !ValidRocks(other.Rocks, sources, latest) {
		return nil, errors.New("invalid population or rocks")
	}
	latest = max(latest, dst.Tick)
	if !ValidateLife(other.Life, sources, latest) {
		return nil, errors.New("invalid life")
	}
	if !ValidLegends(other.Legends, sources, latest) {
		return nil, errors.New("invalid legends")
	}
	sources.Origins = make(map[string]FishOriginInfo)
	for id, op := range sources.Ops {
		if op != nil && op.Kind == "fish" && op.ID == id {
			sources.Origins[id] = FishOriginInfo{ID: id, Actor: op.Actor, Nick: op.Nick, Gender: op.Gender, Created: op.T, Size: len(op.Cells)}
		}
	}
	// Only the local, already verified catalog can supplement the operation
	// and breeding tables. Incoming derived origin maps are not evidence.
	sources.ArchivedCatalog = dst.ArchivedCatalog
	for _, table := range []map[string]*BreedingRecord{opts.ArchivedBreeding, other.Breeding} {
		for id, record := range table {
			if record == nil || record.ID != id || record.At > latest || !ValidBreedingRecord(record, &sources.BreedingWorld) {
				return nil, errors.New("invalid breeding origin")
			}
		}
	}
	for id, f := range other.Fishes {
		origin, ok := FishOrigin(&sources.BreedingWorld, id)
		birth := ""
		if strings.HasPrefix(id, "born:") {
			birth = strings.TrimPrefix(id, "born:")
		}
		if !ok || f == nil || f.ID != id || f.Actor != origin.Actor || f.Created != origin.Created || f.Birth != birth {
			return nil, errors.New("invalid fish origin")
		}
	}
	for id, r := range other.Travel {
		if _, err := MergeTravel(dst.Travel[id], r); err != nil {
			return nil, err
		}
	}
	if err := validateMergeChats(dst, other, sources.Roots); err != nil {
		return nil, err
	}
	if opts.OtherArchives != nil && len(opts.OtherArchives.Chunks) > 0 && opts.Archives == nil {
		return nil, errors.New("destination archive directory required")
	}
	return MergeArchiveState(opts.Archives, opts.OtherArchives)
}

func mergeBirthCertificates(dst, other *AmbientWorld, archived map[string]*BreedingRecord) (map[string]*BreedingRecord, map[string]*BreedingRecord) {
	winners, alternatives := map[string]*BreedingRecord{}, map[string]*BreedingRecord{}
	for id, r := range other.Breeding {
		old := dst.Breeding[id]
		if old == nil {
			old = archived[id]
		}
		if old != nil && old.Status == "born" && r.Status == "born" && !sameMergeJSON(old.Baby, r.Baby) {
			alternatives[id] = old
		}
	}
	MergeBreeding(&dst.BreedingWorld, &other.BreedingWorld, archived)
	for id, old := range alternatives {
		winner := dst.Breeding[id]
		if winner == nil {
			winner = archived[id]
		}
		winners[id] = winner
		if sameMergeJSON(winner, old) {
			alternatives[id] = other.Breeding[id]
		}
	}
	return winners, alternatives
}

func mergeCharacters(dst, other *AmbientWorld, opts MergeOptions, births, alternatives map[string]*BreedingRecord) {
	index := map[string]int{}
	for i, c := range dst.Cells {
		index[c.ID] = i
	}
	for _, c := range other.Cells {
		i, live := index[c.ID]
		old := opts.ArchivedChars[c.ID]
		if live {
			old = dst.Cells[i]
		}
		if old != nil {
			old = CanonicalBirthPath(old, births, alternatives)
		}
		next := CanonicalBirthPath(c, births, alternatives)
		chosen := ChooseClaim(old, next, dst.RulesV2)
		if !live && opts.ArchivedChars[c.ID] != nil && sameMergeJSON(chosen, opts.ArchivedChars[c.ID]) {
			continue
		}
		chosen = copyMergeRow(chosen)
		for _, row := range []*CharCell{old, c} {
			if row != nil && row.EcoGraceAt != nil && (chosen.EcoGraceAt == nil || *row.EcoGraceAt < *chosen.EcoGraceAt) {
				v := *row.EcoGraceAt
				chosen.EcoGraceAt = &v
			}
		}
		if live {
			dst.Cells[i] = chosen
		} else {
			index[c.ID] = len(dst.Cells)
			dst.Cells = append(dst.Cells, chosen)
		}
	}
	if len(births) > 0 {
		for i, c := range dst.Cells {
			dst.Cells[i] = CanonicalBirthPath(c, births, alternatives)
		}
	}
}

func mergePoses(dst, other *AmbientWorld, archived map[string]*BreedingRecord) {
	birthOf := func(id string) *BreedingRecord {
		if !strings.HasPrefix(id, "born:") {
			return nil
		}
		r := dst.Breeding[id[5:]]
		if r == nil {
			r = archived[id[5:]]
		}
		return r
	}
	for id, f := range dst.Fishes {
		dst.Fishes[id] = CanonicalBirthFish(f, birthOf(id))
	}
	for id, incoming := range other.Fishes {
		f := CanonicalBirthFish(incoming, birthOf(id))
		old := dst.Fishes[id]
		if old == nil || f.PosAt > old.PosAt || f.PosAt == old.PosAt && compareJSON(f, old, dst.RulesV2) > 0 {
			dst.Fishes[id] = copyMergeRow(f)
		}
	}
	for id, s := range other.Scenes {
		old := dst.Scenes[id]
		if old == nil || s.PosAt > old.PosAt || s.PosAt == old.PosAt && compareJSON(s, old, dst.RulesV2) > 0 {
			dst.Scenes[id] = copyMergeRow(s)
		}
	}
}
func normalizeMergedBodies(w *AmbientWorld, now int64, archivedMeals map[string]int64) {
	NormalizeBirthCells(&w.BreedingWorld, nil)
	groups := feedingGroups(w.Cells)
	meals := overlay(archivedMeals)
	occupiedScenes := map[string]bool{}
	for _, c := range w.Cells {
		if c.Kind == "scene" {
			occupiedScenes[c.Entity] = true
		}
		for _, e := range c.Path {
			if e.Reason == "eat" {
				meals[e.Target] = max(meals[e.Target], e.T)
			}
		}
	}
	for id, f := range w.Fishes {
		body := groups[id]
		if len(body) == 0 {
			delete(w.Fishes, id)
			continue
		}
		meal, ok := meals[id]
		f.LastFed = max(f.Created, meal)
		f.HungerAt = max(f.HungerAt, f.LastFed+DayMS)
		var recorded *int64
		if ok {
			recorded = &meal
		}
		if at, has := LastMealAt(*f, recorded); has {
			f.LastMealAt, f.HasLastMealAt = at, true
		}
		if len(body) == 1 {
			lone := body[0]
			x, y := CellPosition(*f, *lone)
			lone.X, lone.Y = WrapXFloat(x), y
			lone.Born, lone.HasBorn, lone.Fall, lone.HasFall = now, true, 0, true
			transitionFeedingCell(lone, "food", "", PathEvent{ID: "normalize:" + id, T: now, Reason: "shed"}, true, lone.X, y)
			delete(w.Fishes, id)
		}
	}
	for id := range w.Scenes {
		if !occupiedScenes[id] {
			delete(w.Scenes, id)
		}
	}
}
func hasRoot(roots map[string]int64, ids []string) bool {
	for _, id := range ids {
		if _, ok := roots[id]; ok {
			return true
		}
	}
	return false
}
func withdrawLocalChatSources(w *AmbientWorld) {
	local := map[string]bool{}
	for id, m := range w.ChatSources {
		if hasRoot(w.Roots, m.Body.Roots) {
			local[id] = true
			delete(w.ChatSources, id)
		}
	}
	w.ChatCells = map[string]bool{}
	keep := w.Cells[:0]
	floor := false
	for _, c := range w.Cells {
		if local[c.Chat] {
			continue
		}
		keep = append(keep, c)
		if c.Chat != "" {
			w.ChatCells[c.ID] = true
		}
		if c.Kind == "scene" && c.Entity == ChatFloor {
			floor = true
		}
	}
	w.Cells = keep
	if !floor {
		delete(w.Scenes, ChatFloor)
	}
	n := 0
	for _, m := range w.ChatSources {
		n += len(ChatGlyphs(m.Body.Text))
	}
	w.PendingChatGlyphs = max(0, n-len(w.ChatCells))
}

// MergeWorld combines business records without running an online simulation
// step. The elected host calls ReconcileGeometry separately, as in JS.
func MergeWorld(dst, other *AmbientWorld, opts MergeOptions) error {
	if len(dst.ArchivedLastMeals) > 0 {
		opts.ArchivedLastMeals = overlay(dst.ArchivedLastMeals, opts.ArchivedLastMeals)
	}
	if opts.Archived != nil {
		opts.ArchivedChars = overlay(opts.Archived.Chars, opts.ArchivedChars)
		opts.ArchivedBreeding = overlay(opts.Archived.Breeding, opts.ArchivedBreeding)
		opts.ArchivedLastMeals = overlay(opts.ArchivedLastMeals)
		for id, at := range opts.Archived.LastMeals {
			opts.ArchivedLastMeals[id] = max(opts.ArchivedLastMeals[id], at)
		}
		for _, c := range opts.ArchivedChars {
			if c == nil {
				return errors.New("nil archived character record")
			}
			for _, e := range c.Path {
				if e.Reason == "eat" {
					opts.ArchivedLastMeals[e.Target] = max(opts.ArchivedLastMeals[e.Target], e.T)
				}
			}
		}
	}
	archives, err := validateMerge(dst, other, opts)
	if err != nil {
		return err
	}
	// Clone incoming mutable records once; subsequent settlement belongs only
	// to the destination and must never mutate the remote checkpoint.
	remote := *other
	if opts.Archived != nil {
		remote.ArchivedOps = overlay(opts.Archived.Ops, other.ArchivedOps)
		if len(remote.ArchivedLedger) == 0 {
			remote.ArchivedLedger = map[string]int{}
			for _, op := range remote.ArchivedOps {
				remote.ArchivedLedger[op.Actor] += OperationValue(op, op.Actor)
				if op.Kind == "referral" && op.Inviter != op.Actor {
					remote.ArchivedLedger[op.Inviter] += OperationValue(op, op.Inviter)
				}
			}
		}
	}
	remote.Population = copyMergeRow(other.Population)
	remote.Legends = copyMergeRow(other.Legends)
	remote.Life = copyMergeRow(other.Life)
	remote.Ecology = copyMergeRow(other.Ecology)
	remote.Rocks = map[string]*RockRecord{}
	for id, r := range other.Rocks {
		remote.Rocks[id] = copyMergeRow(r)
	}
	other = &remote
	dst.invalidatePlayerLayout()
	terrain := ChooseTerrain(worldTerrain(dst), worldTerrain(other), dst.RulesV2)
	dst.TerrainSeed, dst.Depths = terrain.Seed, terrain.Depths
	dst.Roots = overlay(dst.Roots, other.Roots)
	dst.ID = ""
	for id := range dst.Roots {
		if dst.ID == "" || dst.compareOrdinal(id, dst.ID) < 0 {
			dst.ID = id
		}
	}
	mergeColdSummary(dst, other)
	if dst.Ops == nil {
		dst.Ops = map[string]*Operation{}
	}
	for id, op := range other.Ops {
		old := dst.Ops[id]
		if old == nil {
			old = dst.ArchivedOps[id]
		}
		if old == nil {
			dst.Ops[id] = cloneOperation(op)
		} else if op.Kind == "referral" && old.Kind == "referral" {
			winner := ChooseReferral(old, op, dst.RulesV2)
			if dst.Ops[id] != nil || !sameMergeJSON(winner, old) {
				dst.Ops[id] = cloneOperation(winner)
			}
		}
	}
	dst.Participants = overlay(dst.Participants, other.Participants)
	dst.SeaweedHour = max(dst.SeaweedHour, other.SeaweedHour)
	births, alternatives := mergeBirthCertificates(dst, other, opts.ArchivedBreeding)
	if dst.Travel == nil {
		dst.Travel = map[string]*TravelRecord{}
	}
	for id, r := range other.Travel {
		dst.Travel[id], _ = MergeTravel(dst.Travel[id], r)
	}
	for _, m := range orderedChats(other.Chats, dst.RulesV2) {
		if err := dst.AddChat(m); err != nil {
			return err
		}
	}
	if dst.ChatSources == nil {
		dst.ChatSources = map[string]*ChatMessage{}
	}
	for id, m := range other.ChatSources {
		dst.ChatSources[id] = copyMergeRow(m)
	}
	mergeCharacters(dst, other, opts, births, alternatives)
	mergePoses(dst, other, opts.ArchivedBreeding)
	retainArchiveDependencies(dst, opts.ArchivedBreeding)
	if dst.Origins == nil {
		dst.Origins = map[string]FishOriginInfo{}
	}
	for _, table := range []map[string]*Operation{dst.ArchivedOps, dst.Ops} {
		for id, op := range table {
			if op.Kind == "fish" {
				dst.Origins[id] = FishOriginInfo{ID: id, Actor: op.Actor, Nick: op.Nick, Name: op.Name, Gender: op.Gender, Created: op.T, Size: len(op.Cells)}
			}
		}
	}
	now := max(dst.Tick, other.Tick)
	dst.Legends = MergeLegends(dst.Legends, other.Legends, now, dst.RulesV2)
	dst.Population = MergePopulation(dst.Population, other.Population, now, dst.RulesV2)
	dst.Rocks = MergeRocks(dst.Rocks, other.Rocks, dst.RulesV2)
	if dst.Life == nil {
		dst.Life = NewLife(dst.Tick)
	}
	SettleLegendary(dst, now)
	normalizeMergedBodies(dst, now, opts.ArchivedLastMeals)
	if len(opts.ArchivedLastMeals) > 0 {
		if dst.ArchivedLastMeals == nil {
			dst.ArchivedLastMeals = map[string]int64{}
		}
		for id, at := range opts.ArchivedLastMeals {
			if prev, ok := dst.ArchivedLastMeals[id]; !ok || at > prev {
				dst.ArchivedLastMeals[id] = at
			}
		}
	}
	if opts.Archived != nil {
		for _, c := range opts.Archived.Chars {
			if c != nil && c.Wild != nil {
				for _, e := range c.Path {
					if e.Reason == "eat" && e.Target != "" {
						if dst.ArchivedGrassMeals == nil {
							dst.ArchivedGrassMeals = map[string]bool{}
						}
						dst.ArchivedGrassMeals[e.Target] = true
					}
				}
			}
		}
	}
	withdrawLocalChatSources(dst)
	dst.Tick = now
	dst.Ecology = MergeEcology(dst.Ecology, other.Ecology)
	if opts.Archives != nil {
		*opts.Archives = *archives
	}
	dst.Life = MergeLife(dst.Life, other.Life, dst)
	for id := range dst.Population.Illnesses {
		if dst.Fishes[id] == nil {
			delete(dst.Population.Illnesses, id)
		}
	}
	UpdatePopulation(dst, now, true)
	chars := make(map[string]*CharCell, len(dst.Cells))
	for _, c := range dst.Cells {
		chars[c.ID] = c
	}
	dst.Bubbles = MergeBubbles(dst.Bubbles, other.Bubbles, now, chars, dst.RulesV2)
	dst.BubbleMinute = max(dst.BubbleMinute, other.BubbleMinute)
	NormalizeBreeding(&dst.BreedingWorld, now)
	dst.FoodRevision++
	dst.invalidatePlayerLayout()
	return nil
}

// The usual creation shapes differ in member order: drawing cells spread the
// original drawing first, food and wild cells start with their identity.
// Reconstruct that order for the final JS ordinal tie on typed records.
func claimJSON(c *CharCell) string {
	keys := "id payer ch color kind entity x y"
	switch {
	case c.Chat != "":
		keys += " path created chat chatIndex moveAt"
	case c.Wild != nil:
		keys += " created moveAt path wild swayFromX swayAt ecoGraceAt"
	case c.Plankton != nil:
		keys = "id ch color x y born created payer kind entity fall path plankton"
	case c.Ghost != nil:
		keys = "id x y born ch color created payer kind entity fall path ghost"
	case strings.Contains(c.ID, ":"):
		keys = "x y ch color id payer kind entity path created"
	default:
		keys += " born fall path created"
	}
	return orderedMergeJSON(c, keys+" born fall moveAt editAt ecoGraceAt")
}
func orderedMergeJSON(v any, keys string) string {
	raw, _ := signedJSON(v)
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	var out strings.Builder
	out.WriteByte('{')
	add := func(k string) {
		if value, ok := fields[k]; ok {
			if out.Len() > 1 {
				out.WriteByte(',')
			}
			key, _ := json.Marshal(k)
			out.Write(key)
			out.WriteByte(':')
			out.Write(value)
			delete(fields, k)
		}
	}
	for _, k := range strings.Fields(keys) {
		add(k)
	}
	for _, k := range slices.Sorted(maps.Keys(fields)) {
		add(k)
	}
	out.WriteByte('}')
	return out.String()
}

// Keep only cold operation and birth records actually referenced by the
// merged live world, exactly as archiveDependencies does for those tables.
// The archive store continues to own their ledger contribution.
func retainArchiveDependencies(w *AmbientWorld, archived map[string]*BreedingRecord) {
	if len(w.ArchivedOps) == 0 && len(archived) == 0 {
		return
	}
	ops, births := map[string]bool{}, map[string]bool{}
	records := overlay(archived, w.Breeding)
	var fish, birth func(string)
	fish = func(id string) {
		if id == "" {
			return
		}
		if strings.HasPrefix(id, "born:") {
			birth(id[5:])
		} else {
			ops[id] = true
		}
	}
	birth = func(id string) {
		if births[id] {
			return
		}
		births[id] = true
		if r := records[id]; r != nil {
			fish(r.Male)
			fish(r.Female)
		}
	}
	for id := range w.Fishes {
		fish(id)
	}
	for _, r := range w.Contacts {
		fish(r.Male)
		fish(r.Female)
	}
	for id, r := range w.Breeding {
		if r.Status == "active" {
			birth(id)
		}
	}
	for id, s := range w.Scenes {
		ops[id] = true
		ops[s.PoseID] = true
	}
	index := map[string]*CharCell{}
	for _, c := range w.Cells {
		index[c.ID] = c
	}
	prefix := func(id string) string {
		if len(id) > 36 {
			return id[:36]
		}
		return id
	}
	source := func(c *CharCell) {
		if c != nil && c.Wild != nil && strings.HasPrefix(c.Wild.Source, "cell:") {
			id := c.Wild.Source[5:]
			ops[prefix(id)] = true
			if root := index[id]; root != nil {
				ops[root.Entity] = true
			}
		}
	}
	for _, c := range w.Cells {
		if c.Kind == "burn" {
			continue
		}
		ops[prefix(c.ID)] = true
		for _, e := range c.Path {
			if e.Birth != "" {
				birth(e.Birth)
			}
			if e.Reason == "expire" {
				ops[prefix(e.ID)] = true
			}
		}
		source(c)
	}
	if w.Life != nil {
		for _, r := range w.Life.Bonds {
			fish(r.A)
			fish(r.B)
		}
		for id, r := range w.Life.Places {
			fish(id)
			ops[r.Scene] = true
		}
		for id, r := range w.Life.Haunts {
			fish(id)
			ops[r.Scene] = true
		}
		for _, r := range w.Life.Events {
			for _, id := range r.Fishes {
				fish(id)
			}
			for _, id := range r.Plants {
				if c := index[id]; c != nil {
					for _, e := range c.Path {
						if e.Birth != "" {
							birth(e.Birth)
						}
					}
					source(c)
				}
			}
		}
		for _, r := range w.Life.Stories {
			fish(r.Fish)
			fish(r.Other)
			for _, id := range r.Parents {
				fish(id)
			}
			ops[r.Scene] = true
		}
	}
	if w.Legends != nil {
		for id := range w.Legends.Deaths {
			fish(id)
		}
		for _, r := range w.Legends.Burns {
			fish(r.Fish)
		}
		for _, r := range w.Legends.Events {
			for _, a := range r.Arms {
				fish(a.Fish)
			}
		}
	}
	for id, r := range w.Ops {
		if r.Kind == "sceneEdit" {
			if c := index[r.Cell]; c == nil || c.Kind != "burn" {
				ops[id] = true
			}
		}
	}
	for id, r := range w.ArchivedOps {
		current := w.Ops[id]
		if current != nil && !sameMergeJSON(current, r) {
			continue
		}
		if ops[id] && current == nil {
			w.Ops[id] = cloneOperation(r)
		} else if !ops[id] && current != nil {
			delete(w.Ops, id)
		}
	}
	for id, r := range archived {
		current := w.Breeding[id]
		if current != nil && !sameMergeJSON(current, r) {
			continue
		}
		if births[id] && current == nil {
			w.Breeding[id] = copyMergeRow(r)
			w.BreedingOrder = append(w.BreedingOrder, id)
		} else if !births[id] && current != nil {
			delete(w.Breeding, id)
		}
	}
}

// Archive totals are supplied by the archive reader. Identified cold rows
// can be deduplicated here just like live ops; an empty destination can also
// adopt an existing summary wholesale. For overlapping opaque summaries the
// caller must supply the already-unioned archive totals, not add two totals.
func mergeColdSummary(dst, other *AmbientWorld) {
	empty := len(dst.ArchivedLedger) == 0 && len(dst.ArchivedOps) == 0
	if empty {
		dst.ArchivedLedger = overlay(other.ArchivedLedger)
	} else if dst.ArchivedLedger == nil {
		dst.ArchivedLedger = map[string]int{}
	}
	if dst.ArchivedOps == nil {
		dst.ArchivedOps = map[string]*Operation{}
	}
	add := func(op *Operation, sign int) {
		if op == nil {
			return
		}
		dst.ArchivedLedger[op.Actor] += sign * OperationValue(op, op.Actor)
		if op.Kind == "referral" && op.Inviter != op.Actor {
			dst.ArchivedLedger[op.Inviter] += sign * OperationValue(op, op.Inviter)
		}
	}
	for id, op := range other.ArchivedOps {
		old := dst.ArchivedOps[id]
		winner := old
		if old == nil {
			winner = op
		} else if op.Kind == "referral" && old.Kind == "referral" {
			winner = ChooseReferral(old, op, dst.RulesV2)
		}
		if winner != old {
			if !empty {
				add(old, -1)
				add(winner, 1)
			}
			dst.ArchivedOps[id] = cloneOperation(winner)
		}
	}
	dst.ArchivedChats = overlay(dst.ArchivedChats, other.ArchivedChats)
}
