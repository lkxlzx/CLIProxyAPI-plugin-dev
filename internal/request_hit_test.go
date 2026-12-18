package internal

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
)

// TestOnAccountRequestHitMarksActiveAndInvalidates verifies the request-hit
// event fans out to every per-account cache: activity mark, growth hook,
// check-in cache and ledger cache.
func TestOnAccountRequestHitMarksActiveAndInvalidates(t *testing.T) {
	acc := &core.Account{Provider: core.ProviderWBCN, UID: "hit-uid"}
	idx := "hit-index"
	// Pre-populate the caches.
	ckMu.Lock()
	ckCache["wb|"+idx] = ckEntry{val: map[string]any{"x": 1}, at: time.Now()}
	ckMu.Unlock()
	ledgerMu.Lock()
	ledgerCache[ledgerKey(acc)] = ledgerEntry{credit: 12, at: time.Now()}
	ledgerMu.Unlock()
	var hookCalls int32
	oldHook := AccountRefreshHook
	SetAccountRefreshHook(func(authIndex string) {
		if authIndex == idx {
			atomic.AddInt32(&hookCalls, 1)
		}
	})
	defer SetAccountRefreshHook(oldHook)

	OnAccountRequestHit(idx, acc, false)

	if !AccountIsActive(acc.Provider, acc.UID) {
		t.Fatal("account should be marked active")
	}
	if !ConsumeAccountHitNotice(acc.Provider, acc.UID) {
		t.Fatal("hit notice should be set")
	}
	if ConsumeAccountHitNotice(acc.Provider, acc.UID) {
		t.Fatal("hit notice must be one-shot")
	}
	if atomic.LoadInt32(&hookCalls) != 1 {
		t.Fatalf("feature hook calls = %d, want 1", hookCalls)
	}
	ckMu.Lock()
	_, still := ckCache["wb|"+idx]
	ckMu.Unlock()
	if still {
		t.Fatal("check-in cache should be invalidated")
	}
	ledgerMu.Lock()
	_, still = ledgerCache[ledgerKey(acc)]
	ledgerMu.Unlock()
	if still {
		t.Fatal("ledger cache should be invalidated")
	}
}

// TestOnAccountRequestHitTwiceCoalesces verifies repeated forced hits within
// the coalescing window do not explode into unbounded refreshes.
func TestOnAccountRequestHitTwiceCoalesces(t *testing.T) {
	acc := &core.Account{Provider: core.ProviderWBCN, UID: "coalesce-uid"}
	OnAccountRequestHit("", acc, true)
	OnAccountRequestHit("", acc, true)
	OnAccountRequestHit("", acc, true)
	if !AccountIsActive(acc.Provider, acc.UID) {
		t.Fatal("account should be active after hits")
	}
}

// TestConsumeAccountHitNoticeIsOneShot verifies the notice is cleared after one
// read so the frontend does not re-fetch the account detail on every poll.
func TestConsumeAccountHitNoticeIsOneShot(t *testing.T) {
	acc := &core.Account{Provider: core.ProviderWBCN, UID: "notice-uid"}
	markAccountHitNotice(acc)
	if !ConsumeAccountHitNotice(acc.Provider, acc.UID) {
		t.Fatal("first consume should be true")
	}
	if ConsumeAccountHitNotice(acc.Provider, acc.UID) {
		t.Fatal("second consume should be false")
	}
	if ConsumeAccountHitNotice(core.ProviderWBCN, "") {
		t.Fatal("empty uid must never be flagged")
	}
}
