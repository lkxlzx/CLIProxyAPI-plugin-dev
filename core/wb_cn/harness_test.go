package wb_cn

// harness_test.go pins the extra_vars block against the 2026-12-10 CN capture
// (cap/wb/http-20261210.jsonl). The desktop client sends harnessMetadata on
// every model request and growthEvent only on the first request of a user turn.
// CN additionally carries previousWindowId, which the INTL client does not.

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
)

func cnTestAccount() *core.Account {
	return &core.Account{
		Provider: core.ProviderWBCN, UID: "u-cn", Domain: "www.codebuddy.cn",
		Opaque: map[string]any{"accessToken": "tok"},
		Models: []core.ModelInfo{{ID: "deepseek-v4.1-flash", Name: "DeepSeek-V4.1-Flash"}},
	}
}

// cnChatBody runs one desktop chat request and returns the decoded body plus
// the wire message/conversation ids.
func cnChatBody(t *testing.T, acc *core.Account, session string, messages []any, model string) (map[string]any, map[string]string) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"messages": messages})
	if err != nil {
		t.Fatal(err)
	}
	spec, err := (Core{}).SpecChatWithSession(acc, raw, model, true, session)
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
	ids := map[string]string{
		"message-id":      spec.Headers.Get("X-Conversation-Message-Id"),
		"conversation-id": spec.Headers.Get("X-Conversation-Id"),
	}
	return body, ids
}

func cnMsg(role, text string) map[string]any {
	return map[string]any{"role": role, "content": text}
}

func cnHarnessMeta(t *testing.T, body map[string]any) map[string]any {
	t.Helper()
	extra, ok := body["extra_vars"].(map[string]any)
	if !ok {
		t.Fatal("missing extra_vars")
	}
	raw, ok := extra["harnessMetadata"].(string)
	if !ok {
		t.Fatalf("harnessMetadata is %T, want a JSON string", extra["harnessMetadata"])
	}
	var meta map[string]any
	if err := json.Unmarshal([]byte(raw), &meta); err != nil {
		t.Fatalf("harnessMetadata is not valid JSON: %v", err)
	}
	return meta
}

