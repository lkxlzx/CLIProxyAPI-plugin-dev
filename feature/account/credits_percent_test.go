package account

// credits_percent_test.go pins the 额度-column contract: the 2.5s credit poll
// (HandleAccountsCredits) must carry usedPercent, because the UI's percentage
// text and progress bar read account.credits.usedPercent — NOT remain_percent.
//
// Regression background: the poll used to return only remain_percent, so the
// bar stayed stuck at 0.0% after the first paint while 总积分/已用量/剩余量 were
// already populated from that same poll (the exact symptom reported against
// CodeArts accounts: numbers present, 额度 shows 0.0%).

import (
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

func TestCreditSnapshotUsedPercentPopulated(t *testing.T) {
	snap := &core.CreditSnapshot{Remain: 100, Used: 500, Size: 600}
	snap.Finalize()
	if snap.Percent != 16 { // floor(100/600*100) = 16
		t.Errorf("remain percent = %v, want 16", snap.Percent)
	}
	if snap.UsedPercent != 83 { // round(500/600*100) = 83
		t.Errorf("used percent = %v, want 83", snap.UsedPercent)
	}
	// The zero-division guard must not leave UsedPercent at a stale 0 for a
	// fully-consumed account where Size is derived from Remain+Used.
	empty := &core.CreditSnapshot{Remain: 0, Used: 600}
	empty.Finalize()
	if empty.UsedPercent != 100 || empty.Percent != 0 {
		t.Errorf("empty account percent=%v usedPercent=%v, want 0/100", empty.Percent, empty.UsedPercent)
	}
}

// The list and detail endpoints must emit the same credits shape. The detail
// endpoint once serialized the raw CreditSnapshot struct (percent/updated), so
// a detail refresh reset the UI's remain_percent to 0 while the balance stayed.
func TestCreditSnapshotViewAliases(t *testing.T) {
	snap := &core.CreditSnapshot{Remain: 294.67, Used: 55.33, Size: 350, Updated: "2026-12-18 09:00:00"}
	snap.Finalize()
	v := creditSnapshotView(snap)
	if v["remain_percent"] != snap.Percent || v["percent"] != snap.Percent {
		t.Errorf("percent aliases mismatch: remain_percent=%v percent=%v want %v", v["remain_percent"], v["percent"], snap.Percent)
	}
	if v["usedPercent"] != snap.UsedPercent {
		t.Errorf("usedPercent=%v want %v", v["usedPercent"], snap.UsedPercent)
	}
	if v["updated_at"] != snap.Updated || v["updated"] != snap.Updated {
		t.Errorf("updated aliases mismatch: updated_at=%v updated=%v", v["updated_at"], v["updated"])
	}
	if snap.Percent != 84 { // floor(294.67/350*100)
		t.Errorf("remain percent=%v want 84", snap.Percent)
	}
}

// The account detail endpoint must expose a period-filtered token_quota view:
// daily usage is today's CST bucket, not the lifetime cumulative total.
func TestTokenQuotaViewFiltersByPeriodWindow(t *testing.T) {
	yesterday := shared.NowCST().AddDate(0, 0, -1).Format("2006-01-02")
	today := shared.NowCST().Format("2006-01-02")
	month := shared.NowCST().Format("2006-01")
	fields := map[string]any{
		"token_quota": map[string]any{
			"enabled":      true,
			"limit_tokens": float64(200000000),
			"period":       "daily",
			"model_limits": map[string]any{"deepseek-v4.1-flash": float64(200000000)},
			"used_tokens":  float64(210000000), // lifetime cumulative
			"periods": map[string]any{
				"daily": map[string]any{
					yesterday: map[string]any{"models": map[string]any{"deepseek-v4.1-flash": map[string]any{"used_tokens": float64(150000000), "input_tokens": float64(100000000), "output_tokens": float64(50000000), "requests": float64(3)}}},
					today:     map[string]any{"models": map[string]any{"deepseek-v4.1-flash": map[string]any{"used_tokens": float64(60000000), "input_tokens": float64(40000000), "output_tokens": float64(20000000), "requests": float64(2)}}},
				},
				"monthly": map[string]any{
					month: map[string]any{"models": map[string]any{"deepseek-v4.1-flash": map[string]any{"used_tokens": float64(210000000), "input_tokens": float64(140000000), "output_tokens": float64(70000000), "requests": float64(5)}}},
				},
			},
		},
	}
	v := tokenQuotaView(fields)
	if v == nil {
		t.Fatal("nil tokenQuotaView")
	}
	if got := v["used_tokens"]; got != int64(60000000) {
		t.Fatalf("daily used_tokens=%v want 60,000,000", got)
	}
	if got := v["remaining"]; got != int64(140000000) {
		t.Fatalf("daily remaining=%v want 140,000,000", got)
	}
	models, _ := v["models"].(map[string]any)
	if len(models) != 1 {
		t.Fatalf("models=%v want one row", models)
	}

	// Monthly period selects the month bucket (both days).
	fields["token_quota"].(map[string]any)["period"] = "monthly"
	v = tokenQuotaView(fields)
	if got := v["used_tokens"]; got != int64(210000000) {
		t.Fatalf("monthly used_tokens=%v want 210,000,000", got)
	}
	// Total period uses the lifetime counters.
	fields["token_quota"].(map[string]any)["period"] = "total"
	v = tokenQuotaView(fields)
	if got := v["used_tokens"]; got != int64(210000000) {
		t.Fatalf("total used_tokens=%v want 210,000,000", got)
	}
}
