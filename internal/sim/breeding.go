package sim

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	ContactTimeMS  = 5000
	BreedingTimeMS = 3600000
)

var validHexColor = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

type BreedingPose struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Facing float64 `json:"facing"`
}

type PairPose struct {
	Male   BreedingPose `json:"male"`
	Female BreedingPose `json:"female"`
}

type PairMotion struct {
	CX float64 `json:"cx"`
	CY float64 `json:"cy"`
}

type ContactCellIDs struct {
	Male   []string `json:"male"`
	Female []string `json:"female"`
}

type BornCell struct {
	ID     string `json:"id"`
	Parent string `json:"parent"`
	Before string `json:"before"`
	After  string `json:"after"`
	Color  string `json:"color"`
	X      int    `json:"x"`
	Y      int    `json:"y"`
}

type BabyOrigin struct {
	ID              string     `json:"id"`
	Actor           string     `json:"actor"`
	Nick            string     `json:"nick"`
	Name            string     `json:"name,omitempty"`
	NameAuto        bool       `json:"nameAuto,omitempty"`
	NameOrdinal     int        `json:"nameOrdinal,omitempty"`
	Gender          string     `json:"gender"`
	Created         int64      `json:"created"`
	Parents         []string   `json:"parents"`
	Owner           string     `json:"owner"`
	FatherCount     int        `json:"fatherCount"`
	MotherCount     int        `json:"motherCount"`
	FatherRemaining int        `json:"fatherRemaining"`
	MotherRemaining int        `json:"motherRemaining"`
	Cells           []BornCell `json:"cells"`
}

type BreedingRecord struct {
	ID          string         `json:"id"`
	Male        string         `json:"male"`
	Female      string         `json:"female"`
	Started     int64          `json:"started"`
	Ends        int64          `json:"ends"`
	At          int64          `json:"at"`
	Status      string         `json:"status"`
	Reason      string         `json:"reason,omitempty"`
	Contact     ContactCellIDs `json:"contact"`
	InitialPose PairPose       `json:"initialPose"`
	Pose        PairPose       `json:"pose"`
	Motion      PairMotion     `json:"motion"`
	Baby        *BabyOrigin    `json:"baby,omitempty"`
}

type ContactState struct {
	Male   string `json:"male"`
	Female string `json:"female"`
	Since  int64  `json:"since"`
	LastAt int64  `json:"lastAt"`
}

type FishOriginInfo struct {
	ID          string   `json:"id"`
	Actor       string   `json:"actor"`
	Nick        string   `json:"nick"`
	Name        string   `json:"name,omitempty"`
	NameAuto    bool     `json:"nameAuto,omitempty"`
	NameOrdinal int      `json:"nameOrdinal,omitempty"`
	Gender      string   `json:"gender"`
	Created     int64    `json:"created"`
	Size        int      `json:"size"`
	Parents     []string `json:"parents,omitempty"`
	Alive       bool     `json:"alive,omitempty"`
	Number      int      `json:"number,omitempty"`
	Missing     bool     `json:"missing,omitempty"`
}

type BreedingWorld struct {
	FeedingWorld
	Origins                   map[string]FishOriginInfo
	ArchivedCatalog           map[string]FishOriginInfo
	Breeding                  map[string]*BreedingRecord
	BreedingOrder             []string
	Contacts                  map[string]*ContactState
	ContactAt                 int64
	Travel                    map[string]*TravelRecord
	activeScratch             []*BreedingRecord
	orderedScratch            []*BreedingRecord
	takenScratch, seenScratch map[string]bool
}

func NearX(x, ref float64) float64 { return ref + DeltaX(x, ref) }

func BreedingID(male, female string, started int64) string {
	pair := male + ":" + female
	return fmt.Sprintf("breed:%d:%x-%x", started, HashString(pair), HashString("pair:"+pair))
}

func FishOrigin(w *BreedingWorld, id string) (FishOriginInfo, bool) {
	if orig, ok := w.Origins[id]; ok {
		return orig, true
	}
	if strings.HasPrefix(id, "born:") {
		if rec := w.Breeding[id[5:]]; rec != nil && rec.Status == "born" && rec.Baby != nil && rec.Baby.ID == id {
			b := rec.Baby
			return FishOriginInfo{
				ID: b.ID, Actor: b.Actor, Nick: b.Nick, Name: b.Name,
				NameAuto: b.NameAuto, NameOrdinal: b.NameOrdinal,
				Gender: b.Gender, Created: b.Created, Size: len(b.Cells), Parents: b.Parents,
			}, true
		}
	}
	if orig, ok := w.ArchivedCatalog[id]; ok {
		return orig, true
	}
	return FishOriginInfo{}, false
}

func compareUTF16(a, b string) int {
	if strings.IndexFunc(a, func(r rune) bool { return r >= 128 }) < 0 && strings.IndexFunc(b, func(r rune) bool { return r >= 128 }) < 0 {
		return strings.Compare(a, b)
	}
	return slices.Compare(EncodeWTF16(a), EncodeWTF16(b))
}

func ContactCells(male FishState, mc []*CharCell, female FishState, fc []*CharCell, hasScenery func(x, y float64) bool, rulesV2 ...bool) ContactCellIDs {
	at := make(map[FracKey]*CharCell, len(fc))
	for _, cell := range fc {
		x, y := CellPosition(female, *cell)
		at[fracKey(x, y)] = cell
	}
	fatherSet := make(map[string]bool)
	motherSet := make(map[string]bool)
	for _, cell := range mc {
		px, py := CellPosition(male, *cell)
		for _, n := range feedingNeighbors {
			other := at[fracKey(px+n.X, py+n.Y)]
			if other == nil {
				continue
			}
			if n.X != 0 && n.Y != 0 && hasScenery != nil && (hasScenery(px+n.X, py) || hasScenery(px, py+n.Y)) {
				continue
			}
			fatherSet[cell.ID] = true
			motherSet[other.ID] = true
		}
	}
	fathers := make([]string, 0, len(fatherSet))
	for id := range fatherSet {
		fathers = append(fathers, id)
	}
	mothers := make([]string, 0, len(motherSet))
	for id := range motherSet {
		mothers = append(mothers, id)
	}
	// JS Array.prototype.sort() uses UTF-16 code unit order.
	slices.SortFunc(fathers, ruleComparator(compareUTF16, rulesV2...))
	slices.SortFunc(mothers, ruleComparator(compareUTF16, rulesV2...))
	return ContactCellIDs{Male: fathers, Female: mothers}
}

// Normal hunger is deliberately a v1 no-op for breeding. In v2 a
// successful body loss immediately ends the pair, before normalization.
func (w *BreedingWorld) starveBody(id string, at int64, cells []*CharCell) {
	if starveWithCells(&w.FeedingWorld, id, at, "", false, cells) && w.RulesV2 {
		if pair := ActiveBreedingFor(w.Breeding, id, w.RulesV2); pair != nil {
			CancelBreeding(pair, at, "starve")
		}
	}
}

