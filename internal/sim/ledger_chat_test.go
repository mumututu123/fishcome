package sim

import (
	"bytes"
	"crypto/ecdsa"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	fishcrypto "fishcome/internal/crypto"
)

const ledgerRoot = "10000000-0000-4000-8000-000000000001"

type ledgerSigner struct {
	key   *ecdsa.PrivateKey
	pub   fishcrypto.JWK
	actor string
}

func newLedgerSigner(t *testing.T) ledgerSigner {
	t.Helper()
	pub, _, key, err := fishcrypto.GenerateKeyJWK()
	if err != nil {
		t.Fatal(err)
	}
	actor, err := fishcrypto.ActorID(pub)
	if err != nil {
		t.Fatal(err)
	}
	return ledgerSigner{key, pub, actor}
}

func ledgerJSON(t *testing.T, v any) []byte {
	t.Helper()
	var buf bytes.Buffer
	e := json.NewEncoder(&buf)
	e.SetEscapeHTML(false)
	if err := e.Encode(v); err != nil {
		t.Fatal(err)
	}
	return bytes.TrimSpace(buf.Bytes())
}

func (s ledgerSigner) envelope(t *testing.T, kind, id string, body any) []byte {
	t.Helper()
	row := struct {
		ID    string         `json:"id"`
		Kind  string         `json:"kind"`
		From  string         `json:"from"`
		Actor string         `json:"actor"`
		Key   fishcrypto.JWK `json:"key"`
		Body  any            `json:"body"`
	}{id, kind, s.actor[:16] + "-node", s.actor, s.pub, body}
	raw := ledgerJSON(t, row)
	sig, err := fishcrypto.SignRaw(s.key, raw)
	if err != nil {
		t.Fatal(err)
	}
	return append(raw[:len(raw)-1], []byte(`,"signature":"`+base64.StdEncoding.EncodeToString(sig)+`"}`)...)
}

func (s ledgerSigner) sign(t *testing.T, op *Operation) *Operation {
	t.Helper()
	op.Actor = s.actor
	op.Proof = nil
	op.Proof = s.envelope(t, "op", ledgerID(999), op)
	return op
}

func ledgerID(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }
func ledgerWorld() *AmbientWorld {
	w := NewAmbientWorld(ledgerRoot, 1000, false)
	w.Depths = flatDepths()
	return w
}
func ledgerDrawing() []DrawingCell {
	return []DrawingCell{{X: 0, Y: 0, Ch: "<", Color: "#123ABC"}, {X: 1, Y: 0, Ch: "鱼", Color: "#123abc"}}
}
func ledgerApply(t *testing.T, w *AmbientWorld, s ledgerSigner, op *Operation) {
	t.Helper()
	if err := w.Apply(s.sign(t, op), 1000); err != nil {
		t.Fatal(err)
	}
}

func TestLedgerValidation(t *testing.T) {
	for _, ch := range []string{"<", "鱼", "𠮷", "。", "Ａ"} {
		if !ValidGlyph(ch) {
			t.Errorf("rejected %q", ch)
		}
	}
	for _, ch := range []string{"", " ", "é", "e\u0301", "👩‍🚀", "ab"} {
		if ValidGlyph(ch) {
			t.Errorf("accepted %q", ch)
		}
	}
	name := "𠮷鱼"
	if FishNameError(&name, 2) != "" || FishNameError(&name, 1) == "" || FishNameError(nil, 1) != "" {
		t.Fatal("fish names count code points")
	}
	name = "\ufeff鱼"
	if FishNameError(&name, 2) == "" {
		t.Fatal("JS trim")
	}
	d := ledgerDrawing()
	if e := ValidateDrawing(d, "fish", 2); e != "" {
		t.Fatal(e)
	}
	d[1].Y = 1
	if e := ValidateDrawing(d, "scene", 2); e != "" {
		t.Fatal(e)
	}
	d[1].X = 3
	if ValidateDrawing(d, "scene", 2) == "" {
		t.Fatal("disconnected drawing")
	}
	d[1].X = 20
	if ValidateDrawing(d, "scene", 20) == "" {
		t.Fatal("out of drawing bounds")
	}
	for _, kind := range []string{"fishEdit", "editFish", "refund"} {
		if ValidateOperation(&Operation{ID: ledgerID(1), Kind: kind}, nil, 1000) == "" {
			t.Fatal(kind)
		}
	}
	if ValidateOperation(&Operation{ID: ledgerID(1), Kind: "fish", Cost: 1, Cells: ledgerDrawing()}, nil, 1000) == "" {
		t.Fatal("mismatched cost")
	}
}

