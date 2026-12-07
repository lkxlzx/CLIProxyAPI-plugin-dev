package infoengine

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
)

// mockCore counts SpecCredits calls (proxy for "upstream fetches").
type mockCore struct {
	calls int32
	base  string
	failN int32
}

func (m *mockCore) Provider() core.Provider                              { return core.ProviderWBCN }
func (m *mockCore) ParseCredential(b []byte) (*core.Account, error)      { return &core.Account{}, nil }
func (m *mockCore) RefreshToken(a *core.Account) error                   { return nil }
func (m *mockCore) BuildIdentity(a *core.Account) (core.Identity, error) { return core.Identity{}, nil }
func (m *mockCore) SpecChat(a *core.Account, body []byte, model string, s bool) (*engine.RequestSpec, error) {
	return &engine.RequestSpec{Method: "GET", URL: m.base}, nil
}
func (m *mockCore) SpecCredits(a *core.Account) (*engine.RequestSpec, error) {
	atomic.AddInt32(&m.calls, 1)
	return &engine.RequestSpec{Method: "GET", URL: m.base}, nil
}
func (m *mockCore) SpecAccountInfo(a *core.Account) (*engine.RequestSpec, error) {
	return &engine.RequestSpec{Method: "GET", URL: m.base}, nil
}
func (m *mockCore) SpecModels(a *core.Account) (*engine.RequestSpec, error) {
	return &engine.RequestSpec{Method: "GET", URL: m.base}, nil
}
func (m *mockCore) ParseCredits(b []byte) (*core.CreditSnapshot, error) {
	return &core.CreditSnapshot{Remain: 100}, nil
}
func (m *mockCore) ParseAccountInfo(b []byte) (*core.AccountInfo, error) {
	return &core.AccountInfo{}, nil
}
func (m *mockCore) ParseModels(b []byte) ([]core.ModelInfo, error) {
	return []core.ModelInfo{{ID: "m1"}}, nil
}

func setup(t *testing.T) (*InfoEngine, *mockCore, *core.Account) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(srv.Close)
	m := &mockCore{base: srv.URL}
	core.Register(core.ProviderWBCN, m)
	ie := New(engine.New())
	acc := &core.Account{Provider: core.ProviderWBCN, UID: "u1"}
	return ie, m, acc
}

func TestCreditsCacheHit(t *testing.T) {
	ie, m, acc := setup(t)
	if _, err := ie.GetCredits(context.Background(), acc); err != nil {
		t.Fatal(err)
	}
	if _, err := ie.GetCredits(context.Background(), acc); err != nil {
		t.Fatal(err)
	}
	if got := atomic.LoadInt32(&m.calls); got != 1 {
		t.Fatalf("want 1 upstream call (cache hit on 2nd), got %d", got)
	}
}

func TestInvalidateForcesRefetch(t *testing.T) {
	ie, m, acc := setup(t)
	_, _ = ie.GetCredits(context.Background(), acc)
	ie.Invalidate(acc)
	_, _ = ie.GetCredits(context.Background(), acc)
	if got := atomic.LoadInt32(&m.calls); got != 2 {
		t.Fatalf("want 2 calls after invalidate, got %d", got)
	}
}

func TestConcurrentSingleflight(t *testing.T) {
	ie, m, acc := setup(t)
	done := make(chan struct{}, 20)
	for i := 0; i < 20; i++ {
		go func() {
			_, _ = ie.GetCredits(context.Background(), acc)
			done <- struct{}{}
		}()
	}
	for i := 0; i < 20; i++ {
		<-done
	}
	if got := atomic.LoadInt32(&m.calls); got != 1 {
		t.Fatalf("cold concurrent: want 1 fetch, got %d", got)
	}
}