func CancelBreeding(rec *BreedingRecord, now int64, reason string) {
	rec.Status = "cancelled"
	rec.At = now
	rec.Reason = reason
}

func activeBreedingRecords(breeding map[string]*BreedingRecord) []*BreedingRecord {
	var out []*BreedingRecord
	for _, rec := range breeding {
		if rec != nil && rec.Status == "active" {
			out = append(out, rec)
		}
	}
	return out
}

func ActiveBreedingFor(breeding map[string]*BreedingRecord, fishID string, rulesV2 ...bool) *BreedingRecord {
	var best *BreedingRecord
	for _, rec := range breeding {
		if rec != nil && rec.Status == "active" && (rec.Male == fishID || rec.Female == fishID) {
			if best == nil || ruleComparator(compareFeedingID, rulesV2...)(rec.ID, best.ID) < 0 {
				best = rec
			}
		}
	}
	return best
}

func NormalizeBreeding(w *BreedingWorld, now int64) {
	if w.Breeding == nil {
		w.Breeding = make(map[string]*BreedingRecord)
	}
	if w.Contacts == nil {
		w.Contacts = make(map[string]*ContactState)
	}
	active := w.activeRecords()
	if w.takenScratch == nil {
		w.takenScratch = map[string]bool{}
	}
	taken := w.takenScratch
	clear(taken)
	for _, rec := range active {
		male := w.Fishes[rec.Male]
		female := w.Fishes[rec.Female]
		if male == nil || female == nil {
			CancelBreeding(rec, now, "parent-gone")
			continue
		}
		if taken[rec.Male] || taken[rec.Female] {
			CancelBreeding(rec, now, "conflicting-pair")
			continue
		}
		taken[rec.Male] = true
		taken[rec.Female] = true
		male.X, male.Y, male.Facing = rec.Pose.Male.X, rec.Pose.Male.Y, rec.Pose.Male.Facing
		female.X, female.Y, female.Facing = rec.Pose.Female.X, rec.Pose.Female.Y, rec.Pose.Female.Facing
	}
}
func (w *BreedingWorld) activeRecords() []*BreedingRecord {
	count := 0
	for _, r := range w.Breeding {
		if r != nil && r.Status == "active" {
			count++
		}
	}
	if count == len(w.activeScratch) {
		valid := true
		for _, r := range w.activeScratch {
			if r.Status != "active" || w.Breeding[r.ID] != r {
				valid = false
				break
			}
		}
		if valid {
			return w.activeScratch
		}
	}
	active := w.activeScratch[:0]
	for _, r := range w.Breeding {
		if r != nil && r.Status == "active" {
			active = append(active, r)
		}
	}
	slices.SortFunc(active, func(a, b *BreedingRecord) int {
		if a.Started < b.Started {
			return -1
		}
		if a.Started > b.Started {
			return 1
		}
		return w.compareID(a.ID, b.ID)
	})
	w.activeScratch = active
	return active
}

func ChooseOwner(rec *BreedingRecord, fatherCount, motherCount, fatherRemaining, motherRemaining int) string {
	if fatherCount != motherCount {
		if fatherCount > motherCount {
			return rec.Male
		}
		return rec.Female
	}
	if fatherRemaining != motherRemaining {
		if fatherRemaining > motherRemaining {
			return rec.Male
		}
		return rec.Female
	}
	if HashString("owner:"+rec.ID)%2 != 0 {
		return rec.Male
	}
	return rec.Female
}

func (w *BreedingWorld) activeBreedingInOrder() []*BreedingRecord {
	out := w.orderedScratch[:0]
	if w.seenScratch == nil {
		w.seenScratch = map[string]bool{}
	}
	seen := w.seenScratch
	clear(seen)
	for _, id := range w.BreedingOrder {
		if seen[id] {
			continue
		}
		seen[id] = true
		if rec := w.Breeding[id]; rec != nil && rec.Status == "active" {
			out = append(out, rec)
		}
	}
	var extra []*BreedingRecord
	for id, rec := range w.Breeding {
		if !seen[id] && rec != nil && rec.Status == "active" {
			extra = append(extra, rec)
		}
	}
	slices.SortFunc(extra, func(a, b *BreedingRecord) int {
		if a.Started != b.Started {
			if a.Started < b.Started {
				return -1
			}
			return 1
		}
		return w.compareID(a.ID, b.ID)
	})
	w.orderedScratch = append(out, extra...)
	return w.orderedScratch
}

