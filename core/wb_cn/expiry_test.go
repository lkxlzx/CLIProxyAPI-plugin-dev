package wb_cn

import (
	"encoding/base64"
	"strconv"
	"testing"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
)

// TestExpiresSoonCapability asserts the CN core actually satisfies
// core.RefreshableCredential — without this the executor's capability assertion
// fails and RefreshToken is never reached outside a manual renew.
func TestExpiresSoonCapability(t *testing.T) {
	var _ core.RefreshableCredential = Core{} // compile-time interface check
	var _ core.RefreshPlanner = Core{}

	now := time.Now()
	// Token expiring soon (inside the 10m lead) → needs refresh.
	soon := &core.Account{Provider: core.ProviderWBCN, UID: "u1",
		Opaque: map[string]any{"accessToken": "tok", "expiresAt": float64(now.Add(2 * time.Minute).Unix())}}
	if !(Core{}).ExpiresSoon(soon) {
		t.Fatalf("token expiring in 2m should be ExpiresSoon")
	}
	// Token expiring far out → no refresh.
	far := &core.Account{Provider: core.ProviderWBCN, UID: "u2",
		Opaque: map[string]any{"accessToken": "tok", "expiresAt": float64(now.Add(2 * time.Hour).Unix())}}
	if (Core{}).ExpiresSoon(far) {
		t.Fatalf("token expiring in 2h should NOT be ExpiresSoon")
	}
	// Already expired → needs refresh.
	expired := &core.Account{Provider: core.ProviderWBCN, UID: "u3",
		Opaque: map[string]any{"accessToken": "tok", "expiresAt": float64(now.Add(-time.Minute).Unix())}}
	if !(Core{}).ExpiresSoon(expired) {
		t.Fatalf("expired token should be ExpiresSoon")
	}
	// Unknown expiry → do NOT force a refresh on every request.
	unknown := &core.Account{Provider: core.ProviderWBCN, UID: "u4",
		Opaque: map[string]any{"accessToken": "not-a-jwt"}}
	if (Core{}).ExpiresSoon(unknown) {
		t.Fatalf("unknown expiry must not force refresh")
	}
	// NextRefreshAfter = exp - lead.
	got := (Core{}).NextRefreshAfter(far)
	want := now.Add(2 * time.Hour).Add(-wbRefreshLead)
	if got.Sub(want) > time.Second || want.Sub(got) > time.Second {
		t.Fatalf("NextRefreshAfter=%v want ~%v", got, want)
	}
}

// TestExpiresSoonJWTFallback asserts expiry falls back to the JWT exp claim when
// auth.expiresAt is absent.
func TestExpiresSoonJWTFallback(t *testing.T) {
	// {"exp": <now+30s>} base64url, unsigned (signature irrelevant for exp parse).
	payload := `{"exp":` + strconv.FormatInt(time.Now().Add(30*time.Second).Unix(), 10) + `}`
	jwt := "eyJhbGciOiJub25lIn0." + base64.RawURLEncoding.EncodeToString([]byte(payload)) + ".sig"
	acc := &core.Account{Provider: core.ProviderWBCN, UID: "u5",
		Opaque: map[string]any{"accessToken": jwt}}
	if !(Core{}).ExpiresSoon(acc) {
		t.Fatalf("JWT exp 30s away should be ExpiresSoon via exp fallback")
	}
}
