package hostauth

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// HostAuthEntry mirrors the host auth-list entry.
type HostAuthEntry struct {
	ID            string `json:"id,omitempty"`
	AuthIndex     string `json:"auth_index,omitempty"`
	Name          string `json:"name"`
	Type          string `json:"type,omitempty"`
	Provider      string `json:"provider,omitempty"`
	Label         string `json:"label,omitempty"`
	Status        string `json:"status,omitempty"`
	StatusMessage string `json:"status_message,omitempty"`
	Disabled      bool   `json:"disabled,omitempty"`
	Unavailable   bool   `json:"unavailable,omitempty"`
	Path          string `json:"path,omitempty"`
	Note          string `json:"note,omitempty"`
	Success       int64  `json:"success,omitempty"`
	Failed        int64  `json:"failed,omitempty"`
	// RecentRequests is the host's per-bucket (10-min) success/failed history.
	// Reuse it instead of inventing a plugin-side stats engine: the host already
	// records every request, so counters stay unified and survive restarts.
	RecentRequests []HostRecentRequest `json:"recent_requests,omitempty"`
}

// HostRecentRequest is one time bucket of the host's request history.
type HostRecentRequest struct {
	Time    string `json:"time"`
	Success int64  `json:"success"`
	Failed  int64  `json:"failed"`
}

type HostAuthGetResp struct {
	AuthIndex string          `json:"auth_index"`
	Name      string          `json:"name"`
	Path      string          `json:"path"`
	JSON      json.RawMessage `json:"json"`
}

// ListAuthFiles returns ALL auth files (no provider filter; callers filter).
func ListAuthFiles() ([]HostAuthEntry, error) {
	raw, err := shared.HostCall("host.auth.list", nil)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Files []HostAuthEntry `json:"files"`
	}
	if err := shared.DecodeResult(raw, &resp); err != nil {
		return nil, fmt.Errorf("host.auth.list: %w", err)
	}
	return resp.Files, nil
}

// GetAuth reads one auth file by index.
func GetAuth(authIndex string) (raw []byte, resp HostAuthGetResp, err error) {
	authIndex = strings.TrimSpace(authIndex)
	if authIndex == "" {
		return nil, resp, fmt.Errorf("auth_index required")
	}
	out, err := shared.HostCall("host.auth.get", shared.MustJSON(map[string]string{"auth_index": authIndex}))
	if err != nil {
		return nil, resp, err
	}
	if err := shared.DecodeResult(out, &resp); err != nil {
		return nil, resp, fmt.Errorf("host.auth.get: %w", err)
	}
	return resp.JSON, resp, nil
}

// AuthDir returns the directory of the first auth file (for sidecar state),
// memoized once a real path is found. Empty until the host auth list resolves.
var (
	authDirMu     sync.Mutex
	authDirCached string
)

func AuthDir() string {
	authDirMu.Lock()
	defer authDirMu.Unlock()
	if authDirCached != "" {
		return authDirCached
	}
	if files, err := ListAuthFiles(); err == nil {
		for _, f := range files {
			if strings.TrimSpace(f.Path) != "" {
				authDirCached = filepath.Dir(f.Path)
				return authDirCached
			}
		}
	}
	return ""
}

// SaveAuth writes one auth file.
func SaveAuth(name string, storageJSON []byte) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("auth file name required")
	}
	if !strings.HasSuffix(strings.ToLower(name), ".json") {
		name += ".json"
	}
	out, err := shared.HostCall("host.auth.save", shared.MustJSON(map[string]any{"name": name, "json": json.RawMessage(storageJSON)}))
	if err != nil {
		return err
	}
	var v any
	return shared.DecodeResult(out, &v)
}

// ProviderOfEntry classifies an auth entry to a core.Provider. This is the
// single classification point (uses metadata, falls back to name/type/provider).
func ProviderOfEntry(e HostAuthEntry) core.Provider {
	name := strings.ToLower(strings.TrimSpace(e.Name))
	prov := strings.ToLower(strings.TrimSpace(e.Provider))
	typ := strings.ToLower(strings.TrimSpace(e.Type))
	for _, s := range []string{prov, typ, name} {
		if strings.Contains(s, "codearts") {
			return core.ProviderCodeArts
		}
	}
	return "" // let caller read credential content to decide WB intl/cn
}

// authDocLocks guards the read-modify-write of a single auth credential document.
// host.auth.get → modify → host.auth.save is a whole-document RMW; without a
// shared per-document lock, concurrent writers (proxy edit, check-in history,
// quota ledger, token rotation) each load the same baseline and the last writer
// wins — silently dropping the others' changes (lost update). The host RPC gap
// between get and save is not atomic, so race detection cannot catch it.
var (
	authDocLocksMu sync.Mutex
	authDocLocks   = map[string]*sync.Mutex{}
)

// maxAuthDocLocks bounds the per-document lock map (V3 #23). Beyond the cap,
// idle (unheld) locks are evicted with TryLock; a held lock is never deleted.
// Recreating an evicted lock is harmless — it just re-locks.
const maxAuthDocLocks = 512

// AuthDocLock returns the shared per-credential-document mutex for an auth index.
// Every whole-document RMW on that auth (GetAuth … SaveAuth) must hold it.
func AuthDocLock(authIndex string) *sync.Mutex {
	authIndex = strings.TrimSpace(authIndex)
	authDocLocksMu.Lock()
	defer authDocLocksMu.Unlock()
	if len(authDocLocks) >= maxAuthDocLocks {
		for k, m := range authDocLocks {
			if m.TryLock() {
				m.Unlock()
				delete(authDocLocks, k)
				break
			}
		}
	}
	m := authDocLocks[authIndex]
	if m == nil {
		m = &sync.Mutex{}
		authDocLocks[authIndex] = m
	}
	return m
}

// UpdateAuth runs an atomic read-modify-write on one credential document under
// its per-document lock. fn receives the decoded top-level fields and mutates
// them; if it returns changed=true the document is saved. This is the ONLY
// safe way to do multi-field edits — callers must not call GetAuth/SaveAuth
// directly for writes.
func UpdateAuth(authIndex string, fn func(doc map[string]json.RawMessage) (bool, error)) error {
	lock := AuthDocLock(authIndex)
	lock.Lock()
	defer lock.Unlock()
	raw, resp, err := GetAuth(authIndex)
	if err != nil {
		return err
	}
	if len(raw) == 0 {
		return fmt.Errorf("auth %q not found", authIndex)
	}
	var doc map[string]json.RawMessage
	if jerr := json.Unmarshal(raw, &doc); jerr != nil {
		return jerr
	}
	changed, ferr := fn(doc)
	if ferr != nil {
		return ferr
	}
	if !changed {
		return nil
	}
	newRaw, merr := json.Marshal(doc)
	if merr != nil {
		return merr
	}
	return SaveAuth(resp.Name, newRaw)
}
