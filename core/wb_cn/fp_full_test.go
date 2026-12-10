package wb_cn

import (
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
)

// TestFullFingerprintIsolation audits every per-account fingerprint axis:
//   - X-Device-Token: stable per account, distinct across accounts (the only
//     account-bound chat header — Turing Shield device binding).
//   - Per-request ids (messageID/request/trace/b3/traceparent): must DIFFER on
//     every request (a real client mints a fresh id per send) and never be
//     shared statically across requests — this also prevents cross-account
//     correlation. (Acp-Connection-Id is desktop-only ACP transport state and is
//     NOT sent on model traffic, so it is deliberately excluded here.)
func TestFullFingerprintIsolation(t *testing.T) {
	a1 := &core.Account{Provider: core.ProviderWBCN, UID: "acct-one", Domain: "www.workbuddy.cn", Opaque: map[string]any{"accessToken": "t1"}}
	a2 := &core.Account{Provider: core.ProviderWBCN, UID: "acct-two", Domain: "www.workbuddy.cn", Opaque: map[string]any{"accessToken": "t2"}}
	t1, _ := tokensOf(a1)
	t2, _ := tokensOf(a2)

	// Device token: stable per account body + distinct across accounts.
	if !sameDeviceTokenBody(wbDeviceToken(a1, t1), wbDeviceToken(a1, t1)) {
		t.Fatal("device token body unstable per account")
	}
	if sameDeviceTokenBody(wbDeviceToken(a1, t1), wbDeviceToken(a2, t2)) {
		t.Fatal("device token body shared across accounts")
	}

	// Per-request ids: two requests from the SAME account must have DIFFERENT
	// message/request/trace ids (not a fixed per-account value).
	h1 := chatHeaders(a1, t1, core.Identity{}, "m", "", "", "")
	h2 := chatHeaders(a1, t1, core.Identity{}, "m", "", "", "")
	for _, k := range []string{
		"X-Conversation-Message-Id", "X-Request-Id", "X-Conversation-Request-Id",
		"X-Trace-Id", "X-B3-Traceid", "X-B3-Spanid", "X-B3-Parentspanid",
		"Traceparent", "B3",
	} {
		if h1.Get(k) == h2.Get(k) {
			t.Errorf("per-request id %q is constant across requests (should be fresh per send)", k)
		}
	}

	// Cross-account: per-request ids must also never match (fresh random).
	ha := chatHeaders(a1, t1, core.Identity{}, "m", "", "", "")
	hb := chatHeaders(a2, t2, core.Identity{}, "m", "", "", "")
	if ha.Get("X-Request-Id") == hb.Get("X-Request-Id") {
		t.Error("request id collides across accounts")
	}
}

// sameDeviceTokenBody compares two v3 tokens ignoring the timestamp header
// (bytes 3..8), because the real SDK stamps a fresh time on every fetch.
func sameDeviceTokenBody(a, b string) bool {
	sa, _, za := splitV3Raw(a)
	sb, _, zb := splitV3Raw(b)
	if sa == nil || sb == nil || len(sa) != len(sb) || len(sa) < 9 {
		return false
	}
	return string(sa[9:]) == string(sb[9:]) && string(za) == string(zb)
}

// TestSharedRealDeviceTokenDeduped verifies that if two accounts import the SAME
// real device token, the second account is NOT allowed to share it (which would
// correlate them) and instead gets a synthesized per-account token.
func TestSharedRealDeviceTokenDeduped(t *testing.T) {
	shared := "v3:REALSHAREDTOKEN#0#REALSHARED"
	a1 := &core.Account{Provider: core.ProviderWBCN, UID: "dedup-A", Opaque: map[string]any{"accessToken": "a", "deviceToken": shared}}
	a2 := &core.Account{Provider: core.ProviderWBCN, UID: "dedup-B", Opaque: map[string]any{"accessToken": "b", "deviceToken": shared}}
	t1, _ := tokensOf(a1)
	t2, _ := tokensOf(a2)
	d1 := wbDeviceToken(a1, t1)
	d2 := wbDeviceToken(a2, t2)
	if d1 != shared {
		t.Fatalf("first account should keep its real token")
	}
	if d2 == shared {
		t.Fatalf("second account must NOT reuse the shared real device token")
	}
	// Compare bodies only: the synthetic token restamps the timestamp每 call.
	if !sameDeviceTokenBody(d2, wbSyntheticDeviceToken("workbuddy-cn|dedup-B")) {
		t.Fatalf("second account should get its own synthesized token")
	}
}
