package main

import (
	"encoding/json"
	"testing"
)

func TestCollapseSSEToChatCompletion(t *testing.T) {
	sse := `data: {"id":"x1","model":"hy4","created":123,"choices":[{"index":0,"delta":{"role":"assistant","content":""}}],"usage":null}

data: {"id":"x1","model":"hy4","created":123,"choices":[{"index":0,"delta":{"content":"你好","reasoning_content":"想"}}]}

data: {"id":"x1","model":"hy4","created":123,"choices":[{"index":0,"delta":{"content":"世界"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":4,"total_tokens":14}}

data: [DONE]
`
	out := collapseSSEToChatCompletion([]byte(sse), "hy4")
	var resp map[string]any
	if err := json.Unmarshal(out, &resp); err != nil {
		t.Fatalf("not valid JSON: %v\n%s", err, out)
	}
	if resp["object"] != "chat.completion" {
		t.Fatalf("object=%v", resp["object"])
	}
	choices := resp["choices"].([]any)
	msg := choices[0].(map[string]any)["message"].(map[string]any)
	if msg["content"] != "你好世界" {
		t.Fatalf("content=%v", msg["content"])
	}
	if msg["reasoning_content"] != "想" {
		t.Fatalf("reasoning=%v", msg["reasoning_content"])
	}
	if resp["usage"] == nil {
		t.Fatalf("usage missing")
	}
	if !looksLikeSSE([]byte(sse)) {
		t.Fatalf("should detect SSE")
	}
	if looksLikeSSE([]byte(`{"object":"chat.completion"}`)) {
		t.Fatalf("plain JSON misdetected as SSE")
	}
}
