package internal

import "testing"

func TestAnalyzeChatResponse(t *testing.T) {
	cases := []struct {
		name      string
		body      string
		wantOK    bool
		wantError bool
	}{
		{"json reply", `{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`, true, false},
		{"json empty choices", `{"choices":[]}`, false, false},
		{"json error envelope", `{"error":{"message":"quota exceeded"}}`, false, true},
		{"json embedded business code", `{"code":10000,"msg":"failed"}`, false, true},
		{"sse complete", "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"},\"finish_reason\":\"stop\"}]}\n\n", true, false},
		{"sse done without content", "data: {\"choices\":[{\"delta\":{}}]}\n\ndata: [DONE]\n\n", false, true},
		{"sse truncated", "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n", false, true},
		{"sse error after content", "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: {\"error\":{\"message\":\"boom\"}}\n\n", false, true},
		{"empty", "", false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := AnalyzeChatResponse([]byte(tc.body))
			if got.OK() != tc.wantOK {
				t.Fatalf("OK = %v, want %v (analysis=%+v)", got.OK(), tc.wantOK, got)
			}
			if (got.Error != "") != tc.wantError {
				t.Fatalf("Error = %q, wantError=%v", got.Error, tc.wantError)
			}
		})
	}
}
