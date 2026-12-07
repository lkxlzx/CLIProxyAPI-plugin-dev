package internal

import (
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
)

func TestComputeAutoPriority(t *testing.T) {
	p := DefaultSchedPrefs()
	cases := []struct {
		days int
		want int64
	}{
		{0, 100}, {15, 50}, {30, 0}, {60, 0}, {-5, 100},
	}
	for _, c := range cases {
		// Remain>0 — MinExpiringDays only considers packages that still carry
		// credits (a zero-remain package is spent and irrelevant to scheduling).
		snap := &core.CreditSnapshot{Packages: []core.CreditPackage{{Days: c.days, Remain: 1}}}
		if got := ComputeAutoPriority(snap, p); got != c.want {
			t.Errorf("priority(days=%d)=%d want %d", c.days, got, c.want)
		}
	}
	if got := ComputeAutoPriority(nil, p); got != 0 {
		t.Errorf("priority(nil)=%d want 0", got)
	}
}

func TestComputeAutoWeight(t *testing.T) {
	p := DefaultSchedPrefs()
	snap := &core.CreditSnapshot{Packages: []core.CreditPackage{
		{Days: 5, Remain: 900}, {Days: 20, Remain: 9999},
	}}
	if got := ComputeAutoWeight(snap, p); got != 3 {
		t.Errorf("weight=%d want 3", got)
	}
	snap2 := &core.CreditSnapshot{Packages: []core.CreditPackage{{Days: 3, Remain: 100}}}
	if got := ComputeAutoWeight(snap2, p); got != 1 {
		t.Errorf("weight min=%d want 1", got)
	}
}
