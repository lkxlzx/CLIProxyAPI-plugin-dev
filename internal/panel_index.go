package internal

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// AccountBase is the entire allowlist for save receipts and change history.
// Never retain a core.Account, credential bytes or a physical path in either.
type AccountBase struct {
	Key             string        `json:"row_key"`
	IdentityVersion string        `json:"identity_version"`
	Index           string        `json:"auth_index"`
	ID              string        `json:"auth_id"`
	Name            string        `json:"name"`
	Provider        core.Provider `json:"provider"`
	Region          string        `json:"region"`
	Product         string        `json:"product,omitempty"`
	Nickname        string        `json:"nickname,omitempty"`
	Masked          string        `json:"uid_masked,omitempty"`
	Expires         int64         `json:"token_expires_at,omitempty"`
	Disabled        bool          `json:"disabled"`
	Status          string        `json:"status"`
	State           string        `json:"credential_state"`
}

// PanelRow contains only metadata. Rich views acquire their own short-lived
// credential instead of handing an incomplete account to the info engine.
type PanelRow struct {
	Entry            hostauth.HostAuthEntry
	Base             AccountBase
	Domain, Proxy    string
	Priority, Weight int64
	modified         time.Time
	verifyUntil      time.Time
	size             int64
	multi            bool
	reload           bool // UI edit changed cached metadata, even on a virtual account
	identity         [sha256.Size]byte
}

// The fingerprint is private comparison metadata, never a client identifier.
// Expose a random generation instead so replacements (even A -> B -> A)
// invalidate late responses without publishing a stable hash of the UID.
func panelIdentity(acc *core.Account) [sha256.Size]byte {
	if acc == nil || acc.Provider == "" || strings.TrimSpace(acc.UID) == "" {
		return [sha256.Size]byte{}
	}
	return sha256.Sum256([]byte(string(acc.Provider) + "\x00" + acc.UID))
}

func (r PanelRow) matches(acc *core.Account) bool {
	return r.identity != [sha256.Size]byte{} && r.identity == panelIdentity(acc)
}

// PanelIdentityVersion labels detail data only when the loaded account agrees
// with one unambiguous, verified row. It never looks up credentials or does I/O.
func PanelIdentityVersion(index string, acc *core.Account) string {
	if index == "" || acc == nil {
		return ""
	}
	x := currentPanel()
	x.mu.RLock()
	defer x.mu.RUnlock()
	var version string
	for _, r := range x.rows {
		if r.Base.Index != index {
			continue
		}
		if version != "" || r.Base.State != "ready" || !r.matches(acc) {
			return ""
		}
		version = r.Base.IdentityVersion
	}
	return version
}

// UpdatePanelAuth compares the optional UI generation with the credential
// read inside the same document lock used for the mutation and save.
func UpdatePanelAuth(index, version string, edit func(map[string]json.RawMessage) (bool, error)) error {
	return hostauth.UpdateAuth(index, func(doc map[string]json.RawMessage) (bool, error) {
		if version != "" && !matchesPanelDocument(index, version, doc) {
			return false, errPanelIdentity
		}
		return edit(doc)
	})
}

// matchesPanelDocument verifies both the opaque generation and the actual
// credential read by UpdateAuth. A watcher may not have observed replacement yet.
func matchesPanelDocument(index, version string, doc map[string]json.RawMessage) bool {
	if index == "" || version == "" {
		return false
	}
	x := currentPanel()
	x.mu.RLock()
	var row PanelRow
	for _, r := range x.rows {
		if r.Base.Index == index && r.Base.IdentityVersion == version && r.Base.State == "ready" {
			row = r
			break
		}
	}
	x.mu.RUnlock()
	if row.Base.Index == "" {
		return false
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return false
	}
	acc, err := accountFromDocument(row.Entry, raw)
	return err == nil && PanelIdentityVersion(index, acc) == version
}

func fileKey(name string) string {
	if runtime.GOOS == "windows" {
		return strings.ToLower(name)
	}
	return name
}

