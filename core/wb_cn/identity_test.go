package wb_cn

import (
	"regexp"
	"strings"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
)

// TestChatHeaderFingerprint pins the CN desktop chat envelope to the header set
// captured from WorkBuddy 5.12.3 on 2026-12-07 (exactly 28 headers on the wire,
// plus Authorization). Any drift here is a client-fingerprint mismatch.
func TestChatHeaderFingerprint(t *testing.T) {
	acc := &core.Account{
		Provider: core.ProviderWBCN,
		UID:      "u-1",
		Domain:   "www.workbuddy.cn",
		Opaque:   map[string]any{"accessToken": "eyJ.test.tok", "enterpriseId": ""},
	}
	tk, _ := tokensOf(acc)
	h := chatHeaders(acc, tk, core.Identity{}, "hy4std", "", "", "conversation")

	// Exact values observed on the wire.
	want := map[string]string{
		"Content-Type":       "application/json",
		"Accept":             "application/json",
		"User-Agent":         "WorkBuddy/5.12.3 WorkBuddy/5.12.3 CLI/2.181.0",
		"X-Client-Version":   "5.12.3",
		"X-Client-Platform":  "windows",
		"X-Client-Product":   "WorkBuddy",
		"X-Product":          "SaaS",
		"X-Domain":           "www.workbuddy.cn",
		"X-User-Id":          "u-1",
		"Authorization":      "Bearer eyJ.test.tok",
		"X-Agent-Intent":     "craft",
		"X-Agent-Purpose":    "conversation",
		"X-Agent-Runtime":    "local-agent",
		"X-Ide-Type":         "WorkBuddy",
		"X-Ide-Name":         "WorkBuddy",
		"X-Ide-Version":      "5.12.3",
		"X-Private-Data":     "false",
	}
	for k, v := range want {
		if got := h.Get(k); got != v {
			t.Errorf("header %q = %q, want %q", k, got, v)
		}
	}

	// Headers the desktop client never sends on model traffic.
	//
	// X-Stainless-*, Baggage, X-Root-Request-ID and X-Agent-Type WERE on this
	// list; the 2026-12-10 capture (171 requests) shows the current 5.12.3
	// build forwards all of them. Only the items below remain absent.
	forbidden := []string{
		"X-Stainless-Timeout",
		"Caller_Method", "Acp-Connection-Id",
		"Content-Encoding", "Accept-Encoding",
		"Origin", "Referer",
	}
	for _, k := range forbidden {
		if headerPresent(h, k) {
			t.Errorf("header %q must NOT be sent (official client omits it)", k)
		}
	}

	// Headers the current build DOES send.
	required := []string{
		"X-Stainless-Lang", "X-Stainless-OS", "X-Stainless-Arch",
		"X-Stainless-Runtime", "X-Stainless-Runtime-Version",
		"X-Stainless-Package-Version", "X-Stainless-Retry-Count",
		"Baggage", "X-Root-Request-ID", "X-Agent-Type", "X-Auth-Method",
		"X-Userinfo",
	}
	for _, k := range required {
		if !headerPresent(h, k) {
			t.Errorf("header %q must be sent (present in the 2026-12-10 capture)", k)
		}
	}

	// Trace family must be complete.
	for _, k := range []string{
		"X-Trace-ID", "X-B3-TraceId", "X-B3-SpanId", "X-B3-Sampled",
		"X-B3-ParentSpanId", "traceparent", "b3",
	} {
		if h.Get(k) == "" {
			t.Errorf("missing trace header %q", k)
		}
	}

	// ID shapes.
	hex32 := regexp.MustCompile(`^[0-9a-f]{32}$`)
	if !hex32.MatchString(h.Get("X-Request-ID")) {
		t.Errorf("X-Request-ID %q is not 32 lowercase hex", h.Get("X-Request-ID"))
	}
	if h.Get("X-Request-ID") != h.Get("X-Conversation-Message-ID") {
		t.Errorf("X-Request-ID must equal X-Conversation-Message-ID")
	}
	if !hex32.MatchString(h.Get("X-Conversation-Request-ID")) {
		t.Errorf("X-Conversation-Request-ID %q is not 32 hex", h.Get("X-Conversation-Request-ID"))
	}
	// X-Conversation-ID is a dashed UUID.
	dashed := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	if !dashed.MatchString(h.Get("X-Conversation-ID")) {
		t.Errorf("X-Conversation-ID %q is not a dashed UUID", h.Get("X-Conversation-ID"))
	}

	// Device token must be v3 shape.
	if !strings.HasPrefix(h.Get("X-Device-Token"), "v3:") {
		t.Errorf("device token not v3 shape")
	}
}

func headerPresent(h interface{ Get(string) string }, k string) bool {
	type hv interface{ Values(string) []string }
	if v, ok := h.(hv); ok {
		return len(v.Values(k)) > 0
	}
	return h.Get(k) != ""
}

// TestChatHeaderCount asserts the envelope stays close to the observed 28-header
// set — a large deviation signals accidental additions.
func TestChatHeaderCount(t *testing.T) {
	acc := &core.Account{
		Provider: core.ProviderWBCN,
		UID:      "u-1",
		Domain:   "www.workbuddy.cn",
		Opaque:   map[string]any{"accessToken": "eyJ.test.tok"},
	}
	tk, _ := tokensOf(acc)
	h := chatHeaders(acc, tk, core.Identity{}, "m", "", "", "")
	n := len(h)
	// 2026-12-10 capture: 42 fingerprint headers (45 on the wire counting
	// host/content-length/connection). Optional device token can add one.
	if n < 41 || n > 43 {
		names := make([]string, 0, n)
		for k := range h {
			names = append(names, k)
		}
		t.Errorf("header count = %d, want 24..30; got: %v", n, names)
	}
}

// TestBillingHeaderFingerprint asserts the CN billing envelope matches V2
// applyBillingShell+Identity+Finishing: NO Origin/Referer, Accept=application/json,
// X-Product=SaaS, X-Request-ID present, device token present.
func TestBillingHeaderFingerprint(t *testing.T) {
	acc := &core.Account{
		Provider: core.ProviderWBCN,
		UID:      "u-1",
		Domain:   "www.codebuddy.cn",
		Opaque:   map[string]any{"accessToken": "eyJ.test.tok", "domain": "www.codebuddy.cn"},
	}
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