func TestLedgerProofAndWallet(t *testing.T) {
	w, s := ledgerWorld(), newLedgerSigner(t)
	if w.Wallet(s.actor) != 20 {
		t.Fatal("initial quota")
	}
	earn := &Operation{ID: s.actor + ":hour:1", Kind: "earn", Serial: 1, T: 1000}
	s.sign(t, earn)
	if err := VerifyOperationProof(earn); err != nil {
		t.Fatal(err)
	}
	earn.Serial = 2
	if VerifyOperationProof(earn) == nil || ValidateOperation(earn, w.Roots, 1000) == "" {
		t.Fatal("tampered earn")
	}
	earn.Serial = 1
	earn.RegisteredAt = 1
	if VerifyOperationProof(earn) == nil {
		t.Fatal("changed operation field accepted")
	}
	earn.RegisteredAt = 0
	unsigned := *earn
	unsigned.Proof = nil
	if w.Apply(&unsigned, 1000) == nil {
		t.Fatal("unsigned accepted")
	}
	if err := w.Apply(earn, 1000); err != nil {
		t.Fatal(err)
	}
	if err := w.Apply(earn, 1000); err != nil || w.Wallet(s.actor) != 21 {
		t.Fatal("earn duplicate", err)
	}
	w.ArchivedLedger = map[string]int{s.actor: -30}
	w.ArchivedOps = map[string]*Operation{earn.ID: earn}
	if w.Wallet(s.actor) != -10 {
		t.Fatal("archive overlap must be counted only once")
	}
	if w.Apply(s.sign(t, &Operation{ID: ledgerID(2), Kind: "food", T: 1000, Cost: 1, Ch: "a", Color: "#abcdef"}), 1000) == nil {
		t.Fatal("overspent")
	}
	ledgerApply(t, w, s, &Operation{ID: s.actor + ":hour:2", Kind: "earn", Serial: 2, T: 1000})
	if w.Wallet(s.actor) != -9 {
		t.Fatal("earn allowed with negative balance")
	}
	gen := InitialLife(ledgerRoot, 1000)
	for _, op := range gen.Ops {
		if err := VerifyOperationProof(op, w.Roots); err != nil {
			t.Fatal(err)
		}
		if err := w.Apply(op, 1000); err != nil {
			t.Fatal(err)
		}
		tampered := *op
		tampered.X++
		if VerifyOperationProof(&tampered, w.Roots) == nil {
			t.Fatal("tampered genesis")
		}
	}
}

