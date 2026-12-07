package shared

import (
	"encoding/json"
	"strings"
	"testing"
)

// RedactSecrets must mask credentials echoed by upstream error bodies while
// leaving ordinary message text and the JSON structure intact.
func TestRedactSecretsKeyValueForms(t *testing.T) {
	cases := []struct {
		in       string
		noSecret string // a substring of the *value* that must not survive
	}{
		{`accessToken=abc.def.ghi`, "abc.def.ghi"},
		{`{"accessToken":"abc123","msg":"expired"}`, "abc123"},
		{`X-Refresh-Token: abcd1234; other`, "abcd1234"},
		{`api_key=hunter2&model=gpt`, "hunter2"},
		{`password:"p@ss"`, "p@ss"},
		{`Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.payload.sig`, "eyJhbGciOiJIUzI1NiJ9"},
	}
	for _, c := range cases {
		got := RedactSecrets(c.in)
		if strings.Contains(got, c.noSecret) {
			t.Fatalf("secret survived redaction: in=%q out=%q", c.in, got)
		}
		if !strings.Contains(got, "***") {
			t.Fatalf("no mask applied: in=%q out=%q", c.in, got)
		}
	}
	// The redacted JSON must still parse (opening quotes preserved).
	jsonIn := `{"error":{"message":"bad","accessToken":"abc123"},"model":"glm"}`
	if !json.Valid([]byte(RedactSecrets(jsonIn))) {
		t.Fatalf("redaction produced invalid JSON: %q", RedactSecrets(jsonIn))
	}
	// Plain message text passes through unchanged.
	plain := "concurrent session limit reached (3)"
	if got := RedactSecrets(plain); got != plain {
		t.Fatalf("plain text altered: %q -> %q", plain, got)
	}
	// A substring key match inside another word must not be redacted.
	if got := RedactSecrets("max_tokens=8192"); got != "max_tokens=8192" {
		t.Fatalf("substring key false positive: %q", got)
	}
}