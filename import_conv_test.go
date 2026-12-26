package main

import (
	"encoding/json"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	_ "github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/codearts"
	_ "github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_cn"
	_ "github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_intl"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
)

// A hub "workbuddy-accounts" export entry must be converted to the CPA credential
// schema so provider detection + ParseCredential both succeed on import.
func TestNormalizeHubAccount(t *testing.T) {
	raw := []byte(`{"accounts":[
		{"uid":"hub-intl","nickname":"Example","accessToken":"fixture","domain":"www.workbuddy.ai","product":"workbuddy"},
		{"uid":"hub-cn","refreshToken":"fixture","realm":"cn","product":"ide"}
	]}`)
	var export struct {
		Accounts []json.RawMessage `json:"accounts"`
	}
	if err := json.Unmarshal(raw, &export); err != nil || len(export.Accounts) != 2 {
		t.Fatalf("fixture parse: %v", err)
	}
	for i, want := range []struct {
		provider core.Provider
		uid      string
	}{
		{core.ProviderWBIntl, "hub-intl"},
		{core.ProviderWBCN, "hub-cn"},
	} {
		conv := normalizeHubAccount(export.Accounts[i])
		prov := internal.ProviderForParse("", conv)
		if prov != want.provider {
			t.Fatalf("converted provider=%q want %q", prov, want.provider)
		}
		acc, err := core.Dispatch(prov).ParseCredential(conv)
		if err != nil || acc == nil || acc.UID != want.uid {
			t.Fatalf("converted %s account failed identity check: %v", prov, err)
		}
	}
}