func FinishBreeding(w *BreedingWorld, now int64) {
	finishBreeding(w, now, nil)
}
func finishBreeding(w *BreedingWorld, now int64, onBirth func(*BabyOrigin)) {
	NormalizeBreeding(w, now)
	active := w.activeBreedingInOrder()
	for _, rec := range active {
		if rec.Status != "active" || now < rec.Ends {
			continue
		}
		father := w.Fishes[rec.Male]
		mother := w.Fishes[rec.Female]
		if father == nil || mother == nil {
			continue
		}
		groups := feedingGroups(w.Cells)
		fatherCells := groups[rec.Male]
		motherCells := groups[rec.Female]
		maleWant := make(map[string]bool, len(rec.Contact.Male))
		for _, id := range rec.Contact.Male {
			maleWant[id] = true
		}
		femaleWant := make(map[string]bool, len(rec.Contact.Female))
		for _, id := range rec.Contact.Female {
			femaleWant[id] = true
		}
		var selectedFather, selectedMother, remainingFather, remainingMother []*CharCell
		for _, c := range fatherCells {
			if maleWant[c.ID] {
				selectedFather = append(selectedFather, c)
			} else {
				remainingFather = append(remainingFather, c)
			}
		}
		for _, c := range motherCells {
			if femaleWant[c.ID] {
				selectedMother = append(selectedMother, c)
			} else {
				remainingMother = append(remainingMother, c)
			}
		}
		selected := make([]*CharCell, 0, len(selectedFather)+len(selectedMother))
		selected = append(selected, selectedFather...)
		selected = append(selected, selectedMother...)
		placed := make([]*CharCell, len(selected))
		placedKeys := make(map[FracKey]bool, len(selected))
		for i, c := range selected {
			parent := mother
			if c.Entity == father.ID {
				parent = father
			}
			px, py := CellPosition(*parent, *c)
			copyCell := *c
			copyCell.X = NearX(px, father.X)
			copyCell.Y = py
			placed[i] = &copyCell
			placedKeys[fracKey(copyCell.X, copyCell.Y)] = true
		}
		occ := indexFeeding(&w.FeedingWorld)
		noThirdParty := true
		for _, c := range placed {
			for _, id := range occ.fish[feedingFishKey(c.X, c.Y)] {
				if id != father.ID && id != mother.ID {
					noThirdParty = false
					break
				}
			}
			if !noThirdParty {
				break
			}
		}
		viable := len(remainingFather) >= 2 && len(remainingMother) >= 2 &&
			len(Components(remainingFather)) == 1 && len(Components(remainingMother)) == 1 &&
			len(selectedFather) > 0 && len(selectedMother) > 0 && len(selected) >= 2 &&
			len(placedKeys) == len(placed) && len(Components(placed)) == 1 && noThirdParty
		if !viable {
			CancelBreeding(rec, now, "incomplete-bodies")
			father.CX, father.CY, mother.CX, mother.CY = 0, 0, 0, 0
			continue
		}
		id := "born:" + rec.ID
		owner := ChooseOwner(rec, len(selectedFather), len(selectedMother), len(remainingFather), len(remainingMother))
		parent := mother
		if owner == father.ID {
			parent = father
		}
		body := feedingBounds(placed)
		gender := "female"
		if HashString("gender:"+id)%2 != 0 {
			gender = "male"
		}
		hasEye := false
		for _, c := range placed {
			if IsEyeGlyph(c.Ch) {
				hasEye = true
				break
			}
		}
		eyeID := ""
		if !hasEye {
			sortedPlaced := slices.Clone(placed)
			slices.SortFunc(sortedPlaced, func(a, b *CharCell) int { return w.compareID(a.ID, b.ID) })
			eyeID = sortedPlaced[HashString("eye-cell:"+id)%uint32(len(sortedPlaced))].ID
		}
		eyeGlyph := EyeGlyphs[HashString("eye-glyph:"+id)%uint32(len(EyeGlyphs))]
		bornCells := make([]BornCell, 0, len(selected))
		for i, c := range selected {
			p := placed[i]
			from := c.Entity
			before := c.Ch
			after := before
			if c.ID == eyeID {
				after = eyeGlyph
			}
			relX := int(math.Round(p.X - body.minX))
			relY := int(math.Round(p.Y - body.minY))
			bornCells = append(bornCells, BornCell{
				ID: c.ID, Parent: from, Before: before, After: after, Color: c.Color, X: relX, Y: relY,
			})
			fx, fy := float64(relX), float64(relY)
			c.Kind = "fish"
			c.Entity = id
			c.X = fx
			c.Y = fy
			c.Ch = after
			c.EditAt = now
			c.Path = append(c.Path, PathEvent{
				ID: "birth:" + rec.ID + ":" + c.ID, T: now, Reason: "birth", Target: id,
				Birth: rec.ID, From: from, Before: before, After: after, X: &fx, Y: &fy,
			})
		}
		actor := parent.Actor
		if orig, ok := FishOrigin(w, parent.ID); ok && orig.Actor != "" {
			actor = orig.Actor
		}
		count := 0
		for _, f := range w.Fishes {
			fActor := f.Actor
			if orig, ok := FishOrigin(w, f.ID); ok && orig.Actor != "" {
				fActor = orig.Actor
			}
			if fActor == actor {
				count++
			}
		}
		number := count + 1
		nick := parent.Nick
		if nick == "" {
			nick = "鱼"
		}
		babyName := DefaultFishName(nick, number, len(selected))
		rec.Baby = &BabyOrigin{
			ID: id, Actor: actor, Nick: parent.Nick, Name: babyName, NameAuto: true, NameOrdinal: number,
			Gender: gender, Created: now, Parents: []string{father.ID, mother.ID}, Owner: owner,
			FatherCount: len(selectedFather), MotherCount: len(selectedMother),
			FatherRemaining: len(remainingFather), MotherRemaining: len(remainingMother),
			Cells: bornCells,
		}
		rec.Status = "born"
		rec.At = now
		w.Fishes[id] = &FishState{
			ID: id, Actor: actor, Nick: parent.Nick, Name: babyName, Gender: gender,
			Birth: rec.ID, Parents: []string{father.ID, mother.ID},
			X: WrapXFloat(body.minX), Y: body.minY, Facing: 1,
			Created: now, LastFed: now, HungerAt: now + DayMS, PosAt: now,
		}
		if w.Travel == nil {
			w.Travel = make(map[string]*TravelRecord)
		}
		w.Travel[id] = &TravelRecord{Since: now, Days: make(map[string]float64)}
		father.CX, father.CY, mother.CX, mother.CY = 0, 0, 0, 0
		father.PosAt, mother.PosAt = now, now
		if onBirth != nil {
			onBirth(rec.Baby)
		}
	}
}

func UpdateContacts(w *BreedingWorld, now int64, captured map[string]bool, contactWait func(male FishState, mc []*CharCell, female FishState, fc []*CharCell, firstMaleID string) float64) {
	updateContacts(w, now, captured, contactWait, nil)
}
func updateContacts(w *BreedingWorld, now int64, captured map[string]bool, contactWait func(male FishState, mc []*CharCell, female FishState, fc []*CharCell, firstMaleID string) float64, extra map[FracKey]sceneryCell) {
	if w.Contacts == nil {
		w.Contacts = make(map[string]*ContactState)
	}
	if w.Breeding == nil {
		w.Breeding = make(map[string]*BreedingRecord)
	}
	taken := make(map[string]bool)
	for _, rec := range activeBreedingRecords(w.Breeding) {
		taken[rec.Male] = true
		taken[rec.Female] = true
	}
	occ := indexFeeding(&w.FeedingWorld)
	for k, sc := range extra {
		occ.scenery[k] = sc.scene.ID
	}
	hasScenery := func(x, y float64) bool { return occ.scenery[fracKey(x, y)] != "" }
	var males []*FishState
	females := make(map[string]bool)
	for id := range occ.groups {
		f := w.Fishes[id]
		if f == nil {
			continue
		}
		gender := f.Gender
		if orig, ok := FishOrigin(w, id); ok && orig.Gender != "" {
			gender = orig.Gender
		}
		if gender == "male" {
			males = append(males, f)
		} else if gender == "female" {
			females[id] = true
		}
	}
	type pairHit struct {
		male, female string
		firstMaleID  string
		hasFirst     bool
	}
	pairs := make(map[string]*pairHit)
	if len(females) > 0 {
		for _, fish := range males {
			id := fish.ID
			if taken[id] || captured[id] {
				continue
			}
			for _, cell := range occ.groups[id] {
				px, py := CellPosition(*fish, *cell)
				for _, n := range feedingNeighbors {
					nx, ny := px+n.X, py+n.Y
					owners := occ.fish[feedingFishKey(nx, ny)]
					if len(owners) == 0 {
						continue
					}
					if n.X != 0 && n.Y != 0 && (hasScenery(nx, py) || hasScenery(px, ny)) {
						continue
					}
					for _, other := range owners {
						if !females[other] || taken[other] || captured[other] {
							continue
						}
						pk := id + "|" + other
						hit := pairs[pk]
						if hit == nil {
							pairs[pk] = &pairHit{male: id, female: other, firstMaleID: cell.ID, hasFirst: true}
						} else if hit.male != id || hit.female != other {
							hit.male, hit.female, hit.hasFirst = id, other, false
						} else if hit.hasFirst && w.compareOrdinal(cell.ID, hit.firstMaleID) < 0 {
							hit.firstMaleID = cell.ID
						}
					}
				}
			}
		}
	}
	keys := make([]string, 0, len(pairs))
	for k := range pairs {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, w.compareID)
	contacts := make(map[string]*ContactState)
	alreadyTaken := len(taken)
	for _, pk := range keys {
		hit := pairs[pk]
		if taken[hit.male] || taken[hit.female] {
			continue
		}
		father := w.Fishes[hit.male]
		mother := w.Fishes[hit.female]
		fc, mc := occ.groups[hit.male], occ.groups[hit.female]
		wait := float64(ContactTimeMS)
		if contactWait != nil {
			firstID := ""
			if hit.hasFirst {
				firstID = hit.firstMaleID
			}
			wait = contactWait(*father, fc, *mother, mc, firstID)
		}
		if math.IsInf(wait, 0) || math.IsNaN(wait) {
			continue
		}
		prior := w.Contacts[pk]
		since := now
		if prior != nil && now >= prior.LastAt && now-prior.LastAt <= WorldStepMS*2 {
			since = prior.Since
		}
		contacts[pk] = &ContactState{Male: hit.male, Female: hit.female, Since: since, LastAt: now}
		if float64(now-since) < wait {
			continue
		}
		uniq := make(map[FracKey]bool, len(fc)+len(mc))
		overlap := false
		for _, c := range fc {
			px, py := CellPosition(*father, *c)
			k := FracKey{px, py}
			if uniq[k] {
				overlap = true
				break
			}
			uniq[k] = true
		}
		if !overlap {
			for _, c := range mc {
				px, py := CellPosition(*mother, *c)
				k := FracKey{px, py}
				if uniq[k] {
					overlap = true
					break
				}
				uniq[k] = true
			}
		}
		if overlap {
			continue
		}
		id := BreedingID(hit.male, hit.female, now)
		initPose := PairPose{
			Male:   BreedingPose{father.X, father.Y, father.Facing},
			Female: BreedingPose{mother.X, mother.Y, mother.Facing},
		}
		w.Breeding[id] = &BreedingRecord{
			ID: id, Male: hit.male, Female: hit.female, Started: now, Ends: now + BreedingTimeMS, At: now,
			Status: "active", Contact: ContactCells(*father, fc, *mother, mc, hasScenery, w.RulesV2),
			InitialPose: initPose, Pose: initPose, Motion: PairMotion{},
		}
		if !slices.Contains(w.BreedingOrder, id) {
			w.BreedingOrder = append(w.BreedingOrder, id)
		}
		taken[hit.male] = true
		taken[hit.female] = true
		delete(contacts, pk)
	}
	if len(taken) != alreadyTaken {
		for k, pair := range contacts {
			if taken[pair.Male] || taken[pair.Female] {
				delete(contacts, k)
			}
		}
	}
	w.Contacts = contacts
	w.ContactAt = now
}

