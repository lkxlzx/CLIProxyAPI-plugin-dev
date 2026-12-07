package schedule

// feature/schedule: global smart-scheduling toggle + per-account token quota.
//
// The actual per-request routing is owned by CPA's native scheduler (priority /
// weight + 429 cooldown/failover). This toggle gates whether the plugin
// auto-rebalances those priority/weight values by credit-expiry and near-expiry
// balance (see internal/scheduling.go). State is in-process (process lifetime).

import (
	"encoding/json"
	"net/http"
	"sync"
	"sync/atomic"

	"github.com/lkxlzx/workbuddy-plugin/v3/hostauth"
	"github.com/lkxlzx/workbuddy-plugin/v3/internal"
)

var (
	schedEnabledFlag int32
	schedLoadOnce    sync.Once
)

// loadPersistedSchedState restores the persisted toggle exactly once. Done lazily
// (not in init) because the host auth dir isn't resolvable until the host has
// loaded its auth files; init runs too early.
func loadPersistedSchedState() {
	schedLoadOnce.Do(func() {
		if internal.LoadSchedEnabled() {
			atomic.StoreInt32(&schedEnabledFlag, 1)
		}
	})
}

// SchedEnabled reports whether smart scheduling auto-rebalance is on.
func SchedEnabled() bool {
	loadPersistedSchedState()
	return atomic.LoadInt32(&schedEnabledFlag) == 1
}

// init wires the global scheduling toggle into internal.ApplySmartSchedulingFor.
func init() { internal.SetSchedEnabledHook(SchedEnabled) }

// HandleSchedulingGet implements GET /plugins/scheduling.
func HandleSchedulingGet() internal.ManagementResponse {
	return internal.JSONResp(http.StatusOK, map[string]any{"enabled": SchedEnabled()})
}

// HandleSchedulingSet implements POST /plugins/scheduling.
func HandleSchedulingSet(body []byte) internal.ManagementResponse {
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	_ = json.Unmarshal(body, &req)
	en := false
	if req.Enabled != nil {
		en = *req.Enabled
	}
	if en {
		atomic.StoreInt32(&schedEnabledFlag, 1)
	} else {
		atomic.StoreInt32(&schedEnabledFlag, 0)
		clearSchedulingFromAll()
	}
	internal.PersistSchedEnabled(en) // survive plugin reload
	return internal.JSONResp(http.StatusOK, map[string]any{"enabled": en})
}

// clearSchedulingFromAll restores the PRE-WRITE priority/weight in every auth
// doc when smart scheduling is turned off. Restores from sched_prev_* backups.
// If an account had no explicit priority/weight before, the fields are REMOVED
// (CPA defaults: priority=0, weight=1). NOTE: never write weight=0 — CPA excludes
// weight<=0 from routing (requirePositiveWeight).
func clearSchedulingFromAll() {
	files, err := hostauth.ListAuthFiles()
	if err != nil {
		return
	}
	for _, f := range files {
		_ = hostauth.UpdateAuth(f.AuthIndex, func(doc map[string]json.RawMessage) (bool, error) {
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
		})
	}
}

// restoreInt sets doc[key] from doc[backupKey] if present, else removes doc[key].
func restoreInt(doc map[string]json.RawMessage, key, backupKey string) {
	if v, ok := doc[backupKey]; ok {
		doc[key] = v
		return
	}
	delete(doc, key)
}
