package wb_cn

// billing_paths_test.go: regression guard for the 2026-12-08 live audit.
//
// The credit endpoints were prefixed with "/v2/billing/...", which the upstream
// answers with 404 — so FetchCredits silently fell through to the paid/free
// package sources and every account reported groups=0 / serverTotal=0 /
// planName="" while the totals still looked plausible. Verified against the
// real account: "/v2/..." -> 404, "/billing/..." -> 200.
//
// checkin-activity-status is the exception: both forms answer 200, and the
// captured traffic uses /v2, so it keeps the prefix.

import (
	"strings"
	"testing"
)

func TestCreditPathsHaveNoV2Prefix(t *testing.T) {
	paths := map[string]string{
		"summary":    creditsSummaryPath,
		"paid":       creditsPaidPath,
		"free":       creditsFreePath,
		"enterprise": creditsEnterprisePath,
		"legacy":     creditsLegacyPath,
		"usage":      usageDetailPath,
	}
	for name, p := range paths {
		if strings.HasPrefix(p, "/v2/") {
			t.Errorf("%s path %q must not start with /v2 (upstream 404s)", name, p)
		}
		if !strings.HasPrefix(p, "/billing/meter/") {
			t.Errorf("%s path %q should live under /billing/meter/", name, p)
		}
	}
}

// TestCheckinPathKeepsV2 documents why checkin is exempt: the captured client
// traffic uses the /v2 form and the server accepts it.
func TestCheckinPathKeepsV2(t *testing.T) {
	if !strings.HasPrefix(checkinStatusPath, "/v2/billing/meter/") {
		t.Errorf("checkinStatusPath = %q, want the /v2 form the client uses", checkinStatusPath)
	}
}