type MotionUnit struct {
	ID      string
	Cells   []*CharCell
	Fish    *FishState
	Members []*FishState
	Offsets [2]BreedingPose
	Record  *BreedingRecord
}

func PairBody(rec *BreedingRecord, male, female FishState, mc, fc []*CharCell) ([]*CharCell, [2]BreedingPose, float64, float64) {
	cells := make([]*CharCell, 0, len(mc)+len(fc))
	for _, c := range mc {
		cp := *c
		cp.X = NearX(male.X+male.Facing*c.X, male.X)
		cp.Y = male.Y + c.Y
		cells = append(cells, &cp)
	}
	for _, c := range fc {
		cp := *c
		cp.X = NearX(female.X+female.Facing*c.X, male.X)
		cp.Y = female.Y + c.Y
		cells = append(cells, &cp)
	}
	b := feedingBounds(cells)
	for _, c := range cells {
		c.X -= b.minX
		c.Y -= b.minY
	}
	offsets := [2]BreedingPose{
		{X: NearX(male.X, male.X) - b.minX, Y: male.Y - b.minY, Facing: male.Facing},
		{X: NearX(female.X, male.X) - b.minX, Y: female.Y - b.minY, Facing: female.Facing},
	}
	return cells, offsets, b.minX, b.minY
}

func MotionOrder(w *BreedingWorld) []MotionUnit {
	groups := feedingGroups(w.Cells)
	paired := make(map[string]bool)
	var units []MotionUnit
	for _, rec := range activeBreedingRecords(w.Breeding) {
		male, female := w.Fishes[rec.Male], w.Fishes[rec.Female]
		if male == nil || female == nil {
			continue
		}
		cells, offsets, x, y := PairBody(rec, *male, *female, groups[male.ID], groups[female.ID])
		pairFish := &FishState{
			ID: rec.ID, X: x, Y: y, Facing: 1, Created: rec.Started,
			CX: rec.Motion.CX, CY: rec.Motion.CY,
		}
		units = append(units, MotionUnit{
			ID: rec.ID, Cells: cells, Fish: pairFish, Members: []*FishState{male, female},
			Offsets: offsets, Record: rec,
		})
		paired[male.ID] = true
		paired[female.ID] = true
	}
	for id, cells := range groups {
		if paired[id] || w.Fishes[id] == nil {
			continue
		}
		units = append(units, MotionUnit{
			ID: id, Cells: cells, Fish: w.Fishes[id], Members: []*FishState{w.Fishes[id]},
		})
	}
	slices.SortFunc(units, func(a, b MotionUnit) int { return w.compareID(a.ID, b.ID) })
	return units
}

func CommitUnit(unit *MotionUnit, now int64) {
	if unit.Record != nil {
		for i, member := range unit.Members {
			off := unit.Offsets[i]
			member.X = WrapXFloat(unit.Fish.X + unit.Fish.Facing*off.X)
			member.Y = unit.Fish.Y + off.Y
			member.Facing = unit.Fish.Facing * off.Facing
		}
		unit.Record.Pose = PairPose{
			Male:   BreedingPose{unit.Members[0].X, unit.Members[0].Y, unit.Members[0].Facing},
			Female: BreedingPose{unit.Members[1].X, unit.Members[1].Y, unit.Members[1].Facing},
		}
		unit.Record.Motion = PairMotion{CX: unit.Fish.CX, CY: unit.Fish.CY}
		unit.Record.At = now
	}
	for _, member := range unit.Members {
		member.X = WrapXFloat(member.X)
		member.PosAt = now
	}
}

// StepBreedingAndSwim runs one full non-ambient lifecycle step (breeding,
// food fall/expiry, feeding sight & eating, swimming, starvation, contacts,
// and travel tracking), matching www/engine.js step() when ambient == false.
func StepBreedingAndSwim(w *BreedingWorld, lastTick, now int64) {
	stepBreedingAndSwim(w, lastTick, now, nil, false)
}

