package infoengine

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// switchCore returns a credit snapshot controlled by the test through the
// server: mode 0=good (remain 2779), 1=all-zero (simulates an empty summary
// response), 2=HTTP 500.
type switchCore struct {
	base string
	mode int32
}

func (s *switchCore) Provider() core.Provider                         { return core.ProviderWBCN }
func (s *switchCore) ParseCredential(b []byte) (*core.Account, error) { return &core.Account{}, nil }
func (s *switchCore) RefreshToken(a *core.Account) error              { return nil }
func (s *switchCore) BuildIdentity(a *core.Account) (core.Identity, error) {
	return core.Identity{}, nil
}
func (s *switchCore) SpecChat(a *core.Account, body []byte, m string, st bool) (*engine.RequestSpec, error) {
	return &engine.RequestSpec{Method: "GET", URL: s.base}, nil
}
func (s *switchCore) SpecCredits(a *core.Account) (*engine.RequestSpec, error) {
	return &engine.RequestSpec{Method: "GET", URL: s.base}, nil
}
func (s *switchCore) SpecAccountInfo(a *core.Account) (*engine.RequestSpec, error) {
	return &engine.RequestSpec{Method: "GET", URL: s.base}, nil
}
func (s *switchCore) SpecModels(a *core.Account) (*engine.RequestSpec, error) {
	return &engine.RequestSpec{Method: "GET", URL: s.base}, nil
}
func (s *switchCore) ParseCredits(b []byte) (*core.CreditSnapshot, error) {
	switch atomic.LoadInt32(&s.mode) {
	case 1:
		return &core.CreditSnapshot{Updated: shared.NowCSTString()}, nil // all-zero
	default:
		snap := &core.CreditSnapshot{Remain: 2779, Used: 90.09, Size: 2869.09}
		snap.Finalize()
		return snap, nil
	}
}
func (s *switchCore) ParseAccountInfo(b []byte) (*core.AccountInfo, error) {
	return &core.AccountInfo{}, nil
}
func (s *switchCore) ParseModels(b []byte) ([]core.ModelInfo, error) { return nil, nil }

func TestCreditsAllZeroSnapshotKeepsLastGood(t *testing.T) {
	var lastGood *core.CreditSnapshot
	saveCalls := 0
	oldLoad, oldSave := CreditLastGoodLoad, CreditLastGoodSave
	CreditLastGoodLoad = func(p, uid string) *core.CreditSnapshot {
		if lastGood != nil {
			cp := *lastGood
			return &cp
		}
		return nil
	}
	CreditLastGoodSave = func(p, uid string, snap *core.CreditSnapshot) {
		if snap != nil && snap.Remain > 0 {
			cp := *snap
			lastGood = &cp
			saveCalls++
		}
	}
	defer func() { CreditLastGoodLoad, CreditLastGoodSave = oldLoad, oldSave }()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(srv.Close)
	m := &switchCore{base: srv.URL}
	core.Register(core.ProviderWBCN, m)
	ie := New(engine.New())
	ie.now = func() time.Time { return time.Unix(1_700_000_000, 0) }
	acc := &core.Account{Provider: core.ProviderWBCN, UID: "u-zero"}

	// 1) good snapshot is fetched and persisted.
	snap, err := ie.GetCreditsFresh(context.Background(), acc)
	if err != nil || snap == nil || snap.Remain != 2779 {
		t.Fatalf("good fetch = (%v,%v)", snap, err)
	}
	if lastGood == nil || lastGood.Remain != 2779 {
		t.Fatalf("good snapshot not persisted: %+v", lastGood)
	}
	// 2) upstream returns an all-zero snapshot → must keep serving last-good
	// and must not overwrite the persisted good value.
	atomic.StoreInt32(&m.mode, 1)
	ie.mu.Lock()
	for k := range ie.cache {
		delete(ie.cache, k)
	}
	ie.mu.Unlock()
	snap, err = ie.GetCreditsFresh(context.Background(), acc)
	if err != nil || snap == nil || snap.Remain != 2779 {
		t.Fatalf("all-zero fetch should keep last-good 2779, got (%+v,%v)", snap, err)
	}
	if lastGood == nil || lastGood.Remain != 2779 || saveCalls != 1 {
		t.Fatalf("all-zero snapshot overwrote persisted last-good: saves=%d %+v", saveCalls, lastGood)
	}
}

// A cold cache (simulating a process restart) with a persisted last-good value
// must serve that value instead of nil/0.
func TestCreditsColdCacheRestoresPersistedLastGood(t *testing.T) {
	persisted := &core.CreditSnapshot{Remain: 3108, Used: 54.22, Size: 3162.22, Percent: 98}
	persisted.Finalize()
	oldLoad, oldSave := CreditLastGoodLoad, CreditLastGoodSave
	CreditLastGoodLoad = func(p, uid string) *core.CreditSnapshot {
		cp := *persisted
		return &cp
	}
	CreditLastGoodSave = func(p, uid string, snap *core.CreditSnapshot) {}
	defer func() { CreditLastGoodLoad, CreditLastGoodSave = oldLoad, oldSave }()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(srv.Close)
	m := &switchCore{base: srv.URL}
	core.Register(core.ProviderWBCN, m)
	ie := New(engine.New())
	acc := &core.Account{Provider: core.ProviderWBCN, UID: "u-cold"}

	// GetCachedCredits on a cold cache must return the persisted fallback (not nil).
	cached, err := ie.GetCachedCredits(acc)
	if err != nil || cached == nil || cached.Remain != 3108 {
		t.Fatalf("cold GetCachedCredits = (%+v,%v), want persisted 3108", cached, err)
	}
}
