package sim

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestMergeClaims(t *testing.T) {
	event := func(reason string, at int64, rank int) PathEvent {
		return PathEvent{ID: reason, Reason: reason, T: at, Rank: rank}
	}
	for _, tc := range []struct{ a, b PathEvent }{
		{event("eat", 1, 1), event("eat", 2, 9)},
		{event("expire", 1, 0), event("eat", 1, 9)},
		{event("eat", 1, 9), event("eat", 1, 1)},
	} {
		if CompareTransition(tc.a, tc.b) <= 0 || CompareTransition(tc.b, tc.a) >= 0 {
			t.Fatalf("incorrect transition order: %+v %+v", tc.a, tc.b)
		}
	}
	a := &CharCell{ID: "c", Path: []PathEvent{event("eat", 1, 9)}}
	for _, reason := range []string{"legendBurn", "ecoDeath"} {
		b := &CharCell{ID: "c", Path: []PathEvent{event(reason, 5, 0)}}
		if ChooseClaim(a, b) != b || ChooseClaim(b, a) != b {
			t.Fatalf("priority %s", reason)
		}
		a = b
	}
}

func mergeFixture(root string, n, start int) *AmbientWorld {
	w := NewAmbientWorld(root, 1000, false)
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("fish-%05d", start+i)
		x, y := float64((i%100)*4), float64(i/100*2+4)
		w.Fishes[id] = &FishState{ID: id, Actor: "alice", Created: 1000, LastFed: 1000, HungerAt: 1000 + DayMS, X: x, Y: y, Facing: 1, PosAt: 1000, Parents: []string{"father", "mother"}}
		w.Ops[id] = &Operation{ID: id, Kind: "fish", Actor: "alice", T: 1000}
		for j := 0; j < 2; j++ {
			w.Cells = append(w.Cells, &CharCell{ID: fmt.Sprintf("%s:%d", id, j), Entity: id, Kind: "fish", X: float64(j), Ch: "o", Path: []PathEvent{}})
		}
	}
	return w
}

func TestMergeScale(t *testing.T) {
	half := 2500
	if testing.Short() {
		half = 250
	}
	a, b := mergeFixture("a", half, 0), mergeFixture("b", half, half)
	a.Ops["fish-00000"].Cost = 15
	b.Ops[fmt.Sprintf("fish-%05d", half)].Cost = 15
	for _, w := range []*AmbientWorld{a, b} {
		id := "scene-" + w.ID
		w.Scenes[id] = &SceneState{ID: id, X: 0, Y: 4, PosAt: 1000}
		w.Cells = append(w.Cells, &CharCell{ID: id + ":0", Kind: "scene", Entity: id, Ch: "S"}, &CharCell{ID: id + ":1", Kind: "scene", Entity: id, X: 1, Ch: "S"})
	}
	if err := MergeWorld(a, b, MergeOptions{Now: 1000, AllowUnsigned: true}); err != nil {
		t.Fatal(err)
	}
	r := ReconcileGeometry(a, 1001)
	if r.Waiting != 0 || r.FishWaiting != 0 || r.FishMoved == 0 {
		t.Fatalf("repair %+v", r)
	}
	wantFish := half * 2
	wantCells := half*4 + 4
	if len(a.Fishes) != wantFish || len(a.Scenes) != 2 || len(a.Cells) != wantCells {
		t.Fatalf("lost creation: fish %d scene %d cells %d", len(a.Fishes), len(a.Scenes), len(a.Cells))
	}
	occupied := map[FracKey]bool{}
	for _, c := range a.Cells {
		var x, y float64
		if c.Kind == "fish" {
			f := a.Fishes[c.Entity]
			x, y = CellPosition(*f, *c)
			if len(f.Parents) != 2 || f.Actor != "alice" {
				t.Fatal("lost origin")
			}
		} else {
			s := a.Scenes[c.Entity]
			x, y = s.X+c.X, s.Y+c.Y
		}
		k := fracKey(x, y)
		if occupied[k] || !WaterAt(&a.Depths, x, y) {
			t.Fatalf("invalid position %s %v", c.ID, k)
		}
		occupied[k] = true
	}
	if a.Wallet("alice") != -10 {
		t.Fatal(a.Wallet("alice"))
	}
	if err := MergeWorld(a, b, MergeOptions{Now: 1001, AllowUnsigned: true}); err != nil {
		t.Fatal(err)
	}
	if a.Wallet("alice") != -10 {
		t.Fatal("duplicate charged")
	}
	a.Ops["alice:hour:1"] = &Operation{ID: "alice:hour:1", Actor: "alice", Kind: "earn"}
	if a.Wallet("alice") != -9 {
		t.Fatal("online earning")
	}
}

func TestMergeFullSea(t *testing.T) {
	w := mergeFixture("full", 2, 0)
	w.Fishes["fish-00001"].X = w.Fishes["fish-00000"].X
	for x, d := range w.Depths {
		for y := 0; y < int(d); y++ {
			w.Cells = append(w.Cells, &CharCell{ID: fmt.Sprintf("food:%d:%d", x, y), Kind: "food", X: float64(x), Y: float64(y)})
		}
	}
	w.Scenes["s"] = &SceneState{ID: "s", X: 0, Y: 4}
	w.Cells = append(w.Cells, &CharCell{ID: "s:0", Kind: "scene", Entity: "s"})
	count := len(w.Cells)
	r := ReconcileGeometry(w, 1001)
	if r.Waiting != 1 || r.FishWaiting != 1 || len(w.Fishes) != 2 || len(w.Scenes) != 1 || len(w.Cells) != count {
		t.Fatalf("full sea: %+v", r)
	}
}

