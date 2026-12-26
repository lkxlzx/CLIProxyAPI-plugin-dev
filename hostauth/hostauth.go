package hostauth

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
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

// EntryAuthIndexByName resolves the account-list auth_index of the entry
// backing file name (resolved through the same ListAuthFiles RPC + auth-dir
// reconcile the panel list uses). Returns "" when the credential is not listed
// yet — callers treat that as "identity unknown", never as an error.
func EntryAuthIndexByName(name string) string {
	base := strings.ToLower(filepath.Base(strings.TrimSpace(name)))
	if base == "" || base == "." {
		return ""
	}
	files, err := ListAuthFiles()
	if err != nil {
		return ""
	}
	for _, e := range files {
		if strings.ToLower(filepath.Base(strings.TrimSpace(e.Name))) == base ||
			(e.Path != "" && strings.ToLower(filepath.Base(e.Path)) == base) {
			return e.AuthIndex
		}
	}
	return ""
}

// ListAuthFiles returns ALL auth files (no provider filter; callers filter).
//
// The host's plugin-facing host.auth.list RPC can lag behind the auth
// directory: a credential saved to disk by this plugin (OAuth login / import)
// shows up immediately in host credential management and on disk, while
// host.auth.list may still be served from a manager snapshot that has not
// picked the new file up yet (or never does until the host reloads). The
// plugin's account list then stays one account behind — e.g. host shows 5
// CodeArts credentials while the WorkBuddy panel shows 4, with tab counts and
// list both stale. Reconcile the RPC list against the auth directory: every
// *.json credential file the host list omits is appended with the same
// deterministic auth_index the host derives for it (sha256 of
// "<type>:<abs path>", first 8 bytes), so the account appears at once and
// keeps its identity when the host manager catches up.
func ListAuthFiles() ([]HostAuthEntry, error) {
	files, err := listAuthFilesRPC()
	if err != nil {
		if merged, ok := mergeAuthDirEntries(nil); ok && len(merged) > 0 {
			return merged, nil
		}
		return nil, err
	}
	merged, _ := mergeAuthDirEntries(files)
	return merged, nil
}

