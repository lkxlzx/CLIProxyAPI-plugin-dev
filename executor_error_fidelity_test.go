package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

var executorErrorFixtures = []struct {
	name, body, code, message string
	status, retry             int
}{
	{"codearts", `{"error":{"code":"TM.00001041","message":"busy"}}`, "TM.00001041", "busy", 429, 0},
	{"bare string error", `{"error":"bad model"}`, "upstream_error", "bad model", 502, 0},
	{"message only", `{"error":{"message":"request param is invalid"}}`, "upstream_error", "request param is invalid", 400, 0},
	{"WB msg", `{"code":14003,"msg":"display this failure"}`, "14003", "display this failure", 502, 0},
	{"WB msg only", `{"msg":"gateway failure"}`, "upstream_error", "gateway failure", 502, 0},
	{"WB overload", `{"code":10000,"msg":"invoke model error","retry_policy":{"retry_after":17},"extError":{"code":"502001","message":"Upstream service temporarily unavailable","type":"overloaded_error"}}`, "502001", "Upstream service temporarily unavailable", 429, 17},
	{"WB extError only", `{"extError":{"code":"upstream_failed","msg":"nested message"}}`, "upstream_failed", "nested message", 502, 0},
	{"explicit error with choices", `{"error":{"code":"failed","message":"partial reply failed"},"choices":[{"delta":{"content":"partial"}}]}`, "failed", "partial reply failed", 502, 0},
}

func TestExecutorErrorFidelityCollapse(t *testing.T) {
	normal := "data: {\"id\":\"x\",\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n"
	for _, tc := range executorErrorFixtures {
		t.Run(tc.name, func(t *testing.T) {
			for name, input := range map[string]string{
				"bare":      tc.body,
				"first":     "data: " + tc.body + "\n\n" + normal + "data: [DONE]\n\n",
				"middle":    normal + "data: " + tc.body + "\n\n" + normal,
				"tail":      normal + "data: [DONE]\n\ndata: " + tc.body,
				"multiline": normal + "event: error\r\ndata: " + strings.Replace(tc.body, ",", ",\r\ndata: ", 1) + "\r\n\r\n",
			} {
				t.Run(name, func(t *testing.T) {
					out := collapseSSEToChatCompletion([]byte(input), "m")
					var compact bytes.Buffer
					if err := json.Compact(&compact, out); err != nil || compact.String() != tc.body {
						t.Fatalf("error envelope changed: %s (%v)", out, err)
					}
					code, msg := embeddedError(out)
					if code != tc.code || msg != tc.message {
						t.Fatalf("error=(%q,%q), want (%q,%q)", code, msg, tc.code, tc.message)
					}
					st, ra, msg := mapQuotaStatus(200, out)
					if st != tc.status || ra != tc.retry || msg == "" {
						t.Fatalf("mapped=(%d,%d,%q)", st, ra, msg)
					}
				})
			}
		})
	}
}