// PanelAuthID keeps the same public identifier across list, detail and quota views.
func PanelAuthID(e hostauth.HostAuthEntry) string {
	if e.ID == "" || filepath.IsAbs(e.ID) {
		return e.Name
	}
	return e.ID
}

// PanelDocumentVersion checks the same bytes that supplied the quota counters.
func PanelDocumentVersion(e hostauth.HostAuthEntry, raw []byte) string {
	acc, err := accountFromDocument(e, raw)
	if err != nil {
		return ""
	}
	return PanelIdentityVersion(e.AuthIndex, acc)
}

func rowFor(e hostauth.HostAuthEntry, key string, acc *core.Account) PanelRow {
	p := hostauth.ProviderOfEntry(e)
	if acc != nil {
		p = acc.Provider
	}
	b := AccountBase{Key: key, Index: e.AuthIndex, ID: PanelAuthID(e), Name: e.Name, Provider: p, Region: ProviderRegion(p), Disabled: e.Disabled, Status: AcctStatus(e), State: "ready"}
	r := PanelRow{Entry: e, Base: b}
	if acc == nil {
		r.Base.State = "pending_verify"
		return r
	}
	r.identity = panelIdentity(acc)
	if acc.Provider == core.ProviderWBCN || acc.Provider == core.ProviderWBIntl {
		r.Base.Product = shared.Str(acc.Fields["product"])
	}
	r.Base.Masked = shared.MaskUID(acc.UID)
	nickname := acc.Nickname
	if strings.TrimSpace(nickname) == strings.TrimSpace(acc.UID) {
		// Credential parsers use the raw UID as a missing nickname fallback.
		nickname = ""
	}
	r.Base.Nickname = shared.FirstNonEmpty(nickname, r.Base.Masked, e.Name)
	r.Base.Expires = TokenExpiresAt(acc)
	if b.Index == "" {
		r.Base.State = "pending_index"
	}
	r.Domain, r.Proxy = acc.Domain, acc.ProxyURL
	r.Priority = int64(shared.ToInt(acc.Fields["priority"]))
	r.Weight = int64(shared.ToInt(acc.Fields["weight"]))
	return r
}

// ApplyBase keeps list, status and delta membership on the same revision,
// even when a credential is still waiting for its CPA index.
func (r PanelRow) ApplyBase(view map[string]any) {
	b := r.Base
	view["row_key"], view["credential_state"] = b.Key, b.State
	view["identity_version"] = b.IdentityVersion
	view["auth_index"], view["auth_id"], view["name"] = b.Index, b.ID, b.Name
	view["provider"], view["region"] = string(b.Provider), b.Region
	view["disabled"], view["status"] = b.Disabled, b.Status
	if _, loaded := view["product"]; !loaded && b.Product != "" {
		view["product"] = b.Product
	}
	if b.Nickname != "" {
		view["nickname"], view["uid_masked"] = b.Nickname, b.Masked
	}
	if b.Expires > 0 {
		view["token_expires_at"] = b.Expires
	}
}

var errPanelIdentity = errors.New("panel account identity changed or unverified")

func (r PanelRow) Load() (*core.Account, error) {
	if r.Base.Index == "" {
		return nil, ErrNoProvider
	}
	if r.Base.State != "ready" {
		return nil, errPanelIdentity
	}
	acc, err := r.loadCredential()
	if err != nil {
		return nil, err
	}
	if !r.matches(acc) {
		return nil, errPanelIdentity
	}
	return acc, nil
}

func (r PanelRow) loadCredential() (*core.Account, error) {
	if !r.multi && r.Entry.Path != "" {
		if data, err := hostauth.ReadSavedAuth(hostauth.SaveReceipt{Name: r.Base.Name, Path: r.Entry.Path}); err == nil {
			return accountFromDocument(r.Entry, data)
		}
	}
	return loadManagedAccount(r.Entry)
}

