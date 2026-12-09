package sim

import (
	"bytes"
	"encoding/json"
	"math"
	"slices"
	"strings"
)

const (
	WeatherPeriod   = 180000
	WeatherDuration = 55000
	Familiar        = 45
	HauntSeconds    = 45
	ReunionMS       = 180000
	StoryLimit      = 512
	BondLimit       = 4096
	PlanktonLife    = 75000
)

type Bond struct {
	A               string  `json:"a"`
	B               string  `json:"b"`
	Seconds         float64 `json:"seconds"`
	At              int64   `json:"at"`
	LastNear        int64   `json:"lastNear"`
	Run             float64 `json:"run"`
	missingRequired bool
}

func (b *Bond) UnmarshalJSON(data []byte) error {
	type plain Bond
	var row struct {
		plain
		Run *float64 `json:"run"`
	}
	if err := json.Unmarshal(data, &row); err != nil {
		return err
	}
	*b = Bond(row.plain)
	b.missingRequired = row.Run == nil
	if row.Run != nil {
		b.Run = *row.Run
	}
	return nil
}

type Place struct {
	Scene   string  `json:"scene"`
	Seconds float64 `json:"seconds"`
	At      int64   `json:"at"`
}
type Haunt struct {
	Scene           string  `json:"scene"`
	X               float64 `json:"x"`
	Y               float64 `json:"y"`
	At              int64   `json:"at"`
	Away            bool    `json:"away"`
	Visited         bool    `json:"visited"`
	Found           bool    `json:"found"`
	Displaced       *int64  `json:"displaced,omitempty"`
	missingRequired bool
}

func (h *Haunt) UnmarshalJSON(data []byte) error {
	type plain Haunt
	var row struct {
		plain
		Away    *bool `json:"away"`
		Visited *bool `json:"visited"`
		Found   *bool `json:"found"`
	}
	if err := json.Unmarshal(data, &row); err != nil {
		return err
	}
	*h = Haunt(row.plain)
	h.missingRequired = row.Away == nil || row.Visited == nil || row.Found == nil
	if row.Away != nil {
		h.Away = *row.Away
	}
	if row.Visited != nil {
		h.Visited = *row.Visited
	}
	if row.Found != nil {
		h.Found = *row.Found
	}
	return nil
}

type Story struct {
	ID         string   `json:"id"`
	Kind       string   `json:"kind"`
	Fish       string   `json:"fish"`
	At         int64    `json:"at"`
	Other      string   `json:"other,omitempty"`
	Scene      string   `json:"scene,omitempty"`
	Parents    []string `json:"parents,omitempty"`
	Visit      *int64   `json:"visit,omitempty"`
	Event      string   `json:"event,omitempty"`
	EventSeed  string   `json:"eventSeed,omitempty"`
	EventSlot  *int64   `json:"eventSlot,omitempty"`
	Legendary  string   `json:"legendary,omitempty"`
	LegendSeed string   `json:"legendSeed,omitempty"`
	LegendSlot *int64   `json:"legendSlot,omitempty"`
	Cause      string   `json:"cause,omitempty"`
}
type LifeState struct {
	At           int64                   `json:"at"`
	Bonds        map[string]*Bond        `json:"bonds"`
	Places       map[string]*Place       `json:"places"`
	Haunts       map[string]*Haunt       `json:"haunts"`
	Stories      map[string]*Story       `json:"stories"`
	BloomThrough map[string]int64        `json:"bloomThrough"`
	Events       map[string]*RandomEvent `json:"events"`
	EventThrough map[string]int64        `json:"eventThrough"`
	BondOrder    []string                `json:"-"`
}

type lifeStateJSON LifeState

func (l LifeState) MarshalJSON() ([]byte, error) {
	bonds, err := orderedJSON(l.Bonds, l.BondOrder)
	if err != nil {
		return nil, err
	}
	return json.Marshal(struct {
		lifeStateJSON
		Bonds json.RawMessage `json:"bonds"`
	}{lifeStateJSON(l), bonds})
}
func (l *LifeState) UnmarshalJSON(data []byte) error {
	var row struct {
		lifeStateJSON
		Bonds json.RawMessage `json:"bonds"`
	}
	if err := json.Unmarshal(data, &row); err != nil {
		return err
	}
	*l = LifeState(row.lifeStateJSON)
	if len(row.Bonds) == 0 {
		return nil
	}
	if err := json.Unmarshal(row.Bonds, &l.Bonds); err != nil {
		return err
	}
	if l.Bonds == nil {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(row.Bonds))
	if _, err := dec.Token(); err != nil {
		return err
	}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return err
		}
		var value json.RawMessage
		if err = dec.Decode(&value); err != nil {
			return err
		}
		l.BondOrder = append(l.BondOrder, key.(string))
	}
	return nil
}

func NewLife(at int64) *LifeState {
	return &LifeState{At: at, Bonds: map[string]*Bond{}, Places: map[string]*Place{}, Haunts: map[string]*Haunt{}, Stories: map[string]*Story{}, BloomThrough: map[string]int64{}, Events: map[string]*RandomEvent{}, EventThrough: map[string]int64{}}
}
func lifeState(w *AmbientWorld, now int64) *LifeState {
	if w.Life == nil {
		w.Life = NewLife(now)
	}
	if w.Life.Haunts == nil {
		w.Life.Haunts = map[string]*Haunt{}
	}
	if w.Life.Events == nil {
		w.Life.Events = map[string]*RandomEvent{}
	}
	if w.Life.EventThrough == nil {
		w.Life.EventThrough = map[string]int64{}
	}
	return w.Life
}
func Personality(id string) string {
	return [...]string{"quiet", "social", "deep", "curious"}[HashStringSeed(id, HashString("habit:"))%4]
}
func PersonalityText(id string) string {
	return [...]string{"喜欢独自慢慢游", "喜欢往热闹的地方凑", "喜欢在海底附近闲逛", "喜欢绕着造景探索"}[HashStringSeed(id, HashString("habit:"))%4]
}
func seedOf(w *AmbientWorld) string {
	if w.TerrainSeed != "" {
		return w.TerrainSeed
	}
	var first string
	for s := range w.Roots {
		if first == "" || w.compareOrdinal(s, first) < 0 {
			first = s
		}
	}
	return first
}

type Weather struct {
	Seed      string `json:"seed"`
	Slot      int64  `json:"slot"`
	Started   int64  `json:"started"`
	Type      string `json:"type"`
	Active    bool   `json:"active"`
	Direction int    `json:"direction"`
	Label     string `json:"label"`
}

func WeatherAt(w *AmbientWorld, now int64) Weather {
	slot := floorDiv(now, WeatherPeriod)
	seed := seedOf(w)
	key := seed + ":" + stamp(slot)
	started := slot * WeatherPeriod
	kind := [...]string{"calm", "current", "light", "plankton"}[HashString("weather:"+key)%4]
	active := now >= started && now < started+WeatherDuration && kind != "calm" && !(kind == "plankton" && started < w.Roots[seed])
	if !active {
		kind = "calm"
	}
	return Weather{seed, slot, started, kind, active, int(HashString("current:"+key)%2)*2 - 1, map[string]string{"calm": "海里风平浪静", "current": "一阵轻轻的水流", "light": "光带正在海里漫游", "plankton": "浮游食物路过这片海"}[kind]}
}
func LightDepth(w Weather) float64 {
	return 18 + float64(HashString("light:"+w.Seed+":"+stamp(w.Slot))%22)
}

type PlanktonOrigin struct {
	Seed  string `json:"seed"`
	Slot  int64  `json:"slot"`
	Index int    `json:"index"`
}