func listAuthFilesRPC() ([]HostAuthEntry, error) {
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

// diskAuthRef locates an auth file that exists on disk but is missing from the
// host RPC list. GetAuth serves it straight from the file (no host RPC, so a
// host that rejects unknown auth_index never logs a failed callback).
type diskAuthRef struct {
	name string
	path string
}

var (
	diskOnlyMu    sync.Mutex
	diskOnlyAuths = map[string]diskAuthRef{}
)

func rememberDiskOnlyAuth(entry HostAuthEntry) {
	if entry.AuthIndex == "" {
		return
	}
	diskOnlyMu.Lock()
	diskOnlyAuths[strings.ToLower(entry.AuthIndex)] = diskAuthRef{name: entry.Name, path: entry.Path}
	diskOnlyMu.Unlock()
}

func forgetDiskOnlyAuth(authIndex string) {
	diskOnlyMu.Lock()
	delete(diskOnlyAuths, strings.ToLower(strings.TrimSpace(authIndex)))
	diskOnlyMu.Unlock()
}

func lookupDiskOnlyAuth(authIndex string) (diskAuthRef, bool) {
	diskOnlyMu.Lock()
	ref, ok := diskOnlyAuths[strings.ToLower(strings.TrimSpace(authIndex))]
	diskOnlyMu.Unlock()
	return ref, ok
}

// mergeAuthDirEntries appends credential files present in the auth directory
// but missing from the host RPC list. Returns (entries, scanned). When the
// directory cannot be resolved/read the original list is returned untouched.
func mergeAuthDirEntries(files []HostAuthEntry) ([]HostAuthEntry, bool) {
	dir := authDirFromEntries(files)
	if dir == "" {
		return files, false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return files, false
	}
	known := make(map[string]struct{}, len(files))
	for _, e := range files {
		if p := strings.TrimSpace(e.Path); p != "" {
			known[strings.ToLower(filepath.Base(p))] = struct{}{}
			continue
		}
		if n := strings.TrimSpace(e.Name); n != "" {
			known[strings.ToLower(filepath.Base(n))] = struct{}{}
		}
	}
	out := make([]HostAuthEntry, 0, len(files))
	out = append(out, files...)
	added := false
	// Rebuild the disk-only index each pass so files the host has caught up
	// with drop back to the normal host RPC path.
	nextDiskOnly := make(map[string]diskAuthRef)
	for _, de := range entries {
		if de.IsDir() {
			continue
		}
		name := de.Name()
		if !strings.HasSuffix(strings.ToLower(name), ".json") {
			continue
		}
		key := strings.ToLower(name)
		if _, ok := known[key]; ok {
			continue
		}
		full := filepath.Join(dir, name)
		entry, ok := authEntryFromDisk(full, name)
		if !ok {
			continue
		}
		out = append(out, entry)
		known[key] = struct{}{}
		if entry.AuthIndex != "" {
			nextDiskOnly[strings.ToLower(entry.AuthIndex)] = diskAuthRef{name: entry.Name, path: full}
		}
		added = true
	}
	diskOnlyMu.Lock()
	diskOnlyAuths = nextDiskOnly
	diskOnlyMu.Unlock()
	if added {
		sort.SliceStable(out, func(i, j int) bool {
			return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
		})
	}
	return out, true
}

// authEntryFromDisk builds a host-style auth entry from a credential file on
// disk. Only files that look like a credential for a known provider are
// accepted (stray JSON in the auth dir is ignored).
func authEntryFromDisk(full, name string) (HostAuthEntry, bool) {
	data, err := os.ReadFile(full)
	if err != nil || len(data) == 0 {
		return HostAuthEntry{}, false
	}
	var doc map[string]any
	if json.Unmarshal(data, &doc) != nil {
		return HostAuthEntry{}, false
	}
	strField := func(k string) string {
		if v, ok := doc[k].(string); ok {
			return strings.TrimSpace(v)
		}
		return ""
	}
	typ := strField("type")
	prov := providerFromRawFields(typ, strField("provider"), strField("oauth_provider"))
	if prov == "" {
		// Filename hint: this plugin names OAuth files "<provider>-<uid>.json".
		if strings.Contains(strings.ToLower(name), "codearts") {
			prov = "codearts"
		}
	}
	if prov == "" {
		return HostAuthEntry{}, false
	}
	label := strField("label")
	if label == "" {
		label = strField("email")
	}
	disabled := shared.Truthy(doc["disabled"])
	status := "active"
	if disabled {
		status = "disabled"
	}
	// Mirror the host's stable auth_index derivation: seed is
	// "<auth type>:<abs cleaned path>", first 8 bytes of SHA-256 in hex.
	// The host's auth.Metadata["type"] for plugin-parsed credentials is the
	// provider string, hence prov is used as the type component.
	index := stableAuthIndex(prov + ":" + absCleanPath(full))
	return HostAuthEntry{
		ID:        hostStyleAuthID(name),
		AuthIndex: index,
		Name:      name,
		Type:      prov,
		Provider:  prov,
		Label:     label,
		Status:    status,
		Disabled:  disabled,
		Path:      full,
		Note:      strField("note"),
	}, true
}

func providerFromRawFields(typeVal, providerVal, oauthVal string) string {
	fields := []string{providerVal, oauthVal, typeVal}
	for _, v := range fields {
		if strings.Contains(strings.ToLower(strings.TrimSpace(v)), "codearts") {
			return "codearts"
		}
	}
	for _, v := range fields {
		if strings.EqualFold(strings.TrimSpace(v), "workbuddy-cn") {
			return "workbuddy-cn"
		}
	}
	for _, v := range fields {
		if strings.EqualFold(strings.TrimSpace(v), "workbuddy") {
			return "workbuddy"
		}
	}
	return ""
}

func hostStyleAuthID(name string) string {
	id := filepath.ToSlash(filepath.Clean(filepath.Base(name)))
	if runtime.GOOS == "windows" {
		id = strings.ToLower(id)
	}
	return id
}

func absCleanPath(path string) string {
	if abs, err := filepath.Abs(path); err == nil && abs != "" {
		path = abs
	}
	return filepath.Clean(path)
}

func stableAuthIndex(seed string) string {
	seed = strings.TrimSpace(seed)
	if seed == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(seed))
	return hex.EncodeToString(sum[:8])
}

// GetAuth reads one auth file by index.
func GetAuth(authIndex string) (raw []byte, resp HostAuthGetResp, err error) {
	authIndex = strings.TrimSpace(authIndex)
	if authIndex == "" {
		return nil, resp, fmt.Errorf("auth_index required")
	}
	// Disk-only credentials (newly saved, host list lagging) are served
	// straight from their file; no host RPC so nothing fails/logs upstream.
	if ref, ok := lookupDiskOnlyAuth(authIndex); ok {
		if data, rerr := os.ReadFile(ref.path); rerr == nil && len(data) > 0 {
			return data, HostAuthGetResp{AuthIndex: authIndex, Name: ref.name, Path: ref.path, JSON: data}, nil
		}
		forgetDiskOnlyAuth(authIndex)
	}
	resp, err = GetAuthByIndexOnly(authIndex)
	if err == nil && len(resp.JSON) > 0 {
		return resp.JSON, resp, nil
	}
	// Host RPC failed or returned no document: fall back to scanning the auth
	// directory (the credential may exist only on disk).
	if data, diskResp, ok := getAuthFromDisk(authIndex); ok {
		return data, diskResp, nil
	}
	if err != nil {
		return nil, resp, err
	}
	return resp.JSON, resp, nil
}

