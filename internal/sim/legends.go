package sim

import (
	"bytes"
	"encoding/json"
	"math"
	"slices"
)

const (
	LegendPeriod   = 600000
	LegendCooldown = 7200000
	LegendOpening  = 2000
	LegendWarning  = 20000
	LegendLimit    = 64
)

type LegendScheduleResult struct {
	ID, Seed, Kind          string
	Slot                    int64
	X, Floor                int
	Started, Duration, Ends int64
	Direction               int
}

func LegendSchedule(roots map[string]int64, seed string, slot int64) *LegendScheduleResult {
	root, ok := roots[seed]
	started := slot * LegendPeriod
	if !ok || slot < 0 || started < root {
		return nil
	}
	id := "legend:" + seed + ":" + stamp(slot)
	roll := HashString("awakening:"+id) % 10000
	kind := ""
	switch {
	case roll < 20:
		kind = "cthulhu"
	case roll < 40:
		kind = "godzilla"
	case roll < 140:
		kind = "ship"
	default:
		return nil
	}
	d := MakeTerrain(seed, root).Depths
	var x int
	duration := int64(600000)
	if kind == "ship" {
		x = int(HashString("route:"+id) % 1000)
		duration = 3600000
	} else {
		deep := uint8(0)
		for _, v := range d {
			deep = max(deep, v)
		}
		var xs [WorldWidth]int
		n := 0
		for i, v := range d {
			if v == deep {
				xs[n] = i
				n++
			}
		}
		x = xs[HashString("rift:"+id)%uint32(n)]
	}
	return &LegendScheduleResult{id, seed, kind, slot, x, int(d[x]), started, duration, started + duration, int(HashString("wind:"+id)>>24%2)*2 - 1}
}

type LegendArm struct {
	Fish       string       `json:"fish"`
	At         int64        `json:"at"`
	X          float64      `json:"x"`
	Y          float64      `json:"y"`
	Pose       BreedingPose `json:"pose"`
	Cells      []string     `json:"cells"`
	MigratedAt *int64       `json:"migratedAt,omitempty"`
}
type LegendDrop struct {
	Minute int `json:"minute"`
	Index  int `json:"index"`
}
type GhostOrigin struct {
	Seed   string       `json:"seed"`
	Slot   int64        `json:"slot"`
	Minute int          `json:"minute"`
	Prior  []LegendDrop `json:"prior"`
	Index  int          `json:"index"`
}
type LegendEvent struct {
	Seed            string             `json:"seed"`
	Slot            int64              `json:"slot"`
	At              int64              `json:"at"`
	Arms            map[int]*LegendArm `json:"arms"`
	Minute          int                `json:"minute"`
	Drops           []LegendDrop       `json:"drops"`
	missingRequired bool
}

func (e *LegendEvent) UnmarshalJSON(data []byte) error {
	type plain LegendEvent
	var row struct {
		plain
		Minute *int `json:"minute"`
	}
	if err := json.Unmarshal(data, &row); err != nil {
		return err
	}
	*e = LegendEvent(row.plain)
	e.missingRequired = row.Minute == nil
	if row.Minute != nil {
		e.Minute = *row.Minute
	}
	return nil
}

type LegendBurn struct {
	Seed   string  `json:"seed"`
	Slot   int64   `json:"slot"`
	At     int64   `json:"at"`
	Reason string  `json:"reason"`
	Arm    *int    `json:"arm,omitempty"`
	Attack *int    `json:"attack,omitempty"`
	Fish   string  `json:"fish"`
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
}
type LegendDeath struct {
	Seed   string `json:"seed"`
	Slot   int64  `json:"slot"`
	At     int64  `json:"at"`
	Reason string `json:"reason"`
}
type LegendsState struct {
	At                                int64                   `json:"at"`
	Through                           map[string]int64        `json:"through"`
	Events                            map[string]*LegendEvent `json:"events"`
	Burns                             map[string]*LegendBurn  `json:"burns"`
	Deaths                            map[string]*LegendDeath `json:"deaths"`
	EventOrder, BurnOrder, DeathOrder []string                `json:"-"`
}