// Never fall back to scanning unrelated credentials for a CPA-assigned ID.
func loadManagedAccount(e hostauth.HostAuthEntry) (*core.Account, error) {
	got, err := hostauth.GetAuthByIndexOnly(e.AuthIndex)
	if err != nil {
		return nil, err
	}
	if got.AuthIndex != "" && got.AuthIndex != e.AuthIndex {
		return nil, errPanelIdentity
	}
	return accountFromDocument(e, got.JSON)
}

type PanelSnapshot struct {
	InstanceID  string
	Revision    uint64
	Rows        []PanelRow
	Stale       bool
	LastSuccess time.Time
}

const accountHistoryLimit = 1024

type accountChange struct {
	Revision        uint64       `json:"revision"`
	Op              string       `json:"op"`
	Account         *AccountBase `json:"account,omitempty"`
	Key             string       `json:"row_key,omitempty"`
	IdentityVersion string       `json:"identity_version,omitempty"`
	Index           string       `json:"auth_index,omitempty"`
	ID              string       `json:"auth_id,omitempty"`
}

type AccountDelta struct {
	InstanceID string          `json:"instance_id"`
	From       uint64          `json:"from_revision"`
	Revision   uint64          `json:"revision"`
	Changed    bool            `json:"changed"`
	Reset      bool            `json:"reset_required"`
	Changes    []accountChange `json:"changes"`
}

type accountIndex struct {
	mu          sync.RWMutex
	instance    string
	rows        map[string]PanelRow
	revision    uint64
	history     []accountChange
	ready       bool
	lastSuccess time.Time
	stale       bool
	refreshMu   sync.Mutex
	wake        chan struct{}
	rescan      atomic.Bool
	generation  uint64 // includes metadata-only changes invisible to the UI cursor
}

func newAccountIndex() *accountIndex {
	return &accountIndex{instance: rand.Text(), rows: make(map[string]PanelRow), wake: make(chan struct{}, 1)}
}

// All writers commit changes under mu. File I/O and CPA calls happen before it.
func (x *accountIndex) record(c accountChange) {
	x.revision++
	c.Revision = x.revision
	x.history = append(x.history, c)
	if len(x.history) > accountHistoryLimit {
		x.history = x.history[1:]
	}
}

// A filename gains or loses an index suffix as CPA splits or collapses
// virtual rows. A pending basename may follow one verified match, never two.
func carryPanelVersions(old, next map[string]PanelRow) {
	matches := make(map[string]string)
	for key, r := range next {
		if _, known := old[key]; known || r.Base.Index == "" || r.identity == [sha256.Size]byte{} {
			continue
		}
		from := fileKey(r.Base.Name)
		if !r.multi {
			from += "/" + r.Base.Index
		}
		prev, ok := old[from]
		if !ok || prev.identity != r.identity || (prev.Base.Index != "" && prev.Base.Index != r.Base.Index) {
			continue
		}
		if _, duplicate := matches[from]; duplicate {
			matches[from] = ""
		} else {
			matches[from] = key
		}
	}
	for from, key := range matches {
		if key != "" {
			r := next[key]
			r.Base.IdentityVersion = old[from].Base.IdentityVersion
			next[key] = r
		}
	}
}

func (x *accountIndex) put(r PanelRow) AccountBase {
	x.generation++
	old, found := x.rows[r.Base.Key]
	if found && old.identity == r.identity && old.Base.Provider == r.Base.Provider {
		r.Base.IdentityVersion = old.Base.IdentityVersion
	} else if found || r.Base.IdentityVersion == "" {
		// Only a new, unambiguously promoted key can arrive pre-versioned.
		r.Base.IdentityVersion = rand.Text()
	}
	if found && (old.Base.IdentityVersion != r.Base.IdentityVersion || old.Base.Index != r.Base.Index || old.Base.ID != r.Base.ID) {
		clearAccountStatus(old.Base)
	}
	if !found {
		// The executor can finish before the first panel scan. Keep a result
		// for this owner only. Legacy unowned records remain compatible.
		if previous, ok := LookupRequestStatus(r.Base.Index, r.Base.ID); ok && previous.owner != [sha256.Size]byte{} && previous.owner != r.identity {
			clearAccountStatus(r.Base)
		}
	}
	x.rows[r.Base.Key] = r
	if !found || old.Base != r.Base {
		b := r.Base
		x.record(accountChange{Op: "upsert", Account: &b})
	}
	return r.Base
}

