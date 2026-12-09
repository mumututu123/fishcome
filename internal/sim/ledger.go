package sim

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/netip"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	fishcrypto "fishcome/internal/crypto"
)

const ReferralReward = 10

type DrawingCell struct {
	X     int    `json:"x"`
	Y     int    `json:"y"`
	Ch    string `json:"ch"`
	Color string `json:"color"`
}

// The original envelope bytes are required by WebCrypto: member order and
// even JWK extension fields are part of the signed payload.
type OpProof = json.RawMessage

type Operation struct {
	ID           string        `json:"id"`
	Actor        string        `json:"actor"`
	Nick         string        `json:"nick"`
	Name         string        `json:"name,omitempty"`
	Gender       string        `json:"gender,omitempty"`
	T            int64         `json:"t"`
	Roots        []string      `json:"roots,omitempty"`
	Kind         string        `json:"kind"`
	X            int           `json:"x"`
	Y            int           `json:"y"`
	Cells        []DrawingCell `json:"cells,omitempty"`
	Cost         int           `json:"cost"`
	Genesis      string        `json:"genesis,omitempty"`
	Cell         string        `json:"cell,omitempty"`
	Scene        string        `json:"scene,omitempty"`
	Ch           string        `json:"ch,omitempty"`
	Color        string        `json:"color,omitempty"`
	Factor       float64       `json:"factor,omitempty"`
	Serial       int           `json:"serial,omitempty"`
	Inviter      string        `json:"inviter,omitempty"`
	RegisteredAt int64         `json:"registeredAt"`
	Invitation   string        `json:"invitation,omitempty"`
	Proof        OpProof       `json:"proof,omitempty"`
	rawBody      json.RawMessage
}

type operationJSON Operation

func signedJSON(value any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return nil, err
	}
	return fishcrypto.CanonicalizeJSON(bytes.TrimSpace(buf.Bytes()))
}

// Strip one top-level member without reordering the remaining JSON members,
// normalizing string escaping to JS JSON.stringify semantics.
func withoutJSONMember(raw []byte, omit string) ([]byte, error) {
	var err error
	raw, err = fishcrypto.CanonicalizeJSON(raw)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, errors.New("JSON object required")
	}
	out := []byte{'{'}
	seen := map[string]bool{}
	for dec.More() {
		start := int(dec.InputOffset())
		if raw[start] == ',' {
			start++
		}
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		name := tok.(string)
		if seen[name] {
			return nil, errors.New("duplicate JSON member")
		}
		seen[name] = true
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, err
		}
		if name == omit {
			continue
		}
		if len(out) > 1 {
			out = append(out, ',')
		}
		out = append(out, raw[start:dec.InputOffset()]...)
	}
	return append(out, '}'), nil
}

func (op *Operation) UnmarshalJSON(raw []byte) error {
	var row operationJSON
	if err := json.Unmarshal(raw, &row); err != nil {
		return err
	}
	body, err := withoutJSONMember(raw, "proof")
	if err != nil {
		return err
	}
	// A genuine genesis row is identical to the deterministic Go struct.
	// Keep other decoded bodies for exact proof and presence checks.
	if row.Genesis == "" || len(row.Proof) != 0 {
		row.rawBody = body
	} else {
		canonical, err := canonicalOperationBody(row)
		if err != nil {
			return err
		}
		if !bytes.Equal(body, canonical) {
			row.rawBody = body
		}
	}
	*op = Operation(row)
	return nil
}

// Check the typed fields as well as the original body. A caller cannot reuse
// a valid proof after modifying any of the decoded operation fields.
func (op *Operation) bodyBytes() ([]byte, error) {
	row := operationJSON(*op)
	row.Proof, row.rawBody = nil, nil
	if len(op.rawBody) == 0 {
		return canonicalOperationBody(row)
	}
	var original operationJSON
	if err := json.Unmarshal(op.rawBody, &original); err != nil {
		return nil, err
	}
	if !reflect.DeepEqual(row, original) {
		return nil, errors.New("操作内容已修改")
	}
	return op.rawBody, nil
}