func PlanktonSource(roots map[string]int64, seed string, slot int64, index int) *CharCell {
	birth, ok := roots[seed]
	born := slot * WeatherPeriod
	if !ok || slot < 0 || index < 0 || index >= 10 || born < birth || HashString("weather:"+seed+":"+stamp(slot))%4 != 3 {
		return nil
	}
	id := "plankton:" + seed + ":" + stamp(slot) + ":" + itoa(index)
	r := HashString(id)
	return &CharCell{ID: id, Ch: "*", Color: "#d8ebb1", X: float64(r % 1000), Y: float64(5 + r/1000%24), Born: born, Created: born, HasBorn: true, HasFall: true, Kind: "food", Path: []PathEvent{}, Plankton: &PlanktonOrigin{seed, slot, index}}
}
func FreshPlankton(c *CharCell) bool {
	if c.Plankton == nil {
		return false
	}
	for _, p := range c.Path {
		if p.Reason == "eat" {
			return false
		}
	}
	return true
}
func ValidPlankton(c *CharCell, roots map[string]int64) bool {
	if c == nil || c.Plankton == nil {
		return false
	}
	p := c.Plankton
	s := PlanktonSource(roots, p.Seed, p.Slot, p.Index)
	if s == nil || c.ID != s.ID || c.Created != s.Born || c.Payer != "" {
		return false
	}
	eaten := !FreshPlankton(c)
	return ((c.Kind == "scene" || c.Kind == "burn") && eaten || c.Color == s.Color) && (c.Kind == "burn" || c.Kind == "fish" || c.Kind == "food" || c.Kind == "scene") && (eaten || c.Kind != "scene" && c.Ch == s.Ch && c.Born == s.Born)
}
func SpawnPlankton(w *AmbientWorld, now int64) {
	l := lifeState(w, now)
	weather := WeatherAt(w, now)
	if weather.Type != "plankton" {
		return
	}
	if slot, ok := l.BloomThrough[weather.Seed]; ok && slot >= weather.Slot {
		return
	}
	l.BloomThrough[weather.Seed] = weather.Slot
	var o *feedingOccupancy
	foods := w.Cells
	if w.workspaceValid() && w.workspace.usable() {
		o = &w.workspace.occupancy
		foods = w.workspace.foods
	} else {
		o = indexFeeding(&w.FeedingWorld)
	}
	sc := w.scenery(true)
	occupied := map[FracKey]bool{}
	ids := map[string]bool{}
	prefix := "plankton:" + weather.Seed + ":" + stamp(weather.Slot) + ":"
	for _, c := range w.Cells {
		if strings.HasPrefix(c.ID, prefix) {
			ids[c.ID] = true
		}
	}
	for _, c := range foods {
		if c.Kind == "food" || c.Kind == "seaweed" {
			occupied[fracKey(c.X, c.Y)] = true
		}
	}
	for i := 0; i < 10; i++ {
		c := PlanktonSource(w.Roots, weather.Seed, weather.Slot, i)
		if c != nil && !ids[c.ID] && WaterAt(&w.Depths, c.X, c.Y) && len(o.owners(feedingFishKey(c.X, c.Y))) == 0 && sc[fracKey(c.X, c.Y)].cell == nil && !occupied[fracKey(c.X, c.Y)] {
			w.appendLooseFood(c)
			w.Dirty = true
		}
	}
}
func DissolvePlankton(w *AmbientWorld, now int64) {
	for _, c := range w.Cells {
		if c.Kind == "food" && c.Plankton != nil && now-c.Born >= PlanktonLife && FreshPlankton(c) {
			w.transition(c, "burn", "", PathEvent{ID: "dissolve:" + c.ID, T: c.Born + PlanktonLife, Reason: "dissolve"})
		}
	}
}
func pairKey(a, b string, rulesV2 ...bool) string {
	if ruleComparator(compareUTF16, rulesV2...)(a, b) > 0 {
		a, b = b, a
	}
	return a + "|" + b
}
func chooseLife[T any](a, b *T, rulesV2 ...bool) *T {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	var x, y bytes.Buffer
	ex, ey := json.NewEncoder(&x), json.NewEncoder(&y)
	ex.SetEscapeHTML(false)
	ey.SetEscapeHTML(false)
	_ = ex.Encode(a)
	_ = ey.Encode(b)
	if ruleComparator(compareUTF16, rulesV2...)(x.String(), y.String()) < 0 {
		return a
	}
	return b
}
func rankLife[T any](m map[string]*T, limit int, at func(*T) int64, rulesV2 ...bool) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b string) int {
		if at(m[a]) > at(m[b]) {
			return -1
		}
		if at(m[a]) < at(m[b]) {
			return 1
		}
		return ruleComparator(compareFeedingID, rulesV2...)(a, b)
	})
	for _, k := range keys[min(limit, len(keys)):] {
		delete(m, k)
	}
	return keys[:min(limit, len(keys))]
}
func RecordStory(w *AmbientWorld, kind, fish string, at int64, s Story) {
	l := lifeState(w, at)
	id := kind + ":" + fish
	for _, v := range []string{s.Other, s.Scene} {
		if v != "" {
			id += ":" + v
		}
	}
	if kind == "reunion" {
		id += ":" + stamp(floorDiv(at, 600000))
	}
	if s.Visit != nil {
		id += ":" + stamp(*s.Visit)
	}
	for _, v := range []string{s.Event, s.Legendary} {
		if v != "" {
			id += ":" + v
		}
	}
	s.ID, s.Kind, s.Fish, s.At = id, kind, fish, at
	if w.storyBatch {
		w.retainStory(&s)
		w.Dirty = true
		return
	}
	l.Stories[id] = chooseLife(l.Stories[id], &s, w.RulesV2)
	if len(l.Stories) > StoryLimit {
		rankLife(l.Stories, StoryLimit, func(s *Story) int64 { return s.At }, w.RulesV2)
	}
	w.Dirty = true
}

