package schedule

import (
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
)

// TestSchedToggleWired proves the UI toggle gates internal's auto-rebalance hook.
// Regression guard for the bug where SetSchedEnabledHook was never called, so
// ApplySmartSchedulingFor always ran regardless of the toggle.
func TestSchedToggleWired(t *testing.T) {
	orig := schedEnabledFlag
	defer func() { schedEnabledFlag = orig }()

	schedEnabledFlag = 0
	if internal.SchedActive() {
		t.Fatalf("hook should be OFF when toggle off")
	}
	schedEnabledFlag = 1
	if !internal.SchedActive() {
		t.Fatalf("hook should be ON when toggle on")
	}
}

func TestHandleSchedulingCleanupRequiresDisabled(t *testing.T) {
	// When scheduling is enabled, cleanup must be rejected instead of silently
	// restoring priority/weight while smart scheduling still runs.
	orig := schedEnabledFlag
	defer func() { schedEnabledFlag = orig }()
	schedEnabledFlag = 1
	resp := HandleSchedulingCleanup()
	if resp.StatusCode != 409 {
		t.Fatalf("cleanup while enabled status = %d, want 409", resp.StatusCode)
	}
}
