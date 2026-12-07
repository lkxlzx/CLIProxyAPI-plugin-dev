package shared

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
)

func FirstNonEmpty(vs ...string) string {
	for _, v := range vs {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func Truncate(s string, n int) string {
	if n <= 0 || len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// MaskUID masks an account uid for display (keep first 4 and last 4, "…" in
// between). Short uids are fully masked to avoid leaking the whole id. V3 #13.
func MaskUID(uid string) string {
	uid = strings.TrimSpace(uid)
	if uid == "" {
		return ""
	}
	if len(uid) <= 8 {
		return uid[:1] + "…" + uid[len(uid)-1:]
	}
	return uid[:4] + "…" + uid[len(uid)-4:]
}

func Round2(v float64) float64 { return float64(int64(v*100+0.5)) / 100 }

// RedactSecrets masks bearer tokens / JWTs / api keys that may appear in echoed
// upstream error bodies before they are surfaced or logged.
func RedactSecrets(s string) string {
	if s == "" {
		return s
	}
	// Redact "Bearer <token>".
	if i := strings.Index(strings.ToLower(s), "bearer "); i >= 0 {
		end := i + 7
		for end < len(s) && s[end] != '"' && s[end] != ' ' && s[end] != ',' && s[end] != '}' && s[end] != '&' {
			end++
		}
		if end > i+7 {
			s = s[:i] + "Bearer ***" + s[end:]
		}
	}
	// Redact bare JWT (eyJ...eyJ...).
	s = redactTokenPrefix(s, "eyJ", "***jwt***")
	// Redact credential-ish key/value pairs echoed in upstream error bodies
	// (accessToken=xxx, X-Refresh-Token: xxx, "api_key":"xxx", ...). Enterprise
	// gateways frequently echo the whole request on 4xx, so this is the only
	// place those secrets can leak into a user-visible error/log line.
	for _, key := range []string{
		"accesstoken", "access_token", "refreshtoken", "refresh_token",
		"idtoken", "id_token", "authtoken", "auth_token", "token",
		"apikey", "api_key", "secret", "client_secret", "clientsecret",
		"x-auth-token", "x-refresh-token", "x-api-key", "x-device-token",
		"security_token", "securitytoken", "session_key", "sessionkey",
		"code_verifier", "password", "passwd",
	} {
		s = redactKeyValue(s, key)
	}
	return s
}

// redactKeyValue masks the value that follows `key` in either `key=value`,
// `key: value`, or `"key":"value"` form (case-insensitive), preserving the key
// and the surrounding quoting so the redacted text stays well-formed JSON.
func redactKeyValue(s, key string) string {
	lower := lowerASCII(s)
	var b strings.Builder
	i := 0
	for {
		j := strings.Index(lower[i:], key)
		if j < 0 {
			b.WriteString(s[i:])
			break
		}
		j += i
		// Must be a token boundary on the left (not a suffix of a longer name).
		if j > 0 && isTokenChar(lower[j-1]) {
			b.WriteString(s[i : j+len(key)])
			i = j + len(key)
			continue
		}
		after := j + len(key)
		// Allow a short quote/space gap, then = or :.
		k := after
		for k < len(lower) && (lower[k] == '"' || lower[k] == ' ' || lower[k] == '\'') {
			k++
		}
		if k >= len(lower) || (lower[k] != '=' && lower[k] != ':') {
			b.WriteString(s[i : j+len(key)])
			i = j + len(key)
			continue
		}
		k++ // consume separator
		// Skip the whitespace/opening quote(s) between separator and value. Those
		// characters ARE part of the output (s[i:sepEnd]) so a quoted value keeps
		// its opening quote; skipping them produced unterminated JSON.
		sepEnd := k
		for sepEnd < len(s) && (s[sepEnd] == ' ' || s[sepEnd] == '"' || s[sepEnd] == '\'') {
			sepEnd++
		}
		valEnd := sepEnd
		for valEnd < len(s) && s[valEnd] != '&' && s[valEnd] != ',' && s[valEnd] != '}' && s[valEnd] != ' ' &&
			s[valEnd] != '"' && s[valEnd] != '\'' && s[valEnd] != '\n' && s[valEnd] != '\r' {
			valEnd++
		}
		b.WriteString(s[i:sepEnd])
		b.WriteString("***")
		i = valEnd
	}
	return b.String()
}

func redactTokenPrefix(s, prefix, repl string) string {
	var b strings.Builder
	i := 0
	for {
		j := strings.Index(s[i:], prefix)
		if j < 0 {
			b.WriteString(s[i:])
			break
		}
		j += i
		b.WriteString(s[i:j])
		b.WriteString(repl)
		end := j
		for end < len(s) && (isTokenChar(s[end])) {
			end++
		}
		i = end
	}
	return b.String()
}

func isTokenChar(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == '.'
}

// lowerASCII lowercases ASCII letters only, preserving byte length so string
// indices into the lowered copy stay valid for the original.
func lowerASCII(s string) string {
	b := make([]byte, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		b[i] = c
	}
	return string(b)
}

func Str(v any) string {
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	case nil:
		return ""
	default:
		return strings.TrimSpace(fmt.Sprintf("%v", t))
	}
}

func ToFloat(v any) float64 {
	switch t := v.(type) {
	case float64:
		return t
	case int:
		return float64(t)
	case int64:
		return float64(t)
	case json.Number:
		f, _ := t.Float64()
		return f
	case string:
		var f float64
		fmt.Sscanf(strings.TrimSpace(t), "%f", &f)
		return f
	default:
		return 0
	}
}

func ToInt(v any) int {
	switch t := v.(type) {
	case float64:
		return int(t)
	case int:
		return t
	case int64:
		return int(t)
	case json.Number:
		n, _ := t.Int64()
		return int(n)
	case string:
		var n int
		fmt.Sscanf(strings.TrimSpace(t), "%d", &n)
		return n
	default:
		return 0
	}
}

func Truthy(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case string:
		return t == "true" || t == "1"
	case float64:
		return t != 0
	default:
		return false
	}
}

func RandomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func Sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// StableUUID derives a deterministic version-4-shaped UUID from seed parts.
// Same parts → identical UUID; different parts → different UUID.
func StableUUID(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "|")))
	var b [16]byte
	copy(b[:], sum[:16])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

func B64URL(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func B64URLDecode(s string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(strings.TrimSpace(s), "="))
}

// IsSecretField reports whether a credential document field name is secret-bearing
// (tokens/keys), so the account-fields projection can skip it and never leak
// credentials to the management UI / logs. Covers snake_case, camelCase and the
// common compact spellings.
func IsSecretField(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "auth", "creds", "credentials",
		"accesstoken", "access_token", "refreshtoken", "refresh_token",
		"idtoken", "id_token", "token", "authtoken", "auth_token",
		"apikey", "api_key", "secret", "clientsecret", "client_secret",
		"sessionkey", "session_key", "privatekey", "private_key",
		"access_key_id", "secret_access_key", "security_token",
		"cloud_dragon_token", "dpop_private_key", "code_verifier",
		"password", "passwd":
		return true
	}
	return false
}
