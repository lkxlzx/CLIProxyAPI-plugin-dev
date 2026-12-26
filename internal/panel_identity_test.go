package internal

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

func isolatedPanel(t *testing.T, host func(string, []byte) ([]byte, error)) *accountIndex {
	t.Helper()
	x := newAccountIndex()
	prev := panelRuntime.index.Swap(x)
	hostauth.ResetAuthDir()
	shared.InjectHost(host)
	t.Cleanup(func() {
		shared.InjectHost(nil)
		hostauth.ResetAuthDir()
		panelRuntime.index.Store(prev)
	})
	return x
}

func panelDocument(uid, token string) []byte {
	return []byte(fmt.Sprintf(`{"provider":"workbuddy-cn","auth":{"accessToken":%q},"account":{"uid":%q,"nickname":"same"}}`, token, uid))
}

func TestPanelIdentityReplacementAndLateLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "group.json")
	entry := hostauth.HostAuthEntry{Name: filepath.Base(path), Path: path, AuthIndex: "same-index"}
	x := isolatedPanel(t, func(method string, _ []byte) ([]byte, error) {
		if method != "host.auth.list" {
			return nil, fmt.Errorf("unexpected %s", method)
		}
		return shared.OK(map[string]any{"files": []hostauth.HostAuthEntry{entry}})
	})
	write := func(uid, token string) []byte {
		t.Helper()
		raw := panelDocument(uid, token)
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		return raw
	}
	write("a123z", "token-a")
	if err := x.refresh(true); err != nil {
		t.Fatal(err)
	}
	before := x.snapshot()
	old := before.Rows[0]
	x.fileChanged(path, write("a123z", "token-b"))
	if x.snapshot().Revision != before.Revision {
		t.Fatal("token rotation changed identity")
	}
	x.fileChanged(path, write("a456z", "token-c"))
	after := x.snapshot()
	if after.Rows[0].Base.Masked != old.Base.Masked || after.Revision != before.Revision+1 {
		t.Errorf("same-mask replacement not published: %+v -> %+v", before, after)
	}
	if acc, err := old.Load(); err == nil || acc != nil {
		t.Error("late snapshot loaded a replacement under the original identity")
	}
	if acc, err := after.Rows[0].Load(); err != nil || acc == nil || acc.UID != "a456z" {
		t.Fatal("replacement failed to load", err)
	}
	view := map[string]any{}
	after.Rows[0].ApplyBase(view)
	version, _ := view["identity_version"].(string)
	delta := x.changes(before.InstanceID, before.Revision)
	body, _ := json.Marshal(delta)
	if version == "" || len(delta.Changes) != 1 || !bytes.Contains(body, []byte(`"identity_version":"`+version+`"`)) || bytes.Contains(body, []byte("a456z")) || bytes.Contains(body, []byte("token-c")) {
		t.Fatalf("expected opaque identity on base and delta: %s", body)
	}
	// A missed event can leave a replacement with identical size and mtime.
	cached, err := PanelAccounts(true)
	if err != nil || cached.Rows[0].Base.IdentityVersion != version {
		t.Fatalf("status lost version: %+v %v", cached, err)
	}
	mtime := cached.Rows[0].modified
	write("a789z", "token-d")
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	fresh, err := PanelAccountsFresh()
	if err != nil || fresh.Revision != cached.Revision+1 || fresh.Rows[0].Base.IdentityVersion == version {
		t.Fatalf("forced scan reused stale stat cache: %+v %v", fresh, err)
	}
}

func TestPanelForcedRefreshRetriesSupersededSnapshot(t *testing.T) {
	calls := 0
	var x *accountIndex
	x = isolatedPanel(t, func(method string, _ []byte) ([]byte, error) {
		if method != "host.auth.list" {
			return nil, fmt.Errorf("unexpected %s", method)
		}
		calls++
		if calls == 1 {
			x.publish(hostauth.SaveReceipt{Name: "later.json"}, &core.Account{UID: "new", Provider: core.ProviderWBCN})
		}
		return shared.OK(map[string]any{"files": []any{}})
	})
	s, err := PanelAccountsFresh()
	if err != nil || calls != 2 || s.LastSuccess.IsZero() || len(s.Rows) != 1 || s.Revision != 1 {
		t.Fatalf("manual refresh must commit before reporting success: calls=%d %+v %v", calls, s, err)
	}
}

