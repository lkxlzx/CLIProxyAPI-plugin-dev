package infoengine

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
)

// slowModelsCore serves a delayed 200 (or a 500 when fail is set) so a warm
// stays in flight long enough for WaitModels to observe the singleflight call.
type slowModelsCore struct {
	mockCore
	delay time.Duration
	fail  bool
}

func (m *slowModelsCore) SpecModels(acc *core.Account) (*engine.RequestSpec, error) {
	return &engine.RequestSpec{Method: "GET", URL: m.base}, nil
}

func newSlowModelsEngine(t *testing.T, delay time.Duration, fail bool) (*InfoEngine, *core.Account) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if delay > 0 {
			time.Sleep(delay)
		}
		if fail {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("boom"))
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(srv.Close)
	m := &slowModelsCore{mockCore: mockCore{base: srv.URL}, delay: delay, fail: fail}
	core.Register(core.ProviderWBIntl, m)
	ie := New(engine.New())
	return ie, &core.Account{Provider: core.ProviderWBIntl, UID: "wait-models"}
}

// WaitModels must hand back the catalogue a background warm just produced, so
// the first /models request after a cold start does not render 0 models.
func TestWaitModelsReturnsWarmResult(t *testing.T) {
	ie, acc := newSlowModelsEngine(t, 120*time.Millisecond, false)
	ie.RefreshModelsAsync(acc)
	models := ie.WaitModels(acc, 2*time.Second)
	if len(models) != 1 || models[0].ID != "m1" {
		t.Fatalf("WaitModels = %+v, want the warmed catalogue [m1]", models)
	}
}

func TestGetCachedModelsRetainsLastGoodOnFailure(t *testing.T) {
	ie, acc := newSlowModelsEngine(t, 0, false)
	if _, err := ie.GetModels(context.Background(), acc); err != nil {
		t.Fatal(err)
	}
	k := key("models", cacheKey(acc.Provider, acc.UID))
	for range maxConsecutiveFailures {
		_, _ = ie.doFetch(context.Background(), k, acc, func(core.Core) (any, error) {
			return nil, errors.New("temporary failure")
		})
	}
	if models := ie.GetCachedModels(acc); len(models) != 1 || models[0].ID != "m1" {
		t.Errorf("model limit unavailable after failed refresh: %+v", models)
	}
	ie.Invalidate(acc)
	if models := ie.GetCachedModels(acc); models != nil {
		t.Errorf("explicit invalidation should still evict models: %+v", models)
	}
}

// An already-warm cache returns immediately without waiting.
func TestWaitModelsReturnsCachedImmediately(t *testing.T) {
	ie, acc := newSlowModelsEngine(t, 0, false)
	ie.RefreshModelsAsync(acc)
	if m := ie.WaitModels(acc, 2*time.Second); len(m) != 1 {
		t.Fatalf("setup: warm did not land, got %d models", len(m))
	}
	start := time.Now()
	if m := ie.WaitModels(acc, 2*time.Second); len(m) != 1 {
		t.Fatalf("cached WaitModels = %d models, want 1", len(m))
	}
	if d := time.Since(start); d > 200*time.Millisecond {
		t.Fatalf("cached WaitModels took %v, want immediate", d)
	}
}

// A failed warm must not hold the handler for the whole budget.
func TestWaitModelsReturnsNilOnFailedWarm(t *testing.T) {
	ie, acc := newSlowModelsEngine(t, 20*time.Millisecond, true)
	ie.RefreshModelsAsync(acc)
	start := time.Now()
	if m := ie.WaitModels(acc, 3*time.Second); len(m) != 0 {
		t.Fatalf("WaitModels = %+v, want nil on failed warm", m)
	}
	if d := time.Since(start); d > 1500*time.Millisecond {
		t.Fatalf("failed warm held WaitModels for %v, want early return", d)
	}
}

// No warm in flight: WaitModels gives up after the registration grace window
// instead of spinning for the whole budget.
func TestWaitModelsReturnsNilWhenNothingInFlight(t *testing.T) {
	ie, acc := newSlowModelsEngine(t, 0, false)
	start := time.Now()
	if m := ie.WaitModels(acc, 3*time.Second); len(m) != 0 {
		t.Fatalf("WaitModels = %+v, want nil with no warm in flight", m)
	}
	if d := time.Since(start); d > 1500*time.Millisecond {
		t.Fatalf("WaitModels spun for %v with nothing in flight", d)
	}
}
