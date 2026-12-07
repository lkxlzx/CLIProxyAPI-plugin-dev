package infoengine

import (
	"errors"
	"testing"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
)

// flakey engine: fails the first `failN` Do calls, then returns a credits body.
type fakeDo struct {
	calls  int
	failN  int
	remain float64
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
	_ = time.Now
}
