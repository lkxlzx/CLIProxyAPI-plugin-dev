package internal

import (
	"crypto/rand"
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
	Key      string        `json:"row_key"`
	Index    string        `json:"auth_index"`
	ID       string        `json:"auth_id"`
	Name     string        `json:"name"`
	Provider core.Provider `json:"provider"`
	Region   string        `json:"region"`
	Nickname string        `json:"nickname,omitempty"`
	Masked   string        `json:"uid_masked,omitempty"`
	Expires  int64         `json:"token_expires_at,omitempty"`
	Disabled bool          `json:"disabled"`
	Status   string        `json:"status"`
	State    string        `json:"credential_state"`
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
}

func fileKey(name string) string {
	if runtime.GOOS == "windows" {
		return strings.ToLower(name)
	}
	return name
}

func rowFor(e hostauth.HostAuthEntry, key string, acc *core.Account) PanelRow {
	p := hostauth.ProviderOfEntry(e)
	if acc != nil {
		p = acc.Provider
	}
	b := AccountBase{Key: key, Index: e.AuthIndex, ID: e.ID, Name: e.Name, Provider: p, Region: ProviderRegion(p), Disabled: e.Disabled, Status: AcctStatus(e), State: "ready"}
	if b.ID == "" || filepath.IsAbs(b.ID) {
		b.ID = b.Name
	}
	r := PanelRow{Entry: e, Base: b}
	if acc == nil {
		r.Base.State = "pending_verify"
		return r
	}
	r.Base.Masked = shared.MaskUID(acc.UID)
	r.Base.Nickname = shared.FirstNonEmpty(acc.Nickname, r.Base.Masked, e.Name)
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
	view["auth_index"], view["auth_id"], view["name"] = b.Index, b.ID, b.Name
	view["provider"], view["region"] = string(b.Provider), b.Region
	view["disabled"], view["status"] = b.Disabled, b.Status
	if b.Nickname != "" {
		view["nickname"], view["uid_masked"] = b.Nickname, b.Masked
	}
	if b.Expires > 0 {
		view["token_expires_at"] = b.Expires
	}
}

func (r PanelRow) Load() (*core.Account, error) {
	if r.Base.Index == "" {
		return nil, ErrNoProvider
	}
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
	return accountFromDocument(e, got.JSON)
}

type PanelSnapshot struct {
	InstanceID string
	Revision   uint64
	Rows       []PanelRow
}

const accountHistoryLimit = 1024

type accountChange struct {
	Revision uint64       `json:"revision"`
	Op       string       `json:"op"`
	Account  *AccountBase `json:"account,omitempty"`
	Key      string       `json:"row_key,omitempty"`
	Index    string       `json:"auth_index,omitempty"`
	ID       string       `json:"auth_id,omitempty"`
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
	mu         sync.RWMutex
	instance   string
	rows       map[string]PanelRow
	revision   uint64
	history    []accountChange
	ready      bool
	refreshMu  sync.Mutex
	wake       chan struct{}
	rescan     atomic.Bool
	generation uint64 // includes metadata-only changes invisible to the UI cursor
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

func (x *accountIndex) put(r PanelRow) {
	x.generation++
	old, found := x.rows[r.Base.Key]
	x.rows[r.Base.Key] = r
	if !found || old.Base != r.Base {
		b := r.Base
		x.record(accountChange{Op: "upsert", Account: &b})
	}
}

func (x *accountIndex) remove(key string) {
	if r, ok := x.rows[key]; ok {
		x.generation++
		delete(x.rows, key)
		x.record(accountChange{Op: "remove", Key: key, Index: r.Base.Index, ID: r.Base.ID})
	}
}

func (x *accountIndex) snapshot() PanelSnapshot {
	x.mu.RLock()
	s := PanelSnapshot{InstanceID: x.instance, Revision: x.revision, Rows: make([]PanelRow, 0, len(x.rows))}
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
	if old, ok := x.rows[key]; ok && old.Base.Provider == acc.Provider && !old.multi {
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
	x.put(r)
	response := map[string]any{"account": r.Base, "auth_name": receipt.Name, "auth_index": e.AuthIndex, "instance_id": x.instance, "revision": x.revision}
	x.mu.Unlock()
	// Confirmation is coalesced with watcher notifications and never awaited
	// by the login request. Only the host can assign a usable auth_index.
	x.signal()
	return response
}