func TestLedgerReferral(t *testing.T) {
	w, s := ledgerWorld(), newLedgerSigner(t)
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	invB, err := EncodeInvite("http://127.0.0.1:39241", b)
	if err != nil {
		t.Fatal(err)
	}
	invA, err := EncodeInvite("http://127.0.0.1:39241", a)
	if err != nil {
		t.Fatal(err)
	}
	invLegacy, err := EncodeInvite("http://127.0.0.1:39241", "")
	if err != nil {
		t.Fatal(err)
	}
	if u, actor, err := InviteDetails(invB); err != nil || u != "http://127.0.0.1:39241" || actor != b {
		t.Fatalf("invite details %q %q %v", u, actor, err)
	}
	if u, actor, err := InviteDetails(invLegacy); err != nil || u != "http://127.0.0.1:39241" || actor != "" {
		t.Fatalf("legacy invite %q %q %v", u, actor, err)
	}
	invIPv6, err := EncodeInvite("http://[2001:0db8:0:0:0:0:0:1]:39241", b)
	if err != nil {
		t.Fatal(err)
	}
	if u, actor, err := InviteDetails(invIPv6); err != nil || u != "http://[2001:db8::1]:39241" || actor != b {
		t.Fatalf("IPv6 invite canonicalization mismatch: %q %q %v", u, actor, err)
	}
	op := &Operation{ID: s.actor + ":referral", Actor: s.actor, Kind: "referral", T: 1000, Roots: []string{ledgerRoot}, Inviter: b, RegisteredAt: 100, Invitation: invB}
	// Corrupted checksum and mismatched inviter must be rejected and not credit +10.
	badChecksum := *op
	badChecksum.Invitation = invB[:len(invB)-2]
	if VerifyReferral(&badChecksum) || w.Apply(s.sign(t, &badChecksum), 1000) == nil || w.Wallet(b) != 20 {
		t.Fatal("corrupted invite accepted")
	}
	incomplete := *op
	incomplete.Invitation = "YL1.test"
	if VerifyReferral(&incomplete) || w.Apply(s.sign(t, &incomplete), 1000) == nil || w.Wallet(b) != 20 {
		t.Fatal("incomplete invite accepted")
	}
	mismatch := *op
	mismatch.Inviter = a
	if VerifyReferral(&mismatch) || w.Apply(s.sign(t, &mismatch), 1000) == nil || w.Wallet(a) != 20 {
		t.Fatal("mismatched inviter accepted")
	}
	// Legacy URL-only invite without embedded actor remains valid for any inviter.
	legacyOp := *op
	legacyOp.Invitation = invLegacy
	if !VerifyReferral(&legacyOp) {
		t.Fatal("legacy invite rejected")
	}
	ledgerApply(t, w, s, op)
	if w.Wallet(b) != 30 || w.Wallet(s.actor) != 20 {
		t.Fatal("reward only inviter")
	}
	other := *op
	other.Inviter = a
	other.Invitation = invA
	ledgerApply(t, w, s, &other)
	if w.Wallet(a) != 30 || w.Wallet(b) != 20 || ChooseReferral(op, &other) != &other || ChooseReferral(&other, op) != &other {
		t.Fatal("canonical referral tie-break")
	}
	ledgerApply(t, w, s, op)
	if w.Wallet(a) != 30 || w.Wallet(b) != 20 {
		t.Fatal("duplicate reward")
	}
	other.Inviter = s.actor
	if ReferralError(&other) == "" {
		t.Fatal("self referral")
	}
	early := *op
	early.T--
	if ChooseReferral(op, &early) != &early {
		t.Fatal("first claim wins")
	}
	invite := *op
	invite.Invitation = invLegacy
	wantTie := op
	if compareFeedingID(invLegacy, invB) < 0 {
		wantTie = &invite
	}
	if ChooseReferral(op, &invite) != wantTie {
		t.Fatal("invitation tie-break")
	}
	archived := ledgerWorld()
	archived.ArchivedOps = map[string]*Operation{op.ID: op}
	archived.ArchivedLedger = map[string]int{b: 10}
	other.Inviter = a
	other.Invitation = invA
	ledgerApply(t, archived, s, &other)
	if archived.Wallet(a) != 30 || archived.Wallet(b) != 20 {
		t.Fatal("archived referral replacement must reverse the old reward")
	}
}

