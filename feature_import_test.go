package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/feature/oauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// Use real files and parser/receipt paths, substituting only CPA's RPC boundary.
type importHost struct {
	dir, uid   string
	files      []hostauth.HostAuthEntry
	writes     []string
	get        hostauth.HostAuthGetResp
	loseReply  bool
	beforeSave func()
	listErr    error
	lists      int
}

func newImportHost(t *testing.T) *importHost {
	t.Helper()
	hostauth.ResetAuthDir()
	h := &importHost{dir: t.TempDir()}
	h.uid = shared.StableUUID("import", h.dir)
	shared.InjectHost(func(method string, body []byte) ([]byte, error) {
		if method == "host.auth.save" && h.beforeSave != nil {
			h.beforeSave()
		}
		var req hostauth.HostAuthGetResp
		switch method {
		case "host.auth.list":
			h.lists++
			if h.listErr != nil {
				return nil, h.listErr
			}
			return shared.OK(map[string]any{"files": h.files})
		case "host.auth.get":
			if json.Unmarshal(body, &req) != nil || req.AuthIndex == "" || req.AuthIndex != h.get.AuthIndex {
				t.Errorf("unexpected target read")
			}
			return shared.OK(h.get)
		case "host.auth.save":
			if err := json.Unmarshal(body, &req); err != nil {
				return nil, err
			}
			if filepath.Base(req.Name) != req.Name {
				t.Error("invalid target")
				return nil, errors.New("invalid name")
			}
			h.writes = append(h.writes, req.Name)
			path := filepath.Join(h.dir, req.Name)
			if err := os.WriteFile(path, req.JSON, 0600); err != nil {
				return nil, err
			}
			if h.loseReply {
				return nil, errors.New("private-reply-lost")
			}
			return shared.OK(hostauth.SaveReceipt{Name: req.Name, Path: path})
		default:
			t.Errorf("unexpected RPC %s", method)
			return nil, errors.New("unexpected RPC")
		}
	})
	t.Cleanup(func() { shared.InjectHost(nil); hostauth.ResetAuthDir() })
	return h
}

func (h *importHost) seed(t *testing.T, name string, raw []byte) string {
	t.Helper()
	path := filepath.Join(h.dir, name)
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	h.files = append(h.files, hostauth.HostAuthEntry{Name: name, Path: path, AuthIndex: "fixture-" + name})
	return path
}

func checkImportCounts(t *testing.T, resp internal.ManagementResponse, imported, failed, skipped int) {
	t.Helper()
	var result map[string]any
	if json.Unmarshal(resp.Body, &result) != nil || bytes.Contains(resp.Body, []byte("private-")) || bytes.Contains(resp.Body, []byte(`"path"`)) {
		t.Fatal("invalid or sensitive response")
	}
	if (resp.StatusCode == 200) != (imported > 0) || result["ok"] != (imported > 0) {
		t.Fatalf("incorrect import status %d: %s", resp.StatusCode, resp.Body)
	}
	for k, n := range map[string]int{"imported": imported, "failed": failed, "skipped": skipped, "total": imported + failed + skipped} {
		if result[k] != float64(n) {
			t.Errorf("want %s=%d, got %v", k, n, result[k])
		}
	}
	if receipts, _ := result["receipts"].([]any); len(receipts) != imported {
		t.Errorf("got %d receipts", len(receipts))
	}
}

func TestImportPreflightCollisionsAndBlankUID(t *testing.T) {
	h := newImportHost(t)
	prefix := strings.Repeat("x", 64)
	items := []any{map[string]any{}, map[string]any{"provider": "workbuddy", "auth": map[string]string{"accessToken": "private-token"}, "account": map[string]string{"uid": " "}}}
	for _, uid := range []string{h.uid + "/a", h.uid + ":a", prefix + "1", prefix + "2", h.uid + "AA", h.uid + "aa", h.uid, h.uid} {
		items = append(items, map[string]string{"uid": uid, "realm": "intl", "accessToken": "private-token"})
	}
	resp := handleImport(shared.MustJSON(map[string]any{"accounts": items}))
	if len(h.writes) != 1 || h.writes[0] != "workbuddy-"+h.uid+".json" {
		t.Fatalf("ambiguous batch wrote %v", h.writes)
	}
	checkImportCounts(t, resp, 1, 8, 1)
}

