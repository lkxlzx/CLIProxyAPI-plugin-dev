package activity

// uihooks.go: wires the dashboard summary hooks (auto-claim enabled count and
// pending growth-task total) into internal/uiderive.go. The hooks live here
// because this package owns the auto-claim state file and the growth cache,
// and internal must not import feature packages.

import (
	"encoding/json"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
)

func init() {
	internal.AutoClaimEnabledCountFunc = autoClaimEnabledCount
	internal.GrowthTodoCountFunc = growthTodoCount
	// Event-driven refresh hook: when a model request hits an account, drop its
	// cached growth/task summary so the next panel poll re-fetches live state.
	internal.SetAccountRefreshHook(invalidateGrowthCache)
}

// invalidateGrowthCache drops the cached growth response for one auth index.
func invalidateGrowthCache(authIndex string) {
	if authIndex == "" {
		return
	}
	growthCacheMu.Lock()
	delete(growthCache, authIndex)
	growthCacheGen[authIndex]++
	growthCacheMu.Unlock()
}

// autoClaimEnabledCount returns how many of the given (non-disabled, currently
// listed) accounts have automatic claiming enabled in the persisted state.
func autoClaimEnabledCount(authIndexes []string) int {
	pluginStateMu.Lock()
	defer pluginStateMu.Unlock()
	st := loadPluginState()
	n := 0
	for _, idx := range authIndexes {
		if cfg, ok := st.AutoClaim[idx]; ok && cfg.Enabled {
			n++
		}
	}
	return n
}

// growthTodoCount sums the claimable-task counts from the cached growth
// summaries (no upstream calls). growthCache is protected by growthCacheMu.
func growthTodoCount() int {
	growthCacheMu.Lock()
	defer growthCacheMu.Unlock()
	type growthBody struct {
		Summary struct {
			TaskAvail struct {
				Claim int `json:"claim"`
			} `json:"task_avail"`
		} `json:"summary"`
	}
	total := 0
	seen := map[string]bool{}
	for _, ce := range growthCache {
		if ce.uid != "" {
			key := string(ce.provider) + "|" + ce.uid
			if seen[key] {
				continue
			}
			seen[key] = true
		}
		var body growthBody
		if json.Unmarshal(ce.body, &body) == nil {
			total += body.Summary.TaskAvail.Claim
		}
	}
	return total
}
