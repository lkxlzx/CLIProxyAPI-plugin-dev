package oauth

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	_ "github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_intl"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// Only the provider's network exchange and CPA callback are replaced. Use the
// real credential parser, management handler, save receipt and panel publisher.
type loginProvider struct {
	core.Core
	core.OAuthCore
	account *core.Account
	polls   atomic.Int32
}

func (p *loginProvider) PollOAuth(state string, metadata map[string]any) (*core.OAuthResult, error) {
	p.polls.Add(1)
	return &core.OAuthResult{Status: "success", Message: "private-provider-message", Account: p.account}, nil
}

func stubLogin(t *testing.T, prov core.Provider, uid string) *loginProvider {
	t.Helper()
	real := core.Dispatch(prov)
	raw := shared.MustJSON(map[string]any{
		"provider": prov, "type": prov,
		"auth":    map[string]any{"accessToken": "private-access", "refreshToken": "private-refresh", "deviceToken": "private-device", "cloud_dragon_token": "private-sts", "refresh_token": "private-refresh", "code_verifier": "private-code"},
		"account": map[string]any{"uid": uid, "nickname": "new nickname"},
	})
	acc, err := real.ParseCredential(raw)
	if err != nil {
		t.Fatal(err)
	}
	p := &loginProvider{Core: real, account: acc}
	core.Register(prov, p)
	t.Cleanup(func() { core.Register(prov, real) })
	return p
}

func mockSave(t *testing.T, callback func(string, []byte) ([]byte, error)) {
	t.Helper()
	hostauth.ResetAuthDir()
	shared.InjectHost(func(method string, body []byte) ([]byte, error) {
		if method != "host.auth.save" {
			t.Errorf("unexpected RPC %s; login must not enumerate or read unrelated accounts", method)
			return nil, errors.New("unexpected RPC")
		}
		var req struct {
			Name string
			JSON json.RawMessage
		}
		if err := json.Unmarshal(body, &req); err != nil {
			t.Error(err)
			return nil, err
		}
		return callback(req.Name, req.JSON)
	})
	t.Cleanup(func() { shared.InjectHost(nil); hostauth.ResetAuthDir() })
}

func loginRequest(prov core.Provider, state string) []byte {
	return shared.MustJSON(map[string]any{"provider": prov, "state": state, "metadata": map[string]any{"code": "private-callback"}})
}

func decodeLogin(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var reply map[string]any
	if err := json.Unmarshal(raw, &reply); err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"private-", `"path"`, `"raw"`, `"storagejson"`, `"auth"`, `"accesstoken"`, `"refresh_token"`, `"code_verifier"`} {
		if strings.Contains(strings.ToLower(string(raw)), forbidden) {
			t.Fatalf("management response exposed %q", forbidden)
		}
	}
	return reply
}

