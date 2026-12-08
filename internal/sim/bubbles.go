package sim

import (
	"encoding/json"
	"math"
)

const (
	MinuteMS     = 60000
	BubbleSpeed  = 1
	BubbleGrowth = 25
)

type Bubble struct {
	ID     string  `json:"id"`
	Source string  `json:"source"`
	Minute int64   `json:"minute"`
	Born   int64   `json:"born"`
	X      float64 `json:"x"`
	Depth  float64 `json:"depth"`
}
type BubblePose struct {
	X    float64 `json:"x"`
	Y    float64 `json:"y"`
	Size int     `json:"size"`
	Rise float64 `json:"rise"`
}

func BubbleGlyph(b *Bubble) string {
	r := HashString("bubble-secret:"+b.ID) % 1000
	switch {
	case r < 5:
		return "？"
	case r < 35:
		return "咕"
	case r < 65:
		return "噜"
	default:
		return "泡"
	}
}
func BubbleID(source string, minute int64) string { return "bubble:" + source + ":" + stamp(minute) }
func BubbleChance(depth float64) float64          { return max(0, min(100, 100-depth)) / 100 }
func BubbleRoll(source string, minute int64, depth float64) bool {
	return HashString("bubble-roll:"+source+":"+stamp(minute))%10000 < uint32(math.Floor(BubbleChance(depth)*10000+.5))
}
func BubbleState(b *Bubble, now int64) *BubblePose {
	if b == nil || now < b.Born {
		return nil
	}
	rise := float64(now-b.Born) / 1000 * BubbleSpeed
	size := 1 + int(math.Floor(rise/BubbleGrowth))
	y := float64(b.Depth) - rise - float64(size-1)
	if y <= 0 {
		return nil
	}
	return &BubblePose{WrapXFloat(b.X - float64((size-1)/2)), y, size, rise}
}
func ValidBubble(b *Bubble, chars map[string]*CharCell, checkHistory bool) bool {
	if b == nil {
		return false
	}
	s := chars[b.Source]
	if s == nil || s.Wild == nil || s.ID != b.Source || b.Minute < 0 || b.ID != BubbleID(b.Source, b.Minute) || b.Born != b.Minute*MinuteMS || s.Created > b.Born-MinuteMS || !isIntFloat(b.X) || !isIntFloat(b.Depth) || b.X < 0 || b.X >= WorldWidth || b.Depth < 0 || b.Depth > MaxFloor || !BubbleRoll(b.Source, b.Minute, b.Depth) {
		return false
	}
	if checkHistory {
		for _, e := range s.Path {
			if (e.Reason == "eat" || e.Reason == "uproot") && e.T < b.Born {
				return false
			}
		}
	}
	return true
}
func ChooseBubble(a, b *Bubble, rulesV2 ...bool) *Bubble {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	if ruleComparator(compareUTF16, rulesV2...)(string(x), string(y)) <= 0 {
		return a
	}
	return b
}
func MergeBubbles(a, b map[string]*Bubble, now int64, chars map[string]*CharCell, rulesV2 ...bool) map[string]*Bubble {
	r := map[string]*Bubble{}
	for _, m := range []map[string]*Bubble{a, b} {
		for _, v := range m {
			if BubbleState(v, now) != nil && (chars == nil || ValidBubble(v, chars, true)) {
				c := *ChooseBubble(r[v.ID], v, rulesV2...)
				r[v.ID] = &c
			}
		}
	}
	return r
}
func UpdateBubbles(w *AmbientWorld, now int64) {
	if w.Bubbles == nil {
		w.Bubbles = map[string]*Bubble{}
	}
	current := now / MinuteMS
	first := max(w.BubbleMinute+1, int64(math.Ceil(float64(now-MaxFloor/BubbleSpeed*1000)/MinuteMS)))
	var sources []*CharCell
	if first <= current {
		for _, c := range w.Cells {
			if c.Kind == "seaweed" {
				sources = append(sources, c)
			}
		}
	}
	for minute := first; minute <= current; minute++ {
		for _, c := range sources {
			born := minute * MinuteMS
			if c.Created > born-MinuteMS || !BubbleRoll(c.ID, minute, c.Y) {
				continue
			}
			id := BubbleID(c.ID, minute)
			b := &Bubble{id, c.ID, minute, born, WrapXFloat(c.X), c.Y}
			if BubbleState(b, now) != nil {
				w.Bubbles[id] = ChooseBubble(w.Bubbles[id], b, w.RulesV2)
				w.Dirty = true
			}
		}
	}
	for id, b := range w.Bubbles {
		if BubbleState(b, now) == nil {
			delete(w.Bubbles, id)
			w.Dirty = true
		}
	}
	w.BubbleMinute = max(w.BubbleMinute, current)
}