func TestLedgerBrowserProofShape(t *testing.T) {
	// These are real browser-shaped envelopes, not Go-ordered JSON. The key
	// includes the WebCrypto ext/key_ops members and the glyph needs no HTML
	// escaping in JSON.stringify.
	cmd := exec.Command("node", "--input-type=module", "-e", `
const utf8 = new TextEncoder(), curve = {name:'ECDSA',namedCurve:'P-256'}, algorithm = {name:'ECDSA',hash:'SHA-256'};
const actorId = async jwk => Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256', utf8.encode(jwk.crv+':'+jwk.x+':'+jwk.y))), b=>b.toString(16).padStart(2,'0')).join('');
async function signer({secret}) {
  const key = await crypto.subtle.importKey('jwk',secret,curve,false,['sign']);
  return async value => btoa(String.fromCharCode(...new Uint8Array(await crypto.subtle.sign(algorithm,key,utf8.encode(JSON.stringify(value))))));
}
const keypair=await crypto.subtle.generateKey({name:'ECDSA',namedCurve:'P-256'},true,['sign','verify']);
const key=await crypto.subtle.exportKey('jwk',keypair.publicKey), secret=await crypto.subtle.exportKey('jwk',keypair.privateKey);
const actor=await actorId(key), sign=await signer({secret});
const envelope=async(kind,body)=>{const m={id:crypto.randomUUID(),kind,from:actor.slice(0,16)+'-node',actor,key,body};return {...m,signature:await sign(m)}};
const roots=['10000000-0000-4000-8000-000000000001'];
const op={id:crypto.randomUUID(),actor,nick:'鱼 <>&',t:1000,roots,cost:2,kind:'fish',x:3,y:4,cells:[{x:0,y:0,ch:'<',color:'#abcdef'},{x:1,y:0,ch:'鱼',color:'#abcdef'}]};
const signed=async body=>({...body,proof:await envelope('op',body)});
const invalid=[];
for(const change of [{name:''},{gender:''},{genesis:''},{cost:null},{x:null},{t:null},{actor:null}]){
  invalid.push(await signed({...op,id:crypto.randomUUID(),...change}));
}
const missing={...op,id:crypto.randomUUID()};delete missing.x;invalid.push(await signed(missing));
const chat=await envelope('chat',{nick:'鱼 <>&',text:'𠮷 👩‍🚀',t:1000,roots});
const surrogateChat=await envelope('chat',{nick:'鱼',text:'A\ud800B <>&',t:1000,roots});
const badChat=await envelope('chat',{nick:null,text:'x',t:null,roots});
const altered={...op,proof:await envelope('op',op)};altered.nick='changed';
console.log(JSON.stringify({valid:await signed(op),invalid,chat,surrogateChat,badChat,altered}));
`)
	cmd.Dir = "../.."
	raw, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("Node %v: %s", err, raw)
	}
	var records struct {
		Valid         json.RawMessage
		Invalid       []json.RawMessage
		Chat          json.RawMessage
		SurrogateChat json.RawMessage
		BadChat       json.RawMessage
		Altered       json.RawMessage
	}
	if err := json.Unmarshal(raw, &records); err != nil {
		t.Fatal(err)
	}
	w := ledgerWorld()
	var op Operation
	if err := json.Unmarshal(records.Valid, &op); err != nil {
		t.Fatal(err)
	}
	if err := w.Apply(&op, 1000); err != nil {
		t.Fatal("browser op", err)
	}
	if w.Fishes[op.ID].Nick != "鱼 <>&" || w.Cells[0].Ch != "<" {
		t.Fatal("browser op body")
	}
	// An envelope can also be decoded first, then attached to its body.
	var proof struct {
		Body json.RawMessage `json:"body"`
	}
	if err := json.Unmarshal(op.Proof, &proof); err != nil {
		t.Fatal(err)
	}
	var body Operation
	if err := json.Unmarshal(proof.Body, &body); err != nil {
		t.Fatal(err)
	}
	body.Proof = op.Proof
	if err := VerifyOperationProof(&body); err != nil {
		t.Fatal("detached signed body", err)
	}
	// Re-serializing through default Go json.Marshal escapes '<', '>', '&' to
	// \u003c/\u003e/\u0026; verification must still match JS JSON.stringify.
	escapedOpRaw, err := json.Marshal(op)
	if err != nil || !strings.Contains(string(escapedOpRaw), `\u003c`) {
		t.Fatalf("expected HTML-escaped op JSON, got err=%v", err)
	}
	var escapedOp Operation
	if err := json.Unmarshal(escapedOpRaw, &escapedOp); err != nil {
		t.Fatal(err)
	}
	if err := VerifyOperationProof(&escapedOp); err != nil {
		t.Fatal("HTML-escaped browser op proof failed:", err)
	}
	for i, raw := range append(records.Invalid, records.Altered) {
		var invalid Operation
		if json.Unmarshal(raw, &invalid) == nil && w.Apply(&invalid, 1000) == nil {
			t.Fatalf("invalid browser operation %d accepted", i)
		}
	}
	var chat ChatMessage
	if err := json.Unmarshal(records.Chat, &chat); err != nil {
		t.Fatal(err)
	}
	escapedChatRaw, err := json.Marshal(chat)
	if err != nil || !strings.Contains(string(escapedChatRaw), `\u003c`) {
		t.Fatalf("expected HTML-escaped chat JSON, got err=%v", err)
	}
	var escapedChat ChatMessage
	if err := json.Unmarshal(escapedChatRaw, &escapedChat); err != nil {
		t.Fatal(err)
	}
	if err := VerifyChatProof(&escapedChat); err != nil {
		t.Fatal("HTML-escaped browser chat proof failed:", err)
	}
	if err := w.AddChat(&chat); err != nil {
		t.Fatal("browser chat", err)
	}
	var surChat ChatMessage
	if err := json.Unmarshal(records.SurrogateChat, &surChat); err != nil {
		t.Fatal(err)
	}
	if err := VerifyChatProof(&surChat); err != nil {
		t.Fatal("lone surrogate browser chat proof failed:", err)
	}
	var badChat ChatMessage
	if json.Unmarshal(records.BadChat, &badChat) == nil && w.AddChat(&badChat) == nil {
		t.Fatal("null chat fields accepted")
	}
}