func TestImportRejectsIncompleteWorkBuddyWithoutReplacingAccount(t *testing.T) {
	for _, provider := range []string{"workbuddy", "workbuddy-cn"} {
		t.Run(provider, func(t *testing.T) {
			h := newImportHost(t)
			old := shared.MustJSON(map[string]any{"provider": provider, "auth": map[string]string{"accessToken": "private-old", "refreshToken": "private-valid"}, "account": map[string]string{"uid": h.uid}, "note": "keep"})
			path := h.seed(t, provider+"-"+h.uid+".json", old)
			flat := map[string]string{"provider": provider, "uid": h.uid, "refreshToken": "private-flat"}
			standard := map[string]any{"provider": provider, "auth": map[string]string{"accessToken": "  ", "refreshToken": "private-nested"}, "account": map[string]string{"uid": h.uid}}
			resp := handleImport(shared.MustJSON([]any{flat, standard}))
			checkImportCounts(t, resp, 0, 2, 0)
			var result importResult
			if json.Unmarshal(resp.Body, &result) != nil || len(result.Issues) != 2 || !strings.Contains(result.Error, "accessToken") || h.lists != 0 || len(h.writes) != 0 {
				t.Fatal("incomplete imports must fail before any host access and identify each bad row")
			}
			got, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(got, old) {
				t.Fatal("existing account changed")
			}
			if _, err := core.Dispatch(core.Provider(provider)).ParseCredential(normalizeHubAccount(shared.MustJSON(flat))); err != nil {
				t.Fatal("import validation changed legacy parsing")
			}
		})
	}
}

func TestImportConflictingRegionsDoNotBlockValidRows(t *testing.T) {
	h := newImportHost(t)
	items := []map[string]string{
		{"uid": h.uid, "accessToken": "private-one", "provider": "workbuddy-cn", "realm": "intl"},
		{"uid": h.uid, "accessToken": "private-two", "realm": "cn", "domain": "www.workbuddy.ai"},
		{"uid": h.uid, "accessToken": "private-three", "provider": "workbuddy-ai", "domain": "copilot.tencent.com"},
		{"uid": h.uid, "accessToken": "private-good", "provider": "workbuddy-cn", "domain": "copilot.tencent.com"},
	}
	resp := handleImport(shared.MustJSON(items))
	checkImportCounts(t, resp, 1, 3, 0)
	var result importResult
	if json.Unmarshal(resp.Body, &result) != nil || len(result.Issues) != 3 || len(h.writes) != 1 || h.writes[0] != "workbuddy-cn-"+h.uid+".json" {
		t.Fatalf("unexpected validation or writes: %s %v", resp.Body, h.writes)
	}
	got, err := os.ReadFile(filepath.Join(h.dir, h.writes[0]))
	if err != nil || !bytes.Contains(got, []byte("private-good")) {
		t.Fatal("wrong row committed")
	}
}

func TestImportRejectsWrongOrUnreadableOwner(t *testing.T) {
	for _, tc := range []struct{ kind, doc string }{
		{"other uid", `{"provider":"workbuddy","auth":{"accessToken":"private-old"},"account":{"uid":"other"}}`},
		{"other provider", `{"provider":"workbuddy-cn","auth":{"accessToken":"private-old"},"account":{"uid":"same"}}`},
		{"unknown provider", `{"provider":"unrelated","auth":{"accessToken":"private-old"},"account":{"uid":"same"}}`},
		{"corrupt", `{`}, {"empty", ``},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			h := newImportHost(t)
			name := "workbuddy-" + h.uid + ".json"
			path := h.seed(t, name, []byte(tc.doc))
			resp := handleImport(shared.MustJSON(map[string]any{"name": name, "json": map[string]string{"uid": "same", "accessToken": "private-new"}}))
			got, err := os.ReadFile(path)
			if err != nil || string(got) != tc.doc || len(h.writes) != 0 {
				t.Fatal("existing file overwritten")
			}
			checkImportCounts(t, resp, 0, 1, 0)
		})
	}
}

