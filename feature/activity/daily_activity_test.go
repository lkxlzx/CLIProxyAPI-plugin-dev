package activity

import (
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
)

// The scheduled auto-claim default for WB CN must include the daily activity
// action; without it the scheduled run never triggers the daily model request
// that lights the consecutive-login streak.
func TestDefaultAutoActionsCNIncludesDailyBonus(t *testing.T) {
	actions := defaultAutoActions(core.ProviderWBCN)
	found := false
	for _, a := range actions {
		if a == "daily_bonus" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("CN default actions %v missing daily_bonus", actions)
	}
	// Intl/CodeArts default to check-in only.
	for _, prov := range []core.Provider{core.ProviderWBIntl, core.ProviderCodeArts} {
		got := defaultAutoActions(prov)
		if len(got) != 1 || got[0] != "checkin" {
			t.Errorf("default actions for %s = %v, want [checkin]", prov, got)
		}
	}
}

func TestCNDailyActivityNilAccount(t *testing.T) {
	if err := cnDailyActivity(nil, ""); err == nil {
		t.Fatal("nil account must return an error")
	}
}
