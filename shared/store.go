package shared

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// store.go: stateless JSON sidecar persistence for plugin-managed state that
// does not belong in credential docs (welfare ledger, auto-claim schedules).
// Files are written atomically and are NOT named *.json so the host's auth-file
// scanner (which globs *.json) never mistakes them for credentials.

var storePathMu sync.Mutex

// storeDirOverride redirects all sidecar writes to a temp dir during tests.
// Empty in production. Set via SetStoreDirOverride from TestMain only.
var storeDirOverride string

// SetStoreDirOverride redirects every sidecar path to dir. Pass "" to restore.
func SetStoreDirOverride(dir string) {
	storePathMu.Lock()
	storeDirOverride = strings.TrimSpace(dir)
	storePathMu.Unlock()
}

// StoreDirOverride reports the test override (empty in production).
func StoreDirOverride() string {
	storePathMu.Lock()
	defer storePathMu.Unlock()
	return storeDirOverride
}

// ResolveStorePath returns a path for a sidecar file next to the first auth
// file (the host auth directory). Falls back to the user config dir. The
// dir/provider args provide a stable base; name is the bare file name.
func ResolveStorePath(authDir string, name string) string {
	storePathMu.Lock()
	defer storePathMu.Unlock()
	if storeDirOverride != "" {
		return filepath.Join(storeDirOverride, name)
	}
	if strings.TrimSpace(authDir) != "" {
		return filepath.Join(authDir, name)
	}
	if dir, err := os.UserConfigDir(); err == nil && strings.TrimSpace(dir) != "" {
		return filepath.Join(dir, "CLIProxyAPI", name)
	}
	return name
}

// LoadJSONFile reads and unmarshals path into v. Missing/empty/corrupt file
// leaves v untouched (callers pre-init v with defaults).
func LoadJSONFile(path string, v any) {
	raw, err := os.ReadFile(path)
	if err != nil || len(strings.TrimSpace(string(raw))) == 0 {
		return
	}
	_ = json.Unmarshal(raw, v)
}

// SaveJSONFile atomically writes v to path (tmp + rename), chmod 0600.
func SaveJSONFile(path string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".wb-store-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	_ = tmp.Chmod(0o600)
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}