func canonicalOperationBody(row operationJSON) ([]byte, error) {
	row.Proof, row.rawBody = nil, nil
	// registeredAt belongs only to referrals, where zero is valid.
	raw, err := signedJSON(row)
	if err != nil || row.Kind == "referral" || row.RegisteredAt != 0 {
		return raw, err
	}
	return withoutJSONMember(raw, "registeredAt")
}

func (op Operation) MarshalJSON() ([]byte, error) {
	body, err := op.bodyBytes()
	if err != nil {
		return nil, err
	}
	if len(op.Proof) == 0 {
		return body, nil
	}
	out := append(bytes.Clone(body[:len(body)-1]), []byte(`,"proof":`)...)
	out = append(out, op.Proof...)
	return append(out, '}'), nil
}

func nonNullFields(fields map[string]json.RawMessage, keys ...string) bool {
	for _, key := range keys {
		value := fields[key]
		if len(value) == 0 || bytes.Equal(value, []byte("null")) {
			return false
		}
	}
	return true
}

func cloneOperation(op *Operation) *Operation {
	copy := *op
	copy.Cells = slices.Clone(op.Cells)
	copy.Roots = slices.Clone(op.Roots)
	copy.Proof = bytes.Clone(op.Proof)
	copy.rawBody = bytes.Clone(op.rawBody)
	return &copy
}

var operationID = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
var referralActor = regexp.MustCompile(`^[0-9a-f]{64}$`)
var glyphColor = regexp.MustCompile(`(?i)^#[0-9a-f]{6}$`)

// ECMAScript's WhiteSpace + LineTerminator set differs from unicode.IsSpace
// (notably U+FEFF is included and U+0085 is not).
func jsSpace(r rune) bool {
	return r == '\t' || r == '\n' || r == '\v' || r == '\f' || r == '\r' || r == 0xfeff || r == 0x2028 || r == 0x2029 || unicode.Is(unicode.Zs, r)
}
func displayNick(nick string) string { return strings.TrimFunc(nick, jsSpace) }

func ValidGlyph(ch string) bool {
	r, n := utf8.DecodeRuneInString(ch)
	return n > 0 && n == len(ch) && !jsSpace(r) && (r >= 0x21 && r <= 0x7e || unicode.Is(unicode.Han, r) || r >= 0x3001 && r <= 0x303f || r >= 0xff01 && r <= 0xff65)
}

func ValidateDrawing(cells []DrawingCell, kind string, balance int) string {
	size := 20
	if kind == "fish" {
		size = 15
	}
	if len(cells) < 2 {
		return "至少需要两个相连的鱼元"
	}
	if kind == "fish" && len(cells) > 15 {
		return "创建鱼最多使用 15 个鱼元"
	}
	if len(cells) > balance {
		return "鱼元余额不足"
	}
	points := make(map[[2]int]bool, len(cells))
	for _, c := range cells {
		if c.X < 0 || c.Y < 0 || c.X >= size || c.Y >= size || !ValidGlyph(c.Ch) || !glyphColor.MatchString(c.Color) {
			return "每格只能有一个中文或 ASCII 鱼元及有效颜色"
		}
		points[[2]int{c.X, c.Y}] = true
	}
	if len(points) != len(cells) {
		return "鱼元位置不能重复"
	}
	start := [2]int{cells[0].X, cells[0].Y}
	queue := [][2]int{start}
	delete(points, start)
	for i := 0; i < len(queue); i++ {
		p := queue[i]
		for _, d := range feedingNeighbors {
			n := [2]int{p[0] + int(d.X), p[1] + int(d.Y)}
			if points[n] {
				delete(points, n)
				queue = append(queue, n)
			}
		}
	}
	if len(points) != 0 {
		return "所有鱼元必须八方向连成一个整体"
	}
	return ""
}

const inviteDomain = "fish-invite-v1:"

var inviteBase64URL = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func inviteChecksum(payload string) string {
	sum := sha256.Sum256([]byte(inviteDomain + payload))
	return base64.RawURLEncoding.EncodeToString(sum[:8])
}

