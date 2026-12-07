package internal

import (
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
)

// The reported bug: an OAuth CN credential was classified as intl. Root cause
// was the provider detection trusting the shared product-family name
// ("workbuddy") over the precise region field. These lock the fix down.
func TestProviderForParseRegion(t *testing.T) {
	cases := []struct {
		name     string
		explicit string
		storage  string
		want     core.Provider
	}{
		// Explicit generic family name MUST NOT override a CN credential body.
		{"explicit-workbuddy+cn-body", "workbuddy", `{"type":"workbuddy","provider":"workbuddy-cn"}`, core.ProviderWBCN},
		{"explicit-workbuddy+intl-body", "workbuddy", `{"type":"workbuddy","provider":"workbuddy"}`, core.ProviderWBIntl},
		{"explicit-cn", "workbuddy-cn", `{}`, core.ProviderWBCN},
		{"explicit-codearts", "codearts", `{}`, core.ProviderCodeArts},
		// Empty explicit → body decides.
		{"empty+cn-body", "", `{"type":"workbuddy","provider":"workbuddy-cn"}`, core.ProviderWBCN},
		{"empty+intl-body", "", `{"type":"workbuddy","provider":"workbuddy"}`, core.ProviderWBIntl},
	}
	for _, c := range cases {
		if got := ProviderForParse(c.explicit, []byte(c.storage)); got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
}

func TestProviderKeyFromStorageRegions(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		// OAuth CN credential as WRITTEN by wb_cn/oauth.go (type is product
		// family, provider is the real region) — this was the bug.
		{"oauth-cn-new", `{"type":"workbuddy","provider":"workbuddy-cn","auth":{}}`, "workbuddy-cn"},
		// AS-STORED by host on disk.
		{"host-cn", `{"type":"workbuddy-cn","provider":"workbuddy-cn","oauth_provider":"workbuddy"}`, "workbuddy-cn"},
		{"host-intl", `{"type":"workbuddy","provider":"workbuddy","oauth_provider":"workbuddy"}`, "workbuddy"},
		{"codearts", `{"type":"","provider":"codearts","auth":{}}`, "codearts"},
	}
	for _, c := range cases {
		if got := ProviderKeyFromStorage([]byte(c.raw)); got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
}
