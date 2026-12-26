package internal

import (
	"slices"
	"sync"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
)

const usageFlowTTL = 30 * time.Second

type usageFlowWindow struct{ account, start, end string }

type usageFlowEntry struct {
	rows    []UsageRow
	source  string
	meta    map[string]any
	at      time.Time
	fetched bool
}

var (
	usageFlowMu    sync.Mutex
	usageFlowCache = map[usageFlowWindow]usageFlowEntry{}
	usageFlowSF    = map[usageFlowWindow]*usageFlowCall{}
)

// The registered pointer is the generation token. Invalidation detaches all
// windows for an account without keeping a permanent counter per account.
type usageFlowCall struct{ done chan struct{} }

func usageFlowKey(acc *core.Account, start, end string) usageFlowWindow {
	return usageFlowWindow{CreditKey(string(acc.Provider), acc.UID), start, end}
}

func CachedMergedCreditHistory(acc *core.Account, start, end string) ([]UsageRow, string) {
	rows, src, _ := CachedMergedCreditHistoryDetailed(acc, start, end)
	return rows, src
}

// CachedMergedCreditHistoryDetailed returns independent copies of a single
// immutable snapshot, including a non-nil empty list for a valid empty window.
func CachedMergedCreditHistoryDetailed(acc *core.Account, start, end string) ([]UsageRow, string, map[string]any) {
	if acc == nil {
		return nil, "local", map[string]any{}
	}
	return cachedUsageFlow(acc, start, end, func() ([]UsageRow, string, map[string]any) {
		return MergedCreditHistoryDetailed(acc, start, end)
	})
}

func cachedUsageFlow(acc *core.Account, start, end string, load func() ([]UsageRow, string, map[string]any)) ([]UsageRow, string, map[string]any) {
	key := usageFlowKey(acc, start, end)
	if key.account == "" {
		return load()
	}
	for {
		usageFlowMu.Lock()
		if e, ok := usageFlowCache[key]; ok && e.fetched && time.Since(e.at) < usageFlowTTL {
			usageFlowMu.Unlock()
			return slices.Clone(e.rows), e.source, cloneUsageMeta(e.meta)
		}
		if call := usageFlowSF[key]; call != nil {
			usageFlowMu.Unlock()
			<-call.done
			// Re-check the generation after waking; an invalidation may have
			// happened even after a successful publication.
			continue
		}
		call := &usageFlowCall{done: make(chan struct{})}
		usageFlowSF[key] = call
		usageFlowMu.Unlock()

		var entry usageFlowEntry
		defer func() {
			usageFlowMu.Lock()
			defer usageFlowMu.Unlock()
			if usageFlowSF[key] != call {
				return
			}
			if entry.fetched {
				usageFlowCache[key] = entry
			}
			delete(usageFlowSF, key)
			close(call.done)
		}()
		rows, src, meta := load()
		entry = usageFlowEntry{rows: rows, source: src, meta: meta, at: time.Now(), fetched: true}
		return slices.Clone(rows), src, cloneUsageMeta(meta)
	}
}

func cloneUsageMeta(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// InvalidateUsageFlowCache removes every window for one account (nil: all).
// Wake waiters immediately; an old leader may finish for its original caller
// but no longer owns a cache slot or the replacement flight's registration.
func InvalidateUsageFlowCache(acc *core.Account) {
	usageFlowMu.Lock()
	defer usageFlowMu.Unlock()
	matches := func(k usageFlowWindow) bool {
		return acc == nil || k.account == CreditKey(string(acc.Provider), acc.UID)
	}
	for k := range usageFlowCache {
		if matches(k) {
			delete(usageFlowCache, k)
		}
	}
	for k, call := range usageFlowSF {
		if matches(k) {
			delete(usageFlowSF, k)
			close(call.done)
		}
	}
}