func stepBreedingAndSwim(w *BreedingWorld, lastTick, now int64, ambient *AmbientWorld, full bool) {
	if w.Travel == nil {
		w.Travel = make(map[string]*TravelRecord)
	}
	if !full {
		for id, f := range w.Fishes {
			if w.Travel[id] == nil {
				w.Travel[id] = &TravelRecord{Since: max(f.Created, now), Days: make(map[string]float64)}
			}
		}
	}
	if full {
		finishBreeding(w, now, func(b *BabyOrigin) {
			ambient.FoodRevision++
			ambient.Dirty = true
			if ambient.Life != nil {
				RecordStory(ambient, "birth", b.ID, now, Story{Parents: b.Parents})
			}
		})
	} else {
		FinishBreeding(w, now)
	}
	var context *LifeContext
	var captured map[string]bool
	if full {
		if ambient.Ambient {
			UpdateEcology(ambient, now)
		}
		UpdateSeaweed(ambient, now)
		UpdateBubbles(ambient, now)
		if ambient.Ambient {
			SpawnPlankton(ambient, now)
		}
		ambient.Tick = now
		captured = CapturedFishIDs(ambient, now)
		if ambient.fastSwimming(now, math.Min(1, math.Max(0, float64(now-lastTick)/1000)), captured) {
			return
		}
		ambient.workspace = nil // legacy poses/body changes cannot reuse the integer layout
		if ambient.Ambient {
			context = NewLifeContext(ambient, now)
			UpdateLife(ambient, now, context)
		}
		DissolvePlankton(ambient, now)
	}
	dt := math.Min(1, math.Max(0, float64(now-lastTick)/1000))
	magma := ActiveMagma(ambient, now)
	magmaVictims := make(map[string]bool)
	ApplyMealClaims(&w.FeedingWorld)
	eligible := func(id string) bool { return !captured[id] }
	var edible []*CharCell
	if full {
		foodIndex := indexFeeding(&w.FeedingWorld)
		for k, sc := range PopulationScenery(ambient, nil, true) {
			foodIndex.scenery[k] = sc.scene.ID
		}
		edible = stepFoodIndexed(&w.FeedingWorld, now, dt, eligible, foodIndex, w.Cells)
	} else {
		edible = StepFood(&w.FeedingWorld, now, dt, eligible)
	}
	waitingToEat := make(map[string]bool)
	foodOcc := indexFeeding(&w.FeedingWorld)
	if ambient != nil {
		for k, sc := range PopulationScenery(ambient, nil, true) {
			foodOcc.scenery[k] = sc.scene.ID
		}
	}
	for _, food := range edible {
		for _, id := range foodOcc.contact(&w.FeedingWorld, food, now, eligible) {
			waitingToEat[id] = true
		}
	}
	foodsNear := FoodSight(edible)
	units := MotionOrder(w)
	groups := feedingGroups(w.Cells)
	occ := indexFeeding(&w.FeedingWorld)
	if ambient != nil {
		for k, sc := range PopulationScenery(ambient, nil, true) {
			occ.scenery[k] = sc.scene.ID
		}
	}
	hasScenery := func(x, y float64) bool { return occ.scenery[fracKey(x, y)] != "" }
	hasFood := make(map[FracKey]bool)
	hasSeaweed := make(map[FracKey]bool)
	for _, c := range w.Cells {
		if c.Kind == "food" && now-c.Born < FoodLifeMS {
			hasFood[fracKey(c.X, c.Y)] = true
		} else if c.Kind == "seaweed" {
			hasFood[fracKey(c.X, c.Y)] = true
			hasSeaweed[fracKey(c.X, c.Y)] = true
		}
	}
	// Match www/engine.js:644,693 where foodPositions also includes unexpired or
	// still-loose food cells from the StepFood pass.
	for _, c := range w.Cells {
		if c.Kind == "food" {
			hasFood[fracKey(c.X, c.Y)] = true
		}
	}
	ownUnit := func(u *MotionUnit, owner string) bool {
		for _, m := range u.Members {
			if m.ID == owner {
				return true
			}
		}
		return false
	}
	canOccupy := func(u *MotionUnit, p Pose, turning bool) bool {
		seen := make(map[FracKey]bool, len(u.Cells))
		for _, c := range u.Cells {
			x, y := p.X+p.Facing*c.X, p.Y+c.Y
			if !WaterAt(&w.Depths, x, y) {
				return false
			}
			k := fracKey(x, y)
			if seen[k] || hasScenery(x, y) {
				return false
			}
			if !turning && hasFood[k] {
				return false
			}
			if turning && hasSeaweed[k] {
				return false
			}
			seen[k] = true
			for _, owner := range occ.fish[feedingFishKey(x, y)] {
				if !ownUnit(u, owner) {
					return false
				}
			}
		}
		return true
	}
	canTurn := func(u *MotionUnit, p Pose, b cellBounds) bool {
		next := Pose{X: p.X + p.Facing*(b.minX+b.maxX), Y: p.Y, Facing: -p.Facing}
		for _, c := range u.Cells {
			ax, ay := p.X+p.Facing*c.X, p.Y+c.Y
			zx := next.X + next.Facing*c.X
			for x := math.Min(ax, zx); x <= math.Max(ax, zx); x++ {
				if !WaterAt(&w.Depths, x, ay) || hasScenery(x, ay) || hasSeaweed[fracKey(x, ay)] {
					return false
				}
				for _, owner := range occ.fish[feedingFishKey(x, ay)] {
					if !ownUnit(u, owner) {
						return false
					}
				}
			}
		}
		return canOccupy(u, next, true)
	}
	removeMemberOcc := func(m *FishState) {
		for _, c := range groups[m.ID] {
			x, y := CellPosition(*m, *c)
			k := feedingFishKey(x, y)
			owners := occ.fish[k]
			if idx := slices.Index(owners, m.ID); idx >= 0 {
				owners = slices.Delete(owners, idx, idx+1)
				if len(owners) == 0 {
					delete(occ.fish, k)
				} else {
					occ.fish[k] = owners
				}
			}
		}
	}
	addMemberOcc := func(m *FishState) {
		for _, c := range groups[m.ID] {
			x, y := CellPosition(*m, *c)
			occ.addFish(x, y, m.ID)
		}
	}

	for i := range units {
		u := &units[i]
		if len(u.Cells) == 0 {
			continue
		}
		if slices.ContainsFunc(u.Members, func(m *FishState) bool { return captured[m.ID] }) {
			continue
		}
		waiting := false
		for _, m := range u.Members {
			if waitingToEat[m.ID] {
				waiting = true
				break
			}
		}
		oldX, oldY, oldFacing := u.Fish.X, u.Fish.Y, u.Fish.Facing
		trail := 4
		if !waiting {
			b := feedingBounds(u.Cells)
			canEatUnit := false
			for _, m := range u.Members {
				if FeedingStatus(*m, now, nil).CanEat {
					canEatUnit = true
					break
				}
			}
			var needsRemedy func(string) bool
			if full {
				needsRemedy = func(_ string) bool {
					return slices.ContainsFunc(u.Members, func(m *FishState) bool { return IllnessOf(ambient.Population, m.ID) != nil })
				}
			}
			dx, dy, found := ChooseFoodDirection(*u.Fish, u.Cells, foodsNear, canEatUnit, needsRemedy, w.RulesV2)
			if !found {
				if context != nil {
					if u.Record != nil {
						u.Fish.LastFed = now
						dx, dy = idleMotionAt(ambient, u.Fish, now, context, &LifePoint{X: u.Fish.X + u.Fish.Facing*(b.minX+b.maxX)/2, Y: u.Fish.Y + (b.minY+b.maxY)/2})
					} else {
						dx, dy = IdleMotion(ambient, u.Fish, now, context)
					}
				} else {
					phase := floorDiv(now-u.Fish.Created, WanderPeriod)
					r := HashString(u.ID + ":" + strconv.FormatInt(phase, 10))
					dx, dy = int(r%3)-1, int((r/3)%3)-1
				}
			}
			if u.Record != nil {
				for _, m := range u.Members {
					removeMemberOcc(m)
				}
			}
			pivot := oldX + oldFacing*(b.minX+b.maxX)
			speedX := swimSpeed * (b.maxX - b.minX + 1) / float64(len(u.Cells))
			speedY := swimSpeed * (b.maxY - b.minY + 1) / float64(len(u.Cells))
			p := Pose{X: u.Fish.X, Y: u.Fish.Y, Facing: u.Fish.Facing, CX: u.Fish.CX, CY: u.Fish.CY}
			if context != nil && u.Record == nil && (dx != 0 || dy != 0) {
				probe := func(dx, dy int) bool {
					q := p
					if dx != 0 && float64(dx) != q.Facing && canTurn(u, q, b) {
						q.X, q.Facing = pivot, -q.Facing
					}
					q.X += float64(dx)
					q.Y += float64(dy)
					return canOccupy(u, q, false)
				}
				if (dx == 0 || !probe(dx, 0)) && (dy == 0 || !probe(0, dy)) {
					offset := int(AvoidanceOffset(uint8(HashString("avoid:"+u.ID+":")&3), now))
					for j := 0; j < 4; j++ {
						k := (offset + j) & 3
						x, y := horizontal[k], vertical[k]
						if x == dx && x != 0 || y == dy && y != 0 {
							continue
						}
						if probe(x, y) {
							dx, dy = x, y
							break
						}
					}
				}
			}
			attemptedTurn := dx != 0 && float64(dx) != p.Facing
			if attemptedTurn && canTurn(u, p, b) {
				p.X, p.Facing = pivot, -p.Facing
			}
			if dx != 0 {
				p.CX = math.Min(2, p.CX+speedX*dt)
			} else {
				p.CX = 0
			}
			if dy != 0 {
				p.CY = math.Min(2, p.CY+speedY*dt)
			} else {
				p.CY = 0
			}
			tdx, tdy := 0, 0
			if p.CX >= 1 && dx != 0 {
				cand := p
				cand.X += float64(dx)
				if canOccupy(u, cand, false) {
					p.X = cand.X
					tdx = dx
				}
				p.CX--
			}
			if p.CY >= 1 && dy != 0 {
				cand := p
				cand.Y += float64(dy)
				if canOccupy(u, cand, false) {
					p.Y = cand.Y
					tdy = dy
				}
				p.CY--
			}
			trail = (tdy+1)*3 + tdx + 1
			if len(magma) > 0 {
				if attemptedTurn {
					turnX := oldX
					if p.Facing != oldFacing {
						turnX = pivot
					}
					NoteMagmaContact(magma, magmaVictims, groups, u, turnX, oldY, p.Facing)
				}
				if trail%3 != 1 {
					NoteMagmaContact(magma, magmaVictims, groups, u, p.X, oldY, p.Facing)
				}
			}
			u.Fish.Y, u.Fish.Facing, u.Fish.CX, u.Fish.CY = p.Y, p.Facing, p.CX, p.CY
			if u.Record != nil {
				u.Fish.X = p.X
			} else {
				u.Fish.X = WrapXFloat(p.X)
			}
		} else if u.Record == nil {
			u.Fish.X = WrapXFloat(oldX)
		}
		if u.Record != nil {
			CommitUnit(u, now)
			if !waiting {
				for _, m := range u.Members {
					addMemberOcc(m)
				}
			}
		} else {
			u.Fish.PosAt = now
			if !waiting && (oldX != u.Fish.X || oldY != u.Fish.Y || oldFacing != u.Fish.Facing) {
				oldFish := *u.Fish
				oldFish.X, oldFish.Y, oldFish.Facing = oldX, oldY, oldFacing
				removeMemberOcc(&oldFish)
				addMemberOcc(u.Fish)
			}
		}
		if !waiting && len(magma) > 0 {
			NoteMagmaContact(magma, magmaVictims, groups, u, u.Fish.X, u.Fish.Y, u.Fish.Facing)
		}
		for _, m := range u.Members {
			RecordMovement(w.Travel, m.ID, trail, now)
		}
	}
	if ambient != nil && len(magmaVictims) > 0 {
		victimIDs := make([]string, 0, len(magmaVictims))
		for id := range magmaVictims {
			victimIDs = append(victimIDs, id)
		}
		slices.SortFunc(victimIDs, w.compareID)
		for _, id := range victimIDs {
			killFishGroup(ambient, id, now, "magma", groups[id])
		}
	}
	if full {
		resolveEating(&w.FeedingWorld, edible, now, eligible, ambient)
	} else {
		ResolveEating(&w.FeedingWorld, edible, now, nil)
	}
	// Starve fish that reached their hunger deadline, matching www/engine.js:721-730.
	fishIDs := make([]string, 0, len(groups))
	for id := range groups {
		fishIDs = append(fishIDs, id)
	}
	slices.SortFunc(fishIDs, w.compareID)
	var hungryBodies map[string][]*CharCell
	for _, id := range fishIDs {
		f := w.Fishes[id]
		if f != nil && now >= f.HungerAt {
			at := f.HungerAt
			if hungryBodies == nil {
				hungryBodies = feedingGroups(w.Cells)
			}
			w.starveBody(id, at, hungryBodies[id])
			if full && len(hungryBodies[id]) >= 2 {
				ambient.FoodRevision++
				ambient.Dirty = true
			}
			if full && ambient.Life != nil && w.Fishes[id] == nil {
				RecordStory(ambient, "depart", id, at, Story{})
			}
		}
	}
	NormalizeBreeding(w, now)
	if full {
		ambient.updateAmbientContacts(now, captured)
	} else {
		UpdateContacts(w, now, captured, nil)
	}
}

