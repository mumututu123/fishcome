package sim

import (
	"encoding/json"
	"math"
	"slices"
)

const (
	EventPeriod  = 360000
	EventOpening = 2000
	EventLimit   = 32
)

type RandomEvent struct {
	ID      string   `json:"id"`
	Seed    string   `json:"seed"`
	Slot    int64    `json:"slot"`
	Kind    string   `json:"kind"`
	At      int64    `json:"at"`
	X       float64  `json:"x"`
	Y       float64  `json:"y"`
	Fishes  []string `json:"fishes"`
	Plants  []string `json:"plants"`
	invalid bool
}
type randomEventJSON RandomEvent

func (e *RandomEvent) UnmarshalJSON(data []byte) error {
	var row randomEventJSON
	if err := json.Unmarshal(data, &row); err != nil {
		return err
	}
	*e = RandomEvent(row)
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(data, &keys); err != nil {
		return err
	}
	if len(keys) != 9 {
		e.invalid = true
		return nil
	}
	for _, k := range []string{"id", "seed", "slot", "kind", "at", "x", "y", "fishes", "plants"} {
		v, ok := keys[k]
		if !ok || string(v) == "null" {
			e.invalid = true
			break
		}
	}
	return nil
}

type EventPlan struct {
	ID, Seed      string
	Slot, Started int64
	Kind          string
	Duration      int64
	Rare          bool
	Direction     int
}

var eventKinds = [...]string{"whale", "hiccup", "bottle", "meeting", "blossom", "meteor", "radio", "parade"}
var eventDurations = [...]int64{32000, 22000, 60000, 18000, 32000, 16000, 30000, 18000}