func TestLedgerFishAndFood(t *testing.T) {
	w, s := ledgerWorld(), newLedgerSigner(t)
	w.prepareWorkspace()
	op := &Operation{ID: ledgerID(1), Kind: "fish", Nick: "玩家", Gender: "female", Name: "小鱼", T: 1000, X: 999, Y: 0, Cells: ledgerDrawing(), Cost: 2}
	ledgerApply(t, w, s, op)
	if w.workspace != nil || w.Fishes[op.ID] == nil || w.Travel[op.ID].Since != 1000 || w.Participants[s.actor] != "玩家" || w.Life.Stories["arrive:"+op.ID] == nil || w.Wallet(s.actor) != 18 {
		t.Fatal("fish state")
	}
	food := &Operation{ID: ledgerID(2), Kind: "food", Ch: "乐", Color: "#abcdef", T: 1000, Cost: 1, X: 0}
	if w.Apply(s.sign(t, food), 1000) == nil {
		t.Fatal("surface occupied by wrapped fish")
	}
	food.X = 2
	ledgerApply(t, w, s, food)
	if w.Wallet(s.actor) != 17 || w.Cells[2].Kind != "food" || w.Cells[2].Born != 1000 {
		t.Fatal("food state")
	}
	food.ID = ledgerID(3)
	ledgerApply(t, w, s, food) // JS surfaceBlocked does not consider other food.
}

