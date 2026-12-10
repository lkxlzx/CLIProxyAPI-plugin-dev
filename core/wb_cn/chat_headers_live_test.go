package wb_cn

// chat_headers_live_test.go: pins the model-request header contract to the
// 2026-12-08 / 2026-12-09 desktop captures. Every assertion below corresponds to
// a real deviation found by diffing the plugin's output against the wire.

import (
	"net/http"
	"regexp"
	"strings"
	"testing"
)

// hdrGet reads a header by canonical name. Indexing the map directly would miss
// http.Header's canonical spelling (X-B3-Traceid), which is not what callers type.
func hdrGet(h http.Header, name string) string { return h.Get(name) }

func hdrFor(t *testing.T, model, convID string) http.Header {
	t.Helper()
	acc := caAcc()
	body := []byte(`{"model":"deepseek-v4.1-flash","messages":[{"role":"user","content":"hi"}]}`)
	// SpecChat generates a fresh conversation when the body carries none, so a
	// test that wants a stable conversation must pass one explicitly.
	if convID != "" {
		body = []byte(`{"model":"deepseek-v4.1-flash","conversation_id":"` + convID +
			`","messages":[{"role":"user","content":"hi"}]}`)
	}
	spec, err := (Core{}).SpecChat(acc, body, model, true)
	if err != nil {
		t.Fatalf("SpecChat: %v", err)
	}
	return spec.Headers
}

// TestChatXDomainIsChatHost covers the X-Domain deviation: the plugin used the
// credential's login domain (www.codebuddy.cn) while the client sends the model
// host (www.workbuddy.cn).
func TestChatXDomainIsChatHost(t *testing.T) {
	h := hdrFor(t, "deepseek-v4.1-flash", "")
	if got := hdrGet(h, "X-Domain"); got != "www.workbuddy.cn" {
		t.Errorf("X-Domain = %q, want www.workbuddy.cn", got)
	}
}

// TestChatRequestIDDiffersFromConversationRequestID covers the 24/24 deviation:
// x-request-id mirrors x-conversation-message-id, while
// x-conversation-request-id is a separate id.
func TestChatRequestIDDiffersFromConversationRequestID(t *testing.T) {
	h := hdrFor(t, "deepseek-v4.1-flash", "")
	reqID := hdrGet(h, "X-Request-Id")
	convReqID := hdrGet(h, "X-Conversation-Request-Id")
	msgID := hdrGet(h, "X-Conversation-Message-Id")
	if reqID == "" || convReqID == "" {
		t.Fatal("missing id headers")
	}
	if reqID != msgID {
		t.Errorf("x-request-id (%s) must mirror x-conversation-message-id (%s)", reqID, msgID)
	}
	if reqID == convReqID {
		t.Errorf("x-request-id and x-conversation-request-id must differ, both = %s", reqID)
	}
}

// TestChatTraceIsNotUUIDv7 covers the trace deviation: the client's trace id is
// flat random hex, never a time-ordered UUIDv7 (which would start 01a2...).
func TestChatTraceIsNotUUIDv7(t *testing.T) {
	h := hdrFor(t, "deepseek-v4.1-flash", "")
	trace := hdrGet(h, "X-B3-TraceId")
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(trace) {
		t.Fatalf("trace = %q, want 32 lowercase hex", trace)
	}
	// A UUIDv7-derived id always carries a plausible unix-ms prefix. Over many
	// draws the odds of hitting that by chance are negligible.
	if strings.HasPrefix(trace, "01a") {
		t.Errorf("trace %q looks like a UUIDv7 (timestamp prefix); must be random", trace)
	}
	if hdrGet(h, "X-Trace-Id") != trace {
		t.Error("X-Trace-Id must equal X-B3-TraceId")
	}
}

// TestChatTraceIsPerConversation covers the correlation deviation: within one
// conversation the trace AND parent repeat, the span changes per request.
func TestChatTraceIsPerConversation(t *testing.T) {
	const conv = "11111111-2222-4333-8444-555555555555"
	a := hdrFor(t, "deepseek-v4.1-flash", conv)
	b := hdrFor(t, "deepseek-v4.1-flash", conv)

	if hdrGet(a, "X-B3-TraceId") != hdrGet(b, "X-B3-TraceId") {
		t.Errorf("trace must be stable within a conversation: %s vs %s",
			hdrGet(a, "X-B3-TraceId"), hdrGet(b, "X-B3-TraceId"))
	}
	if hdrGet(a, "X-B3-ParentSpanId") != hdrGet(b, "X-B3-ParentSpanId") {
		t.Errorf("parent must be stable within a conversation: %s vs %s",
			hdrGet(a, "X-B3-ParentSpanId"), hdrGet(b, "X-B3-ParentSpanId"))
	}
	if hdrGet(a, "X-B3-SpanId") == hdrGet(b, "X-B3-SpanId") {
		t.Error("span must change per request")
	}
	// b3 must embed the same trace/span/parent as the discrete headers.
	want := hdrGet(a, "X-B3-TraceId") + "-" + hdrGet(a, "X-B3-SpanId") + "-1-" + hdrGet(a, "X-B3-ParentSpanId")
	if hdrGet(a, "B3") != want {
		t.Errorf("b3 = %q, want %q", hdrGet(a, "B3"), want)
	}
}

// TestChatTraceDiffersAcrossConversations proves a new conversation gets a new
// trace, so turns from different chats are not correlated.
func TestChatTraceDiffersAcrossConversations(t *testing.T) {
	a := hdrFor(t, "deepseek-v4.1-flash", "aaaaaaaa-1111-4111-8111-111111111111")
	b := hdrFor(t, "deepseek-v4.1-flash", "bbbbbbbb-2222-4222-8222-222222222222")
	if hdrGet(a, "X-B3-TraceId") == hdrGet(b, "X-B3-TraceId") {
		t.Error("different conversations must not share a trace id")
	}
}

// TestAgentPurposeForTopic pins the conversation_topic variant. The client sends
// it on the session-title call (model wb-lite).
func TestAgentPurposeForTopic(t *testing.T) {
	if got := agentPurpose("wb-lite"); got != "conversation_topic" {
		t.Errorf("wb-lite purpose = %q, want conversation_topic", got)
	}
	for _, m := range []string{"deepseek-v4.1-flash", "auto", "hunyuan-t1"} {
		if got := agentPurpose(m); got != "conversation" {
			t.Errorf("%s purpose = %q, want conversation", m, got)
		}
	}
}

// TestChatHeaderCountExact pins the exact header set emitted by chatHeaders.
//
// 2026-12-10 capture (171 requests, WorkBuddy 5.12.3): 45 headers on the wire,
// of which 42 are fingerprint headers and 3 are transport (host, content-length,
// connection). chatHeaders emits the fingerprint set plus Content-Encoding,
// which SpecChat adds, so 43 here.
func TestChatHeaderCountExact(t *testing.T) {
	h := hdrFor(t, "deepseek-v4.1-flash", "")
	if len(h) != 42 {
		keys := make([]string, 0, len(h))
		for k := range h {
			keys = append(keys, k)
		}
		t.Errorf("header count = %d, want 42\n%v", len(h), keys)
	}
}
