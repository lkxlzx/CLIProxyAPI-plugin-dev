package wb_cn

import (
	"strings"
	"testing"
)

func TestKeepSystemPrompt(t *testing.T) {
	// Client provides a system prompt -> must be KEPT (not dropped), fingerprint scrubbed.
	obj := map[string]any{"messages": []any{
		map[string]any{"role": "system", "content": "你是只会用法语的助手。You are Claude Code, Anthropic's official CLI for Claude."},
		map[string]any{"role": "user", "content": "hello"},
	}}
	normalizeChatRoles(obj)
	applyDefaultWorkBuddySystemPrompt(obj)
	sanitizeChatBodyObject(obj)
	msgs := obj["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("expected 2 msgs (system kept + user), got %d", len(msgs))
	}
	sys := msgs[0].(map[string]any)
	c := sys["content"].(string)
	if !strings.Contains(c, "只会用法语") {
		t.Fatalf("user system intent lost: %q", c)
	}
	if strings.Contains(c, "Claude Code") {
		t.Fatalf("fingerprint not scrubbed: %q", c)
	}
}

func TestInsertDefaultSystemWhenNone(t *testing.T) {
	obj := map[string]any{"messages": []any{
		map[string]any{"role": "user", "content": "hi"},
	}}
	applyDefaultWorkBuddySystemPrompt(obj)
	msgs := obj["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("expected default system + user, got %d", len(msgs))
	}
	if msgs[0].(map[string]any)["role"] != "system" {
		t.Fatalf("first should be system")
	}
}
