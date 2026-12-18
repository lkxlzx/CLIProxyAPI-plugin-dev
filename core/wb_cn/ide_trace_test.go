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
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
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
	// One sample cannot prove this — a random 32-hex trace hits the "starts with
	// 0 and carries 7 at the version nibble" shape ~1/256 of the time — so draw
	// several and reject a systematic time prefix instead.
	timeOrdered := 0
	const samples = 64
	for i := 0; i < samples; i++ {
		sample := http.Header{}
		applyIDETrace(sample, "conv-x", fmt.Sprintf("req-x-%d", i))
		if s := sample.Get("X-Trace-ID"); s[0] == '0' && s[12] == '7' {
			timeOrdered++
		}
	}
	// Chance would give ~0-1 of 64; a UUIDv7 derivative would give all 64.
	if timeOrdered > samples/8 {
		t.Errorf("%d/%d traces look time-ordered; trace must be random", timeOrdered, samples)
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
	if topic.Get("X-Agent-Purpose") != "conversation_topic" || topic.Get("X-Agent-Type") != "auxiliary" {
		t.Errorf("topic purpose/type = %s/%s", topic.Get("X-Agent-Purpose"), topic.Get("X-Agent-Type"))
	}
}

// All fixtures below use synthetic in-memory accounts; building a spec never
// executes it or reads a credential/capture file.
func cnIDEAccount() *core.Account {
	acc := cnTestAccount()
	acc.UID = "ide-test-" + wbRandomHex(8)
	acc.Opaque["product"] = "ide"
	acc.Models = testCatalogue()
	return acc
}

