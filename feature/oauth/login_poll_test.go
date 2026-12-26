package oauth

import (
	"strings"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	_ "github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_cn"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// The CPA host persists auth.login.poll results itself; without ID/FileName it
// cannot resolve an auth file path (resolveAuthPath ends in "missing id"), and
// without Metadata the host loses the region/uid markers its refresh gates read.
func TestAuthLoginPollRespCarriesPersistableAuthRecord(t *testing.T) {
	raw := []byte(`{"type":"workbuddy","provider":"workbuddy-cn","auth":{"refreshToken":"rt","accessToken":"at"},"account":{"uid":"u-1","nickname":"CN Acct"}}`)
	acc, err := core.Dispatch(core.ProviderWBCN).ParseCredential(raw)
	if err != nil {
		t.Fatalf("ParseCredential: %v", err)
	}
	out := authLoginPollResp(&core.OAuthResult{Status: "success", Message: "login complete", Account: acc})
	var resp struct {
		Status string   `json:"Status"`
		Auth   authData `json:"Auth"`
	}
	if err := shared.DecodeResult(out, &resp); err != nil {
		t.Fatalf("decode poll response: %v", err)
	}
	if resp.Status != "success" {
		t.Fatalf("Status = %q", resp.Status)
	}
	if resp.Auth.ID != "workbuddy-cn-u-1.json" || resp.Auth.FileName != resp.Auth.ID {
		t.Fatalf("ID/FileName = %q/%q, want workbuddy-cn-u-1.json", resp.Auth.ID, resp.Auth.FileName)
	}
	if resp.Auth.Provider != "workbuddy-cn" {
		t.Fatalf("Provider = %q", resp.Auth.Provider)
	}
	if resp.Auth.Metadata["type"] != "workbuddy-cn" || resp.Auth.Metadata["provider"] != "workbuddy-cn" || resp.Auth.Metadata["uid"] != "u-1" {
		t.Fatalf("Metadata = %#v", resp.Auth.Metadata)
	}
	if resp.Auth.Attributes["provider"] != "workbuddy-cn" || resp.Auth.Attributes["uid"] != "u-1" {
		t.Fatalf("Attributes = %#v", resp.Auth.Attributes)
	}
	if string(resp.Auth.StorageJSON) != string(raw) {
		t.Fatalf("StorageJSON not forwarded verbatim")
	}
	// Wire shape must use the host-facing capitalised keys (pluginapi.AuthData
	// has no json tags).
	if !strings.Contains(string(out), `"ID":"workbuddy-cn-u-1.json"`) || !strings.Contains(string(out), `"StorageJSON"`) {
		t.Fatalf("unexpected wire shape: %s", out)
	}
}

// A newly saved credential must be identifiable in the account-list id space so
// the panel can confirm (and retry) the rendered list state.
func TestParseAndPollShareSameFileName(t *testing.T) {
	raw := []byte(`{"type":"codearts","provider":"codearts","oauth_provider":"codearts","account":{"uid":"u-9","nickname":"CA"},"auth":{"cloud_dragon_token":"tok","refresh_token":"rt"}}`)
	parsed := decodeParse(t, raw)
	acc, err := core.Dispatch(core.ProviderCodeArts).ParseCredential(raw)
	if err != nil {
		t.Fatalf("ParseCredential: %v", err)
	}
	pollOut := authLoginPollResp(&core.OAuthResult{Status: "success", Account: acc})
	var pollResp struct {
		Auth authData `json:"Auth"`
	}
	if err := shared.DecodeResult(pollOut, &pollResp); err != nil {
		t.Fatalf("decode poll: %v", err)
	}
	if parsed.ID != "codearts-u-9.json" || pollResp.Auth.ID != parsed.ID || pollResp.Auth.FileName != parsed.FileName {
		t.Fatalf("file name drift: parse=%q poll=%q", parsed.ID, pollResp.Auth.ID)
	}
}