func TestSceneryOperations(t *testing.T) {
	w, s := ledgerWorld(), newLedgerSigner(t)
	scene := &Operation{ID: ledgerID(1), Kind: "scene", T: 1000, X: 40, Y: 10, Cells: ledgerDrawing(), Cost: 2}
	ledgerApply(t, w, s, scene)
	if w.SceneryCount() != 2 {
		t.Fatal("monument plus player scene")
	}
	move := &Operation{ID: ledgerID(2), Kind: "sceneMove", Scene: scene.ID, X: 41, Y: 10, T: 1000}
	w.prepareWorkspace()
	ledgerApply(t, w, s, move)
	if w.workspace != nil || w.Scenes[scene.ID].X != 41 {
		t.Fatal("move overlaps own old cells")
	}
	rotate := &Operation{ID: ledgerID(3), Kind: "sceneRotate", Scene: scene.ID, T: 1001}
	ledgerApply(t, w, s, rotate)
	if w.Cells[1].X != 0 || w.Cells[1].Y != 1 || w.Cells[1].EditAt != 1001 || w.Scenes[scene.ID].PoseID != rotate.ID {
		t.Fatal("rotation")
	}
	grow := &Operation{ID: ledgerID(4), Kind: "sceneScale", Scene: scene.ID, Factor: 2, Cost: 5, T: 1002}
	if w.Apply(s.sign(t, grow), 1002) == nil || len(w.Cells) != 2 {
		t.Fatal("wrong grow cost")
	}
	grow.Cost = 6
	ledgerApply(t, w, s, grow)
	if len(w.Cells) != 8 || w.Wallet(s.actor) != 12 {
		t.Fatal("grow")
	}
	shrink := &Operation{ID: ledgerID(5), Kind: "sceneScale", Scene: scene.ID, Factor: .5, T: 1003}
	ledgerApply(t, w, s, shrink)
	for _, c := range w.Cells[2:] {
		if c.Kind != "burn" || c.Path[len(c.Path)-1].Reason != "delete" {
			t.Fatal("shrink must burn dropped cells")
		}
	}
	edit := &Operation{ID: ledgerID(6), Kind: "sceneEdit", Scene: scene.ID, Cell: scene.ID + ":0", Ch: "木", Color: "#FF0000", T: 1004}
	ledgerApply(t, w, s, edit)
	if w.Cells[0].Ch != "木" || w.Cells[0].EditAt != 1004 {
		t.Fatal("edit")
	}
	ledgerApply(t, w, s, &Operation{ID: ledgerID(7), Kind: "sceneDelete", Scene: scene.ID, T: 1005})
	if w.Scenes[scene.ID] != nil || w.Wallet(s.actor) != 12 || w.SceneryCount() != 1 {
		t.Fatal("delete without refund")
	}
	for _, c := range w.Cells {
		if c.Kind != "burn" {
			t.Fatal("not burned")
		}
	}
}

func TestSceneryCollisionsAndFixedFloor(t *testing.T) {
	w, s := ledgerWorld(), newLedgerSigner(t)
	w.Fishes["f"] = &FishState{ID: "f", X: 20, Y: 20, Facing: 1}
	w.Cells = []*CharCell{{ID: "f:0", Kind: "fish", Entity: "f"}, {ID: "weed", Kind: "seaweed", X: 30, Y: 20}}
	w.Rocks["r"] = &RockRecord{ID: "r", X: 40, Y: 20}
	w.Population.Predators["p"] = &PredatorState{ID: "p", X: 60, Y: 20, Facing: 1}
	scene := &Operation{ID: ledgerID(1), Kind: "scene", T: 1000, Cells: ledgerDrawing(), Cost: 2}
	for _, p := range [][2]int{{20, 20}, {30, 20}, {40, 20}, {60, 20}, {50, -1}, {50, 100}} {
		scene.X, scene.Y = p[0], p[1]
		if w.Apply(s.sign(t, scene), 1000) == nil {
			t.Fatalf("collision %v", p)
		}
	}
	scene.X, scene.Y = 50, 20
	ledgerApply(t, w, s, scene)
	d := *scene
	d.ID = ledgerID(2)
	if w.Apply(s.sign(t, &d), 1000) == nil {
		t.Fatal("scene collision")
	}
	move := &Operation{ID: ledgerID(3), Kind: "sceneMove", Scene: scene.ID, X: 30, Y: 20, T: 1000}
	if w.Apply(s.sign(t, move), 1000) == nil {
		t.Fatal("move onto seaweed")
	}
	w.Cells = append(w.Cells, &CharCell{ID: "rotate-grow-rock", Kind: "seaweed", X: 50, Y: 21})
	for _, bad := range []*Operation{
		{ID: ledgerID(4), Kind: "sceneRotate", Scene: scene.ID, T: 1000},
		{ID: ledgerID(5), Kind: "sceneScale", Scene: scene.ID, Factor: 2, Cost: 6, T: 1000},
		{ID: ledgerID(6), Kind: "sceneScale", Scene: scene.ID, Factor: 3, T: 1000},
		{ID: ledgerID(7), Kind: "sceneEdit", Scene: scene.ID, Cell: "f:0", Ch: "a", Color: "#abcdef", T: 1000},
	} {
		if w.Apply(s.sign(t, bad), 1000) == nil {
			t.Fatalf("invalid %s", bad.Kind)
		}
	}
	if w.Scenes[scene.ID].X != 50 || w.Scenes[scene.ID].PoseID != scene.ID || w.Wallet(s.actor) != 18 {
		t.Fatal("failed transform must not change world")
	}
	w.Scenes[ChatFloor] = &SceneState{ID: ChatFloor, Fixed: true}
	for i, kind := range []string{"sceneMove", "sceneRotate", "sceneScale", "sceneEdit", "sceneDelete"} {
		op := &Operation{ID: ledgerID(10 + i), Kind: kind, Scene: ChatFloor, T: 1000}
		if err := w.Apply(s.sign(t, op), 1000); err == nil || err.Error() != "海底聊天记忆已固化，不能编辑、搬动或删除" {
			t.Fatalf("%s: %v", kind, err)
		}
	}
	// Even a sparse legacy scene can span more than half the circumference.
	w.Cells = append(w.Cells, &CharCell{ID: "wide", Kind: "scene", Entity: scene.ID, X: 500})
	grow := &Operation{ID: ledgerID(20), Kind: "sceneScale", Scene: scene.ID, Factor: 2, Cost: 9, T: 1000}
	if err := w.Apply(s.sign(t, grow), 1000); err == nil || err.Error() != "造景跨越整圈后会重叠，不能继续放大" {
		t.Fatal(err)
	}
}

