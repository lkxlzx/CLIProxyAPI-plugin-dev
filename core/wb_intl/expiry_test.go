package wb_intl

import (
	"testing"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
)

// TestExpiresSoonCapability asserts the intl core satisfies
// core.RefreshableCredential / RefreshPlanner so proactive refresh reaches it.
func TestExpiresSoonCapability(t *testing.T) {
	var _ core.RefreshableCredential = Core{}
	var _ core.RefreshPlanner = Core{}

	now := time.Now()
	soon := &core.Account{Provider: core.ProviderWBIntl, UID: "u1",
		Opaque: map[string]any{"accessToken": "tok", "expiresAt": float64(now.Add(2 * time.Minute).Unix())}}
	if !(Core{}).ExpiresSoon(soon) {
		t.Fatalf("2m token should be ExpiresSoon")
	}
	far := &core.Account{Provider: core.ProviderWBIntl, UID: "u2",
		Opaque: map[string]any{"accessToken": "tok", "expiresAt": float64(now.Add(2 * time.Hour).Unix())}}
	if (Core{}).ExpiresSoon(far) {
		t.Fatalf("2h token should NOT be ExpiresSoon")
	}
	unknown := &core.Account{Provider: core.ProviderWBIntl, UID: "u3",
		Opaque: map[string]any{"accessToken": "not-a-jwt"}}
	if (Core{}).ExpiresSoon(unknown) {
		t.Fatalf("unknown expiry must not force refresh")
	}
}
