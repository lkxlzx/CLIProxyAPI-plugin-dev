package wb_intl

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
)

func intlSpecHeaders(t *testing.T, acc *core.Account, session string, messages []any, extra map[string]any) http.Header {
	t.Helper()
	body := map[string]any{"messages": messages}
	for k, v := range extra {
		body[k] = v
	}
	raw, _ := json.Marshal(body)
	spec, err := (Core{}).SpecChatWithSession(acc, raw, "deepseek-v4.1-flash", true, session)
	if err != nil {
		t.Fatal(err)
	}
	return spec.Headers
}

func intlMsg(role, text string) map[string]any { return map[string]any{"role": role, "content": text} }

// TestIntlIDTierMatrix pins the three ID tiers the capture shows, and the exact
// wire formats each tier must use. The client's own ids are NOT forwarded by the
// host, so the plugin derives them; what must match is the LIFECYCLE: a new
// session / new interaction / new request rotates exactly its own tier and
// nothing above it, and every id is emitted in the captured format.
//
//	tier        ids                                              rotates on
//	session     X-Conversation-ID (uuidv4, dashed)               new session
//	interaction X-Conversation-Request-ID (uuidv7, compact)      new user input
//	            X-Trace-ID / X-B3-ParentSpanId / X-Root-Request-ID
//	request     X-Conversation-Message-ID / X-Request-ID (v7)     every request
//	            X-B3-SpanId
func TestIntlIDTierMatrix(t *testing.T) {
	acc := intlTestAccount()
	const session = "tier-matrix"
	first := []any{intlMsg("user", "hello")}

	turn1req1 := intlSpecHeaders(t, acc, session, first, nil)
	turn1req2 := intlSpecHeaders(t, acc, session,
		append(append([]any{}, first...), intlMsg("assistant", "call"), intlMsg("tool", "res")), nil)
	turn2 := intlSpecHeaders(t, acc, session,
		append(append([]any{}, first...), intlMsg("assistant", "done"), intlMsg("user", "next")), nil)
	otherSession := intlSpecHeaders(t, acc, "tier-matrix-2", first, nil)

	sessionIDs := []string{"X-Conversation-ID"}
	interactionIDs := []string{"X-Conversation-Request-ID", "X-Trace-ID", "X-B3-ParentSpanId", "X-Root-Request-ID"}
	requestIDs := []string{"X-Conversation-Message-ID", "X-Request-ID", "X-B3-SpanId"}

	// Same interaction: the request tier rotates, everything above is stable.
	for _, k := range sessionIDs {
		if turn1req1.Get(k) != turn1req2.Get(k) {
			t.Errorf("tool continuation changed session %s", k)
		}
	}
	for _, k := range interactionIDs {
		if turn1req1.Get(k) != turn1req2.Get(k) {
			t.Errorf("tool continuation changed interaction %s", k)
		}
	}
	for _, k := range requestIDs {
		if turn1req1.Get(k) == turn1req2.Get(k) {
			t.Errorf("tool continuation did not rotate request %s", k)
		}
	}

	// New user input: the interaction tier rotates, the session does not.
	for _, k := range sessionIDs {
		if turn1req1.Get(k) != turn2.Get(k) {
			t.Errorf("new input changed session %s", k)
		}
	}
	for _, k := range interactionIDs {
		if turn1req1.Get(k) == turn2.Get(k) {
			t.Errorf("new input did not rotate interaction %s", k)
		}
	}

	// New session: the session tier rotates too.
	for _, k := range sessionIDs {
		if turn1req1.Get(k) == otherSession.Get(k) {
			t.Errorf("new session did not rotate %s", k)
		}
	}
	if turn1req1.Get("X-Trace-ID") == otherSession.Get("X-Trace-ID") {
		t.Error("new session shares a trace")
	}

	// Formats must match the captured wire shapes exactly.
	formats := map[string]string{
		"X-Conversation-ID":         `^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`,
		"X-Conversation-Request-ID": `^[0-9a-f]{12}7[0-9a-f]{19}$`,
		"X-Conversation-Message-ID": `^[0-9a-f]{12}7[0-9a-f]{19}$`,
		"X-Request-ID":              `^[0-9a-f]{12}7[0-9a-f]{19}$`,
		"X-Root-Request-ID":         `^[0-9a-f]{12}7[0-9a-f]{19}$`,
		"X-Trace-ID":                `^[0-9a-f]{32}$`,
		"X-B3-TraceId":              `^[0-9a-f]{32}$`,
		"X-B3-SpanId":               `^[0-9a-f]{16}$`,
		"X-B3-ParentSpanId":         `^[0-9a-f]{16}$`,
	}
	for k, pattern := range formats {
		if !regexp.MustCompile(pattern).MatchString(turn1req1.Get(k)) {
			t.Errorf("%s = %q does not match %s", k, turn1req1.Get(k), pattern)
		}
	}

	// The captured cross-id relations.
	if turn1req1.Get("X-Request-ID") != turn1req1.Get("X-Conversation-Message-ID") {
		t.Error("request-id must equal conversation-message-id")
	}
	if turn1req1.Get("X-Root-Request-ID") != turn1req1.Get("X-Conversation-Request-ID") {
		t.Error("root must equal conversation-request-id")
	}
	if turn1req1.Get("X-B3-TraceId") != turn1req1.Get("X-Trace-ID") {
		t.Error("b3 trace id must equal x-trace-id")
	}
}

