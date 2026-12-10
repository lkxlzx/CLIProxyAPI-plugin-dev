package wb_cn

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
)

func TestIDEHeadersMatchCapture(t *testing.T) {
	acc := &core.Account{UID: "d05fbfea-a998-4e7a-a051-a9efb34cad8e", Domain: "www.codebuddy.cn"}
	tok := credTokens{AccessToken: "tok", Product: "ide"}
	h := chatHeaders(acc, tok, core.Identity{}, "deepseek-v4.1-flash", "", "", "")

	want := map[string]string{
		"Content-Type":              "application/json",
		"Accept":                    "application/json",
		"User-Agent":                "CodeBuddyIDE/5.0.0 CodeBuddy/2.188.1 Agent/CBC/0.2.0-snapshot-cc24d5e5460152725bfd55a3653c9b6dc74fb8a6",
		"X-Agent-Core":              "agent-cli",
		"X-Agent-Intent":            "craft",
		"X-Agent-Purpose":           "conversation",
		"X-Agent-Runtime":           "other",
		"X-Agent-Type":              "main",
		"X-Auth-Method":             "bearer",
		"X-Private-Data":            "true",
		"X-Ide-Type":                "CodeBuddyIDE",
		"X-Ide-Name":                "CodeBuddyIDE",
		"X-Ide-Version":             "5.0.0",
		"X-Feature-Module":          "",
		"X-Requested-With":          "XMLHttpRequest",
		"X-Product":                 "SaaS",
		"X-Domain":                  "www.codebuddy.cn",
		"X-Stainless-Lang":          "js",
		"X-Stainless-Package-Version": "7.39.0",
		"X-Stainless-OS":            "Windows",
		"X-Stainless-Arch":          "x64",
		"X-Stainless-Runtime":       "node",
		"X-Stainless-Runtime-Version": "v26.3.0",
		"X-Stainless-Retry-Count":   "0",
		"X-B3-Sampled":              "1",
	}
	for k, v := range want {
		if got := h.Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}

	// request-id must mirror message-id; root mirrors conversation-request-id
	if h.Get("X-Request-ID") != h.Get("X-Conversation-Message-ID") {
		t.Errorf("X-Request-ID != X-Conversation-Message-ID")
	}
	if h.Get("X-Root-Request-ID") != h.Get("X-Conversation-Request-ID") {
		t.Errorf("X-Root-Request-ID != X-Conversation-Request-ID")
	}

	// trace family must share one trace id
	tr := h.Get("X-Trace-ID")
	if h.Get("X-B3-TraceId") != tr || h.Get("traceparent")[3:35] != tr {
		t.Errorf("trace ids diverge: x-trace-id=%s b3=%s traceparent=%s",
			tr, h.Get("X-B3-TraceId"), h.Get("traceparent"))
	}

	// userinfo must decode to {"uin":...,"token_source":"bearer"}
	raw, err := base64.StdEncoding.DecodeString(h.Get("X-Userinfo"))
	if err != nil {
		t.Fatalf("X-Userinfo not base64: %v", err)
	}
	wantUI := `{"uin":"d05fbfea-a998-4e7a-a051-a9efb34cad8e","token_source":"bearer"}`
	if string(raw) != wantUI {
		t.Errorf("X-Userinfo = %s, want %s", raw, wantUI)
	}

	// baggage shape
	bg := h.Get("baggage")
	for _, frag := range []string{"x-agent-intent=craft", "codebuddy.session_id=", "codebuddy.conversation_request_id="} {
		if !hasFrag(bg, frag) {
			t.Errorf("baggage missing %q: %s", frag, bg)
		}
	}

	// must NOT carry the old path-A extras
	for _, banned := range []string{"X-Model-ID", "X-Env-ID", "X-Product-Version", "X-Request-Trace-Id", "Accept-Encoding", "Accept-Language", "Sec-Fetch-Mode", "monitor_httpSendTime", "monitor_promptPrepareStartTime"} {
		if h.Get(banned) != "" {
			t.Errorf("header %s should not be sent on path B (got %q)", banned, h.Get(banned))
		}
	}
	t.Logf("final ide header count = %d", len(h))
}

func hasFrag(s, sub string) bool { return strings.Contains(s, sub) }