func isIntFloat(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v == math.Trunc(v)
}

func ValidBreedingRecord(rec *BreedingRecord, w *BreedingWorld) bool {
	if rec == nil || rec.Male == "" || rec.Female == "" || rec.Male == rec.Female ||
		rec.Started < 0 || rec.ID != BreedingID(rec.Male, rec.Female, rec.Started) ||
		rec.Ends != rec.Started+BreedingTimeMS || rec.At < rec.Started ||
		(rec.Status != "active" && rec.Status != "born" && rec.Status != "cancelled") {
		return false
	}
	father, okF := FishOrigin(w, rec.Male)
	mother, okM := FishOrigin(w, rec.Female)
	if !okF || !okM || father.Gender != "male" || mother.Gender != "female" ||
		father.Created > rec.Started || mother.Created > rec.Started {
		return false
	}
	validSide := func(ids []string, initP, curP BreedingPose) bool {
		if len(ids) == 0 {
			return false
		}
		seen := make(map[string]bool, len(ids))
		for _, id := range ids {
			if seen[id] {
				return false
			}
			seen[id] = true
		}
		return isIntFloat(initP.X) && isIntFloat(initP.Y) && isIntFloat(curP.X) && isIntFloat(curP.Y) &&
			(initP.Facing == 1 || initP.Facing == -1) && (curP.Facing == 1 || curP.Facing == -1)
	}
	if !validSide(rec.Contact.Male, rec.InitialPose.Male, rec.Pose.Male) ||
		!validSide(rec.Contact.Female, rec.InitialPose.Female, rec.Pose.Female) {
		return false
	}
	reflection := rec.Pose.Male.Facing * rec.InitialPose.Male.Facing
	if rec.Pose.Female.Facing*rec.InitialPose.Female.Facing != reflection ||
		DeltaX(rec.Pose.Male.X, rec.Pose.Female.X) != reflection*DeltaX(rec.InitialPose.Male.X, rec.InitialPose.Female.X) ||
		rec.Pose.Male.Y-rec.Pose.Female.Y != rec.InitialPose.Male.Y-rec.InitialPose.Female.Y {
		return false
	}
	if math.IsNaN(rec.Motion.CX) || math.IsInf(rec.Motion.CX, 0) || rec.Motion.CX < 0 || rec.Motion.CX > 2 ||
		math.IsNaN(rec.Motion.CY) || math.IsInf(rec.Motion.CY, 0) || rec.Motion.CY < 0 || rec.Motion.CY > 2 {
		return false
	}
	if rec.Status != "born" {
		return rec.Baby == nil
	}
	baby := rec.Baby
	if baby == nil {
		return false
	}
	if baby.Name != "" {
		name := baby.Name
		if FishNameError(&name, len(baby.Cells)) != "" {
			return false
		}
	}
	if baby.NameAuto {
		nick := baby.Nick
		if nick == "" {
			nick = "鱼"
		}
		if baby.NameOrdinal < 1 || baby.Name != DefaultFishName(nick, baby.NameOrdinal, len(baby.Cells)) {
			return false
		}
	}
	wantGender := "female"
	if HashString("gender:"+baby.ID)%2 != 0 {
		wantGender = "male"
	}
	if baby.ID != "born:"+rec.ID || baby.Created < rec.Ends || baby.Created != rec.At ||
		len(baby.Parents) != 2 || baby.Parents[0] != rec.Male || baby.Parents[1] != rec.Female ||
		baby.Gender != wantGender || len(baby.Cells) < 2 {
		return false
	}
	cellIDs := make(map[string]bool, len(baby.Cells))
	fc, mc := 0, 0
	for _, c := range baby.Cells {
		if cellIDs[c.ID] {
			return false
		}
		cellIDs[c.ID] = true
		if c.Parent == rec.Male {
			fc++
		} else if c.Parent == rec.Female {
			mc++
		}
	}
	if fc == 0 || mc == 0 || fc != baby.FatherCount || mc != baby.MotherCount ||
		fc+mc != len(baby.Cells) || baby.FatherRemaining < 2 || baby.MotherRemaining < 2 {
		return false
	}
	owner := ChooseOwner(rec, fc, mc, baby.FatherRemaining, baby.MotherRemaining)
	origin := mother
	if owner == rec.Male {
		origin = father
	}
	if baby.Owner != owner || baby.Actor != origin.Actor || baby.Nick != origin.Nick {
		return false
	}
	hasBeforeEye := false
	for _, c := range baby.Cells {
		if IsEyeGlyph(c.Before) {
			hasBeforeEye = true
			break
		}
	}
	eyeID := ""
	if !hasBeforeEye {
		sorted := slices.Clone(baby.Cells)
		slices.SortFunc(sorted, func(a, b BornCell) int { return w.compareID(a.ID, b.ID) })
		eyeID = sorted[HashString("eye-cell:"+baby.ID)%uint32(len(sorted))].ID
	}
	eyeGlyph := EyeGlyphs[HashString("eye-glyph:"+baby.ID)%uint32(len(EyeGlyphs))]
	maleContacts := make(map[string]bool, len(rec.Contact.Male))
	for _, id := range rec.Contact.Male {
		maleContacts[id] = true
	}
	femaleContacts := make(map[string]bool, len(rec.Contact.Female))
	for _, id := range rec.Contact.Female {
		femaleContacts[id] = true
	}
	charCells := make([]*CharCell, len(baby.Cells))
	uniqPos := make(map[FracKey]bool, len(baby.Cells))
	hasAfterEye := false
	for i, c := range baby.Cells {
		okContact := femaleContacts[c.ID]
		if c.Parent == rec.Male {
			okContact = maleContacts[c.ID]
		}
		wantAfter := c.Before
		if c.ID == eyeID {
			wantAfter = eyeGlyph
		}
		if !okContact || !validHexColor.MatchString(c.Color) || c.X < 0 || c.Y < 0 || c.After != wantAfter {
			return false
		}
		if IsEyeGlyph(c.After) {
			hasAfterEye = true
		}
		charCells[i] = &CharCell{ID: c.ID, X: float64(c.X), Y: float64(c.Y)}
		uniqPos[fracKey(float64(c.X), float64(c.Y))] = true
	}
	return len(Components(charCells)) == 1 && len(uniqPos) == len(baby.Cells) && hasAfterEye
}