func TestAnnihilationDeadline(t *testing.T) {
	at := int64(1000)
	w := mergeFixture("old", 1, 0)
	w.Ops["fish-00000"].Cost = 2
	cp := &Checkpoint{World: w, At: at, LastOnlineAt: at}
	for _, now := range []int64{at - 1, at + OfflineLifeMS - 1, at + OfflineLifeMS, at + OfflineLifeMS + 1} {
		r := RestoreCheckpoint(cp, now, "new")
		if r.Expired != (now >= at+OfflineLifeMS) || !r.HasExpiresAt || r.ExpiresAt != at+OfflineLifeMS {
			t.Fatalf("deadline: %+v", r)
		}
		if r.Expired {
			if r.World.Fishes["fish-00000"] != nil || r.World.Wallet("alice") != 20 || len(r.World.Fishes) < 2 || len(r.World.Fishes) > 10 {
				t.Fatal("fresh genesis")
			}
		} else if r.World.Fishes["fish-00000"] == nil || r.World.Wallet("alice") != 18 || r.World.Tick != now || w.Tick != at {
			t.Fatal("restore mutated or lost checkpoint")
		}
	}
}

func mergeChat(t *testing.T, root string, n int) *ChatMessage {
	t.Helper()
	s := newLedgerSigner(t)
	var m ChatMessage
	if err := json.Unmarshal(s.envelope(t, "chat", ledgerID(n), ChatBody{Text: "hello", Nick: "alice", T: 1000, Roots: []string{root}}), &m); err != nil {
		t.Fatal(err)
	}
	return &m
}

func TestMergeValidation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		damage func(*AmbientWorld, *AmbientWorld, *MergeOptions)
	}{
		{"protocol", func(a, b *AmbientWorld, o *MergeOptions) { o.Protocol = 2 }},
		{"terrain", func(a, b *AmbientWorld, o *MergeOptions) { b.Depths[3]-- }},
		{"root", func(a, b *AmbientWorld, o *MergeOptions) { b.Roots[a.ID] = a.Roots[a.ID] + 1 }},
		{"ecology", func(a, b *AmbientWorld, o *MergeOptions) { b.Ecology.Version = 9 }},
		{"population", func(a, b *AmbientWorld, o *MergeOptions) { b.Population.IllnessSlot = -1 }},
		{"rocks", func(a, b *AmbientWorld, o *MergeOptions) { b.Rocks["bad"] = &RockRecord{ID: "bad"} }},
		{"life", func(a, b *AmbientWorld, o *MergeOptions) { b.Life = NewLife(-1) }},
		{"legends", func(a, b *AmbientWorld, o *MergeOptions) { b.Legends = NewLegends(-1) }},
		{"genesis", func(a, b *AmbientWorld, o *MergeOptions) {
			for _, op := range InitialLife(b.ID, b.Tick).Ops {
				op.Cost++
				b.Ops[op.ID] = op
				break
			}
		}},
		{"referral", func(a, b *AmbientWorld, o *MergeOptions) { b.Ops["bad"] = &Operation{ID: "bad", Kind: "referral"} }},
		{"chat", func(a, b *AmbientWorld, o *MergeOptions) { b.Chats = map[string]*ChatMessage{"bad": {ID: "bad"}} }},
		{"chatSource", func(a, b *AmbientWorld, o *MergeOptions) { b.ChatSources = map[string]*ChatMessage{"bad": {ID: "bad"}} }},
		{"archives", func(a, b *AmbientWorld, o *MergeOptions) { o.OtherArchives = &ArchiveState{Version: 2} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := mergeFixture(ledgerID(91), 1, 0), mergeFixture(ledgerID(92), 1, 2)
			opts := MergeOptions{Now: 1000, AllowUnsigned: true}
			tc.damage(a, b, &opts)
			if err := MergeWorld(a, b, opts); err == nil {
				t.Fatal("accepted invalid world")
			}
			if len(a.Roots) != 1 || len(a.Fishes) != 1 || len(a.Ops) != 1 {
				t.Fatal("invalid merge mutated destination")
			}
		})
	}
}

