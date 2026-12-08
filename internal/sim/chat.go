package sim

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"unicode"
	"unicode/utf8"

	fishcrypto "fishcome/internal/crypto"
	"github.com/rivo/uniseg"
)

const ChatFloor = "chat-floor"

type ChatBody struct {
	Text  string   `json:"text"`
	Nick  string   `json:"nick"`
	T     int64    `json:"t"`
	Roots []string `json:"roots"`
}

type ChatMessage struct {
	ID          string         `json:"id"`
	Kind        string         `json:"kind"`
	From        string         `json:"from,omitempty"`
	Actor       string         `json:"actor"`
	Key         fishcrypto.JWK `json:"key"`
	Body        ChatBody       `json:"body"`
	Signature   string         `json:"signature,omitempty"`
	rawEnvelope json.RawMessage
}

type chatMessageJSON ChatMessage

func (m *ChatMessage) UnmarshalJSON(raw []byte) error {
	var row chatMessageJSON
	if err := json.Unmarshal(raw, &row); err != nil {
		return err
	}
	canon, err := fishcrypto.CanonicalizeJSON(raw)
	if err != nil {
		return err
	}
	row.rawEnvelope = canon
	*m = ChatMessage(row)
	return nil
}

func (m ChatMessage) MarshalJSON() ([]byte, error) {
	row := chatMessageJSON(m)
	row.rawEnvelope = nil
	if len(m.rawEnvelope) > 0 {
		var original chatMessageJSON
		if err := json.Unmarshal(m.rawEnvelope, &original); err != nil {
			return nil, err
		}
		if !reflect.DeepEqual(row, original) {
			return nil, errors.New("聊天内容已修改")
		}
		return m.rawEnvelope, nil
	}
	return signedJSON(row)
}

var chatIDPattern = regexp.MustCompile(`(?i)^[0-9a-f-]{36}$`)

func ValidChatMessage(m *ChatMessage) bool {
	if m == nil || m.Kind != "chat" || !chatIDPattern.MatchString(m.ID) || m.Actor == "" || displayNick(m.Body.Text) == "" || len(EncodeWTF16(m.Body.Text)) > 160 || len(EncodeWTF16(m.Body.Nick)) > 30 || len(m.Body.Roots) == 0 {
		return false
	}
	if len(m.rawEnvelope) != 0 {
		var row struct {
			Body map[string]json.RawMessage `json:"body"`
		}
		if json.Unmarshal(m.rawEnvelope, &row) != nil || !nonNullFields(row.Body, "text", "nick", "t", "roots") {
			return false
		}
	}
	for _, root := range m.Body.Roots {
		if !chatIDPattern.MatchString(root) {
			return false
		}
	}
	return true
}

func VerifyChatProof(m *ChatMessage) error {
	if !ValidChatMessage(m) {
		return errors.New("聊天记录无效")
	}
	raw, err := m.MarshalJSON()
	if err != nil {
		return errors.New("聊天签名无效")
	}
	header, ok := fishcrypto.VerifyEnvelopeJSON(raw)
	if !ok || header.Kind != "chat" || header.Actor != m.Actor || header.ID != m.ID {
		return errors.New("聊天签名无效")
	}
	return nil
}

type indexedChatGlyph struct {
	ch    string
	index int
}

// Unicode 15.1 UAX #29 GB9c (Indic Conjunct Break): uniseg v0.4.7 implements
// Unicode 15.0; merge consecutive clusters joined by InCB=Linker so browser
// Intl.Segmenter and Go produce identical grapheme clusters (e.g. "क्ष").
var incbConsonant = &unicode.RangeTable{
	R16: []unicode.Range16{
		{0x0915, 0x0939, 1}, {0x0958, 0x095F, 1}, {0x0978, 0x097F, 1},
		{0x0995, 0x09A8, 1}, {0x09AA, 0x09B0, 1}, {0x09B2, 0x09B2, 1},
		{0x09B6, 0x09B9, 1}, {0x09DC, 0x09DD, 1}, {0x09DF, 0x09DF, 1},
		{0x09F0, 0x09F1, 1}, {0x0A95, 0x0AA8, 1}, {0x0AAA, 0x0AB0, 1},
		{0x0AB2, 0x0AB3, 1}, {0x0AB5, 0x0AB9, 1}, {0x0AF9, 0x0AF9, 1},
		{0x0B15, 0x0B28, 1}, {0x0B2A, 0x0B30, 1}, {0x0B32, 0x0B33, 1},
		{0x0B35, 0x0B39, 1}, {0x0B5C, 0x0B5D, 1}, {0x0B5F, 0x0B5F, 1},
		{0x0B71, 0x0B71, 1}, {0x0C15, 0x0C28, 1}, {0x0C2A, 0x0C39, 1},
		{0x0C58, 0x0C5A, 1}, {0x0D15, 0x0D3A, 1},
	},
}

