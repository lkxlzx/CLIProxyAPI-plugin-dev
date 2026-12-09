package wb_cn

// session_trace_test.go: the Agent session (X-Session-ID from CLIProxyAPI) is
// the key for the per-session trace/span trio. Two different Agent sessions must
// never share a trace; repeated turns of ONE Agent session must reuse it.

import (
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
)

func specForSession(t *testing.T, acc *core.Account, sessionID, convID string) map[string]string {
	t.Helper()
	body := []byte(`{"model":"deepseek-v4.1-flash","messages":[{"role":"user","content":"hi"}]}`)
	if convID != "" {
		body = []byte(`{"model":"deepseek-v4.1-flash","conversation_id":"` + convID +
			`","messages":[{"role":"user","content":"hi"}]}`)
	}
	spec, err := (Core{}).SpecChatWithSession(acc, body, "deepseek-v4.1-flash", true, sessionID)
	if err != nil {
		t.Fatalf("SpecChatWithSession: %v", err)
	}
	return map[string]string{
		"trace":   spec.Headers.Get("X-B3-TraceId"),
		"parent":  spec.Headers.Get("X-B3-ParentSpanId"),
		"span":    spec.Headers.Get("X-B3-SpanId"),
		"convReq": spec.Headers.Get("X-Conversation-Request-Id"),
		"req":     spec.Headers.Get("X-Request-Id"),
		"convID":  spec.Headers.Get("X-Conversation-Id"),
	}
}

// TestAgentSessionKeysTrace proves the Agent session id drives the trace pair:
// two turns of the same Agent session share trace/parent/conv-request-id even
// when the wire conversation id differs (translated payloads).
func TestAgentSessionKeysTrace(t *testing.T) {
	acc := caAcc()
	a := specForSession(t, acc, "agent-session-A", "conv-1")
	b := specForSession(t, acc, "agent-session-A", "conv-2")

	if a["trace"] != b["trace"] {
		t.Errorf("trace must be keyed on the Agent session: %s vs %s", a["trace"], b["trace"])
	}
	if a["parent"] != b["parent"] {
		t.Errorf("parent must be keyed on the Agent session: %s vs %s", a["parent"], b["parent"])
	}
	if a["convReq"] != b["convReq"] {
		t.Errorf("conv-request-id must be keyed on the Agent session: %s vs %s", a["convReq"], b["convReq"])
	}
	// Span and request id stay per-request.
	if a["span"] == b["span"] {
		t.Error("span must change per request")
	}
	if a["req"] == b["req"] {
		t.Error("request id must change per request")
	}
	// The wire conversation id is still what the body asked for.
	if a["convID"] != "conv-1" || b["convID"] != "conv-2" {
		t.Errorf("wire conv ids = %s / %s, want conv-1 / conv-2", a["convID"], b["convID"])
	}
}

// TestDifferentAgentSessionsDifferentTrace is the isolation half.
func TestDifferentAgentSessionsDifferentTrace(t *testing.T) {
	acc := caAcc()
	a := specForSession(t, acc, "agent-session-A", "")
	b := specForSession(t, acc, "agent-session-B", "")
	if a["trace"] == b["trace"] {
		t.Error("distinct Agent sessions must not share a trace id")
	}
}

// TestTraceFormatMatchesOfficial pins the shape the desktop client emits:
// trace 32 lowercase hex, parent 16, span 16, and b3 embedding them.
func TestTraceFormatMatchesOfficial(t *testing.T) {
	h := specForSession(t, caAcc(), "agent-session-F", "")
	if len(h["trace"]) != 32 {
		t.Errorf("trace len = %d, want 32", len(h["trace"]))
	}
	if len(h["parent"]) != 16 {
		t.Errorf("parent len = %d, want 16", len(h["parent"]))
	}
	if len(h["span"]) != 16 {
		t.Errorf("span len = %d, want 16", len(h["span"]))
	}
	for name, v := range map[string]string{"trace": h["trace"], "parent": h["parent"], "span": h["span"]} {
		for _, c := range v {
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
				t.Fatalf("%s = %q is not lowercase hex", name, v)
			}
		}
	}
}

// TestNoSessionFallsBackToConversation keeps the previous behaviour when the
// host does not forward X-Session-ID.
func TestNoSessionFallsBackToConversation(t *testing.T) {
	acc := caAcc()
	a := specForSession(t, acc, "", "conv-fallback")
	b := specForSession(t, acc, "", "conv-fallback")
	if a["trace"] != b["trace"] {
		t.Error("without a session id the conversation id must still key the trace")
	}
}
