package codearts

import (
	"encoding/json"
	"testing"
)

// Responses-shaped body: array content, developer role, reasoning_effort.
func TestBuildChatBodyNormalizesResponsesShape(t *testing.T) {
	in := `{
	  "model":"deepseek-v4.1-flash-1017",
	  "reasoning_effort":"bogus",
	  "messages":[
	    {"role":"developer","content":[{"type":"input_text","text":"be nice"}]},
	    {"role":"user","content":[{"type":"input_text","text":"hello"}]},
	    {"role":"assistant","content":"","tool_calls":[{"id":"c1","type":"function","function":{"name":"f","arguments":"{}"}}]},
	    {"role":"tool","tool_call_id":"c9","content":"orphan-result"},
	    {"role":"user","content":[{"type":"input_text","text":"again"}]}
	  ]
	}`
	body, _, err := buildChatBody([]byte(in), "deepseek-v4.1-flash-1017", "uid1", nil)
	if err != nil {
		t.Fatal(err)
	}
	msgs, _ := body["messages"].([]any)
	if len(msgs) != 4 { // orphan tool result dropped
		t.Fatalf("messages=%d want 4: %v", len(msgs), msgs)
	}
	// developer -> system, array content -> string
	m0 := msgs[0].(map[string]any)
	if m0["role"] != "system" {
		t.Fatalf("role0=%v want system", m0["role"])
	}
	if c, ok := m0["content"].(string); !ok || c != "be nice" {
		t.Fatalf("content0=%#v want string 'be nice'", m0["content"])
	}
	// invalid reasoning_effort dropped
	if _, has := body["reasoning_effort"]; has {
		if body["reasoning_effort"] == "bogus" {
			t.Fatal("invalid reasoning_effort not sanitized")
		}
	}
	// must be valid JSON
	if _, err := json.Marshal(body); err != nil {
		t.Fatal(err)
	}
}

func TestBuildChatBodyKeepsImageParts(t *testing.T) {
	in := `{"model":"glm-5.3","messages":[{"role":"user","content":[{"type":"text","text":"look"},{"type":"image_url","image_url":{"url":"https://x/y.png"}}]}]}`
	body, _, err := buildChatBody([]byte(in), "glm-5.3", "uid2", nil)
	if err != nil {
		t.Fatal(err)
	}
	msgs := body["messages"].([]any)
	parts, ok := msgs[0].(map[string]any)["content"].([]any)
	if !ok || len(parts) != 2 {
		t.Fatalf("image content not preserved as parts: %#v", msgs[0].(map[string]any)["content"])
	}
}

func TestBuildChatBodyValidReasoningKept(t *testing.T) {
	in := `{"model":"deepseek-v4.1-flash-1017","reasoning_effort":"high","messages":[{"role":"user","content":"hi"}]}`
	body, _, _ := buildChatBody([]byte(in), "deepseek-v4.1-flash-1017", "uid3", nil)
	if body["reasoning_effort"] != "high" {
		t.Fatalf("valid effort dropped: %v", body["reasoning_effort"])
	}
}
