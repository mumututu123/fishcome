package sim

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
)

const OfflineLifeMS = 240 * HourMS

type Checkpoint struct {
	World            *AmbientWorld
	At, LastOnlineAt int64
	Archives         *ArchiveState
	ArchivedChats    map[string]*ChatMessage
	Archived         *MergeArchiveData
	// Zero values in legacy typed snapshots mean missing unless explicitly present.
	HasAt, HasLastOnlineAt, HasTick bool
}
type RestoreResult struct {
	World        *AmbientWorld
	Expired      bool
	ExpiresAt    int64
	HasExpiresAt bool
}

func newPopulatedWorld(root string, now int64) *AmbientWorld {
	w := NewAmbientWorld(root, now, true)
	w.Life = NewLife(now)
	w.Legends = NewLegends(now)
	w.Contacts = map[string]*ContactState{}
	w.ContactAt = now
	initial := InitialLife(root, now)
	for x := 0; x < WorldWidth; x++ {
		if c := initial.Chars["seaweed:initial:"+root+":"+itoa(x)]; c != nil {
			w.Cells = append(w.Cells, c)
		}
	}
	for i := 0; i < len(initial.Ops); i++ {
		id := GenesisUUID("initial-fish:" + root + ":" + itoa(i))
		if err := w.Apply(initial.Ops[id], now); err != nil {
			panic(err)
		}
	}
	return w
}

func RestoreCheckpoint(cp *Checkpoint, now int64, newRootID string) RestoreResult {
	if cp == nil || cp.World == nil {
		return RestoreResult{World: newPopulatedWorld(newRootID, now)}
	}
	var last int64
	r := RestoreResult{}
	switch {
	case cp.HasLastOnlineAt || cp.LastOnlineAt != 0:
		last, r.HasExpiresAt = cp.LastOnlineAt, true
	case cp.HasAt || cp.At != 0:
		last, r.HasExpiresAt = cp.At, true
	case cp.HasTick || cp.World.Tick != 0:
		last, r.HasExpiresAt = cp.World.Tick, true
	}
	if r.HasExpiresAt {
		r.ExpiresAt = last + OfflineLifeMS
	}
	r.Expired = !r.HasExpiresAt || now >= r.ExpiresAt
	if r.Expired {
		r.World = newPopulatedWorld(newRootID, now)
		r.World.RulesV2 = cp.World.RulesV2
		r.World.ChatSources = map[string]*ChatMessage{}
		for id, m := range overlay(cp.ArchivedChats, cp.World.Chats) {
			r.World.ChatSources[id] = copyMergeRow(m)
		}
		r.World.ReconcileChatFloor(now)
		return r
	}
	w := copyMergeRow(cp.World)
	w.RulesV2 = cp.World.RulesV2
	terrain := worldTerrain(cp.World)
	w.TerrainSeed, w.Depths = terrain.Seed, terrain.Depths
	if w.Life == nil {
		w.Life = NewLife(now)
	}
	w.workspace = nil
	RepairLocalMagma(w.Population)
	if w.Ecology == nil {
		w.Ecology = NewEcology(now, true)
		for _, c := range w.Cells {
			if c.Kind == "seaweed" && c.Created < now && c.EcoGraceAt == nil {
				v := now
				c.EcoGraceAt = &v
			}
		}
	}
	chars := map[string]*CharCell{}
	for _, c := range w.Cells {
		chars[c.ID] = c
	}
	w.Bubbles = MergeBubbles(nil, w.Bubbles, now, chars, w.RulesV2)
	if w.BubbleMinute == 0 {
		w.BubbleMinute = now / MinuteMS
	}
	w.Tick = now
	if w.Travel == nil {
		w.Travel = map[string]*TravelRecord{}
	}
	for id, f := range w.Fishes {
		if w.Travel[id] == nil {
			w.Travel[id] = &TravelRecord{Since: max(f.Created, now), Days: map[string]float64{}}
		}
	}
	ProcessLegends(w, now)
	UpdatePopulation(w, now, true)
	w.invalidatePlayerLayout()
	r.World = w
	return r
}

type HistoryCard struct {
	ID           string                  `json:"id"`
	Roots        []string                `json:"roots"`
	At           int64                   `json:"at"`
	ExpiresAt    int64                   `json:"expiresAt"`
	Status       string                  `json:"status"`
	Chats        map[string]*ChatMessage `json:"chats"`
	Archives     *ArchiveState           `json:"archives"`
	ArchiveRoots map[string]int64        `json:"archiveRoots"`
	ChatCount    int                     `json:"chatCount"`
	Image        string                  `json:"image"`
}

func ValidHistoryCard(card *HistoryCard) bool {
	if card == nil || len(card.Roots) == 0 || len(card.Image) > 3000000 {
		return false
	}
	if card.Image != "" && !strings.HasPrefix(card.Image, "data:image/png;base64,") && !strings.HasPrefix(card.Image, "data:image/webp;base64,") {
		return false
	}
	roots := map[string]int64{}
	for _, id := range card.Roots {
		if !chatIDPattern.MatchString(id) {
			return false
		}
		roots[id] = 0
	}
	for id := range card.ArchiveRoots {
		if _, ok := roots[id]; !ok {
			return false
		}
	}
	for _, m := range card.Chats {
		if m == nil || !hasRoot(roots, m.Body.Roots) {
			return false
		}
	}
	return true
}

