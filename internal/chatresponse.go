package internal

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// ChatResponseAnalysis is the shared, transport-agnostic result of inspecting a
// chat response body. It is intentionally independent of any provider package
// so executor, activity and health can use the same completion rules without
// creating an import cycle.
type ChatResponseAnalysis struct {
	Content    string
	ValidReply bool
	Completed  bool
	Error      string
}

func (a ChatResponseAnalysis) OK() bool {
	return a.ValidReply && a.Completed && a.Error == ""
}

func analyzeBusinessError(raw json.RawMessage) string {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || bytes.Equal(t, []byte("null")) || bytes.Equal(t, []byte("false")) {
		return ""
	}
	var obj struct {
		Code    json.RawMessage `json:"code"`
		Message string          `json:"message"`
		Msg     string          `json:"msg"`
		Type    string          `json:"type"`
	}
	if json.Unmarshal(t, &obj) == nil {
		if obj.Message != "" || obj.Msg != "" || obj.Type != "" {
			return FirstNonEmptyLocal(obj.Message, obj.Msg, obj.Type, "upstream_error")
		}
		if code := strings.Trim(strings.TrimSpace(string(obj.Code)), `"`); code != "" && code != "0" && !strings.EqualFold(code, "ok") {
			return "upstream_error code=" + code
		}
	}
	var text string
	if json.Unmarshal(t, &text) == nil && strings.TrimSpace(text) != "" {
		return strings.TrimSpace(text)
	}
	return ""
}

func businessErrorFromObject(raw []byte) string {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return ""
	}
	for _, key := range []string{"error", "extError"} {
		if v, ok := obj[key]; ok {
			if msg := analyzeBusinessError(v); msg != "" {
				return msg
			}
		}
	}
	if choices, ok := obj["choices"]; ok && len(bytes.TrimSpace(choices)) > 0 {
		var arr []any
		if json.Unmarshal(choices, &arr) == nil && len(arr) > 0 {
			return "" // a real completion may echo benign fields
		}
	}
	for _, key := range []string{"error_code", "code"} {
		if v, ok := obj[key]; ok {
			if msg := analyzeBusinessError(v); msg != "" {
				return msg
			}
		}
	}
	for _, key := range []string{"error_msg", "message", "msg"} {
		if v, ok := obj[key]; ok {
			var s string
			if json.Unmarshal(v, &s) == nil && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

func chatContentFromJSONObject(raw []byte) (content string, completed bool, errMsg string) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return "", false, "response is not valid JSON"
	}
	if msg := businessErrorFromObject(raw); msg != "" {
		return "", false, msg
	}
	var choices []struct {
		Message struct {
			Content   string `json:"content"`
			Reasoning string `json:"reasoning_content"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	}
	if rawChoices, ok := obj["choices"]; ok {
		if err := json.Unmarshal(rawChoices, &choices); err != nil {
			return "", false, "invalid choices payload"
		}
	}
	for _, c := range choices {
		if c.Message.Content != "" {
			content += c.Message.Content
		} else if c.Message.Reasoning != "" {
			content += c.Message.Reasoning
		}
		if c.FinishReason != "" {
			completed = true
		}
	}
	if len(choices) > 0 && strings.TrimSpace(content) != "" {
		// Non-streaming completion may omit finish_reason on some gateways; a
		// non-empty assistant message in a valid choices array is enough.
		completed = true
	}
	return content, completed, ""
}

// AnalyzeChatResponse inspects either a JSON chat completion or an SSE stream.
// It distinguishes an actual assistant reply plus completion signal from
// heartbeats, empty choices, error envelopes and truncated streams.
func AnalyzeChatResponse(body []byte) ChatResponseAnalysis {
	t := bytes.TrimSpace(body)
	if len(t) == 0 {
		return ChatResponseAnalysis{Error: "empty response"}
	}
	if t[0] == '{' || t[0] == '[' {
		content, completed, errMsg := chatContentFromJSONObject(t)
		if errMsg != "" {
			return ChatResponseAnalysis{Error: errMsg}
		}
		return ChatResponseAnalysis{Content: content, ValidReply: strings.TrimSpace(content) != "", Completed: completed}
	}

	// SSE stream. The provider cores force stream:true even for non-stream
	// callers, so a successful HTTP 200 can be an event stream.
	r := bufio.NewReader(bytes.NewReader(t))
	var content strings.Builder
	doneSeen := false
	finishSeen := false
	sawFrame := false
	for {
		data, err := shared.SSEDecoder(r)
		if err == io.EOF {
			break
		}
		if err != nil {
			return ChatResponseAnalysis{Content: content.String(), Error: "sse decode: " + err.Error()}
		}
		payload := strings.TrimSpace(string(data))
		if payload == "" {
			continue
		}
		sawFrame = true
		if payload == "[DONE]" {
			doneSeen = true
			continue
		}
		var obj map[string]json.RawMessage
		if json.Unmarshal([]byte(payload), &obj) != nil {
			continue
		}
		if msg := businessErrorFromObject([]byte(payload)); msg != "" {
			return ChatResponseAnalysis{Content: content.String(), Error: msg}
		}
		var chunk struct {
			Choices []struct {
				Delta struct {
					Content   string `json:"content"`
					Reasoning string `json:"reasoning_content"`
				} `json:"delta"`
				FinishReason string `json:"finish_reason"`
			} `json:"choices"`
		}
		if json.Unmarshal([]byte(payload), &chunk) != nil {
			continue
		}
		for _, ch := range chunk.Choices {
			if ch.Delta.Content != "" {
				content.WriteString(ch.Delta.Content)
			} else if ch.Delta.Reasoning != "" {
				content.WriteString(ch.Delta.Reasoning)
			}
			if ch.FinishReason != "" {
				finishSeen = true
			}
		}
	}
	if !sawFrame {
		return ChatResponseAnalysis{Error: "response has no SSE data frame"}
	}
	completed := doneSeen || finishSeen
	if !completed {
		return ChatResponseAnalysis{Content: content.String(), Error: "stream ended without completion signal"}
	}
	if strings.TrimSpace(content.String()) == "" {
		return ChatResponseAnalysis{Error: "response has no assistant content"}
	}
	return ChatResponseAnalysis{Content: content.String(), ValidReply: true, Completed: true}
}

// ChatResponseError formats a stable, redacted reason for callers that need an
// error value rather than a boolean.
func ChatResponseError(a ChatResponseAnalysis) error {
	if a.Error != "" {
		return fmt.Errorf("%s", a.Error)
	}
	if !a.ValidReply {
		return fmt.Errorf("response has no valid assistant reply")
	}
	if !a.Completed {
		return fmt.Errorf("response did not complete")
	}
	return nil
}