// Retaining top K after each record is equivalent to JS's batched trim:
// distinct additions commute; repeated IDs see only surviving previous rows.
// A max-heap avoids sorting 1024 records repeatedly at a crowded reunion.
func (w *AmbientWorld) retainStory(s *Story) {
	l := w.Life
	m := l.Stories
	id := s.ID
	worse := func(a, b string) bool {
		x, y := m[a], m[b]
		return x.At < y.At || x.At == y.At && w.compareID(a, b) > 0
	}
	down := func(i int) {
		for {
			j := i*2 + 1
			if j >= len(w.storyHeap) {
				return
			}
			if j+1 < len(w.storyHeap) && worse(w.storyHeap[j+1], w.storyHeap[j]) {
				j++
			}
			if !worse(w.storyHeap[j], w.storyHeap[i]) {
				return
			}
			w.storyHeap[i], w.storyHeap[j] = w.storyHeap[j], w.storyHeap[i]
			i = j
		}
	}
	up := func(i int) {
		for i > 0 {
			p := (i - 1) / 2
			if !worse(w.storyHeap[i], w.storyHeap[p]) {
				break
			}
			w.storyHeap[i], w.storyHeap[p] = w.storyHeap[p], w.storyHeap[i]
			i = p
		}
	}
	if old := m[id]; old != nil {
		chosen := chooseLife(old, s, w.RulesV2)
		m[id] = chosen
		if w.storyHeapReady && chosen.At != old.At {
			if i := slices.Index(w.storyHeap, id); i >= 0 {
				if chosen.At < old.At {
					up(i)
				} else {
					down(i)
				}
			}
		}
		return
	}
	if len(m) < StoryLimit {
		m[id] = s
		return
	}
	if !w.storyHeapReady {
		w.storyHeap = w.storyHeap[:0]
		for k := range m {
			w.storyHeap = append(w.storyHeap, k)
		}
		for i := len(w.storyHeap)/2 - 1; i >= 0; i-- {
			down(i)
		}
		w.storyHeapReady = true
	}
	worst := w.storyHeap[0]
	if s.At < m[worst].At || s.At == m[worst].At && w.compareID(id, worst) >= 0 {
		return
	}
	delete(m, worst)
	m[id] = s
	w.storyHeap[0] = id
	down(0)
}
func latestLife[T any](a, b *T, at func(*T) int64, rulesV2 ...bool) *T {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	if at(a) > at(b) {
		return a
	}
	if at(b) > at(a) {
		return b
	}
	return chooseLife(a, b, rulesV2...)
}
func MergeBonds(a, b map[string]*Bond, rulesV2 ...bool) map[string]*Bond {
	r := make(map[string]*Bond, len(a)+len(b))
	for k, v := range a {
		x := *v
		r[k] = &x
	}
	for k, v := range b {
		old := r[k]
		x := *latestLife(old, v, func(s *Bond) int64 { return s.At }, rulesV2...)
		if old != nil {
			x.Seconds = max(old.Seconds, v.Seconds)
		}
		r[k] = &x
	}
	rankLife(r, BondLimit, func(s *Bond) int64 { return s.At }, rulesV2...)
	return r
}
func MergeLife(a, b *LifeState, w *AmbientWorld) *LifeState {
	if a == nil {
		a = NewLife(w.Tick)
	}
	if b == nil {
		b = NewLife(w.Tick)
	}
	r := NewLife(max(a.At, b.At))
	r.Bonds = MergeBonds(a.Bonds, b.Bonds, w.RulesV2)
	r.BondOrder = rankLife(r.Bonds, BondLimit, func(s *Bond) int64 { return s.At }, w.RulesV2)
	for _, l := range []*LifeState{a, b} {
		for k, v := range l.Places {
			old := r.Places[k]
			x := *latestLife(old, v, func(s *Place) int64 { return s.At }, w.RulesV2)
			if old != nil && old.Scene == v.Scene {
				x.Seconds = max(old.Seconds, v.Seconds)
			}
			r.Places[k] = &x
		}
		for k, v := range l.Haunts {
			if w.Fishes[k] != nil {
				x := *latestLife(r.Haunts[k], v, func(s *Haunt) int64 { return s.At }, w.RulesV2)
				r.Haunts[k] = &x
			}
		}
		for k, v := range l.Stories {
			r.Stories[k] = chooseLife(r.Stories[k], v, w.RulesV2)
		}
		for k, v := range l.Events {
			r.Events[k] = chooseLife(r.Events[k], v, w.RulesV2)
		}
		for k, v := range l.BloomThrough {
			r.BloomThrough[k] = max(r.BloomThrough[k], v)
		}
		for k, v := range l.EventThrough {
			r.EventThrough[k] = max(r.EventThrough[k], v)
		}
	}
	for k, v := range r.Places {
		if w.Fishes[k] == nil || w.Scenes[v.Scene] == nil {
			delete(r.Places, k)
		}
	}
	rankLife(r.Haunts, BondLimit, func(s *Haunt) int64 { return s.At }, w.RulesV2)
	rankLife(r.Stories, StoryLimit, func(s *Story) int64 { return s.At }, w.RulesV2)
	rankLife(r.Events, EventLimit, func(s *RandomEvent) int64 { return s.At }, w.RulesV2)
	return r
}
func validRange(v, lo, hi float64) bool { return v >= lo && v <= hi }
func lifeFish(w *AmbientWorld, id string) bool {
	if strings.HasPrefix(id, "born:") {
		if r := w.Breeding[id[5:]]; r != nil && r.Status == "born" && r.Baby != nil && r.Baby.ID == id {
			return true
		}
	}
	if op := w.Ops[id]; op != nil && op.Kind == "fish" && op.ID == id {
		return true
	}
	for _, op := range w.Ops {
		if op.ID == id && op.Kind == "fish" {
			return true
		}
	}
	return false
}
func lifeScene(w *AmbientWorld, id string) bool { return w.Ops[id] != nil && w.Ops[id].Kind == "scene" }
func ValidateLife(l *LifeState, w *AmbientWorld, now int64) bool {
	if l == nil {
		return true
	}
	time := func(t int64) bool { return t >= 0 && t <= now }
	if !time(l.At) || l.Bonds == nil || l.Places == nil || l.Stories == nil || l.BloomThrough == nil || len(l.Bonds) > BondLimit || len(l.Places) > 100000 || len(l.Haunts) > BondLimit || len(l.Stories) > StoryLimit || len(l.Events) > EventLimit || len(l.BloomThrough) > 100000 || len(l.EventThrough) > 100000 {
		return false
	}
	for k, b := range l.Bonds {
		if b == nil || b.missingRequired || w.compareOrdinal(b.A, b.B) >= 0 || k != pairKey(b.A, b.B, w.RulesV2) || !lifeFish(w, b.A) || !lifeFish(w, b.B) || !time(b.At) || !time(b.LastNear) || b.LastNear > b.At || !validRange(b.Seconds, 0, 3600) || !validRange(b.Run, 0, 120) {
			return false
		}
	}
	for k, p := range l.Places {
		if p == nil || !lifeFish(w, k) || !lifeScene(w, p.Scene) || !time(p.At) || !validRange(p.Seconds, 0, 3600) {
			return false
		}
	}
	for k, h := range l.Haunts {
		if h == nil || h.missingRequired || !lifeFish(w, k) || !lifeScene(w, h.Scene) || !time(h.At) || !validRange(h.X, 0, math.Nextafter(1000, 0)) || !validRange(h.Y, 0, 101) || h.Displaced != nil && (!time(*h.Displaced) || *h.Displaced > h.At) {
			return false
		}
	}
	for k, s := range l.Stories {
		if s == nil || k != s.ID || !lifeFish(w, s.Fish) || !time(s.At) || s.Other != "" && !lifeFish(w, s.Other) || s.Scene != "" && !lifeScene(w, s.Scene) {
			return false
		}
		if s.Parents != nil && (len(s.Parents) != 2 || !lifeFish(w, s.Parents[0]) || !lifeFish(w, s.Parents[1])) {
			return false
		}
		switch s.Kind {
		case "arrive", "meal", "grass", "friend", "reunion", "haunt", "birth", "depart", "depressed", "recovered":
		case "revisit", "rediscover":
			if s.Scene == "" || s.Visit == nil || !time(*s.Visit) || *s.Visit > s.At {
				return false
			}
		case "ambient":
			if s.EventSlot == nil {
				return false
			}
			e := EventSchedule(w.Roots, s.EventSeed, *s.EventSlot)
			if e == nil || e.ID != s.Event || s.At < e.Started || s.At >= e.Started+EventOpening {
				return false
			}
		case "captured", "cthulhuDepart", "atomicSurvivor", "shipMeal":
			if !ValidLegendStory(s, w.Roots) {
				return false
			}
		default:
			return false
		}
	}
	for _, m := range []struct {
		values map[string]int64
		period int64
	}{{l.BloomThrough, WeatherPeriod}, {l.EventThrough, EventPeriod}} {
		for seed, slot := range m.values {
			if _, ok := w.Roots[seed]; !ok || slot < 0 || slot > now/m.period {
				return false
			}
		}
	}
	for k, e := range l.Events {
		if e == nil || k != e.ID || !ValidEvent(e, w, now) {
			return false
		}
	}
	return true
}
func StoriesFor(l *LifeState, catalog map[string]*FishOriginInfo, actor string) []*Story {
	var r []*Story
	if l == nil {
		return r
	}
	matches := func(id string) bool { return catalog[id] != nil && catalog[id].Actor == actor }
	for _, s := range l.Stories {
		if matches(s.Fish) || matches(s.Other) || slices.ContainsFunc(s.Parents, matches) {
			r = append(r, s)
		}
	}
	slices.SortFunc(r, compareStories)
	return r
}
func compareStories(a, b *Story) int {
	if a.At > b.At {
		return -1
	}
	if a.At < b.At {
		return 1
	}
	return compareFeedingID(a.ID, b.ID)
}
func ReturnStory(stories []*Story, since int64) *Story {
	rank := map[string]int{"birth": 8, "depressed": 8, "recovered": 7, "captured": 7, "atomicSurvivor": 7, "shipMeal": 6, "cthulhuDepart": 6, "friend": 6, "reunion": 5, "rediscover": 5, "revisit": 4, "grass": 4, "haunt": 3, "ambient": 3, "meal": 2, "depart": 1, "arrive": 0}
	var best *Story
	for _, s := range stories {
		if s.At > since && (best == nil || rank[s.Kind] > rank[best.Kind] || rank[s.Kind] == rank[best.Kind] && compareStories(s, best) < 0) {
			best = s
		}
	}
	return best
}
func HasFriendSecret(s *Story) bool {
	return s.Kind == "reunion" && HashString("greeting:"+s.ID)%3 == 0
}
func StoryText(s *Story, name func(string) string) string {
	f := "「" + name(s.Fish) + "」"
	o := ""
	if s.Other != "" {
		o = "「" + name(s.Other) + "」"
	}
	switch s.Kind {
	case "ambient":
		if s.EventSlot != nil {
			if e := EventSchedule(map[string]int64{s.EventSeed: 0}, s.EventSeed, *s.EventSlot); e != nil {
				return f + EventNarration(e.Kind)
			}
		}
		return f
	case "reunion":
		r := f + "又遇见了熟鱼" + o
		if HasFriendSecret(s) {
			r += "，它们用自己的暗号打了招呼"
		}
		return r
	case "depart":
		if s.Cause != "" {
			reason := map[string]string{"depression": "未能及时吃到「乐」，因抑郁离世", "predator": "被食肉鱼捕食了", "magma": "碰到了炽热的岩浆"}[s.Cause]
			if reason == "" {
				reason = "的鱼生结束了"
			}
			return f + reason + "，记忆还在鱼谱里"
		}
	}
	return f + map[string]string{"arrive": "开始了自己的鱼生", "meal": "第一次吃到了鱼食", "grass": "第一次吃到了草", "friend": "和" + o + "成了熟鱼", "haunt": "有了常去的造景", "birth": "出生了，海里多了一位小邻居", "depart": "的鱼生结束了，记忆还在鱼谱里", "revisit": "来看看常去的地方，发现风景换了", "rediscover": "又认出了那处造景：原来你搬到这里了", "depressed": "因拥挤而抑郁了，每小时会消散一块鱼元，吃到「乐」字鱼食就能康复", "recovered": "吃到了「乐」，从抑郁中康复了", "captured": "被克苏鲁的触须缠住", "cthulhuDepart": "随克苏鲁沉回了深海", "atomicSurvivor": " · 哥斯拉原子吐息幸存者", "shipMeal": " · 吞下过幽灵船上生长的船蛆"}[s.Kind]
}

