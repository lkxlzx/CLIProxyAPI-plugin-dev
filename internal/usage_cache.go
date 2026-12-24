package internal

// usage_cache.go: short-TTL result cache + single-flight for the merged credit
// flow. The detail modal re-opens on every 2.5s poll, and each call used to
// walk the official get-user-request-usage ledger (up to 20 pages) plus a
// foreground credit refresh — hammering the upstream and stalling the modal.
// This cache coalesces concurrent callers and serves a recent snapshot.

import (
	"sync"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
)

const usageFlowTTL = 30 * time.Second

type usageFlowEntry struct {
	rows    []UsageRow
	source  string
	meta    map[string]any
	at      time.Time
	fetched bool
}

var (
	usageFlowMu    sync.Mutex
	usageFlowCache = map[string]usageFlowEntry{}
	usageFlowSF    = map[string]*usageFlowCall{}
)

type usageFlowCall struct {
	done chan struct{}
	rows []UsageRow
	src  string
	meta map[string]any
}

func usageFlowKey(acc *core.Account, start, end string) string {
	return CreditKey(string(acc.Provider), acc.UID) + "|" + start + "|" + end
}

// CachedMergedCreditHistory returns MergedCreditHistory with a short TTL cache
// and single-flight so concurrent modal opens share one upstream walk.
func CachedMergedCreditHistory(acc *core.Account, start, end string) ([]UsageRow, string) {
	rows, src, _ := CachedMergedCreditHistoryDetailed(acc, start, end)
	return rows, src
}

// CachedMergedCreditHistoryDetailed returns rows, source label and per-source
// metadata from the same cached snapshot. Metadata is copied so callers cannot
// mutate a shared cache entry.
func CachedMergedCreditHistoryDetailed(acc *core.Account, start, end string) ([]UsageRow, string, map[string]any) {
	if acc == nil {
		return nil, "local", map[string]any{}
	}
	key := usageFlowKey(acc, start, end)
	now := time.Now()

	usageFlowMu.Lock()
	if e, ok := usageFlowCache[key]; ok && e.fetched && now.Sub(e.at) < usageFlowTTL {
		rows, src, meta := e.rows, e.source, cloneUsageMeta(e.meta)
		usageFlowMu.Unlock()
		return rows, src, meta
	}
	if call, ok := usageFlowSF[key]; ok {
		usageFlowMu.Unlock()
		<-call.done
		return call.rows, call.src, cloneUsageMeta(call.meta)
	}
	call := &usageFlowCall{done: make(chan struct{})}
	usageFlowSF[key] = call
	usageFlowMu.Unlock()

	rows, src, meta := MergedCreditHistoryDetailed(acc, start, end)

	usageFlowMu.Lock()
	call.rows, call.src, call.meta = rows, src, meta
	usageFlowCache[key] = usageFlowEntry{rows: rows, source: src, meta: meta, at: time.Now(), fetched: true}
	delete(usageFlowSF, key)
	close(call.done)
	usageFlowMu.Unlock()
	return rows, src, cloneUsageMeta(meta)
}

func cloneUsageMeta(in map[string]any) map[string]any {
	if in == nil {
		return map[string]any{}
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// InvalidateUsageFlowCache drops the cached merged flow for one account (or
// all accounts when acc is nil) so the next read re-walks the official ledger.
func InvalidateUsageFlowCache(acc *core.Account) {
	usageFlowMu.Lock()
	defer usageFlowMu.Unlock()
	if acc == nil {
		usageFlowCache = map[string]usageFlowEntry{}
		return
	}
	prefix := CreditKey(string(acc.Provider), acc.UID) + "|"
	for k := range usageFlowCache {
		if len(k) >= len(prefix) && k[:len(prefix)] == prefix {
			delete(usageFlowCache, k)
		}
	}
}