func TestChatGlyphsAndNodeParity(t *testing.T) {
	str := "A 汉 𠮷 e\u0301 👨‍👩‍👧‍👦 👩‍🚀 क्षA क्त्ष क\u094d\u200cष\n\u200b\ufeff"
	want := []string{"A", "汉", "𠮷", "e\u0301", "👨‍👩‍👧‍👦", "👩‍🚀", "क्ष", "A", "क्त्ष", "क\u094d\u200c", "ष"}
	if got := ChatGlyphs(str); !reflect.DeepEqual(got, want) {
		t.Fatalf("glyphs %q", got)
	}
	w := ledgerWorld()
	msg := &ChatMessage{ID: ledgerID(1), Kind: "chat", Actor: "old", Body: ChatBody{Text: str, Nick: "旧", T: 1000, Roots: []string{ledgerRoot}}}
	second := *msg
	second.ID = ledgerID(2)
	second.Body.Text = "B鱼"
	sources := map[string]*ChatMessage{second.ID: &second, msg.ID: msg}
	for x := range w.Depths {
		w.Depths[x] = uint8(80 + x%21)
	}
	first := BuildChatFloor(sources, &w.Depths, nil).Chars["chat:"+msg.ID+":0"]
	occupied := map[FracKey]bool{fracKey(first.X, first.Y): true}
	input := struct {
		Sources  map[string]*ChatMessage `json:"sources"`
		Depths   [WorldWidth]uint8       `json:"depths"`
		Occupied string                  `json:"occupied"`
	}{sources, w.Depths, fmt.Sprintf("%g,%g", first.X, first.Y)}
	cmd := exec.Command("node", "--input-type=module", "-e", `
import {chatGlyphs,buildChatFloor} from './www/chat.js';
import {hash} from './www/world-hash.js';
const input=JSON.parse(process.argv[1]);
const first=Object.values(input.sources).find(m=>m.id.endsWith('1'));
console.log(JSON.stringify({glyphs:chatGlyphs(first.body.text).map(g=>g.ch),result:buildChatFloor(input.sources,{width:1000,depth:101,floorAt:x=>input.depths[x]},new Set([input.occupied]),hash)}));
`, string(ledgerJSON(t, input)))
	cmd.Dir = "../.."
	raw, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("Node: %v %s", err, raw)
	}
	var js struct {
		Glyphs []string
		Result ChatFloorResult
	}
	if err = json.Unmarshal(raw, &js); err != nil {
		t.Fatal(err)
	}
	got := BuildChatFloor(sources, &w.Depths, occupied)
	if !reflect.DeepEqual(js.Glyphs, want) || !reflect.DeepEqual(js.Result, got) {
		t.Fatalf("JS placement differs: %+v / %+v", js.Result, got)
	}
	for _, c := range got.Chars {
		if occupied[fracKey(c.X, c.Y)] {
			t.Fatal("occupied")
		}
	}
}

