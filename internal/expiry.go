package internal

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// TokenExpiresAt resolves the credential-validity timestamp (unix seconds) the
// account column displays. Priority mirrors the old buildAccountView logic:
// CodeArts refresh-token expiry first (real validity vs the 2h STS), then the
// auth block's expiresAt, then ISO/numeric expiration, then top-level
// expiresAt, and finally the opaque token/JWT exp claim as a fallback so an
// import that omitted auth.expiresAt still shows a concrete date instead of 0.
func TokenExpiresAt(acc *core.Account) int64 {
	if acc == nil {
		return 0
	}
	if exp, ok := numericExpiry(acc.Fields["refresh_expires_at"]); ok {
		return exp
	}
	if am, ok := acc.Fields["auth_meta"].(map[string]any); ok {
		if exp, ok := numericExpiry(am["expiresAt"]); ok {
			return exp
		}
		if s, ok := am["expiration"].(string); ok && strings.Contains(s, "-") {
			if t, err := parseISOUnix(s); err == nil {
				return t
			}
		}
		if exp, ok := numericExpiry(am["expiration"]); ok {
			return exp
		}
	}
	if exp, ok := numericExpiry(acc.Fields["expiresAt"]); ok {
		return exp
	}
	if acc.Opaque != nil {
		if exp, ok := numericExpiry(acc.Opaque["expiresAt"]); ok {
			return exp
		}
		if tok, ok := acc.Opaque["accessToken"].(string); ok && strings.TrimSpace(tok) != "" {
			if exp := jwtExpUnsafe(tok); exp > 0 {
				return exp
			}
		}
	}
	return 0
}

func numericExpiry(v any) (int64, bool) {
	switch n := v.(type) {
	case float64:
		return int64(n), n > 0
	case int64:
		return n, n > 0
	case int:
		return int64(n), n > 0
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return i, i > 0
		}
		if f, err := n.Float64(); err == nil {
			return int64(f), f > 0
		}
	case string:
		var f float64
		if _, err := fmt.Sscanf(strings.TrimSpace(n), "%f", &f); err == nil {
			return int64(f), f > 0
		}
	}
	return 0, false
}

// jwtExpUnsafe reads the exp claim without validating the signature: this is
// only a display fallback for credentials whose explicit expiresAt is absent.
func jwtExpUnsafe(tok string) int64 {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return 0
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return 0
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if json.Unmarshal(payload, &claims) != nil {
		return 0
	}
	return claims.Exp
}

// parseISOUnix parses an upstream timestamp to unix seconds. Zone-less layouts
// are CST wall-clock time (the zone Huawei/WorkBuddy report in) — parsing them
// as UTC shifted every displayed validity 8h late/early.
func parseISOUnix(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("empty")
	}
	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02T15:04:05", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, s, shared.CSTLoc); err == nil {
			return t.Unix(), nil
		}
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05.000Z", "2006-01-02T15:04:05Z"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.Unix(), nil
		}
	}
	return 0, fmt.Errorf("unrecognized time %q", s)
}
