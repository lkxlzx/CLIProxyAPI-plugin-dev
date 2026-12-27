package main

import (
	"encoding/json"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	_ "github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/codearts"
	_ "github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_cn"
	_ "github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_intl"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

func TestImportHubRegionMatchesStandardDocument(t *testing.T) {
	for _, tc := range []struct {
		marker map[string]string
		want   core.Provider
	}{
		{map[string]string{"provider": "workbuddy-cn", "domain": "copilot.tencent.com"}, core.ProviderWBCN},
		{map[string]string{"provider": "workbuddy-cn"}, core.ProviderWBCN},
		{map[string]string{"type": "workbuddy", "oauth_provider": "WORKBUDDY-CN"}, core.ProviderWBCN},
		{map[string]string{"type": "workbuddy-cn"}, core.ProviderWBCN},
		{map[string]string{"domain": "copilot.tencent.com"}, core.ProviderWBCN},
		{map[string]string{"type": "workbuddy", "domain": "https://COPILOT.TENCENT.COM:443/"}, core.ProviderWBCN},
		{map[string]string{"realm": "CN", "provider": "workbuddy"}, core.ProviderWBCN},
		{map[string]string{"domain": "www.codebuddy.cn"}, core.ProviderWBCN},
		{map[string]string{"domain": "workbuddy.cn"}, core.ProviderWBCN},
		{map[string]string{"realm": "intl", "domain": "www.workbuddy.ai"}, core.ProviderWBIntl},
		{map[string]string{"domain": "workbuddy.cn.example.invalid"}, core.ProviderWBIntl},
		{map[string]string{"domain": "https://www.workbuddy.ai/workbuddy.cn"}, core.ProviderWBIntl},
	} {
		tc.marker["uid"] = "same"
		tc.marker["accessToken"] = "fixture"
		standard := map[string]any{"provider": tc.want, "type": "workbuddy", "account": map[string]string{"uid": "same"}, "auth": map[string]string{"accessToken": "fixture"}}
		targets := planImport([]json.RawMessage{shared.MustJSON(tc.marker), shared.MustJSON(standard)}, "")
		if len(targets) != 1 || targets[0].duplicates != 1 || targets[0].account.Provider != tc.want || targets[0].name != string(tc.want)+"-same.json" {
			t.Errorf("unexpected plan for region markers %v, want %s", tc.marker, tc.want)
		}
	}
}

func TestWorkBuddyProductReflectsChatSelection(t *testing.T) {
	for _, prov := range []core.Provider{core.ProviderWBCN, core.ProviderWBIntl} {
		for _, tc := range []struct{ top, nested, want string }{
			{"", "ide", "ide"}, {"workbuddy", "CodeBuddy-IDE", "ide"}, {"ide", "vsc", "vscode"},
			{"", "codebuddy", "cli"}, {"ide", "", "workbuddy"}, {"", "unrecognized", "workbuddy"},
		} {
			auth := map[string]string{"accessToken": "fixture"}
			if tc.nested != "" {
				auth["product"] = tc.nested
			}
			doc := map[string]any{"provider": prov, "account": map[string]string{"uid": "same"}, "auth": auth}
			if tc.top != "" {
				doc["product"] = tc.top
			}
			acc, err := core.Dispatch(prov).ParseCredential(shared.MustJSON(doc))
			if err != nil || acc.Fields["product"] != tc.want {
				t.Errorf("%s: top %q, nested %q, want %q, err = %v", prov, tc.top, tc.nested, tc.want, err)
			}
		}
	}
}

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
