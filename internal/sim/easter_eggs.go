package sim

type ChatMemoryBody = ChatBody
type ChatMemorySource = ChatMessage
type CellMemory struct {
	Ch   string `json:"ch"`
	Nick string `json:"nick"`
	At   int64  `json:"at"`
	Text string `json:"text"`
}

func MemoryForCell(w *AmbientWorld, id string) *CellMemory {
	for _, c := range w.Cells {
		if c.ID != id {
			continue
		}
		if c.Kind != "scene" || c.Entity != "chat-floor" || c.ChatIndex == nil {
			return nil
		}
		m := w.ChatSources[c.Chat]
		if !ValidChatMessage(m) {
			return nil
		}
		for _, glyph := range indexedChatGlyphs(m.Body.Text) {
			if glyph.index == *c.ChatIndex && glyph.ch == c.Ch {
				return &CellMemory{c.Ch, m.Body.Nick, m.Body.T, m.Body.Text}
			}
		}
		return nil
	}
	return nil
}
func EchoCells(w *AmbientWorld) map[string]bool {
	byChar := map[string]map[FracKey][]string{}
	scene := w.Scenes["chat-floor"]
	out := map[string]bool{}
	if scene == nil {
		return out
	}
	for _, c := range w.Cells {
		if c.Kind != "scene" || c.Entity != "chat-floor" || c.Chat == "" {
			continue
		}
		m := byChar[c.Ch]
		if m == nil {
			m = map[FracKey][]string{}
			byChar[c.Ch] = m
		}
		k := fracKey(scene.X+c.X, scene.Y+c.Y)
		m[k] = append(m[k], c.ID)
	}
	if len(byChar) == 0 {
		return out
	}
	for _, c := range w.Cells {
		if c.Kind != "fish" || byChar[c.Ch] == nil || w.Fishes[c.Entity] == nil {
			continue
		}
		x, y := CellPosition(*w.Fishes[c.Entity], *c)
		for dx := -2; dx <= 2; dx++ {
			for dy := -2; dy <= 2; dy++ {
				for _, id := range byChar[c.Ch][fracKey(x+float64(dx), y+float64(dy))] {
					out[id] = true
				}
			}
		}
	}
	return out
}
func AncestralText(g *AncestralMemory, name func(string) string) string {
	if g == nil {
		return ""
	}
	return "祖传一个字 · 这个「" + g.Ch + "」，从「" + name(g.Ancestor) + "」传到了这里，已经走过 " + itoa(g.Generations) + " 代鱼生。"
}
