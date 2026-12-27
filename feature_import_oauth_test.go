package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// All OAuth calls go to this in-memory transport, including the account lookup.
type loginFixture struct{ state, enterprise string }

func (f *loginFixture) RoundTrip(req *http.Request) (*http.Response, error) {
	var data map[string]string
	switch req.URL.Path {
	case "/v2/plugin/auth/state":
		data = map[string]string{"state": f.state, "authUrl": "https://example.invalid/"}
	case "/v2/plugin/auth/token":
		data = map[string]string{"accessToken": "fixture"}
	case "/v2/plugin/login/account":
		data = map[string]string{"uid": "fixture-user", "nickname": "fixture"}
		if f.enterprise != "" {
			data["enterpriseId"] = f.enterprise
		}
	default:
		return nil, fmt.Errorf("unexpected fixture path %q", req.URL.Path)
	}
	body := shared.MustJSON(map[string]any{"code": 0, "data": data})
	return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(body)), Header: make(http.Header)}, nil
}

func TestWorkBuddyOAuthUsesCurrentEnterprise(t *testing.T) {
	previous := http.DefaultTransport
	fixture := &loginFixture{}
	http.DefaultTransport = fixture
	t.Cleanup(func() { http.DefaultTransport = previous })
	for _, prov := range []core.Provider{core.ProviderWBCN, core.ProviderWBIntl} {
		provider := core.Dispatch(prov)
		login := provider.(core.OAuthCore)
		var saved []byte
		for i, enterprise := range []string{"first", "second", ""} {
			fixture.state, fixture.enterprise = shared.RandomHex(16), enterprise
			start, err := login.StartOAuth(nil)
			if err != nil {
				t.Fatal(err)
			}
			result, err := login.PollOAuth(start.State, nil)
			if err != nil || result == nil || result.Account == nil || result.Status != "success" {
				t.Fatalf("%s login %d failed: %v", prov, i, err)
			}
			saved = internal.MergePreservingManagedFields(saved, result.Account.Raw)
			acc, err := provider.ParseCredential(saved)
			if err != nil || acc.UID != "fixture-user" || acc.Opaque["enterpriseId"] != enterprise {
				t.Fatalf("%s login %d did not retain the current enterprise", prov, i)
			}
			if prov == core.ProviderWBCN && enterprise != "" {
				snap, err := provider.(core.MultiCreditsFetcher).FetchCredits(acc, func(spec *engine.RequestSpec) ([]byte, error) {
					if got := spec.Headers.Get("X-Enterprise-Id"); got != enterprise {
						t.Fatalf("queried enterprise %q, want %q", got, enterprise)
					}
					return []byte(`{"code":0,"data":{"limit_num":10,"used_num":2}}`), nil
				})
				if err != nil || snap == nil || snap.Remain != 8 {
					t.Fatalf("enterprise credits %+v, err %v", snap, err)
				}
			}
		}
	}
}
