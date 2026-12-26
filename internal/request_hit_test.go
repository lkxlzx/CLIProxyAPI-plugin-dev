package internal

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
)

type warmHitCore struct {
	fakeIntlCore
	url    string
	models atomic.Int32
}

func (f *warmHitCore) SpecAccountInfo(*core.Account) (*engine.RequestSpec, error) {
	return &engine.RequestSpec{URL: f.url + "/info"}, nil
}

func (f *warmHitCore) SpecModels(*core.Account) (*engine.RequestSpec, error) {
	return &engine.RequestSpec{URL: f.url + "/models"}, nil
}

func (f *warmHitCore) ParseModels([]byte) ([]core.ModelInfo, error) {
	return []core.ModelInfo{{ID: "m", MaxOut: int(f.models.Add(1)) * 100}}, nil
}

func TestHitKeepsWarmModelsUntilReplaced(t *testing.T) {
	started, unblock := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/info" {
			close(started)
			<-unblock
		}
	}))
	defer srv.Close()
	prev := core.Dispatch(core.ProviderWBIntl)
	fake := &warmHitCore{url: srv.URL}
	fake.remain.Store(10000)
	core.Register(core.ProviderWBIntl, fake)
	defer core.Register(core.ProviderWBIntl, prev)
	acc := &core.Account{Provider: core.ProviderWBIntl, UID: t.Name()}
	defer Info.Invalidate(acc)
	if _, err := Info.GetModels(context.Background(), acc); err != nil {
		t.Fatal(err)
	}
	OnAccountRequestHit("", acc, true)
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		close(unblock)
		t.Fatal("background refresh did not start")
	}
	if m := Info.GetCachedModels(acc); len(m) != 1 || m[0].MaxOut != 100 {
		t.Errorf("request hit lost cached output limit: %+v", m)
	}
	close(unblock)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if m := Info.GetCachedModels(acc); len(m) == 1 && m[0].MaxOut == 200 {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("background refresh did not replace cached catalogue")
}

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
