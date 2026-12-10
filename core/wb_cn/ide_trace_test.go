package wb_cn

// ide_trace_test.go: the CodeBuddy IDE scopes trace/parent to ONE USER
// INTERACTION (conversationRequestID), not to the conversation.
//
// Capture 2026-12-08..09, 157 main requests / 45 user inputs:
//
//	conv-request-id -> trace  is 1:1   (45 groups, one trace each)
//	one prompt can drive 1..18 model calls, all sharing one trace/parent
//	span changes on every model call

import (
	"net/http"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
)

// All model calls inside one prompt share trace and parent.
func TestIDETraceStableWithinInteraction(t *testing.T) {
	const conv = "8902bb6d-be61-4fe5-8a8d-b6fd8f6b1e25"
	const reqID = "01a258037d5e7bc4a82570c679754f4f"

	first := http.Header{}
	applyIDETrace(first, conv, reqID)

	for i := 0; i < 5; i++ {
		h := http.Header{}
		applyIDETrace(h, conv, reqID)
		if h.Get("X-Trace-ID") != first.Get("X-Trace-ID") {
			t.Fatalf("turn %d: trace changed within one interaction: %s -> %s",
				i, first.Get("X-Trace-ID"), h.Get("X-Trace-ID"))
		}
		if h.Get("X-B3-ParentSpanId") != first.Get("X-B3-ParentSpanId") {
			t.Fatalf("turn %d: parent changed within one interaction", i)
		}
		if h.Get("X-B3-SpanId") == first.Get("X-B3-SpanId") {
			t.Fatalf("turn %d: span must change per request", i)
		}
	}
}

// A new user input in the SAME conversation gets a new trace.
func TestIDETraceChangesAcrossInteractions(t *testing.T) {
	const conv = "8902bb6d-be61-4fe5-8a8d-b6fd8f6b1e25"

	a := http.Header{}
	applyIDETrace(a, conv, "req-A")
	b := http.Header{}
	applyIDETrace(b, conv, "req-B")

	if a.Get("X-Trace-ID") == b.Get("X-Trace-ID") {
		t.Error("two interactions in one conversation must not share a trace")
	}
	if a.Get("X-B3-ParentSpanId") == b.Get("X-B3-ParentSpanId") {
		t.Error("two interactions in one conversation must not share a parent span")
	}
}

// Format must match the capture: trace 32 hex, span/parent 16 hex, b3 and
// traceparent derived from the same trace+span pair.
func TestIDETraceFormatAndDerivation(t *testing.T) {
	h := http.Header{}
	applyIDETrace(h, "conv", "req")

	trace := h.Get("X-Trace-ID")
	span := h.Get("X-B3-SpanId")
	parent := h.Get("X-B3-ParentSpanId")

	if len(trace) != 32 {
		t.Errorf("trace len=%d want 32", len(trace))
	}
	if len(span) != 16 || len(parent) != 16 {
		t.Errorf("span=%d parent=%d want 16/16", len(span), len(parent))
	}
	for _, v := range []string{trace, span, parent} {
		for _, c := range v {
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
				t.Fatalf("%q is not lowercase hex", v)
			}
		}
	}
	if h.Get("X-B3-TraceId") != trace {
		t.Error("x-b3-traceid must equal x-trace-id")
	}
	if got := h.Get("traceparent"); got != "00-"+trace+"-"+span+"-01" {
		t.Errorf("traceparent=%q", got)
	}
	if got := h.Get("b3"); got != trace+"-"+span+"-1-"+parent {
		t.Errorf("b3=%q", got)
	}
	// trace must not be a UUIDv7 derivative: the capture shows no time prefix.
	if trace[:1] == "0" && trace[12] == '7' {
		t.Errorf("trace looks like UUIDv7 (time-ordered): %s", trace)
	}
}

// baggage carries the conversation id and the conversation-request id.
func TestIDEBaggageContent(t *testing.T) {
	h := http.Header{}
	applyIDETrace(h, "conv-xyz", "req-abc")
	want := "x-agent-intent=craft,codebuddy.session_id=conv-xyz," +
		"codebuddy.conversation_request_id=req-abc"
	if got := h.Get("baggage"); got != want {
		t.Errorf("baggage=%q want %q", got, want)
	}
}

// The IDE title-generation call omits X-Root-Request-Id, matching WorkBuddy.
// Captured 2/2 on the 2026-12-09 IDE traffic.
func TestIDERootRequestIDOmittedForTopic(t *testing.T) {
	acc := &core.Account{UID: "u", Domain: "www.codebuddy.cn"}
	tk := credTokens{AccessToken: "tok", Product: "ide"}

	conv := chatHeaders(acc, tk, core.Identity{}, "deepseek-v4.1-flash", "c", "r", "conversation")
	if conv.Get("X-Root-Request-ID") == "" {
		t.Error("normal conversation must send X-Root-Request-ID")
	}

	topic := chatHeaders(acc, tk, core.Identity{}, "deepseek-v4.1-flash", "c", "r", "conversation_topic")
	if topic.Get("X-Root-Request-ID") != "" {
		t.Errorf("title-generation call must omit X-Root-Request-ID, got %q",
			topic.Get("X-Root-Request-ID"))
	}
}