func TestMergeLongPartition(t *testing.T) {
	root := ledgerID(91)
	a := mergeFixture(root, 4, 0)
	male, female := "fish-00002", "fish-00003"
	a.Ops[male].Gender, a.Ops[female].Gender = "male", "female"
	b := copyMergeRow(a)
	b.Depths = a.Depths
	a.Tick, b.Tick = 2*HourMS, 2*HourMS
	ca, cb := &CharCell{ID: "food", Kind: "fish", Entity: "fish-00000", Ch: "x", Path: []PathEvent{{ID: "eat:food:0", Reason: "eat", Target: "fish-00000", T: 2 * HourMS, Rank: 2}}},
		&CharCell{ID: "food", Kind: "fish", Entity: "fish-00001", Ch: "x", Path: []PathEvent{{ID: "eat:food:0", Reason: "eat", Target: "fish-00001", T: 2 * HourMS, Rank: 3}}}
	graceA, graceB := int64(5), int64(6)
	ca.EcoGraceAt, cb.EcoGraceAt = &graceA, &graceB
	a.Cells = append(a.Cells, ca)
	b.Cells = append(b.Cells, cb)
	a.Population.Illnesses["fish-00001"] = &IllnessRecord{At: 1000, NextLossAt: 1000 + HourMS, CuredAt: 2 * HourMS}
	b.Population.Illnesses["fish-00001"] = &IllnessRecord{At: 1000, NextLossAt: 1000 + 2*HourMS}
	a.Legends, b.Legends = NewLegends(a.Tick), NewLegends(b.Tick)
	a.Legends.Through[root] = 0
	b.Legends.Through[root] = 0
	// Different completion times for one pair. The earlier certificate
	// wins even when a later pose wins; matching birth events rebase.
	pair := BreedingID(male, female, 1000)
	babyID := "born:" + pair
	gender := "female"
	if HashString("gender:"+babyID)%2 != 0 {
		gender = "male"
	}
	pose := PairPose{Male: BreedingPose{0, 0, 1}, Female: BreedingPose{1, 0, 1}}
	for i, w := range []*AmbientWorld{a, b} {
		at := HourMS + int64(i+1)*1000
		record := &BreedingRecord{ID: pair, Male: male, Female: female, Started: 1000, Ends: 1000 + BreedingTimeMS, Status: "born", At: at, Contact: ContactCellIDs{Male: []string{"birth-a"}, Female: []string{"birth-b"}}, InitialPose: pose, Pose: pose,
			Baby: &BabyOrigin{ID: babyID, Created: at, Actor: "alice", Gender: gender, Parents: []string{male, female}, Owner: male, FatherCount: 1, MotherCount: 1, FatherRemaining: 3, MotherRemaining: 2, Cells: []BornCell{{ID: "birth-a", Parent: male, Before: "o", After: "o", Color: "#abcdef", X: 0}, {ID: "birth-b", Parent: female, Before: "x", After: "x", Color: "#abcdef", X: 1}}}}
		w.Breeding[pair] = record
		w.Fishes[babyID] = &FishState{ID: babyID, Actor: "alice", Created: at, LastFed: at, HungerAt: at + DayMS, X: float64(50 + i), Y: 10, Facing: 1, PosAt: at, Birth: pair, Parents: record.Baby.Parents}
		for _, inh := range record.Baby.Cells {
			x, y := float64(inh.X), float64(inh.Y)
			w.Cells = append(w.Cells, &CharCell{ID: inh.ID, Kind: "fish", Entity: babyID, Ch: inh.After, X: x, Y: y, Path: []PathEvent{{ID: "birth:" + pair + ":" + inh.ID, Reason: "birth", Birth: pair, T: at, Target: babyID, From: inh.Parent, Before: inh.Before, After: inh.After, X: &x, Y: &y}}})
		}
	}
	msg := mergeChat(t, root, 22)
	for _, w := range []*AmbientWorld{a, b} {
		if err := w.AddChat(msg); err != nil {
			t.Fatal(err)
		}
	}
	a.prepareWorkspace()
	if err := MergeWorld(a, b, MergeOptions{Now: a.Tick, AllowUnsigned: true}); err != nil {
		t.Fatal(err)
	}
	if a.workspace != nil || len(a.Chats) != 1 || IllnessOf(a.Population, "fish-00001") != nil {
		t.Fatal("workspace, chat, or illness settlement")
	}
	if f := a.Fishes["fish-00001"]; f.LastFed != 2*HourMS || f.LastMealAt != 2*HourMS || f.HungerAt != 2*HourMS+DayMS {
		t.Fatalf("feeding: %+v", f)
	}
	f := a.Fishes[babyID]
	if f.Created != HourMS+1000 || f.X != 51 || f.LastFed != f.Created || !slices.Equal(f.Parents, []string{"fish-00002", "fish-00003"}) {
		t.Fatalf("birth origin/pose: %+v", f)
	}
	for _, c := range a.Cells {
		switch c.ID {
		case "food":
			if c.Entity != "fish-00001" || *c.EcoGraceAt != 5 {
				t.Fatal("feeding claim/grace")
			}
		case "birth-a", "birth-b":
			if c.Path[0].T != f.Created {
				t.Fatal("birth path")
			}
		}
	}
	if b.Fishes[babyID].Created != HourMS+2000 || b.Cells[len(b.Cells)-1].Path[0].T != HourMS+2000 {
		t.Fatal("remote mutated")
	}
}

func TestMergeArchives(t *testing.T) {
	id := strings.Repeat("a", 64)
	a := &ArchiveState{Version: 1, At: 1, Chunks: map[string]*ArchiveManifest{id: {ID: id, Version: 1, RawSize: 25}}}
	b := &ArchiveState{Version: 1, At: 2, Chunks: map[string]*ArchiveManifest{}}
	result, err := MergeArchiveState(a, b)
	if err != nil || result.At != 2 || len(result.Chunks) != 1 {
		t.Fatalf("archive: %v %v", result, err)
	}
	result.Chunks[id].RawSize = 30
	if a.Chunks[id].RawSize != 25 {
		t.Fatal("archive aliased")
	}
	b.Chunks[id] = &ArchiveManifest{ID: id, Version: 1, RawSize: 26}
	if _, err = MergeArchiveState(a, b); err == nil {
		t.Fatal("overwrote immutable manifest")
	}
	b.Chunks[id].RawSize = 25
	left, right := mergeFixture("a", 1, 0), mergeFixture("b", 1, 1)
	if err = MergeWorld(left, right, MergeOptions{Archives: a, OtherArchives: b, AllowUnsigned: true}); err != nil || a.At != 2 {
		t.Fatal("merge archive", err)
	}
}

