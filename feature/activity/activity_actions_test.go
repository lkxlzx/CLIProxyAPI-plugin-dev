package activity

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_cn"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// Exercise the handlers with synthetic host documents and no network I/O.
func mockActivityHost(t *testing.T, accounts map[string]core.Provider) *int {
	t.Helper()
	var saves int
	shared.InjectHost(func(method string, body []byte) ([]byte, error) {
		switch method {
		case "host.auth.list":
			var files []hostauth.HostAuthEntry
			for id := range accounts {
				files = append(files, hostauth.HostAuthEntry{AuthIndex: id, Provider: "workbuddy", Disabled: id == "disabled"})
			}
			return shared.MustJSON(map[string]any{"ok": true, "result": map[string]any{"files": files}}), nil
		case "host.auth.get":
			var q map[string]string
			if err := json.Unmarshal(body, &q); err != nil {
				return nil, err
			}
			id := q["auth_index"]
			p, ok := accounts[id]
			if !ok {
				return nil, errors.New("missing account")
			}
			doc := map[string]any{"type": p, "account": map[string]string{"uid": id}, "auth": map[string]string{"accessToken": "offline-only"}}
			return shared.MustJSON(map[string]any{"ok": true, "result": map[string]any{"auth_index": id, "name": id + ".json", "json": doc}}), nil
		case "host.auth.save":
			saves++
			return []byte(`{"ok":true}`), nil
		}
		return nil, errors.New("unexpected host call")
	})
	t.Cleanup(func() { shared.InjectHost(nil) })
	return &saves
}

func mockActivityHTTP(t *testing.T, respond func(string) (string, int)) {
	t.Helper()
	old := doActivityRequest
	doActivityRequest = func(_ context.Context, spec engine.RequestSpec) ([]byte, int, error) {
		body, status := respond(spec.URL)
		return []byte(body), status, nil
	}
	t.Cleanup(func() { workers.wg.Wait(); doActivityRequest = old })
}

func TestRejectedImmediateRunDoesNotEditSchedule(t *testing.T) {
	resetPluginStateForTest(t)
	mockActivityHost(t, nil)
	HandleAutoClaimSet([]byte(`{"auth_index":"missing","enabled":true,"time":"18:30","interval_seconds":30}`))
	resp := HandleAutoClaimSet([]byte(`{"auth_index":"missing","enabled":false,"time":"09:00","interval_seconds":1,"run_now":true}`))
	var out map[string]any
	if json.Unmarshal(resp.Body, &out) != nil || out["run_error"] == nil {
		t.Fatalf("missing rejection: %s", resp.Body)
	}
	cfg := loadPluginState().AutoClaim["missing"]
	if !cfg.Enabled || cfg.Time != "18:30" || cfg.IntervalSeconds != 30 || cfg.RunID != "" {
		t.Fatalf("plan changed: %+v", cfg)
	}
	HandleAutoClaimSet([]byte(`{"auth_index":"missing","interval_seconds":40}`))
	if cfg = loadPluginState().AutoClaim["missing"]; !cfg.Enabled || cfg.Time != "18:30" || cfg.IntervalSeconds != 40 {
		t.Fatalf("partial save: %+v", cfg)
	}
	if run, err := beginAutoRun("new", time.Now(), false); err != nil || !run.ProgressOnly || run.Enabled || run.Time != "" {
		t.Fatalf("created an extra plan: %+v, %v", run, err)
	}
}

func TestActivitySettingsReadFailureIsNotDisabled(t *testing.T) {
	mockActivityHost(t, nil)
	defer shared.SetStoreDirOverride(shared.StoreDirOverride())
	shared.SetStoreDirOverride(t.TempDir())
	for _, tc := range []struct {
		body string
		want int
	}{{"{", 500}, {"{}", 200}} {
		if err := os.WriteFile(pluginStatePath(), []byte(tc.body), 0600); err != nil {
			t.Fatal(err)
		}
		for _, get := range []func() internal.ManagementResponse{HandleAutoClaimGet, HandleAutoTravelGet} {
			if res := get(); res.StatusCode != tc.want {
				t.Fatalf("state %q: HTTP %d, %s", tc.body, res.StatusCode, res.Body)
			}
		}
	}
}

