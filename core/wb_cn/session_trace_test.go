package wb_cn

// session_trace_test.go: three-layer id scoping for the WorkBuddy desktop
// outlet, re-verified 2026-12-10 on 171 model requests / 5 conversations /
// 13 user interactions.
//
//	per conversation: X-Conversation-Id
//	per interaction:  X-Conversation-Request-Id, X-Root-Request-Id,
//	                  X-Trace-Id / X-B3-TraceId, X-B3-ParentSpanId, baggage
//	per request:      X-Conversation-Message-Id / X-Request-Id, X-B3-SpanId
//
// The earlier version of this file asserted conv-request-id was per-conversation
// and the trace was keyed on the Agent session. Both came from a 45-request
// sample that was actually ONE prompt's tool loop, so those assertions were
// wrong and have been replaced.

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
		"rootReq": spec.Headers.Get("X-Root-Request-Id"),
		"req":     spec.Headers.Get("X-Request-Id"),
		"msg":     spec.Headers.Get("X-Conversation-Message-Id"),
		"convID":  spec.Headers.Get("X-Conversation-Id"),
	}
}

// One interaction keeps trace/parent/conv-request-id across its tool loop, even
// when the wire conversation id differs (translated payloads).
func TestInteractionKeysTrace(t *testing.T) {
	acc := caAcc()
	a := specForSession(t, acc, "interaction-1", "conv-1")
	b := specForSession(t, acc, "interaction-1", "conv-2")

	if a["trace"] != b["trace"] {
		t.Errorf("trace must be keyed on the interaction: %s vs %s", a["trace"], b["trace"])
	}
	if a["parent"] != b["parent"] {
		t.Errorf("parent must be keyed on the interaction: %s vs %s", a["parent"], b["parent"])
	}
	if a["convReq"] != b["convReq"] {
		t.Error("conv-request-id must be stable within one interaction")
	}
	if a["rootReq"] != a["convReq"] {
		t.Errorf("root-request-id %s must equal conv-request-id %s", a["rootReq"], a["convReq"])
	}
	// Span / request id / message id stay per-request.
	if a["span"] == b["span"] {
		t.Error("span must change per request")
	}
	if a["req"] == b["req"] {
		t.Error("request id must change per request")
	}
	if a["msg"] != a["req"] {
		t.Error("request id must equal conversation-message-id")
	}
	// The desktop client owns one conversation per host session: a body-level
	// conversation_id is a host control, not a new wire conversation.
	if a["convID"] != "conv-1" || b["convID"] != a["convID"] {
		t.Errorf("wire conv ids = %s / %s, want a stable session conversation", a["convID"], b["convID"])
	}
}

// Distinct interactions must not share a trace, even inside one conversation.
func TestDifferentInteractionsDifferentTrace(t *testing.T) {
	acc := caAcc()
	a := specForSession(t, acc, "interaction-A", "conv-same")
	b := specForSession(t, acc, "interaction-B", "conv-same")
	if a["trace"] == b["trace"] {
		t.Error("distinct interactions must not share a trace id")
	}
	if a["parent"] == b["parent"] {
		t.Error("distinct interactions must not share a parent span")
	}
	if a["convReq"] == b["convReq"] {
		t.Error("distinct interactions must not share a conversation-request-id")
	}
}

// TestTraceFormatMatchesOfficial pins the shape the desktop client emits:
// trace 32 lowercase hex, parent 16, span 16.
func TestTraceFormatMatchesOfficial(t *testing.T) {
	h := specForSession(t, caAcc(), "interaction-F", "")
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
