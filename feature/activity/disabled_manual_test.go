package activity

import (
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
)

// Manual growth triggers (single or batch) must include disabled accounts —
// disabling only stops CPA routing and the background tickers; the operator
// may still drive an account by hand.
func TestManualGrowthEntriesIncludesDisabled(t *testing.T) {
	files := []hostauth.HostAuthEntry{
		{AuthIndex: "a1", Name: "enabled"},
		{AuthIndex: "a2", Name: "disabled", Disabled: true},
		{AuthIndex: "a3", Name: "enabled2"},
	}
	// Batch ("all"): all three, including the disabled one.
	all := manualGrowthEntries(files, "all")
	if len(all) != 3 {
		t.Fatalf("batch entries = %d, want 3 (disabled must be included)", len(all))
	}
	// Empty auth_index behaves like batch.
	if got := manualGrowthEntries(files, ""); len(got) != 3 {
		t.Fatalf("empty auth entries = %d, want 3", len(got))
	}
	// Single explicitly addressed disabled account is returned.
	one := manualGrowthEntries(files, "a2")
	if len(one) != 1 || one[0].AuthIndex != "a2" || !one[0].Disabled {
		t.Fatalf("single disabled entry = %+v", one)
	}
	// Unknown single index returns nothing.
	if got := manualGrowthEntries(files, "missing"); len(got) != 0 {
		t.Fatalf("unknown entry returned %d rows", len(got))
	}
}
