package account

import (
	"encoding/json"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
)

// buildAccountView must emit token_expires_at for every provider shape and
// survive a credential whose auth_meta carries only an ISO expiration or only
// an Opaque/JWT expiry (the intermittently-missing column symptom).
func TestBuildAccountViewTokenExpiry(t *testing.T) {
	cases := []struct {
		name string
		acc  *core.Account
		want int64
	}{
		{
			name: "intl auth_meta expiresAt",
			acc: &core.Account{
				Provider: core.ProviderWBIntl,
				Fields: map[string]any{
					"auth_meta": map[string]any{"expiresAt": float64(1825395116)},
				},
			},
			want: 1825395116,
		},
		{
			name: "codearts refresh_expires_at",
			acc: &core.Account{
				Provider: core.ProviderCodeArts,
				Fields: map[string]any{
					"refresh_expires_at": float64(1830000000),
					"auth_meta":          map[string]any{"expiration": "2027-01-01T00:00:00Z"},
				},
			},
			want: 1830000000,
		},
		{
			name: "intl opaque expiresAt fallback",
			acc: &core.Account{
				Provider: core.ProviderWBIntl,
				Fields:   map[string]any{},
				Opaque:   map[string]any{"expiresAt": float64(1840000000)},
			},
			want: 1840000000,
		},
		{
			name: "cn top-level expiresAt",
			acc: &core.Account{
				Provider: core.ProviderWBCN,
				Fields:   map[string]any{"expiresAt": float64(1850000000)},
			},
			want: 1850000000,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := hostEntry("idx-" + tc.name)
			v := buildAccountView(e, tc.acc, tc.acc.Provider, "intl", false)
			got, ok := v["token_expires_at"].(int64)
			if !ok || got != tc.want {
				t.Fatalf("token_expires_at=%v (%T), want %d", v["token_expires_at"], v["token_expires_at"], tc.want)
			}
		})
	}
}

// The API JSON must serialize token_expires_at as a positive number even when
// the only source is the opaque/JWT fallback, and must not fail on absent data.
func TestExpirySerializedInView(t *testing.T) {
	acc := &core.Account{
		Provider: core.ProviderWBIntl,
		Fields:   map[string]any{"auth_meta": map[string]any{}},
		Opaque:   map[string]any{"expiresAt": float64(1860000000)},
	}
	v := buildAccountView(hostEntry("idx-json"), acc, core.ProviderWBIntl, "intl", false)
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(b, &decoded); err != nil {
		t.Fatal(err)
	}
	if got := decoded["token_expires_at"]; got != float64(1860000000) {
		t.Fatalf("serialized token_expires_at=%v want %v", got, float64(1860000000))
	}
}

func hostEntry(idx string) hostauth.HostAuthEntry {
	return hostauth.HostAuthEntry{AuthIndex: idx, Name: "acct-" + idx}
}