func InheritedGlyph(cell *CharCell, initial string, breeding map[string]*BreedingRecord) (string, bool) {
	glyph := initial
	for _, ev := range cell.Path {
		if ev.Reason != "birth" {
			continue
		}
		rec := breeding[ev.Birth]
		if rec == nil || rec.Status != "born" || rec.Baby == nil {
			return "", false
		}
		var inherited *BornCell
		for i := range rec.Baby.Cells {
			if rec.Baby.Cells[i].ID == cell.ID {
				inherited = &rec.Baby.Cells[i]
				break
			}
		}
		if inherited == nil || ev.Target != rec.Baby.ID || ev.From != inherited.Parent ||
			ev.Before != glyph || inherited.Before != glyph || ev.After != inherited.After ||
			ev.T != rec.Baby.Created {
			return "", false
		}
		glyph = ev.After
	}
	return glyph, true
}

func FishCatalog(w *BreedingWorld) map[string]*FishOriginInfo {
	entries := make(map[string]*FishOriginInfo)
	for id, entry := range w.ArchivedCatalog {
		cp := entry
		cp.Alive = w.Fishes[id] != nil
		entries[id] = &cp
	}
	for id, entry := range w.Origins {
		cp := entry
		cp.ID = id
		cp.Alive = w.Fishes[id] != nil
		entries[id] = &cp
	}
	for _, rec := range w.Breeding {
		if rec != nil && rec.Status == "born" && rec.Baby != nil {
			b := rec.Baby
			entries[b.ID] = &FishOriginInfo{
				ID: b.ID, Actor: b.Actor, Nick: b.Nick, Name: b.Name,
				NameAuto: b.NameAuto, NameOrdinal: b.NameOrdinal,
				Gender: b.Gender, Created: b.Created, Size: len(b.Cells),
				Parents: slices.Clone(b.Parents), Alive: w.Fishes[b.ID] != nil,
			}
		}
	}
	list := make([]*FishOriginInfo, 0, len(entries))
	for _, entry := range entries {
		if nick, ok := w.Participants[entry.Actor]; ok && nick != "" {
			entry.Nick = nick
		}
		list = append(list, entry)
	}
	slices.SortFunc(list, func(a, b *FishOriginInfo) int {
		if a.Created != b.Created {
			if a.Created < b.Created {
				return -1
			}
			return 1
		}
		return w.compareID(a.ID, b.ID)
	})
	numbers := make(map[string]int)
	for _, entry := range list {
		numbers[entry.Actor]++
		if entry.NameOrdinal > 0 {
			entry.Number = entry.NameOrdinal
		} else {
			entry.Number = numbers[entry.Actor]
		}
	}
	return entries
}