func cnIDEChat(t *testing.T, acc *core.Account, session string, payload map[string]any) (http.Header, map[string]any) {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := (Core{}).SpecChatWithSession(acc, raw, "", true, session)
	if err != nil {
		t.Fatal(err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(spec.Body))
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	plain, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(plain, &body); err != nil {
		t.Fatal(err)
	}
	return spec.Headers, body
}

func cnIDEPayload(messages ...any) map[string]any {
	return map[string]any{"model": "deepseek-v4.1-flash", "messages": messages}
}

func cnIDECheckStep(t *testing.T, body map[string]any, step int, previous string) {
	t.Helper()
	meta := cnHarnessMeta(t, body)
	if meta["harnessVersion"] != "2.188.1" || meta["stepIndex"] != float64(step) {
		t.Errorf("version/step = %v/%v, want 2.188.1/%d", meta["harnessVersion"], meta["stepIndex"], step)
	}
	prev, exists := meta["previous"].(map[string]any)
	if previous == "" {
		if exists {
			t.Errorf("new interaction has previous = %v", prev)
		}
	} else if !exists || prev["conversationMessageId"] != previous {
		t.Errorf("previous = %v, want message %s", prev, previous)
	}
	if _, exists := body["extra_vars"].(map[string]any)["growthEvent"]; exists {
		t.Error("IDE must not carry growthEvent")
	}
}

func TestCNIDEInteractionLifecycle(t *testing.T) {
	acc, session := cnIDEAccount(), t.Name()
	first := cnMsg("user", "inspect the project")
	h0, b0 := cnIDEChat(t, acc, session, cnIDEPayload(first))
	cnIDECheckStep(t, b0, 0, "")
	if h0.Get("X-Agent-Purpose") != "conversation" || h0.Get("X-Agent-Type") != "main" || h0.Get("X-Root-Request-ID") != h0.Get("X-Conversation-Request-ID") {
		t.Fatal("main purpose/type/root do not describe a main interaction")
	}
	history := []any{cnMsg("system", "a changed system preamble"), first, cnMsg("assistant", "tool call"), cnMsg("tool", "result")}
	h1, b1 := cnIDEChat(t, acc, session, cnIDEPayload(history...))
	cnIDECheckStep(t, b1, 1, h0.Get("X-Conversation-Message-ID"))
	// A user-role tool result must not start a new user interaction either.
	history = append(history, cnMsg("assistant", "another tool"), map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": "done"}}})
	payload := cnIDEPayload(history...)
	payload["model"] = "kimi-k3-2"
	h2, b2 := cnIDEChat(t, acc, session, payload)
	cnIDECheckStep(t, b2, 2, h1.Get("X-Conversation-Message-ID"))
	for _, key := range []string{"X-Conversation-ID", "X-Conversation-Request-ID", "X-Trace-ID", "X-B3-ParentSpanId"} {
		if h0.Get(key) == "" || h0.Get(key) != h1.Get(key) || h1.Get(key) != h2.Get(key) {
			t.Errorf("tool loop changed %s", key)
		}
	}
	for _, key := range []string{"X-Request-ID", "X-Conversation-Message-ID", "X-B3-SpanId"} {
		if h0.Get(key) == h1.Get(key) || h1.Get(key) == h2.Get(key) {
			t.Errorf("per-request %s was reused", key)
		}
	}
	for _, h := range []http.Header{h0, h1, h2} {
		if h.Get("X-Request-ID") != h.Get("X-Conversation-Message-ID") {
			t.Error("request/message ID mismatch")
		}
	}
	history = append(history, cnMsg("assistant", "finished"), cnMsg("user", "inspect the project"))
	h3, b3 := cnIDEChat(t, acc, session, cnIDEPayload(history...))
	cnIDECheckStep(t, b3, 0, "")
	for _, key := range []string{"X-Conversation-Request-ID", "X-Trace-ID", "X-B3-ParentSpanId"} {
		if h3.Get(key) == h0.Get(key) {
			t.Errorf("new user turn reused %s", key)
		}
	}
	if h3.Get("X-Conversation-ID") != h0.Get("X-Conversation-ID") || cnHarnessMeta(t, b3)["contextWindowId"] != cnHarnessMeta(t, b0)["contextWindowId"] {
		t.Error("new interaction must reuse the session conversation and fallback window, including after tools")
	}
	if _, exists := cnHarnessMeta(t, b3)["previousWindowId"]; exists {
		t.Error("fallback window reuse invented a previous window")
	}
	// Resuming an earlier interaction follows only its own previous request.
	_, resumed := cnIDEChat(t, acc, session, cnIDEPayload(first))
	cnIDECheckStep(t, resumed, 3, h2.Get("X-Conversation-Message-ID"))
}

func TestCNIDETopicLifecycle(t *testing.T) {
	for _, topicFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("topicFirst=%t", topicFirst), func(t *testing.T) {
			acc, session := cnIDEAccount(), t.Name()
			mainPayload := func() map[string]any { return cnIDEPayload(cnMsg("user", "fix the parser")) }
			topicPayload := func() map[string]any {
				return cnIDEPayload(cnMsg("system", "Generate a concise title"), map[string]any{"role": "user", "content": []any{
					map[string]any{"type": "text", "text": "<session>"},
					map[string]any{"type": "text", "text": "fix the parser</session>"},
				}})
			}
			var main http.Header
			var mainBody map[string]any
			if !topicFirst {
				main, mainBody = cnIDEChat(t, acc, session, mainPayload())
			}
			topics := make([]http.Header, 2)
			bodies := make([]map[string]any, 2)
			for i := range topics {
				topics[i], bodies[i] = cnIDEChat(t, acc, session, topicPayload())
			}
			if topicFirst {
				main, mainBody = cnIDEChat(t, acc, session, mainPayload())
			}
			cnIDECheckStep(t, mainBody, 0, "")
			for i, h := range topics {
				if h.Get("X-Agent-Purpose") != "conversation_topic" || h.Get("X-Agent-Type") != "auxiliary" || h.Get("X-Root-Request-ID") != "" {
					t.Errorf("topic %d has wrong purpose/type/root", i)
				}
				for _, key := range []string{"X-Trace-ID", "X-B3-ParentSpanId"} {
					if h.Get(key) != main.Get(key) {
						t.Errorf("topic %d did not inherit parent %s", i, key)
					}
				}
				for _, key := range []string{"X-Conversation-ID", "X-Conversation-Request-ID", "X-Request-ID", "X-Conversation-Message-ID", "X-B3-SpanId"} {
					if h.Get(key) == "" || h.Get(key) == main.Get(key) || h.Get(key) == topics[1-i].Get(key) {
						t.Errorf("topic %d did not get independent %s", i, key)
					}
				}
				meta := cnHarnessMeta(t, bodies[i])
				for _, key := range []string{"stepIndex", "previous", "previousWindowId"} {
					if _, exists := meta[key]; exists {
						t.Errorf("topic contains main harness field %s", key)
					}
				}
				if meta["harnessVersion"] != "2.188.1" || meta["contextWindowId"] == cnHarnessMeta(t, mainBody)["contextWindowId"] || meta["contextWindowId"] == cnHarnessMeta(t, bodies[1-i])["contextWindowId"] {
					t.Error("topic needs its own IDE harness/window")
				}
			}
			continued, body := cnIDEChat(t, acc, session, mainPayload())
			cnIDECheckStep(t, body, 1, main.Get("X-Conversation-Message-ID"))
			if continued.Get("X-Conversation-Request-ID") != main.Get("X-Conversation-Request-ID") || cnHarnessMeta(t, body)["contextWindowId"] != cnHarnessMeta(t, mainBody)["contextWindowId"] {
				t.Error("topic polluted main interaction/window")
			}
		})
	}
}

