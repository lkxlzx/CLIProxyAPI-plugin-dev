package account

import (
	"encoding/json"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_intl"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/infoengine"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

type detailCreditsCore struct {
	wb_intl.Core
	uid   string
	calls atomic.Int32
}

func (c *detailCreditsCore) ParseCredential([]byte) (*core.Account, error) {
	// No tokens: unrelated check-in, ledger and account-info probes stop locally.
	return &core.Account{Provider: core.ProviderWBIntl, UID: c.uid}, nil
}

func (c *detailCreditsCore) FetchCredits(*core.Account, core.ModelDo) (*core.CreditSnapshot, error) {
	switch c.calls.Add(1) {
	case 1, 3:
		return &core.CreditSnapshot{}, nil
	case 2:
		return &core.CreditSnapshot{Remain: 75, Used: 25, Size: 100}, nil
	case 4:
		return nil, errors.New("billing unavailable")
	case 5:
		return &core.CreditSnapshot{Remain: 0, Used: 100, Size: 100}, nil
	default:
		return &core.CreditSnapshot{ConfirmedZero: true}, nil
	}
}

func TestDetailRefreshRequiresNewCredits(t *testing.T) {
	oldDir := shared.StoreDirOverride()
	shared.SetStoreDirOverride(t.TempDir())
	defer shared.SetStoreDirOverride(oldDir)
	oldInfo := internal.Info
	internal.Info = infoengine.New(internal.Eng)
	defer func() { internal.Info = oldInfo }()
	fake := &detailCreditsCore{uid: shared.RandomHex(8)}
	prev := core.Dispatch(core.ProviderWBIntl)
	core.Register(core.ProviderWBIntl, fake)
	defer core.Register(core.ProviderWBIntl, prev)
	entry := hostauth.HostAuthEntry{AuthIndex: "detail-refresh", Name: "workbuddy-test.json", Provider: "workbuddy"}
	shared.InjectHost(func(method string, _ []byte) ([]byte, error) {
		switch method {
		case "host.auth.list":
			return shared.OK(map[string]any{"files": []hostauth.HostAuthEntry{entry}})
		case "host.auth.get":
			return shared.OK(hostauth.HostAuthGetResp{AuthIndex: entry.AuthIndex, Name: entry.Name, JSON: json.RawMessage(`{"provider":"workbuddy"}`)})
		}
		return nil, errors.New("unexpected host call: " + method)
	})
	defer shared.InjectHost(nil)

	balance := &core.CreditSnapshot{Remain: 75, Size: 100}
	for _, step := range []struct {
		name   string
		fresh  bool
		status int
		calls  int32
		want   *core.CreditSnapshot
	}{
		{"empty first response", true, http.StatusBadGateway, 1, nil},
		{"ordinary detail reports missing credits", false, http.StatusOK, 1, nil},
		{"retry during failure backoff", true, http.StatusOK, 2, balance},
		{"ordinary detail uses cache", false, http.StatusOK, 2, balance},
		{"empty response despite previous balance", true, http.StatusBadGateway, 3, nil},
		{"upstream error despite previous balance", true, http.StatusBadGateway, 4, nil},
		{"ordinary detail retains last balance", false, http.StatusOK, 4, balance},
		{"fully spent is valid", true, http.StatusOK, 5, &core.CreditSnapshot{Size: 100}},
		{"confirmed zero is valid", true, http.StatusOK, 6, &core.CreditSnapshot{}},
	} {
		resp := HandleAccountDetail(entry.AuthIndex, step.fresh)
		var body struct {
			OK        *bool
			Refreshed bool `json:"credits_refreshed"`
			Account   struct {
				Credits     *core.CreditSnapshot
				Unavailable bool `json:"credits_unavailable"`
			}
		}
		ok := step.status == http.StatusOK
		if json.Unmarshal(resp.Body, &body) != nil || resp.StatusCode != step.status || body.OK == nil || *body.OK != ok ||
			body.Refreshed != (ok && step.fresh) || fake.calls.Load() != step.calls {
			t.Fatalf("%s: status=%d calls=%d body=%s", step.name, resp.StatusCode, fake.calls.Load(), resp.Body)
		}
		if !ok {
			continue
		}
		cr := body.Account.Credits
		if body.Account.Unavailable != (step.want == nil) || (cr == nil) != (step.want == nil) ||
			(cr != nil && (cr.Remain != step.want.Remain || cr.Size != step.want.Size)) {
			t.Fatalf("%s: account=%+v, want credits=%+v", step.name, body.Account, step.want)
		}
	}
	entry.Disabled = true
	resp := HandleAccountDetail(entry.AuthIndex, true)
	if got := fake.calls.Load(); resp.StatusCode != http.StatusConflict || got != 6 {
		t.Fatalf("disabled account: status=%d calls=%d", resp.StatusCode, got)
	}
}
