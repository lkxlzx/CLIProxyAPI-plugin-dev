package codearts

// Huawei Cloud crypto primitives (standard library only):
//   - P-256 ECDSA / ES256 JOSE raw r||s, low-S normalized
//   - DPoP JWT (typ=dpop+jwt)
//   - PKCE S256
//   - SDK-HMAC-SHA256 request signing

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"net/url"
	"sort"
	"strings"
	"time"
)

const signingAlgorithm = "SDK-HMAC-SHA256"

func b64url(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func b64urlDecode(s string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(strings.TrimSpace(s), "="))
}

// ecJWK is the persisted P-256 private JWK used for DPoP.
type ecJWK struct {
	Kty string `json:"kty"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
	D   string `json:"d"`
}

func generateKeyPair() (*ecdsa.PrivateKey, error) {
	return ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
}

func jwkFromKey(key *ecdsa.PrivateKey) ecJWK {
	size := (elliptic.P256().Params().BitSize + 7) / 8
	return ecJWK{
		Kty: "EC", Crv: "P-256",
		X: b64url(padBytes(key.X, size)),
		Y: b64url(padBytes(key.Y, size)),
		D: b64url(padBytes(key.D, size)),
	}
}

func publicJWK(j ecJWK) map[string]string {
	return map[string]string{"kty": "EC", "crv": "P-256", "x": j.X, "y": j.Y}
}

func keyFromJWK(j ecJWK) (*ecdsa.PrivateKey, error) {
	if j.Kty != "EC" || j.Crv != "P-256" {
		return nil, fmt.Errorf("invalid DPoP JWK curve")
	}
	db, err := b64urlDecode(j.D)
	if err != nil {
		return nil, err
	}
	xb, err := b64urlDecode(j.X)
	if err != nil {
		return nil, err
	}
	yb, err := b64urlDecode(j.Y)
	if err != nil {
		return nil, err
	}
	d := new(big.Int).SetBytes(db)
	x := new(big.Int).SetBytes(xb)
	y := new(big.Int).SetBytes(yb)
	c := elliptic.P256()
	if d.Sign() <= 0 || d.Cmp(c.Params().N) >= 0 || !c.IsOnCurve(x, y) {
		return nil, fmt.Errorf("invalid DPoP JWK")
	}
	wx, wy := c.ScalarBaseMult(db)
	if wx.Cmp(x) != 0 || wy.Cmp(y) != 0 {
		return nil, fmt.Errorf("DPoP JWK key mismatch")
	}
	return &ecdsa.PrivateKey{PublicKey: ecdsa.PublicKey{Curve: c, X: x, Y: y}, D: d}, nil
}

func padBytes(v *big.Int, size int) []byte {
	out := make([]byte, size)
	b := v.Bytes()
	copy(out[size-len(b):], b)
	return out
}

func signES256(key *ecdsa.PrivateKey, msg []byte) ([]byte, error) {
	digest := sha256.Sum256(msg)
	r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
	if err != nil {
		return nil, err
	}
	half := new(big.Int).Rsh(elliptic.P256().Params().N, 1)
	if s.Cmp(half) > 0 {
		s = new(big.Int).Sub(elliptic.P256().Params().N, s)
	}
	out := make([]byte, 64)
	copy(out[32-len(r.Bytes()):32], r.Bytes())
	copy(out[64-len(s.Bytes()):], s.Bytes())
	return out, nil
}

// dpopProof builds a DPoP JWT for the token endpoint.
func dpopProof(j ecJWK, htu string) (string, error) {
	key, err := keyFromJWK(j)
	if err != nil {
		return "", err
	}
	header := map[string]any{"alg": "ES256", "typ": "dpop+jwt", "jwk": publicJWK(j)}
	jti := make([]byte, 16)
	if _, err := rand.Read(jti); err != nil {
		return "", err
	}
	payload := map[string]any{"htm": "POST", "htu": htu, "iat": time.Now().Unix(), "jti": hex.EncodeToString(jti)}
	hj, _ := json.Marshal(header)
	pj, _ := json.Marshal(payload)
	head, body := b64url(hj), b64url(pj)
	sig, err := signES256(key, []byte(head+"."+body))
	if err != nil {
		return "", err
	}
	return head + "." + body + "." + b64url(sig), nil
}

func pkcePair() (verifier, challenge string, err error) {
	raw := make([]byte, 64)
	if _, err := rand.Read(raw); err != nil {
		return "", "", err
	}
	verifier = b64url(raw)
	sum := sha256.Sum256([]byte(verifier))
	return verifier, b64url(sum[:]), nil
}

func randomHex(size int) string {
	raw := make([]byte, size)
	_, _ = rand.Read(raw)
	return hex.EncodeToString(raw)
}

func sha256Hex(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func rfc3986Escape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func canonicalURI(path string) string {
	if path == "" {
		path = "/"
	}
	segs := strings.Split(path, "/")
	for i, s := range segs {
		segs[i] = rfc3986Escape(s)
	}
	out := strings.Join(segs, "/")
	if !strings.HasSuffix(out, "/") {
		out += "/"
	}
	return out
}

func canonicalQuery(raw string) string {
	if raw == "" {
		return ""
	}
	vals, err := url.ParseQuery(raw)
	if err != nil {
		return ""
	}
	type pair struct{ k, v string }
	var pairs []pair
	for k, vs := range vals {
		for _, v := range vs {
			pairs = append(pairs, pair{k, v})
		}
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].k != pairs[j].k {
			return pairs[i].k < pairs[j].k
		}
		return pairs[i].v < pairs[j].v
	})
	parts := make([]string, len(pairs))
	for i, p := range pairs {
		parts[i] = rfc3986Escape(p.k) + "=" + rfc3986Escape(p.v)
	}
	return strings.Join(parts, "&")
}

// signRequest returns a new header map with Huawei Cloud AK/SK signing headers.
func signRequest(method, fullURL string, headers map[string]string, body []byte, ak, sk, token string) (map[string]string, error) {
	parsed, err := url.Parse(fullURL)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(headers)+5)
	for k, v := range headers {
		out[k] = v
	}
	date := time.Now().UTC().Format("20060102T150405Z")
	out["X-Sdk-Date"] = date
	out["Host"] = parsed.Host
	if token != "" {
		out["X-Security-Token"] = token
	}
	payloadHash := sha256Hex(body)
	out["X-Sdk-Content-Sha256"] = payloadHash

	lower := make(map[string]string, len(out))
	for k, v := range out {
		lower[strings.ToLower(k)] = strings.TrimSpace(v)
	}
	keys := make([]string, 0, len(lower))
	for k := range lower {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var ch strings.Builder
	for _, k := range keys {
		ch.WriteString(k)
		ch.WriteString(":")
		ch.WriteString(lower[k])
		ch.WriteString("\n")
	}
	signedHeaders := strings.Join(keys, ";")
	canonical := strings.Join([]string{
		strings.ToUpper(method), canonicalURI(parsed.Path), canonicalQuery(parsed.RawQuery),
		ch.String(), signedHeaders, payloadHash,
	}, "\n")
	stringToSign := strings.Join([]string{signingAlgorithm, date, sha256Hex([]byte(canonical))}, "\n")
	mac := hmac.New(sha256.New, []byte(sk))
	mac.Write([]byte(stringToSign))
	out["Authorization"] = signingAlgorithm + " Access=" + ak + ", SignedHeaders=" + signedHeaders + ", Signature=" + hex.EncodeToString(mac.Sum(nil))
	return out, nil
}