func canonicalInviteEndpoint(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.User != nil || u.Host == "" {
		return "", errors.New("邀请码中的接入信息无效")
	}
	host := u.Hostname()
	portText := u.Port()
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1024 || port > 65535 || len(host) == 0 || len(host) > 253 {
		return "", errors.New("邀请码中的接入信息无效")
	}
	if strings.Contains(host, ":") {
		ip, err := netip.ParseAddr(host)
		if err != nil || !ip.Is6() || ip.Zone() != "" {
			return "", errors.New("邀请码中的接入信息无效")
		}
		return "http://[" + ip.String() + "]:" + strconv.Itoa(port), nil
	}
	return "http://" + strings.ToLower(host) + ":" + strconv.Itoa(port), nil
}

// EncodeInvite mirrors www/invite.js encodeInvite(url, actor).
func EncodeInvite(rawURL, actor string) (string, error) {
	canonical, err := canonicalInviteEndpoint(rawURL)
	if err != nil {
		return "", err
	}
	payload := canonical
	if actor != "" {
		if !referralActor.MatchString(actor) {
			return "", errors.New("邀请码的发码账号无效")
		}
		raw, err := signedJSON(struct {
			URL   string `json:"url"`
			Actor string `json:"actor"`
		}{canonical, actor})
		if err != nil {
			return "", err
		}
		payload = string(raw)
	}
	return "YL1." + base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." + inviteChecksum(payload), nil
}

// InviteDetails mirrors www/invite.js inviteDetails(value).
func InviteDetails(value string) (urlStr, actor string, err error) {
	if len(EncodeWTF16(value)) > 1024 {
		return "", "", errors.New("邀请码无效或不完整，请重新复制")
	}
	var cleaned strings.Builder
	for _, r := range value {
		if !jsSpace(r) {
			cleaned.WriteRune(r)
		}
	}
	parts := strings.Split(cleaned.String(), ".")
	if len(parts) != 3 || parts[0] != "YL1" || !inviteBase64URL.MatchString(parts[1]) {
		return "", "", errors.New("邀请码无效或不完整，请重新复制")
	}
	decoded, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || base64.RawURLEncoding.EncodeToString(decoded) != parts[1] || !utf8.Valid(decoded) {
		return "", "", errors.New("邀请码无效或不完整，请重新复制")
	}
	raw := string(decoded)
	var data struct {
		URL   string `json:"url"`
		Actor string `json:"actor"`
	}
	if strings.HasPrefix(raw, "{") {
		if json.Unmarshal(decoded, &data) != nil {
			return "", "", errors.New("邀请码无效或不完整，请重新复制")
		}
	} else {
		data.URL = raw
	}
	canonical, err := canonicalInviteEndpoint(data.URL)
	if err != nil || data.URL != canonical {
		return "", "", errors.New("邀请码无效或不完整，请重新复制")
	}
	if strings.HasPrefix(raw, "{") {
		if !referralActor.MatchString(data.Actor) {
			return "", "", errors.New("邀请码无效或不完整，请重新复制")
		}
		expected, err := signedJSON(struct {
			URL   string `json:"url"`
			Actor string `json:"actor"`
		}{canonical, data.Actor})
		if err != nil || raw != string(expected) {
			return "", "", errors.New("邀请码无效或不完整，请重新复制")
		}
	}
	if parts[2] != inviteChecksum(raw) {
		return "", "", errors.New("邀请码无效或不完整，请重新复制")
	}
	return canonical, data.Actor, nil
}

// VerifyReferral mirrors www/referral.js verifyReferral(op).
func VerifyReferral(op *Operation) bool {
	if referralSyntaxError(op) != "" {
		return false
	}
	_, actor, err := InviteDetails(op.Invitation)
	return err == nil && (actor == "" || actor == op.Inviter)
}