type FishLifeDescription struct {
	Habit   string  `json:"habit"`
	Friend  *string `json:"friend"`
	Company string  `json:"company"`
	Haunt   string  `json:"haunt"`
}

func FishLifeText(w *AmbientWorld, id string, now int64) FishLifeDescription {
	r := FishLifeDescription{Habit: PersonalityText(id), Company: "正慢慢认识这片海"}
	l := w.Life
	if l == nil {
		return r
	}
	keys := l.BondOrder
	if len(keys) != len(l.Bonds) {
		keys = make([]string, 0, len(l.Bonds))
		for k := range l.Bonds {
			keys = append(keys, k)
		}
		slices.SortFunc(keys, w.compareID)
	}
	count := 0
	near := ""
	for _, k := range keys {
		b := l.Bonds[k]
		other := b.A
		if id == b.A {
			other = b.B
		} else if id != b.B {
			continue
		}
		if b.Seconds >= Familiar && w.Fishes[other] != nil {
			count++
			if near == "" && now-b.LastNear <= 2500 {
				near = other
			}
		}
	}
	if count > 0 {
		r.Company = "已经认识 " + itoa(count) + " 条熟鱼"
		if near != "" {
			r.Company += "，熟鱼就在附近"
			if now%180000 < 45000 {
				r.Friend = &near
			}
		}
	}
	if p := l.Places[id]; p != nil && p.Seconds >= HauntSeconds && w.Scenes[p.Scene] != nil {
		r.Haunt = "常在那处造景附近停留"
	}
	return r
}

type FriendSignal struct {
	Fish  string  `json:"fish"`
	Ch    string  `json:"ch"`
	Alpha float64 `json:"alpha"`
}

func FriendSignals(w *AmbientWorld, now int64) []FriendSignal {
	r := []FriendSignal{}
	if w.Life == nil {
		return r
	}
	var stories []*Story
	for _, s := range w.Life.Stories {
		if now >= s.At && now-s.At < 6000 && HasFriendSecret(s) {
			stories = append(stories, s)
		}
	}
	slices.SortFunc(stories, compareStories)
	used := map[string]bool{}
	for _, s := range stories {
		b := w.Life.Bonds[pairKey(s.Fish, s.Other, w.RulesV2)]
		if b == nil || b.Seconds < Familiar || now-b.LastNear > 2500 || used[s.Fish] || used[s.Other] || w.Fishes[s.Fish] == nil || w.Fishes[s.Other] == nil {
			continue
		}
		used[s.Fish], used[s.Other] = true, true
		age := now - s.At
		beat := age / 1500
		id := s.Fish
		if beat%2 != 0 {
			id = s.Other
		}
		r = append(r, FriendSignal{id, [...]string{"好", "久", "不", "见"}[beat], min(1, float64(1500-age%1500)/350)})
	}
	return r
}

type AncestralMemory struct {
	Cell        string `json:"cell"`
	Ch          string `json:"ch"`
	Ancestor    string `json:"ancestor"`
	Generations int    `json:"generations"`
}

func AncestralGlyph(w *AmbientWorld, id string) *AncestralMemory {
	birth := func(id string) *BreedingRecord {
		if !strings.HasPrefix(id, "born:") {
			return nil
		}
		r := w.Breeding[id[5:]]
		if r != nil && r.Status == "born" && r.Baby != nil && r.Baby.ID == id {
			return r
		}
		return nil
	}
	b := birth(id)
	if b == nil {
		return nil
	}
	var best *AncestralMemory
	for _, c := range b.Baby.Cells {
		var cell *CharCell
		for _, x := range w.Cells {
			if x.ID == c.ID {
				cell = x
				break
			}
		}
		if cell == nil || w.Fishes[id] != nil && (cell.Kind != "fish" || cell.Entity != id || cell.Ch != c.After) {
			continue
		}
		i := len(cell.Path) - 1
		for i >= 0 && (cell.Path[i].Reason != "birth" || cell.Path[i].Target != id) {
			i--
		}
		if w.Fishes[id] != nil && i != len(cell.Path)-1 {
			continue
		}
		current := id
		transfers := 0
		seen := map[string]bool{}
		for i >= 0 {
			r := birth(current)
			if r == nil || seen[current] {
				break
			}
			seen[current] = true
			j := slices.IndexFunc(r.Baby.Cells, func(x BornCell) bool { return x.ID == c.ID })
			if j < 0 {
				break
			}
			x, e := r.Baby.Cells[j], cell.Path[i]
			i--
			if x.Before != c.After || x.After != c.After || !slices.Contains(r.Baby.Parents, x.Parent) || e.Reason != "birth" || e.Birth != r.ID || e.Target != current || e.From != x.Parent || e.Before != c.After || e.After != c.After {
				break
			}
			transfers++
			current = x.Parent
		}
		if transfers >= 3 && (best == nil || transfers+1 > best.Generations || transfers+1 == best.Generations && w.compareID(c.ID, best.Cell) < 0) {
			best = &AncestralMemory{c.ID, c.After, current, transfers + 1}
		}
	}
	return best
}

type LifePoint struct {
	ID                          string
	X, Y, HalfWidth, HalfHeight float64
	order                       int
	rank                        int
	nearObstacle                bool
	breeding                    bool
	x2, y2, binX, binY          int
	neighborTick                uint64
	neighbors                   []*LifePoint
}
type LifeMotion struct {
	DX, DY int
	Leader string
}
type lifeMemory struct {
	near, exists bool
	spot         *LifePoint
}
type LifeContext struct {
	Points                        map[string]*LifePoint
	Ordered                       []*LifePoint
	insertion                     []*LifePoint
	Scenes                        map[string]*LifePoint
	Memories                      map[string]lifeMemory
	Weather                       Weather
	Event                         *RandomEvent
	EventPlan                     *EventPlan
	bins                          [22][200][]*LifePoint
	blocked                       map[FracKey]sceneryCell
	nearWalls                     [11][100]bool
	breeding                      map[string]bool
	bondRefs                      map[uint64]bondRef
	bondLife                      *LifeState
	bondFree                      []*Bond
	activeBonds                   map[string]*Bond
	bondHead                      []string
	partnerScratch                []*LifePoint
	bondDrop                      []string
	bondTableAt                   int64
	orderedPairs, ordinalIDs      bool
	maxRadius                     float64
	neighborTick                  uint64
	schoolFull                    bool
	halfGrid                      bool
	schoolOwners, schoolPositions []int
	schoolSources                 [][]int
	schoolDecided                 []bool
	schoolReady                   bool
	schoolBudget                  int
	schoolAvailable               [22][200]uint16
	neighborScratch               []int
	w                             *AmbientWorld
	now                           int64
}
type bondRef struct {
	key string
	row *Bond
}

