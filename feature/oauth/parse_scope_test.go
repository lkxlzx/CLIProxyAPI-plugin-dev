package oauth

import (
	"encoding/json"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

func decodeParse(t *testing.T, rawJSON []byte) authData {
	t.Helper()
	req, err := json.Marshal(map[string]any{"RawJSON": rawJSON})
	if err != nil {
		t.Fatalf("encode request: %v", err)
	}
	out, err := HandleAuthParse(req)
	if err != nil {
		t.Fatalf("HandleAuthParse: %v", err)
	}
	var resp authParseResponse
	if err := shared.DecodeResult(out, &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !resp.Handled {
		t.Fatal("expected Handled=true")
	}
	return resp.Auth
}

func caCredential(extra string) []byte {
	body := `{"type":"codearts","provider":"codearts","oauth_provider":"codearts",` +
		`"account":{"uid":"u1","nickname":"acct"},` +
		`"auth":{"cloud_dragon_token":"tok","refresh_token":"rt","client_id":"codearts-agent"}`
	if extra != "" {
		body += "," + extra
	}
	return []byte(body + "}")
}

func TestParseForwardsSnakeScopedRules(t *testing.T) {
	rules := `"request_scoped_errors":[{"status":429,"match":["concurrent session"],"action":"continue"}]`
	auth := decodeParse(t, caCredential(rules))
	got, ok := auth.Metadata["request_scoped_errors"]
	if !ok {
		t.Fatal("snake request_scoped_errors not forwarded")
	}
	list, ok := got.([]any)
	if !ok || len(list) != 1 {
		t.Fatalf("rules = %#v", got)
	}
}

func TestParseForwardsKebabScopedRules(t *testing.T) {
	rules := `"request-scoped-errors":[{"status":429,"match":["concurrent session"],"action":"continue"}]`
	auth := decodeParse(t, caCredential(rules))
	if _, ok := auth.Metadata["request_scoped_errors"]; !ok {
		t.Fatal("kebab request-scoped-errors not forwarded under snake key")
	}
}

func TestParseIgnoresMalformedRules(t *testing.T) {
	auth := decodeParse(t, caCredential(`"request_scoped_errors":{"oops":true}`))
	if _, ok := auth.Metadata["request_scoped_errors"]; ok {
		t.Fatal("non-array rules must be dropped")
	}
	auth = decodeParse(t, caCredential(`"request_scoped_errors":[]`))
	if _, ok := auth.Metadata["request_scoped_errors"]; ok {
		t.Fatal("empty rules must be dropped")
	}
}

func TestParseWithoutRulesHasBaseMetadata(t *testing.T) {
	auth := decodeParse(t, caCredential(""))
	if auth.Metadata["type"] != "codearts" || auth.Metadata["provider"] != "codearts" || auth.Metadata["uid"] != "u1" {
		t.Fatalf("base metadata = %#v", auth.Metadata)
	}
	if _, ok := auth.Metadata["request_scoped_errors"]; ok {
		t.Fatal("no rules expected")
	}
}