func referralSyntaxError(op *Operation) string {
	if op == nil || !referralActor.MatchString(op.Actor) || !referralActor.MatchString(op.Inviter) || op.Actor == op.Inviter || op.ID != op.Actor+":referral" || op.Cost != 0 || op.RegisteredAt < 0 || op.RegisteredAt > op.T || !strings.HasPrefix(op.Invitation, "YL1.") || len(EncodeWTF16(op.Invitation)) > 1024 || len(op.Roots) == 0 {
		return "推广奖励记录无效"
	}
	if len(op.rawBody) != 0 {
		var fields map[string]json.RawMessage
		if json.Unmarshal(op.rawBody, &fields) != nil || !nonNullFields(fields, "registeredAt") {
			return "推广奖励记录无效"
		}
	}
	return ""
}

func ReferralError(op *Operation) string {
	if err := referralSyntaxError(op); err != "" {
		return err
	}
	if !VerifyReferral(op) {
		return "推广奖励记录无效"
	}
	return ""
}

func ChooseReferral(a, b *Operation, rulesV2 ...bool) *Operation {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	if a.T != b.T {
		if a.T < b.T {
			return a
		}
		return b
	}
	for _, pair := range [][2]string{{a.Inviter, b.Inviter}, {a.Invitation, b.Invitation}} {
		if order := ruleComparator(compareFeedingID, rulesV2...)(pair[0], pair[1]); order != 0 {
			if order < 0 {
				return a
			}
			return b
		}
	}
	left, _ := signedJSON(a)
	right, _ := signedJSON(b)
	if ruleComparator(compareFeedingID, rulesV2...)(string(left), string(right)) <= 0 {
		return a
	}
	return b
}

func ValidateOperation(op *Operation, roots map[string]int64, now int64) string {
	if op == nil {
		return "不支持的操作"
	}
	if op.Genesis != "" && !ValidInitialOp(op, roots) {
		return "初始鱼记录被修改或无效"
	}
	var fields map[string]json.RawMessage
	if len(op.rawBody) != 0 {
		if json.Unmarshal(op.rawBody, &fields) != nil {
			return "不支持的操作"
		}
		if _, has := fields["genesis"]; has {
			return "初始鱼记录被修改或无效"
		}
		if !nonNullFields(fields, "id", "actor", "t", "kind") {
			return "不支持的操作"
		}
	}
	switch op.Kind {
	case "fish", "scene", "food", "sceneMove", "sceneDelete", "sceneRotate", "sceneScale", "sceneEdit", "earn", "referral":
	default:
		return "不支持的操作"
	}
	if op.Genesis == "" && op.T > now+60000 {
		return "操作时间无效"
	}
	if op.Kind != "earn" && op.Kind != "referral" && !operationID.MatchString(op.ID) {
		return "操作标识无效"
	}
	if fields != nil && !nonNullFields(fields, "cost") || op.Cost < 0 || (op.Kind != "fish" && op.Kind != "scene" && op.Kind != "food" && op.Kind != "sceneScale" && op.Cost != 0) {
		return "鱼元费用无效"
	}
	switch op.Kind {
	case "fish", "scene":
		if e := ValidateDrawing(op.Cells, op.Kind, len(op.Cells)); e != "" {
			return e
		}
		if fields != nil {
			var cells []map[string]json.RawMessage
			if json.Unmarshal(fields["cells"], &cells) != nil {
				return "每格只能有一个中文或 ASCII 鱼元及有效颜色"
			}
			for _, c := range cells {
				if !nonNullFields(c, "x", "y", "ch", "color") {
					return "每格只能有一个中文或 ASCII 鱼元及有效颜色"
				}
			}
		}
		if op.Cost != len(op.Cells) {
			return "鱼元费用不一致"
		}
		if op.Kind == "fish" {
			if (op.Gender != "" || fields["gender"] != nil) && op.Gender != "male" && op.Gender != "female" {
				return "鱼的性别无效"
			}
			if op.Name != "" || fields["name"] != nil {
				if e := FishNameError(&op.Name, len(op.Cells)); e != "" {
					return e
				}
			}
		}
	case "food":
		if !ValidGlyph(op.Ch) || !glyphColor.MatchString(op.Color) || op.Cost != 1 || op.Y != 0 || fields != nil && !nonNullFields(fields, "y") {
			return "鱼食只能从水面投放"
		}
	case "earn":
		if op.Serial < 1 || op.ID != op.Actor+":hour:"+itoa(op.Serial) {
			return "在线奖励无效"
		}
	case "referral":
		return ReferralError(op)
	}
	return ""
}