func NewLegends(at int64) *LegendsState {
	return &LegendsState{At: at, Through: map[string]int64{}, Events: map[string]*LegendEvent{}, Burns: map[string]*LegendBurn{}, Deaths: map[string]*LegendDeath{}}
}
func orderedMapKeys[T any](m map[string]*T, order []string, rulesV2 ...bool) []string {
	if len(m) == 0 {
		return nil
	}
	if len(order) == len(m) {
		complete := true
		for _, k := range order {
			if _, ok := m[k]; !ok {
				complete = false
				break
			}
		}
		if complete {
			return order
		}
	}
	keys := make([]string, 0, len(m))
	seen := make(map[string]bool, len(m))
	for _, k := range order {
		if _, ok := m[k]; ok && !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	var extra []string
	for k := range m {
		if !seen[k] {
			extra = append(extra, k)
		}
	}
	slices.SortFunc(extra, ruleComparator(compareFeedingID, rulesV2...))
	return append(keys, extra...)
}
func orderedJSON[T any](m map[string]*T, order []string) (json.RawMessage, error) {
	if m == nil {
		return json.RawMessage("null"), nil
	}
	var out bytes.Buffer
	out.WriteByte('{')
	for i, k := range orderedMapKeys(m, order) {
		if i > 0 {
			out.WriteByte(',')
		}
		key, err := json.Marshal(k)
		if err != nil {
			return nil, err
		}
		v, err := json.Marshal(m[k])
		if err != nil {
			return nil, err
		}
		out.Write(key)
		out.WriteByte(':')
		out.Write(v)
	}
	out.WriteByte('}')
	return out.Bytes(), nil
}
func decodeMapOrder(raw json.RawMessage) (keys []string, err error) {
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, nil
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if _, err = d.Token(); err != nil {
		return
	}
	for d.More() {
		k, e := d.Token()
		if e != nil {
			return nil, e
		}
		var value json.RawMessage
		if e = d.Decode(&value); e != nil {
			return nil, e
		}
		keys = append(keys, k.(string))
	}
	return
}

type legendsJSON LegendsState

func (l *LegendsState) UnmarshalJSON(data []byte) error {
	var decoded legendsJSON
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*l = LegendsState(decoded)
	var raw struct{ Events, Burns, Deaths json.RawMessage }
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var err error
	if l.EventOrder, err = decodeMapOrder(raw.Events); err != nil {
		return err
	}
	if l.BurnOrder, err = decodeMapOrder(raw.Burns); err != nil {
		return err
	}
	l.DeathOrder, err = decodeMapOrder(raw.Deaths)
	return err
}
func (l LegendsState) MarshalJSON() ([]byte, error) {
	e, err := orderedJSON(l.Events, l.EventOrder)
	if err != nil {
		return nil, err
	}
	b, err := orderedJSON(l.Burns, l.BurnOrder)
	if err != nil {
		return nil, err
	}
	d, err := orderedJSON(l.Deaths, l.DeathOrder)
	if err != nil {
		return nil, err
	}
	return json.Marshal(struct {
		legendsJSON
		Events json.RawMessage `json:"events"`
		Burns  json.RawMessage `json:"burns"`
		Deaths json.RawMessage `json:"deaths"`
	}{legendsJSON(l), e, b, d})
}
func ActiveLegend(w *AmbientWorld, now int64) *LegendScheduleResult {
	if w.Legends == nil {
		return nil
	}
	var best *LegendScheduleResult
	for _, e := range w.Legends.Events {
		if now < e.At || now >= e.Slot*LegendPeriod+3600000 {
			continue
		}
		s := LegendSchedule(w.Roots, e.Seed, e.Slot)
		if s != nil && now < s.Ends && (best == nil || s.Started < best.Started || s.Started == best.Started && w.compareID(s.ID, best.ID) < 0) {
			best = s
		}
	}
	return best
}
func LegendTitle(kind string) string {
	return map[string]string{"cthulhu": "克苏鲁", "godzilla": "哥斯拉", "ship": "幽灵船"}[kind]
}

type LegendCell struct {
	Index       int
	X, Y        float64
	Ch, Role    string
	Arm, Attack int
}

var legendModels = map[string][]string{
	"cthulhu":  {"   克     克   ", "   克克   克克   ", "    克苏苏苏克    ", "   克苏苏苏苏苏克   ", "   克苏鲁苏鲁苏克   ", "    苏苏苏苏苏    ", "    苏鲁鲁鲁苏    ", "   苏苏鲁克鲁苏苏   ", "  克苏苏克克克苏苏克  ", "   克苏苏克苏苏克   ", "    鲁苏苏苏鲁    ", "     鲁克鲁     "},
	"godzilla": {"          哥哥哥    ", "        哥哥斯斯哥哥  ", "       哥斯斯斯拉斯哥 ", "       哥斯拉拉斯斯哥 ", "        哥斯斯斯斯哥  ", "      拉哥斯斯哥哥   ", "     拉哥斯斯斯哥    ", "    拉哥斯斯斯斯哥   ", "   拉哥斯斯斯斯斯哥  ", "  拉哥斯斯斯斯斯斯哥 ", "   哥斯斯斯斯斯斯哥  ", "  拉哥斯斯斯斯斯哥   ", "  哥斯斯斯斯斯斯哥   ", " 拉哥斯斯斯斯斯斯哥  ", " 哥斯斯斯斯斯斯斯哥  ", "拉斯斯斯斯哥斯斯斯哥 ", "拉斯斯斯哥 哥斯斯哥 ", "拉拉拉哥  哥斯斯哥 ", "        哥斯哥斯哥 ", "       哥哥哥哥哥哥 "},
	"ship":     {"         灵         ", "         灵幽        ", "       幽灵幽幽       ", "      幽幽灵 幽幽      ", "     幽幽 灵幽 幽幽     ", "    幽幽  灵 幽 幽幽    ", "         灵         ", " 船船幽幽船船灵船船 幽船船 ", "  船幽幽船 船幽幽船船幽船  ", "   船船 幽船船船 幽船船   ", "    船船船船船船船船船    "},
}

func ModelCells(kind string) []LegendCell {
	rows := legendModels[kind]
	width := 0
	for _, r := range rows {
		width = max(width, len([]rune(r)))
	}
	var cells []LegendCell
	for y, r := range rows {
		for x, ch := range []rune(r) {
			if ch != ' ' {
				cells = append(cells, LegendCell{Index: len(cells), X: float64(x - width/2), Y: float64(y - len(rows) + 1), Ch: string(ch), Role: "body"})
			}
		}
	}
	return cells
}

type AtomicState struct {
	Attack           int
	Phase            float64
	Charging, Firing bool
	Length           float64
}

func AtomicPhase(age float64) AtomicState {
	elapsed := age - 20
	attack := int(math.Floor(elapsed / 60))
	phase := elapsed - float64(attack)*60
	return AtomicState{attack, phase, elapsed >= 0 && phase < 8, elapsed >= 0 && phase >= 8 && phase < 12, max(0, min(30, (phase-8)*12+1))}
}
func LegendPosition(roots map[string]int64, s *LegendScheduleResult, now int64) (float64, float64) {
	age := float64(now-s.Started) / 1000
	x := float64(s.X)
	if s.Kind == "ship" {
		x += age * .2 * float64(s.Direction)
		return WrapXFloat(x), 0
	}
	if s.Kind == "godzilla" {
		x += math.Sin(max(0, age-20)/60) * 20
	}
	x = WrapXFloat(x)
	d := MakeTerrain(s.Seed, roots[s.Seed]).Depths
	height := float64(len(legendModels[s.Kind]) - 1)
	progress := max(0, min(1, (age-10)/10))
	sinking := max(0, min(1, (age-570)/30)) * (height + 2)
	return x, (100+height)*(1-progress) + (float64(d[int(x)])-1)*progress + sinking
}
func tentacleCells(age float64, bindings map[int]LifePoint) []LegendCell {
	var out []LegendCell
	for arm := 0; arm < 8; arm++ {
		side := 1.
		if arm < 4 {
			side = -1
		}
		rank := float64(arm % 4)
		phase := age*.45 + float64(arm)*.9
		ax, ay := side*3, -5-rank*1.1
		tx, ty := side*(10+rank+math.Sin(phase)*1.5), -11+rank*3.3+math.Cos(phase)*1.5
		binding, held := bindings[arm]
		if held {
			tx, ty = binding.X, binding.Y
		} else if age > 570 {
			reach := 1 - max(0, min(1, (age-570)/30))*.75
			tx, ty = ax+(tx-ax)*reach, ay+(ty-ay)*reach
		}
		bx, by := side*(5+rank*.7), ay-3-math.Sin(phase)
		cx, cy := tx-side*3, ty+math.Cos(phase+1)*3
		seen := map[FracKey]bool{}
		for i := 0; i <= 64; i++ {
			t := float64(i) / 64
			u := 1 - t
			curve := func(a, b, c, d float64) float64 { return math.Floor(u*u*u*a + 3*u*u*t*b + 3*u*t*t*c + t*t*t*d + .5) }
			x, y := curve(ax, bx, cx, tx), curve(ay, by, cy, ty)
			k := FracKey{x, y}
			if seen[k] {
				continue
			}
			seen[k] = true
			out = append(out, LegendCell{X: x, Y: y, Ch: [...]string{"克", "苏", "鲁"}[(i+arm)%3], Role: "arm", Arm: arm})
		}
		if held {
			ch := "鲁"
			if arm%2 != 0 {
				ch = "苏"
			}
			for _, n := range feedingNeighbors {
				out = append(out, LegendCell{X: math.Floor(tx + n.X + .5), Y: math.Floor(ty + n.Y + .5), Ch: ch, Role: "binding", Arm: arm})
			}
		}
	}
	return out
}
func LegendGeometry(w *AmbientWorld, e *LegendEvent, now int64, scenery map[FracKey]sceneryCell) []LegendCell {
	s := LegendSchedule(w.Roots, e.Seed, e.Slot)
	if s == nil || now < e.At || now >= s.Ends {
		return nil
	}
	age := float64(now-s.Started) / 1000
	x, y := LegendPosition(w.Roots, s, now)
	if s.Kind != "ship" && age >= 20 {
		height := float64(len(legendModels[s.Kind]) - 1)
		y = float64(w.Depths[int(x)]) - 1 + max(0, min(1, (age-570)/30))*(height+2)
	}
	cells := ModelCells(s.Kind)
	switch s.Kind {
	case "cthulhu":
		bindings := map[int]LifePoint{}
		for a, b := range e.Arms {
			bindings[a] = LifePoint{X: DeltaX(b.X, x), Y: b.Y - y}
		}
		cells = append(cells, tentacleCells(age, bindings)...)
	case "godzilla":
		p := AtomicPhase(age)
		r := HashString("breath:" + s.ID + ":" + itoa(max(0, p.Attack)))
		direction := float64(int((r>>24)%2)*2 - 1)
		dy := 0.
		if (r>>16)%2 == 0 {
			dy = -1
		}
		spines := 0
		for _, c := range cells {
			if c.Ch == "拉" {
				spines++
			}
		}
		lit := 0
		if p.Firing {
			lit = spines
		} else if p.Charging {
			lit = int(math.Ceil(float64(spines) * p.Phase / 8))
		}
		for i := range cells {
			cells[i].X *= direction
			if cells[i].Ch == "拉" && lit > 0 {
				cells[i].Role = "charge"
				lit--
			}
		}
		if p.Firing {
			for d := 0; d < int(math.Ceil(p.Length)); d++ {
				for width := 0; width < 2; width++ {
					cells = append(cells, LegendCell{X: direction * float64(8+d), Y: -17 + dy*float64(d) + float64(width), Ch: [...]string{"原", "子", "吐", "息"}[(d+width)%4], Role: "beam", Attack: p.Attack})
				}
			}
		}
	case "ship":
		cells = slices.DeleteFunc(cells, func(c LegendCell) bool {
			return slices.ContainsFunc(e.Drops, func(d LegendDrop) bool { return d.Index == c.Index })
		})
		for i := range cells {
			cells[i].Y += math.Sin(age*.5) * .2
		}
	}
	stopped := [8]bool{}
	beamStopped := false
	out := cells[:0]
	for _, c := range cells {
		c.X = WrapXFloat(math.Floor(x + c.X + .5))
		c.Y = math.Floor(y + c.Y + .5)
		if scenery != nil && (c.Role == "arm" || c.Role == "beam") {
			_, blocked := scenery[fracKey(c.X, c.Y)]
			blocked = blocked || !WaterAt(&w.Depths, c.X, c.Y)
			if c.Role == "arm" {
				stopped[c.Arm] = stopped[c.Arm] || blocked
				if stopped[c.Arm] {
					continue
				}
			} else {
				beamStopped = beamStopped || blocked
				if beamStopped {
					continue
				}
			}
		}
		out = append(out, c)
	}
	return out
}
func GhostRoll(seed string, slot int64, minute int) bool {
	return (HashString("maggot:"+seed+":"+stamp(slot)+":"+itoa(minute))>>8)%100 == 0
}
func GhostIndex(seed string, slot int64, minute int) int {
	cells := ModelCells("ship")
	if minute < 1 || minute > len(cells) {
		return -1
	}
	prefix := HashString("plank:" + seed + ":" + stamp(slot) + ":")
	slices.SortFunc(cells, func(a, b LegendCell) int {
		ha, hb := HashStringSeed(itoa(a.Index), prefix), HashStringSeed(itoa(b.Index), prefix)
		if ha < hb {
			return -1
		}
		if ha > hb {
			return 1
		}
		return a.Index - b.Index
	})
	return cells[minute-1].Index
}
func GhostSource(roots map[string]int64, g *GhostOrigin) *CharCell {
	if g == nil {
		return nil
	}
	s := LegendSchedule(roots, g.Seed, g.Slot)
	if s == nil || s.Kind != "ship" || g.Minute < 1 || g.Minute > 60 || !GhostRoll(g.Seed, g.Slot, g.Minute) || g.Prior == nil || len(g.Prior) >= 60 {
		return nil
	}
	last := 0
	for _, d := range g.Prior {
		if d.Minute <= last || d.Minute >= g.Minute || !GhostRoll(g.Seed, g.Slot, d.Minute) || d.Index != GhostIndex(g.Seed, g.Slot, d.Minute) {
			return nil
		}
		last = d.Minute
	}
	if g.Index < 0 || g.Index != GhostIndex(g.Seed, g.Slot, g.Minute) {
		return nil
	}
	born := s.Started + int64(g.Minute)*MinuteMS
	x, _ := LegendPosition(roots, s, born)
	c := ModelCells("ship")[g.Index]
	return &CharCell{ID: "worm:" + s.ID + ":" + itoa(g.Minute), X: WrapXFloat(math.Floor(x + c.X + .5)), Y: 0, Born: born, Created: born, HasBorn: true, HasFall: true, Ch: "蛆", Color: "#b4c794", Kind: "food", Path: []PathEvent{}, Ghost: g}
}
func ValidGhostCell(c *CharCell, roots map[string]int64) bool {
	if c == nil {
		return false
	}
	s := GhostSource(roots, c.Ghost)
	return s != nil && c.ID == s.ID && c.Created == s.Born && c.Payer == "" && c.Path != nil && (c.Kind == "scene" || c.Kind == "burn" || (c.Kind == "food" || c.Kind == "fish") && c.Color == s.Color)
}
func legendStory(w *AmbientWorld, kind, fish string, at int64, s *LegendScheduleResult) {
	if w.Life != nil {
		RecordStory(w, kind, fish, at, Story{Legendary: s.ID, LegendSeed: s.Seed, LegendSlot: &s.Slot})
	}
}
func legendEvents(w *AmbientWorld) []*LegendEvent {
	var r []*LegendEvent
	if w.Legends != nil {
		for _, e := range w.Legends.Events {
			r = append(r, e)
		}
	}
	slices.SortFunc(r, func(a, b *LegendEvent) int {
		if a.At < b.At {
			return -1
		}
		if a.At > b.At {
			return 1
		}
		return w.compareID(a.Seed, b.Seed)
	})
	return r
}
func CapturedFishIDs(w *AmbientWorld, now int64) map[string]bool {
	r := map[string]bool{}
	for _, e := range legendEvents(w) {
		if len(e.Arms) == 0 || now >= e.Slot*LegendPeriod+600000 {
			continue
		}
		s := LegendSchedule(w.Roots, e.Seed, e.Slot)
		if s == nil || s.Kind != "cthulhu" || now >= s.Ends {
			continue
		}
		for _, a := range e.Arms {
			if a.At <= now {
				r[a.Fish] = true
			}
		}
	}
	return r
}
func RetargetCapture(w *AmbientWorld, fish string, now int64) {
	f := w.Fishes[fish]
	if f == nil {
		return
	}
	for _, e := range legendEvents(w) {
		if now >= e.Slot*LegendPeriod+600000 {
			continue
		}
		for arm := 0; arm < 8; arm++ {
			a := e.Arms[arm]
			if a != nil && a.Fish == fish && a.At <= now {
				a.X = WrapXFloat(a.X + DeltaX(f.X, a.Pose.X))
				a.Y += f.Y - a.Pose.Y
				a.Pose = BreedingPose{f.X, f.Y, f.Facing}
				a.MigratedAt = &now
				return
			}
		}
	}
}
func cancelLegendPair(w *AmbientWorld, fish string, at int64) {
	if p := ActiveBreedingFor(w.Breeding, fish, w.RulesV2); p != nil {
		CancelBreeding(p, at, "legend")
		for _, id := range []string{p.Male, p.Female} {
			if f := w.Fishes[id]; f != nil {
				f.CX, f.CY = 0, 0
			}
		}
	}
}
func legendBurn(w *AmbientWorld, c *CharCell, p *LegendBurn) {
	if w.Legends.Burns[c.ID] == nil {
		w.Legends.Burns[c.ID] = p
		w.Legends.BurnOrder = append(w.Legends.BurnOrder, c.ID)
	}
	if c.Kind == "burn" && slices.ContainsFunc(c.Path, func(e PathEvent) bool { return e.Reason == "legendBurn" }) {
		return
	}
	w.transition(c, "burn", "", PathEvent{ID: "legend-burn:" + c.ID + ":" + p.Seed + ":" + stamp(p.Slot), T: p.At, Reason: "legendBurn", Seed: p.Seed, Slot: &p.Slot, Fish: p.Fish, At: &p.At, LegendReason: p.Reason, Arm: p.Arm, Attack: p.Attack})
}
func enforceLegends(w *AmbientWorld) {
	if w.Legends == nil || len(w.Legends.Burns) == 0 && len(w.Legends.Deaths) == 0 {
		return
	}
	if len(w.Legends.Burns) != 0 {
		cells := w.legendCellIndex()
		for _, id := range orderedMapKeys(w.Legends.Burns, w.Legends.BurnOrder, w.RulesV2) {
			p := w.Legends.Burns[id]
			if c := cells[id]; p != nil && c != nil {
				legendBurn(w, c, p)
			}
		}
	}
	var groups map[string][]*CharCell
	for _, id := range orderedMapKeys(w.Legends.Deaths, w.Legends.DeathOrder, w.RulesV2) {
		d := w.Legends.Deaths[id]
		f := w.Fishes[id]
		if f == nil {
			continue
		}
		cancelLegendPair(w, id, d.At)
		if groups == nil {
			if w.workspaceValid() {
				groups = w.workspace.groups
			} else {
				groups = feedingGroups(w.Cells)
			}
		}
		for _, c := range groups[id] {
			if c.Kind != "fish" || c.Entity != id {
				continue
			}
			x, y := CellPosition(*f, *c)
			x = WrapXFloat(x)
			if d.Reason == "cthulhu" {
				legendBurn(w, c, &LegendBurn{Seed: d.Seed, Slot: d.Slot, At: d.At, Reason: d.Reason, Fish: id, X: x, Y: y})
			} else {
				c.X, c.Y = x, y
				w.loose(c, d.At, "shed", "legend-remnant:legend:"+d.Seed+":"+stamp(d.Slot)+":"+c.ID)
			}
		}
		delete(w.Fishes, id)
		if w.Life != nil {
			RecordStory(w, "depart", id, d.At, Story{})
		}
		w.Dirty = true
	}
}
func settleCaptures(w *AmbientWorld, now int64) {
	if w.Legends == nil {
		return
	}
	var cells map[string]*CharCell
	for _, id := range orderedMapKeys(w.Legends.Events, w.Legends.EventOrder, w.RulesV2) {
		e := w.Legends.Events[id]
		if len(e.Arms) == 0 {
			continue
		}
		s := LegendSchedule(w.Roots, e.Seed, e.Slot)
		if s == nil || s.Kind != "cthulhu" {
			continue
		}
		for arm := 0; arm < 8; arm++ {
			a := e.Arms[arm]
			if a == nil {
				continue
			}
			if now >= s.Ends {
				if len(a.Cells) > 0 && cells == nil {
					cells = w.legendCellIndex()
				}
				for _, cid := range a.Cells {
					if c := cells[cid]; c != nil && c.Kind == "fish" && c.Entity == a.Fish {
						i := arm
						legendBurn(w, c, &LegendBurn{Seed: s.Seed, Slot: s.Slot, At: s.Ends, Reason: "cthulhu", Fish: a.Fish, X: a.X, Y: a.Y, Arm: &i})
					}
				}
				if w.Legends.Deaths[a.Fish] == nil {
					w.Legends.Deaths[a.Fish] = &LegendDeath{s.Seed, s.Slot, s.Ends, "cthulhu"}
					w.Legends.DeathOrder = append(w.Legends.DeathOrder, a.Fish)
				}
				if w.Fishes[a.Fish] != nil {
					delete(w.Fishes, a.Fish)
					legendStory(w, "cthulhuDepart", a.Fish, s.Ends, s)
					if w.Life != nil {
						RecordStory(w, "depart", a.Fish, s.Ends, Story{})
					}
					w.Dirty = true
				}
			} else if f := w.Fishes[a.Fish]; f != nil {
				cancelLegendPair(w, a.Fish, now)
				f.X, f.Y, f.Facing, f.CX, f.CY, f.PosAt = a.Pose.X, a.Pose.Y, a.Pose.Facing, 0, 0, now
				if w.workspaceValid() {
					w.workspace.syncPose(w.workspace.slots[a.Fish])
				}
			}
		}
	}
}
func SettleLegendary(w *AmbientWorld, now int64) { settleCaptures(w, now); enforceLegends(w) }
func legendInjure(w *AmbientWorld, id string, at int64, s *LegendScheduleResult) {
	f := w.Fishes[id]
	if f == nil {
		return
	}
	cancelLegendPair(w, id, at)
	body := feedingGroups(w.Cells)[id]
	parts := Components(body)
	hashPart := func(a []*CharCell) uint32 {
		first := a[0].ID
		for _, c := range a {
			if w.compareOrdinal(c.ID, first) < 0 {
				first = c.ID
			}
		}
		return HashString(s.ID + ":" + first)
	}
	slices.SortStableFunc(parts, func(a, b []*CharCell) int {
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		ha, hb := hashPart(a), hashPart(b)
		if ha < hb {
			return -1
		}
		if ha > hb {
			return 1
		}
		return 0
	})
	var keep []*CharCell
	if len(parts) > 0 && len(parts[0]) >= 2 {
		keep = parts[0]
	}
	for _, c := range body {
		if !slices.Contains(keep, c) {
			x, y := CellPosition(*f, *c)
			c.X, c.Y = WrapXFloat(x), y
			w.loose(c, at, "shed", "legend-shed:"+s.ID+":"+id+":"+stamp(at))
		}
	}
	if len(keep) == 0 {
		if w.Legends.Deaths[id] == nil {
			w.Legends.Deaths[id] = &LegendDeath{s.Seed, s.Slot, at, "atomic"}
			w.Legends.DeathOrder = append(w.Legends.DeathOrder, id)
		}
		delete(w.Fishes, id)
		if w.Life != nil {
			RecordStory(w, "depart", id, at, Story{})
		}
	} else {
		legendStory(w, "atomicSurvivor", id, at, s)
	}
	w.FoodRevision++
	w.Dirty = true
}
func legendArmHasFish(e *LegendEvent, id string) bool {
	for _, a := range e.Arms {
		if a != nil && a.Fish == id {
			return true
		}
	}
	return false
}

func ProcessLegends(w *AmbientWorld, now int64) {
	if w.Legends == nil {
		w.Legends = NewLegends(w.Tick)
	}
	l := w.Legends
	elapsed := now - l.At
	continuous := elapsed > 0 && elapsed <= 2500
	enforceLegends(w)
	seed := seedOf(w)
	slot := floorDiv(now, LegendPeriod)
	if prior, ok := l.Through[seed]; !ok || prior < slot {
		l.Through[seed] = slot
		s := LegendSchedule(w.Roots, seed, slot)
		lastEnd := int64(0)
		for _, e := range l.Events {
			if v := LegendSchedule(w.Roots, e.Seed, e.Slot); v != nil {
				lastEnd = max(lastEnd, v.Ends)
			}
		}
		if w.Ambient && continuous && s != nil && now-s.Started < LegendOpening && ActiveLegend(w, now) == nil && now >= lastEnd+LegendCooldown {
			l.Events[s.ID] = &LegendEvent{Seed: seed, Slot: slot, At: now, Arms: map[int]*LegendArm{}, Drops: []LegendDrop{}}
		}
		w.Dirty = true
	}
	var event *LegendEvent
	var schedule *LegendScheduleResult
	for _, e := range l.Events {
		if now < e.At || l.At >= e.Slot*LegendPeriod+3600000 {
			continue
		}
		s := LegendSchedule(w.Roots, e.Seed, e.Slot)
		if s != nil && l.At < s.Ends && (schedule == nil || s.Started < schedule.Started || s.Started == schedule.Started && w.compareID(s.ID, schedule.ID) < 0) {
			event, schedule = e, s
		}
	}
	if continuous && event != nil {
		e, s := event, schedule
		if s.Kind == "ship" {
			through := min(60, int((now-s.Started)/MinuteMS))
			for m := e.Minute + 1; m <= through; m++ {
				at := s.Started + int64(m)*MinuteMS
				if at <= l.At || !GhostRoll(s.Seed, s.Slot, m) {
					continue
				}
				g := &GhostOrigin{s.Seed, s.Slot, m, append([]LegendDrop{}, e.Drops...), GhostIndex(s.Seed, s.Slot, m)}
				c := GhostSource(w.Roots, g)
				if c != nil && !slices.ContainsFunc(w.Cells, func(v *CharCell) bool { return v.ID == c.ID }) {
					w.appendLooseFood(c)
					e.Drops = append(e.Drops, LegendDrop{m, g.Index})
					w.Dirty = true
				}
			}
			e.Minute = through
		} else {
			from, until := max(e.At, l.At+1), min(now, s.Ends-1)
			var occ *feedingOccupancy
			var scenery map[FracKey]sceneryCell
			hurt := map[string]int64{}
			var hurtOrder []string
			for t := from; t <= until; {
				if t-s.Started >= LegendWarning {
					if scenery == nil {
						scenery = w.scenery(true)
					}
					for _, c := range LegendGeometry(w, e, t, scenery) {
						if c.Role != "arm" && c.Role != "beam" {
							continue
						}
						if occ == nil {
							occ = indexFeeding(&w.FeedingWorld)
						}
						owners := occ.fish[feedingFishKey(c.X, c.Y)]
						if len(owners) == 0 {
							continue
						}
						id := owners[len(owners)-1]
						f := w.Fishes[id]
						if f == nil {
							continue
						}
						if c.Role == "arm" {
							if e.Arms[c.Arm] != nil || CapturedFishIDs(w, t)[id] || legendArmHasFish(e, id) {
								continue
							}
							ids := []string{}
							for _, cell := range occ.groups[id] {
								ids = append(ids, cell.ID)
							}
							slices.SortFunc(ids, w.compareOrdinal)
							e.Arms[c.Arm] = &LegendArm{Fish: id, At: t, X: c.X, Y: c.Y, Pose: BreedingPose{f.X, f.Y, f.Facing}, Cells: ids}
							cancelLegendPair(w, id, t)
							legendStory(w, "captured", id, t, s)
							w.Dirty = true
						} else {
							for _, cell := range occ.groups[id] {
								if cell.Kind != "fish" {
									continue
								}
								x, y := CellPosition(*f, *cell)
								if fracKey(x, y) != fracKey(c.X, c.Y) {
									continue
								}
								attack := c.Attack
								legendBurn(w, cell, &LegendBurn{Seed: s.Seed, Slot: s.Slot, At: t, Reason: "atomic", Fish: id, X: c.X, Y: c.Y, Attack: &attack})
								if _, ok := hurt[id]; !ok {
									hurtOrder = append(hurtOrder, id)
								}
								hurt[id] = t
							}
						}
					}
				}
				if t == until {
					break
				}
				t = min(t+100, until)
			}
			for _, id := range hurtOrder {
				legendInjure(w, id, hurt[id], s)
			}
		}
	} else if !continuous {
		for _, e := range l.Events {
			if s := LegendSchedule(w.Roots, e.Seed, e.Slot); s != nil && s.Kind == "ship" {
				e.Minute = max(e.Minute, min(60, int(floorDiv(now-s.Started, MinuteMS))))
			}
		}
	}
	SettleLegendary(w, now)
	l.At = now
	if len(l.Events) > 0 {
		ordered := len(l.EventOrder) == len(l.Events) && len(l.Events) <= LegendLimit
		for i, k := range l.EventOrder {
			if !ordered {
				break
			}
			e := l.Events[k]
			if e == nil {
				ordered = false
				break
			}
			if i > 0 {
				prev := l.Events[l.EventOrder[i-1]]
				if prev.At < e.At || prev.At == e.At && w.compareID(l.EventOrder[i-1], k) > 0 {
					ordered = false
					break
				}
			}
		}
		if !ordered {
			l.EventOrder = rankLife(l.Events, LegendLimit, func(e *LegendEvent) int64 { return e.At }, w.RulesV2)
		}
	}
}
func ValidLegendStory(r *Story, roots map[string]int64) bool {
	if r.LegendSlot == nil {
		return false
	}
	s := LegendSchedule(roots, r.LegendSeed, *r.LegendSlot)
	if s == nil || r.Legendary != s.ID {
		return false
	}
	switch r.Kind {
	case "shipMeal":
		return s.Kind == "ship" && r.At >= s.Started+MinuteMS
	case "cthulhuDepart":
		return s.Kind == "cthulhu" && r.At == s.Ends
	case "captured":
		return s.Kind == "cthulhu" && r.At >= s.Started+LegendWarning && r.At < s.Ends
	case "atomicSurvivor":
		return s.Kind == "godzilla" && AtomicPhase(float64(r.At-s.Started)/1000).Firing
	}
	return false
}

func MergeLegends(a, b *LegendsState, now int64, rulesV2 ...bool) *LegendsState {
	if a == nil {
		a = NewLegends(now)
	}
	if b == nil {
		b = NewLegends(now)
	}
	r := NewLegends(max(a.At, b.At))
	for _, l := range []*LegendsState{a, b} {
		for k, v := range l.Through {
			r.Through[k] = max(r.Through[k], v)
		}
		for _, k := range orderedMapKeys(l.Burns, l.BurnOrder, rulesV2...) {
			v := l.Burns[k]
			if r.Burns[k] == nil {
				r.BurnOrder = append(r.BurnOrder, k)
			}
			chosen := *chooseLife(r.Burns[k], v, rulesV2...)
			r.Burns[k] = &chosen
		}
		for _, k := range orderedMapKeys(l.Deaths, l.DeathOrder, rulesV2...) {
			v := l.Deaths[k]
			if r.Deaths[k] == nil {
				r.DeathOrder = append(r.DeathOrder, k)
			}
			chosen := *chooseLife(r.Deaths[k], v, rulesV2...)
			r.Deaths[k] = &chosen
		}
		for k, v := range l.Events {
			old := r.Events[k]
			x := *chooseLife(old, v, rulesV2...)
			x.Arms = map[int]*LegendArm{}
			drops := map[int]*LegendDrop{}
			for _, e := range []*LegendEvent{old, v} {
				if e == nil {
					continue
				}
				x.Minute = max(x.Minute, e.Minute)
				for arm, armRecord := range e.Arms {
					prior := x.Arms[arm]
					if prior != nil && prior.Fish == armRecord.Fish {
						a, b := int64(0), int64(0)
						if prior.MigratedAt != nil {
							a = *prior.MigratedAt
						}
						if armRecord.MigratedAt != nil {
							b = *armRecord.MigratedAt
						}
						if a > b {
							continue
						}
						if b > a {
							x.Arms[arm] = armRecord
							continue
						}
					}
					x.Arms[arm] = chooseLife(prior, armRecord, rulesV2...)
				}
				for _, d := range e.Drops {
					copy := d
					drops[d.Minute] = chooseLife(drops[d.Minute], &copy, rulesV2...)
				}
			}
			seen := map[string]bool{}
			for i := 0; i < 8; i++ {
				if arm := x.Arms[i]; arm != nil {
					if seen[arm.Fish] {
						delete(x.Arms, i)
					} else {
						seen[arm.Fish] = true
					}
				}
			}
			x.Drops = []LegendDrop{}
			for _, d := range drops {
				x.Drops = append(x.Drops, *d)
			}
			slices.SortFunc(x.Drops, func(a, b LegendDrop) int { return a.Minute - b.Minute })
			r.Events[k] = &x
		}
	}
	if len(r.Events) > 0 {
		r.EventOrder = rankLife(r.Events, LegendLimit, func(e *LegendEvent) int64 { return e.At }, rulesV2...)
	}
	return r
}
func ValidLegends(l *LegendsState, w *AmbientWorld, now int64) bool {
	if l == nil {
		return true
	}
	time := func(t int64) bool { return t >= 0 && t <= now }
	point := func(x, y float64) bool {
		return isIntFloat(x) && isIntFloat(y) && x >= 0 && x < 1000 && y >= 0 && y <= 100
	}
	if !time(l.At) || l.Through == nil || l.Events == nil || l.Burns == nil || l.Deaths == nil || len(l.Through) > 100000 || len(l.Events) > LegendLimit || len(l.Burns) > 1000000 || len(l.Deaths) > 100000 {
		return false
	}
	for seed, slot := range l.Through {
		if _, ok := w.Roots[seed]; !ok || slot < 0 || slot > now/LegendPeriod {
			return false
		}
	}
	for id, e := range l.Events {
		if e == nil || e.missingRequired {
			return false
		}
		s := LegendSchedule(w.Roots, e.Seed, e.Slot)
		if s == nil || id != s.ID || !time(e.At) || e.At < s.Started || e.At >= s.Started+LegendOpening || e.Arms == nil || len(e.Arms) > 8 || e.Minute < 0 || e.Minute > 60 || e.Drops == nil || len(e.Drops) > 60 || s.Kind != "cthulhu" && len(e.Arms) > 0 || s.Kind != "ship" && (e.Minute != 0 || len(e.Drops) > 0) {
			return false
		}
		used := map[string]bool{}
		for arm, c := range e.Arms {
			if arm < 0 || arm > 7 || c == nil || !lifeFish(w, c.Fish) || used[c.Fish] || !time(c.At) || c.At < s.Started+LegendWarning || c.At >= s.Ends || !point(c.X, c.Y) || !point(c.Pose.X, c.Pose.Y) || c.Pose.Facing != 1 && c.Pose.Facing != -1 || len(c.Cells) < 2 || len(c.Cells) > 10000 || c.MigratedAt != nil && (!time(*c.MigratedAt) || *c.MigratedAt < c.At) {
				return false
			}
			used[c.Fish] = true
			seen := map[string]bool{}
			for _, id := range c.Cells {
				if seen[id] || len(EncodeWTF16(id)) >= 240 {
					return false
				}
				seen[id] = true
			}
		}
		for i, d := range e.Drops {
			if d.Minute > e.Minute || GhostSource(w.Roots, &GhostOrigin{e.Seed, e.Slot, d.Minute, e.Drops[:i], d.Index}) == nil {
				return false
			}
		}
	}
	for id, p := range l.Burns {
		if p == nil {
			return false
		}
		s := LegendSchedule(w.Roots, p.Seed, p.Slot)
		if s == nil || len(EncodeWTF16(id)) > 240 || !lifeFish(w, p.Fish) || !time(p.At) || !point(p.X, p.Y) {
			return false
		}
		if p.Reason == "cthulhu" {
			if s.Kind != "cthulhu" || p.At != s.Ends {
				return false
			}
		} else {
			a := AtomicPhase(float64(p.At-s.Started) / 1000)
			if p.Reason != "atomic" || s.Kind != "godzilla" || !a.Firing || p.Attack == nil || *p.Attack != a.Attack {
				return false
			}
		}
	}
	for id, d := range l.Deaths {
		if d == nil {
			return false
		}
		s := LegendSchedule(w.Roots, d.Seed, d.Slot)
		if s == nil || !lifeFish(w, id) || !time(d.At) {
			return false
		}
		if d.Reason == "cthulhu" {
			if s.Kind != "cthulhu" || d.At != s.Ends {
				return false
			}
		} else if d.Reason != "atomic" || s.Kind != "godzilla" || !AtomicPhase(float64(d.At-s.Started)/1000).Firing {
			return false
		}
	}
	return true
}