func TestCNIDETopicBeforeNextUserTurn(t *testing.T) {
	acc, session := cnIDEAccount(), t.Name()
	old, _ := cnIDEChat(t, acc, session, cnIDEPayload(cnMsg("user", "old query")))
	topic, _ := cnIDEChat(t, acc, session, cnIDEPayload(cnMsg("system", "title"), cnMsg("user", "<session>next query</session>")))
	main, body := cnIDEChat(t, acc, session, cnIDEPayload(cnMsg("user", "old query"), cnMsg("assistant", "done"), cnMsg("user", "next query")))
	cnIDECheckStep(t, body, 0, "")
	if topic.Get("X-Trace-ID") != main.Get("X-Trace-ID") || topic.Get("X-B3-ParentSpanId") != main.Get("X-B3-ParentSpanId") || main.Get("X-Trace-ID") == old.Get("X-Trace-ID") {
		t.Error("pending next-turn topic was attached to the previous interaction")
	}
}

func TestCNIDEStateNamespaceIsolation(t *testing.T) {
	for _, dimension := range []string{"account", "domain", "provider", "session", "conversation"} {
		t.Run(dimension, func(t *testing.T) {
			acc, session := cnIDEAccount(), t.Name()
			payload := func(conversation string) map[string]any {
				p := cnIDEPayload(cnMsg("user", "same query"))
				p["conversation_id"] = conversation
				p["metadata"] = map[string]any{"codebuddy": map[string]any{"interaction_id": "same-explicit-interaction"}}
				return p
			}
			conv := "12222222-2222-4222-8222-222222222222"
			a, ba := cnIDEChat(t, acc, session, payload(conv))
			other := cnIDEAccount()
			other.UID = acc.UID
			switch dimension {
			case "account":
				other.UID = acc.UID + "-other"
			case "domain":
				other.Domain = "other.codebuddy.cn"
			case "provider":
				other.Provider = core.ProviderWBIntl
			case "session":
				session += "-other"
			case "conversation":
				conv = "13333333-3333-4333-8333-333333333333"
			}
			b, bb := cnIDEChat(t, other, session, payload(conv))
			cnIDECheckStep(t, bb, 0, "")
			for _, key := range []string{"X-Trace-ID", "X-B3-ParentSpanId"} {
				if a.Get(key) == b.Get(key) {
					t.Errorf("%s leaked across %s", key, dimension)
				}
			}
			if cnHarnessMeta(t, ba)["contextWindowId"] == cnHarnessMeta(t, bb)["contextWindowId"] {
				t.Errorf("window leaked across %s", dimension)
			}
			if b.Get("X-Conversation-ID") != conv || b.Get("X-Conversation-Request-ID") != "same-explicit-interaction" {
				t.Error("explicit conversation/interaction was replaced")
			}
		})
	}
}