type FamilyNode struct {
	FishOriginInfo
	Generation int `json:"generation"`
	X          int `json:"x"`
	Y          int `json:"y"`
}

type FamilyGroup struct {
	Parents  []string `json:"parents"`
	Children []string `json:"children"`
}

type FamilyTreeLayout struct {
	Nodes       []*FamilyNode `json:"nodes"`
	Families    []FamilyGroup `json:"families"`
	Generations int           `json:"generations"`
	Width       int           `json:"width"`
	Height      int           `json:"height"`
	Error       string        `json:"error,omitempty"`
}

func FamilyTree(catalog map[string]*FishOriginInfo, selected string) FamilyTreeLayout {
	if catalog[selected] == nil {
		return FamilyTreeLayout{Width: 400, Height: 160}
	}
	all := make(map[string]FishOriginInfo, len(catalog))
	links := make(map[string]map[string]bool)
	link := func(a, b string) {
		if links[a] == nil {
			links[a] = make(map[string]bool)
		}
		links[a][b] = true
	}
	for id, entry := range catalog {
		all[id] = *entry
	}
	for _, entry := range catalog {
		for _, parent := range entry.Parents {
			if _, ok := all[parent]; !ok {
				all[parent] = FishOriginInfo{ID: parent, Missing: true}
			}
			link(entry.ID, parent)
			link(parent, entry.ID)
		}
	}
	related := map[string]bool{selected: true}
	queue := []string{selected}
	for i := 0; i < len(queue); i++ {
		for id := range links[queue[i]] {
			if !related[id] {
				related[id] = true
				queue = append(queue, id)
			}
		}
	}
	nodes := make(map[string]*FamilyNode, len(related))
	children := make(map[string][]string)
	degree := make(map[string]int, len(related))
	for id := range related {
		info := all[id]
		nodes[id] = &FamilyNode{FishOriginInfo: info}
		degree[id] = len(info.Parents)
		for _, p := range info.Parents {
			children[p] = append(children[p], id)
		}
	}
	var ready []string
	for id, d := range degree {
		if d == 0 {
			ready = append(ready, id)
		}
	}
	slices.SortFunc(ready, compareFeedingID)
	visited := 0
	for i := 0; i < len(ready); i++ {
		id := ready[i]
		visited++
		for _, child := range children[id] {
			if nodes[id].Generation+1 > nodes[child].Generation {
				nodes[child].Generation = nodes[id].Generation + 1
			}
			degree[child]--
			if degree[child] == 0 {
				ready = append(ready, child)
			}
		}
	}
	if visited != len(nodes) {
		return FamilyTreeLayout{Width: 400, Height: 160, Error: "这份鱼谱包含循环血缘，无法排列家谱。"}
	}
	ancestorOf := func(ancestor, descendant string) bool {
		seen := map[string]bool{ancestor: true}
		pending := []string{ancestor}
		for i := 0; i < len(pending); i++ {
			for _, c := range children[pending[i]] {
				if c == descendant {
					return true
				}
				if !seen[c] {
					seen[c] = true
					pending = append(pending, c)
				}
			}
		}
		return false
	}
	for _, node := range nodes {
		if len(node.Parents) == 2 {
			for i, pid := range node.Parents {
				parent := nodes[pid]
				partner := nodes[node.Parents[1-i]]
				if len(parent.Parents) == 0 && parent.Generation < partner.Generation && !ancestorOf(pid, partner.ID) {
					allWithPartner := true
					for _, childID := range children[pid] {
						if !slices.Contains(nodes[childID].Parents, partner.ID) {
							allWithPartner = false
							break
						}
					}
					if allWithPartner {
						parent.Generation = partner.Generation
					}
				}
			}
		}
	}
	for _, id := range ready {
		for _, child := range children[id] {
			if nodes[id].Generation+1 > nodes[child].Generation {
				nodes[child].Generation = nodes[id].Generation + 1
			}
		}
	}
	maxGen := 0
	for _, node := range nodes {
		if node.Generation > maxGen {
			maxGen = node.Generation
		}
	}
	rows := make([][]*FamilyNode, maxGen+1)
	for _, node := range nodes {
		rows[node.Generation] = append(rows[node.Generation], node)
	}
	maxRow := 0
	for _, row := range rows {
		if len(row) > maxRow {
			maxRow = len(row)
		}
	}
	width := max(420, maxRow*196+48)
	height := len(rows)*156 + 24
	for gen, row := range rows {
		center := func(n *FamilyNode) float64 {
			if len(n.Parents) == 0 {
				return 0
			}
			sum := 0.0
			for _, p := range n.Parents {
				sum += float64(nodes[p].X)
			}
			return sum / float64(len(n.Parents))
		}
		slices.SortFunc(row, func(a, b *FamilyNode) int {
			ca, cb := center(a), center(b)
			if ca != cb {
				if ca < cb {
					return -1
				}
				return 1
			}
			if a.Created != b.Created {
				if a.Created < b.Created {
					return -1
				}
				return 1
			}
			return compareFeedingID(a.ID, b.ID)
		})
		for idx, node := range row {
			node.X = (width-len(row)*196)/2 + idx*196 + 14
			node.Y = gen*156 + 32
		}
	}
	famMap := make(map[string]*FamilyGroup)
	var famOrder []string
	outNodes := make([]*FamilyNode, 0, len(nodes))
	for _, row := range rows {
		for _, node := range row {
			outNodes = append(outNodes, node)
			if len(node.Parents) > 0 {
				rawKey, _ := json.Marshal(node.Parents)
				k := string(rawKey)
				if famMap[k] == nil {
					famMap[k] = &FamilyGroup{Parents: slices.Clone(node.Parents)}
					famOrder = append(famOrder, k)
				}
				famMap[k].Children = append(famMap[k].Children, node.ID)
			}
		}
	}
	families := make([]FamilyGroup, 0, len(famOrder))
	for _, k := range famOrder {
		families = append(families, *famMap[k])
	}
	return FamilyTreeLayout{
		Nodes: outNodes, Families: families, Generations: len(rows), Width: width, Height: height,
	}
}
