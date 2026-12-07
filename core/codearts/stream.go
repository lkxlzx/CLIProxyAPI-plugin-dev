package codearts

// stream.go: CodeArts SSE frame normalization + first-payload business-error
// preflight. The raw upstream frames are NOT guaranteed to be strict OpenAI
// chat.completion.chunk objects (they can be message/text/output variants, or
// carry an embedded error_code), so V2 rebuilt every frame into a canonical
// chunk and preflighted the first event. V3 originally forwarded frames
// verbatim, which made the host's Responses framer see no data and report
// empty_stream. This restores the V2 behaviour inside the engine's decoder
// contract (one call -> one canonical frame).

import (
	"bufio"
	"bytes"
	"encoding/json"
	"strings"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// caStreamDecoder adapts CodeArts SSE into engine.StreamDecoder. It keeps the
// pending-event / finish-state / first-payload-preflight state for one stream.
// SSEDecoder is safe to reuse as an engine.StreamDecoder because each call has a
// fresh state. Engine calls decoder sequentially from one goroutine, so no locking.
type caStreamDecoder struct {
	pending  []byte
	finishCh bool
	fired    bool // emitted at least one data frame already
	lastText string
}

func (d *caStreamDecoder) decode(r *bufio.Reader) ([]byte, error) {
	for {
		ev, err := shared.SSEDecoder(r)
		if err != nil {
			return nil, err
		}
		ev = bytes.TrimSpace(ev)
		if len(ev) == 0 {
			continue
		}
		if bytes.Equal(ev, []byte("[DONE]")) {
			d.finishCh = true
			// Forward [DONE] as a data event so strict clients (MangoDisk requires
			// done && stopped) receive the terminator. The next decode returns
			// io.EOF and the pump closes cleanly.
			return []byte("[DONE]"), nil
		}
		if _, e := d.raiseEmbedded(ev); e != nil {
			return nil, e
		}
		if frame := d.normalizeEvent(ev); len(frame) > 0 {
			d.fired = true
			return frame, nil
		}
		// unknown/ignorable frame: keep reading
	}
}

// raiseEmbedded detects a business error carried inside an HTTP-200 SSE frame
// (CodeArts reports TM.00001041/TM.00001050 etc. this way) BEFORE any content
// has been delivered, and returns it so the caller fails over.
func (d *caStreamDecoder) raiseEmbedded(data []byte) ([]byte, error) {
	if d.fired {
		return data, nil // already emitting content: don't abort mid-stream
	}
	var obj map[string]any
	if json.Unmarshal(data, &obj) != nil {
		return data, nil
	}
	if code := shared.Str(obj["error_code"]); code != "" && code != "0" {
		if st := shared.ToInt(obj["status"]); st == 0 {
			st = 200
		}
		msg := shared.FirstNonEmpty(shared.Str(obj["error_msg"]), shared.Str(obj["message"]), string(data))
		return nil, &engine.UpstreamError{Status: 200, Body: []byte(msg)}
	}
	if code := shared.Str(obj["code"]); code != "" && code != "0" {
		msg := shared.FirstNonEmpty(shared.Str(obj["error_msg"]), shared.Str(obj["message"]), string(data))
		return nil, &engine.UpstreamError{Status: 200, Body: []byte(msg)}
	}
	return data, nil
}

// normalizeEvent rebuilds one upstream data payload into a canonical OpenAI
// chat.completion.chunk frame ("data: {...}\n\n"). Mirrors V2 normalizeEvent:
// accepts choices[].delta, choices[].message, top-level delta, text, and
// output[].output_text shapes.
func (d *caStreamDecoder) normalizeEvent(data []byte) []byte {
	var payload map[string]any
	if json.Unmarshal(data, &payload) != nil {
		return nil
	}
	created := int64(0)
	if v, ok := payload["created"].(float64); ok {
		created = int64(v)
	}
	model := shared.Str(payload["model"])
	chunk := func(delta map[string]any, finish any) []byte {
		if delta == nil {
			delta = map[string]any{}
		}
		out := map[string]any{
			"id":      shared.FirstNonEmpty(shared.Str(payload["id"]), "chatcmpl-codearts"),
			"object":  "chat.completion.chunk",
			"created": created,
			"model":   model,
			"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}},
		}
		// Bare JSON (no "data:" prefix): the executor's frameSSE adds the SSE
		// envelope, matching every other core's decoder contract.
		raw, _ := json.Marshal(out)
		return raw
	}

	if choices, ok := payload["choices"].([]any); ok && len(choices) > 0 {
		choice, _ := choices[0].(map[string]any)
		delta, _ := choice["delta"].(map[string]any)
		if delta == nil {
			if message, ok := choice["message"].(map[string]any); ok {
				delta = map[string]any{"role": shared.FirstNonEmpty(shared.Str(message["role"]), "assistant")}
				if c, ok := message["content"]; ok {
					delta["content"] = c
				}
				if tcs, ok := message["tool_calls"]; ok {
					delta["tool_calls"] = tcs
				}
			} else {
				delta = map[string]any{}
			}
		}
		fr := choice["finish_reason"]
		if shared.Str(fr) != "" {
			d.finishCh = true
		}
		return chunk(delta, fr)
	}
	if delta, ok := payload["delta"].(map[string]any); ok {
		return chunk(delta, nil)
	}
	if text, ok := payload["text"]; ok {
		dv := d.textDelta(shared.Str(text))
		if dv != "" {
			return chunk(map[string]any{"content": dv}, nil)
		}
		return nil
	}
	if output, ok := payload["output"].([]any); ok {
		var sb strings.Builder
		for _, item := range output {
			if m, ok := item.(map[string]any); ok && shared.Str(m["type"]) == "output_text" {
				sb.WriteString(shared.Str(m["text"]))
			}
		}
		if dv := d.textDelta(sb.String()); dv != "" {
			return chunk(map[string]any{"content": dv}, nil)
		}
	}
	return nil
}

func (d *caStreamDecoder) textDelta(text string) string {
	if text == d.lastText {
		return ""
	}
	var delta string
	if strings.HasPrefix(text, d.lastText) {
		delta = text[len(d.lastText):]
	} else {
		delta = text
	}
	d.lastText = text
	return delta
}