func TestImportPreservesManagedFieldsAndFreshCredentials(t *testing.T) {
	for _, prov := range []string{"workbuddy", "codearts"} {
		t.Run(prov, func(t *testing.T) {
			h := newImportHost(t)
			name := prov + "-" + h.uid + ".json"
			old := map[string]any{"provider": prov, "account": map[string]string{"uid": h.uid, "nickname": "old"}, "auth": map[string]string{"accessToken": "private-old", "cloud_dragon_token": "private-old", "refresh_token": "private-old", "product": "keep"}, "disabled": true, "note": "keep", "proxy_url": "private-proxy", "priority": 10, "weight": 7, "sched_auto_priority": 2, "settings": map[string]int{"limit": 8}}
			path := h.seed(t, name, shared.MustJSON(old))
			var fresh any = map[string]string{"uid": h.uid, "nickname": "new", "accessToken": "private-new", "refreshToken": "private-new"}
			if prov == "codearts" {
				fresh = map[string]string{"provider": prov, "user_id": h.uid, "user_name": "new", "cloud_dragon_token": "private-new", "refresh_token": "private-new", "access_key_id": "private-key", "expiration": "2027-01-01T00:00:00Z"}
			}
			resp := handleImport(shared.MustJSON(fresh))
			raw, err := os.ReadFile(path)
			var got map[string]any
			if err != nil || json.Unmarshal(raw, &got) != nil || len(h.writes) != 1 {
				t.Fatal("missing saved file")
			}
			for _, k := range []string{"disabled", "note", "proxy_url", "priority", "weight", "sched_auto_priority", "settings"} {
				if !bytes.Equal(shared.MustJSON(got[k]), shared.MustJSON(old[k])) {
					t.Errorf("lost managed %s", k)
				}
			}
			acc, err := core.Dispatch(core.Provider(prov)).ParseCredential(raw)
			if err != nil || acc.UID != h.uid || acc.Nickname != "new" {
				t.Fatal("stale parsed identity")
			}
			auth, _ := got["auth"].(map[string]any)
			if auth["product"] != "keep" || bytes.Contains(raw, []byte("private-old")) {
				t.Fatal("lost metadata or revived stale credentials")
			}
			if prov == "codearts" && (got["cloud_dragon_token"] != "private-new" || got["refresh_token"] != "private-new") {
				t.Fatal("lost fresh flat STS")
			}
			if prov == "workbuddy" && (auth["accessToken"] != "private-new" || auth["refreshToken"] != "private-new") {
				t.Fatal("lost fresh WorkBuddy credentials")
			}
			checkImportCounts(t, resp, 1, 0, 0)
		})
	}
}

func TestImportFlatCodeArtsReplacesFlatIdentity(t *testing.T) {
	h := newImportHost(t)
	name := "codearts-" + h.uid + ".json"
	old := map[string]string{"provider": "codearts", "user_id": h.uid, "user_name": "old", "domain_id": "old-domain", "refresh_token": "private-old", "note": "keep"}
	path := h.seed(t, name, shared.MustJSON(old))
	fresh := map[string]string{"provider": "codearts", "user_id": h.uid, "user_name": "new", "domain_id": "new-domain", "refresh_token": "private-new"}
	checkImportCounts(t, handleImport(shared.MustJSON(fresh)), 1, 0, 0)
	raw, err := os.ReadFile(path)
	var got map[string]string
	if err != nil || json.Unmarshal(raw, &got) != nil || got["note"] != "keep" || got["user_name"] != "new" || got["domain_id"] != "new-domain" || got["refresh_token"] != "private-new" {
		t.Fatal("lost flat identity, credential or managed note")
	}
}

func TestImportColdHostAndIndexRead(t *testing.T) {
	h := newImportHost(t)
	name := "workbuddy-" + h.uid + ".json"
	body := shared.MustJSON([]map[string]string{{"uid": h.uid, "accessToken": "private-new"}, {"uid": h.uid + "-second", "accessToken": "private-new"}})
	h.listErr = errors.New("private-failure")
	checkImportCounts(t, handleImport(body), 0, 2, 0)
	if h.lists != 1 || len(h.writes) != 0 {
		t.Fatal("failed host lookup treated as empty or retried")
	}
	h.listErr = nil
	h.files = []hostauth.HostAuthEntry{{Name: name, AuthIndex: "fixture-index"}}
	h.get = hostauth.HostAuthGetResp{Name: name, AuthIndex: "fixture-index", JSON: shared.MustJSON(map[string]any{"provider": "workbuddy", "auth": map[string]string{"accessToken": "private-old"}, "account": map[string]string{"uid": h.uid}, "note": "keep"})}
	checkImportCounts(t, handleImport(body), 2, 0, 0)
	if h.lists != 2 || len(h.writes) != 2 {
		t.Fatal("expected one metadata lookup and two saves")
	}
	raw, err := os.ReadFile(filepath.Join(h.dir, name))
	if err != nil || !bytes.Contains(raw, []byte(`"note":"keep"`)) || bytes.Contains(raw, []byte("private-old")) {
		t.Fatal("target-only index read lost managed note or kept old credential")
	}
}

