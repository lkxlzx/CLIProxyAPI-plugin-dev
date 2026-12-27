package infoengine

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
)

// New accounts have no persisted balance to fall back to. An incomplete
// first result must still cause a background retry after the failure window.
func TestColdEmptyCreditsRetryWithoutCheckin(t *testing.T) {
	ie, mock, acc := setup(t)
	now := time.Now()
	ie.now = func() time.Time { return now }
	k := key("credits", cacheKey(acc.Provider, acc.UID))
	_, err := ie.doFetch(context.Background(), k, acc, func(core.Core) (any, error) {
		return &core.CreditSnapshot{Unit: "credit"}, nil
	})
	if err == nil {
		t.Fatal("an unconfirmed empty response was cached as a balance")
	}
	now = now.Add(failureTTL - time.Millisecond)
	if snap, err := ie.GetCachedCredits(acc); snap != nil || err == nil {
		t.Fatalf("expected missing balance during backoff, got %v, %v", snap, err)
	}
	now = now.Add(time.Millisecond)
	_, _ = ie.GetCachedCredits(acc)
	deadline := time.Now().Add(2 * time.Second)
	for {
		ie.mu.Lock()
		e := ie.cache[k]
		ie.mu.Unlock()
		if e != nil && e.err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("cached read never recovered after the failure window")
		}
		time.Sleep(time.Millisecond)
	}
	if snap, err := ie.GetCachedCredits(acc); err != nil || snap == nil || snap.Remain != 100 || atomic.LoadInt32(&mock.calls) != 1 {
		t.Fatalf("expected one background fetch with balance 100, got %v, %v", snap, err)
	}
}

func TestCreditsRetainLastGoodOnTransientFailure(t *testing.T) {
	ie := New(engine.New())
	acc := &core.Account{Provider: core.ProviderCodeArts, UID: "u1"}
	k := key("credits", cacheKey(acc.Provider, acc.UID))

	// Seed a good snapshot.
	good := &core.CreditSnapshot{Remain: 141.16, Used: 458.84, Size: 600}
	ie.mu.Lock()
	ie.cache[k] = &entry{val: good, fetchedAt: ie.now()}
	ie.mu.Unlock()

	// A single transient failure must keep the last good value visible.
	ie.mu.Lock()
	prev := ie.cache[k]
	failures := prev.failures + 1
	ie.cache[k] = &entry{val: prev.val, err: errors.New("boom"), fetchedAt: ie.now(), failures: failures}
	ie.mu.Unlock()

	got, err := ie.GetCachedCredits(acc)
	if err != nil || got == nil {
		t.Fatalf("want retained last-good, got (%v,%v)", got, err)
	}
	if got.Remain != 141.16 {
		t.Fatalf("remain=%v want 141.16", got.Remain)
	}

	// After maxConsecutiveFailures the value is dropped -> panel shows 0.
	ie.mu.Lock()
	ie.cache[k] = &entry{val: nil, err: errors.New("boom"), fetchedAt: ie.now(), failures: maxConsecutiveFailures}
	ie.mu.Unlock()
	if got, _ := ie.GetCachedCredits(acc); got != nil {
		t.Fatalf("past threshold want nil, got %v", got.Remain)
	}
}
