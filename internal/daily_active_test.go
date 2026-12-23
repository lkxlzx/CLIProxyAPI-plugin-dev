package internal

import (
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
)

// The intl daily-activity reward lands as a daily_active_reward credit package
// the next day. The ledger must record it as a typed 每日活跃奖励 row using the
// package's real size (30 before the upstream change, 25 after), and must not
// emit a duplicate generic 积分增加 row for the same balance rise.
func TestRecordCreditSnapshotDetectsDailyActiveReward(t *testing.T) {
	acc := &core.Account{Provider: core.ProviderWBIntl, UID: "intl-daily-active-fixture"}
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

	// Baseline: 100 free-plan credits, no daily-active package yet.
	basePkgs := []map[string]any{
		{"name": "免费版订阅", "size": 100.0, "remain": 100.0, "used": 0.0, "cycle_end": "2026-12-31 23:59:59", "grant_source": ""},
	}
	RecordCreditSnapshot(acc, "idx", "id", 100, 0, 100, basePkgs)

	// Next day the reward package arrives: +25, source daily_active_reward.
	curPkgs := []map[string]any{
		basePkgs[0],
		{"name": "权益赠送包", "size": 25.0, "remain": 25.0, "used": 0.0, "cycle_end": "2027-01-23 01:00:00", "grant_source": "daily_active_reward"},
	}
	if !RecordCreditSnapshot(acc, "idx", "id", 125, 0, 125, curPkgs) {
		t.Fatal("daily active reward snapshot should report change")
	}
	entries := CreditHistoryFor(acc)
	if len(entries) != 2 {
		t.Fatalf("entries = %+v, want snapshot + one daily row", entries)
	}
	if entries[1]["type"] != "daily" || entries[1]["amount"] != 25.0 || entries[1]["note"] != "每日活跃奖励" {
		t.Fatalf("daily entry = %+v", entries[1])
	}
	if got := WelfareGrantedFor(acc); got != 25 {
		t.Fatalf("welfare total = %v want 25", got)
	}
	// Same packages polled again: no duplicate row.
	if RecordCreditSnapshot(acc, "idx", "id", 125, 0, 125, curPkgs) {
		t.Fatal("unchanged poll must not report change")
	}
	if n := len(CreditHistoryFor(acc)); n != 2 {
		t.Fatalf("duplicate daily row appended: %d", n)
	}
	// A 30-credit package (pre-change upstream) is likewise recorded at its
	// real size — the amount is never hardcoded.
	curPkgs2 := append(append([]map[string]any{}, curPkgs...),
		map[string]any{"name": "权益赠送包", "size": 30.0, "remain": 30.0, "used": 0.0, "cycle_end": "2027-01-24 01:00:00", "grant_source": "daily_active_reward"})
	RecordCreditSnapshot(acc, "idx", "id", 155, 0, 155, curPkgs2)
	entries = CreditHistoryFor(acc)
	if len(entries) != 3 || entries[2]["type"] != "daily" || entries[2]["amount"] != 30.0 {
		t.Fatalf("second daily entry = %+v", entries)
	}
}

// A daily_active_reward package already present at baseline (first snapshot
// after upgrade) must not be backfilled as a brand-new grant.
func TestRecordCreditSnapshotNoBackfillForExistingDailyPackage(t *testing.T) {
	acc := &core.Account{Provider: core.ProviderWBIntl, UID: "intl-daily-backfill-fixture"}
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

	pkgs := []map[string]any{
		{"name": "权益赠送包", "size": 30.0, "remain": 30.0, "used": 0.0, "cycle_end": "2027-01-23 01:00:00", "grant_source": "daily_active_reward"},
	}
	RecordCreditSnapshot(acc, "idx", "id", 30, 0, 30, pkgs)
	RecordCreditSnapshot(acc, "idx", "id", 30, 0, 30, pkgs)
	entries := CreditHistoryFor(acc)
	if len(entries) != 1 || entries[0]["type"] != "snapshot" {
		t.Fatalf("existing daily package was backfilled: %+v", entries)
	}
}

func TestDailyActiveRewardFromSnapshot(t *testing.T) {
	if got := dailyActiveRewardFromSnapshot(nil); got != dailyActiveRewardDefault {
		t.Fatalf("nil snapshot = %v want %v", got, dailyActiveRewardDefault)
	}
	if got := dailyActiveRewardFromSnapshot(&core.CreditSnapshot{Packages: []core.CreditPackage{{Name: "x", Size: 100}}}); got != dailyActiveRewardDefault {
		t.Fatalf("no daily package = %v want %v", got, dailyActiveRewardDefault)
	}
	snap := &core.CreditSnapshot{Packages: []core.CreditPackage{
		{Name: "old", Size: 30, GrantSource: "daily_active_reward"},
		{Name: "new", Size: 25, GrantSource: "daily_active_reward"},
		{Name: "other", Size: 100, GrantSource: "daily_checkin"},
	}}
	if got := dailyActiveRewardFromSnapshot(snap); got != 30 {
		t.Fatalf("daily reward = %v want 30 (largest observed package)", got)
	}
	only25 := &core.CreditSnapshot{Packages: []core.CreditPackage{{Name: "new", Size: 25, GrantSource: "daily_active_reward"}}}
	if got := dailyActiveRewardFromSnapshot(only25); got != 25 {
		t.Fatalf("daily reward = %v want 25", got)
	}
}

// A daily_active_reward package arriving in the same poll as a consumption must
// still produce its typed row; the consume and the grant are independent facts.
func TestRecordCreditSnapshotDailyActiveWithConcurrentConsume(t *testing.T) {
	acc := &core.Account{Provider: core.ProviderWBIntl, UID: "intl-daily-consume-fixture"}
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

	basePkgs := []map[string]any{
		{"name": "免费版订阅", "size": 100.0, "remain": 100.0, "used": 0.0, "cycle_end": "2026-12-31 23:59:59", "grant_source": ""},
	}
	RecordCreditSnapshot(acc, "idx", "id", 100, 0, 100, basePkgs)

	// Same poll: +25 daily package arrives AND 10 credits are consumed.
	curPkgs := []map[string]any{
		{"name": "免费版订阅", "size": 100.0, "remain": 90.0, "used": 10.0, "cycle_end": "2026-12-31 23:59:59", "grant_source": ""},
		{"name": "权益赠送包", "size": 25.0, "remain": 25.0, "used": 0.0, "cycle_end": "2027-01-23 01:00:00", "grant_source": "daily_active_reward"},
	}
	RecordCreditSnapshot(acc, "idx", "id", 115, 10, 125, curPkgs)
	entries := CreditHistoryFor(acc)
	var hasConsume, hasDaily bool
	for _, e := range entries {
		if e["type"] == "consume" {
			hasConsume = true
		}
		if e["type"] == "daily" && e["amount"] == 25.0 {
			hasDaily = true
		}
	}
	if !hasConsume || !hasDaily {
		t.Fatalf("expected both consume and daily rows, got %+v", entries)
	}
}