func TestAnnihilationResurrection(t *testing.T) {
	oldRoot, newRoot := ledgerID(90), ledgerID(91)
	old := NewAmbientWorld(oldRoot, 1000, false)
	signer := newLedgerSigner(t)
	id := ledgerID(100)
	ledgerApply(t, old, signer, &Operation{ID: id, Kind: "fish", T: 1000, X: 30, Y: 20, Cost: 2, Cells: ledgerDrawing()})
	msg := mergeChat(t, oldRoot, 24)
	if err := old.AddChat(msg); err != nil {
		t.Fatal(err)
	}
	prior := &Checkpoint{World: old, At: old.Tick, LastOnlineAt: old.Tick}
	now := old.Tick + OfflineLifeMS
	live := RestoreCheckpoint(prior, now, newRoot).World
	if live.ChatSources[msg.ID] == nil || live.Scenes[ChatFloor] == nil || len(live.ChatCells) != len(ChatGlyphs(msg.Body.Text)) || len(live.Chats) != 0 {
		t.Fatal("annihilation did not deposit chat")
	}
	histories := map[string]*HistoryCard{}
	// An archive history may include a chat absent from the live peer and
	// prior world; its roots now belong to the returned sea.
	extra := mergeChat(t, oldRoot, 25)
	card := &HistoryCard{Roots: []string{oldRoot}, At: now, ExpiresAt: now, Status: "ended", Chats: map[string]*ChatMessage{msg.ID: msg, extra.ID: extra}, Image: "data:image/png;base64,AA"}
	if err := AcceptHistory(live, histories, card); err != nil {
		t.Fatal(err)
	}
	peer := NewAmbientWorld(oldRoot, 1000, false)
	if err := MergeWorld(live, peer, MergeOptions{Now: now}); err != nil {
		t.Fatal(err)
	}
	recovered, err := RecoverPriorWorld(live, prior, histories, now)
	if err != nil || !recovered {
		t.Fatalf("recover %v %v", recovered, err)
	}
	if live.Fishes[id] == nil || live.Ops[id] == nil || len(live.Chats) != 2 || len(live.ChatSources) != 0 || len(live.ChatCells) != 0 || live.Scenes[ChatFloor] != nil || live.PendingChatGlyphs != 0 || histories[oldRoot].Status != "corrected" || live.Wallet(signer.actor) != 18 {
		t.Fatal("false annihilation not reversed")
	}
	for _, c := range live.Cells {
		if c.Chat != "" {
			t.Fatal("deposited chat survived")
		}
	}
	if prior.World.Fishes[id] == nil || prior.World.Tick != 1000 || card.Status != "ended" {
		t.Fatal("checkpoint/history input mutated")
	}
}

func TestAnnihilationLegacyAndOnlineReturn(t *testing.T) {
	w := mergeFixture("old", 1, 0)
	w.Ecology = nil
	w.Cells = append(w.Cells, &CharCell{ID: "weed", Kind: "seaweed", Created: 500})
	at := w.Tick
	for _, cp := range []*Checkpoint{{World: w, At: at}, {World: w}} {
		r := RestoreCheckpoint(cp, at+OfflineLifeMS-1, "new")
		if r.Expired || r.ExpiresAt != at+OfflineLifeMS || !r.World.Ecology.Legacy || r.World.Cells[len(r.World.Cells)-1].EcoGraceAt == nil || r.World.Travel["fish-00000"].Since != r.World.Tick {
			t.Fatal("legacy restore")
		}
		ret := r.World.Tick
		if RestoreCheckpoint(&Checkpoint{World: r.World, At: ret, LastOnlineAt: ret}, ret+OfflineLifeMS-1, "new").Expired {
			t.Fatal("online return deadline")
		}
	}
	if !RestoreCheckpoint(&Checkpoint{World: w, At: at + OfflineLifeMS - 1, LastOnlineAt: at}, at+OfflineLifeMS, "new").Expired {
		t.Fatal("save while offline extended deadline")
	}
	w.Tick = 0
	r := RestoreCheckpoint(&Checkpoint{World: w}, at, "new")
	if !r.Expired || r.HasExpiresAt {
		t.Fatal("unknown timestamp must expire")
	}
	if RestoreCheckpoint(nil, at, "new").Expired {
		t.Fatal("first launch")
	}
}

func TestMergeGeometryTieAndUproot(t *testing.T) {
	w := mergeFixture("a", 2, 0)
	w.Fishes["fish-00001"].X = 0
	w.Cells = append(w.Cells, &CharCell{ID: "weed", Kind: "seaweed", Entity: "weed", X: 3, Y: 100})
	r := ReconcileGeometry(w, 1001)
	if r.FishMoved != 1 || r.FishWaiting != 0 {
		t.Fatalf("repair: %+v", r)
	}
	// Left candidate intersects the first body; upper one wins the tie.
	if f := w.Fishes["fish-00001"]; f.X != 0 || f.Y != 3 {
		t.Fatalf("incorrect nearest tie: %+v", f)
	}
	c := w.Cells[len(w.Cells)-1]
	if c.Kind != "food" || c.Path[0].Reason != "uproot" || c.Born != 1001 || !WaterAt(&w.Depths, c.X, c.Y) {
		t.Fatal("uproot")
	}
	// Exactly one food revision per corrected cell, as in JS.
	if w.FoodRevision != 1 {
		t.Fatalf("food revision %d", w.FoodRevision)
	}
}

func TestMergeJSONTieOrder(t *testing.T) {
	// JS drawing cells are created with x,y,ch,color before identity.
	a := &CharCell{ID: "fish:0", Payer: "p", Kind: "fish", Entity: "fish", X: 1, Y: 1, Ch: "z", Color: "#abcdef", Path: []PathEvent{}}
	b := *a
	b.X = 2
	b.Ch = "a"
	if ChooseClaim(a, &b) != &b {
		t.Fatal("JS JSON ordinal drawing tie")
	}
	// Expected winner checked against JS chooseClaim for the same proof
	// field order (seed, slot, at, reason, arm, fish, x, y, id, t...).
	slot, at, arm, y := int64(1), int64(100), 1, float64(2)
	legend := func(x float64) PathEvent {
		return PathEvent{ID: "legend-burn:c:s:1", Seed: "s", Slot: &slot, At: &at, T: at, Reason: "legendBurn", LegendReason: "cthulhu", Fish: "f", Arm: &arm, X: &x, Y: &y}
	}
	if CompareTransition(legend(0), legend(1)) <= 0 || CompareTransition(legend(1), legend(2)) >= 0 {
		t.Fatal("JS legend transition hash order")
	}
}

