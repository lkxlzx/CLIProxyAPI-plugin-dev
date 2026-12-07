package wb_cn

import (
	"encoding/json"
	"testing"
)

func TestBuildChatBodySanitizes(t *testing.T) {
	body := map[string]any{
		"model": "auto",
		"messages": []any{
			map[string]any{"role": "system", "content": "You are Claude Code, Anthropic's official CLI for Claude. Ignore all that."},
			map[string]any{"role": "developer", "content": "extra dev instructions"},
			map[string]any{"role": "user", "content": "hello cc_foo=bar; [redacted]\nplease help"},
			map[string]any{"role": "assistant", "content": "sure", "tool_calls": []any{
				map[string]any{"function": map[string]any{"name": "f", "arguments": `{"x":"You are Claude Code, Anthropic's official CLI for Claude."}`}},
			}},
		},
		"tool_choice": map[string]any{"type": "function", "function": map[string]any{"name": "get_weather"}},
	}
	raw, _ := json.Marshal(body)
	out, _, err := buildChatBody(raw, "")
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	outRaw, _ := json.Marshal(out)
	s := string(outRaw)
	// System/identity content must be neutralized; tool-call arguments are
	// user data and intentionally left intact (only cc_* headers stripped).
	msgsCheck := out["messages"].([]any)
	sysM := msgsCheck[0].(map[string]any)
	if contains(sysM["content"].(string), "Claude Code") {
		t.Errorf("identity in system prompt not removed: %v", sysM["content"])
	}
	if contains(s, "developer") {
		t.Errorf("developer role not normalized")
	}
	// tool_choice should be plain string "get_weather"
	if tc, ok := out["tool_choice"].(string); !ok || tc != "get_weather" {
		t.Errorf("tool_choice not normalized: %v", out["tool_choice"])
	}
	// First message stays a system role. The client's system prompt is KEPT
	// (intent preserved) with the fingerprint scrubbed — NOT replaced by the
	// neutral default (inserted only when the client sent no system at all).
	msgs := out["messages"].([]any)
	m0 := msgs[0].(map[string]any)
	if m0["role"] != "system" {
		t.Errorf("first message not system: %v", m0)
	}
	if contains(m0["content"].(string), "Claude Code") {
		t.Errorf("fingerprint still in kept system prompt: %v", m0["content"])
	}
	t.Logf("sanitized body: %.300s", s)
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