func TestAutoClaimRunStatusRequiresLiveOwner(t *testing.T) {
	resetPluginStateForTest(t)
	const idx = "status-fixture"
	mockActivityHost(t, map[string]core.Provider{idx: core.ProviderWBCN})
	now := time.Date(2026, 12, 26, 7, 0, 0, 0, shared.CSTLoc)
	day := now.Format(time.DateOnly)
	pluginStateOverride.AutoClaim[idx] = autoClaimConfig{
		RunID: "interrupted", RunState: "running", ProgressOnly: true,
		ProgressDate: day, ActionProgress: map[string]string{"daily_bonus:chat": "in_progress"},
	}
	check := func(id, state string, configured bool) {
		t.Helper()
		resp := HandleAutoClaimGet()
		var out struct{ Items []map[string]any }
		if err := json.Unmarshal(resp.Body, &out); err != nil || len(out.Items) != 1 {
			t.Fatalf("status response %s: %v", resp.Body, err)
		}
		item := out.Items[0]
		if item["run_id"] != id || item["run_state"] != state || item["configured"] != configured {
			t.Fatalf("want %q %q configured=%t, got %s", id, state, configured, resp.Body)
		}
	}
	check("interrupted", "unknown", false)
	saved := HandleAutoClaimSet([]byte(`{"auth_index":"status-fixture","enabled":true,"time":"06:00","interval_seconds":300}`))
	var out struct{ Item autoClaimConfig }
	if err := json.Unmarshal(saved.Body, &out); err != nil || out.Item.RunState != "unknown" {
		t.Fatalf("save response %s: %v", saved.Body, err)
	}
	begin := func(scheduled bool) autoClaimConfig {
		t.Helper()
		cfg, err := beginAutoRun(idx, now, scheduled)
		if err != nil {
			t.Fatal(err)
		}
		check(cfg.RunID, "running", true)
		return cfg
	}
	first := begin(true)
	finishAutoRun(idx, "interrupted", "late", nil, now)
	check(first.RunID, "running", true)
	pluginStateSaveErr = errTestPersist
	finishAutoRun(idx, first.RunID, "ok", nil, now)
	pluginStateSaveErr = nil
	check(first.RunID, "unknown", true)
	cfg := loadPluginState().AutoClaim[idx]
	if cfg.RunState != "running" || cfg.Time != "06:00" || cfg.IntervalSeconds != 300 || !autoDue(cfg, now) || cfg.ActionProgress["daily_bonus:chat"] != "in_progress" {
		t.Fatalf("status changed saved plan or progress: %+v", cfg)
	}
	next := begin(false)
	finishAutoRun(idx, next.RunID, "ok", nil, now)
	check(next.RunID, "succeeded", true)
}

func TestWorkBuddyCheckinRequiresConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		provider                   core.Provider
		failRead, already, delayed bool
	}{
		{"unchecked", core.ProviderWBIntl, false, false, false},
		{"status unavailable", core.ProviderWBCN, true, false, false},
		{"claim conflicts with status", core.ProviderWBIntl, false, true, false},
		{"eventually checked", core.ProviderWBCN, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := wb_cn.GrowthClientToken()
			saves := mockActivityHost(t, map[string]core.Provider{id: tc.provider})
			reads, claims := 0, 0
			mockActivityHTTP(t, func(url string) (string, int) {
				if strings.HasSuffix(url, "/daily-checkin") {
					claims++
					if tc.already {
						return `{"code":1,"msg":"已签到"}`, 200
					}
					return `{"code":0,"data":{"credit":25}}`, 200
				}
				reads++
				if tc.failRead && reads > 1 {
					return "", 503
				}
				if tc.delayed && reads >= 3 {
					return `{"code":0,"data":{"today_checked_in":true,"today_credit":30,"daily_credit":25}}`, 200
				}
				return `{"code":0,"data":{"today_checked_in":false,"today_credit":0,"daily_credit":25}}`, 200
			})
			res := HandleCheckin([]byte(`{"auth_index":"all"}`))
			var batch struct {
				Added   int              `json:"credit_added"`
				Failed  int              `json:"failed"`
				Results []map[string]any `json:"results"`
			}
			if err := json.Unmarshal(res.Body, &batch); err != nil || len(batch.Results) != 1 || claims != 1 {
				t.Fatalf("batch=%s, claims=%d: %v", res.Body, claims, err)
			}
			acc := &core.Account{UID: id, Provider: tc.provider}
			if !tc.delayed {
				if batch.Added != 0 || batch.Failed != 1 || batch.Results[0]["status"] != "unconfirmed" || *saves != 0 || len(internal.CreditHistoryFor(acc)) != 0 {
					t.Fatalf("unconfirmed reward persisted: %s, saves=%d", res.Body, *saves)
				}
				return
			}
			if batch.Added != 30 || batch.Failed != 0 || *saves != 1 {
				t.Fatalf("confirmation: %s, saves=%d", res.Body, *saves)
			}
			res = HandleCheckin([]byte(`{"auth_index":"all"}`))
			if json.Unmarshal(res.Body, &batch) != nil || batch.Added != 0 || claims != 1 || len(internal.CreditHistoryFor(acc)) != 1 {
				t.Fatalf("repeated check-in: %s, claims=%d", res.Body, claims)
			}
		})
	}
}