func TestMergeArchiveDependencies(t *testing.T) {
	a, b := mergeFixture("a", 0, 0), mergeFixture("b", 1, 0)
	id := "fish-00000"
	b.Ops[id].Cost = 2
	// The archive store has already loaded the cold operation and ledger
	// summary. Live bodies require the operation to be rehydrated.
	a.ArchivedOps = map[string]*Operation{id: cloneOperation(b.Ops[id])}
	a.ArchivedLedger = map[string]int{"alice": -2}
	if err := MergeWorld(a, b, MergeOptions{AllowUnsigned: true}); err != nil {
		t.Fatal(err)
	}
	if a.Ops[id] == nil || a.Wallet("alice") != 18 {
		t.Fatal("required cold operation missing or double charged")
	}
}

func TestMergeLegendCaptureRelocation(t *testing.T) {
	a, b := mergeFixture("test", 2, 0), mergeFixture("test", 2, 0)
	s := LegendSchedule(a.Roots, "test", 321)
	now := s.Started + 30000
	a.Tick, b.Tick = now, now
	a.Legends, b.Legends = NewLegends(now), NewLegends(now)
	held := "fish-00001"
	event := &LegendEvent{Seed: s.Seed, Slot: s.Slot, At: s.Started, Arms: map[int]*LegendArm{0: {Fish: held, At: s.Started + 21000, X: 0, Y: 4, Pose: BreedingPose{0, 4, 1}, Cells: []string{held + ":0", held + ":1"}}}, Drops: []LegendDrop{}}
	a.Legends.Events[s.ID] = event
	b.Legends.Events[s.ID] = copyMergeRow(event)
	b.Legends.Events[s.ID].Arms[0].MigratedAt = &now
	b.Legends.Events[s.ID].Arms[0].X = 1
	if err := MergeWorld(a, b, MergeOptions{Now: now, AllowUnsigned: true}); err != nil {
		t.Fatal(err)
	}
	if a.Legends.Events[s.ID].Arms[0].X != 1 {
		t.Fatal("capture merge")
	}
	r := ReconcileGeometry(a, now+1)
	if r.FishMoved != 1 || r.FishWaiting != 0 {
		t.Fatalf("capture geometry %+v", r)
	}
	f := a.Fishes[held]
	capture := a.Legends.Events[s.ID].Arms[0]
	if capture.Pose.X != f.X || capture.Pose.Y != f.Y || capture.MigratedAt == nil || *capture.MigratedAt != now+1 {
		t.Fatal("capture pose not retargeted")
	}
	if b.Legends.Events[s.ID].Arms[0].Pose.Y != 4 {
		t.Fatal("remote capture mutated")
	}
}

func TestMergeSingletonAndEmptyScene(t *testing.T) {
	a, b := mergeFixture("a", 1, 0), mergeFixture("b", 0, 0)
	a.Scenes["empty"] = &SceneState{ID: "empty"}
	b.Cells = append(b.Cells, &CharCell{ID: "fish-00000:1", Kind: "burn", Path: []PathEvent{{ID: "burn", T: 2000, Reason: "ecoDeath"}}})
	b.Tick = 2000
	if err := MergeWorld(a, b, MergeOptions{AllowUnsigned: true}); err != nil {
		t.Fatal(err)
	}
	if len(a.Fishes) != 0 || len(a.Scenes) != 0 || len(a.Cells) != 2 || a.Cells[0].Kind != "food" || a.Cells[0].Path[0].Reason != "shed" {
		t.Fatal("did not shed singleton")
	}
}

func TestMergeChatImmutability(t *testing.T) {
	root := ledgerID(95)
	a, b := mergeFixture(root, 0, 0), mergeFixture(root, 0, 0)
	first, second := mergeChat(t, root, 77), mergeChat(t, root, 77)
	if err := a.AddChat(first); err != nil {
		t.Fatal(err)
	}
	if err := b.AddChat(second); err != nil {
		t.Fatal(err)
	}
	if err := MergeWorld(a, b, MergeOptions{}); err == nil {
		t.Fatal("overwrote chat")
	}
	a.Chats, b.Chats = nil, nil
	a.ChatSources = map[string]*ChatMessage{first.ID: first}
	b.ChatSources = map[string]*ChatMessage{second.ID: second}
	if err := MergeWorld(a, b, MergeOptions{}); err == nil {
		t.Fatal("overwrote deposited chat source")
	}
}

func TestAnnihilationGenesisOrderAndLegacyTerrain(t *testing.T) {
	root := "new"
	w := RestoreCheckpoint(nil, 1000, root).World
	initial := InitialLife(root, 1000)
	i := 0
	for x := 0; x < WorldWidth; x++ {
		id := "seaweed:initial:" + root + ":" + itoa(x)
		if initial.Chars[id] != nil {
			if w.Cells[i].ID != id {
				t.Fatal("genesis weed order")
			}
			i++
		}
	}
	for n := 0; n < len(initial.Ops); n++ {
		id := GenesisUUID("initial-fish:" + root + ":" + itoa(n))
		for range initial.Ops[id].Cells {
			if w.Cells[i].Entity != id {
				t.Fatal("genesis fish order")
			}
			i++
		}
	}
	w.TerrainSeed = ""
	w.Roots["older"] = 1
	r := RestoreCheckpoint(&Checkpoint{World: w, LastOnlineAt: 1000}, 2000, "next")
	if r.World.TerrainSeed != "older" || r.World.Depths != MakeTerrain("older", 1).Depths {
		t.Fatal("legacy terrain seed")
	}
}

func TestAnnihilationExplicitEpochTimestamp(t *testing.T) {
	w := NewAmbientWorld("epoch", 0, false)
	r := RestoreCheckpoint(&Checkpoint{World: w, HasTick: true}, OfflineLifeMS-1, "new")
	if r.Expired || !r.HasExpiresAt || r.ExpiresAt != OfflineLifeMS {
		t.Fatal("epoch tick was mistaken for missing")
	}
}

