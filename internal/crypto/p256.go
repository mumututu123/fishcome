package crypto

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
	"unicode/utf16"
	"unicode/utf8"
)

// JWK is the P-256 subset of a WebCrypto JSON Web Key.
type JWK struct {
	Kty string `json:"kty"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
	D   string `json:"d,omitempty"`
}

func ActorID(pub JWK) (string, error) {
	if _, err := ParsePublicKeyJWK(pub); err != nil {
		return "", err
	}
	hash := sha256.Sum256([]byte(pub.Crv + ":" + pub.X + ":" + pub.Y))
	return hex.EncodeToString(hash[:]), nil
}

func GenerateKeyJWK() (pub JWK, priv JWK, privKey *ecdsa.PrivateKey, err error) {
	privKey, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return
	}
	encode := func(n *big.Int) string { return base64.RawURLEncoding.EncodeToString(n.FillBytes(make([]byte, 32))) }
	pub = JWK{Kty: "EC", Crv: "P-256", X: encode(privKey.X), Y: encode(privKey.Y)}
	priv = pub
	priv.D = encode(privKey.D)
	return
}

func decodeCoordinate(s string) (*big.Int, error) {
	b, err := base64.RawURLEncoding.Strict().DecodeString(s)
	if err != nil || len(b) != 32 || base64.RawURLEncoding.EncodeToString(b) != s {
		return nil, errors.New("invalid P-256 JWK coordinate or scalar")
	}
	return new(big.Int).SetBytes(b), nil
}

func ParsePublicKeyJWK(pub JWK) (*ecdsa.PublicKey, error) {
	if pub.Kty != "EC" || pub.Crv != "P-256" {
		return nil, errors.New("expected EC P-256 JWK")
	}
	x, err := decodeCoordinate(pub.X)
	if err != nil {
		return nil, err
	}
	y, err := decodeCoordinate(pub.Y)
	if err != nil {
		return nil, err
	}
	curve := elliptic.P256()
	if !curve.IsOnCurve(x, y) {
		return nil, errors.New("JWK point is not on P-256")
	}
	return &ecdsa.PublicKey{Curve: curve, X: x, Y: y}, nil
}

func ParsePrivateKeyJWK(priv JWK) (*ecdsa.PrivateKey, error) {
	pub, err := ParsePublicKeyJWK(priv)
	if err != nil {
		return nil, err
	}
	d, err := decodeCoordinate(priv.D)
	if err != nil {
		return nil, err
	}
	if d.Sign() <= 0 || d.Cmp(pub.Params().N) >= 0 {
		return nil, errors.New("invalid P-256 private scalar")
	}
	x, y := pub.Curve.ScalarBaseMult(d.Bytes())
	if x.Cmp(pub.X) != 0 || y.Cmp(pub.Y) != 0 {
		return nil, errors.New("JWK private scalar does not match public point")
	}
	return &ecdsa.PrivateKey{PublicKey: *pub, D: d}, nil
}

func validPublic(pub *ecdsa.PublicKey) bool {
	return pub != nil && pub.Curve == elliptic.P256() && pub.X != nil && pub.Y != nil && pub.Curve.IsOnCurve(pub.X, pub.Y)
}

// SignRaw returns the WebCrypto IEEE P1363 signature, not ASN.1 DER.
func SignRaw(priv *ecdsa.PrivateKey, payload []byte) ([]byte, error) {
	if priv == nil || !validPublic(&priv.PublicKey) || priv.D == nil || priv.D.Sign() <= 0 || priv.D.Cmp(priv.Params().N) >= 0 {
		return nil, errors.New("invalid P-256 private key")
	}
	hash := sha256.Sum256(payload)
	r, s, err := ecdsa.Sign(rand.Reader, priv, hash[:])
	if err != nil {
		return nil, err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return sig, nil
}

func VerifyRaw(pub *ecdsa.PublicKey, payload, sig []byte) bool {
	if len(sig) != 64 || !validPublic(pub) {
		return false
	}
	r, s := new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])
	n := pub.Params().N
	if r.Sign() <= 0 || s.Sign() <= 0 || r.Cmp(n) >= 0 || s.Cmp(n) >= 0 {
		return false
	}
	hash := sha256.Sum256(payload)
	return ecdsa.Verify(pub, hash[:], r, s)
}

type EnvelopeHeader struct {
	Actor string `json:"actor"`
	From  string `json:"from"`
	ID    string `json:"id"`
	Key   JWK    `json:"key"`
	Kind  string `json:"kind,omitempty"`
}

// VerifyEnvelopeBytes verifies the original signed bytes, including their JSON
// member order and whitespace. Only the header is interpreted by this package.
func VerifyEnvelopeBytes(payloadBytes, rawSig64 []byte) (EnvelopeHeader, bool) {
	var h EnvelopeHeader
	var fields map[string]json.RawMessage
	if !utf8.Valid(payloadBytes) || json.Unmarshal(payloadBytes, &fields) != nil {
		return h, false
	}
	if json.Unmarshal(fields["actor"], &h.Actor) != nil || json.Unmarshal(fields["from"], &h.From) != nil || json.Unmarshal(fields["id"], &h.ID) != nil {
		return h, false
	}
	if len(h.Actor) != 64 || len(h.From) < 16 || h.From[:16] != h.Actor[:16] || len(utf16.Encode([]rune(h.ID))) != 36 {
		return h, false
	}
	var key map[string]json.RawMessage
	if json.Unmarshal(fields["key"], &key) != nil || json.Unmarshal(key["kty"], &h.Key.Kty) != nil || json.Unmarshal(key["crv"], &h.Key.Crv) != nil || json.Unmarshal(key["x"], &h.Key.X) != nil || json.Unmarshal(key["y"], &h.Key.Y) != nil {
		return h, false
	}
	_ = json.Unmarshal(fields["kind"], &h.Kind)
	pub, err := ParsePublicKeyJWK(h.Key)
	if err != nil {
		return h, false
	}
	actor := sha256.Sum256([]byte(h.Key.Crv + ":" + h.Key.X + ":" + h.Key.Y))
	if hex.EncodeToString(actor[:]) != h.Actor || !VerifyRaw(pub, payloadBytes, rawSig64) {
		return h, false
	}
	return h, true
}

func parseHex4(b []byte) (uint16, bool) {
	if len(b) < 4 {
		return 0, false
	}
	var v uint16
	for i := 0; i < 4; i++ {
		c := b[i]
		v <<= 4
		switch {
		case c >= '0' && c <= '9':
			v |= uint16(c - '0')
		case c >= 'a' && c <= 'f':
			v |= uint16(c-'a') + 10
		case c >= 'A' && c <= 'F':
			v |= uint16(c-'A') + 10
		default:
			return 0, false
		}
	}
	return v, true
}

func appendHex4(dst []byte, u uint16) []byte {
	const hexDigits = "0123456789abcdef"
	return append(dst, '\\', 'u',
		hexDigits[(u>>12)&0xf], hexDigits[(u>>8)&0xf],
		hexDigits[(u>>4)&0xf], hexDigits[u&0xf])
}

func appendJSJSONRune(dst []byte, r rune) []byte {
	switch r {
	case '"':
		return append(dst, '\\', '"')
	case '\\':
		return append(dst, '\\', '\\')
	case '\b':
		return append(dst, '\\', 'b')
	case '\f':
		return append(dst, '\\', 'f')
	case '\n':
		return append(dst, '\\', 'n')
	case '\r':
		return append(dst, '\\', 'r')
	case '\t':
		return append(dst, '\\', 't')
	}
	if r >= 0 && r < 0x20 {
		return appendHex4(dst, uint16(r))
	}
	return utf8.AppendRune(dst, r)
}

// CanonicalizeJSON compacts JSON while preserving object member order,
// normalizing string escaping to JS JSON.stringify semantics (no HTML escaping
// of '<', '>', '&', standard \b/\f escapes, and preserving lone UTF-16
// surrogates as lowercase \uxxxx escapes instead of U+FFFD).
func CanonicalizeJSON(raw []byte) ([]byte, error) {
	if !utf8.Valid(raw) {
		return nil, errors.New("invalid UTF-8 JSON")
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		return nil, err
	}
	src := compact.Bytes()
	out := make([]byte, 0, len(src))
	for i := 0; i < len(src); {
		if src[i] != '"' {
			out = append(out, src[i])
			i++
			continue
		}
		out = append(out, '"')
		i++
		for i < len(src) && src[i] != '"' {
			if src[i] != '\\' {
				out = append(out, src[i])
				i++
				continue
			}
			i++
			if i >= len(src) {
				return nil, errors.New("truncated JSON escape")
			}
			switch src[i] {
			case '"', '\\', 'b', 'f', 'n', 'r', 't':
				out = append(out, '\\', src[i])
				i++
			case '/':
				out = append(out, '/')
				i++
			case 'u':
				u1, ok := parseHex4(src[i+1:])
				if !ok {
					return nil, errors.New("invalid JSON unicode escape")
				}
				i += 5
				r1 := rune(u1)
				if utf16.IsSurrogate(r1) {
					if r1 >= 0xd800 && r1 <= 0xdbff && i+6 <= len(src) && src[i] == '\\' && src[i+1] == 'u' {
						if u2, ok2 := parseHex4(src[i+2:]); ok2 && u2 >= 0xdc00 && u2 <= 0xdfff {
							i += 6
							out = appendJSJSONRune(out, utf16.DecodeRune(r1, rune(u2)))
							continue
						}
					}
					// Lone UTF-16 surrogate: preserve as lowercase \uxxxx per ES JSON.stringify.
					out = appendHex4(out, u1)
					continue
				}
				out = appendJSJSONRune(out, r1)
			default:
				return nil, errors.New("invalid JSON escape")
			}
		}
		if i >= len(src) {
			return nil, errors.New("unterminated JSON string")
		}
		out = append(out, '"')
		i++
	}
	return out, nil
}

// VerifyEnvelopeJSON removes only the top-level signature member, preserves
// member order, and normalizes string escaping to JS JSON.stringify semantics.
func VerifyEnvelopeJSON(rawEnvelopeJSON []byte) (EnvelopeHeader, bool) {
	var empty EnvelopeHeader
	raw, err := CanonicalizeJSON(rawEnvelopeJSON)
	if err != nil {
		return empty, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return empty, false
	}
	var sig []byte
	body := []byte{'{'}
	seen := make(map[string]bool)
	for dec.More() {
		start := int(dec.InputOffset())
		if raw[start] == ',' {
			start++
		}
		name, err := dec.Token()
		if err != nil {
			return empty, false
		}
		field := name.(string)
		if seen[field] {
			return empty, false
		}
		seen[field] = true
		var value json.RawMessage
		if dec.Decode(&value) != nil {
			return empty, false
		}
		if field == "signature" {
			var encoded string
			if json.Unmarshal(value, &encoded) != nil {
				return empty, false
			}
			sig, err = base64.StdEncoding.DecodeString(encoded)
			if err != nil {
				return empty, false
			}
		} else {
			if len(body) > 1 {
				body = append(body, ',')
			}
			body = append(body, raw[start:dec.InputOffset()]...)
		}
	}
	return VerifyEnvelopeBytes(append(body, '}'), sig)
}
