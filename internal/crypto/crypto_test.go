package crypto

import (
	"bytes"
	"compress/gzip"
	"crypto/elliptic"
	"encoding/base64"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
)

// Captured from the real storage.js signer and archive.js encodeArchive in Node.
const goldenPayload = `{"kind":"replicaFrame","id":"00000000-0000-4000-8000-000000000001","from":"bb7ae3c182b8c8e5-fish","actor":"bb7ae3c182b8c8e52e853b1f80be70272085e51b8147465212d8a39fbd749da9","key":{"key_ops":["verify"],"ext":true,"kty":"EC","x":"dqaLjDviuW6ANAu9vwv8pvsbCWohIMPYWPfWMdWdaj0","y":"1hxvNonAkCw3rWBfNxBy8oCoAAIwaxQ1Xk1PyL--aQk","crv":"P-256"},"note":"<fish>&","n":2}`
const goldenSignature = "r0qF1rZzNWhx0jch2hLvYHsS4K4QVP+rIqSkEr84Jd1cx6Can7alj+iPo9qLh7Wt/SXG+G6ARzJJCmxpXX1bHA=="
const goldenActor = "bb7ae3c182b8c8e52e853b1f80be70272085e51b8147465212d8a39fbd749da9"
const goldenArchive = `{"version":1,"roots":{},"records":{"ops":{},"chars":{},"breeding":{},"travel":{},"chats":{}}}`
const goldenGzip = "H4sIAAAAAAAACqtWKkstKs7Mz1OyMtRRKsrPLylWsqqu1VEqSk3OL0oBcZTyC6BiyRmJRVBmUlFqakpmXjqEV1KUWJaaA1cEMaO2FgCOQ8c6XQAAAA=="
const goldenArchiveID = "edd3796272760c8a451338b5d2905ae3e5d61a6e3ebd7fd8a89fa2f1a317a811"