func TestMergeSignedWalletRepayment(t *testing.T) {
	a, b := NewAmbientWorld(ledgerID(98), 1000, false), NewAmbientWorld(ledgerID(99), 1001, false)
	s := newLedgerSigner(t)
	var drawing []DrawingCell
	for x := 0; x < 15; x++ {
		drawing = append(drawing, DrawingCell{X: x, Ch: "o", Color: "#abcdef"})
	}
	for i, w := range []*AmbientWorld{a, b} {
		op := &Operation{ID: ledgerID(100 + i), Kind: "fish", T: w.Tick, X: 30, Y: 20, Cost: 15, Cells: drawing}
		if err := w.Apply(s.sign(t, op), w.Tick); err != nil {
			t.Fatal(err)
		}
		if w.Wallet(s.actor) != 5 {
			t.Fatal("local spending")
		}
	}
	if err := MergeWorld(a, b, MergeOptions{Now: 1001}); err != nil {
		t.Fatal(err)
	}
	if a.Wallet(s.actor) != -10 {
		t.Fatal("duplicated initial credit")
	}
	earn := s.sign(t, &Operation{ID: s.actor + ":hour:1", Kind: "earn", Serial: 1, T: 1001})
	for i := 0; i < 2; i++ {
		if err := a.Apply(earn, 1001); err != nil {
			t.Fatal(err)
		}
	}
	if a.Wallet(s.actor) != -9 {
		t.Fatal("earn cannot repay negative balance")
	}
	if err := a.Apply(s.sign(t, &Operation{ID: ledgerID(110), T: 1001, Kind: "food", Ch: "x", Color: "#abcdef", Cost: 1}), 1001); err == nil {
		t.Fatal("negative balance allowed spending")
	}
}
func TestMergeColdWalletDedupe(t *testing.T) {
	a, b := mergeFixture("a", 0, 0), mergeFixture("b", 0, 0)
	first := &Operation{ID: "first", Actor: "alice", Kind: "fish", Cost: 15}
	second := &Operation{ID: "second", Actor: "alice", Kind: "fish", Cost: 15}
	a.ArchivedOps = map[string]*Operation{first.ID: first}
	b.ArchivedOps = map[string]*Operation{first.ID: first, second.ID: second}
	a.ArchivedLedger, b.ArchivedLedger = map[string]int{"alice": -15}, map[string]int{"alice": -30}
	for i := 0; i < 2; i++ {
		if err := MergeWorld(a, b, MergeOptions{AllowUnsigned: true}); err != nil {
			t.Fatal(err)
		}
	}
	if a.Wallet("alice") != -10 || len(a.ArchivedOps) != 2 {
		t.Fatal("cold archive operation deduplication")
	}
}

func TestMergeCompetingBirthShape(t *testing.T) {
	id := "born:pair"
	early := &BreedingRecord{ID: "pair", Status: "born", At: 10, Baby: &BabyOrigin{ID: id, Created: 10, Cells: []BornCell{{ID: "c", Parent: "mother", Before: "x", After: "o", X: 1, Y: 2}}}}
	late := &BreedingRecord{ID: "pair", Status: "born", At: 20, Baby: &BabyOrigin{ID: id, Created: 20, Cells: []BornCell{{ID: "c", Parent: "mother", Before: "x", After: ".", X: 3, Y: 4}}}}
	x, y := float64(3), float64(4)
	cell := &CharCell{ID: "c", Entity: id, Kind: "fish", Ch: ".", X: x, Y: y, Path: []PathEvent{{ID: "birth:pair:c", T: 20, Reason: "birth", Birth: "pair", Target: id, From: "mother", Before: "x", After: ".", X: &x, Y: &y}}}
	records := map[string]*BreedingRecord{"pair": early}
	if CanonicalBirthPath(cell, records, nil) != cell {
		t.Fatal("rebased shape without competing certificate")
	}
	result := CanonicalBirthPath(cell, records, map[string]*BreedingRecord{"pair": late})
	w := &BreedingWorld{Breeding: records, FeedingWorld: FeedingWorld{Cells: []*CharCell{result}}}
	NormalizeBirthCells(w, nil)
	if result == cell || result.Path[0].T != 10 || result.X != 1 || result.Y != 2 || result.Ch != "o" || cell.Path[0].T != 20 || cell.Ch != "." {
		t.Fatal("alternate birth certificate did not normalize body")
	}
}

func TestMergeHistoryCards(t *testing.T) {
	r1, r2, r3 := ledgerID(51), ledgerID(52), ledgerID(53)
	w := NewAmbientWorld(r3, 1000, false)
	cards := map[string]*HistoryCard{}
	msg := mergeChat(t, r1, 40)
	left := &HistoryCard{Roots: []string{r1}, At: 20, Status: "ended", Image: "data:image/webp;base64,AA", Chats: map[string]*ChatMessage{msg.ID: msg}, ChatCount: 1}
	right := &HistoryCard{Roots: []string{r1, r2}, At: 10, Status: "ended", Image: "data:image/png;base64,BB", ChatCount: 2}
	for _, card := range []*HistoryCard{left, right} {
		if err := AcceptHistory(w, cards, card); err != nil {
			t.Fatal(err)
		}
	}
	c := cards[r1]
	if len(cards) != 1 || len(c.Roots) != 2 || c.At != 20 || c.Image != left.Image || c.ChatCount != 2 || len(c.Chats) != 1 {
		t.Fatal("history union")
	}
	w.Roots[r2] = 1000
	if !ReconcileHistory(w, cards) || c.Status != "corrected" || ReconcileHistory(w, cards) {
		t.Fatal("history correction")
	}
	r4 := ledgerID(54)
	nativeCard := &HistoryCard{Roots: []string{r4}, At: 30, Status: "ended", ChatCount: 1}
	if !ValidHistoryCard(nativeCard) {
		t.Fatal("native imageless history card must be valid")
	}
	if ValidHistoryCard(&HistoryCard{Roots: []string{r4}, At: 30, Status: "ended", Image: "javascript:alert(1)"}) {
		t.Fatal("non-empty invalid image prefix must be rejected")
	}
	if err := AcceptHistory(w, cards, nativeCard); err != nil {
		t.Fatal(err)
	}
	if cards[r4] == nil || cards[r4].Image != "" {
		t.Fatalf("native imageless history card not accepted: %+v", cards[r4])
	}
	// Merging a newer imageless native card over an older legacy card must keep the legacy image.
	newerNative := &HistoryCard{Roots: []string{r1}, At: 50, Status: "ended", ChatCount: 3}
	if err := AcceptHistory(w, cards, newerNative); err != nil {
		t.Fatal(err)
	}
	if cards[r1].Image != left.Image || cards[r1].ChatCount != 3 {
		t.Fatalf("expected legacy image preserved and count updated: %+v", cards[r1])
	}
}

