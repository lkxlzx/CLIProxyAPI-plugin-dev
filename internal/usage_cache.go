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
}

func usageFlowKey(acc *core.Account, start, end string) string {
	return CreditKey(string(acc.Provider), acc.UID) + "|" + start + "|" + end
}

// CachedMergedCreditHistory returns MergedCreditHistory with a short TTL cache
// and single-flight so concurrent modal opens share one upstream walk.
func CachedMergedCreditHistory(acc *core.Account, start, end string) ([]UsageRow, string) {
	if acc == nil {
		return nil, "local"
	}
	key := usageFlowKey(acc, start, end)
	now := time.Now()

	usageFlowMu.Lock()
	if e, ok := usageFlowCache[key]; ok && e.fetched && now.Sub(e.at) < usageFlowTTL {
		rows, src := e.rows, e.source
		usageFlowMu.Unlock()
		return rows, src
	}
	if call, ok := usageFlowSF[key]; ok {
		usageFlowMu.Unlock()
		<-call.done
		return call.rows, call.src
	}
	call := &usageFlowCall{done: make(chan struct{})}
	usageFlowSF[key] = call
	usageFlowMu.Unlock()

	rows, src := MergedCreditHistory(acc, start, end)

	usageFlowMu.Lock()
	call.rows, call.src = rows, src
	usageFlowCache[key] = usageFlowEntry{rows: rows, source: src, at: time.Now(), fetched: true}
	delete(usageFlowSF, key)
	close(call.done)
	usageFlowMu.Unlock()
	return rows, src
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