func cnGrowthEvent(t *testing.T, body map[string]any) map[string]any {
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

func TestCNHarnessMetadataAdvancesPerStep(t *testing.T) {
	acc := cnTestAccount()
	session := t.Name()
	hist := []any{cnMsg("user", "hello")}

	var window, prevMessageID string
	for step := 0; step < 3; step++ {
		body, ids := cnChatBody(t, acc, session, hist, "deepseek-v4.1-flash")
		meta := cnHarnessMeta(t, body)

		if meta["schemaVersion"] != float64(1) || meta["harnessVersion"] != "2.181.0" {
			t.Errorf("step %d: schema/harness = %v/%v", step, meta["schemaVersion"], meta["harnessVersion"])
		}
		if agent, ok := meta["agent"].(map[string]any); !ok || agent["depth"] != float64(0) {
			t.Errorf("step %d: agent = %v", step, meta["agent"])
		}
		if meta["stepIndex"] != float64(step) {
			t.Errorf("step %d: stepIndex = %v", step, meta["stepIndex"])
		}
		// The first turn of a conversation has no previousWindowId.
		if _, has := meta["previousWindowId"]; has {
			t.Errorf("step %d: first turn must not carry previousWindowId", step)
		}

		cw, _ := meta["contextWindowId"].(string)
		if cw == "" {
			t.Fatalf("step %d: missing contextWindowId", step)
		}
		if window == "" {
			window = cw
		} else if cw != window {
			t.Errorf("step %d: contextWindowId changed inside one interaction", step)
		}

		prev, hasPrev := meta["previous"].(map[string]any)
		if step == 0 {
			if hasPrev {
				t.Error("step 0 must not carry a previous pointer")
			}
		} else if !hasPrev || prev["conversationMessageId"] != prevMessageID {
			t.Errorf("step %d: previous = %v, want %s", step, prev, prevMessageID)
		}
		prevMessageID = ids["message-id"]

		hist = append(hist, cnMsg("assistant", "calling"), cnMsg("tool", "res"))
	}
}

// Text-only turns can reuse a context window; stepIndex still resets per turn.
func TestCNContextWindowPersistsAcrossTextOnlyTurns(t *testing.T) {
	acc := cnTestAccount()
	session := t.Name()
	first := []any{cnMsg("user", "hello")}

	body1, _ := cnChatBody(t, acc, session, first, "deepseek-v4.1-flash")
	window1 := cnHarnessMeta(t, body1)["contextWindowId"]

	next := append(append([]any{}, first...), cnMsg("assistant", "done"), cnMsg("user", "second"))
	body2, _ := cnChatBody(t, acc, session, next, "deepseek-v4.1-flash")
	meta2 := cnHarnessMeta(t, body2)

	if meta2["stepIndex"] != float64(0) {
		t.Errorf("new turn stepIndex = %v, want 0", meta2["stepIndex"])
	}
	if meta2["contextWindowId"] != window1 {
		t.Errorf("text-only turn changed contextWindowId: %v -> %v", window1, meta2["contextWindowId"])
	}
	if _, has := meta2["previousWindowId"]; has {
		t.Errorf("text-only turn should not report previousWindowId: %v", meta2["previousWindowId"])
	}
}

func TestCNGrowthEventFirstRequestOnly(t *testing.T) {
	acc := cnTestAccount()
	session := t.Name()
	hist := []any{cnMsg("user", "hello world")} // 11 chars

	body, ids := cnChatBody(t, acc, session, hist, "deepseek-v4.1-flash")
	event := cnGrowthEvent(t, body)
	if event == nil {
		t.Fatal("first request of a user turn must carry growthEvent")
	}
	if event["eventCode"] != "chat_request_send" {
		t.Errorf("eventCode = %v", event["eventCode"])
	}
	if event["id"] != ids["conversation-id"] {
		t.Errorf("growthEvent.id = %v, want conversation id %v", event["id"], ids["conversation-id"])
	}
	extra, _ := event["extra"].(map[string]any)
	if extra["inputLength"] != float64(11) {
		t.Errorf("inputLength = %v, want 11 (last user message only)", extra["inputLength"])
	}
	// CN and INTL disagree on the display name for the same model id, so this
	// must come from the catalogue.
	if extra["requestModelId"] != "deepseek-v4.1-flash" || extra["requestModelName"] != "DeepSeek-V4.1-Flash" {
		t.Errorf("model fields = %v / %v", extra["requestModelId"], extra["requestModelName"])
	}
	if extra["mode"] != "craft" || extra["command"] != "" {
		t.Errorf("mode/command = %v / %v", extra["mode"], extra["command"])
	}

	for step := 0; step < 3; step++ {
		hist = append(hist, cnMsg("assistant", "calling"), cnMsg("tool", "res"))
		body, _ := cnChatBody(t, acc, session, hist, "deepseek-v4.1-flash")
		if cnGrowthEvent(t, body) != nil {
			t.Fatalf("step %d: growthEvent repeated inside one interaction", step+1)
		}
	}
}

// The title-generation call (model wb-lite) carries harnessMetadata without
// stepIndex/previousWindowId and never a growthEvent.
func TestCNTopicHarnessShape(t *testing.T) {
	acc := cnTestAccount()
	body, _ := cnChatBody(t, acc, t.Name(), []any{
		cnMsg("system", "Generate a concise, sentence-case title (3-7 words) that captures the main topic or goal of this session."),
		cnMsg("user", "<session>hello</session>"),
	}, "wb-lite")

	meta := cnHarnessMeta(t, body)
	if _, has := meta["stepIndex"]; has {
		t.Error("topic harnessMetadata must not carry stepIndex")
	}
	if _, has := meta["previousWindowId"]; has {
		t.Error("topic harnessMetadata must not carry previousWindowId")
	}
	if meta["contextWindowId"] == "" || meta["contextWindowId"] == nil {
		t.Error("topic harnessMetadata must still carry contextWindowId")
	}
	if cnGrowthEvent(t, body) != nil {
		t.Error("topic request must not carry growthEvent")
	}
}

// The CodeBuddy IDE carries harnessMetadata (181/181 in
// cap/codebuddy.jsonl + cap/live/http-2026120[89].jsonl) with its own harness
// build, but never a growthEvent.
func TestCNIDEHarnessBlock(t *testing.T) {
	acc := cnTestAccount()
	acc.Opaque["product"] = "ide"
	body, _ := cnChatBody(t, acc, t.Name(), []any{cnMsg("user", "hello")}, "deepseek-v4.1-flash")

	meta := cnHarnessMeta(t, body)
	if meta["harnessVersion"] != ideHarnessVersion {
		t.Errorf("IDE harnessVersion = %v, want %s", meta["harnessVersion"], ideHarnessVersion)
	}
	if meta["schemaVersion"] != float64(1) {
		t.Errorf("IDE schemaVersion = %v", meta["schemaVersion"])
	}
	if meta["contextWindowId"] == nil || meta["contextWindowId"] == "" {
		t.Error("IDE harnessMetadata must carry contextWindowId")
	}
	if cnGrowthEvent(t, body) != nil {
		t.Error("IDE request must not carry growthEvent")
	}
}
