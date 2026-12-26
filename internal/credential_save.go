package internal

import (
	"bytes"
	"encoding/json"
	"errors"
	"hash/fnv"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
)

// A filename may gain an auth_index during the first save. Serialize writers
// across that transition, independently of both refresh and document stripes.
var credentialNameLocks [256]sync.Mutex

func CredentialNameKey(name string) string { return strings.ToLower(strings.TrimSpace(name)) }

func credentialNameLock(name string) *sync.Mutex {
	h := fnv.New32a()
	_, _ = h.Write([]byte(CredentialNameKey(name)))
	return &credentialNameLocks[h.Sum32()%uint32(len(credentialNameLocks))]
}

var ErrCredentialConflict = errors.New("credential target unavailable or identity mismatch")

// ImportTargets takes at most one metadata-only snapshot on a cold import.
// An empty list is a legitimate first import, unlike a failed lookup. Never
// bootstrap trust from a path supplied in a credential document.
func ImportTargets() (map[string][]hostauth.HostAuthEntry, error) {
	if hostauth.CachedAuthDir() != "" {
		return nil, nil
	}
	entries, err := hostauth.ManagedAuthFiles()
	if err != nil {
		return nil, err
	}
	targets := make(map[string][]hostauth.HostAuthEntry, len(entries))
	for _, e := range entries {
		e.Name = filepath.Base(FirstNonEmptyLocal(e.Path, e.Name, e.ID))
		key := CredentialNameKey(e.Name)
		targets[key] = append(targets[key], e)
	}
	return targets, nil
}

// Consult the current panel *inside* the filename lock. A pending save can be
// newer than the host snapshot; a multi-identity target has no unique owner.
func credentialEntry(name string, listed []hostauth.HostAuthEntry) (hostauth.HostAuthEntry, bool, error) {
	var entry hostauth.HostAuthEntry
	if len(listed) > 1 {
		return entry, false, ErrCredentialConflict
	}
	known := len(listed) == 1
	if known {
		entry = listed[0]
	}
	x := currentPanel()
	x.mu.RLock()
	defer x.mu.RUnlock()
	for _, r := range x.rows {
		if !strings.EqualFold(r.Entry.Name, name) {
			continue
		}
		if r.multi || r.Entry.Name != name || (entry.AuthIndex != "" && r.Entry.AuthIndex != "" && entry.AuthIndex != r.Entry.AuthIndex) {
			return entry, false, ErrCredentialConflict
		}
		if !known || r.Entry.AuthIndex != "" {
			entry = r.Entry
		}
		known = true
	}
	if known && entry.Name != name {
		return entry, false, ErrCredentialConflict
	}
	return entry, known, nil
}

// Read only the target document. A known but unreadable account must not be
// overwritten with a clean login that drops the operator's settings.
func existingCredential(target hostauth.SaveReceipt, entry hostauth.HostAuthEntry, known bool) ([]byte, error) {
	if target.Path != "" {
		if entry.Path != "" && fileKey(filepath.FromSlash(entry.Path)) != fileKey(target.Path) {
			return nil, ErrCredentialConflict
		}
		raw, err := hostauth.ReadSavedAuth(target)
		if !known && errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return raw, err
	}
	if !known {
		return nil, nil
	}
	got, err := hostauth.GetAuthByIndexOnly(entry.AuthIndex)
	if err != nil || got.Name != target.Name || (got.AuthIndex != "" && got.AuthIndex != entry.AuthIndex) || len(got.JSON) == 0 {
		return nil, ErrCredentialConflict
	}
	return got.JSON, nil
}

// A lost acknowledgement is recoverable only with evidence of this exact
// write. Ignore key order and formatting, not token or numeric differences.
func sameDocument(a, b []byte) bool {
	decode := func(raw []byte) map[string]any {
		var doc map[string]any
		d := json.NewDecoder(bytes.NewReader(raw))
		d.UseNumber()
		if !json.Valid(raw) || d.Decode(&doc) != nil {
			return nil
		}
		return doc
	}
	left := decode(a)
	return left != nil && reflect.DeepEqual(left, decode(b))
}

