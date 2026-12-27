package activity

import (
	"strings"
	"testing"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

func resetPluginStateForTest(t *testing.T) {
	t.Helper()
	pluginStateMu.Lock()
	clear(activeAutoRuns)
	pluginStateOverride = &pluginStateFile{AutoClaim: map[string]autoClaimConfig{}}
	pluginStateSaveErr = nil
	pluginStateMu.Unlock()
	t.Cleanup(func() {
		pluginStateMu.Lock()
		clear(activeAutoRuns)
		pluginStateOverride = nil
		pluginStateSaveErr = nil
		pluginStateMu.Unlock()
	})
}

// A legacy CN list that predates daily_bonus must be preserved verbatim: adding
// daily_bonus would silently introduce a paid model request. The UI surfaces a
// migration warning instead.
func TestEffectiveAutoActionsPreservesLegacyCNList(t *testing.T) {
	legacyActions := []string{"checkin", "growth_tasks", "travel", "streak_lottery", "buddy_open"}
	legacy := autoClaimConfig{Actions: legacyActions}
	got := effectiveAutoActions(legacy, core.ProviderWBCN)
	if len(got) != len(legacyActions) {
		t.Fatalf("legacy actions changed: %v", got)
	}
	for i := range legacyActions {
		if got[i] != legacyActions[i] {
			t.Fatalf("legacy actions[%d] = %q, want %q", i, got[i], legacyActions[i])
		}
	}
	// Custom list is preserved verbatim.
	custom := autoClaimConfig{Actions: []string{"checkin", "travel"}}
	got = effectiveAutoActions(custom, core.ProviderWBCN)
	if len(got) != 2 || got[0] != "checkin" || got[1] != "travel" {
		t.Fatalf("custom actions overwritten: %v", got)
	}
	// Explicit user source never migrates even if it matches legacy.
	explicit := autoClaimConfig{Actions: legacyActions, ActionsSource: "user"}
	got = effectiveAutoActions(explicit, core.ProviderWBCN)
	if len(got) != len(legacyActions) {
		t.Fatalf("explicit user list migrated: %v", got)
	}
	// A fresh/empty record gets the current default.
	fresh := effectiveAutoActions(autoClaimConfig{}, core.ProviderWBCN)
	if len(fresh) != len(defaultAutoActions(core.ProviderWBCN)) {
		t.Fatalf("empty config did not use default: %v", fresh)
	}
}

func TestMigrateAutoClaimConfigIdempotentAndPreservesCustom(t *testing.T) {
	legacyActions := []string{"checkin", "growth_tasks", "travel", "streak_lottery", "buddy_open"}
	legacy := autoClaimConfig{Actions: legacyActions}
	once := migrateAutoClaimConfig(legacy, core.ProviderWBCN)
	// The pre-daily_bonus CN default is preserved at its old version so the UI
	// keeps showing the opt-in warning instead of silently adding a paid chat.
	if once.ConfigVersion >= currentAutoClaimConfigVersion || once.ActionsSource != "legacy" {
		t.Fatalf("legacy CN migration result = %+v", once)
	}
	if len(once.Actions) != len(legacyActions) {
		t.Fatalf("migration changed action list: %v", once.Actions)
	}
	twice := migrateAutoClaimConfig(once, core.ProviderWBCN)
	if len(twice.Actions) != len(once.Actions) || twice.ConfigVersion != once.ConfigVersion {
		t.Fatalf("migration not idempotent: %+v vs %+v", once, twice)
	}
	custom := autoClaimConfig{Actions: []string{"checkin", "travel"}}
	migrated := migrateAutoClaimConfig(custom, core.ProviderWBCN)
	if len(migrated.Actions) != 2 || migrated.Actions[0] != "checkin" || migrated.Actions[1] != "travel" {
		t.Fatalf("custom list changed: %v", migrated.Actions)
	}
	if migrated.ActionsSource == "legacy" {
		t.Fatalf("custom list marked legacy: %+v", migrated)
	}
	// Non-CN provider: daily_bonus is never added.
	ca := migrateAutoClaimConfig(autoClaimConfig{}, core.ProviderCodeArts)
	if len(ca.Actions) != 1 || ca.Actions[0] != "checkin" {
		t.Fatalf("CodeArts migrated actions = %v", ca.Actions)
	}
}

func TestAutoClaimViewSurfacesLegacyMigrationWarning(t *testing.T) {
	cfg := autoClaimConfig{
		Enabled: true, Time: "09:00",
		Actions:       []string{"checkin", "growth_tasks", "travel", "streak_lottery", "buddy_open"},
		ActionsSource: "legacy",
		// ConfigVersion stays 0 to represent a pre-version record.
	}
	v := autoClaimView("idx", cfg, true)
	if v["migration_warning"] == "" {
		t.Fatalf("legacy CN list without daily_bonus should surface a warning: %+v", v)
	}
	cfgWithDaily := cfg
	cfgWithDaily.Actions = append([]string(nil), cfg.Actions...)
	cfgWithDaily.Actions = append([]string{"checkin", "daily_bonus"}, cfg.Actions...)
	v2 := autoClaimView("idx", cfgWithDaily, true)
	if v2["migration_warning"] != "" {
		t.Fatalf("list already containing daily_bonus must not warn: %+v", v2)
	}
}

func TestPersistActionProgressFailureStopsBeforeAction(t *testing.T) {
	resetPluginStateForTest(t)
	pluginStateMu.Lock()
	pluginStateSaveErr = errTestPersist
	pluginStateMu.Unlock()
	// Empty action list would be skipped; use a non-CN provider with checkin
	// so the loop reaches the action and must stop before calling upstream.
	acc := &core.Account{Provider: core.ProviderWBCN, UID: "uid-persist-test"}
	cfg := autoClaimConfig{Actions: []string{"checkin"}, IntervalSeconds: 1}
	parts, err := runAutoClaimForAccount(acc, "idx-persist-test", cfg)
	if err == nil {
		t.Fatalf("persist failure not surfaced; parts=%q", parts)
	}
	if got := loadPluginState().AutoClaim["idx-persist-test"]; got.ActionProgress["checkin"] == "succeeded" {
		t.Fatalf("action marked succeeded despite persist failure: %+v", got)
	}
}

func TestPersistActionProgressKeepsProgressOnInjectedWriteError(t *testing.T) {
	resetPluginStateForTest(t)
	pluginStateMu.Lock()
	pluginStateSaveErr = errTestPersist
	pluginStateMu.Unlock()
	// Direct helper call must return the error (not silently ignore).
	err := persistActionProgress("idx-progress", "2026-12-24", map[string]string{"checkin": "succeeded"}, nil)
	if err == nil {
		t.Fatal("persistActionProgress returned nil on injected write failure")
	}
}

func TestAutoClaimViewExposesVersionAndProgressDate(t *testing.T) {
	cfg := autoClaimConfig{Enabled: true, Time: "09:00", ConfigVersion: 2, ActionsSource: "legacy", ProgressDate: "2026-12-24"}
	v := autoClaimView("idx", cfg, true)
	if v["config_version"] != 2 || v["actions_source"] != "legacy" || v["progress_date"] != "2026-12-24" {
		t.Fatalf("view = %+v", v)
	}
}

func TestStampAutoClaimResultNewDayResetsFailCount(t *testing.T) {
	resetPluginStateForTest(t)
	idx := "idx-newday"
	day1 := time.Date(2026, 12, 23, 9, 0, 0, 0, shared.CSTLoc)
	day2 := time.Date(2026, 12, 24, 9, 0, 0, 0, shared.CSTLoc)
	stampAutoClaimResult(idx, "", errTestPersist, day1)
	if got := loadPluginState().AutoClaim[idx]; got.FailCount != 1 {
		t.Fatalf("day1 fail_count = %d", got.FailCount)
	}
	stampAutoClaimResult(idx, "", errTestPersist, day2)
	got := loadPluginState().AutoClaim[idx]
	if got.FailCount != 1 {
		t.Fatalf("new day should start at fail_count 1, got %d", got.FailCount)
	}
}

type testError string

func (e testError) Error() string { return string(e) }

var errTestPersist = testError("injected persist failure")

func TestIsAmbiguousActionErrClassifiesTransportFailures(t *testing.T) {
	cases := []struct {
		msg  string
		want bool
	}{
		{"context deadline exceeded", true},
		{"i/o timeout", true},
		{"context canceled", true},
		{"unexpected EOF", true},
		{"connection reset by peer", true},
		{"http 502: bad gateway", true},
		{"http 400: bad request", false},
		{"code=1001 msg=already claimed", false},
	}
	for _, tc := range cases {
		if got := isAmbiguousActionErr(testError(tc.msg)); got != tc.want {
			t.Errorf("isAmbiguousActionErr(%q) = %v, want %v", tc.msg, got, tc.want)
		}
	}
	if isAmbiguousActionErr(nil) {
		t.Error("nil error must not be ambiguous")
	}
}

func TestNoApplicableActionsReturnsError(t *testing.T) {
	resetPluginStateForTest(t)
	// CodeArts with a custom action list that only contains daily_bonus: it is
	// not applicable for CA, so nothing runs and the run must not look successful.
	acc := &core.Account{Provider: core.ProviderCodeArts, UID: "uid-no-actions"}
	cfg := autoClaimConfig{Actions: []string{"daily_bonus"}, IntervalSeconds: 1}
	parts, err := runAutoClaimForAccount(acc, "idx-no-actions", cfg)
	if err == nil {
		t.Fatalf("no applicable actions returned nil error; parts=%q", parts)
	}
	if got := loadPluginState().AutoClaim["idx-no-actions"]; got.ActionProgress["daily_bonus"] != "skipped" {
		t.Fatalf("non-CN daily_bonus not marked skipped: %+v", got)
	}
}

func TestActionRetryCapStopsAfterLimit(t *testing.T) {
	resetPluginStateForTest(t)
	// Seed the day's progress as failed 3 times so the action must be skipped
	// before any upstream call.
	day := shared.NowCST().Format("2006-01-02")
	_ = updatePluginState(func(st *pluginStateFile) error {
		st.AutoClaim["idx-cap"] = autoClaimConfig{
			Actions:         []string{"checkin"},
			IntervalSeconds: 1,
			ProgressDate:    day,
			ActionProgress:  map[string]string{"checkin": "failed"},
			ActionAttempts:  map[string]int{"checkin": maxActionAttemptsPerDay},
		}
		return nil
	})
	acc := &core.Account{Provider: core.ProviderCodeArts, UID: "uid-cap"}
	parts, _ := runAutoClaimForAccount(acc, "idx-cap", loadPluginState().AutoClaim["idx-cap"])
	if !strings.Contains(parts, "今日重试已达上限:checkin") {
		t.Fatalf("cap reason missing: %q", parts)
	}
}

func TestCheckinNormalizePreservesNoActivity(t *testing.T) {
	res := map[string]any{"ok": false, "status": "no_activity"}
	normalizeCheckinStatus(res)
	if res["status"] != "no_activity" {
		t.Fatalf("no_activity became %v", res["status"])
	}
	res2 := map[string]any{"ok": false, "status": "unconfirmed"}
	normalizeCheckinStatus(res2)
	if res2["status"] != "unconfirmed" {
		t.Fatalf("unconfirmed became %v", res2["status"])
	}
	res3 := map[string]any{"ok": false, "message": "boom"}
	normalizeCheckinStatus(res3)
	if res3["status"] != "failed" {
		t.Fatalf("generic failure became %v", res3["status"])
	}
	res4 := map[string]any{"ok": true, "status": "partial"}
	normalizeCheckinStatus(res4)
	if res4["status"] != "partial" {
		t.Fatalf("partial became %v", res4["status"])
	}
}
