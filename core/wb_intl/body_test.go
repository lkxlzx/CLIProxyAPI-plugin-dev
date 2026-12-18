package wb_intl

// body_test.go pins the model-request body shape against the 2026-12-10 INTL
// capture. The captured desktop client sends a fixed set of harness knobs on
// every main-conversation request, plus a stringified extra_vars.harnessMetadata
// that advances per tool step.

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
)

// intlDecodedBody runs one chat request through the real spec path and returns
// the uncompressed request body plus its headers.
func intlDecodedBody(t *testing.T, acc *core.Account, session string, messages []any) (map[string]any, map[string]string) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"messages": messages})
	if err != nil {
		t.Fatal(err)
	}
	spec, err := (Core{}).SpecChatWithSession(acc, raw, "deepseek-v4.1-flash", true, session)
	if err != nil {
		t.Fatal(err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(spec.Body))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(plain, &body); err != nil {
		t.Fatal(err)
	}
	headers := map[string]string{
		"message-id":      spec.Headers.Get("X-Conversation-Message-ID"),
		"conversation-id": spec.Headers.Get("X-Conversation-ID"),
		"purpose":         spec.Headers.Get("X-Agent-Purpose"),
	}
	return body, headers
}

func TestIntlChatBodyHarnessKnobs(t *testing.T) {
	acc := intlTestAccount()
	body, _ := intlDecodedBody(t, acc, t.Name(), []any{intlMsg("user", "hello")})

	// Fixed values the capture shows on 87/87 main-conversation requests.
	for k, want := range map[string]any{
		"cache_retention":   "long",
		"reasoning_summary": "auto",
		"verbosity":         "high",
		"temperature":       float64(1),
		"stream":            true,
	} {
		if body[k] != want {
			t.Errorf("%s = %v, want %v", k, body[k], want)
		}
	}
	if so, ok := body["stream_options"].(map[string]any); !ok || so["include_usage"] != true {
		t.Errorf("stream_options = %v, want include_usage true", body["stream_options"])
	}
}

func TestIntlHarnessMetadataAdvancesPerStep(t *testing.T) {
	acc := intlTestAccount()
	session := t.Name()
	hist := []any{intlMsg("user", "hello")}

	var contextWindow string
	var prevMessageID string
	for step := 0; step < 3; step++ {
		body, headers := intlDecodedBody(t, acc, session, hist)

		extra, ok := body["extra_vars"].(map[string]any)
		if !ok {
			t.Fatalf("step %d: missing extra_vars", step)
		}
		rawMeta, ok := extra["harnessMetadata"].(string)
		if !ok {
			t.Fatalf("step %d: harnessMetadata must be a JSON string, got %T", step, extra["harnessMetadata"])
		}
		var meta map[string]any
		if err := json.Unmarshal([]byte(rawMeta), &meta); err != nil {
			t.Fatalf("step %d: harnessMetadata is not valid JSON: %v", step, err)
		}

		if meta["schemaVersion"] != float64(1) || meta["harnessVersion"] != "2.181.0" {
			t.Errorf("step %d: schema/harness version = %v/%v", step, meta["schemaVersion"], meta["harnessVersion"])
		}
		if agent, ok := meta["agent"].(map[string]any); !ok || agent["depth"] != float64(0) {
			t.Errorf("step %d: agent = %v", step, meta["agent"])
		}
		if meta["stepIndex"] != float64(step) {
			t.Errorf("step %d: stepIndex = %v", step, meta["stepIndex"])
		}

		cw, _ := meta["contextWindowId"].(string)
		if cw == "" {
			t.Fatalf("step %d: missing contextWindowId", step)
		}
		if contextWindow == "" {
			contextWindow = cw
		} else if cw != contextWindow {
			t.Errorf("step %d: contextWindowId changed within one interaction", step)
		}

		// step 0 has no previous pointer; later steps point at the prior request.
		prev, hasPrev := meta["previous"].(map[string]any)
		if step == 0 {
			if hasPrev {
				t.Error("step 0 must not carry a previous pointer")
			}
		} else {
			if !hasPrev {
				t.Fatalf("step %d: missing previous pointer", step)
			}
			if got := prev["conversationMessageId"]; got != prevMessageID {
				t.Errorf("step %d: previous = %v, want %s", step, got, prevMessageID)
			}
		}
		prevMessageID = headers["message-id"]

		hist = append(hist, intlMsg("assistant", "calling"), intlMsg("tool", "res"))
	}
}

// A new user input starts a fresh interaction: stepIndex resets and a new
// contextWindowId is minted.
func TestIntlHarnessMetadataResetsOnNewInput(t *testing.T) {
	acc := intlTestAccount()
	session := t.Name()
	first := []any{intlMsg("user", "hello")}

	body1, _ := intlDecodedBody(t, acc, session, first)
	// Two steps inside the first interaction.
	body2, _ := intlDecodedBody(t, acc, session, append(append([]any{}, first...), intlMsg("assistant", "a"), intlMsg("tool", "t")))

	meta1 := decodeHarnessMeta(t, body1)
	meta2 := decodeHarnessMeta(t, body2)
	if meta1["contextWindowId"] != meta2["contextWindowId"] {
		t.Error("tool continuation must keep the same contextWindowId")
	}
	if meta2["stepIndex"] != float64(1) {
		t.Errorf("continuation stepIndex = %v, want 1", meta2["stepIndex"])
	}

	// A genuinely new user turn.
	next := append(append([]any{}, first...), intlMsg("assistant", "done"), intlMsg("user", "second"))
	body3, _ := intlDecodedBody(t, acc, session, next)
	meta3 := decodeHarnessMeta(t, body3)
	if meta3["stepIndex"] != float64(0) {
		t.Errorf("new input stepIndex = %v, want 0", meta3["stepIndex"])
	}
	if meta3["contextWindowId"] == meta1["contextWindowId"] {
		t.Error("new input reused the previous contextWindowId")
	}
}

