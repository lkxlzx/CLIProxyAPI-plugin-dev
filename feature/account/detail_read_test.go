package account

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	_ "github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/codearts"
	_ "github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_cn"
	_ "github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_intl"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

func TestAccountProductEndpoints(t *testing.T) {
	for _, tc := range []struct {
		provider      core.Provider
		product, want string
	}{
		{core.ProviderWBCN, "codebuddy-ide", "https://copilot.tencent.com/v2/chat/completions"},
		{core.ProviderWBCN, "workbuddy", "https://www.workbuddy.cn/v2/chat/completions"},
		{core.ProviderWBIntl, "ide", "https://www.workbuddy.ai/v2/chat/completions"},
		{core.ProviderCodeArts, "", "https://snap-access.cn-north-4.myhuaweicloud.com/api/v2/chat/completions"},
	} {
		acc := &core.Account{Provider: tc.provider, Opaque: map[string]any{"product": tc.product}}
		if got := internal.ChatEndpointFor(acc); got != tc.want {
			t.Errorf("%s/%s: got %q want %q", tc.provider, tc.product, got, tc.want)
		}
	}
}

func TestDetailReadsCredentialAndMetadataOnce(t *testing.T) {
	entry := hostauth.HostAuthEntry{AuthIndex: "one", Name: "workbuddy-cn-test.json", Provider: "workbuddy-cn", Note: "host", Unavailable: true, Success: 9}
	var reads, lists int
	shared.InjectHost(func(method string, req []byte) ([]byte, error) {
		switch method {
		case "host.auth.list":
			lists++
			return shared.OK(map[string]any{"files": []hostauth.HostAuthEntry{entry}})
		case "host.auth.get":
			reads++
			return shared.OK(hostauth.HostAuthGetResp{AuthIndex: entry.AuthIndex, Name: entry.Name, JSON: json.RawMessage(`{"provider":"workbuddy-cn","auth":{"accessToken":"fixture","product":"ide"},"account":{"uid":"uid"},"proxy_url":"http://example.invalid"}`)})
		}
		return nil, fmt.Errorf("unexpected %s", method)
	})
	defer shared.InjectHost(nil)
	e, a, err := loadAccountDetail(entry.AuthIndex)
	if err != nil || reads != 1 || lists != 1 || e.Note != "host" || e.Success != 9 || !e.Unavailable || a.ProxyURL != "http://example.invalid" || a.UID != "uid" {
		t.Fatalf("reads=%d lists=%d err=%v entry=%+v", reads, lists, err, e)
	}
}
