package internal

import (
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
)

// MinExpiringDays must IGNORE already-expired packages (Days<0) when a valid one
// exists — otherwise a lingering expired package pins priority to 100 ("expires
// today") even when the real nearest package is 30 days out.
func TestMinExpiringDaysIgnoresExpired(t *testing.T) {
	snap := &core.CreditSnapshot{Packages: []core.CreditPackage{
		{Remain: 100, Days: -5}, // expired, still carries credits
		{Remain: 50, Days: 30},  // nearest valid
	}}
	d, ok := MinExpiringDays(snap)
	if !ok || d != 30 {
		t.Fatalf("got (%d,%v), want (30,true)", d, ok)
	}
	// All valid packages expired → urgent (0,true).
	allExp := &core.CreditSnapshot{Packages: []core.CreditPackage{{Remain: 10, Days: -1}}}
	if d, ok := MinExpiringDays(allExp); !ok || d != 0 {
		t.Fatalf("all-expired got (%d,%v), want (0,true)", d, ok)
	}
	// No remaining credits → not ok.
	empty := &core.CreditSnapshot{Packages: []core.CreditPackage{{Remain: 0, Days: 3}}}
	if _, ok := MinExpiringDays(empty); ok {
		t.Fatalf("zero-remain should be !ok")
	}
}
