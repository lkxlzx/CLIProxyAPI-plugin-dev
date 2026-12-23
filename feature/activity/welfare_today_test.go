package activity

import (
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// TestSumWelfarePackagesToday pins the "今日已获取福利积分" arithmetic: only
// welfare-sourced packages whose CycleStart falls on today's CST date count,
// and paid/plan packages never count.
func TestSumWelfarePackagesToday(t *testing.T) {
	today := shared.TodayCST()
	pkgs := []core.CreditPackage{
		{Name: "checkin", Size: 100, GrantSource: "daily_checkin", CycleStart: today + " 08:00:00"},
		{Name: "travel", Size: 9, GrantSource: "growth_travel", CycleStart: today + " 09:00:00"},
		{Name: "old", Size: 100, GrantSource: "daily_checkin", CycleStart: "2026-12-01 08:00:00"},
		{Name: "paid", Size: 500, GrantSource: "purchase", CycleStart: today + " 00:00:00"},
		{Name: "no-source", Size: 50, CycleStart: today + " 00:00:00"},
	}
	if got := sumWelfarePackages(pkgs, today); got != 109 {
		t.Fatalf("today welfare = %v, want 109", got)
	}
	if got := sumWelfarePackages(pkgs, ""); got != 209 {
		t.Fatalf("total welfare = %v, want 209", got)
	}
}

// TestSumWelfarePackagesEmpty ensures a day with no grants reports zero (not a
// stale all-time total).
func TestSumWelfarePackagesEmpty(t *testing.T) {
	pkgs := []core.CreditPackage{
		{Name: "old", Size: 100, GrantSource: "daily_checkin", CycleStart: "2026-12-01 08:00:00"},
	}
	if got := sumWelfarePackages(pkgs, shared.TodayCST()); got != 0 {
		t.Fatalf("today welfare = %v, want 0", got)
	}
}