func TestLotteryLookupFailureCanRetry(t *testing.T) {
	resetPluginStateForTest(t)
	acc := &core.Account{Provider: core.ProviderWBCN, UID: "lottery", Opaque: map[string]any{"accessToken": "offline-only"}}
	cfg := autoClaimConfig{Actions: []string{"streak_lottery"}}
	pluginStateOverride.AutoClaim["lottery"] = cfg
	body, status := "", 503
	mockActivityHTTP(t, func(url string) (string, int) {
		if strings.HasSuffix(url, "/streak") {
			return `{"code":0,"data":{"redemption_status":{"tier_7d_status":"locked"}}}`, 200
		}
		if strings.HasSuffix(url, "/draw") {
			t.Fatal("unexpected draw")
		}
		return body, status
	})
	for _, tc := range []struct {
		body   string
		status int
		want   string
	}{
		{"", 503, "failed"},
		{`{"code":0,"data":{}}`, 200, "failed"},
		{`{"code":0,"data":{"chances":0}}`, 200, "succeeded"},
	} {
		body, status = tc.body, tc.status
		_, err := runAutoActions(context.Background(), acc, "lottery", cfg, "2026-12-27")
		cfg = loadPluginState().AutoClaim["lottery"]
		if (err == nil) != (tc.want == "succeeded") || cfg.ActionProgress["streak_lottery"] != tc.want {
			t.Fatalf("body %q status=%d progress=%v err=%v", body, status, cfg.ActionProgress, err)
		}
	}
}

func TestLotteryChancesUsesFallbackOnlyWhenUnknown(t *testing.T) {
	acc := &core.Account{Provider: core.ProviderWBCN, UID: "fallback", Opaque: map[string]any{"accessToken": "offline-only"}}
	summary := `{"code":0,"data":{"chances":null}}`
	fallbacks := 0
	mockActivityHTTP(t, func(url string) (string, int) {
		if strings.HasSuffix(url, "/summary") {
			return summary, 200
		}
		fallbacks++
		return `{"code":0,"data":{"balance":2}}`, 200
	})
	if got, ok := fetchLotteryChances(context.Background(), acc); !ok || got != 2 || fallbacks != 1 {
		t.Fatalf("fallback result %d, known=%t, calls=%d", got, ok, fallbacks)
	}
	summary = `{"code":0,"data":{"chances":0}}`
	if got, ok := fetchLotteryChances(context.Background(), acc); !ok || got != 0 || fallbacks != 1 {
		t.Fatalf("confirmed zero %d, known=%t, calls=%d", got, ok, fallbacks)
	}
}

func TestGrowthActionsMatchRequestedAccounts(t *testing.T) {
	mockActivityHost(t, map[string]core.Provider{"disabled": core.ProviderWBCN, "intl": core.ProviderWBIntl, "ca": core.ProviderCodeArts})
	mockActivityHTTP(t, func(url string) (string, int) {
		switch {
		case strings.HasSuffix(url, "/travel/status"):
			return `{"code":0,"data":{"state":"idle","daily_limit_reached":true}}`, 200
		case strings.HasSuffix(url, "/tasks"):
			return `{"code":0,"data":{"tasks":[]}}`, 200
		case strings.HasSuffix(url, "/streak"):
			return `{"code":0,"data":{}}`, 200
		case strings.HasSuffix(url, "/lottery/summary"):
			return `{"code":0,"data":{"chances":0}}`, 200
		}
		t.Errorf("unexpected request: %s", url)
		return "", 500
	})
	for _, handler := range []func([]byte) internal.ManagementResponse{HandleGrowthTravel, HandleGrowthStreak, HandleGrowthTaskRun} {
		for _, id := range []string{"missing", "intl"} {
			for _, async := range []bool{false, true} {
				res := handler(shared.MustJSON(map[string]any{"auth_index": id, "async": async}))
				if res.StatusCode != 404 {
					t.Fatalf("invalid target: HTTP %d, %s", res.StatusCode, res.Body)
				}
			}
		}
		res := handler([]byte(`{"auth_index":"all","async":true}`))
		workers.wg.Wait()
		var start struct {
			ID    string `json:"batch_id"`
			Total int
		}
		if json.Unmarshal(res.Body, &start) != nil || start.Total != 1 || start.ID == "" {
			t.Fatalf("batch targets: %s", res.Body)
		}
		end := HandleGrowthBatchStatus(start.ID)
		growthBatchJobs.Delete(start.ID)
		var result struct {
			Total, Skipped, Failed int
			Results                []map[string]any
		}
		if json.Unmarshal(end.Body, &result) != nil || result.Total != 1 || result.Skipped != 0 || result.Failed != 0 || len(result.Results) != 1 || result.Results[0]["auth_index"] != "disabled" {
			t.Fatalf("batch result: %s", end.Body)
		}
	}
}