func isInCBLinker(r rune) bool {
	return r == 0x094D || r == 0x09CD || r == 0x0ACD || r == 0x0B4D || r == 0x0C4D || r == 0x0D4D
}

func isInCBExtend(r rune) bool {
	return r == 0x200D || unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r)
}

func endsWithGB9cLinker(s string) bool {
	sawLinker := false
	for len(s) > 0 {
		r, size := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-size]
		if isInCBLinker(r) {
			sawLinker = true
			continue
		}
		if isInCBExtend(r) {
			continue
		}
		return sawLinker && unicode.Is(incbConsonant, r)
	}
	return false
}

func graphemeClusters(text string) []string {
	var clusters []string
	g := uniseg.NewGraphemes(text)
	for g.Next() {
		ch := g.Str()
		if len(clusters) > 0 {
			first, _ := utf8.DecodeRuneInString(ch)
			if unicode.Is(incbConsonant, first) && endsWithGB9cLinker(clusters[len(clusters)-1]) {
				clusters[len(clusters)-1] += ch
				continue
			}
		}
		clusters = append(clusters, ch)
	}
	return clusters
}

func indexedChatGlyphs(text string) []indexedChatGlyph {
	out := []indexedChatGlyph{}
	for i, ch := range graphemeClusters(text) {
		space, marks, control := true, true, !utf8.ValidString(ch)
		for _, r := range ch {
			space = space && jsSpace(r)
			marks = marks && (unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r))
			control = control || unicode.Is(unicode.Cc, r) || unicode.Is(unicode.Cs, r)
		}
		if !space && !marks && !control {
			out = append(out, indexedChatGlyph{ch, i})
		}
	}
	return out
}

func ChatGlyphs(text string) []string {
	glyphs := indexedChatGlyphs(text)
	out := make([]string, 0, len(glyphs))
	for _, g := range glyphs {
		out = append(out, g.ch)
	}
	return out
}

type ChatFloorResult struct {
	Chars   map[string]*CharCell `json:"chars"`
	Waiting int                  `json:"waiting"`
}

func orderedChats(sources map[string]*ChatMessage, rulesV2 ...bool) []*ChatMessage {
	messages := make([]*ChatMessage, 0, len(sources))
	for _, m := range sources {
		if ValidChatMessage(m) {
			messages = append(messages, m)
		}
	}
	slices.SortFunc(messages, func(a, b *ChatMessage) int {
		if a.Body.T < b.Body.T {
			return -1
		}
		if a.Body.T > b.Body.T {
			return 1
		}
		return ruleComparator(compareFeedingID, rulesV2...)(a.ID, b.ID)
	})
	return messages
}

func chatColor(seed uint32) string {
	return fmt.Sprintf("#%02x%02x%02x", 128+(seed&95), 128+((seed>>8)&95), 128+((seed>>16)&95))
}

func BuildChatFloor(sources map[string]*ChatMessage, depths *[WorldWidth]uint8, occupied map[FracKey]bool, rulesV2 ...bool) ChatFloorResult {
	result := ChatFloorResult{Chars: map[string]*CharCell{}}
	var rows [WorldDepth][]int
	row := func(level int) []int {
		if rows[level] == nil {
			columns := make([]int, 0, WorldWidth)
			for x, d := range depths {
				y := int(d) - 1 - level
				if y >= 0 && !occupied[FracKey{float64(x), float64(y)}] {
					columns = append(columns, x)
				}
			}
			rows[level] = columns
		}
		return rows[level]
	}
	for _, message := range orderedChats(sources, rulesV2...) {
		for _, glyph := range indexedChatGlyphs(message.Body.Text) {
			id := "chat:" + message.ID + ":" + itoa(glyph.index)
			preferred := int(HashString(id+":depth") % min(12, WorldDepth))
			level := preferred
			columns := row(level)
			for offset := 1; len(columns) == 0 && offset < WorldDepth; offset++ {
				level = (preferred + offset) % WorldDepth
				columns = row(level)
			}
			if len(columns) == 0 {
				result.Waiting++
				continue
			}
			choice := int(HashString(id) % uint32(len(columns)))
			x := columns[choice]
			columns[choice] = columns[len(columns)-1]
			rows[level] = columns[:len(columns)-1]
			index := glyph.index
			result.Chars[id] = &CharCell{ID: id, Ch: glyph.ch, Color: chatColor(HashString(message.Actor)), Kind: "scene", Entity: ChatFloor, X: float64(x), Y: float64(int(depths[x]) - 1 - level), Path: []PathEvent{}, Created: message.Body.T, Chat: message.ID, ChatIndex: &index}
		}
	}
	return result
}