func TestExecutorCollapseMultilineNormal(t *testing.T) {
	body := ": keepalive\r\nevent: message\r\ndata: {\"id\":\"x\",\"model\":\"m\",\r\ndata: \"choices\":[{\"delta\":{\"role\":\"assistant\",\"content\":\"hello\",\"reasoning_content\":\"reason\",\"tool_calls\":[{\"index\":0,\"id\":\"tool\",\"function\":{\"name\":\"f\",\"arguments\":\"{\"}}]}}]}\r\n\r\n" +
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"}"}}]},"finish_reason":"tool_calls"}],"usage":{"completion_thinking_tokens":0,"original_credit":0,"prompt_tokens_details":{"future":true}}}` + "\n\ndata: [DONE]\n\n"
	out := collapseSSEToChatCompletion([]byte(body), "fallback")
	var result struct {
		Model   string `json:"model"`
		Choices []struct {
			Message struct {
				Content   string `json:"content"`
				Reasoning string `json:"reasoning_content"`
				ToolCalls []struct {
					Function struct{ Name, Arguments string }
				} `json:"tool_calls"`
			} `json:"message"`
			Finish string `json:"finish_reason"`
		} `json:"choices"`
		Usage json.RawMessage `json:"usage"`
	}
	if err := json.Unmarshal(out, &result); err != nil {
		t.Fatal(err)
	}
	if result.Model != "m" || len(result.Choices) != 1 {
		t.Fatalf("bad completion: %s", out)
	}
	c := result.Choices[0]
	if c.Message.Content != "hello" || c.Message.Reasoning != "reason" || c.Finish != "tool_calls" || len(c.Message.ToolCalls) != 1 || c.Message.ToolCalls[0].Function.Arguments != "{}" || c.Message.ToolCalls[0].Function.Name != "f" {
		t.Fatalf("normal chunks changed: %s", out)
	}
	if string(result.Usage) != `{"completion_thinking_tokens":0,"original_credit":0,"prompt_tokens_details":{"future":true}}` {
		t.Fatalf("usage changed: %s", result.Usage)
	}
}

type executorMockEvent struct {
	payload []byte
	err     error
}
type executorMockStream struct {
	events []executorMockEvent
	closed int
}

func (s *executorMockStream) NextEvent() ([]byte, error) {
	if len(s.events) == 0 {
		return nil, io.EOF
	}
	e := s.events[0]
	s.events = s.events[1:]
	return e.payload, e.err
}
func (s *executorMockStream) Close() error { s.closed++; return nil }

func TestExecutorNextStreamEventErrors(t *testing.T) {
	for _, tc := range executorErrorFixtures {
		t.Run(tc.name, func(t *testing.T) {
			st := &executorMockStream{events: []executorMockEvent{{[]byte(tc.body), io.EOF}}}
			ev, err := nextStreamEvent(st)
			var ue *engine.UpstreamError
			if len(ev) != 0 || !errors.As(err, &ue) || ue.Status != 200 || string(ue.Body) != tc.body {
				t.Fatalf("error lost: %s %v", ev, err)
			}
		})
	}
	original := &engine.UpstreamError{Status: 200, Body: []byte("并发会话数已达上限")}
	st := &executorMockStream{events: []executorMockEvent{{nil, fmt.Errorf("decoder: %w", original)}}}
	_, err := nextStreamEvent(st)
	var ue *engine.UpstreamError
	if !errors.As(err, &ue) || ue != original {
		t.Fatalf("decoder error replaced: %v", err)
	}
}

func TestExecutorPumpStreamFidelity(t *testing.T) {
	role := []byte(`{"choices":[{"delta":{"role":"assistant"},"finish_reason":null}]}`)
	content := []byte(`{"choices":[{"delta":{"content":"hello"},"finish_reason":null}]}`)
	for _, tc := range executorErrorFixtures {
		for _, position := range []string{"first", "after role", "after content"} {
			t.Run(tc.name+"/"+position, func(t *testing.T) {
				first := role
				events := []executorMockEvent{{[]byte(tc.body), nil}, {[]byte("[DONE]"), nil}}
				wantEmitted := [][]byte{frameSSE(role)}
				if position == "first" {
					first = []byte(tc.body)
					wantEmitted = nil
				}
				if position == "after content" {
					events = append([]executorMockEvent{{content, nil}}, events...)
					wantEmitted = append(wantEmitted, frameSSE(content))
				}
				st := &executorMockStream{events: events}
				var emitted [][]byte
				canceled, closed := 0, 0
				auth := t.Name()
				pumpStreamTo(st, func() { canceled++ }, first, auth, func(p []byte) error { emitted = append(emitted, p); return nil }, func(msg string, detail map[string]any) {
					closed++
					if msg == "" || detail["code"] != "upstream_http_error" || detail["http_status"] != tc.status || detail["retry_after_seconds"] != tc.retry {
						t.Errorf("close error lost: %s %#v", msg, detail)
					}
				})
				if canceled != 1 || closed != 1 || st.closed != 1 || len(emitted) != len(wantEmitted) {
					t.Fatalf("lifetime/emitted=%d/%d/%d/%d", canceled, closed, st.closed, len(emitted))
				}
				for i := range emitted {
					if !bytes.Equal(emitted[i], wantEmitted[i]) {
						t.Fatalf("normal event changed: %s", emitted[i])
					}
				}
				status, ok := internal.LookupRequestStatus(auth, "")
				if !ok || status.HTTPStatus != tc.status || status.Status == "ok" {
					t.Fatalf("failure status not recorded: %+v", status)
				}
			})
		}
	}
}

func TestExecutorRunStreamLocalErrors(t *testing.T) {
	for _, prefix := range []string{"", "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\n\n"} {
		for _, tc := range executorErrorFixtures {
			t.Run(tc.name+fmt.Sprint(len(prefix)), func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, prefix+"data: "+tc.body+"\n\ndata: [DONE]\n\n")
				}))
				defer server.Close()
				// Empty stream_id buffers locally; no credentials or host RPC involved.
				out, err := runStream("", &engine.RequestSpec{Method: http.MethodGet, URL: server.URL, Stream: true, Decoder: shared.SSEDecoder}, t.Name(), "m")
				if err != nil {
					t.Fatal(err)
				}
				var envelope shared.Envelope
				if err := json.Unmarshal(out, &envelope); err != nil {
					t.Fatal(err)
				}
				if envelope.OK || envelope.Error == nil || envelope.Error.HTTPStatus != tc.status || envelope.Error.RetryAfterSeconds != tc.retry || envelope.Error.Message == "" {
					t.Fatalf("wrong stream result: %s", out)
				}
			})
		}
	}
}

func TestExecutorPumpDecoderAndNormalClose(t *testing.T) {
	for _, decoderErr := range []error{nil, &engine.UpstreamError{Status: 200, Body: []byte("积分已耗尽")}, &engine.UpstreamError{Status: 403, Body: []byte(`{"msg":"forbidden"}`)}} {
		st := &executorMockStream{events: []executorMockEvent{{[]byte("[DONE]"), io.EOF}}}
		if decoderErr != nil {
			st.events = []executorMockEvent{{nil, decoderErr}}
		}
		closed, canceled, emitted := 0, 0, 0
		pumpStreamTo(st, func() { canceled++ }, []byte(`{"choices":[{"delta":{"content":"hi"},"finish_reason":null}]}`), "", func([]byte) error { emitted++; return nil }, func(msg string, detail map[string]any) {
			closed++
			if decoderErr == nil {
				if msg != "" || detail != nil {
					t.Errorf("normal close failed: %s %#v", msg, detail)
				}
				return
			}
			ue := decoderErr.(*engine.UpstreamError)
			status, retry, _ := mapQuotaStatus(ue.Status, ue.Body)
			if detail["http_status"] != status || detail["retry_after_seconds"] != retry {
				t.Errorf("decoder mapping changed: %#v", detail)
			}
		})
		wantEmitted := 1
		if decoderErr == nil {
			wantEmitted = 2
		}
		if closed != 1 || canceled != 1 || st.closed != 1 || emitted != wantEmitted {
			t.Fatal("incorrect stream lifetime")
		}
	}
}