func TestImportKnownIndexNameMismatch(t *testing.T) {
	h := newImportHost(t)
	name := "workbuddy-" + h.uid + ".json"
	h.files = []hostauth.HostAuthEntry{{Name: name, AuthIndex: "fixture-index"}}
	h.get = hostauth.HostAuthGetResp{Name: "different.json", AuthIndex: "fixture-index", JSON: shared.MustJSON(map[string]any{"provider": "workbuddy", "auth": map[string]string{"accessToken": "private-old"}, "account": map[string]string{"uid": h.uid}})}
	resp := handleImport(shared.MustJSON(map[string]string{"uid": h.uid, "accessToken": "private-new"}))
	if len(h.writes) != 0 {
		t.Fatal("unverified target overwritten")
	}
	checkImportCounts(t, resp, 0, 1, 0)
}

type importLogin struct {
	core.Core
	core.OAuthCore
	acc *core.Account
}

func (p importLogin) PollOAuth(string, map[string]any) (*core.OAuthResult, error) {
	return &core.OAuthResult{Status: "success", Account: p.acc}, nil
}

func TestImportAndOAuthShareTargetLock(t *testing.T) {
	h := newImportHost(t)
	h.seed(t, "unrelated.json", []byte(`{}`))
	if _, err := hostauth.ManagedAuthFiles(); err != nil {
		t.Fatal(err)
	}
	prov := core.ProviderWBIntl
	real := core.Dispatch(prov)
	uid := h.uid + "/a"
	acc, err := real.ParseCredential(normalizeHubAccount(shared.MustJSON(map[string]string{"uid": uid, "accessToken": "private-login"})))
	if err != nil {
		t.Fatal(err)
	}
	core.Register(prov, importLogin{Core: real, acc: acc})
	t.Cleanup(func() { core.Register(prov, real) })
	entered, release := make(chan struct{}, 2), make(chan struct{})
	h.beforeSave = func() { entered <- struct{}{}; <-release }
	login, imp := make(chan internal.ManagementResponse, 1), make(chan internal.ManagementResponse, 1)
	go func() {
		login <- oauth.HandleOAuthPoll(shared.MustJSON(map[string]string{"provider": string(prov), "state": h.uid}))
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("OAuth did not reach save")
	}
	go func() {
		imp <- handleImport(shared.MustJSON(map[string]string{"uid": h.uid + ":A", "accessToken": "private-import"}))
	}()
	select {
	case <-entered:
		t.Error("case-colliding save overlapped OAuth")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	loginResp, importResp := <-login, <-imp
	if !bytes.Contains(loginResp.Body, []byte(`"saved":true`)) || len(h.writes) != 1 {
		t.Fatal("OAuth did not retain exclusive ownership")
	}
	raw, err := os.ReadFile(filepath.Join(h.dir, h.writes[0]))
	if err != nil || !bytes.Contains(raw, []byte("private-login")) {
		t.Fatal("OAuth file replaced")
	}
	checkImportCounts(t, importResp, 0, 1, 0)
}

func TestImportLostAcknowledgement(t *testing.T) {
	h := newImportHost(t)
	h.seed(t, "unrelated.json", []byte(`{}`))
	h.loseReply = true
	body := shared.MustJSON(map[string]string{"uid": h.uid, "accessToken": "private-new"})
	checkImportCounts(t, handleImport(body), 1, 0, 0)
	checkImportCounts(t, handleImport(body), 0, 1, 0)
	if len(h.writes) != 2 {
		t.Fatal("unexpected retry")
	}
}
