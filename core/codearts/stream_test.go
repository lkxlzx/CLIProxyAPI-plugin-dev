package codearts

import (
	"bufio"
	"strings"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
)

func decodeAll(t *testing.T, body string) ([]string, error) {
	t.Helper()
	d := &caStreamDecoder{}
	r := bufio.NewReader(strings.NewReader(body))
	var out []string
	for {
		ev, err := d.decode(r)
		if err != nil {
			return out, err
		}
		out = append(out, string(ev))
	}
}

func TestCADecoderNormalizesChoicesDelta(t *testing.T) {
	body := "data: {\"id\":\"x\",\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"},\"finish_reason\":null}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: [DONE]\n\n"
	out, err := decodeAll(t, body)
	if err == nil {
		t.Fatal("expected io.EOF at [DONE]")
	}
	// 2 chunks + a forwarded [DONE] frame
	if len(out) != 3 {
		t.Fatalf("frames=%d want 3: %v", len(out), out)
	}
	for _, f := range out[:2] {
		if !strings.HasPrefix(f, "{") {
			t.Fatalf("frame must be bare JSON, got %q", f)
		}
	}
	if !strings.Contains(out[0], "\"object\":\"chat.completion.chunk\"") {
		t.Fatalf("missing object field: %s", out[0])
	}
	if !strings.Contains(out[1], "\"finish_reason\":\"stop\"") {
		t.Fatalf("missing finish_reason: %s", out[1])
	}
	if out[2] != "[DONE]" {
		t.Fatalf("[DONE] not forwarded: %q", out[2])
	}
}

func TestCADecoderNormalizesMessageShape(t *testing.T) {
	body := "data: {\"choices\":[{\"message\":{\"role\":\"assistant\",\"content\":\"yo\"},\"finish_reason\":\"stop\"}]}\n\n"
	out, err := decodeAll(t, body)
	if err == nil {
		t.Fatal("expected EOF")
	}
	if len(out) != 1 || !strings.Contains(out[0], "\"content\":\"yo\"") {
		t.Fatalf("message shape not normalized: %v", out)
	}
}

func TestCADecoderPreflightEmbeddedError(t *testing.T) {
	body := "data: {\"error_code\":\"TM.00001041\",\"error_msg\":\"并发会话数已达上限(3个)\"}\n\n"
	_, err := decodeAll(t, body)
	if err == nil {
		t.Fatal("expected embedded-error")
	}
	var ue *engine.UpstreamError
	if !asUpstream(err, &ue) {
		t.Fatalf("want *engine.UpstreamError, got %T: %v", err, err)
	}
	if !strings.Contains(string(ue.Body), "并发会话") {
		t.Fatalf("body=%q", ue.Body)
	}
}

func TestCADecoderOutputTextShape(t *testing.T) {
	body := "data: {\"output\":[{\"type\":\"output_text\",\"text\":\"hello\"}]}\n\n"
	out, err := decodeAll(t, body)
	if err == nil {
		t.Fatal("expected EOF")
	}
	if len(out) != 1 || !strings.Contains(out[0], "\"content\":\"hello\"") {
		t.Fatalf("output_text not normalized: %v", out)
	}
}

func TestCADecoderPreservesErrorEnvelopes(t *testing.T) {
	for _, payload := range []string{
		`{"error_code":"TM.00001041","error_msg":"busy","retry_policy":{"retry_after":9}}`,
		`{"code":503,"message":"retry"}`,
		`{"error":{"code":"TM.00001050","message":"quota"},"choices":[{"delta":{"content":"ignore"}}]}`,
		`{"error":"bad request"}`, `{"extError":{"message":"busy"}}`,
		`{"msg":"failed"}`, `{"error_msg":"failed"}`, `{"message":"failed"}`,
	} {
		for _, prefix := range []string{"", "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\n\n", "data: {\"text\":\"partial\"}\n\ndata: [DONE]\n\n"} {
			_, err := decodeAll(t, prefix+"data: "+payload+"\n\n")
			ue, ok := err.(*engine.UpstreamError)
			if !ok || ue.Status != 200 || string(ue.Body) != payload {
				t.Errorf("prefix=%q payload=%s: got %#v", prefix, payload, err)
			}
		}
	}
}

func TestCADecoderVariantsAndUsage(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{`{"message":{"role":"assistant","content":"hi"}}`, `"content":"hi"`},
		{`{"output":[{"type":"message","content":[{"type":"output_text","text":"hi"}]}]}`, `"content":"hi"`},
		{`{"choices":[{"message":{"content":"hi","reasoning_content":"why"}}]}`, `"reasoning_content":"why"`},
		{`{"choices":[{"text":" hi "}]}`, `"content":" hi "`},
		{`{"code":200,"delta":{"content":"ok"}}`, `"content":"ok"`},
		{`{"delta":"hi"}`, `"content":"hi"`},
		{`{"text":" hi "}`, `"content":" hi "`},
		{`{"output":[{"type":"output_text","text":" hi "}]}`, `"content":" hi "`},
		{`{"choices":[{"delta":{"content":"hi"}}],"usage":{"total_tokens":5}}`, `"total_tokens":5`},
		{`{"choices":[],"usage":{"total_tokens":8}}`, `"total_tokens":8`},
		{`{"usage":{"future":true}}`, `"future":true`},
	} {
		out, err := decodeAll(t, "data: "+tc.input+"\n\n")
		if len(out) != 1 || !strings.Contains(out[0], tc.want) {
			t.Errorf("input=%s, want %s in %s (err=%v)", tc.input, tc.want, out, err)
		}
	}
}

func asUpstream(err error, target **engine.UpstreamError) bool {
	ue, ok := err.(*engine.UpstreamError)
	if ok {
		*target = ue
	}
	return ok
}