func EventSchedule(roots map[string]int64, seed string, slot int64) *EventPlan {
	started, id := slot*EventPeriod, "ambient:"+seed+":"+stamp(slot)
	root, ok := roots[seed]
	if !ok || slot < 0 || started < root || HashString("occasion:"+id)%100 >= 45 {
		return nil
	}
	i := (HashString("kind:"+id) >> 8) % 8
	return &EventPlan{id, seed, slot, started, eventKinds[i], eventDurations[i], (HashString("rare:"+id)>>16)%16 == 0, int((HashString("direction:"+id)>>24)%2)*2 - 1}
}
func ActiveEvent(w *AmbientWorld, now int64) (*RandomEvent, *EventPlan) {
	if w.Life == nil {
		return nil, nil
	}
	seed := seedOf(w)
	slot := floorDiv(now, EventPeriod)
	e := w.Life.Events["ambient:"+seed+":"+stamp(slot)]
	if e == nil || now < e.At {
		return nil, nil
	}
	s := EventSchedule(w.Roots, seed, slot)
	if s == nil || now >= s.Started+s.Duration {
		return nil, nil
	}
	return e, s
}
func EventPosition(e *RandomEvent, s *EventPlan, now int64) (x, y float64) {
	sec := max(0, float64(now-s.Started)/1000)
	x, y = e.X, e.Y
	switch s.Kind {
	case "bottle":
		x += sec * .35 * float64(s.Direction)
		y += math.Sin(sec/3) * .3
	case "whale":
		x += (sec - 16) * float64(s.Direction)
	case "meteor":
		x += sec * 1.8 * float64(s.Direction)
		y += sec * 4.7
	}
	return WrapXFloat(x), y
}
func EventTitle(kind string) string {
	return map[string]string{"whale": "深海巨影", "hiccup": "海洋打了个嗝", "bottle": "漂流瓶路过", "meeting": "鱼群临时开会", "blossom": "海底开花", "meteor": "流星掉进海里", "radio": "海洋电台", "parade": "倒着游的游行"}[kind]
}
func EventNarration(kind string) string {
	return map[string]string{"whale": "看见深处一道巨大的影子，安静地游了过去", "hiccup": "听见海打了个嗝：今天的海，好像吃得很饱", "bottle": "看见一封信随着水流，去往下一片水域", "meeting": "参加了一次临时会议，讨论了一会儿，似乎没有结论", "blossom": "看见海草开了花，像亮起一盏小灯", "meteor": "看见一颗星星，游得比自己还快", "radio": "听见海底电台断断续续地向发呆的鱼问好", "parade": "和熟鱼一起转了个头：刚才的方向不算"}[kind]
}
func EventLetter(s *EventPlan) (string, string) {
	if s.Rare {
		return "？", "全文完"
	}
	letters := [...]string{"如果你看到这封信，说明我已经漂得很远了。", "海很大，不过今天能遇见你，已经很够了。", "我本来想写一个长故事，后来决定先游一会儿。", "如果找不到方向，先吐一个泡泡。它知道哪里是上面。", "这里没有急事。可以把这句话再读一遍。", "有一条鱼让我转告你：今天的水温刚刚好。"}
	return letters[HashString("letter:"+s.ID)%6], "某条不愿透露名字的鱼"
}
func RadioTranscript(s *EventPlan, now int64) []string {
	forecasts := [...]string{"今日适合缓慢前进。", "今日宜发呆，局部有咕噜。", "前方水域平静，祝你游得自在。"}
	last := "本次播音到这里，咕噜。"
	if s.Rare {
		last = "主播去吃草了。"
	}
	return []string{"沙……沙……这里是海底。", forecasts[HashString("forecast:"+s.ID)%3], "向正在发呆的鱼问好。", last}[:max(0, min(4, floorDiv(now-s.Started, 7000)+1))]
}
func ValidEvent(e *RandomEvent, w *AmbientWorld, now int64) bool {
	if e == nil || e.invalid {
		return false
	}
	s := EventSchedule(w.Roots, e.Seed, e.Slot)
	if s == nil || e.ID != s.ID || e.Kind != s.Kind || e.At < s.Started || e.At >= s.Started+EventOpening || e.At > now || !(e.X >= 0 && e.X < 1000) || !validRange(e.Y, 0, 101) || e.Fishes == nil || e.Plants == nil || len(e.Fishes) > 4 || len(e.Plants) > 7 {
		return false
	}
	if (s.Kind == "meeting" || s.Kind == "parade") && len(e.Fishes) < 3 || (s.Kind == "hiccup" || s.Kind == "blossom") != (len(e.Plants) > 0) {
		return false
	}
	seen := map[string]bool{}
	for _, id := range e.Fishes {
		if seen[id] || !lifeFish(w, id) {
			return false
		}
		seen[id] = true
	}
	clear(seen)
	for _, id := range e.Plants {
		if seen[id] || len(EncodeWTF16(id)) > 200 {
			return false
		}
		seen[id] = true
		found := false
		for _, c := range w.Cells {
			if c.ID == id && c.Wild != nil && c.Created <= e.At {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}
func planEvent(w *AmbientWorld, s *EventPlan, now int64, c *LifeContext, bondFor func(string) *Bond) *RandomEvent {
	prefix := HashString(s.ID + ":")
	rank := func(a, b string) int {
		ha, hb := HashStringSeed(a, prefix), HashStringSeed(b, prefix)
		if ha < hb {
			return -1
		}
		if ha > hb {
			return 1
		}
		return w.compareID(a, b)
	}
	e := &RandomEvent{ID: s.ID, Seed: s.Seed, Slot: s.Slot, Kind: s.Kind, At: now, Fishes: []string{}, Plants: []string{}, X: float64(HashString("x:"+s.ID) % 1000), Y: 25}
	points := append([]*LifePoint(nil), c.Ordered...)
	slices.SortFunc(points, func(a, b *LifePoint) int { return rank(a.ID, b.ID) })
	healthy := func(p *LifePoint) bool {
		return ActiveBreedingFor(w.Breeding, p.ID, w.RulesV2) == nil && now-w.Fishes[p.ID].LastFed < DayMS
	}
	switch s.Kind {
	case "meeting", "parade":
		for _, p := range points {
			if !healthy(p) {
				continue
			}
			group := []string{p.ID}
			for _, q := range c.neighbors(p) {
				if len(group) == 4 {
					break
				}
				b := bondFor(pairKey(p.ID, q.ID, w.RulesV2))
				if !healthy(q) || b == nil || b.Seconds < Familiar {
					continue
				}
				ok := true
				for _, id := range group {
					if !c.visible(q, c.Points[id]) {
						ok = false
						break
					}
				}
				if ok {
					group = append(group, q.ID)
				}
			}
			if len(group) >= 3 {
				e.Fishes, e.X, e.Y = group, p.X, p.Y
				break
			}
		}
		if len(e.Fishes) == 0 {
			return nil
		}
	case "hiccup", "blossom":
		var weeds []*CharCell
		for _, x := range w.Cells {
			if x.Kind == "seaweed" && (s.Kind != "blossom" || now-x.Created >= HourMS) {
				weeds = append(weeds, x)
			}
		}
		if len(weeds) == 0 {
			return nil
		}
		slices.SortFunc(weeds, func(a, b *CharCell) int { return rank(a.ID, b.ID) })
		e.X, e.Y = weeds[0].X, weeds[0].Y
		for _, x := range weeds {
			if distanceXY(e.X, e.Y, x.X, x.Y) <= 8 {
				e.Plants = append(e.Plants, x.ID)
				if len(e.Plants) == 7 {
					break
				}
			}
		}
		slices.SortFunc(e.Plants, w.compareOrdinal)
	default:
		if len(points) > 0 {
			e.X, e.Y = points[0].X, points[0].Y
		}
	}
	e.X = WrapXFloat(e.X)
	switch s.Kind {
	case "whale":
		e.Y = floorAt(&w.Depths, e.X) - 18
	case "bottle":
		e.Y = 5
	case "meteor":
		e.Y = 2
	case "radio":
		e.Y = min(55, max(8, e.Y))
	}
	if len(e.Fishes) == 0 {
		for _, p := range points {
			if math.Abs(DeltaX(p.X, e.X)) <= 35 && (s.Kind == "meteor" || math.Abs(p.Y-e.Y) <= 35) {
				e.Fishes = append(e.Fishes, p.ID)
				if len(e.Fishes) == 4 {
					break
				}
			}
		}
	}
	return e
}
func UpdateRandomEvents(w *AmbientWorld, now int64, c *LifeContext, continuous bool, bondFor func(string) *Bond) {
	l := lifeState(w, now)
	seed := seedOf(w)
	slot := floorDiv(now, EventPeriod)
	if v, ok := l.EventThrough[seed]; !ok || v < slot {
		l.EventThrough[seed] = slot
		w.Dirty = true
		s := EventSchedule(w.Roots, seed, slot)
		if continuous && s != nil && now-s.Started < EventOpening && ActiveLegend(w, now) == nil {
			if e := planEvent(w, s, now, c, bondFor); e != nil {
				l.Events[e.ID] = e
				c.Event, c.EventPlan = e, s
				for _, fish := range e.Fishes {
					RecordStory(w, "ambient", fish, now, Story{Event: e.ID, EventSeed: seed, EventSlot: &slot})
				}
			}
		}
	}
	if len(l.Events) > EventLimit {
		rankLife(l.Events, EventLimit, func(e *RandomEvent) int64 { return e.At }, w.RulesV2)
	}
}
func EventMotion(id string, now int64, c *LifeContext) (dx, dy int, ok bool) {
	e, s := c.Event, c.EventPlan
	if e == nil || s == nil || (s.Kind != "meeting" && s.Kind != "parade") || now-s.Started >= 12000 || !slices.Contains(e.Fishes, id) {
		return
	}
	p := c.Points[id]
	for _, other := range e.Fishes {
		if other != id && !c.visible(p, c.Points[other]) {
			return 0, 0, false
		}
	}
	if s.Kind == "meeting" {
		return 0, 0, true
	}
	if now-s.Started < 6000 {
		return s.Direction, 0, true
	}
	return -s.Direction, 0, true
}
