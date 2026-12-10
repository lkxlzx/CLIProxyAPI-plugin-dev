package wb_cn

import (
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
)

// TestDeviceTokenIsolation verifies X-Device-Token is:
//   - stable for the same account across calls/restarts (deterministic body), and
//   - DIFFERENT across accounts (no cross-account device correlation / 关联封号).
//
// The token is NOT byte-identical across calls: like the real TuringShield
// output, seg0 embeds a fresh millisecond timestamp, so two calls one ms apart
// differ. Stability means "same body apart from the timestamp", which is what
// sameDeviceTokenBody checks.
func TestDeviceTokenIsolation(t *testing.T) {
	a1 := &core.Account{Provider: core.ProviderWBCN, UID: "uid-aaaa", Opaque: map[string]any{"accessToken": "tokA"}}
	a2 := &core.Account{Provider: core.ProviderWBCN, UID: "uid-bbbb", Opaque: map[string]any{"accessToken": "tokB"}}
	t1, _ := tokensOf(a1)
	t2, _ := tokensOf(a2)

	// stability: same account twice -> identical body (timestamp may differ)
	d1a := wbDeviceToken(a1, t1)
	d1b := wbDeviceToken(a1, t1)
	if !sameDeviceTokenBody(d1a, d1b) {
		t.Fatalf("device token body not stable for same account:\n  a=%s\n  b=%s", d1a, d1b)
	}
	// isolation: different accounts -> different body
	d2 := wbDeviceToken(a2, t2)
	if sameDeviceTokenBody(d1a, d2) {
		t.Fatalf("device token body COLLIDES across accounts (风控关联)")
	}
	// shape
	if len(d1a) < 50 || d1a[:3] != "v3:" {
		t.Fatalf("device token bad shape")
	}
	t.Logf("acct1 tok len=%d head=%s...", len(d1a), d1a[:12])
	t.Logf("acct2 tok len=%d head=%s...", len(d2), d2[:12])
}

// TestChatHeadersPerAccountDistinct verifies two accounts produce distinct
// device tokens end-to-end through the chat envelope.
func TestChatHeadersPerAccountDistinct(t *testing.T) {
	a1 := &core.Account{Provider: core.ProviderWBCN, UID: "uid-1111", Domain: "www.workbuddy.cn", Opaque: map[string]any{"accessToken": "x1"}}
	a2 := &core.Account{Provider: core.ProviderWBCN, UID: "uid-2222", Domain: "www.workbuddy.cn", Opaque: map[string]any{"accessToken": "x2"}}
	t1, _ := tokensOf(a1)
	t2, _ := tokensOf(a2)
	h1 := chatHeaders(a1, t1, core.Identity{}, "m", "", "", "")
	h2 := chatHeaders(a2, t2, core.Identity{}, "m", "", "", "")
	if sameDeviceTokenBody(h1.Get("X-Device-Token"), h2.Get("X-Device-Token")) {
		t.Fatalf("two accounts share X-Device-Token body — 风控关联")
	}
}