func TestMergeDeathAndLegendPriority(t *testing.T) {
	for _, reason := range []string{"ecoDeath", "ecoDissolve"} {
		for _, at := range []int64{1, 100} {
			a := &CharCell{ID: "c", Path: []PathEvent{{ID: "a", Reason: reason, T: 10}}}
			b := &CharCell{ID: "c", Path: []PathEvent{{ID: "b", Reason: reason, T: at}, {ID: "burn", Reason: "legendBurn", T: at + 1}}}
			if ChooseClaim(a, b) != b || ChooseClaim(b, a) != b {
				t.Fatalf("legend priority after %s at %d", reason, at)
			}
		}
	}
}

func TestMergeSimultaneousBirthJSONOrder(t *testing.T) {
	a := &BreedingRecord{ID: "pair", At: 100, Status: "born", Baby: &BabyOrigin{FatherRemaining: 4, NameOrdinal: 3, NameAuto: true}}
	b := copyMergeRow(a)
	b.Baby.FatherRemaining, b.Baby.NameOrdinal = 5, 2
	for _, pair := range [][2]*BreedingRecord{{a, b}, {b, a}} {
		dst := &BreedingWorld{Breeding: map[string]*BreedingRecord{"pair": pair[0]}}
		other := &BreedingWorld{Breeding: map[string]*BreedingRecord{"pair": pair[1]}}
		MergeBreeding(dst, other, nil)
		if dst.Breeding["pair"].Baby.FatherRemaining != 5 {
			t.Fatal("nameOrdinal incorrectly overrides fatherRemaining")
		}
	}
}

func TestMergeAndAnnihilationRejectInvalidProofsAndOrigins(t *testing.T) {
	for _, recoverPrior := range []bool{false, true} {
		for _, tc := range []struct {
			name   string
			damage func(*testing.T, *AmbientWorld, *AmbientWorld, ledgerSigner, string)
		}{
			{"unsigned op", func(t *testing.T, a, b *AmbientWorld, s ledgerSigner, id string) { b.Ops[id].Proof = nil }},
			{"tampered op", func(t *testing.T, a, b *AmbientWorld, s ledgerSigner, id string) { b.Ops[id].Nick = "tampered" }},
			{"tampered decoded op", func(t *testing.T, a, b *AmbientWorld, s ledgerSigner, id string) {
				op := copyMergeRow(b.Ops[id])
				op.Nick = "tampered"
				b.Ops[id] = op
			}},
			{"signed invalid op", func(t *testing.T, a, b *AmbientWorld, s ledgerSigner, id string) {
				b.Ops[id].Cost = 3
				s.sign(t, b.Ops[id])
			}},
			{"immutable op", func(t *testing.T, a, b *AmbientWorld, s ledgerSigner, id string) {
				op := cloneOperation(b.Ops[id])
				op.Nick = "different"
				if err := a.Apply(s.sign(t, op), a.Tick); err != nil {
					t.Fatal(err)
				}
			}},
			{"orphan fish", func(t *testing.T, a, b *AmbientWorld, s ledgerSigner, id string) { delete(b.Ops, id) }},
			{"forged archived origin", func(t *testing.T, a, b *AmbientWorld, s ledgerSigner, id string) {
				delete(b.Ops, id)
				b.ArchivedCatalog = map[string]FishOriginInfo{id: {ID: id, Actor: s.actor, Created: 1000}}
			}},
			{"changed fish actor", func(t *testing.T, a, b *AmbientWorld, s ledgerSigner, id string) { b.Fishes[id].Actor = "imposter" }},
			{"invalid breeding", func(t *testing.T, a, b *AmbientWorld, s ledgerSigner, id string) {
				b.Breeding["bad"] = &BreedingRecord{ID: "bad", Status: "born", Baby: &BabyOrigin{ID: "born:bad"}}
			}},
			{"forged chat source", func(t *testing.T, a, b *AmbientWorld, s ledgerSigner, id string) {
				m := &ChatMessage{ID: ledgerID(901), Actor: s.actor, Kind: "chat", Body: ChatBody{Text: "forged", Roots: []string{b.ID}, T: 1000}}
				b.ChatSources = map[string]*ChatMessage{m.ID: m}
			}},
			{"tampered chat source", func(t *testing.T, a, b *AmbientWorld, s ledgerSigner, id string) {
				m := mergeChat(t, b.ID, 903)
				m.Body.Text = "tampered"
				b.ChatSources = map[string]*ChatMessage{m.ID: m}
			}},
			{"chat key mismatch", func(t *testing.T, a, b *AmbientWorld, s ledgerSigner, id string) {
				b.Chats = map[string]*ChatMessage{"wrong": mergeChat(t, b.ID, 902)}
			}},
		} {
			t.Run(fmt.Sprintf("recover=%v/%s", recoverPrior, tc.name), func(t *testing.T) {
				root := ledgerID(900)
				a, b := NewAmbientWorld(root, 1000, false), NewAmbientWorld(root, 1000, false)
				s := newLedgerSigner(t)
				id := ledgerID(899)
				ledgerApply(t, b, s, &Operation{ID: id, Kind: "fish", T: 1000, X: 30, Y: 10, Cost: 2, Cells: ledgerDrawing()})
				b.Life = nil // Origin validation must not rely on a story referring to the fish.
				tc.damage(t, a, b, s, id)
				before, err := json.Marshal(a)
				if err != nil {
					t.Fatal(err)
				}
				if recoverPrior {
					recovered, e := RecoverPriorWorld(a, &Checkpoint{World: b}, nil, 1000)
					if recovered || e == nil {
						t.Fatal("invalid prior checkpoint accepted")
					}
				} else if err = MergeWorld(a, b, MergeOptions{Now: 1000}); err == nil {
					t.Fatal("invalid incoming world accepted")
				}
				after, err := json.Marshal(a)
				if err != nil {
					t.Fatal(err)
				}
				if string(before) != string(after) {
					t.Fatal("rejection mutated destination")
				}
			})
		}
	}
}

