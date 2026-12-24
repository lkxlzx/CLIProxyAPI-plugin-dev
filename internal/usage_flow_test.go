package internal

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

func TestResolveUsageRange(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, shared.CSTLoc)
	cases := []struct {
		key        string
		start, end string
		wantKey    string
		wantStart  string
		wantEnd    string
	}{
		{"today", "", "", "today", "2026-12-23 00:00:00", "2026-12-23 23:59:59"},
		{"7d", "", "", "7d", "2026-12-17 00:00:00", "2026-12-23 23:59:59"},
		{"30d", "", "", "30d", "2026-11-24 00:00:00", "2026-12-23 23:59:59"},
		{"", "", "", "7d", "2026-12-17 00:00:00", "2026-12-23 23:59:59"},
		{"", "2026-12-01 00:00:00", "2026-12-02 00:00:00", "custom", "2026-12-01 00:00:00", "2026-12-02 00:00:00"},
	}
	for _, tc := range cases {
		got := ResolveUsageRange(tc.key, tc.start, tc.end, now)
		if got.Key != tc.wantKey || got.Start != tc.wantStart || got.End != tc.wantEnd {
			t.Errorf("ResolveUsageRange(%q) = %+v, want %s %s..%s", tc.key, got, tc.wantKey, tc.wantStart, tc.wantEnd)
		}
	}
}

func TestGrantTypeForSource(t *testing.T) {
	cases := []struct {
		src, name, wantType, wantNote string
	}{
		{"daily_checkin", "Buddy 加油站签到", "checkin", "签到奖励"},
		{"daily_active_reward", "权益赠送包", "daily", "每日活跃"},
		{"growth_travel", "成长计划奖励", "travel", "猫猫旅行"},
		{"lottery_draw", "连登抽奖", "lottery", "连登抽奖"},
		{"growth_task_Sequential_Tasks_2", "成长任务", "growth", "成长任务：成长任务"},
		{"purchase", "付费包", "", ""},
		{"", "x", "", ""},
	}
	for _, tc := range cases {
		typ, note := grantTypeForSource(tc.src, tc.name)
		if typ != tc.wantType || note != tc.wantNote {
			t.Errorf("grantTypeForSource(%q) = %q/%q, want %q/%q", tc.src, typ, note, tc.wantType, tc.wantNote)
		}
	}
}

// officialGrantRows must derive grant rows from the official package snapshot
// (grantSource + CycleStart + Size), filtered to the requested window, and
// report ok=false when no package snapshot is available.
func TestOfficialGrantRowsFromPackages(t *testing.T) {
	acc := &core.Account{Provider: core.ProviderWBIntl, UID: "usage-flow-fixture", Nickname: "flow"}
	// Use a temporary infoengine cache via the last-good fallback path: store a
	// snapshot and ensure the in-memory cache misses.
	creditLastGoodMu.Lock()
	prev := creditLastGood
	creditLastGood = &creditLastGoodFile{Version: 1, Items: map[string]json.RawMessage{}}
	creditLastGoodMu.Unlock()
	defer func() {
		creditLastGoodMu.Lock()
		creditLastGood = prev
		creditLastGoodMu.Unlock()
	}()
	Info.Invalidate(acc)

	snap := &core.CreditSnapshot{
		Packages: []core.CreditPackage{
			{Name: "权益赠送包", Size: 25, GrantSource: "daily_active_reward", CycleStart: "2026-12-22 01:00:00", CycleEnd: "2027-01-22 01:00:00"},
			{Name: "Buddy 加油站签到", Size: 100, GrantSource: "daily_checkin", CycleStart: "2026-12-20 05:00:00", CycleEnd: "2027-01-20 05:00:00"},
			{Name: "付费包", Size: 500, GrantSource: "purchase", CycleStart: "2026-12-21 00:00:00", CycleEnd: "2027-01-21 00:00:00"},
			{Name: "过期签到", Size: 100, GrantSource: "daily_checkin", CycleStart: "2026-11-01 05:00:00", CycleEnd: "2026-12-01 05:00:00"},
		},
	}
	CreditLastGoodSave(string(acc.Provider), acc.UID, snap)

	rows, ok := officialGrantRows(acc, "2026-12-17 00:00:00", "2026-12-23 23:59:59")
	if !ok {
		t.Fatal("expected grant rows from package snapshot")
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %+v, want 2 in-window welfare grants", rows)
	}
	// Newest first is done by MergedCreditHistory; check the row contents.
	byType := map[string]UsageRow{}
	for _, r := range rows {
		byType[r.Type] = r
		if r.Source != "official" {
			t.Errorf("source = %q want official", r.Source)
		}
	}
	if r, ok := byType["daily"]; !ok || r.Amount != 25 || r.Time != "2026-12-22 01:00:00" || r.Note != "每日活跃" {
		t.Errorf("daily row = %+v", byType["daily"])
	}
	if r, ok := byType["checkin"]; !ok || r.Amount != 100 || r.Note != "签到奖励" {
		t.Errorf("checkin row = %+v", byType["checkin"])
	}
}

// MergedCreditHistory must fall back to the local ledger when the account has
// no official ledger/package data (e.g. a synthetic CodeArts account).
func TestMergedCreditHistoryFallsBackToLocal(t *testing.T) {
	acc := &core.Account{Provider: core.ProviderCodeArts, UID: "usage-fallback-fixture"}
	key := CreditKey(string(acc.Provider), acc.UID)
	defer func() {
		welfareMu.Lock()
		st := LoadCreditHistory()
		delete(st.Accounts, key)
		SaveCreditHistory(st)
		welfareMu.Unlock()
	}()
	welfareMu.Lock()
	st := LoadCreditHistory()
	delete(st.Accounts, key)
	SaveCreditHistory(st)
	welfareMu.Unlock()
	RecordCreditSnapshot(acc, "idx", "id", 100, 0, 100, nil)
	today := shared.TodayCST()
	AddWelfareGrantTypedDeduped(acc, 100, "checkin", "签到奖励", "checkin:"+today, true)

	rows, source := MergedCreditHistory(acc, today+" 00:00:00", today+" 23:59:59")
	if source != "local" {
		t.Fatalf("source = %q want local", source)
	}
	found := false
	for _, r := range rows {
		if r.Type == "checkin" && r.Amount == 100 {
			found = true
		}
	}
	if !found {
		t.Fatalf("local checkin row missing: %+v", rows)
	}
}
