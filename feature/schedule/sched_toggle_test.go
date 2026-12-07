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
