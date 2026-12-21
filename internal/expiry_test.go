package internal

import (
	"encoding/base64"
	"encoding/json"
	"testing"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
)

func TestTokenExpiresAtSources(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name string
		acc  *core.Account
		want int64
	}{
		{"refresh_expires_at", &core.Account{Fields: map[string]any{"refresh_expires_at": float64(1800000000)}}, 1800000000},
		{"auth_meta expiresAt numeric", &core.Account{Fields: map[string]any{"auth_meta": map[string]any{"expiresAt": float64(1800000001)}}}, 1800000001},
		{"auth_meta expiration ISO CST", &core.Account{Fields: map[string]any{"auth_meta": map[string]any{"expiration": "2027-01-02 03:04:05"}}}, time.Date(2027, 1, 2, 3, 4, 5, 0, time.FixedZone("CST", 8*3600)).Unix()},
		{"auth_meta expiration numeric string", &core.Account{Fields: map[string]any{"auth_meta": map[string]any{"expiration": "1800000002"}}}, 1800000002},
		{"top-level expiresAt", &core.Account{Fields: map[string]any{"expiresAt": json.Number("1800000003")}}, 1800000003},
		{"opaque expiresAt", &core.Account{Opaque: map[string]any{"expiresAt": float64(1800000004)}}, 1800000004},
	}
	for _, tc := range cases {
		if got := TokenExpiresAt(tc.acc); got != tc.want {
			t.Errorf("%s: got %d want %d", tc.name, got, tc.want)
		}
	}

	// JWT exp fallback when no explicit expiresAt exists.
	payload, _ := json.Marshal(map[string]any{"exp": now.Add(2 * time.Hour).Unix()})
	jwt := "eyJhbGciOiJub25lIn0." + base64.RawURLEncoding.EncodeToString(payload) + ".sig"
	jwtAcc := &core.Account{Opaque: map[string]any{"accessToken": jwt}}
	if got, want := TokenExpiresAt(jwtAcc), now.Add(2*time.Hour).Unix(); got != want {
		t.Errorf("jwt fallback: got %d want %d", got, want)
	}
	if got := TokenExpiresAt(&core.Account{}); got != 0 {
		t.Errorf("empty account: got %d want 0", got)
	}
	if got := TokenExpiresAt(nil); got != 0 {
		t.Errorf("nil account: got %d want 0", got)
	}
}