// GetAuthByIndexOnly reads one known host entry without GetAuth's scan fallback.
func GetAuthByIndexOnly(authIndex string) (HostAuthGetResp, error) {
	var resp HostAuthGetResp
	if strings.TrimSpace(authIndex) == "" {
		return resp, fmt.Errorf("auth_index required")
	}
	out, err := shared.HostCall("host.auth.get", shared.MustJSON(map[string]string{"auth_index": authIndex}))
	if err != nil {
		return resp, err
	}
	if err := shared.DecodeResult(out, &resp); err != nil {
		return resp, fmt.Errorf("host.auth.get: %w", err)
	}
	return resp, nil
}

func getAuthFromDisk(authIndex string) ([]byte, HostAuthGetResp, bool) {
	dir := authDirFromEntries(nil)
	if dir == "" {
		return nil, HostAuthGetResp{}, false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, HostAuthGetResp{}, false
	}
	for _, de := range entries {
		if de.IsDir() {
			continue
		}
		name := de.Name()
		if !strings.HasSuffix(strings.ToLower(name), ".json") {
			continue
		}
		full := filepath.Join(dir, name)
		entry, ok := authEntryFromDisk(full, name)
		if !ok {
			continue
		}
		if !strings.EqualFold(entry.AuthIndex, authIndex) && !strings.EqualFold(entry.Name, authIndex) && !strings.EqualFold(entry.ID, authIndex) {
			continue
		}
		data, rerr := os.ReadFile(full)
		if rerr != nil || len(data) == 0 {
			continue
		}
		rememberDiskOnlyAuth(entry)
		return data, HostAuthGetResp{AuthIndex: entry.AuthIndex, Name: entry.Name, Path: full, JSON: data}, true
	}
	return nil, HostAuthGetResp{}, false
}

// AuthDir returns the directory of the first auth file (for sidecar state),
// memoized once a real path is found. Empty until the host auth list resolves.
var (
	authDirMu     sync.Mutex
	authDirCached string
)

// CachedAuthDir never calls the host. Only the host list and save responses
// establish trust; passing a path to ReadSavedAuth cannot prime this cache.
func CachedAuthDir() string {
	authDirMu.Lock()
	defer authDirMu.Unlock()
	return authDirCached
}

// ResetAuthDir forgets both the directory and file references on host reload.
func ResetAuthDir() {
	authDirMu.Lock()
	authDirCached = ""
	authDirMu.Unlock()
	diskOnlyMu.Lock()
	diskOnlyAuths = map[string]diskAuthRef{}
	diskOnlyMu.Unlock()
}

func samePath(a, b string) bool {
	return a == b || (runtime.GOOS == "windows" && strings.EqualFold(a, b))
}

// Reject traversal before cleaning, including Windows device/UNC paths.
func hostFileDir(path string) string {
	path = filepath.FromSlash(path)
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || strings.HasPrefix(path, `\\`) {
		return ""
	}
	return filepath.Dir(path)
}

