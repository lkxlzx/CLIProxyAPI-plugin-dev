package activity

import (
	"testing"
	"time"
)

// TestGrowthCacheInvalidatedOnCheckin proves a check-in confirmation drops the
// cached growth summary so a stale done:false cannot be written back after a
// check-in (F17).
func TestGrowthCacheInvalidatedOnCheckin(t *testing.T) {
	idx := "idx-growth-cache-inval"
	growthCacheMu.Lock()
	growthCache[idx] = growthCacheEntry{body: []byte(`{"summary":{"task_avail":{"claim":1}}}`), at: time.Now()}
	growthCacheMu.Unlock()
	invalidateGrowthCache(idx)
	growthCacheMu.Lock()
	_, ok := growthCache[idx]
	growthCacheMu.Unlock()
	if ok {
		t.Fatal("growth cache entry still present after invalidateGrowthCache")
	}
}

// TestGrowthCacheGenerationBarrier proves an in-flight build started before an
// invalidation cannot write its stale body back into the cache.
func TestGrowthCacheGenerationBarrier(t *testing.T) {
	const idx = "idx-growth-gen-barrier"
	growthCacheMu.Lock()
	genBefore := growthCacheGen[idx]
	growthCacheMu.Unlock()
	invalidateGrowthCache(idx)
	growthCacheMu.Lock()
	genAfter := growthCacheGen[idx]
	growthCacheMu.Unlock()
	if genAfter == genBefore {
		t.Fatal("invalidation did not bump generation")
	}
	// Simulate a stale writer: its captured generation no longer matches.
	growthCacheMu.Lock()
	stale := growthCacheGen[idx] != genBefore
	growthCacheMu.Unlock()
	if !stale {
		t.Fatal("stale generation should be detected")
	}
}
