package internal

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
)

// fakeIntlCore mimics the intl core's MultiCreditsFetcher path with a changing
// snapshot so settleRefreshOnce can be exercised without network access.
type fakeIntlCore struct {
	remain  atomic.Int64 // scaled by 100
	used    atomic.Int64
	size    atomic.Int64
	fetches atomic.Int32
}

func (f *fakeIntlCore) Provider() core.Provider { return core.ProviderWBIntl }
func (f *fakeIntlCore) ParseCredential(b []byte) (*core.Account, error) {
	return &core.Account{}, nil
}
func (f *fakeIntlCore) RefreshToken(a *core.Account) error { return nil }
func (f *fakeIntlCore) BuildIdentity(a *core.Account) (core.Identity, error) {
	return core.Identity{}, nil
}
func (f *fakeIntlCore) SpecChat(a *core.Account, body []byte, m string, s bool) (*engine.RequestSpec, error) {
	return &engine.RequestSpec{Method: "POST", URL: "http://127.0.0.1:1/x"}, nil
}
func (f *fakeIntlCore) SpecCredits(a *core.Account) (*engine.RequestSpec, error) {
	return &engine.RequestSpec{Method: "POST", URL: "http://127.0.0.1:1/x"}, nil
}
func (f *fakeIntlCore) SpecAccountInfo(a *core.Account) (*engine.RequestSpec, error) {
	return f.SpecCredits(a)
}
func (f *fakeIntlCore) SpecModels(a *core.Account) (*engine.RequestSpec, error) {
	return &engine.RequestSpec{Method: "GET", URL: "http://127.0.0.1:1/x"}, nil
}
func (f *fakeIntlCore) ParseCredits(raw []byte) (*core.CreditSnapshot, error) {
	return &core.CreditSnapshot{Remain: 1, Size: 1}, nil
}
func (f *fakeIntlCore) ParseAccountInfo(raw []byte) (*core.AccountInfo, error) {
	return &core.AccountInfo{}, nil
}
func (f *fakeIntlCore) ParseModels(raw []byte) ([]core.ModelInfo, error) { return nil, nil }
func (f *fakeIntlCore) FetchCredits(acc *core.Account, do core.ModelDo) (*core.CreditSnapshot, error) {
	f.fetches.Add(1)
	remain := float64(f.remain.Load()) / 100
	used := float64(f.used.Load()) / 100
	size := float64(f.size.Load()) / 100
	snap := &core.CreditSnapshot{Remain: remain, Used: used, Size: size}
	snap.Finalize()
	return snap, nil
}

func TestSettleRefreshRecordsIntlLedger(t *testing.T) {
	prev := core.Dispatch(core.ProviderWBIntl)
	fake := &fakeIntlCore{}
	fake.remain.Store(16000)
	fake.size.Store(16000)
	core.Register(core.ProviderWBIntl, fake)
	defer core.Register(core.ProviderWBIntl, prev)

	acc := &core.Account{Provider: core.ProviderWBIntl, UID: "intl-settle-fixture"}
	defer func() {
		welfareMu.Lock()
		st := LoadCreditHistory()
		delete(st.Accounts, CreditKey(string(acc.Provider), acc.UID))
		SaveCreditHistory(st)
		welfareMu.Unlock()
	}()
	welfareMu.Lock()
	st := LoadCreditHistory()
	delete(st.Accounts, CreditKey(string(acc.Provider), acc.UID))
	SaveCreditHistory(st)
	welfareMu.Unlock()

	// First settle pass: initial snapshot recorded.
	settleRefreshOnce("idx-intl", acc)
	if got := fake.fetches.Load(); got < 1 {
		t.Fatalf("settleRefreshOnce did not fetch credits: fetches=%d", got)
	}
	h := CreditHistoryFor(acc)
	if len(h) != 1 || h[0]["type"] != "snapshot" {
		t.Fatalf("initial ledger = %+v", h)
	}
	// Upstream snapshot settles after a request: remain drops, used rises.
	fake.remain.Store(15900)
	fake.used.Store(100)
	settleRefreshOnce("idx-intl", acc)
	h = CreditHistoryFor(acc)
	if len(h) != 2 || h[1]["type"] != "consume" {
		t.Fatalf("settled consume not recorded: %+v", h)
	}
	if got := h[1]["amount"]; got != -1.0 {
		t.Fatalf("consume amount = %v want -1", got)
	}
	// Repeated unchanged passes add nothing.
	settleRefreshOnce("idx-intl", acc)
	if n := len(CreditHistoryFor(acc)); n != 2 {
		t.Fatalf("unchanged settle pass changed ledger: %d", n)
	}
}

func TestScheduleSettleRefreshesCoalesces(t *testing.T) {
	acc := &core.Account{Provider: core.ProviderWBIntl, UID: "intl-settle-coalesce"}
	key := string(acc.Provider) + "|" + acc.UID
	settleMu.Lock()
	delete(settleStamps, key)
	settleMu.Unlock()
	defer func() {
		settleMu.Lock()
		delete(settleStamps, key)
		settleMu.Unlock()
	}()
	ScheduleSettleRefreshes("idx", acc)
	settleMu.Lock()
	first, ok := settleStamps[key]
	settleMu.Unlock()
	if !ok {
		t.Fatal("settle schedule not stamped")
	}
	// A second call inside the coalesce window keeps the original stamp.
	time.Sleep(10 * time.Millisecond)
	ScheduleSettleRefreshes("idx", acc)
	settleMu.Lock()
	second := settleStamps[key]
	settleMu.Unlock()
	if !second.Equal(first) {
		t.Fatal("burst should be coalesced onto the existing schedule")
	}
	_ = context.Background
}