// CodeArts prefers nested tokens over the flat export. An empty fresh auth
// object makes the normal merge retain only nested non-token settings instead
// of restoring a stale auth block. Flat identity fields belong to fresh too.
func mergeSavedCredential(cur []byte, acc *core.Account) []byte {
	fresh := acc.Raw
	if acc.Provider == core.ProviderCodeArts {
		var old, next map[string]json.RawMessage
		if json.Unmarshal(cur, &old) == nil && json.Unmarshal(fresh, &next) == nil && next != nil {
			for _, field := range []string{"user_id", "user_name", "domain_id"} {
				delete(old, field)
			}
			if old["auth"] != nil && (next["auth"] == nil || string(next["auth"]) == "null") {
				next["auth"] = json.RawMessage(`{}`)
				fresh, _ = json.Marshal(next)
			}
			cur, _ = json.Marshal(old)
		}
	}
	return MergePreservingManagedFields(cur, fresh)
}

// SaveManagedCredential is the shared import/OAuth commit path. Only confirmed
// saves may invalidate caches, clear backoff, or publish a panel receipt.
func SaveManagedCredential(name string, acc *core.Account, listed []hostauth.HostAuthEntry) (map[string]any, error) {
	if acc == nil || strings.TrimSpace(acc.UID) == "" || !filepath.IsLocal(name) || strings.ContainsAny(name, `/\:`) {
		return nil, ErrCredentialConflict
	}
	c := core.Dispatch(acc.Provider)
	if c == nil || ProviderForParse("", acc.Raw) != acc.Provider {
		return nil, ErrCredentialConflict
	}
	lock := credentialNameLock(name)
	lock.Lock()
	defer lock.Unlock()
	entry, known, err := credentialEntry(name, listed)
	if err != nil {
		return nil, err
	}
	key := string(acc.Provider) + "|" + acc.UID
	refresh := AuthRefreshLock(FirstNonEmptyLocal(entry.AuthIndex, key))
	refresh.Lock()
	defer refresh.Unlock()
	doc := hostauth.AuthDocLock(FirstNonEmptyLocal(entry.AuthIndex, name))
	doc.Lock()
	defer doc.Unlock()

	target := hostauth.SaveReceipt{Name: name}
	if dir := hostauth.CachedAuthDir(); dir != "" {
		target.Path = filepath.Join(dir, name)
	}
	cur, err := existingCredential(target, entry, known)
	if err != nil {
		return nil, ErrCredentialConflict
	}
	document := acc.Raw
	if cur != nil {
		// A filename alone cannot establish ownership, even for generic names.
		if ProviderForParse("", cur) != acc.Provider {
			return nil, ErrCredentialConflict
		}
		old, err := c.ParseCredential(cur)
		if err != nil || old == nil || old.UID != acc.UID || old.Provider != acc.Provider {
			return nil, ErrCredentialConflict
		}
		document = mergeSavedCredential(cur, acc)
	}
	fresh, err := c.ParseCredential(document)
	if err != nil || fresh == nil || fresh.UID != acc.UID || fresh.Provider != acc.Provider || ProviderForParse("", document) != acc.Provider {
		return nil, ErrCredentialConflict
	}
	receipt, err := hostauth.SaveAuthWithReceipt(name, document)
	if err != nil {
		if !errors.Is(err, hostauth.ErrSaveUnconfirmed) {
			return nil, err
		}
		written, readErr := existingCredential(target, entry, known)
		if readErr != nil || sameDocument(cur, document) || !sameDocument(written, document) {
			return nil, hostauth.ErrSaveUnconfirmed
		}
		receipt = target
	}
	Info.Invalidate(fresh)
	resp := PublishSavedAccount(receipt, fresh)
	idx, _ := resp["auth_index"].(string)
	ClearKnownRefreshFailures(name, entry.AuthIndex, idx, key)
	return resp, nil
}
