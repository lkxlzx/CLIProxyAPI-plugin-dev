package main

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
	_ "github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/codearts"
	_ "github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_cn"
	_ "github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_intl"
)

// A hub "workbuddy-accounts" export entry must be converted to the CPA credential
// schema so provider detection + ParseCredential both succeed on import.
func TestNormalizeHubAccount(t *testing.T) {
	raw, err := os.ReadFile("F:/99999999.json")
	if err != nil {
		t.Skip("fixture missing")
	}
	var export struct {
		Accounts []json.RawMessage `json:"accounts"`
	}
	if err := json.Unmarshal(raw, &export); err != nil || len(export.Accounts) == 0 {
		t.Fatalf("fixture parse: %v", err)
	}
	acct := export.Accounts[0]
	// Before conversion: provider detection must fail (hub shape).
	if p := internal.ProviderForParse("", acct); p != "" {
		t.Logf("pre-convert provider=%q (expected empty for hub shape)", p)
	}
	conv := normalizeHubAccount(acct)
	prov := internal.ProviderForParse("", conv)
	if prov != core.ProviderWBIntl {
		t.Fatalf("converted provider=%q want workbuddy(intl)", prov)
	}
	acc, err := core.Dispatch(prov).ParseCredential(conv)
	if err != nil {
		t.Fatalf("parse converted: %v", err)
	}
	if acc.UID != "4aae9982-6982-40a2-ad88-b89a439e0614" {
		t.Fatalf("uid=%q", acc.UID)
	}
	t.Logf("OK provider=%s uid=%s nick=%s domain=%s", prov, acc.UID, acc.Nickname, acc.Domain)
}
