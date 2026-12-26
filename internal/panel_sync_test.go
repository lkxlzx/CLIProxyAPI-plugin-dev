package internal

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	_ "github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_cn"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

func TestPanelReceiptAndReconciliation(t *testing.T) {
	dir := t.TempDir()
	name := "workbuddy-cn-31.json"
	path := filepath.Join(dir, name)
	raw := []byte(`{"provider":"workbuddy-cn","type":"workbuddy","auth":{"accessToken":"never-publish","expiresAt":1987654321},"account":{"uid":"31","nickname":"from-disk"}}`)
	var files []hostauth.HostAuthEntry
	lists := 0
	hostauth.ResetAuthDir()
	shared.InjectHost(func(method string, req []byte) ([]byte, error) {
		switch method {
		case "host.auth.save":
			if err := os.WriteFile(path, raw, 0600); err != nil {
				t.Fatal(err)
			}
			return shared.OK(map[string]any{"Name": name, "Path": path})
		case "host.auth.list":
			lists++
			return shared.OK(map[string]any{"files": files})
		default:
			t.Fatalf("unexpected %s", method)
			return nil, nil
		}
	})
	t.Cleanup(func() { shared.InjectHost(nil); hostauth.ResetAuthDir() })
	x := newAccountIndex()
	r, err := hostauth.SaveAuthWithReceipt(name, raw)
	if err != nil {
		t.Fatal(err)
	}
	acc := &core.Account{UID: "31", Provider: core.ProviderWBCN, Nickname: "fallback"}
	reply := x.publish(r, acc)
	body, _ := json.Marshal(reply)
	if lists != 0 || !strings.Contains(string(body), "from-disk") || strings.Contains(string(body), "never-publish") || strings.Contains(string(body), "Path") || strings.Contains(string(body), ".json\\\\") {
		t.Fatalf("unexpected receipt: %s, list calls %d", body, lists)
	}
	if v := reply["auth_index"]; v != "" {
		t.Fatalf("unconfirmed CPA index %v", v)
	}
	x.fileChanged(path, raw)
	first := x.snapshot()
	if len(first.Rows) != 1 || first.Revision != 1 {
		t.Fatalf("duplicate save/event: %+v", first)
	}
	files = []hostauth.HostAuthEntry{{Name: name, ID: name, Path: path, AuthIndex: "official", Provider: "workbuddy"}}
	if err := x.refresh(true); err != nil {
		t.Fatal(err)
	}
	snap := x.snapshot()
	if len(snap.Rows) != 1 || snap.Rows[0].Entry.AuthIndex != "official" || snap.Rows[0].Base.Region != "cn" || snap.Rows[0].Base.Key != first.Rows[0].Base.Key {
		t.Fatalf("bad migration: %+v", snap)
	}
	if err := x.refresh(true); err != nil {
		t.Fatal(err)
	}
	if x.snapshot().Revision != snap.Revision {
		t.Fatal("unchanged scan changed revision")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	x.fileChanged(path, nil)
	if err := x.refresh(true); err != nil {
		t.Fatal(err)
	}
	before := lists
	delta := x.changes(snap.InstanceID, 1)
	if delta.Reset || len(delta.Changes) != 2 || delta.Changes[0].Op != "upsert" || delta.Changes[1].Op != "remove" || len(x.snapshot().Rows) != 0 {
		t.Fatalf("missed delta or stale resurrection: %+v", delta)
	}
	if !x.changes("prior-process", 0).Reset || !x.changes(snap.InstanceID, delta.Revision+1).Reset || lists != before {
		t.Fatal("invalid cursor or extra I/O")
	}
}

func TestPanelSlowListCannotUndoReceipt(t *testing.T) {
	hostauth.ResetAuthDir()
	started, release := make(chan struct{}), make(chan struct{})
	shared.InjectHost(func(method string, _ []byte) ([]byte, error) {
		if method != "host.auth.list" {
			return nil, fmt.Errorf("unexpected %s", method)
		}
		select {
		case <-started:
		default:
			close(started)
			<-release
		}
		return shared.OK(map[string]any{"files": []any{}})
	})
	t.Cleanup(func() { shared.InjectHost(nil); hostauth.ResetAuthDir() })
	x := newAccountIndex()
	done := make(chan error, 1)
	go func() { done <- x.refresh(true) }()
	<-started
	name := "workbuddy-cn-31.json"
	x.publish(hostauth.SaveReceipt{Name: name}, &core.Account{UID: "31", Provider: core.ProviderWBCN, Nickname: "saved"})
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := x.refresh(false); err != nil {
		t.Fatal(err)
	}
	if s := x.snapshot(); len(s.Rows) != 1 || s.Rows[0].Base.State != "pending_verify" || s.Rows[0].Base.Nickname != "saved" {
		t.Fatalf("lost pending receipt: %+v", s)
	}
	r := x.rows[name]
	r.verifyUntil = time.Now().Add(-time.Second)
	x.rows[name] = r
	if err := x.refresh(true); err != nil || len(x.snapshot().Rows) != 0 {
		t.Fatalf("orphaned receipt: %v", err)
	}
}

func TestPanelDelayedReceiptFile(t *testing.T) {
	dir := t.TempDir()
	name := "workbuddy-cn-31.json"
	path := filepath.Join(dir, name)
	var files []hostauth.HostAuthEntry
	hostauth.ResetAuthDir()
	shared.InjectHost(func(method string, _ []byte) ([]byte, error) {
		switch method {
		case "host.auth.save":
			return shared.OK(hostauth.SaveReceipt{Name: name, Path: path})
		case "host.auth.list":
			return shared.OK(map[string]any{"files": files})
		}
		return nil, fmt.Errorf("unexpected %s", method)
	})
	t.Cleanup(func() { shared.InjectHost(nil); hostauth.ResetAuthDir() })
	raw := []byte(`{"provider":"workbuddy-cn","auth":{"accessToken":"fixture"},"account":{"uid":"31","nickname":"verified"}}`)
	receipt, err := hostauth.SaveAuthWithReceipt(name, raw)
	if err != nil || receipt.Path == "" {
		t.Fatalf("missing path: %v", err)
	}
	x := newAccountIndex()
	acc := &core.Account{UID: "31", Provider: core.ProviderWBCN, Nickname: "saved"}
	x.publish(receipt, acc)
	check := func(scan bool, state, nick string) {
		t.Helper()
		if err := x.refresh(scan); err != nil {
			t.Fatal(err)
		}
		s := x.snapshot()
		if len(s.Rows) != 1 || s.Rows[0].Base.State != state || s.Rows[0].Base.Nickname != nick {
			t.Fatalf("want one %s row (%s), got %+v", state, nick, s)
		}
	}
	check(true, "pending_verify", "saved")
	files = []hostauth.HostAuthEntry{{Name: name, Path: path, AuthIndex: "official"}}
	check(false, "pending_verify", "saved")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	files = nil
	check(false, "pending_index", "verified")
	files = []hostauth.HostAuthEntry{{Name: name, Path: path, AuthIndex: "official"}}
	check(false, "ready", "verified")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	x.fileChanged(path, nil)
	if len(x.snapshot().Rows) != 0 {
		t.Fatal("confirmed deletion must win")
	}

	// An older host returns no path. A later watcher event must bind the
	// verified path so a delete before CPA registration still finds the row.
	x.publish(hostauth.SaveReceipt{Name: name}, acc)
	x.fileChanged(path, raw)
	x.fileChanged(path, nil)
	if len(x.snapshot().Rows) != 0 {
		t.Fatal("watcher did not bind the path to the pending row")
	}
}

func TestPanelFileWithMultipleIdentities(t *testing.T) {
	dir := t.TempDir()
	name := "workbuddy-cn-group.json"
	path := filepath.Join(dir, name)
	raw := []byte(`{"provider":"workbuddy-cn","auth":{"accessToken":"fixture"},"account":{"uid":"31"}}`)
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	hostauth.ResetAuthDir()
	files := []hostauth.HostAuthEntry{{Name: name, Path: path, AuthIndex: "a", ID: "first"}, {Name: name, Path: path, AuthIndex: "b", ID: "second"}}
	shared.InjectHost(func(method string, _ []byte) ([]byte, error) {
		switch method {
		case "host.auth.list":
			return shared.OK(map[string]any{"files": files})
		case "host.auth.get":
			return shared.OK(hostauth.HostAuthGetResp{JSON: raw})
		}
		return nil, fmt.Errorf("unexpected %s", method)
	})
	t.Cleanup(func() { shared.InjectHost(nil); hostauth.ResetAuthDir() })
	x := newAccountIndex()
	x.fileChanged(path, raw)
	if err := x.refresh(true); err != nil {
		t.Fatal(err)
	}
	x.fileChanged(path, raw)
	s := x.snapshot()
	if len(s.Rows) != 2 || s.Rows[0].Base.Index != "a" || s.Rows[1].Base.Index != "b" || s.Rows[0].Base.Key == s.Rows[1].Base.Key {
		t.Fatalf("identity collision: %+v", s)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	x.fileChanged(path, nil)
	if err := x.refresh(false); err != nil || len(x.snapshot().Rows) != 0 {
		t.Fatalf("stale manager resurrected deleted identities: %v", err)
	}
}

func TestPanelLifecycleAndExternalFile(t *testing.T) {
	dir := t.TempDir()
	hostauth.ResetAuthDir()
	shared.InjectHost(func(method string, _ []byte) ([]byte, error) {
		if method != "host.auth.list" {
			return nil, fmt.Errorf("unexpected %s", method)
		}
		return shared.OK(map[string]any{"files": []hostauth.HostAuthEntry{{Name: "seed.json", Path: filepath.Join(dir, "seed.json")}}})
	})
	t.Cleanup(func() { StopAccountSync(); shared.InjectHost(nil) })
	StartAccountSync()
	x := currentPanel()
	StartAccountSync()
	if currentPanel() != x {
		t.Fatal("double start")
	}
	wait := func(check func() bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for !check() {
			if time.Now().After(deadline) {
				t.Fatal("timed out waiting for sync")
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	wait(func() bool { return hostauth.CachedAuthDir() != "" })
	path := filepath.Join(dir, "workbuddy-cn-31.json")
	start := time.Now()
	if err := os.WriteFile(path, []byte(`{"provider":"workbuddy-cn","auth":{"accessToken":"fixture"},"account":{"uid":"31"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	wait(func() bool { return len(x.snapshot().Rows) == 1 })
	t.Logf("external insert: %s", time.Since(start))
	start = time.Now()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	wait(func() bool { return len(x.snapshot().Rows) == 0 })
	t.Logf("external remove: %s", time.Since(start))
	StopAccountSync()
	StopAccountSync()
	if hostauth.CachedAuthDir() != "" {
		t.Fatal("directory survived shutdown")
	}
	StartAccountSync()
	if currentPanel().instance == x.instance {
		t.Fatal("reused previous cursor")
	}
}

func TestPanelBoundedChanges(t *testing.T) {
	x := newAccountIndex()
	for i := 0; i < accountHistoryLimit+2; i++ {
		x.put(PanelRow{Base: AccountBase{Key: "a", Expires: int64(i + 1)}})
	}
	s := x.snapshot()
	if !x.changes(s.InstanceID, 1).Reset || len(x.changes(s.InstanceID, 2).Changes) != accountHistoryLimit || len(x.changes(s.InstanceID, s.Revision).Changes) != 0 {
		t.Fatal("wrong history boundary")
	}
}
