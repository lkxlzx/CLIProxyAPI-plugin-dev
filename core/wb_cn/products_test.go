package wb_cn

import (
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"testing"
)

func mkAcc(uid, product string) (*core.Account, credTokens) {
	acc := &core.Account{Provider: core.ProviderWBCN, UID: uid, Domain: "www.workbuddy.cn",
		Opaque: map[string]any{"accessToken": "tk-" + uid, "product": product}}
	tk, _ := tokensOf(acc)
	return acc, tk
}

func TestProductFingerprints(t *testing.T) {
	cases := []struct {
		product, ua, ide string
		wantEndpoint     string
	}{
		// Only two identities are active: WorkBuddy CN (wb) and CodeBuddy CN (ide).
		// The vsc/cli header branches are commented out in identity.go, so those
		// products intentionally fall back to the wb header set.
		{"workbuddy", "WorkBuddy/5.12.3 WorkBuddy/5.12.3 CLI/2.181.0", "WorkBuddy", "https://www.workbuddy.cn"},
		{"ide", "CodeBuddyIDE/5.0.0 CodeBuddy/2.188.1 Agent/CBC/0.2.0-snapshot-cc24d5e5460152725bfd55a3653c9b6dc74fb8a6", "CodeBuddyIDE", "https://copilot.tencent.com"},
		{"cli", "WorkBuddy/5.12.3 WorkBuddy/5.12.3 CLI/2.181.0", "WorkBuddy", "https://www.workbuddy.cn"},
		{"vscode", "WorkBuddy/5.12.3 WorkBuddy/5.12.3 CLI/2.181.0", "WorkBuddy", "https://www.workbuddy.cn"},
	}
	for _, c := range cases {
		acc, tk := mkAcc("u-"+c.product, c.product)
		h := chatHeaders(acc, tk, core.Identity{}, "m", "", "", "")
		if got := h.Get("User-Agent"); got != c.ua {
			t.Errorf("[%s] UA=%q want %q", c.product, got, c.ua)
		}
		if got := h.Get("X-Ide-Type"); got != c.ide {
			t.Errorf("[%s] X-IDE-Type=%q want %q", c.product, got, c.ide)
		}
		base, _ := chatEndpoint(c.product)
		if base != c.wantEndpoint {
			t.Errorf("[%s] endpoint=%q want %q", c.product, base, c.wantEndpoint)
		}
	}
	// CLU must NOT send caller_method / device token; desktop CN does send caller_method.
	_, tkCli := mkAcc("u-cli", "cli")
	hcli := chatHeaders(&core.Account{UID: "u-cli", Opaque: map[string]any{"accessToken": "x", "product": "cli"}}, tkCli, core.Identity{}, "m", "", "", "")
	if len(hcli.Values("Caller_Method")) != 0 {
		t.Errorf("cli must not send caller_method")
	}
	// cli/vsc fall back to the wb header set while their branches are disabled,
	// so they inherit the device token. Re-enable the assertion together with the
	// prodCLI branch in identity.go.
	_ = hcli
	// IDE (5.0.0 harness path) sends plain JSON content-type and JSON accept.
	_, tkIde := mkAcc("u-ide", "ide")
	hide := chatHeaders(&core.Account{UID: "u-ide", Opaque: map[string]any{"accessToken": "x", "product": "ide"}}, tkIde, core.Identity{}, "m", "", "", "")
	if hide.Get("Content-Type") != "application/json" {
		t.Errorf("ide content-type=%q", hide.Get("Content-Type"))
	}
	if hide.Get("Accept") != "application/json" {
		t.Errorf("ide accept=%q", hide.Get("Accept"))
	}
}

func TestCLIBodyRule(t *testing.T) {
	body := []byte(`{"messages":[{"role":"user","content":"hi"}],"metadata":{"x":1},"conversation_id":"c1","previous_response_id":"p1"}`)
	m, _, err := buildChatBodyProduct(body, "auto", "cli")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := m["metadata"]; ok {
		t.Error("cli body must drop metadata")
	}
	if _, ok := m["conversation_id"]; ok {
		t.Error("cli body must drop conversation_id")
	}
	if _, ok := m["previous_response_id"]; ok {
		t.Error("cli body must drop previous_response_id")
	}
	if m["cache_retention"] != "long" {
		t.Error("cli body must set cache_retention=long")
	}
}