func rememberAuthDir(dir string) bool {
	if dir == "" {
		return false
	}
	if cached := CachedAuthDir(); cached != "" {
		return samePath(dir, cached)
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil || !samePath(dir, resolved) {
		return false
	}
	authDirMu.Lock()
	defer authDirMu.Unlock()
	if authDirCached == "" {
		authDirCached = dir
	}
	return samePath(authDirCached, dir)
}

func authDirFromEntries(entries []HostAuthEntry) string {
	for _, e := range entries {
		if dir := hostFileDir(strings.TrimSpace(e.Path)); rememberAuthDir(dir) {
			return dir
		}
	}
	return CachedAuthDir()
}

func AuthDir() string {
	if dir := authDirFromEntries(nil); dir != "" {
		return dir
	}
	files, err := listAuthFilesRPC()
	if err != nil {
		return ""
	}
	return authDirFromEntries(files)
}

// SaveReceipt is internal to the plugin. Never forward its physical path to UI.
type SaveReceipt struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// ErrSaveUnconfirmed means the host may have written the file before its reply
// was lost. Callers must verify the target rather than replaying the write.
var ErrSaveUnconfirmed = errors.New("host auth save not confirmed")

func validAuthName(name string) bool {
	return filepath.IsLocal(name) && !strings.ContainsAny(name, "/\\:\x00") &&
		name == strings.TrimSpace(name) && strings.HasSuffix(strings.ToLower(name), ".json") && len(name) > len(".json")
}

// SaveAuth keeps the old API for callers that do not publish an account.
func SaveAuth(name string, storageJSON []byte) error {
	_, err := SaveAuthWithReceipt(name, storageJSON)
	return err
}

// SaveAuthWithReceipt treats an OK envelope as the persistence boundary. Older
// hosts may return no result or only a boolean. An unusable path does not undo
// a confirmed save: callers can publish the just-saved data pending verification.
func SaveAuthWithReceipt(name string, storageJSON []byte) (SaveReceipt, error) {
	name = strings.TrimSpace(name)
	if !strings.HasSuffix(strings.ToLower(name), ".json") {
		name += ".json"
	}
	if !validAuthName(name) || !json.Valid(storageJSON) {
		return SaveReceipt{}, fmt.Errorf("invalid auth file name or JSON")
	}
	out, err := shared.HostCall("host.auth.save", shared.MustJSON(map[string]any{"name": name, "json": json.RawMessage(storageJSON)}))
	if err != nil {
		return SaveReceipt{}, fmt.Errorf("%w: %w", ErrSaveUnconfirmed, err)
	}
	var env shared.Envelope
	if json.Unmarshal(out, &env) != nil || (!env.OK && env.Error == nil) {
		return SaveReceipt{}, ErrSaveUnconfirmed
	}
	if !env.OK {
		return SaveReceipt{}, fmt.Errorf("%s: %s", env.Error.Code, env.Error.Message)
	}
	if string(env.Result) == "false" {
		return SaveReceipt{}, fmt.Errorf("host rejected auth save")
	}
	receipt := SaveReceipt{Name: name}
	var saved SaveReceipt
	if json.Unmarshal(env.Result, &saved) == nil && (saved.Name == "" || samePath(saved.Name, name)) &&
		samePath(filepath.Base(saved.Path), name) && rememberAuthDir(hostFileDir(saved.Path)) {
		receipt.Path = filepath.FromSlash(saved.Path)
	}
	return receipt, nil
}

// ReadSavedAuth reads only the named file in a previously trusted host directory.
// Root confines the open even if a link replaces the file after Lstat; SameFile
// also rejects replacement by a different file within that directory.
func ReadSavedAuth(receipt SaveReceipt) ([]byte, error) {
	dir := CachedAuthDir()
	if dir == "" || !validAuthName(receipt.Name) || !samePath(hostFileDir(receipt.Path), dir) ||
		!samePath(filepath.Base(receipt.Path), receipt.Name) {
		return nil, fmt.Errorf("invalid auth receipt")
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil || !samePath(dir, resolved) {
		return nil, fmt.Errorf("invalid auth directory")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	before, err := root.Lstat(receipt.Name)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular auth file")
	}
	file, err := root.Open(receipt.Name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	after, err := file.Stat()
	if err != nil || !after.Mode().IsRegular() || !os.SameFile(before, after) {
		return nil, fmt.Errorf("auth file changed during open")
	}
	return io.ReadAll(file)
}

// ProviderOfEntry classifies an auth entry to a core.Provider from the entry's
// own fields (metadata, name, provider/type). This is the single classification
// point; callers that hold the credential body should prefer the body (it is
// authoritative) and only fall back here.
func ProviderOfEntry(e HostAuthEntry) core.Provider {
	name := strings.ToLower(strings.TrimSpace(e.Name))
	prov := strings.ToLower(strings.TrimSpace(e.Provider))
	typ := strings.ToLower(strings.TrimSpace(e.Type))
	for _, s := range []string{prov, typ, name} {
		if strings.Contains(s, "codearts") {
			return core.ProviderCodeArts
		}
	}
	// WorkBuddy CN and INTL share the "workbuddy" product family name, so an
	// explicit CN marker wins and a bare workbuddy (or the provider-prefixed
	// OAuth file name "<provider>-<uid>.json") classifies as INTL. Callers
	// that can read the credential body must still prefer it (a "workbuddy"
	// provider can carry a workbuddy-cn body).
	for _, s := range []string{prov, typ, name} {
		if strings.Contains(s, "workbuddy-cn") || strings.Contains(s, "workbuddy_cn") {
			return core.ProviderWBCN
		}
	}
	for _, s := range []string{prov, typ, name} {
		if strings.Contains(s, "workbuddy") {
			return core.ProviderWBIntl
		}
	}
	return ""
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
