package wb_intl

import (
	"strings"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
)

func TestIntlChatHeaderFingerprint(t *testing.T) {
	acc := &core.Account{Provider: core.ProviderWBIntl, UID: "u-9", Domain: "www.workbuddy.ai",
		Opaque: map[string]any{"accessToken": "eyJ.intl.tok", "enterpriseId": ""}}
	tk, _ := tokensOf(acc)
	h := chatHeaders(acc, tk, core.Identity{}, "auto", "")

	if h.Get("User-Agent") != "WorkBuddy/5.9.4 workbuddy-ai/5.9.4 CLI/2.165.0" {
		t.Errorf("intl UA wrong: %q", h.Get("User-Agent"))
	}
	if h.Get("X-Ide-Version") != "5.9.4" {
		t.Errorf("intl X-IDE-Version wrong: %q", h.Get("X-Ide-Version"))
	}
	if h.Get("X-Private-Data") != "true" {
		t.Errorf("intl X-Private-Data must be true")
	}
	if h.Get("Caller_Method") != "" || len(h.Values("Caller_Method")) != 0 {
		t.Errorf("intl must NOT send caller_method")
	}
	if h.Get("X-Device-Token") != "" || len(h.Values("X-Device-Token")) != 0 {
		t.Errorf("intl must NOT send X-Device-Token")
	}
	// still present: trace family, stainless, baggage
	for _, k := range []string{"X-Trace-Id", "X-B3-Traceid", "Traceparent", "B3", "Baggage", "X-Stainless-Lang", "X-Root-Request-Id"} {
		if len(h.Values(k)) == 0 {
			t.Errorf("intl missing %q", k)
		}
	}
}

func TestIntlBillingHeaderFingerprint(t *testing.T) {
	acc := &core.Account{Provider: core.ProviderWBIntl, UID: "u-9",
		Opaque: map[string]any{"accessToken": "eyJ.intl.tok", "domain": "www.workbuddy.ai"}}
	tk, _ := tokensOf(acc)
	h := billingHeaders(acc, tk)
	if h.Get("Accept") != "application/json" {
		t.Errorf("intl billing Accept wrong")
	}
	if h.Get("X-Product") != "" || len(h.Values("X-Product")) != 0 {
		t.Errorf("intl billing must NOT send X-Product")
	}
	if h.Get("Origin") != "" || h.Get("Referer") != "" {
		t.Errorf("intl billing must NOT send Origin/Referer")
	}
	if len(h.Values("X-Device-Token")) != 0 {
		t.Errorf("intl billing must NOT send device token")
	}
	_ = strings.TrimSpace
}
