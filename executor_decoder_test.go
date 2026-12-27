package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/codearts"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

func localCASpec(t *testing.T, sse string) *engine.RequestSpec {
	t.Helper()
	c := codearts.Core{}
	acc, err := c.ParseCredential([]byte(`{"user_id":"test","cloud_dragon_token":"mock"}`))
	if err != nil {
		t.Fatal(err)
	}
	spec, err := c.SpecChat(acc, []byte(`{"messages":[{"role":"user","content":"hi"}]}`), "m", false)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, sse)
	}))
	t.Cleanup(srv.Close)
	return &engine.RequestSpec{Method: http.MethodGet, URL: srv.URL, Decoder: spec.Decoder}
}

func TestNonStreamUsesCodeArtsDecoder(t *testing.T) {
	body := strings.Join([]string{
		`data: {"text":" hi"}`,
		`data: {"text":" hi there"}`,
		`data: {"output":[{"type":"output_text","text":" hi there!"}]}`,
		`data: {"delta":{"reasoning_content":"a"}}`,
		`data: {"choices":[{"message":{"content":"\n","reasoning_content":"b","tool_calls":[{"id":"tool","function":{"name":"fn","arguments":"{"}}]}}]}`,
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"}"}}]},"finish_reason":"tool_calls"}]}`,
		`data: {"choices":[],"usage":{"total_tokens":8,"future":true}}`,
		`data: [DONE]`,
	}, "\n\n")
	out, err := runNonStream(nil, localCASpec(t, body), t.Name(), "m")
	if err != nil {
		t.Fatal(err)
	}
	var result executorResponse
	if err := shared.DecodeResult(out, &result); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"content":" hi there!\n"`, `"reasoning_content":"ab"`, `"arguments":"{}"`, `"name":"fn"`, `"id":"tool"`, `"finish_reason":"tool_calls"`, `"total_tokens":8`, `"future":true`} {
		if !strings.Contains(string(result.Payload), want) {
			t.Errorf("missing %s: %s", want, result.Payload)
		}
	}
}

func TestNonStreamAcceptsNonTextCompletions(t *testing.T) {
	for _, tc := range []struct{ event, want string }{
		{`{"choices":[{"delta":{"reasoning_content":"why"},"finish_reason":"stop"}]}`, `"reasoning_content":"why"`},
		{`{"choices":[{"message":{"tool_calls":[{"id":"1","function":{"name":"a"}},{"id":"2","function":{"name":"b"}}]},"finish_reason":"tool_calls"}]}`, `"name":"a"`},
	} {
		out, err := runNonStream(nil, localCASpec(t, "data: "+tc.event+"\n\n"), t.Name(), "m")
		if err != nil {
			t.Fatal(err)
		}
		var result executorResponse
		if err := shared.DecodeResult(out, &result); err != nil || !strings.Contains(string(result.Payload), tc.want) {
			t.Errorf("missing %q from %s: %v", tc.want, result.Payload, err)
		}
	}
}

func TestNonStreamRejectsFalseSuccess(t *testing.T) {
	for name, body := range map[string]string{
		"empty": "", "comments": ": ping\n\n", "done": "data: [DONE]\n\n",
		"role":      "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"},\"finish_reason\":\"stop\"}]}\n\n",
		"usage":     "data: {\"usage\":{\"total_tokens\":4}}\n\ndata: [DONE]\n\n",
		"unknown":   "data: {\"unknown\":1}\n\ndata: [DONE]\n\n",
		"truncated": `data: {"text":"partial"}`,
		"malformed": "data: {\"text\":\"partial\"}\n\ndata: {bad\n\ndata: [DONE]\n\n",
		"late":      "data: {\"text\":\"partial\"}\n\ndata: [DONE]\n\n" + `data: {"error_code":"TM.00001050","error_msg":"busy","retry_policy":{"retry_after":7}}`,
	} {
		t.Run(name, func(t *testing.T) {
			out, err := runNonStream(nil, localCASpec(t, body), t.Name(), "m")
			if err != nil {
				t.Fatal(err)
			}
			var env shared.Envelope
			if err := json.Unmarshal(out, &env); err != nil || env.OK || env.Error == nil || env.Error.HTTPStatus < 400 {
				t.Fatalf("expected structured failure, got %s (%v)", out, err)
			}
			if name == "late" && (env.Error.HTTPStatus != 429 || env.Error.RetryAfterSeconds != 7 || !strings.Contains(env.Error.Message, "TM.00001050")) {
				t.Fatalf("lost upstream error details: %s", out)
			}
		})
	}
}
