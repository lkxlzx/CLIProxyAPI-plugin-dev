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