func VerifyOperationProof(op *Operation, roots ...map[string]int64) error {
	if op == nil {
		return errors.New("世界包含无效操作凭据")
	}
	if op.Genesis != "" {
		sources := map[string]int64{op.Genesis: op.T}
		if len(roots) > 0 {
			sources = roots[0]
		}
		if ValidInitialOp(op, sources) {
			return nil
		}
		return errors.New("初始鱼记录被修改或无效")
	}
	header, ok := fishcrypto.VerifyEnvelopeJSON(op.Proof)
	var proof struct {
		Body json.RawMessage `json:"body"`
	}
	body, err := op.bodyBytes()
	var proofBody []byte
	if err == nil && json.Unmarshal(op.Proof, &proof) == nil {
		proofBody, err = fishcrypto.CanonicalizeJSON(proof.Body)
	} else if err == nil {
		err = errors.New("invalid proof JSON")
	}
	if !ok || header.Kind != "op" || header.Actor != op.Actor || err != nil || !bytes.Equal(proofBody, body) {
		return errors.New("世界包含无效操作凭据")
	}
	if op.Kind == "referral" && !VerifyReferral(op) {
		return errors.New("推广奖励记录无效")
	}
	return nil
}

func OperationValue(op *Operation, actor string) int {
	if op == nil {
		return 0
	}
	n := 0
	if op.Kind == "referral" && op.Inviter == actor {
		n += ReferralReward
	}
	if op.Actor == actor {
		if op.Kind == "earn" {
			n++
		} else {
			n -= op.Cost
		}
	}
	return n
}

func (w *AmbientWorld) Wallet(actor string) int {
	value := 20 + w.ArchivedLedger[actor]
	for id, op := range w.Ops {
		value -= OperationValue(w.ArchivedOps[id], actor)
		delta := OperationValue(op, actor)
		if op.Kind == "referral" && op.Inviter == actor && ReferralError(op) != "" {
			delta -= ReferralReward
		}
		value += delta
	}
	return value
}

func (w *AmbientWorld) invalidatePlayerLayout() {
	w.workspace = nil
	w.layoutRevision++
	w.Dirty = true
}

func (w *AmbientWorld) SurfaceBlocked(x int) bool {
	for _, c := range w.Cells {
		switch c.Kind {
		case "fish":
			if f := w.Fishes[c.Entity]; f != nil {
				px, py := CellPosition(*f, *c)
				if py == 0 && WrapXFloat(px) == float64(x) {
					return true
				}
			}
		case "scene":
			if s := w.Scenes[c.Entity]; s != nil && s.Y+c.Y == 0 && WrapXFloat(s.X+c.X) == float64(x) {
				return true
			}
		}
	}
	return false
}

func (w *AmbientWorld) fishPositions() map[FracKey]bool {
	out := map[FracKey]bool{}
	for _, c := range w.Cells {
		if c.Kind == "fish" {
			if f := w.Fishes[c.Entity]; f != nil {
				x, y := CellPosition(*f, *c)
				out[fracKey(x, y)] = true
			}
		}
	}
	return out
}

func (w *AmbientWorld) drawingCells(op *Operation) {
	for i, c := range op.Cells {
		w.Cells = append(w.Cells, &CharCell{ID: op.ID + ":" + itoa(i), Payer: op.Actor, Ch: c.Ch, Color: c.Color, Kind: op.Kind, Entity: op.ID, X: float64(c.X), Y: float64(c.Y), Created: op.T, Path: []PathEvent{}})
	}
}