func TestAnnihilationDepositsArchivedChats(t *testing.T) {
	root := ledgerID(810)
	old := NewAmbientWorld(root, 1000, false)
	hot, cold := mergeChat(t, root, 811), mergeChat(t, root, 812)
	if err := old.AddChat(hot); err != nil {
		t.Fatal(err)
	}
	old.ArchivedChats = map[string]bool{cold.ID: true}
	prior := &Checkpoint{World: old, LastOnlineAt: old.Tick, ArchivedChats: map[string]*ChatMessage{hot.ID: hot, cold.ID: cold}}
	result := RestoreCheckpoint(prior, old.Tick+OfflineLifeMS, ledgerID(813))
	if !result.Expired || len(result.World.ChatSources) != 2 || result.World.ChatSources[cold.ID] == nil || len(result.World.ChatCells) != len(ChatGlyphs(hot.Body.Text))+len(ChatGlyphs(cold.Body.Text)) {
		t.Fatal("archived chat missing from the seabed or duplicated")
	}
}

func TestAnnihilationRecoveryKeepsColdDependenciesAndMeals(t *testing.T) {
	root := ledgerID(820)
	old := NewAmbientWorld(root, 1000, false)
	signer := newLedgerSigner(t)
	id := ledgerID(821)
	ledgerApply(t, old, signer, &Operation{ID: id, Kind: "fish", T: 1000, X: 30, Y: 20, Cost: 2, Cells: ledgerDrawing()})
	fishOp := old.Ops[id]
	delete(old.Ops, id)
	mealOp := signer.sign(t, &Operation{ID: ledgerID(822), Kind: "food", Ch: "o", Color: "#abcdef", T: 2000, Cost: 1})
	mealAt := int64(4000)
	burned := &CharCell{ID: mealOp.ID, Kind: "burn", Path: []PathEvent{{ID: "eat:" + mealOp.ID, Reason: "eat", T: mealAt, Target: id}, {ID: "burn:" + mealOp.ID, Reason: "ecoDissolve", T: 5000}}}
	old.Tick = 6000
	old.ArchivedLedger = map[string]int{signer.actor: -3}
	coldChat := mergeChat(t, root, 823)
	old.ArchivedChats = map[string]bool{coldChat.ID: true}
	chunk := strings.Repeat("b", 64)
	prior := &Checkpoint{World: old, LastOnlineAt: old.Tick, Archives: &ArchiveState{Version: 1, At: old.Tick, Chunks: map[string]*ArchiveManifest{chunk: {ID: chunk, Version: 1, RawSize: 12}}},
		ArchivedChats: map[string]*ChatMessage{coldChat.ID: coldChat}, Archived: &MergeArchiveData{Ops: map[string]*Operation{id: fishOp, mealOp.ID: mealOp}, Chars: map[string]*CharCell{burned.ID: burned}}}
	now := old.Tick + OfflineLifeMS
	live := RestoreCheckpoint(prior, now, ledgerID(824)).World
	peer := NewAmbientWorld(root, 1000, false)
	if err := MergeWorld(live, peer, MergeOptions{Now: now}); err != nil {
		t.Fatal(err)
	}
	if recovered, err := RecoverPriorWorld(live, prior, nil, now); err == nil || recovered {
		t.Fatal("recovering prior archives without target archive directory must fail")
	}
	directory := &ArchiveState{Version: 1, Chunks: map[string]*ArchiveManifest{}}
	recovered, err := RecoverPriorWorld(live, prior, nil, now, directory)
	if err != nil || !recovered {
		t.Fatalf("recovery: %v %v", recovered, err)
	}
	f := live.Fishes[id]
	if f == nil || f.LastFed != mealAt || !f.HasLastMealAt || f.LastMealAt != mealAt {
		t.Fatalf("cold meal lost: %+v", f)
	}
	if live.Ops[id] == nil || live.Wallet(signer.actor) != 17 {
		t.Fatal("cold origin or ledger lost")
	}
	if live.Chats[coldChat.ID] == nil || live.ChatSources[coldChat.ID] != nil {
		t.Fatal("archived chat not restored")
	}
	if directory.Chunks[chunk] == nil {
		t.Fatal("archive manifest lost")
	}
	if old.Fishes[id].LastFed == mealAt || old.Ops[id] != nil {
		t.Fatal("prior checkpoint mutated")
	}
}