func TestCNIDEExplicitConversationAndSession(t *testing.T) {
	const conversation = "24444444-4444-4444-8444-444444444444"
	const host = "35555555-5555-4555-8555-555555555555"
	for _, field := range []string{"conversation_id", "session_id", "host"} {
		t.Run(field, func(t *testing.T) {
			acc := cnIDEAccount()
			acc.UID = t.Name()
			p := cnIDEPayload(cnMsg("user", "hello"))
			want := conversation
			if field == "host" {
				want = host
			} else {
				p[field] = conversation
			}
			h, _ := cnIDEChat(t, acc, host, p)
			if h.Get("X-Conversation-ID") != want {
				t.Errorf("conversation = %s, want explicit %s", h.Get("X-Conversation-ID"), want)
			}
		})
	}
}

func TestCNIDEExplicitWindowControls(t *testing.T) {
	acc, session := cnIDEAccount(), t.Name()
	p := cnIDEPayload(cnMsg("user", "first"))
	p["extra_vars"] = map[string]any{"harnessMetadata": `{"contextWindowId":"official-window","previousWindowId":"official-previous","extension":true,"agent":{"depth":0,"name":"ide"}}`, "growthEvent": "unwanted", "extension": "keep"}
	_, b0 := cnIDEChat(t, acc, session, p)
	cnIDECheckStep(t, b0, 0, "")
	meta := cnHarnessMeta(t, b0)
	if meta["contextWindowId"] != "official-window" || meta["previousWindowId"] != "official-previous" || meta["extension"] != true || meta["agent"].(map[string]any)["name"] != "ide" || b0["extra_vars"].(map[string]any)["extension"] != "keep" {
		t.Fatal("official harness metadata/extensions were not preserved")
	}
	_, b1 := cnIDEChat(t, acc, session, cnIDEPayload(cnMsg("user", "second")))
	if cnHarnessMeta(t, b1)["contextWindowId"] != "official-window" {
		t.Error("new interaction discarded the explicit session window")
	}
	p = cnIDEPayload(cnMsg("user", "third"))
	p["extra_vars"] = map[string]any{"harnessMetadata": `{"contextWindowId":"ignored","previousWindowId":"ignored"}`}
	p["metadata"] = map[string]any{"codebuddy": map[string]any{"context_window_id": "controlled-window", "previous_window_id": "controlled-previous", "new_context_window": true}}
	_, b2 := cnIDEChat(t, acc, session, p)
	if meta := cnHarnessMeta(t, b2); meta["contextWindowId"] != "controlled-window" || meta["previousWindowId"] != "controlled-previous" {
		t.Error("explicit window controls must win over metadata/rotation")
	}
	if _, exists := b2["metadata"]; exists {
		t.Error("local controls leaked into model body")
	}
	p = cnIDEPayload(cnMsg("user", "fourth"))
	p["metadata"] = map[string]any{"codebuddy": map[string]any{"new_context_window": true}}
	_, b3 := cnIDEChat(t, acc, session, p)
	meta = cnHarnessMeta(t, b3)
	if meta["contextWindowId"] == "controlled-window" || meta["previousWindowId"] != "controlled-window" {
		t.Error("explicit rotation did not replace the session window")
	}
	_, b4 := cnIDEChat(t, acc, session, cnIDEPayload(cnMsg("user", "fifth")))
	if cnHarnessMeta(t, b4)["contextWindowId"] != meta["contextWindowId"] {
		t.Error("fallback did not retain the explicitly rotated window")
	}
}

func TestCNIDETraceHasNoUUIDBitConstraints(t *testing.T) {
	acc, session := cnIDEAccount(), t.Name()
	v4, v7 := 0, 0
	for i := 0; i < 64; i++ {
		h, _ := cnIDEChat(t, acc, session, cnIDEPayload(cnMsg("user", fmt.Sprintf("turn-%d", i))))
		trace, span, parent := h.Get("X-Trace-ID"), h.Get("X-B3-SpanId"), h.Get("X-B3-ParentSpanId")
		if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(trace) {
			t.Fatalf("invalid trace %q", trace)
		}
		if trace[12] == '4' {
			v4++
		}
		if trace[12] == '7' {
			v7++
		}
		if h.Get("traceparent") != "00-"+trace+"-"+span+"-01" || h.Get("b3") != trace+"-"+span+"-1-"+parent {
			t.Fatal("trace envelopes disagree")
		}
	}
	if v4 > 32 || v7 > 32 {
		t.Fatalf("trace UUID version bits appear constrained: v4=%d v7=%d", v4, v7)
	}
}
