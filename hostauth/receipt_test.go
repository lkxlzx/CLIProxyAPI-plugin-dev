package hostauth

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

func receiptHost(t *testing.T, host shared.HostCallFn) {
	t.Helper()
	ResetAuthDir()
	shared.InjectHost(host)
	t.Cleanup(func() { shared.InjectHost(nil); ResetAuthDir() })
}

func TestSaveReceiptTrustAndTargetedRead(t *testing.T) {
	dir := t.TempDir()
	name := "workbuddy-cn-demo.json"
	path := filepath.Join(dir, name)
	data := []byte(`{"provider":"workbuddy-cn","account":{"uid":"demo"}}`)
	calls := 0
	receiptHost(t, func(method string, body []byte) ([]byte, error) {
		calls++
		var req struct {
			Name string          `json:"name"`
			JSON json.RawMessage `json:"json"`
		}
		if method != "host.auth.save" || json.Unmarshal(body, &req) != nil || req.Name != name || string(req.JSON) != string(data) {
			t.Fatalf("unexpected RPC %s or save payload", method)
		}
		if err := os.WriteFile(path, req.JSON, 0600); err != nil {
			t.Fatal(err)
		}
		return shared.OK(map[string]any{"Name": name, "Path": path})
	})
	if _, err := ReadSavedAuth(SaveReceipt{Name: name, Path: path}); err == nil || CachedAuthDir() != "" {
		t.Fatal("a caller-supplied path established trust")
	}
	r, err := SaveAuthWithReceipt("  workbuddy-cn-demo ", data)
	if err != nil || r.Name != name || r.Path != path || CachedAuthDir() != dir {
		t.Fatalf("unexpected receipt %+v, err %v, dir %q", r, err, CachedAuthDir())
	}
	if raw, err := ReadSavedAuth(r); err != nil || string(raw) != string(data) {
		t.Fatalf("targeted read: %v", err)
	}
	outside := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(outside, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "not-file.json"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []SaveReceipt{
		{Name: "not-file.json", Path: filepath.Join(dir, "not-file.json")},
		{Name: name, Path: outside}, {Name: name, Path: name}, {Name: name},
		{Name: "other.json", Path: path}, {Name: "../" + name, Path: path},
		{Name: name, Path: dir + "/sub/../" + name}, {Name: `..\` + name, Path: path},
	} {
		if raw, err := ReadSavedAuth(bad); err == nil || raw != nil {
			t.Errorf("accepted invalid receipt %+v", bad)
		}
	}
	ResetAuthDir()
	if _, err := ReadSavedAuth(r); err == nil || CachedAuthDir() != "" || calls != 1 {
		t.Fatalf("reset retained trust or unexpected calls: %d", calls)
	}
}

func TestSaveReceiptRejectsLinks(t *testing.T) {
	dir := t.TempDir()
	name := "linked.json"
	path := filepath.Join(dir, name)
	target := filepath.Join(dir, "other.json")
	if err := os.WriteFile(target, []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("other.json", path); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	receiptHost(t, func(string, []byte) ([]byte, error) {
		return shared.OK(SaveReceipt{Name: name, Path: path})
	})
	r, err := SaveAuthWithReceipt(name, []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if raw, err := ReadSavedAuth(r); err == nil || raw != nil {
		t.Fatal("followed link to a different credential")
	}
	ResetAuthDir()
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(dir, alias); err != nil {
		t.Fatal(err)
	}
	path = filepath.Join(alias, name)
	if r, err = SaveAuthWithReceipt(name, []byte(`{}`)); err != nil || r.Path != "" || CachedAuthDir() != "" {
		t.Fatalf("directory link established trust: %+v, %v", r, err)
	}
}

func TestSaveReceiptLegacyAndFailure(t *testing.T) {
	dir := t.TempDir()
	var result any
	calls := 0
	receiptHost(t, func(method string, body []byte) ([]byte, error) {
		calls++
		switch result {
		case "lost":
			return nil, errors.New("connection closed")
		case "rejected":
			return shared.Err("rejected", "not saved", 400), nil
		}
		return shared.OK(result)
	})
	for _, name := range []string{"", "../demo", `..\demo`, "demo:stream", "a/demo"} {
		if _, err := SaveAuthWithReceipt(name, []byte(`{}`)); err == nil || calls != 0 {
			t.Errorf("invalid filename reached RPC: %q", name)
		}
	}
	for _, result = range []any{true, nil, map[string]any{}, SaveReceipt{Name: "other.json", Path: filepath.Join(dir, "demo.json")}, SaveReceipt{Name: "demo.json", Path: filepath.Join(dir, "other.json")}} {
		if r, err := SaveAuthWithReceipt("demo", []byte(`{}`)); err != nil || r.Name != "demo.json" || r.Path != "" || CachedAuthDir() != "" {
			t.Fatalf("expected confirmed save without usable path: %+v, %v", r, err)
		}
	}
	result = true
	if err := SaveAuth("demo", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	for _, result = range []any{false, "lost", "rejected"} {
		if r, err := SaveAuthWithReceipt("demo", []byte(`{}`)); err == nil || errors.Is(err, ErrSaveUnconfirmed) != (result == "lost") || r != (SaveReceipt{}) {
			t.Fatalf("incorrect save failure for %v: %+v, %v", result, r, err)
		}
	}
}