// TestIntlRequestTierIsUniqueUnderToolLoop proves the request tier never collides
// inside a long tool loop, which is what makes each upstream call traceable.
func TestIntlRequestTierIsUniqueUnderToolLoop(t *testing.T) {
	acc := intlTestAccount()
	const session = "tool-loop-unique"
	hist := []any{intlMsg("user", "do it")}
	messages, convReqs, traces := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for i := 0; i < 20; i++ {
		h := intlSpecHeaders(t, acc, session, hist, nil)
		msg := h.Get("X-Conversation-Message-ID")
		if messages[msg] {
			t.Fatalf("duplicate message id at request %d: %s", i, msg)
		}
		messages[msg] = true
		convReqs[h.Get("X-Conversation-Request-ID")] = true
		traces[h.Get("X-Trace-ID")] = true
		hist = append(hist, intlMsg("assistant", "calling"), intlMsg("tool", "res"))
	}
	if len(messages) != 20 {
		t.Errorf("message ids: %d distinct, want 20", len(messages))
	}
	if len(convReqs) != 1 || len(traces) != 1 {
		t.Errorf("tool loop split the interaction: convreq=%d trace=%d", len(convReqs), len(traces))
	}
}

func TestIntlInteractionLifecycle(t *testing.T) {
	acc := intlTestAccount()
	session := t.Name()
	messages := []any{intlMsg("user", "repeat")}
	a := intlSpecHeaders(t, acc, session, messages, nil)
	continuation := append(append([]any{}, messages...), intlMsg("assistant", "calling tools"), intlMsg("tool", "result"))
	b := intlSpecHeaders(t, acc, session, continuation, nil)
	for _, k := range []string{"X-Conversation-ID", "X-Conversation-Request-ID", "X-Trace-ID", "X-B3-ParentSpanId"} {
		if a.Get(k) != b.Get(k) {
			t.Errorf("tool continuation changed %s", k)
		}
	}
	for _, k := range []string{"X-Request-ID", "X-Conversation-Message-ID", "X-B3-SpanId"} {
		if a.Get(k) == b.Get(k) {
			t.Errorf("request did not rotate %s", k)
		}
	}
	next := append(append([]any{}, continuation...), intlMsg("assistant", "done"), intlMsg("user", "repeat"))
	c := intlSpecHeaders(t, acc, session, next, nil)
	if a.Get("X-Conversation-ID")[14] != '4' || a.Get("X-Conversation-Request-ID")[12] != '7' || a.Get("X-Conversation-Message-ID")[12] != '7' {
		t.Error("conversation/request/message IDs do not match the captured UUID versions")
	}
	if a.Get("X-Conversation-ID") != c.Get("X-Conversation-ID") {
		t.Error("new input changed conversation")
	}
	for _, k := range []string{"X-Conversation-Request-ID", "X-Trace-ID", "X-B3-ParentSpanId"} {
		if a.Get(k) == c.Get(k) {
			t.Errorf("new input failed to rotate %s", k)
		}
	}
	if b.Get("X-Request-ID") != b.Get("X-Conversation-Message-ID") {
		t.Error("request/message mismatch")
	}
	if b.Get("X-Root-Request-ID") != b.Get("X-Conversation-Request-ID") {
		t.Error("root/interaction mismatch")
	}
	trace, span, parent := b.Get("X-Trace-ID"), b.Get("X-B3-SpanId"), b.Get("X-B3-ParentSpanId")
	if b.Get("traceparent") != "00-"+trace+"-"+span+"-01" || b.Get("b3") != trace+"-"+span+"-1-"+parent {
		t.Error("trace encodings disagree")
	}
	if !strings.Contains(b.Get("baggage"), "workbuddy.prompt_request_id="+trace) {
		t.Error("prompt/trace mismatch")
	}
	assertIntlHeaderSet(t, a, false)
}

