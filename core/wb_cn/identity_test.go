package wb_cn

import (
	"strings"
	"testing"

	"github.com/lkxlzx/workbuddy-plugin/v3/core"
)

// TestChatHeaderFingerprint asserts the CN chat envelope carries every header
// the official workbuddy desktop client sends (V2 client_identity default case),
// with the correct values that are load-bearing for the anti-abuse fingerprint.
func TestChatHeaderFingerprint(t *testing.T) {
	acc := &core.Account{Provider: core.ProviderWBCN, UID: "u-1", Domain: "www.workbuddy.cn",
		Opaque: map[string]any{"accessToken": "eyJ.test.tok", "enterpriseId": ""}}
	tk, _ := tokensOf(acc)
	// inject token
	acc.Opaque["accessToken"] = "eyJ.test.tok"
	tk, _ = tokensOf(acc)
	h := chatHeaders(acc, tk, core.Identity{}, "hy4std", "")

	want := map[string]string{
		"Content-Type":            "application/json",
		"X-Product":               "SaaS",
		"X-Domain":                "www.workbuddy.cn",
		"X-User-Id":               "u-1",
		"Authorization":           "Bearer eyJ.test.tok",
		"X-Agent-Intent":          "craft",
		"X-Agent-Purpose":         "conversation",
		"X-Agent-Type":            "main",
		"X-Agent-Runtime":         "local-agent",
		"X-Ide-Type":              "WorkBuddy",
		"X-Ide-Name":              "WorkBuddy",
		"X-Ide-Version":           "5.9.3",
		"User-Agent":              "WorkBuddy/5.9.3 WorkBuddy/5.9.3 CLI/2.165.0",
		"Accept":                  "application/json",
		"Accept-Encoding":         "gzip, compress, deflate, br",
		"X-Requested-With":        "XMLHttpRequest",
		"X-Codebuddy-Request":     "1",
		"Acp-Connection-Id":       "",
		"Caller_Method":           "",
		"X-Private-Data":          "false",
		"X-Stainless-Lang":        "js",
		"X-Stainless-Runtime":     "node",
		"X-Stainless-Retry-Count": "0",
	}
	for k, v := range want {
		got := h.Get(k)
		if k == "Acp-Connection-Id" || k == "Caller_Method" {
			if !headerPresent(h, k) {
				t.Errorf("missing header %q", k)
			}
			continue
		}
		if got != v {
			t.Errorf("header %q = %q, want %q", k, got, v)
		}
	}
	// headers that must be PRESENT (non-empty or just present)
	for _, k := range []string{"X-Conversation-ID", "X-Conversation-Request-ID", "X-Root-Request-ID",
		"X-Conversation-Message-ID", "X-Request-ID", "Baggage", "X-Trace-Id", "X-B3-Traceid",
		"X-B3-Spanid", "X-B3-Sampled", "Traceparent", "B3", "X-B3-Parentspanid", "X-Device-Token",
		"X-Stainless-Os", "X-Stainless-Arch", "X-Stainless-Package-Version", "X-Stainless-Runtime-Version"} {
		if !headerPresent(h, k) {
			t.Errorf("missing required header %q", k)
		}
	}
	// X-Root-Request-ID must equal X-Conversation-Request-ID
	if h.Get("X-Root-Request-ID") != h.Get("X-Conversation-Request-ID") {
		t.Errorf("X-Root-Request-ID != X-Conversation-Request-ID")
	}
	// baggage must reference the session id
	if !strings.Contains(h.Get("Baggage"), "codebuddy.session_id=") {
		t.Errorf("baggage malformed: %q", h.Get("Baggage"))
	}
	// X-Device-Token must be the synthesized v3: shape
	if !strings.HasPrefix(h.Get("X-Device-Token"), "v3:") {
		t.Errorf("device token not v3 shape: %q", h.Get("X-Device-Token")[:10])
	}
}

func headerPresent(h interface{ Get(string) string }, k string) bool {
	// headerPresent checks presence even for empty values.
	return h.Get(k) != "" || h.Get(k) == "" && hasKey(h, k)
}

func hasKey(h interface{ Get(string) string }, k string) bool {
	type hv interface{ Values(string) []string }
	if v, ok := h.(hv); ok {
		return len(v.Values(k)) > 0
	}
	return false
}

// TestBillingHeaderFingerprint asserts the CN billing envelope matches V2
// applyBillingShell+Identity+Finishing: NO Origin/Referer, Accept=application/json,
// X-Product=SaaS, X-Request-ID present, device token present.
func TestBillingHeaderFingerprint(t *testing.T) {
	acc := &core.Account{Provider: core.ProviderWBCN, UID: "u-1", Domain: "www.codebuddy.cn",
		Opaque: map[string]any{"accessToken": "eyJ.test.tok", "domain": "www.codebuddy.cn"}}
	tk, _ := tokensOf(acc)
	h := billingHeaders(acc, tk)
	if h.Get("Content-Type") != "application/json" {
		t.Errorf("billing Content-Type != application/json")
	}
	if h.Get("Accept") != "application/json" {
		t.Errorf("billing Accept=%q want application/json", h.Get("Accept"))
	}
	if h.Get("X-Product") != "SaaS" {
		t.Errorf("billing X-Product != SaaS")
	}
	if h.Get("Origin") != "" || h.Get("Referer") != "" {
		t.Errorf("billing must NOT send Origin/Referer")
	}
	if h.Get("X-Request-Id") == "" {
		t.Errorf("billing missing X-Request-ID")
	}
	if h.Get("X-User-Id") != "u-1" {
		t.Errorf("billing X-User-Id wrong")
	}
	if !strings.HasPrefix(h.Get("X-Device-Token"), "v3:") {
		t.Errorf("billing missing v3 device token")
	}
}
