package internal

// request_status.go: keeps the last executor outcome per credential. The host's
// auth entry exposes lifetime counters, not the latest request's result, so the
// plugin records its own success/failure signal for the "可用状态" column.
// Ported from V2 request_status.go.

import (
	"crypto/sha256"
	"sync"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

type PluginRequestStatus struct {
	Time       time.Time
	Status     string
	HTTPStatus int
	Message    string
	owner      [sha256.Size]byte // private, used only to reconcile results predating the first panel scan
}

var (
	reqStatusMu sync.RWMutex
	reqStatuses = map[string]PluginRequestStatus{}
)

// maxReqStatusEntries bounds the reqStatuses map. Each entry records the LATEST
// outcome, so it must never expire by time (a quiet account would lose its
// status). Instead we cap by count with LRU eviction (V3 #23).
const maxReqStatusEntries = 512

// Hold the panel read lock through publication so replacement cannot occur
// between the ownership check and the status write. Requests can also finish
// before the first panel snapshot has been populated.
func recordOwnedStatus(acc *core.Account, index, id, version, status string, code int, message string, inspection bool) {
	x := currentPanel()
	x.mu.RLock()
	defer x.mu.RUnlock()
	if acc != nil {
		found := false
		for _, r := range x.rows {
			if r.Base.Index != index {
				continue
			}
			if found || !r.matches(acc) || (version != "" && r.Base.IdentityVersion != version) {
				return
			}
			found = true
		}
		if !found && (x.ready || version != "") {
			return
		}
	}
	recordRequestStatus(acc, index, id, status, code, message)
	if inspection {
		RecordAccountCheck(index)
	}
}

// RecordAccountRequestStatus ignores a late executor result from a replaced account.
func RecordAccountRequestStatus(acc *core.Account, index, id, status string, code int, message string) {
	recordOwnedStatus(acc, index, id, "", status, code, message, false)
}

// RecordAccountInspection publishes an explicit test's result and completion time
// for the same panel generation that started it.
func RecordAccountInspection(acc *core.Account, index, id, version, status string, code int, message string) {
	recordOwnedStatus(acc, index, id, version, status, code, message, true)
}

// Called while holding the panel write lock, before publishing a new owner.
func clearAccountStatus(b AccountBase) {
	reqStatusMu.Lock()
	for _, key := range []string{b.Index, b.ID} {
		delete(reqStatuses, "index:"+key)
		delete(reqStatuses, "id:"+key)
	}
	reqStatusMu.Unlock()
	accountCheckMu.Lock()
	delete(accountChecks, b.Index)
	accountCheckMu.Unlock()
}

// RecordRequestStatus stores the latest outcome keyed by auth_index (and auth_id
// when known).
func RecordRequestStatus(authIndex, authID, status string, httpStatus int, message string) {
	recordRequestStatus(nil, authIndex, authID, status, httpStatus, message)
}

func recordRequestStatus(acc *core.Account, authIndex, authID, status string, httpStatus int, message string) {
	authIndex = shared.Str(authIndex)
	authID = shared.Str(authID)
	entry := PluginRequestStatus{
		Time: time.Now(), Status: status, HTTPStatus: httpStatus,
		Message: shared.Truncate(shared.RedactSecrets(message), 200),
		owner:   panelIdentity(acc),
	}
	reqStatusMu.Lock()
	// Cap by count with LRU eviction (drop the oldest entry beyond the bound).
	if len(reqStatuses) >= maxReqStatusEntries {
		oldest := ""
		var oldestT time.Time
		for k, e := range reqStatuses {
			if oldest == "" || e.Time.Before(oldestT) {
				oldest, oldestT = k, e.Time
			}
		}
		if oldest != "" {
			delete(reqStatuses, oldest)
		}
	}
	// The executor's AuthID may be either the auth_index or the auth record ID;
	// store under both namespaces so lookup by either key resolves.
	if authIndex != "" {
		reqStatuses["index:"+authIndex] = entry
		reqStatuses["id:"+authIndex] = entry
	}
	if authID != "" {
		reqStatuses["id:"+authID] = entry
		reqStatuses["index:"+authID] = entry
	}
	reqStatusMu.Unlock()
}

var (
	accountCheckMu sync.RWMutex
	accountChecks  = map[string]time.Time{}
)

// RecordAccountCheck stores the last explicit credential-check time for an
// account (model test / manual check). It is intentionally separate from
// request status: a normal routed request is not an inspection.
func RecordAccountCheck(authIndex string) {
	authIndex = shared.Str(authIndex)
	if authIndex == "" {
		return
	}
	accountCheckMu.Lock()
	accountChecks[authIndex] = time.Now()
	accountCheckMu.Unlock()
}

// LastAccountCheck returns the last explicit check time, if any.
func LastAccountCheck(authIndex string) (time.Time, bool) {
	authIndex = shared.Str(authIndex)
	if authIndex == "" {
		return time.Time{}, false
	}
	accountCheckMu.RLock()
	t, ok := accountChecks[authIndex]
	accountCheckMu.RUnlock()
	return t, ok
}

// LookupRequestStatus returns the latest outcome for an auth_index/auth_id.
func LookupRequestStatus(authIndex, authID string) (PluginRequestStatus, bool) {
	reqStatusMu.RLock()
	defer reqStatusMu.RUnlock()
	if s := shared.Str(authIndex); s != "" {
		if e, ok := reqStatuses["index:"+s]; ok {
			return e, true
		}
	}
	if s := shared.Str(authID); s != "" {
		if e, ok := reqStatuses["id:"+s]; ok {
			return e, true
		}
	}
	return PluginRequestStatus{}, false
}
