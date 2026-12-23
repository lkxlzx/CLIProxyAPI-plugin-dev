package internal

import (
	"testing"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
)

// The merged flow cache must serve repeated reads without re-walking upstream
// and must drop the entry when invalidated.
func TestUsageFlowCacheHitAndInvalidate(t *testing.T) {
	acc := &core.Account{Provider: core.ProviderCodeArts, UID: "usage-cache-fixture"}
	start, end := "2026-12-17 00:00:00", "2026-12-23 23:59:59"
	InvalidateUsageFlowCache(acc)
	rows1, src1 := CachedMergedCreditHistory(acc, start, end)
	if src1 != "local" {
		t.Fatalf("source = %q want local", src1)
	}
	key := usageFlowKey(acc, start, end)
	usageFlowMu.Lock()
	e, ok := usageFlowCache[key]
	usageFlowMu.Unlock()
	if !ok || !e.fetched {
		t.Fatalf("cache entry missing after first read")
	}
	if e.at.IsZero() || time.Since(e.at) > time.Minute {
		t.Fatalf("cache timestamp invalid: %v", e.at)
	}
	// Second read returns the cached entry.
	rows2, src2 := CachedMergedCreditHistory(acc, start, end)
	if src2 != src1 || len(rows2) != len(rows1) {
		t.Fatalf("cached read mismatch: %v/%d vs %v/%d", src2, len(rows2), src1, len(rows1))
	}
	InvalidateUsageFlowCache(acc)
	usageFlowMu.Lock()
	_, still := usageFlowCache[key]
	usageFlowMu.Unlock()
	if still {
		t.Fatal("InvalidateUsageFlowCache did not drop the entry")
	}
}