func overlapRoots(a, b []string) bool {
	for _, id := range a {
		if slices.Contains(b, id) {
			return true
		}
	}
	return false
}
func mergeHistoryChats(a, b map[string]*ChatMessage) (map[string]*ChatMessage, error) {
	out := map[string]*ChatMessage{}
	for _, m := range append(orderedChats(a), orderedChats(b)...) {
		if old := out[m.ID]; old != nil && !sameMergeJSON(old, m) {
			return nil, errors.New("immutable history chat changed")
		}
		out[m.ID] = copyMergeRow(m)
	}
	return out, nil
}
func restoreHistoryChats(w *AmbientWorld, card *HistoryCard) error {
	for _, m := range orderedChats(card.Chats) {
		if hasRoot(w.Roots, m.Body.Roots) {
			if err := w.AddChat(m); err != nil {
				return err
			}
		}
	}
	return nil
}

func AcceptHistory(w *AmbientWorld, histories map[string]*HistoryCard, card *HistoryCard) error {
	if !ValidHistoryCard(card) {
		return nil
	}
	target := copyMergeRow(card)
	var replaced []string
	for _, id := range orderedMapKeys(histories, nil) {
		existing := histories[id]
		if !overlapRoots(existing.Roots, target.Roots) {
			continue
		}
		roots := slices.Clone(existing.Roots)
		for _, r := range target.Roots {
			if !slices.Contains(roots, r) {
				roots = append(roots, r)
			}
		}
		chats, err := mergeHistoryChats(existing.Chats, target.Chats)
		if err != nil {
			return err
		}
		archives, err := MergeArchiveState(existing.Archives, target.Archives)
		if err != nil {
			return err
		}
		ar := overlay(existing.ArchiveRoots, target.ArchiveRoots)
		count := max(existing.ChatCount, target.ChatCount)
		otherImage := existing.Image
		if existing.At > target.At {
			otherImage = target.Image
			target = copyMergeRow(existing)
		}
		if target.Image == "" {
			target.Image = otherImage
		}
		target.Roots, target.Chats, target.Archives, target.ArchiveRoots, target.ChatCount = roots, chats, archives, ar, count
		replaced = append(replaced, id)
	}
	target.ID = slices.Min(target.Roots)
	if hasRoot(w.Roots, target.Roots) {
		target.Status = "corrected"
	}
	if err := restoreHistoryChats(w, target); err != nil {
		return err
	}
	for _, id := range replaced {
		delete(histories, id)
	}
	histories[target.ID] = target
	return nil
}

func ReconcileHistory(w *AmbientWorld, histories map[string]*HistoryCard) bool {
	changed := false
	for _, card := range histories {
		if card != nil && card.Status != "corrected" && hasRoot(w.Roots, card.Roots) {
			card.Status = "corrected"
			changed = true
		}
	}
	return changed
}

// The optional live archive directory is caller-owned, just like MergeOptions.Archives.
func RecoverPriorWorld(live *AmbientWorld, prior *Checkpoint, histories map[string]*HistoryCard, now int64, liveArchives ...*ArchiveState) (bool, error) {
	if prior == nil || prior.World == nil || !hasRoot(live.Roots, slices.Collect(maps.Keys(prior.World.Roots))) {
		return false, nil
	}
	raw, err := json.Marshal(prior.World)
	if err != nil {
		return false, err
	}
	old := new(AmbientWorld)
	if err = json.Unmarshal(raw, old); err != nil {
		return false, err
	}
	old.Depths = prior.World.Depths
	RepairLocalMagma(old.Population)
	for id, m := range prior.ArchivedChats {
		if hot := old.Chats[id]; hot != nil && !sameMergeJSON(hot, m) {
			return false, errors.New("immutable archived chat changed")
		}
	}
	old.Chats = overlay(prior.ArchivedChats, old.Chats)
	for id := range prior.ArchivedChats {
		// The actual archived message is available again, not just its ID.
		delete(old.ArchivedChats, id)
	}
	var directory *ArchiveState
	if len(liveArchives) > 0 {
		directory = liveArchives[0]
	}
	if directory == nil {
		if prior.Archives != nil && len(prior.Archives.Chunks) > 0 {
			return false, errors.New("缺少目标归档目录")
		}
		directory = &ArchiveState{Version: 1, Chunks: map[string]*ArchiveManifest{}}
	}
	if err := MergeWorld(live, old, MergeOptions{Now: now, Archives: directory, OtherArchives: prior.Archives, Archived: prior.Archived}); err != nil {
		return false, err
	}
	for _, card := range histories {
		if hasRoot(live.Roots, card.Roots) {
			if err := restoreHistoryChats(live, card); err != nil {
				return false, err
			}
		}
	}
	ReconcileHistory(live, histories)
	return true, nil
}