func decode64(t *testing.T, value string) []byte {
	t.Helper()
	b, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestJWKAndRawSignature(t *testing.T) {
	pub, priv, key, err := GenerateKeyJWK()
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParsePrivateKeyJWK(priv)
	if err != nil || !key.Equal(parsed) {
		t.Fatalf("private key round trip: %v", err)
	}
	public, err := ParsePublicKeyJWK(pub)
	if err != nil || !key.PublicKey.Equal(public) {
		t.Fatalf("public key round trip: %v", err)
	}
	payload := []byte(`{"z":2,"a":"<fish>"}`)
	sig, err := SignRaw(parsed, payload)
	if err != nil || len(sig) != 64 || !VerifyRaw(public, payload, sig) {
		t.Fatalf("signature: %v", err)
	}
	if VerifyRaw(public, []byte(`{"a":"<fish>","z":2}`), sig) {
		t.Fatal("accepted re-ordered payload")
	}
	for _, bad := range [][]byte{nil, sig[:63], append(bytes.Clone(sig), 0), make([]byte, 64), bytes.Repeat([]byte{255}, 64)} {
		if VerifyRaw(public, payload, bad) {
			t.Fatal("accepted invalid signature")
		}
	}
	if VerifyRaw(nil, payload, sig) {
		t.Fatal("accepted nil key")
	}
	if _, err := SignRaw(nil, payload); err == nil {
		t.Fatal("signed with nil key")
	}
	for _, bad := range []JWK{
		{Kty: "RSA", Crv: pub.Crv, X: pub.X, Y: pub.Y},
		{Kty: pub.Kty, Crv: "P-384", X: pub.X, Y: pub.Y},
		{Kty: pub.Kty, Crv: pub.Crv, X: pub.X + "=", Y: pub.Y},
		{Kty: pub.Kty, Crv: pub.Crv, X: "AA", Y: pub.Y},
		{Kty: pub.Kty, Crv: pub.Crv, X: base64.RawURLEncoding.EncodeToString(make([]byte, 32)), Y: base64.RawURLEncoding.EncodeToString(make([]byte, 32))},
	} {
		if _, err := ActorID(bad); err == nil {
			t.Fatalf("accepted bad JWK %+v", bad)
		}
	}
	for _, d := range []string{"", base64.RawURLEncoding.EncodeToString(make([]byte, 32)), base64.RawURLEncoding.EncodeToString(elliptic.P256().Params().N.Bytes()), base64.RawURLEncoding.EncodeToString(append(make([]byte, 31), 1))} {
		bad := priv
		bad.D = d
		if _, err := ParsePrivateKeyJWK(bad); err == nil {
			t.Fatal("accepted invalid/mismatching private scalar")
		}
	}
}

func checkEnvelope(t *testing.T, payload, sig []byte, actor string) {
	t.Helper()
	meta, ok := VerifyEnvelopeBytes(payload, sig)
	if !ok || meta.Actor != actor || meta.ID != "00000000-0000-4000-8000-000000000001" {
		t.Fatalf("envelope rejected: %+v", meta)
	}
	if id, err := ActorID(meta.Key); err != nil || id != actor {
		t.Fatalf("actor: %s %v", id, err)
	}
	member := `"signature":"` + base64.StdEncoding.EncodeToString(sig) + `"`
	// The signature may occur anywhere, not just at the end.
	for _, envelope := range []string{"{" + member + "," + string(payload[1:]), string(payload[:len(payload)-1]) + "," + member + "}", strings.Replace(string(payload), `,"id":`, ","+member+`,"id":`, 1)} {
		if got, ok := VerifyEnvelopeJSON([]byte(envelope)); !ok || got.Actor != actor {
			t.Fatalf("JSON envelope rejected: %s", envelope)
		}
		var formatted bytes.Buffer
		if err := json.Indent(&formatted, []byte(envelope), "", "  "); err != nil {
			t.Fatal(err)
		}
		if _, ok := VerifyEnvelopeJSON(formatted.Bytes()); !ok {
			t.Fatal("formatting changed the JS JSON.stringify signature body")
		}
	}
	for i := range payload {
		bad := bytes.Clone(payload)
		bad[i] ^= 1
		if _, ok := VerifyEnvelopeBytes(bad, sig); ok {
			t.Fatalf("accepted payload byte tamper at %d", i)
		}
	}
	for i := range sig {
		bad := bytes.Clone(sig)
		bad[i] ^= 1
		if _, ok := VerifyEnvelopeBytes(payload, bad); ok {
			t.Fatalf("accepted signature byte tamper at %d", i)
		}
	}
	bad := strings.Replace(string(payload), actor, strings.Repeat("0", 64), 1)
	if _, ok := VerifyEnvelopeBytes([]byte(bad), sig); ok {
		t.Fatal("accepted actor tamper")
	}
	if _, ok := VerifyEnvelopeJSON([]byte("{" + member + "," + member + "," + string(payload[1:]))); ok {
		t.Fatal("accepted duplicate signature")
	}
}

func TestEnvelopeRejectsSignedInvalidHeaders(t *testing.T) {
	pub, _, priv, err := GenerateKeyJWK()
	if err != nil {
		t.Fatal(err)
	}
	actor, err := ActorID(pub)
	if err != nil {
		t.Fatal(err)
	}
	for _, edit := range []func(map[string]any){
		func(h map[string]any) { h["actor"] = strings.Repeat("0", 64); h["from"] = strings.Repeat("0", 16) },
		func(h map[string]any) { h["from"] = actor[:15] },
		func(h map[string]any) { h["from"] = "different-prefix" },
		func(h map[string]any) { h["id"] = 123 },
		func(h map[string]any) { h["id"] = "short" },
		func(h map[string]any) { delete(h, "key") },
		func(h map[string]any) {
			h["key"] = map[string]string{"kty": "EC", "crv": "P-256", "x": "AA", "y": "AA"}
		},
		func(h map[string]any) { h["Actor"] = h["actor"]; delete(h, "actor") },
	} {
		h := map[string]any{"actor": actor, "from": actor[:16] + "-fish", "id": "00000000-0000-4000-8000-000000000001", "key": pub}
		edit(h)
		payload, err := json.Marshal(h)
		if err != nil {
			t.Fatal(err)
		}
		sig, err := SignRaw(priv, payload)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := VerifyEnvelopeBytes(payload, sig); ok {
			t.Fatalf("accepted valid signature on invalid header: %s", payload)
		}
	}
}

func checkArchive(t *testing.T, raw, compressed []byte, id string) {
	t.Helper()
	if ArchiveHash(raw) != id {
		t.Fatal("archive hash mismatch")
	}
	got, err := VerifyArchiveGzip(compressed, id, len(raw))
	if err != nil || !bytes.Equal(raw, got) {
		t.Fatalf("archive: %v", err)
	}
	for _, n := range []int{0, len(raw) - 1, len(raw) + 1, 1024*1024 + 1} {
		if _, err := VerifyArchiveGzip(compressed, id, n); err == nil {
			t.Fatalf("accepted size %d", n)
		}
	}
	for _, badID := range []string{"", strings.ToUpper(id), strings.Repeat("0", 64), "../" + id} {
		if _, err := VerifyArchiveGzip(compressed, badID, len(raw)); err == nil {
			t.Fatal("accepted bad ID")
		}
	}
	bad := bytes.Clone(compressed)
	bad[len(bad)-8] ^= 1 // gzip CRC
	badContent := bytes.Clone(compressed)
	badContent[20] ^= 1 // compressed content, not gzip metadata
	for _, b := range [][]byte{bad, badContent, compressed[:len(compressed)-1], []byte("not gzip"), append(bytes.Clone(compressed), 0)} {
		if _, err := VerifyArchiveGzip(b, id, len(raw)); err == nil {
			t.Fatal("accepted damaged gzip")
		}
	}
	var bomb bytes.Buffer
	w := gzip.NewWriter(&bomb)
	_, _ = w.Write(bytes.Repeat([]byte("a"), 1024*1024+1))
	_ = w.Close()
	if _, err := VerifyArchiveGzip(bomb.Bytes(), id, len(raw)); err == nil {
		t.Fatal("accepted oversized gzip")
	}
}

func TestArchiveHashAuthenticatesRawContentNotGzipMetadata(t *testing.T) {
	// The JS manifest hashes uncompressed bytes, so changing a gzip header
	// timestamp without changing the content is intentionally still valid.
	compressed := decode64(t, goldenGzip)
	compressed[4] ^= 1
	got, err := VerifyArchiveGzip(compressed, goldenArchiveID, len(goldenArchive))
	if err != nil || string(got) != goldenArchive {
		t.Fatalf("gzip metadata changed the uncompressed content: %v", err)
	}
}

func TestJavaScriptGoldenVectors(t *testing.T) {
	checkEnvelope(t, []byte(goldenPayload), decode64(t, goldenSignature), goldenActor)
	checkArchive(t, []byte(goldenArchive), decode64(t, goldenGzip), goldenArchiveID)
}

func TestLiveJavaScriptInterop(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js not installed")
	}
	pub, priv, key, err := GenerateKeyJWK()
	if err != nil {
		t.Fatal(err)
	}
	actor, err := ActorID(pub)
	if err != nil {
		t.Fatal(err)
	}
	payload := []byte(`{"kind":"replicaFrame","id":"00000000-0000-4000-8000-000000000001","from":"` + actor[:16] + `-fish","actor":"` + actor + `","key":`)
	pubJSON, _ := json.Marshal(pub)
	payload = append(payload, pubJSON...)
	payload = append(payload, '}')
	sig, err := SignRaw(key, payload)
	if err != nil {
		t.Fatal(err)
	}
	input, _ := json.Marshal(map[string]any{"payload": string(payload), "signature": base64.StdEncoding.EncodeToString(sig), "private": priv})
	cmd := exec.Command(node, "--input-type=module", "-e", `
const utf8 = new TextEncoder(), curve = {name:'ECDSA',namedCurve:'P-256'}, algorithm = {name:'ECDSA',hash:'SHA-256'};
const actorId = async jwk => Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256', utf8.encode(jwk.crv+':'+jwk.x+':'+jwk.y))), b=>b.toString(16).padStart(2,'0')).join('');
async function signer({secret}) {
  const key = await crypto.subtle.importKey('jwk',secret,curve,false,['sign']);
  return async value => btoa(String.fromCharCode(...new Uint8Array(await crypto.subtle.sign(algorithm,key,utf8.encode(JSON.stringify(value))))));
}
async function verifyBytes(body, signature, bytes) {
  if (await actorId(body.key) !== body.actor || body.from.slice(0,16) !== body.actor.slice(0,16) || body.id.length !== 36) return false;
  const key = await crypto.subtle.importKey('jwk',body.key,curve,false,['verify']);
  return crypto.subtle.verify(algorithm,key,signature,bytes);
}
async function verifyEnvelope({signature,...body}) {
  return verifyBytes(body,Uint8Array.from(atob(signature),c=>c.charCodeAt(0)),utf8.encode(JSON.stringify(body)));
}
import {encodeArchive, decodeArchive} from './www/archive.js';
const go = JSON.parse(process.argv[1]);
const body = JSON.parse(go.payload);
if (await actorId(body.key) !== body.actor || !await verifyEnvelope({...body, signature:go.signature})) throw Error('Go envelope rejected');
if (body.kind !== 'replicaFrame' || !await verifyBytes(body, Uint8Array.from(atob(go.signature), c=>c.charCodeAt(0)), utf8.encode(go.payload))) throw Error('Go frame rejected');
const goSigner = await signer({secret:go.private});
const fromGoKey = await goSigner(body);
const p=await crypto.subtle.generateKey({name:'ECDSA',namedCurve:'P-256'},true,['sign','verify']);
const pub=await crypto.subtle.exportKey('jwk',p.publicKey), secret=await crypto.subtle.exportKey('jwk',p.privateKey);
const actor=await actorId(pub);
const message={kind:'replicaFrame',id:'00000000-0000-4000-8000-000000000001',from:actor.slice(0,16)+'-fish',actor,key:pub,note:'鱼 <>&', nested:{signature:'not the envelope signature'}};
const signature=await (await signer({secret}))(message);
const arc=await encodeArchive({ops:{},chars:{},breeding:{},travel:{},chats:{}},{});
await decodeArchive(arc.encoded,arc.manifest);
console.log(JSON.stringify({actor,payload:JSON.stringify(message),signature,fromGoKey,gzip:arc.encoded,archiveID:arc.manifest.id,archiveJSON:JSON.stringify(arc.raw)}));`, string(input))
	cmd.Dir = "../.."
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("Node: %v\n%s", err, output)
	}
	var v struct{ Actor, Payload, Signature, FromGoKey, Gzip, ArchiveID, ArchiveJSON string }
	if err := json.Unmarshal(output, &v); err != nil {
		t.Fatal(err)
	}
	checkEnvelope(t, []byte(v.Payload), decode64(t, v.Signature), v.Actor)
	checkArchive(t, []byte(v.ArchiveJSON), decode64(t, v.Gzip), v.ArchiveID)
	if _, ok := VerifyEnvelopeBytes(payload, decode64(t, v.FromGoKey)); !ok {
		t.Fatal("JS could not sign with exported Go key")
	}
}