// Topic requests omit stepIndex and reuse the main interaction's context window.
func TestIntlHarnessMetadataTopicShape(t *testing.T) {
	acc := intlTestAccount()
	session := t.Name()

	main, _ := intlDecodedBody(t, acc, session, []any{intlMsg("user", "hello")})
	mainMeta := decodeHarnessMeta(t, main)

	topic, headers := intlDecodedBody(t, acc, session, []any{
		intlMsg("system", "Generate a concise, sentence-case title (3-7 words) that captures the main topic or goal of this session."),
		intlMsg("user", "<session>hello</session>"),
	})
	if headers["purpose"] != "conversation_topic" {
		t.Fatalf("purpose = %q", headers["purpose"])
	}
	topicMeta := decodeHarnessMeta(t, topic)
	if _, has := topicMeta["stepIndex"]; has {
		t.Error("topic harnessMetadata must not carry stepIndex")
	}
	if topicMeta["contextWindowId"] != mainMeta["contextWindowId"] {
		t.Error("topic should reuse the main interaction's contextWindowId")
	}
}

// TestIntlGrowthEventFirstRequestOnly pins extra_vars.growthEvent. The capture
// shows it exactly once per new user turn — on the request whose
// harnessMetadata.stepIndex is 0 — and never on tool-loop continuations or
// topic requests. Its id is the conversation id and inputLength is the LAST
// user message's character count, not the accumulated prompt.
func TestIntlGrowthEventFirstRequestOnly(t *testing.T) {
	acc := intlTestAccount()
	acc.Models = []core.ModelInfo{{ID: "deepseek-v4.1-flash", Name: "Deepseek-V4.1-Flash"}}
	session := t.Name()

	hist := []any{intlMsg("user", "hello world")} // 11 chars
	first, headers := intlDecodedBody(t, acc, session, hist)
	event := decodeGrowthEvent(t, first)
	if event == nil {
		t.Fatal("first request of a user turn must carry growthEvent")
	}
	if event["eventCode"] != "chat_request_send" {
		t.Errorf("eventCode = %v", event["eventCode"])
	}
	if event["id"] != headers["conversation-id"] {
		t.Errorf("growthEvent.id = %v, want the conversation id %s", event["id"], headers["conversation-id"])
	}
	extra, ok := event["extra"].(map[string]any)
	if !ok {
		t.Fatalf("extra = %T", event["extra"])
	}
	if extra["inputLength"] != float64(11) {
		t.Errorf("inputLength = %v, want 11 (last user message only)", extra["inputLength"])
	}
	if extra["requestModelId"] != "deepseek-v4.1-flash" || extra["requestModelName"] != "Deepseek-V4.1-Flash" {
		t.Errorf("model fields = %v / %v", extra["requestModelId"], extra["requestModelName"])
	}
	if extra["mode"] != "craft" || extra["command"] != "" {
		t.Errorf("mode/command = %v / %v", extra["mode"], extra["command"])
	}

	// Tool-loop continuations must not repeat it.
	for step := 0; step < 3; step++ {
		hist = append(hist, intlMsg("assistant", "calling"), intlMsg("tool", "res"))
		body, _ := intlDecodedBody(t, acc, session, hist)
		if decodeGrowthEvent(t, body) != nil {
			t.Fatalf("step %d: growthEvent repeated inside one interaction", step+1)
		}
	}

	// A new user turn fires it again, counting only the newest user message.
	hist = append(hist, intlMsg("user", "a second question"))
	next, _ := intlDecodedBody(t, acc, session, hist)
	event2 := decodeGrowthEvent(t, next)
	if event2 == nil {
		t.Fatal("new user turn must carry growthEvent again")
	}
	extra2, _ := event2["extra"].(map[string]any)
	if extra2["inputLength"] != float64(17) {
		t.Errorf("new turn inputLength = %v, want 17", extra2["inputLength"])
	}
}

// Topic requests never carry growthEvent.
func TestIntlGrowthEventAbsentOnTopic(t *testing.T) {
	acc := intlTestAccount()
	body, headers := intlDecodedBody(t, acc, t.Name(), []any{
		intlMsg("system", "Generate a concise, sentence-case title (3-7 words) that captures the main topic or goal of this session."),
		intlMsg("user", "<session>hello</session>"),
	})
	if headers["purpose"] != "conversation_topic" {
		t.Fatalf("purpose = %q", headers["purpose"])
	}
	if decodeGrowthEvent(t, body) != nil {
		t.Error("topic request must not carry growthEvent")
	}
}

func decodeGrowthEvent(t *testing.T, body map[string]any) map[string]any {
	t.Helper()
	extra, ok := body["extra_vars"].(map[string]any)
	if !ok {
		return nil
	}
	raw, ok := extra["growthEvent"].(string)
	if !ok {
		return nil
	}
	var events []map[string]any
	if err := json.Unmarshal([]byte(raw), &events); err != nil {
		t.Fatalf("growthEvent is not a JSON array string: %v", err)
	}
	if len(events) == 0 {
		return nil
	}
	return events[0]
}

func decodeHarnessMeta(t *testing.T, body map[string]any) map[string]any {
	t.Helper()
	extra, ok := body["extra_vars"].(map[string]any)
	if !ok {
		t.Fatal("missing extra_vars")
	}
	raw, ok := extra["harnessMetadata"].(string)
	if !ok {
		t.Fatalf("harnessMetadata is %T, want string", extra["harnessMetadata"])
	}
	var meta map[string]any
	if err := json.Unmarshal([]byte(raw), &meta); err != nil {
		t.Fatal(err)
	}
	return meta
}
