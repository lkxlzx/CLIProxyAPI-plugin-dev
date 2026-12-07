package main

import "testing"

// embeddedError must catch business errors carried inside an HTTP-200 body while
// never flagging a real completion (which also carries no error fields, or may
// carry a benign "code").
func TestEmbeddedErrorDetectsBusinessErrors(t *testing.T) {
	cases := []struct {
		name string
		body string
		want bool
	}{
		{"codearts concurrent", `{"error_code":"TM.00001041","error_msg":"并发会话数已达上限(3个)"}`, true},
		{"codearts credits", `{"error_code":"TM.00001050","error_msg":"积分已耗尽"}`, true},
		{"openai error obj", `{"error":{"message":"bad model","code":"invalid_model"}}`, true},
		{"bare non-zero code", `{"code":500,"message":"boom"}`, true},
		{"empty error obj with message", `{"error":{"message":"upstream failed"}}`, true},
		{"real completion", `{"id":"x","choices":[{"index":0,"message":{"role":"assistant","content":"hi"}}]}`, false},
		{"completion with code field", `{"code":"0","choices":[{"index":0,"message":{"content":"hi"}}]}`, false},
		{"responses output", `{"output":[{"type":"output_text","text":"hi"}]}`, false},
		{"nonzero code but has choices", `{"code":200,"choices":[{"index":0,"message":{"content":"hi"}}]}`, false},
		{"empty object", `{}`, false},
		{"empty body", ``, false},
		{"not json", `data: {"x":1}`, false},
	}
	for _, c := range cases {
		code, _ := embeddedError([]byte(c.body))
		if got := code != ""; got != c.want {
			t.Fatalf("%s: embeddedError=%q (detected=%v), want detected=%v", c.name, code, got, c.want)
		}
	}
}