func distanceXY(ax, ay, bx, by float64) float64 {
	return max(math.Abs(DeltaX(ax, bx)), math.Abs(ay-by))
}
func pointDistance(a, b *LifePoint) float64 { return distanceXY(a.X, a.Y, b.X, b.Y) }
func pointGap(a, b *LifePoint) float64 {
	return max(math.Abs(DeltaX(b.X, a.X))-a.HalfWidth-b.HalfWidth, math.Abs(a.Y-b.Y)-a.HalfHeight-b.HalfHeight)
}
func NewLifeContext(w *AmbientWorld, now int64) *LifeContext {
	return makeLifeContext(w, now, feedingGroups(w.Cells), w.scenery(true))
}
func makeLifeContext(w *AmbientWorld, now int64, groups map[string][]*CharCell, scenery map[FracKey]sceneryCell) *LifeContext {
	c := &LifeContext{Points: map[string]*LifePoint{}, Scenes: map[string]*LifePoint{}, Memories: map[string]lifeMemory{}, Weather: WeatherAt(w, now), blocked: scenery, w: w, now: now}
	c.Event, c.EventPlan = ActiveEvent(w, now)
	c.prepareWalls(scenery)
	c.prepareBreeding(w)
	for _, cell := range w.Cells {
		if cell.Kind != "fish" || c.Points[cell.Entity] != nil {
			continue
		}
		f := w.Fishes[cell.Entity]
		if f == nil {
			continue
		}
		b := feedingBounds(groups[f.ID])
		p := &LifePoint{ID: f.ID, X: WrapXFloat(f.X + f.Facing*(b.minX+b.maxX)/2), Y: f.Y + (b.minY+b.maxY)/2, HalfWidth: (b.maxX - b.minX) / 2, HalfHeight: (b.maxY - b.minY) / 2, order: len(c.insertion)}
		p.nearObstacle = c.nearObstacle(p)
		p.breeding = c.breeding[f.ID]
		p.x2, p.y2, p.binX, p.binY = int(2*p.X), int(2*p.Y), int(p.X)/5, int(math.Floor(p.Y/5))
		c.Points[f.ID] = p
		c.insertion = append(c.insertion, p)
		c.maxRadius = max(c.maxRadius, p.HalfWidth, p.HalfHeight)
		row := int(math.Floor(p.Y / 5))
		if row >= 0 && row < len(c.bins) {
			col := int(p.X) / 5
			c.bins[row][col] = append(c.bins[row][col], p)
		}
	}
	c.Ordered = append([]*LifePoint(nil), c.insertion...)
	slices.SortStableFunc(c.Ordered, func(a, b *LifePoint) int { return w.compareID(a.ID, b.ID) })
	c.setOrder()
	c.neighborTick = 1
	c.halfGrid = true
	for _, p := range c.Ordered {
		if !isIntFloat(2*p.X) || !isIntFloat(2*p.Y) {
			c.halfGrid = false
			break
		}
	}
	c.refreshScenery(w, scenery)
	return c
}
func (c *LifeContext) refreshScenery(w *AmbientWorld, scenery map[FracKey]sceneryCell) {
	clear(c.Scenes)
	clear(c.Memories)
	hasScenes := false
	for _, v := range scenery {
		if v.scene != nil && lifeScene(w, v.scene.ID) {
			hasScenes = true
			break
		}
	}
	if !hasScenes && (w.Life == nil || len(w.Life.Haunts) == 0) {
		return
	}
	// Points in the same ten-cell bucket retain character insertion order,
	// as in indexPoints. Geometry and haunt choices use wrapped distance.
	type sceneBin struct{ x, y int }
	bins := map[sceneBin][]*LifePoint{}
	if hasScenes {
		cells := w.Cells
		if w.workspaceValid() {
			cells = w.workspace.sceneCells
		}
		for _, cell := range cells {
			if cell.Kind != "scene" {
				continue
			}
			scene := w.Scenes[cell.Entity]
			if scene == nil || !lifeScene(w, scene.ID) {
				continue
			}
			x, y := WrapXFloat(scene.X+cell.X), scene.Y+cell.Y
			if scenery[fracKey(x, y)].cell != cell {
				continue
			}
			p := &LifePoint{ID: scene.ID, X: x, Y: y}
			k := sceneBin{int(math.Floor(x / 10)), int(math.Floor(y / 10))}
			bins[k] = append(bins[k], p)
		}
	}
	query := func(x, y, radius float64, visit func(*LifePoint)) {
		for bx := int(math.Floor((x - radius - 1e-12) / 10)); bx <= int(math.Floor((x+radius+1e-12)/10)); bx++ {
			for by := int(math.Floor((y - radius - 1e-12) / 10)); by <= int(math.Floor((y+radius+1e-12)/10)); by++ {
				for _, q := range bins[sceneBin{(bx + 100) % 100, by}] {
					visit(q)
				}
			}
		}
	}
	if hasScenes {
		for _, p := range c.insertion {
			if !p.nearObstacle {
				continue
			}
			best := 16.
			query(p.X, p.Y, 16, func(q *LifePoint) {
				d := pointDistance(p, q)
				if d <= best && (c.Scenes[p.ID] == nil || d < best || w.compareID(q.ID, c.Scenes[p.ID].ID) < 0) {
					c.Scenes[p.ID] = q
					best = d
				}
			})
		}
	}
	if w.Life != nil {
		for id, h := range w.Life.Haunts {
			p := c.Points[id]
			if p == nil {
				continue
			}
			m := lifeMemory{near: distanceXY(p.X, p.Y, h.X, h.Y) <= 7}
			if hasScenes && lifeScene(w, h.Scene) {
				query(h.X, h.Y, 7, func(q *LifePoint) {
					if q.ID == h.Scene && distanceXY(h.X, h.Y, q.X, q.Y) <= 7 {
						m.exists = true
					}
				})
				best := 7.
				query(p.X, p.Y, 7, func(q *LifePoint) {
					if q.ID != h.Scene {
						return
					}
					d := pointDistance(p, q)
					if d <= best && (m.spot == nil || d < best || q.X < m.spot.X || q.X == m.spot.X && q.Y < m.spot.Y) {
						m.spot = q
						best = d
					}
				})
			}
			c.Memories[id] = m
		}
	}
}
func (c *LifeContext) setOrder() {
	c.orderedPairs, c.ordinalIDs = true, true
	if len(c.Ordered) == 0 {
		return
	}
	first, last := c.Ordered[0].ID, c.Ordered[len(c.Ordered)-1].ID
	for i, p := range c.Ordered {
		p.rank = i
		for j := 0; j < len(p.ID); j++ {
			b := p.ID[j]
			if !(b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b == ':' || b == '-') {
				c.orderedPairs = false
				break
			}
		}
		if i > 0 {
			prev := c.Ordered[i-1].ID
			if prev >= p.ID {
				c.ordinalIDs = false
			}
			if c.orderedPairs && c.w.compareID(prev+"|"+last, p.ID+"|"+first) >= 0 {
				c.orderedPairs = false
			}
		}
	}
}
func (c *LifeContext) prepareWalls(scenery map[FracKey]sceneryCell) {
	clear(c.nearWalls[:])
	for p := range scenery {
		col, row := int(math.Floor(p.X/10)), int(math.Floor(p.Y/10))
		for y := max(0, row-2); y <= min(10, row+2); y++ {
			for x := col - 2; x <= col+2; x++ {
				c.nearWalls[y][(x+100)%100] = true
			}
		}
	}
}
func (c *LifeContext) prepareBreeding(w *AmbientWorld) {
	if c.breeding == nil {
		c.breeding = map[string]bool{}
	}
	clear(c.breeding)
	for _, r := range w.Breeding {
		if r.Status == "active" {
			c.breeding[r.Male], c.breeding[r.Female] = true, true
		}
	}
}
func (c *LifeContext) scan(p *LifePoint, r float64, visit func(*LifePoint)) {
	if p == nil {
		return
	}
	lo, hi := max(0, int(math.Floor((p.Y-r-1e-12)/5))), min(len(c.bins)-1, int(math.Floor((p.Y+r+1e-12)/5)))
	for x := int(math.Floor((p.X - r - 1e-12) / 5)); x <= int(math.Floor((p.X+r+1e-12)/5)); x++ {
		col := (x + 200) % 200
		for y := lo; y <= hi; y++ {
			for _, q := range c.bins[y][col] {
				if p != q {
					visit(q)
				}
			}
		}
	}
}
func (c *LifeContext) distance(p, q *LifePoint) float64 {
	if !c.halfGrid {
		return pointDistance(p, q)
	}
	return float64(c.distance2(p, q)) / 2
}
func (c *LifeContext) distance2(p, q *LifePoint) int {
	dx := abs(p.x2 - q.x2)
	return max(min(dx, 2*WorldWidth-dx), abs(p.y2-q.y2))
}
func (c *LifeContext) nearObstacle(p *LifePoint) bool {
	row, col := int(math.Floor(p.Y/10)), int(math.Floor(p.X/10))
	return row < 0 || row >= 11 || col < 0 || col >= 100 || c.nearWalls[row][col]
}
func (c *LifeContext) visible(p, q *LifePoint) bool {
	if p == nil || q == nil || c.distance(p, q) > 12 {
		return false
	}
	if len(c.blocked) == 0 || !p.nearObstacle {
		return true
	}
	return c.clearLine(p, q)
}
func (c *LifeContext) visiblePair(p, q *LifePoint) bool {
	if p == nil || q == nil {
		return false
	}
	if !c.halfGrid {
		return c.visible(p, q) || c.visible(q, p)
	}
	if c.distance(p, q) > 12 {
		return false
	}
	return !p.nearObstacle || !q.nearObstacle || c.clearLine(p, q) || c.clearLine(q, p)
}
func (c *LifeContext) clearLine(p, q *LifePoint) bool {
	dx, dy := DeltaX(q.X, p.X), q.Y-p.Y
	steps := math.Ceil(max(math.Abs(dx), math.Abs(dy)))
	for i := 1.0; i < steps; i++ {
		if _, ok := c.blocked[fracKey(math.Floor(p.X+dx*i/steps+.5), math.Floor(p.Y+dy*i/steps+.5))]; ok {
			return false
		}
	}
	return true
}
func (c *LifeContext) neighbors(p *LifePoint) []*LifePoint {
	if p == nil {
		return nil
	}
	if p.neighborTick == c.neighborTick {
		return p.neighbors
	}
	n := p.neighbors[:0]
	if c.halfGrid {
		keys := c.neighborScratch[:0]
		stride := len(c.Ordered) + 1
		c.scan(p, 12, func(q *LifePoint) {
			d := c.distance2(p, q)
			if d <= 24 && (!p.nearObstacle || c.clearLine(p, q)) {
				keys = append(keys, d*stride+q.rank)
			}
		})
		slices.Sort(keys)
		for _, k := range keys {
			n = append(n, c.Ordered[k%stride])
		}
		c.neighborScratch = keys
		p.neighborTick, p.neighbors = c.neighborTick, n
		return n
	}
	c.scan(p, 12, func(q *LifePoint) {
		if c.visible(p, q) {
			n = append(n, q)
		}
	})
	slices.SortStableFunc(n, func(a, b *LifePoint) int {
		da, db := c.distance(p, a), c.distance(p, b)
		if da < db {
			return -1
		}
		if da > db {
			return 1
		}
		return a.rank - b.rank
	})
	p.neighborTick, p.neighbors = c.neighborTick, n
	return n
}
func (c *LifeContext) crowded(p *LifePoint) *LifePoint {
	if p == nil {
		return nil
	}
	var best *LifePoint
	gap := 2.0
	c.scan(p, min(12, 2+c.maxRadius+max(p.HalfWidth, p.HalfHeight)), func(q *LifePoint) {
		d := pointGap(p, q)
		if d <= gap && c.visible(p, q) && (best == nil || d < gap || c.w.compareID(q.ID, best.ID) < 0) {
			best = q
			gap = d
		}
	})
	return best
}
func (c *LifeContext) fullSchool() {
	c.schoolFull = true
	clear(c.schoolOwners)
	clear(c.schoolAvailable[:])
	for _, p := range c.Ordered {
		if !p.breeding && p.binY >= 0 && p.binY < len(c.bins) {
			c.schoolAvailable[p.binY][p.binX]++
		}
	}
	for _, p := range c.Ordered {
		if c.schoolOwners[p.rank] != 0 || p.breeding {
			continue
		}
		if c.halfGrid {
			c.schoolHalfGrid(p)
			continue
		}
		var companions [4]*LifePoint
		var distances [4]float64
		n := 0
		bx, by := p.binX, p.binY
		for ring := 0; ring <= 3; ring++ {
			if n == 4 && distances[3] < float64(max(0, ring-1)*5) {
				break
			}
			for y := max(0, by-ring); y <= min(len(c.bins)-1, by+ring); y++ {
				for x := bx - ring; x <= bx+ring; x++ {
					if ring > 0 && abs(x-bx) < ring && abs(y-by) < ring {
						continue
					}
					col := (x + 200) % 200
					if c.schoolAvailable[y][col] == 0 {
						continue
					}
					for _, q := range c.bins[y][col] {
						if q == p || c.schoolOwners[q.rank] != 0 || q.breeding {
							continue
						}
						d := c.distance(p, q)
						if d > 12 || n == 4 && (d > distances[3] || d == distances[3] && q.rank >= companions[3].rank) || p.nearObstacle && !c.clearLine(p, q) {
							continue
						}
						i := min(n, 3)
						for i > 0 && (d < distances[i-1] || d == distances[i-1] && q.rank < companions[i-1].rank) {
							companions[i], distances[i] = companions[i-1], distances[i-1]
							i--
						}
						companions[i], distances[i] = q, d
						n = min(4, n+1)
					}
				}
			}
		}
		if n >= 2 {
			c.schoolOwners[p.rank] = p.rank + 1
			if p.binY >= 0 && p.binY < len(c.bins) {
				c.schoolAvailable[p.binY][p.binX]--
			}
			for _, q := range companions[:n] {
				c.schoolOwners[q.rank] = p.rank + 1
				c.schoolAvailable[q.binY][q.binX]--
			}
		}
	}
}
func (c *LifeContext) schoolHalfGrid(p *LifePoint) {
	stride := len(c.Ordered) + 1
	var best [4]int
	n := 0
	bx, by := p.binX, p.binY
	px, py := p.x2, p.y2
	for ring := 0; ring <= 3; ring++ {
		if n == 4 && best[3]/stride < max(0, ring-1)*10 {
			break
		}
		for y := max(0, by-ring); y <= min(len(c.bins)-1, by+ring); y++ {
			for x := bx - ring; x <= bx+ring; x++ {
				if ring > 0 && abs(x-bx) < ring && abs(y-by) < ring {
					continue
				}
				col := (x + 200) % 200
				if c.schoolAvailable[y][col] == 0 {
					continue
				}
				for _, q := range c.bins[y][col] {
					if q == p || c.schoolOwners[q.rank] != 0 || q.breeding {
						continue
					}
					dx := abs(px - q.x2)
					d := max(min(dx, 2*WorldWidth-dx), abs(py-q.y2))
					if d > 24 {
						continue
					}
					rank := d*stride + q.rank
					if n == 4 && rank >= best[3] || p.nearObstacle && !c.clearLine(p, q) {
						continue
					}
					i := min(n, 3)
					for i > 0 && rank < best[i-1] {
						best[i] = best[i-1]
						i--
					}
					best[i] = rank
					n = min(4, n+1)
				}
			}
		}
	}
	if n >= 2 {
		c.schoolOwners[p.rank] = p.rank + 1
		if p.binY >= 0 && p.binY < len(c.bins) {
			c.schoolAvailable[p.binY][p.binX]--
		}
		for _, rank := range best[:n] {
			q := c.Ordered[rank%stride]
			c.schoolOwners[q.rank] = p.rank + 1
			c.schoolAvailable[q.binY][q.binX]--
		}
	}
}
func (c *LifeContext) leaderMotion(p *LifePoint) LifeMotion {
	r := HashString("school:" + p.ID + ":" + stamp(c.now/60000))
	return LifeMotion{int(r%2)*2 - 1, [...]int{0, 0, -1, 1}[r/2%4], p.ID}
}
func (c *LifeContext) schoolFor(id string) (LifeMotion, bool) {
	if c.now%60000 >= 18000 || c.breeding[id] || c.Points[id] == nil {
		return LifeMotion{}, false
	}
	if c.schoolFull {
		owner := c.schoolOwners[c.Points[id].rank]
		if owner == 0 {
			return LifeMotion{}, false
		}
		return c.leaderMotion(c.Ordered[owner-1]), true
	}
	n := len(c.Ordered)
	if !c.schoolReady {
		if len(c.schoolOwners) != n {
			c.schoolOwners = make([]int, n)
			c.schoolDecided = make([]bool, n)
			c.schoolPositions = make([]int, n)
			c.schoolSources = make([][]int, n)
		} else {
			clear(c.schoolOwners)
			clear(c.schoolDecided)
			clear(c.schoolPositions)
			for i := range c.schoolSources {
				c.schoolSources[i] = c.schoolSources[i][:0]
			}
		}
		c.schoolBudget = min(64, n)
		c.schoolReady = true
	}
	var resolve func(int)
	assignedBefore := func(p *LifePoint, stop int) bool {
		i := p.rank
		if owner := c.schoolOwners[i]; owner != 0 {
			return owner <= stop
		}
		leaders := c.schoolSources[i]
		if len(leaders) == 0 {
			leaders = append(leaders, i)
			c.scan(p, 12, func(q *LifePoint) {
				if c.visible(q, p) {
					leaders = append(leaders, q.rank)
				}
			})
			slices.Sort(leaders)
			c.schoolSources[i] = leaders
		}
		cursor := c.schoolPositions[i]
		for !c.schoolFull && cursor < len(leaders) && leaders[cursor] < stop {
			resolve(leaders[cursor])
			cursor++
			if c.schoolOwners[i] != 0 {
				return true
			}
		}
		c.schoolPositions[i] = max(c.schoolPositions[i], cursor)
		return false
	}
	resolve = func(i int) {
		if c.schoolFull || c.schoolDecided[i] {
			return
		}
		if c.schoolBudget == 0 {
			c.fullSchool()
			return
		}
		c.schoolBudget--
		p := c.Ordered[i]
		if !p.breeding && !assignedBefore(p, i) {
			var members [4]int
			count := 0
			for _, q := range c.neighbors(p) {
				if c.schoolFull {
					return
				}
				if q.breeding || assignedBefore(q, i) {
					continue
				}
				members[count] = q.rank
				count++
				if count == 4 {
					break
				}
			}
			if count >= 2 {
				c.schoolOwners[i] = i + 1
				for _, slot := range members[:count] {
					c.schoolOwners[slot] = i + 1
				}
			}
		}
		c.schoolDecided[i] = true
	}
	p := c.Points[id]
	assigned := assignedBefore(p, n)
	if c.schoolFull {
		owner := c.schoolOwners[p.rank]
		if owner == 0 {
			return LifeMotion{}, false
		}
		return c.leaderMotion(c.Ordered[owner-1]), true
	}
	if assigned {
		return c.leaderMotion(c.Ordered[c.schoolOwners[p.rank]-1]), true
	}
	return LifeMotion{}, false
}
func UpdateLife(w *AmbientWorld, now int64, c *LifeContext) {
	l := lifeState(w, now)
	elapsed := now - l.At
	if elapsed >= 0 && elapsed < 1000 {
		return
	}
	dt := 0.0
	if elapsed > 0 && elapsed <= 2500 {
		dt = min(1, float64(elapsed)/1000)
	}
	type encounter struct {
		a, b, kind     string
		first, partner int
		distance       float64
	}
	var encounters []encounter
	observe := func(a, b string, old *Bond) *Bond {
		n := old
		if n == nil {
			if len(c.bondFree) > 0 {
				idx := len(c.bondFree) - 1
				n = c.bondFree[idx]
				c.bondFree = c.bondFree[:idx]
				*n = Bond{A: a, B: b}
			} else {
				n = &Bond{A: a, B: b}
			}
		}
		prior, last, run := n.Seconds, n.LastNear, n.Run
		n.Seconds = min(3600, prior+dt)
		if old != nil && prior < Familiar && n.Seconds >= Familiar {
			encounters = append(encounters, encounter{a: a, b: b, kind: "friend"})
		}
		if old != nil && dt > 0 && prior >= Familiar && now-last >= ReunionMS {
			encounters = append(encounters, encounter{a: a, b: b, kind: "reunion"})
		}
		n.Run = 0
		if old != nil && now-last <= 2500 {
			n.Run = min(120, run+dt)
		}
		n.At, n.LastNear = now, now
		return n
	}
	ordered := c.orderedPairs
	// The ordinary online clock is monotonic. Active rows can be marked by
	// their new timestamp, avoiding a rebuilt dictionary of all 4096 bonds.
	// A rollback can retain inactive rows newer than l.At, even if the
	// context's reference table has already been rebuilt for l.At.
	fast := ordered && elapsed > 0
	if c.bondLife != l || c.bondTableAt != l.At {
		clear(c.bondRefs)
		c.bondLife = l
	}
	if fast {
		for _, b := range l.Bonds {
			if b.At > l.At {
				fast = false
				break
			}
		}
	}
	var active map[string]*Bond
	if !fast {
		active = c.activeBonds
		if active == nil {
			active = make(map[string]*Bond, BondLimit)
			c.activeBonds = active
		}
		clear(active)
	}
	head := c.bondHead[:0]
	drop := c.bondDrop[:0]
	if ordered {
		candidates := c.partnerScratch[:0]
		if c.bondRefs == nil {
			c.bondRefs = make(map[uint64]bondRef, BondLimit*2)
		}
		for _, p := range c.Ordered {
			candidates = candidates[:0]
			c.scan(p, 12, func(q *LifePoint) {
				if (c.ordinalIDs && p.rank < q.rank || !c.ordinalIDs && p.ID < q.ID) && c.visiblePair(p, q) {
					candidates = append(candidates, q)
				}
			})
			slices.SortFunc(candidates, func(a, b *LifePoint) int { return a.rank - b.rank })
			for _, q := range candidates {
				slot := uint64(p.order)<<32 | uint64(q.order)
				ref := c.bondRefs[slot]
				k := ref.key
				old := ref.row
				if k == "" {
					k = p.ID + "|" + q.ID
				}
				if old == nil || !fast {
					old = l.Bonds[k]
				}
				row := observe(p.ID, q.ID, old)
				if fast {
					if old == nil {
						l.Bonds[k] = row
					}
					if ref.row != row {
						c.bondRefs[slot] = bondRef{k, row}
					}
				} else {
					active[k] = row
				}
				head = append(head, k)
				if len(head) == BondLimit {
					break
				}
			}
			if len(head) == BondLimit {
				break
			}
		}
		c.partnerScratch = candidates
		if !fast || len(head) != len(l.Bonds) {
			for k, b := range l.Bonds {
				if fast && b.At == now || !fast && active[k] != nil {
					continue
				}
				if c.visiblePair(c.Points[b.A], c.Points[b.B]) {
					row := observe(b.A, b.B, b)
					if !fast {
						active[k] = row
					}
				}
				if fast && len(head) == BondLimit {
					drop = append(drop, k)
				}
			}
		}
		for i := range encounters {
			e := &encounters[i]
			p, q := c.Points[e.a], c.Points[e.b]
			if p.order > q.order {
				p, q = q, p
			}
			if !c.visible(p, q) {
				p, q = q, p
			}
			e.first, e.partner, e.distance = p.order, q.rank, c.distance(p, q)
		}
		slices.SortStableFunc(encounters, func(a, b encounter) int {
			if a.first != b.first {
				return a.first - b.first
			}
			if a.distance < b.distance {
				return -1
			}
			if a.distance > b.distance {
				return 1
			}
			return a.partner - b.partner
		})
	} else {
		newKeys := map[string]bool{}
		var newOrder []string
		cutoff := ""
		for _, p := range c.insertion {
			for _, q := range c.neighbors(p) {
				a, b := p.ID, q.ID
				if w.compareOrdinal(a, b) > 0 {
					a, b = b, a
				}
				k := a + "|" + b
				old := l.Bonds[k]
				if active[k] != nil || old == nil && cutoff != "" && w.compareID(k, cutoff) > 0 {
					continue
				}
				active[k] = observe(a, b, old)
				if old != nil {
					continue
				}
				newKeys[k] = true
				newOrder = append(newOrder, k)
				if len(newKeys) == 2*BondLimit {
					slices.SortStableFunc(newOrder, w.compareID)
					for _, key := range newOrder[BondLimit:] {
						delete(active, key)
						delete(newKeys, key)
					}
					newOrder = newOrder[:BondLimit]
					cutoff = newOrder[BondLimit-1]
				}
			}
		}
	}
	for _, e := range encounters {
		RecordStory(w, e.kind, e.a, now, Story{Other: e.b})
	}
	if len(c.Scenes) > 0 {
		for _, p := range c.insertion {
			id := p.ID
			spot := c.Scenes[id]
			if spot == nil || pointDistance(p, spot) > 7 {
				continue
			}
			old := l.Places[id]
			prior := 0.0
			if old != nil && old.Scene == spot.ID {
				prior = old.Seconds
			}
			seconds := min(3600, prior+dt)
			l.Places[id] = &Place{spot.ID, seconds, now}
			if prior < HauntSeconds && seconds >= HauntSeconds {
				RecordStory(w, "haunt", id, now, Story{Scene: spot.ID})
			}
			if seconds >= HauntSeconds && l.Haunts[id] == nil {
				l.Haunts[id] = &Haunt{Scene: spot.ID, X: spot.X, Y: spot.Y, At: now}
			}
		}
	}
	if dt > 0 && len(c.Memories) > 0 {
		for _, p := range c.insertion {
			id := p.ID
			m, ok := c.Memories[id]
			if !ok {
				continue
			}
			h := l.Haunts[id]
			if !m.exists && h.Displaced == nil {
				h.Displaced = &now
				h.Away = !m.near
				h.Visited, h.Found = false, false
			}
			if h.Displaced == nil {
				continue
			}
			if !m.near {
				h.Away = true
			}
			if h.Away && m.near && !m.exists && !h.Visited {
				RecordStory(w, "revisit", id, now, Story{Scene: h.Scene, Visit: h.Displaced})
				h.Visited = true
			}
			if m.spot != nil && !h.Found {
				RecordStory(w, "rediscover", id, now, Story{Scene: h.Scene, Visit: h.Displaced})
				h.Found = true
			}
			if m.exists {
				h.Displaced = nil
				h.Away, h.Visited, h.Found = false, false, false
			}
			h.At = now
			w.Dirty = true
		}
	}
	UpdateRandomEvents(w, now, c, dt > 0, func(k string) *Bond {
		if b := active[k]; b != nil {
			return b
		}
		return l.Bonds[k]
	})
	if fast && len(head) == BondLimit {
		for _, k := range drop {
			b := l.Bonds[k]
			if p, q := c.Points[b.A], c.Points[b.B]; p != nil && q != nil {
				slot := uint64(p.order)<<32 | uint64(q.order)
				c.bondRefs[slot] = bondRef{key: k}
			}
			delete(l.Bonds, k)
			if len(c.bondFree) < BondLimit {
				c.bondFree = append(c.bondFree, b)
			}
		}
		if len(c.bondRefs) > 2*BondLimit {
			for key, ref := range c.bondRefs {
				if ref.row == nil {
					delete(c.bondRefs, key)
				}
			}
		}
		c.bondDrop = drop
		c.bondHead = l.BondOrder[:0]
		l.BondOrder = head
	} else if ordered && len(head) == BondLimit {
		// A restored future row can outrank this observation. Preserve it
		// until the ordinary timestamp/key trim decides the retained table.
		for k, b := range active {
			l.Bonds[k] = b
		}
		l.BondOrder = rankLife(l.Bonds, BondLimit, func(b *Bond) int64 { return b.At }, w.RulesV2)
		clear(c.bondRefs)
	} else {
		for k, b := range active {
			l.Bonds[k] = b
		}
		l.BondOrder = rankLife(l.Bonds, BondLimit, func(b *Bond) int64 { return b.At }, w.RulesV2)
		clear(c.bondRefs)
	}
	c.bondTableAt = now
	l.At = now
	for id, p := range l.Places {
		if w.Fishes[id] == nil || w.Scenes[p.Scene] == nil {
			delete(l.Places, id)
		}
	}
	for id := range l.Haunts {
		if w.Fishes[id] == nil {
			delete(l.Haunts, id)
		}
	}
	if len(l.Haunts) > BondLimit {
		rankLife(l.Haunts, BondLimit, func(h *Haunt) int64 { return h.At }, w.RulesV2)
	}
}
func IdleMotion(w *AmbientWorld, f *FishState, now int64, c *LifeContext) (dx, dy int) {
	return idleMotionAt(w, f, now, c, &LifePoint{X: f.X, Y: f.Y})
}
func idleMotionAt(w *AmbientWorld, f *FishState, now int64, c *LifeContext, center *LifePoint) (dx, dy int) {
	phase := floorDiv(now-f.Created, WanderPeriod)
	dx, dy = WanderDirection(HashStringSeed(":", HashString(f.ID)), now-f.Created)
	if now-f.LastFed >= DayMS {
		return
	}
	l := lifeState(w, now)
	breeding := c.breeding[f.ID]
	p := c.Points[f.ID]
	body := p
	if p == nil {
		p = center
	}
	if !breeding {
		if x, y, ok := EventMotion(f.ID, now, c); ok {
			return x, y
		}
		if q := c.crowded(body); q != nil {
			return feedingSign(DeltaX(p.X, q.X)), feedingSign(p.Y - q.Y)
		}
	}
	if body != nil {
		if m, ok := c.schoolFor(f.ID); ok {
			return m.DX, m.DY
		}
	}
	if now%180000 < 45000 {
		for _, q := range c.neighbors(body) {
			key := pairKey(f.ID, q.ID, w.RulesV2)
			if b := l.Bonds[key]; b != nil && b.Seconds >= Familiar {
				r := HashString("companion:" + key + ":" + stamp(floorDiv(now, 12000)))
				return int(r%2)*2 - 1, [...]int{0, 0, -1, 1}[r/2%4]
			}
		}
	}
	trait := Personality(f.ID)
	spot := c.Scenes[f.ID]
	switch trait {
	case "quiet":
		if phase%3 == 0 {
			dx, dy = 0, 0
		} else if n := c.neighbors(body); len(n) > 0 {
			dx, dy = -feedingSign(DeltaX(n[0].X, p.X)), -feedingSign(n[0].Y-p.Y)
		}
	case "social":
		if phase%3 != 0 {
			if n := c.neighbors(body); len(n) > 0 && pointGap(p, n[0]) > 4 {
				dx, dy = feedingSign(DeltaX(n[0].X, p.X)), feedingSign(n[0].Y-p.Y)
			}
		}
	case "deep":
		if phase%3 != 0 {
			dy = feedingSign(floorAt(&w.Depths, p.X) - 10 - p.Y)
		}
	case "curious":
		if spot != nil && phase%3 != 0 {
			if pointDistance(p, spot) <= 5 && phase >= 0 {
				dx, dy = [...]int{1, 0, -1, 0}[phase%4], [...]int{0, 1, 0, -1}[phase%4]
			} else {
				dx, dy = feedingSign(DeltaX(spot.X, p.X)), feedingSign(spot.Y-p.Y)
			}
		}
	}
	if place := l.Places[f.ID]; place != nil && place.Seconds >= HauntSeconds && spot != nil && spot.ID == place.Scene {
		if phase%4 == 1 && pointDistance(p, spot) > 5 {
			dx, dy = feedingSign(DeltaX(spot.X, p.X)), feedingSign(spot.Y-p.Y)
		}
		if phase%4 == 0 && pointDistance(p, spot) <= 6 {
			dx, dy = 0, 0
		}
	}
	if h := l.Haunts[f.ID]; h != nil && h.Displaced != nil && !h.Visited && phase%8 < 2 {
		dx, dy = feedingSign(DeltaX(h.X, p.X)), feedingSign(h.Y-p.Y)
	}
	if phase%3 == 0 {
		if c.Weather.Type == "current" {
			dx = c.Weather.Direction
		}
		if c.Weather.Type == "light" {
			dy = feedingSign(LightDepth(c.Weather) - p.Y)
		}
	}
	return
}