func (w *AmbientWorld) Apply(op *Operation, now int64) error {
	if e := ValidateOperation(op, w.Roots, now); e != "" {
		return errors.New(e)
	}
	if err := VerifyOperationProof(op, w.Roots); err != nil {
		return err
	}
	prior := w.Ops[op.ID]
	archived := w.ArchivedOps[op.ID]
	if prior != nil || archived != nil {
		if op.Kind == "referral" && (prior == nil || prior.Kind == "referral") {
			before := prior
			if before == nil {
				if ReferralError(archived) != "" {
					return errors.New("缺少已归档推广凭据")
				}
				before = archived
			}
			if chosen := ChooseReferral(before, op, w.RulesV2); chosen != prior {
				w.Ops[op.ID] = cloneOperation(chosen)
				w.Dirty = true
			}
		}
		return nil
	}
	if op.Cost > 0 && op.Cost > w.Wallet(op.Actor) {
		return errors.New("鱼元余额不足，合并超支需由在线奖励抵扣")
	}
	if len(op.rawBody) != 0 {
		var fields map[string]json.RawMessage
		_ = json.Unmarshal(op.rawBody, &fields)
		if !nonNullFields(fields, "x", "y") {
			switch op.Kind {
			case "fish", "scene", "food":
				return errors.New("投放位置无效")
			case "sceneMove":
				return errors.New("位置无效")
			}
		}
	}
	if (op.Kind == "fish" || op.Kind == "scene" || op.Kind == "food") && (op.X < 0 || op.X >= WorldWidth) {
		return errors.New("投放位置无效")
	}
	switch op.Kind {
	case "food":
		if w.SurfaceBlocked(op.X) {
			return errors.New("这里的水面已被占用，请换个位置")
		}
		w.Cells = append(w.Cells, &CharCell{ID: op.ID, Payer: op.Actor, Ch: op.Ch, Color: op.Color, Kind: "food", X: float64(op.X), Y: 0, Born: op.T, HasBorn: true, HasFall: true, Created: op.T, Path: []PathEvent{}})
		w.FoodRevision++
		w.invalidatePlayerLayout()
	case "earn", "referral":
	case "fish":
		fish, scenery := w.fishPositions(), w.scenery(true)
		for _, c := range w.Cells {
			if c.Kind == "food" || c.Kind == "seaweed" {
				fish[fracKey(c.X, c.Y)] = true
			}
		}
		for _, c := range op.Cells {
			x, y := float64(op.X)+float64(c.X), float64(op.Y)+float64(c.Y)
			k := fracKey(x, y)
			if !WaterAt(&w.Depths, x, y) || fish[k] || scenery[k].scene != nil {
				return errors.New("鱼体碰到其他鱼、造景、食物或世界边界，换个空位置投放")
			}
		}
		w.Fishes[op.ID] = &FishState{ID: op.ID, Actor: op.Actor, Nick: op.Nick, Name: op.Name, Gender: op.Gender, X: float64(op.X), Y: float64(op.Y), Facing: 1, Created: op.T, LastFed: op.T, HungerAt: op.T + DayMS, PosAt: op.T}
		if w.Travel == nil {
			w.Travel = map[string]*TravelRecord{}
		}
		w.Travel[op.ID] = &TravelRecord{Since: op.T, Days: map[string]float64{}}
		if w.Origins == nil {
			w.Origins = map[string]FishOriginInfo{}
		}
		w.Origins[op.ID] = FishOriginInfo{ID: op.ID, Actor: op.Actor, Nick: op.Nick, Name: op.Name, Gender: op.Gender, Created: op.T, Size: len(op.Cells)}
		w.drawingCells(op)
		w.invalidatePlayerLayout()
	default:
		if err := w.applyScenery(op); err != nil {
			return err
		}
		w.invalidatePlayerLayout()
	}
	w.Ops[op.ID] = cloneOperation(op)
	nick := op.Nick
	if nick == "" {
		nick = w.Participants[op.Actor]
	}
	if nick == "" {
		nick = "匿名"
	}
	w.Participants[op.Actor] = nick
	if op.Kind == "fish" && op.Genesis == "" {
		RecordStory(w, "arrive", op.ID, op.T, Story{})
	}
	w.Dirty = true
	return nil
}
