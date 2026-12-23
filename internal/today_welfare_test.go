package internal

import (
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// TestTodayWelfareGrantedFor verifies the local-ledger fallback only sums
// today's (CST) typed welfare rows.
func TestTodayWelfareGrantedFor(t *testing.T) {
	acc := &core.Account{Provider: core.ProviderWBCN, UID: "today-welfare-fixture"}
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

	today := shared.TodayCST()
	AddWelfareGrantTypedDeduped(acc, 100, "checkin", "签到奖励", "checkin:"+today, true)
	AddWelfareGrantTypedDeduped(acc, 9, "travel", "猫猫旅行奖励", "travel:today", true)
	// A previous-day row must not count toward today.
	welfareMu.Lock()
	st = LoadCreditHistory()
	a := st.Accounts[key]
	a.Entries = append(a.Entries, CreditHistoryEntry{Time: "2026-12-01 08:00:00", Type: "checkin", Amount: 100, Note: "签到奖励"})
	a.WelfareGranted = RoundCredit(a.WelfareGranted + 100)
	st.Accounts[key] = a
	SaveCreditHistory(st)
	welfareMu.Unlock()

	if got := TodayWelfareGrantedFor(acc); got != 109 {
		t.Fatalf("today welfare = %v, want 109", got)
	}
	if got := WelfareGrantedFor(acc); got != 209 {
		t.Fatalf("all-time welfare = %v, want 209", got)
	}
}
