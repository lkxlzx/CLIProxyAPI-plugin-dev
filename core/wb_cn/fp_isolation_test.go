package wb_cn

import (
	"testing"

	"github.com/lkxlzx/workbuddy-plugin/v3/core"
)

// TestDeviceTokenIsolation verifies X-Device-Token is:
//   - stable for the same account across calls/restarts (deterministic), and
//   - DIFFERENT across accounts (no cross-account device correlation / 关联封号).
func TestDeviceTokenIsolation(t *testing.T) {
	a1 := &core.Account{Provider: core.ProviderWBCN, UID: "uid-aaaa", Opaque: map[string]any{"accessToken": "tokA"}}
	a2 := &core.Account{Provider: core.ProviderWBCN, UID: "uid-bbbb", Opaque: map[string]any{"accessToken": "tokB"}}
	t1, _ := tokensOf(a1)
	t2, _ := tokensOf(a2)

	// stability: same account twice -> identical
	d1a := wbDeviceToken(a1, t1)
	d1b := wbDeviceToken(a1, t1)
	if d1a != d1b {
		t.Fatalf("device token not stable for same account")
	}
	// isolation: different accounts -> different
	d2 := wbDeviceToken(a2, t2)
	if d1a == d2 {
		t.Fatalf("device token COLLIDES across accounts (风控关联)")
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
	h1 := chatHeaders(a1, t1, core.Identity{}, "m", "")
	h2 := chatHeaders(a2, t2, core.Identity{}, "m", "")
	if h1.Get("X-Device-Token") == h2.Get("X-Device-Token") {
		t.Fatalf("two accounts share X-Device-Token — 风控关联")
	}
}