func TestIntlInteractionIsolation(t *testing.T) {
	acc := intlTestAccount()
	msgs := []any{intlMsg("user", "hello")}
	a := intlSpecHeaders(t, acc, t.Name(), msgs, nil)
	other := *acc
	other.UID = "other-account"
	b := intlSpecHeaders(t, &other, t.Name(), msgs, nil)
	if a.Get("X-Trace-ID") == b.Get("X-Trace-ID") {
		t.Error("accounts share trace")
	}
	c := intlSpecHeaders(t, acc, t.Name(), msgs, map[string]any{"conversation_id": "other-conversation"})
	if a.Get("X-Trace-ID") == c.Get("X-Trace-ID") {
		t.Error("conversations share trace")
	}
	d := intlSpecHeaders(t, acc, "", msgs, nil)
	e := intlSpecHeaders(t, acc, "", msgs, nil)
	if d.Get("X-Trace-ID") == e.Get("X-Trace-ID") {
		t.Error("unanchored prompts were joined")
	}
}

func TestIntlTopicKeepsMainBaggage(t *testing.T) {
	acc := intlTestAccount()
	session := t.Name()
	main := intlSpecHeaders(t, acc, session, []any{intlMsg("user", "hello")}, nil)
	topic := intlSpecHeaders(t, acc, session, []any{
		intlMsg("system", "Generate a concise, sentence-case title (3-7 words) that captures the main topic or goal of this session."),
		intlMsg("user", "<session>hello</session>"),
	}, nil)
	if topic.Get("X-Agent-Purpose") != "conversation_topic" {
		t.Fatal("topic not recognized with an ordinary model")
	}
	if main.Get("X-Agent-Type") != "main" || topic.Get("X-Agent-Type") != "auxiliary" {
		t.Errorf("agent type: main=%q topic=%q", main.Get("X-Agent-Type"), topic.Get("X-Agent-Type"))
	}
	if len(topic.Values("X-Root-Request-ID")) != 0 {
		t.Error("topic must omit root")
	}
	if topic.Get("X-Trace-ID") != main.Get("X-Trace-ID") {
		t.Error("topic lost main trace")
	}
	if topic.Get("X-Conversation-ID")[14] != '7' || topic.Get("X-Conversation-ID") == main.Get("X-Conversation-ID") || topic.Get("X-Conversation-Request-ID") == main.Get("X-Conversation-Request-ID") {
		t.Error("topic needs its own UUIDv7 conversation/request IDs")
	}
	for _, s := range []string{"codebuddy.session_id=" + main.Get("X-Conversation-ID"), "codebuddy.conversation_request_id=" + main.Get("X-Conversation-Request-ID"), "x-agent-intent=craft", "workbuddy.client_send_time="} {
		if !strings.Contains(topic.Get("baggage"), s) {
			t.Errorf("missing baggage field %s", s)
		}
	}
	assertIntlHeaderSet(t, topic, true)
}

func TestIntlInteractionExplicitAndConcurrent(t *testing.T) {
	acc := intlTestAccount()
	msgs := []any{intlMsg("user", "hello")}
	extra := map[string]any{"interaction_id": "input-one"}
	a := intlSpecHeaders(t, acc, t.Name(), msgs, extra)
	b := intlSpecHeaders(t, acc, t.Name(), []any{intlMsg("user", "trimmed context")}, extra)
	if a.Get("X-Trace-ID") != b.Get("X-Trace-ID") {
		t.Error("explicit interaction not preferred")
	}
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h := intlSpecHeaders(t, acc, t.Name(), msgs, extra)
			if h.Get("X-Trace-ID") != a.Get("X-Trace-ID") {
				t.Error("concurrent interaction split")
			}
		}()
	}
	wg.Wait()
}