func (w *AmbientWorld) AddChat(m *ChatMessage) error {
	if !ValidChatMessage(m) {
		return errors.New("聊天不属于当前世界")
	}
	belongs := false
	for _, root := range m.Body.Roots {
		if _, ok := w.Roots[root]; ok {
			belongs = true
			break
		}
	}
	if !belongs {
		return errors.New("聊天不属于当前世界")
	}
	if err := VerifyChatProof(m); err != nil {
		return err
	}
	if w.ArchivedChats[m.ID] {
		return nil
	}
	if existing := w.Chats[m.ID]; existing != nil {
		old, _ := existing.MarshalJSON()
		next, _ := m.MarshalJSON()
		if !bytes.Equal(old, next) {
			return errors.New("已有聊天记录不可覆盖")
		}
		return nil
	}
	if existing := w.ChatSources[m.ID]; existing != nil {
		old, _ := existing.MarshalJSON()
		next, _ := m.MarshalJSON()
		if !bytes.Equal(old, next) {
			return errors.New("已有聊天记录不可覆盖")
		}
	}
	if w.Chats == nil {
		w.Chats = map[string]*ChatMessage{}
	}
	copy := *m
	copy.Body.Roots = slices.Clone(m.Body.Roots)
	copy.rawEnvelope = bytes.Clone(m.rawEnvelope)
	w.Chats[m.ID] = &copy
	if w.Participants[m.Actor] == "" {
		w.Participants[m.Actor] = displayNick(m.Body.Nick)
	}
	w.Dirty = true
	return nil
}

func (w *AmbientWorld) ReconcileChatFloor(now int64) ChatFloorResult {
	result := ChatFloorResult{Chars: map[string]*CharCell{}}
	if len(w.ChatSources) > 0 {
		occupied := w.fishPositions()
		for _, r := range w.Rocks {
			occupied[FracKey{float64(r.X), float64(r.Y)}] = true
		}
		m := MonumentForDepths(&w.Depths)
		for y := m.Y; y < m.Y+len(m.Rows); y++ {
			for x := m.X; x < m.X+MonumentWidth; x++ {
				occupied[FracKey{float64(x), float64(y)}] = true
			}
		}
		for _, c := range w.Cells {
			if c.Kind == "food" {
				occupied[fracKey(c.X, c.Y)] = true
			}
			if c.Kind == "scene" && c.Chat == "" {
				if s := w.Scenes[c.Entity]; s != nil {
					occupied[fracKey(s.X+c.X, s.Y+c.Y)] = true
				}
			}
		}
		result = BuildChatFloor(w.ChatSources, &w.Depths, occupied, w.RulesV2)
	}
	// Replacing existing rows preserves checkpoint insertion order, including
	// other ecology cells. New chat rows follow message/time and glyph order.
	w.ChatCells = map[string]bool{}
	rows := w.Cells[:0]
	for _, old := range w.Cells {
		if old.Chat == "" {
			rows = append(rows, old)
			continue
		}
		if c := result.Chars[old.ID]; c != nil {
			next := *c
			next.MoveAt = now
			if old.X == c.X && old.Y == c.Y {
				next.MoveAt = old.MoveAt
			}
			rows = append(rows, &next)
			w.ChatCells[c.ID] = true
		}
	}
	for _, m := range orderedChats(w.ChatSources, w.RulesV2) {
		for _, g := range indexedChatGlyphs(m.Body.Text) {
			id := "chat:" + m.ID + ":" + itoa(g.index)
			if c := result.Chars[id]; c != nil && !w.ChatCells[id] {
				next := *c
				next.MoveAt = now
				rows = append(rows, &next)
				w.ChatCells[id] = true
			}
		}
	}
	w.Cells = rows
	if len(result.Chars) > 0 {
		w.Scenes[ChatFloor] = &SceneState{ID: ChatFloor, Nick: "旧海的聊天", PoseID: ChatFloor, Fixed: true}
	} else {
		delete(w.Scenes, ChatFloor)
	}
	w.PendingChatGlyphs = result.Waiting
	w.invalidatePlayerLayout()
	return result
}