func (x *accountIndex) remove(key string) {
	if r, ok := x.rows[key]; ok {
		x.generation++
		clearAccountStatus(r.Base)
		delete(x.rows, key)
		x.record(accountChange{Op: "remove", Key: key, Index: r.Base.Index, ID: r.Base.ID, IdentityVersion: r.Base.IdentityVersion})
	}
}

func (x *accountIndex) snapshot() PanelSnapshot {
	x.mu.RLock()
	s := PanelSnapshot{InstanceID: x.instance, Revision: x.revision, Rows: make([]PanelRow, 0, len(x.rows)), Stale: x.stale, LastSuccess: x.lastSuccess}
	for _, row := range x.rows {
		s.Rows = append(s.Rows, row)
	}
	x.mu.RUnlock()
	sort.Slice(s.Rows, func(i, j int) bool { return s.Rows[i].Base.Key < s.Rows[j].Base.Key })
	return s
}

func (x *accountIndex) changes(instance string, since uint64) AccountDelta {
	x.mu.RLock()
	defer x.mu.RUnlock()
	d := AccountDelta{InstanceID: x.instance, From: since, Revision: x.revision, Changes: []accountChange{}}
	if instance != x.instance || since > x.revision || x.revision-since > uint64(len(x.history)) {
		d.Reset = true
		return d
	}
	if since != x.revision {
		d.Changed = true
		d.Changes = append(d.Changes, x.history[len(x.history)-int(x.revision-since):]...)
	}
	return d
}

func PanelChanges(instance string, since uint64) AccountDelta {
	return currentPanel().changes(instance, since)
}

func KnownAccountEntry(name string) (hostauth.HostAuthEntry, bool) {
	x := currentPanel()
	x.mu.RLock()
	defer x.mu.RUnlock()
	r, ok := x.rows[fileKey(name)]
	return r.Entry, ok && !r.multi
}

func PublishSavedAccount(receipt hostauth.SaveReceipt, acc *core.Account) map[string]any {
	return currentPanel().publish(receipt, acc)
}

func (x *accountIndex) publish(receipt hostauth.SaveReceipt, acc *core.Account) map[string]any {
	key := fileKey(receipt.Name)
	data, err := hostauth.ReadSavedAuth(receipt)
	e := hostauth.HostAuthEntry{ID: receipt.Name, Name: receipt.Name, Path: receipt.Path, Provider: string(acc.Provider)}
	parsed, valid := acc, false
	if err == nil {
		if a, perr := accountFromDocument(e, data); perr == nil && a != nil && a.Provider == acc.Provider && a.UID == acc.UID {
			parsed, valid = a, true
		}
	}
	x.mu.Lock()
	if old, ok := x.rows[key]; ok && !old.multi && old.matches(acc) {
		e = old.Entry
		if receipt.Path != "" {
			e.Path = receipt.Path
		}
	} else {
		e.Disabled = shared.Truthy(parsed.Fields["disabled"])
	}
	r := rowFor(e, key, parsed)
	if !valid {
		r.Base.State = "pending_verify"
		r.verifyUntil = time.Now().Add(time.Minute)
	}
	base := x.put(r)
	response := map[string]any{"account": base, "identity_version": base.IdentityVersion, "auth_name": receipt.Name, "auth_index": e.AuthIndex, "instance_id": x.instance, "revision": x.revision}
	x.mu.Unlock()
	// Confirmation is coalesced with watcher notifications and never awaited
	// by the login request. Only the host can assign a usable auth_index.
	x.signal()
	return response
}
