package internal

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
)

// The management poll handlers must never block on a slow upstream: they read
// the cached value (stale allowed) and trigger a background refresh. These
// tests pin the non-blocking contract of the cached variants.
func TestCheckinViewCachedServesCachedValue(t *testing.T) {
	const idx = "idx-checkin-cached-test"
	acc := &core.Account{Provider: core.ProviderWBCN, UID: "uid-checkin-cached-test"}
	key := "wb|" + idx
	want := map[string]any{"supported": true, "today_checked_in": true, "streak_days": 3}

	ckMu.Lock()
	prev, had := ckCache[key]
	ckCache[key] = ckEntry{val: want, at: time.Now()}
	ckMu.Unlock()
	t.Cleanup(func() {
		ckMu.Lock()
		if had {
			ckCache[key] = prev
		} else {
			delete(ckCache, key)
		}
		ckMu.Unlock()
	})

	got := CheckinViewCached(acc, idx)
	if got == nil || got["today_checked_in"] != true {
		t.Fatalf("cached view = %+v, want cached value", got)
	}

	// A stale entry is still returned immediately (never blocks on upstream);
	// the background refresh is kicked in parallel.
	ckMu.Lock()
	ckCache[key] = ckEntry{val: want, at: time.Now().Add(-time.Hour)}
	ckMu.Unlock()
	start := time.Now()
	got = CheckinViewCached(acc, idx)
	if got == nil || got["streak_days"] != 3 {
		t.Fatalf("stale cached view = %+v, want stale value served", got)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("CheckinViewCached blocked for %v", time.Since(start))
	}
}

func TestTodayConsumedFromAPILedgerCachedServesCache(t *testing.T) {
	acc := &core.Account{Provider: core.ProviderWBCN, UID: "uid-ledger-cached-test"}
	key := ledgerKey(acc)

	ledgerMu.Lock()
	prev, had := ledgerCache[key]
	ledgerCache[key] = ledgerEntry{credit: 12.5, at: time.Now()}
	ledgerMu.Unlock()
	t.Cleanup(func() {
		ledgerMu.Lock()
		if had {
			ledgerCache[key] = prev
		} else {
			delete(ledgerCache, key)
		}
		delete(ledgerInflight, key)
		ledgerMu.Unlock()
	})

	got, ok := TodayConsumedFromAPILedgerCached(acc)
	if !ok || got != 12.5 {
		t.Fatalf("cached ledger total = (%v, %v), want (12.5, true)", got, ok)
	}

	// Stale entry still returns the last known value without a synchronous walk.
	ledgerMu.Lock()
	ledgerCache[key] = ledgerEntry{credit: 3.25, at: time.Now().Add(-time.Hour)}
	ledgerMu.Unlock()
	start := time.Now()
	got, ok = TodayConsumedFromAPILedgerCached(acc)
	if !ok || got != 3.25 {
		t.Fatalf("stale ledger total = (%v, %v), want (3.25, true)", got, ok)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("TodayConsumedFromAPILedgerCached blocked for %v", time.Since(start))
	}

	// Wait for the background refresh before simulating a failed cache entry.
	ledgerMu.Lock()
	f := ledgerInflight[key]
	ledgerMu.Unlock()
	if f != nil {
		<-f.done
	}
	// Failed entry reports false (caller falls back to the local ledger).
	ledgerMu.Lock()
	ledgerCache[key] = ledgerEntry{failed: true, at: time.Now()}
	ledgerMu.Unlock()
	if _, ok := TodayConsumedFromAPILedgerCached(acc); ok {
		t.Fatal("failed ledger entry must report ok=false")
	}
}

func TestAnonModelsCachedReturnsStale(t *testing.T) {
	// Point the realm at a local server so the background warm never touches
	// the network during tests.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":0,"data":{"models":[]}}`))
	}))
	t.Cleanup(srv.Close)
	prevRealm := anonRealms[core.ProviderWBCN]
	anonRealms[core.ProviderWBCN] = anonRealm{url: srv.URL, ua: "test", xdomain: "localhost"}
	t.Cleanup(func() { anonRealms[core.ProviderWBCN] = prevRealm })

	prevTTL := anonTTL
	anonTTL = 5 * time.Minute
	t.Cleanup(func() { anonTTL = prevTTL })

	anonMu.Lock()
	prev, had := anonCache[core.ProviderWBCN]
	failure, hadFailure := anonFails[core.ProviderWBCN]
	delete(anonFails, core.ProviderWBCN)
	anonCache[core.ProviderWBCN] = anonCacheEntry{
		models: []core.ModelInfo{{ID: "m-stale"}},
		at:     time.Now().Add(-30 * time.Minute),
	}
	anonMu.Unlock()
	t.Cleanup(func() {
		anonMu.Lock()
		if hadFailure {
			anonFails[core.ProviderWBCN] = failure
		} else {
			delete(anonFails, core.ProviderWBCN)
		}
		if had {
			anonCache[core.ProviderWBCN] = prev
		} else {
			delete(anonCache, core.ProviderWBCN)
		}
		anonMu.Unlock()
	})
	// Join the stale-while-revalidate worker before restoring the cache,
	// realm or TTL, including on a failed assertion.
	t.Cleanup(func() {
		anonMu.Lock()
		done := anonInfl[core.ProviderWBCN]
		anonMu.Unlock()
		if done != nil {
			<-done
		}
	})

	start := time.Now()
	models, err := AnonModelsCached(core.ProviderWBCN)
	if err != nil {
		t.Fatalf("AnonModelsCached: %v", err)
	}
	if len(models) != 1 || models[0].ID != "m-stale" {
		t.Fatalf("models = %+v, want stale cached catalogue", models)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("AnonModelsCached blocked for %v", time.Since(start))
	}
}
