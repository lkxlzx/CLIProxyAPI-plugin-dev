package schedule

// feature/schedule: global smart-scheduling toggle + per-account token quota.
//
// The actual per-request routing is owned by CPA's native scheduler (priority /
// weight + 429 cooldown/failover). This toggle gates whether the plugin
// auto-rebalances those priority/weight values by credit-expiry and near-expiry
// balance (see internal/scheduling.go). State is in-process (process lifetime).

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
)

var (
	schedToggleMu    sync.Mutex // serialize persist, publish and cleanup, including retries
	schedEnabledFlag int32
	schedLoadOnce    sync.Once
	schedUnreadable  atomic.Bool
)

// loadPersistedSchedState restores the persisted toggle exactly once. Done lazily
// (not in init) because the host auth dir isn't resolvable until the host has
// loaded its auth files; init runs too early.
func loadPersistedSchedState() {
	schedLoadOnce.Do(func() {
		enabled, ok := internal.LoadSchedEnabled()
		if !ok {
			schedUnreadable.Store(true)
			return
		}
		if enabled {
			atomic.StoreInt32(&schedEnabledFlag, 1)
		}
	})
}

// SchedEnabled reports whether smart scheduling auto-rebalance is on.
func SchedEnabled() bool {
	loadPersistedSchedState()
	return atomic.LoadInt32(&schedEnabledFlag) == 1
}

// SchedEnabledKnown reports whether the persisted toggle was readable.
func SchedEnabledKnown() bool {
	loadPersistedSchedState()
	return !schedUnreadable.Load()
}

// init wires the global scheduling toggle into internal.ApplySmartSchedulingFor.
func init() { internal.SetSchedEnabledHook(SchedEnabled) }

// HandleSchedulingGet implements GET /plugins/scheduling.
func HandleSchedulingGet() internal.ManagementResponse {
	// Retry a failed initial read only on an explicit management GET. The
	// scheduler's hot path must not read the sidecar for every account.
	schedToggleMu.Lock()
	defer schedToggleMu.Unlock()
	loadPersistedSchedState()
	if schedUnreadable.Load() {
		if enabled, ok := internal.LoadSchedEnabled(); ok {
			if enabled {
				internal.InvalidateScheduling()
				atomic.StoreInt32(&schedEnabledFlag, 1)
			}
			schedUnreadable.Store(false)
		}
	}
	resp := map[string]any{"enabled": SchedEnabled()}
	if !SchedEnabledKnown() {
		resp["unknown"] = true
		resp["error"] = "scheduling state unreadable"
	}
	return internal.JSONResp(http.StatusOK, resp)
}

// HandleSchedulingSet implements POST /plugins/scheduling.
func HandleSchedulingSet(body []byte) internal.ManagementResponse {
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	_ = json.Unmarshal(body, &req)
	if req.Enabled == nil {
		return internal.JSONResp(http.StatusBadRequest, map[string]any{"ok": false, "error": "enabled (bool) is required"})
	}
	en := *req.Enabled
	schedToggleMu.Lock()
	defer schedToggleMu.Unlock()
	loadPersistedSchedState() // no late lazy load may overwrite this publication
	// Persist before publishing runtime state: a failed save must not change the
	// process toggle. If disabling, clear per-account scheduling only after the
	// persisted value is confirmed, and report cleanup failures separately.
	if err := internal.PersistSchedEnabled(en); err != nil {
		return internal.JSONResp(http.StatusBadGateway, map[string]any{"ok": false, "error": "persist scheduling failed: " + err.Error()})
	}
	schedUnreadable.Store(false)
	if en {
		if !SchedEnabled() {
			internal.InvalidateScheduling()
			atomic.StoreInt32(&schedEnabledFlag, 1)
		}
		return internal.JSONResp(http.StatusOK, map[string]any{"ok": true, "enabled": true})
	}
	atomic.StoreInt32(&schedEnabledFlag, 0)
	internal.InvalidateScheduling()
	cleanupErr := clearSchedulingFromAll()
	resp := map[string]any{"ok": true, "enabled": false}
	if cleanupErr != nil {
		resp["cleanup_error"] = cleanupErr.Error()
		resp["cleanup_failed"] = true
	}
	return internal.JSONResp(http.StatusOK, resp)
}

// HandleSchedulingCleanup retries only the per-account scheduling cleanup
// without changing the persisted toggle (used after a partial cleanup failure
// while disabling).
func HandleSchedulingCleanup() internal.ManagementResponse {
	schedToggleMu.Lock()
	defer schedToggleMu.Unlock()
	if SchedEnabled() {
		return internal.JSONResp(http.StatusConflict, map[string]any{"ok": false, "error": "scheduling is still enabled; disable it before cleanup"})
	}
	if err := clearSchedulingFromAll(); err != nil {
		return internal.JSONResp(http.StatusBadGateway, map[string]any{"ok": false, "cleanup_failed": true, "cleanup_error": err.Error()})
	}
	return internal.JSONResp(http.StatusOK, map[string]any{"ok": true, "cleanup_failed": false})
}

// clearSchedulingFromAll restores the PRE-WRITE priority/weight in every auth
// doc when smart scheduling is turned off. Restores from sched_prev_* backups.
// If an account had no explicit priority/weight before, the fields are REMOVED
// (CPA defaults: priority=0, weight=1). NOTE: never write weight=0 — CPA excludes
// weight<=0 from routing (requirePositiveWeight). It returns a cleanup error
// without undoing the persisted disable state.
func clearSchedulingFromAll() error {
	files, err := hostauth.ListAuthFiles()
	if err != nil {
		return fmt.Errorf("list auth files: %w", err)
	}
	var failed []string
	for _, f := range files {
		if err := hostauth.UpdateAuth(f.AuthIndex, func(doc map[string]json.RawMessage) (bool, error) {
			if _, isExport := doc["accounts"]; isExport {
				return false, nil
			}
			if _, managed := doc["sched_auto_priority"]; !managed {
				if _, m2 := doc["sched_auto_weight"]; !m2 {
					return false, nil
				}
			}
			restoreInt(doc, "priority", "sched_prev_priority")
			restoreInt(doc, "weight", "sched_prev_weight")
			delete(doc, "sched_auto_priority")
			delete(doc, "sched_auto_weight")
			delete(doc, "sched_prev_priority")
			delete(doc, "sched_prev_weight")
			return true, nil
		}); err != nil {
			failed = append(failed, f.AuthIndex+": "+err.Error())
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("cleanup failed for %d account(s): %s", len(failed), strings.Join(failed, "; "))
	}
	return nil
}

// restoreInt sets doc[key] from doc[backupKey] if present, else removes doc[key].
func restoreInt(doc map[string]json.RawMessage, key, backupKey string) {
	if v, ok := doc[backupKey]; ok {
		doc[key] = v
		return
	}
	delete(doc, key)
}