type travelBalanceFixture struct {
	core.Core
	balance float64
}

func (f *travelBalanceFixture) FetchCredits(*core.Account, core.ModelDo) (*core.CreditSnapshot, error) {
	return &core.CreditSnapshot{Remain: f.balance, Size: f.balance}, nil
}

func TestTravelTickerIgnoresFocusAndRefreshesReward(t *testing.T) {
	resetPluginStateForTest(t)
	pluginStateOverride.AutoTravel = &autoTravelState{Enabled: true}
	id := wb_cn.GrowthClientToken()
	mockActivityHost(t, map[string]core.Provider{id: core.ProviderWBCN})
	fake := &travelBalanceFixture{Core: core.Dispatch(core.ProviderWBCN), balance: 10}
	core.Register(core.ProviderWBCN, fake)
	defer core.Register(core.ProviderWBCN, fake.Core)
	acc := &core.Account{Provider: core.ProviderWBCN, UID: id, Opaque: map[string]any{"accessToken": "offline-only"}}
	defer internal.Info.Invalidate(acc)
	ctx := context.Background()
	if _, err := internal.Info.RefreshCreditsStrict(ctx, acc); err != nil {
		t.Fatal(err)
	}
	claims, departures := 0, 0
	mockActivityHTTP(t, func(url string) (string, int) {
		switch {
		case strings.HasSuffix(url, "/travel/status"):
			if departures == 0 {
				return `{"code":0,"data":{"state":"idle"}}`, 200
			}
			return `{"code":0,"data":{"state":"arrived","record_id":12}}`, 200
		case strings.HasSuffix(url, "/travel/depart"):
			departures++
			if _, err := runAutoTravel(ctx, acc, id); err == nil {
				t.Error("duplicate action admitted")
			}
			return `{"code":0,"data":{"state":"traveling","record_id":12}}`, 200
		case strings.HasSuffix(url, "/travel/claim"):
			claims++
			fake.balance += 7
			return `{"code":0,"data":{"state":"idle","reward_credit":7,"record_id":12}}`, 200
		}
		t.Fatalf("unexpected request: %s", url)
		return "", 500
	})
	defer internal.SetUIFocusAccount("")
	internal.SetUIFocusAccount(id)
	runTravelAutoTick(ctx, time.Now())
	internal.SetUIFocusAccount(internal.UIFocusAll)
	runTravelAutoTick(ctx, time.Now())
	if claims != 1 || departures != 1 || len(internal.CreditHistoryFor(acc)) != 1 {
		t.Fatalf("claims=%d departures=%d", claims, departures)
	}
	if snap, err := internal.Info.GetCreditsFresh(ctx, acc); err != nil || snap == nil || snap.Remain != 17 {
		t.Fatalf("balance=%+v err=%v", snap, err)
	}
}

func TestTravelStateInvalidatesColdOrChangedSummaryOnly(t *testing.T) {
	idx := wb_cn.GrowthClientToken()
	started := time.Now().Add(-time.Second)
	for _, tc := range []struct {
		state      string
		invalidate bool
	}{{"traveling", true}, {"traveling", false}, {"arrived", true}} {
		growthCacheMu.Lock()
		growthCache[idx] = growthCacheEntry{at: time.Now()}
		before := growthCacheGen[idx]
		growthCacheMu.Unlock()
		storeTravelState(idx, wb_cn.TravelView{State: tc.state}, 1)
		growthCacheMu.Lock()
		_, exists := growthCache[idx]
		after := growthCacheGen[idx]
		growthCacheMu.Unlock()
		if exists == tc.invalidate || (after != before) != tc.invalidate {
			t.Fatalf("state=%s, cached=%t, generation=%d→%d", tc.state, exists, before, after)
		}
	}
	storeTravelObservation(idx, wb_cn.TravelView{State: "traveling"}, 1, started)
	if view, _, ok := loadTravelState(idx); !ok || view.State != "arrived" {
		t.Fatalf("older poll reverted arrival: %+v", view)
	}
}