func TestChatAcceptanceAndReconcile(t *testing.T) {
	w, s := ledgerWorld(), newLedgerSigner(t)
	body := ChatBody{Text: "鱼 👩‍🚀", Nick: "  名  ", T: 1000, Roots: []string{ledgerRoot}}
	var msg ChatMessage
	if err := json.Unmarshal(s.envelope(t, "chat", ledgerID(1), body), &msg); err != nil {
		t.Fatal(err)
	}
	if !ValidChatMessage(&msg) || VerifyChatProof(&msg) != nil {
		t.Fatal("valid chat rejected")
	}
	if err := w.AddChat(&msg); err != nil {
		t.Fatal(err)
	}
	if err := w.AddChat(&msg); err != nil || len(w.Chats) != 1 || w.Participants[s.actor] != "名" {
		t.Fatal("duplicate", err)
	}
	tampered := msg
	tampered.Body.Text = "other"
	if VerifyChatProof(&tampered) == nil || w.AddChat(&tampered) == nil {
		t.Fatal("overwriting chat")
	}
	other := body
	other.Text = "不同内容"
	var conflict ChatMessage
	if err := json.Unmarshal(s.envelope(t, "chat", msg.ID, other), &conflict); err != nil {
		t.Fatal(err)
	}
	if err := w.AddChat(&conflict); err == nil || err.Error() != "已有聊天记录不可覆盖" {
		t.Fatal("valid conflicting signature", err)
	}
	other.Roots = []string{ledgerID(99)}
	var outside ChatMessage
	if err := json.Unmarshal(s.envelope(t, "chat", ledgerID(99), other), &outside); err != nil {
		t.Fatal(err)
	}
	if w.AddChat(&outside) == nil {
		t.Fatal("chat outside roots")
	}
	if ValidChatMessage(&ChatMessage{ID: ledgerID(2), Kind: "chat", Actor: "a", Body: ChatBody{Text: strings.Repeat("𠮷", 81), Roots: []string{ledgerRoot}}}) {
		t.Fatal("chat length is UTF-16 units")
	}
	if len(w.Cells) != 0 {
		t.Fatal("live chats must not sediment yet")
	}
	w.ChatSources = map[string]*ChatMessage{msg.ID: &msg}
	w.prepareWorkspace()
	result := w.ReconcileChatFloor(1001)
	if len(result.Chars) != 2 || w.Scenes[ChatFloor] == nil || !w.Scenes[ChatFloor].Fixed || w.PendingChatGlyphs != 0 || w.workspace != nil {
		t.Fatal("fixed chat floor")
	}
	for _, c := range w.Cells {
		if c.MoveAt != 1001 || !w.ChatCells[c.ID] || MemoryForCell(w, c.ID) == nil {
			t.Fatal("memory")
		}
	}
	w.ReconcileChatFloor(1002)
	for _, c := range w.Cells {
		if c.MoveAt != 1001 {
			t.Fatal("unchanged movement timestamp")
		}
	}
	// A fully occupied sea has no columns, but all glyphs remain pending.
	for x := range w.Depths {
		w.Depths[x] = 1
		w.Cells = append(w.Cells, &CharCell{ID: fmt.Sprint(x), Kind: "food", X: float64(x), Y: 0})
	}
	w.ReconcileChatFloor(1003)
	if w.PendingChatGlyphs != 2 || w.Scenes[ChatFloor] != nil || len(w.ChatCells) != 0 {
		t.Fatal("crowded seabed")
	}
	w.ChatSources = nil
	w.ReconcileChatFloor(1004)
	if w.PendingChatGlyphs != 0 || len(w.Cells) != WorldWidth {
		t.Fatal("cleanup")
	}
}
