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

// emptyModelsCore returns an empty catalogue with no error — the shape that
// used to be cached as a success and blank the model centre for the TTL.
type emptyModelsCore struct{ mockCore }

func (m *emptyModelsCore) ParseModels([]byte) ([]core.ModelInfo, error) {
	return nil, nil
}

func TestEmptyModelCatalogueIsNotCached(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()
	m := &emptyModelsCore{mockCore{base: srv.URL}}
	core.Register(core.ProviderWBIntl, m)
	ie := New(engine.New())
	acc := &core.Account{Provider: core.ProviderWBIntl, UID: "empty-models"}

	models, err := ie.GetModels(context.Background(), acc)
	if err == nil {
		t.Fatalf("empty catalogue must be an error, got models=%d", len(models))
	}
	k := key("models", cacheKey(acc.Provider, acc.UID))
	ie.mu.Lock()
	e := ie.cache[k]
	ie.mu.Unlock()
	if e != nil && e.err == nil {
		t.Fatal("empty catalogue was cached as a successful result")
	}
}

// The pre-fetch credential hook must run before the model fetch so a stale
// short-lived token is rotated first.
func TestCredentialFreshHookRunsBeforeModelFetch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()
	m := &mockCore{base: srv.URL}
	core.Register(core.ProviderWBCN, m)

	var hookCalls int32
	SetCredentialFreshFunc(func(acc *core.Account) *core.Account {
		atomic.AddInt32(&hookCalls, 1)
		return acc
	})
	defer SetCredentialFreshFunc(nil)

	ie := New(engine.New())
	acc := &core.Account{Provider: core.ProviderWBCN, UID: "fresh-hook"}
	if _, err := ie.GetModels(context.Background(), acc); err != nil {
		t.Fatalf("GetModels: %v", err)
	}
	if atomic.LoadInt32(&hookCalls) == 0 {
		t.Fatal("credential fresh hook was not called before the model fetch")
	}
}
