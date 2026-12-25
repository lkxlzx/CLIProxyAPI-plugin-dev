package hostauth

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

func resetAuthCaches() {
	authDirMu.Lock()
	authDirCached = ""
	authDirMu.Unlock()
	diskOnlyMu.Lock()
	diskOnlyAuths = map[string]diskAuthRef{}
	diskOnlyMu.Unlock()
}

func hostAuthListResp(files []HostAuthEntry) ([]byte, error) {
	return shared.OK(map[string]any{"files": files})
}

func TestListAuthFilesSupplementsDiskOnlyCredential(t *testing.T) {
	dir := t.TempDir()
	oldPath := filepath.Join(dir, "codearts-old.json")
	newPath := filepath.Join(dir, "codearts-new.json")
	strayPath := filepath.Join(dir, "notes.json")
	oldRaw := []byte(`{"type":"codearts","provider":"codearts","label":"old","auth":{"refresh_token":"r-old"}}`)
	newRaw := []byte(`{"type":"codearts","provider":"codearts","label":"new-login","account":{"uid":"hw-new"},"auth":{"refresh_token":"r-new"}}`)
	if err := os.WriteFile(oldPath, oldRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newPath, newRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(strayPath, []byte(`{"hello":"world"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	resetAuthCaches()
	var mu sync.Mutex
	getCalls := 0
	hostKnowsNew := false
	newHostIndex := "host-idx-new"
	shared.InjectHost(func(method string, request []byte) ([]byte, error) {
		switch method {
		case "host.auth.list":
			files := []HostAuthEntry{{
				ID: "codearts-old.json", AuthIndex: "idx-old", Name: "codearts-old.json",
				Type: "codearts", Provider: "codearts", Label: "old", Path: oldPath,
				Status: "active",
			}}
			if hostKnowsNew {
				files = append(files, HostAuthEntry{
					ID: "codearts-new.json", AuthIndex: newHostIndex, Name: "codearts-new.json",
					Type: "codearts", Provider: "codearts", Label: "new-login", Path: newPath,
					Status: "active",
				})
			}
			return hostAuthListResp(files)
		case "host.auth.get":
			mu.Lock()
			getCalls++
			mu.Unlock()
			var req struct {
				AuthIndex string `json:"auth_index"`
			}
			_ = json.Unmarshal(request, &req)
			if req.AuthIndex == "idx-old" {
				return shared.OK(HostAuthGetResp{AuthIndex: "idx-old", Name: "codearts-old.json", Path: oldPath, JSON: oldRaw})
			}
			// The host manager has not registered the fresh credential yet.
			return shared.Err("auth_not_found", "auth not found for auth_index "+req.AuthIndex, 404), nil
		}
		return shared.Err("unsupported", method, 500), nil
	})
	t.Cleanup(func() {
		shared.InjectHost(nil)
		resetAuthCaches()
	})

	// 1) Host list only knows the old credential; the auth dir has the fresh
	//    one written by host.auth.save. The plugin list must include both.
	entries, err := ListAuthFiles()
	if err != nil {
		t.Fatalf("ListAuthFiles: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("expected 2 entries (host + disk supplement), got %d: %+v", len(entries), entries)
	}
	if entries[0].Name != "codearts-new.json" || entries[1].Name != "codearts-old.json" {
		t.Fatalf("expected sorted [codearts-new, codearts-old], got %q, %q", entries[0].Name, entries[1].Name)
	}
	fresh := entries[0]
	wantSeed := "codearts:" + absCleanPath(newPath)
	sum := sha256.Sum256([]byte(wantSeed))
	wantIndex := hex.EncodeToString(sum[:8])
	if fresh.AuthIndex != wantIndex {
		t.Fatalf("disk auth_index mismatch: got %q want %q (seed %q)", fresh.AuthIndex, wantIndex, wantSeed)
	}
	if fresh.Provider != "codearts" || fresh.Type != "codearts" {
		t.Fatalf("disk entry provider/type not classified: %+v", fresh)
	}
	if fresh.Label != "new-login" || fresh.Path != newPath || fresh.ID != "codearts-new.json" {
		t.Fatalf("disk entry fields wrong: %+v", fresh)
	}
	// Stray non-credential JSON must never be listed.
	for _, e := range entries {
		if strings.Contains(e.Name, "notes") {
			t.Fatalf("stray JSON leaked into auth list: %+v", e)
		}
	}

	// 2) Reading the disk-only credential uses the file directly (no failed
	//    host.auth.get RPC that would spam host logs).
	raw, resp, err := GetAuth(fresh.AuthIndex)
	if err != nil {
		t.Fatalf("GetAuth(disk-only): %v", err)
	}
	if string(raw) != string(newRaw) || resp.Name != "codearts-new.json" || resp.Path != newPath {
		t.Fatalf("GetAuth(disk-only) returned wrong document: %+v", resp)
	}
	mu.Lock()
	if getCalls != 0 {
		t.Errorf("GetAuth(disk-only) should not call host.auth.get, got %d calls", getCalls)
	}
	mu.Unlock()

	// 3) Host-listed credentials still go through host.auth.get.
	oldRawGot, _, err := GetAuth("idx-old")
	if err != nil || string(oldRawGot) != string(oldRaw) {
		t.Fatalf("GetAuth(host-listed) failed: err=%v raw=%q", err, oldRawGot)
	}

	// 4) Lookup by filename also resolves via the auth directory fallback.
	byName, _, err := GetAuth("codearts-new.json")
	if err != nil || string(byName) != string(newRaw) {
		t.Fatalf("GetAuth(by filename) failed: err=%v raw=%q", err, byName)
	}

	// 5) Once the host manager catches up, the file is listed once (no
	//    duplicate) and the host-provided index is used.
	hostKnowsNew = true
	entries, err = ListAuthFiles()
	if err != nil {
		t.Fatalf("ListAuthFiles after host catch-up: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("duplicate entry after host catch-up: %d %+v", len(entries), entries)
	}
	seen := map[string]bool{}
	for _, e := range entries {
		if seen[e.Name] {
			t.Fatalf("duplicate name %q", e.Name)
		}
		seen[e.Name] = true
		if e.Name == "codearts-new.json" && e.AuthIndex != newHostIndex {
			t.Fatalf("expected host index %q after catch-up, got %q", newHostIndex, e.AuthIndex)
		}
	}
}

func TestMergeAuthDirEntriesKeepsEmptyHostListSelfHealing(t *testing.T) {
	dir := t.TempDir()
	raw := []byte(`{"type":"workbuddy","provider":"workbuddy-cn","label":"cn-acct","auth":{"refresh_token":"r"}}`)
	if err := os.WriteFile(filepath.Join(dir, "workbuddy-cn-demo.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	resetAuthCaches()
	shared.InjectHost(func(method string, request []byte) ([]byte, error) {
		if method == "host.auth.list" {
			// Host manager momentarily reports an empty list (e.g. during a
			// reload race); the disk directory is still authoritative.
			return hostAuthListResp([]HostAuthEntry{{ID: "placeholder", Name: "placeholder.json", Path: filepath.Join(dir, "placeholder.json"), Provider: "workbuddy"}})
		}
		return shared.Err("unsupported", method, 500), nil
	})
	t.Cleanup(func() {
		shared.InjectHost(nil)
		resetAuthCaches()
	})

	entries, err := ListAuthFiles()
	if err != nil {
		t.Fatalf("ListAuthFiles: %v", err)
	}
	var found *HostAuthEntry
	for i := range entries {
		if entries[i].Name == "workbuddy-cn-demo.json" {
			found = &entries[i]
		}
	}
	if found == nil {
		t.Fatalf("cn credential missing from merged list: %+v", entries)
	}
	if found.Provider != "workbuddy-cn" {
		t.Fatalf("cn credential misclassified: %+v", found)
	}
}
