package codearts

import (
	"bufio"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// Each spec owns one decoder. The text/output variants carry snapshots rather
// than deltas, so the decoder must live for the entire response.
type caStreamDecoder struct {
	lastText string
}

func (d *caStreamDecoder) decode(r *bufio.Reader) ([]byte, error) {
	for {
		ev, err := shared.SSEDecoder(r)
		if err != nil {
			return nil, err
		}
		if len(ev) == 0 {
			continue
		}
		if shared.IsDonePayload(ev) {
			// Keep reading on the next call: an upstream error may follow [DONE].
			return []byte("[DONE]"), nil
		}
		var payload map[string]any
		if err := json.Unmarshal(ev, &payload); err != nil {
			return nil, fmt.Errorf("codearts: invalid SSE event: %w", err)
		}
		if isErrorEvent(payload) {
			// Keep the whole envelope for status mapping and retry_policy, even
			// after a role, content, finish or usage frame has been delivered.
			return nil, &engine.UpstreamError{Status: 200, Body: ev}
		}
		if frame := d.normalizeEvent(payload); len(frame) > 0 {
			return frame, nil
		}
	}
}

func isErrorEvent(p map[string]any) bool {
	for _, key := range []string{"error", "extError"} {
		if v := p[key]; v != nil && v != false && v != "" {
			return true
		}
	}
	for _, key := range []string{"error_code", "code"} {
		code := shared.Str(p[key])
		if code != "" && code != "0" && !strings.EqualFold(code, "ok") && !(key == "code" && code == "200") {
			return true
		}
	}
	if shared.Str(p["error_msg"]) != "" || p["type"] == "error" {
		return true
	}
	// A message object is an assistant reply, not a diagnostic. Gateways also
	// echo benign string messages alongside legitimate completion chunks.
	choices, _ := p["choices"].([]any)
	output, _ := p["output"].([]any)
	msg, _ := p["message"].(string)
	return len(choices) == 0 && len(output) == 0 && p["delta"] == nil && p["text"] == nil &&
		shared.FirstNonEmpty(msg, shared.Str(p["msg"])) != ""
}

// normalizeEvent returns bare OpenAI chunk JSON; the executor adds SSE framing.
func (d *caStreamDecoder) normalizeEvent(p map[string]any) []byte {
	choices, _ := p["choices"].([]any)
	if len(choices) == 0 {
		choices = []any{p} // flat delta, message, text, output or finish event
	}
	out := make([]any, 0, len(choices))
	for i, raw := range choices {
		choice, _ := raw.(map[string]any)
		delta := d.eventDelta(choice)
		finish := choice["finish_reason"]
		if delta == nil {
			if shared.Str(finish) == "" {
				continue
			}
			delta = map[string]any{}
		}
		index := choice["index"]
		if index == nil {
			index = i
		}
		out = append(out, map[string]any{"index": index, "delta": delta, "finish_reason": finish})
	}
	if len(out) == 0 && p["usage"] == nil {
		return nil
	}
	chunk := map[string]any{
		"id":      shared.FirstNonEmpty(shared.Str(p["id"]), "chatcmpl-codearts"),
		"object":  "chat.completion.chunk",
		"created": shared.ToInt(p["created"]),
		"model":   shared.Str(p["model"]),
		"choices": out,
	}
	if p["usage"] != nil {
		chunk["usage"] = p["usage"]
	}
	return shared.MustJSON(chunk)
}

func (d *caStreamDecoder) eventDelta(choice map[string]any) map[string]any {
	switch delta := choice["delta"].(type) {
	case map[string]any:
		return delta
	case string:
		return map[string]any{"content": delta}
	}
	if message, ok := choice["message"].(map[string]any); ok {
		if message["role"] == nil {
			message["role"] = "assistant"
		}
		return message // retain reasoning and tools as well as content
	}
	text, _ := choice["text"].(string)
	if output, ok := choice["output"].([]any); ok {
		var b strings.Builder
		for _, item := range output {
			m, _ := item.(map[string]any)
			switch m["type"] {
			case "output_text":
				part, _ := m["text"].(string)
				b.WriteString(part)
			case "message":
				parts, _ := m["content"].([]any)
				for _, part := range parts {
					content, _ := part.(map[string]any)
					if content["type"] == "output_text" {
						value, _ := content["text"].(string)
						b.WriteString(value)
					}
				}
			}
		}
		text = b.String()
	}
	if text == "" || text == d.lastText {
		return nil
	}
	delta := strings.TrimPrefix(text, d.lastText)
	d.lastText = text
	return map[string]any{"content": delta}
}