func TestPanelRefreshFailureIsNotSuccess(t *testing.T) {
	offline := errors.New("mock host offline")
	var failure error
	lists := 0
	x := isolatedPanel(t, func(method string, _ []byte) ([]byte, error) {
		if method != "host.auth.list" {
			return nil, fmt.Errorf("unexpected %s", method)
		}
		lists++
		if failure != nil {
			return nil, failure
		}
		return shared.OK(map[string]any{"files": []any{}})
	})
	failure = offline
	x.publish(hostauth.SaveReceipt{Name: "pending.json"}, &core.Account{UID: "a123z", Provider: core.ProviderWBCN})
	if s, err := PanelAccounts(true); !errors.Is(err, offline) || len(s.Rows) != 1 {
		t.Errorf("cold pending receipt hid failure: rows=%d err=%v", len(s.Rows), err)
	}
	failure = nil
	warm, err := PanelAccounts(true)
	if err != nil || len(warm.Rows) != 1 {
		t.Fatalf("initial refresh: %+v %v", warm, err)
	}
	failure = offline
	if s, err := PanelAccounts(true); !errors.Is(err, offline) || s.Revision != warm.Revision || len(s.Rows) != 1 {
		t.Errorf("warm status hid failure or dropped cache: %+v %v", s, err)
	}
	if s, err := PanelAccounts(false); err != nil || s.Revision != warm.Revision || lists != 3 {
		t.Fatalf("ordinary reads should reuse retained rows: lists=%d err=%v", lists, err)
	}
	if s, err := PanelAccountsFresh(); !errors.Is(err, offline) || !s.Stale || s.LastSuccess.IsZero() || s.LastSuccess != warm.LastSuccess || lists != 4 {
		t.Fatalf("forced failure lost freshness metadata: %+v %v", s, err)
	}
	failure = nil
	if s, err := PanelAccountsFresh(); err != nil || s.Stale || s.LastSuccess.Before(warm.LastSuccess) || lists != 5 {
		t.Fatalf("forced recovery: %+v %v", s, err)
	}
}

func TestPanelMultiIdentityVersions(t *testing.T) {
	const name = "group.json"
	entries := []hostauth.HostAuthEntry{{Name: name, AuthIndex: "a"}, {Name: name, AuthIndex: "b"}}
	uids := map[string]string{"a": "a123z", "b": "a456z"}
	x := isolatedPanel(t, func(method string, req []byte) ([]byte, error) {
		switch method {
		case "host.auth.list":
			return shared.OK(map[string]any{"files": entries})
		case "host.auth.get":
			var query hostauth.HostAuthGetResp
			if err := json.Unmarshal(req, &query); err != nil {
				return nil, err
			}
			query.JSON = panelDocument(uids[query.AuthIndex], "token")
			return shared.OK(query)
		}
		return nil, fmt.Errorf("unexpected %s", method)
	})
	acc := &core.Account{Provider: core.ProviderWBCN, UID: uids["a"]}
	pending := x.publish(hostauth.SaveReceipt{Name: name}, acc)["account"].(AccountBase)
	before, err := PanelAccountsFresh()
	if err != nil || len(before.Rows) != 2 {
		t.Fatalf("initial scan: %+v %v", before, err)
	}
	a, b := before.Rows[0].Base, before.Rows[1].Base
	if a.IdentityVersion != pending.IdentityVersion || a.IdentityVersion == b.IdentityVersion || PanelIdentityVersion("b", acc) != "" {
		t.Fatalf("ambiguous promotion: pending=%+v a=%+v b=%+v", pending, a, b)
	}
	entries[0], entries[1] = entries[1], entries[0]
	uids["b"] = uids["a"]
	after, err := PanelAccountsFresh()
	if err != nil || len(after.Rows) != 2 || after.Revision != before.Revision+1 {
		t.Fatalf("multi replacement: %+v %v", after, err)
	}
	first, second := PanelIdentityVersion("a", acc), PanelIdentityVersion("b", acc)
	if first != a.IdentityVersion || second == "" || second == b.IdentityVersion || second == first {
		t.Fatal("qualified identities must remain independent even with the same provider and UID")
	}
}

func TestPanelIdentityReceiptAndDetail(t *testing.T) {
	name := "pending.json"
	entry := hostauth.HostAuthEntry{Name: name, AuthIndex: "official"}
	a := &core.Account{UID: "a123z", Provider: core.ProviderWBCN}
	b := &core.Account{UID: "a456z", Provider: core.ProviderWBCN}
	current := a
	x := isolatedPanel(t, func(method string, req []byte) ([]byte, error) {
		switch method {
		case "host.auth.list":
			return shared.OK(map[string]any{"files": []hostauth.HostAuthEntry{entry}})
		case "host.auth.get":
			return shared.OK(hostauth.HostAuthGetResp{JSON: panelDocument(current.UID, "token")})
		}
		return nil, fmt.Errorf("unexpected %s", method)
	})
	receipt := x.publish(hostauth.SaveReceipt{Name: name}, a)
	version := receipt["account"].(AccountBase).IdentityVersion
	if version == "" || PanelIdentityVersion(entry.AuthIndex, a) != "" {
		t.Fatal("missing pending identity or unverified detail")
	}
	ready, err := PanelAccountsFresh()
	if err != nil || len(ready.Rows) != 1 || ready.Rows[0].Base.IdentityVersion != version || PanelIdentityVersion(entry.AuthIndex, a) != version {
		t.Fatalf("promotion changed identity: %+v %v", ready, err)
	}
	current = b
	if acc, err := ready.Rows[0].Load(); err == nil || acc != nil {
		t.Fatal("late managed load accepted replacement")
	}
	changed, err := PanelAccountsFresh()
	if err != nil || len(changed.Rows) != 1 || changed.Rows[0].Base.IdentityVersion == version || PanelIdentityVersion(entry.AuthIndex, a) != "" || PanelIdentityVersion(entry.AuthIndex, b) != changed.Rows[0].Base.IdentityVersion {
		t.Fatalf("managed replacement not verified: %+v %v", changed, err)
	}
	current = a
	if _, err := PanelAccountsFresh(); err != nil || PanelIdentityVersion(entry.AuthIndex, a) == version || PanelIdentityVersion(entry.AuthIndex, a) == "" {
		t.Fatal("A -> B -> A reused the original generation")
	}
}