func TestManagementLoginSingleSaveAndRelogin(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private-directory")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	uid := shared.StableUUID("test", dir)
	p := stubLogin(t, core.ProviderWBCN, uid)
	name := authNameFor(p.account)
	path := filepath.Join(dir, name)
	var saves atomic.Int32
	mockSave(t, func(n string, doc []byte) ([]byte, error) {
		saves.Add(1)
		if n != name {
			t.Errorf("wrong name %q", n)
		}
		if err := os.WriteFile(path, doc, 0600); err != nil {
			t.Error(err)
			return nil, err
		}
		return shared.OK(map[string]any{"Name": name, "Path": path})
	})
	request := loginRequest(core.ProviderWBCN, "private-state-"+uid)
	const count = 16
	responses := make([][]byte, count)
	var wg sync.WaitGroup
	for i := range responses {
		wg.Go(func() { responses[i] = HandleOAuthPoll(request).Body })
	}
	wg.Wait()
	for _, body := range responses {
		if !bytes.Equal(body, responses[0]) {
			t.Fatal("concurrent polls did not share the same receipt")
		}
	}
	reply := decodeLogin(t, responses[0])
	account, _ := reply["account"].(map[string]any)
	if reply["status"] != "success" || reply["Status"] != "success" || reply["saved"] != true || reply["auth_name"] != name || reply["instance_id"] == nil || reply["revision"] == nil || account["nickname"] != "new nickname" || account["region"] != "cn" {
		t.Fatalf("incomplete reply: %v", reply)
	}
	if saves.Load() != 1 || p.polls.Load() != 1 {
		t.Fatalf("saves=%d, polls=%d", saves.Load(), p.polls.Load())
	}
	old := shared.MustJSON(map[string]any{
		"provider": "workbuddy-cn", "type": "workbuddy", "account": map[string]any{"uid": uid, "nickname": "old nickname"},
		"auth": map[string]any{"accessToken": "old", "refreshToken": "old", "deviceToken": "old", "product": "vscode"},
		"note": "keep", "disabled": true, "proxy_url": "http://private-proxy", "priority": 10, "weight": 7, "sched_auto_priority": 20,
	})
	if err := os.WriteFile(path, old, 0600); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(HandleOAuthPoll(request).Body, responses[0]) || saves.Load() != 1 || p.polls.Load() != 1 {
		t.Fatal("lost reply retried the original login")
	}
	relogin := decodeLogin(t, HandleOAuthPoll(loginRequest(core.ProviderWBCN, "again-"+uid)).Body)
	if relogin["saved"] != true || saves.Load() != 2 {
		t.Fatalf("re-login failed: %v", relogin)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	auth := doc["auth"].(map[string]any)
	if auth["accessToken"] != "private-access" || auth["refreshToken"] != "private-refresh" || auth["deviceToken"] != "private-device" || auth["product"] != "vscode" || doc["account"].(map[string]any)["nickname"] != "new nickname" {
		t.Fatal("stale token, nickname or lost product")
	}
	if doc["note"] != "keep" || doc["disabled"] != true || doc["proxy_url"] != "http://private-proxy" || doc["priority"] != float64(10) || doc["weight"] != float64(7) || doc["sched_auto_priority"] != float64(20) {
		t.Fatal("managed fields lost during re-login")
	}
}

func TestManagementLoginProviderScopeAndLegacyReceipt(t *testing.T) {
	uid := shared.StableUUID("test", t.TempDir())
	count := 0
	mockSave(t, func(name string, raw []byte) ([]byte, error) { count++; return shared.OK(true) })
	for _, prov := range []core.Provider{core.ProviderWBCN, core.ProviderWBIntl, core.ProviderCodeArts} {
		stubLogin(t, prov, uid)
		req := loginRequest(prov, uid)
		for range 2 {
			reply := decodeLogin(t, HandleOAuthPoll(req).Body)
			account, _ := reply["account"].(map[string]any)
			if reply["saved"] != true || reply["provider"] != string(prov) || account["credential_state"] != "pending_verify" || account["provider"] != string(prov) {
				t.Fatalf("unexpected provider reply %v", reply)
			}
		}
	}
	if count != 3 {
		t.Fatalf("same state across providers wrote %d times", count)
	}
}

func TestManagementLoginSaveFailure(t *testing.T) {
	for _, mode := range []string{"rejected", "lost", "written-before-loss"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			uid := shared.StableUUID("test", dir)
			p := stubLogin(t, core.ProviderWBCN, uid)
			name := authNameFor(p.account)
			calls := 0
			mockSave(t, func(n string, raw []byte) ([]byte, error) {
				path := filepath.Join(dir, n)
				if n == "seed.json" {
					return shared.OK(hostauth.SaveReceipt{Name: n, Path: path})
				}
				calls++
				if mode == "rejected" {
					return shared.Err("storage", "private-failure", 500), nil
				}
				if mode == "written-before-loss" {
					if err := os.WriteFile(path, raw, 0600); err != nil {
						t.Fatal(err)
					}
				}
				return nil, errors.New("private-transport")
			})
			if err := hostauth.SaveAuth("seed", []byte(`{}`)); err != nil {
				t.Fatal(err)
			}
			req := loginRequest(core.ProviderWBCN, uid)
			reply := decodeLogin(t, HandleOAuthPoll(req).Body)
			_, known := internal.KnownAccountEntry(name)
			confirmed := mode == "written-before-loss"
			if reply["saved"] != confirmed || (reply["account"] != nil) != confirmed || known != confirmed {
				t.Fatalf("wrong confirmation: %v, known=%v", reply, known)
			}
			if mode != "rejected" {
				decodeLogin(t, HandleOAuthPoll(req).Body)
			}
			if calls != 1 {
				t.Fatal("ambiguous result triggered a second write")
			}
		})
	}
}
