package activity

import (
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_cn"
)

// TestGrowthTaskStateTable pins the unified task-state derivation: explicit
// upstream flags are authoritative, progress-derived completion is honored,
// and non-actionable states keep an explanatory reason instead of being
// silently treated as executable.
func TestGrowthTaskStateTable(t *testing.T) {
	cases := []struct {
		name       string
		task       wb_cn.GrowthTask
		wantState  string
		wantReason string
	}{
		{"claimed flag", wb_cn.GrowthTask{TaskCode: "a", Claimed: true}, "claimed", ""},
		{"claimed status", wb_cn.GrowthTask{TaskCode: "a", AcceptStatus: "claimed"}, "claimed", ""},
		{"locked", wb_cn.GrowthTask{TaskCode: "a", Locked: true}, "locked", "task_locked"},
		{"explicit claimable", wb_cn.GrowthTask{TaskCode: "a", Claimable: true, AcceptStatus: "completed"}, "claimable", ""},
		{"claimable overrides progress", wb_cn.GrowthTask{TaskCode: "a", Claimable: true, AcceptStatus: "accepted", Target: 5, Current: 1}, "claimable", "upstream_claimable_overrides_progress"},
		{"completed status", wb_cn.GrowthTask{TaskCode: "a", AcceptStatus: "completed"}, "claimable", "status_completed"},
		{"target reached", wb_cn.GrowthTask{TaskCode: "a", AcceptStatus: "accepted", Target: 3, Current: 3}, "claimable", "target_reached"},
		{"not accepted empty", wb_cn.GrowthTask{TaskCode: "a", AcceptStatus: ""}, "accept", "not_accepted"},
		{"not accepted explicit", wb_cn.GrowthTask{TaskCode: "a", AcceptStatus: "not_accepted"}, "accept", "not_accepted"},
		{"accepted", wb_cn.GrowthTask{TaskCode: "a", AcceptStatus: "accepted"}, "accepted", "in_progress"},
		{"doing", wb_cn.GrowthTask{TaskCode: "a", AcceptStatus: "doing"}, "accepted", "in_progress"},
		{"unknown status", wb_cn.GrowthTask{TaskCode: "a", AcceptStatus: "mystery"}, "unknown", "unrecognized_status:mystery"},
	}
	for _, tc := range cases {
		state, reason := growthTaskState(tc.task)
		if state != tc.wantState || reason != tc.wantReason {
			t.Errorf("%s: got (%q,%q) want (%q,%q)", tc.name, state, reason, tc.wantState, tc.wantReason)
		}
	}
}

func TestGrowthTaskAvailUsesCanonicalState(t *testing.T) {
	tasks := []wb_cn.GrowthTask{
		{TaskCode: "a", AcceptStatus: ""},
		{TaskCode: "b", AcceptStatus: "not_accepted"},
		{TaskCode: "c", AcceptStatus: "completed", Target: 2, Current: 2},
		{TaskCode: "d", AcceptStatus: "claimed", Claimed: true},
		{TaskCode: "e", AcceptStatus: "accepted", Locked: true},
	}
	avail := growthTaskAvail(tasks)
	if avail["accept"] != 2 || avail["claim"] != 1 || avail["claimed"] != 1 || avail["actionable"] != 3 {
		t.Fatalf("avail = %+v", avail)
	}
	// Accept candidate selection must match the canonical state (no locked,
	// no already-claimed, no progress-only claimable).
	codes := growthAcceptCandidateCodes(tasks)
	if len(codes) != 2 || codes[0] != "a" || codes[1] != "b" {
		t.Fatalf("accept codes = %v", codes)
	}
}

func TestGrowthTaskStateExplicitClaimableWithProgressMismatchReason(t *testing.T) {
	// Explicit claimable=true with target not met must still be claimable but
	// carry a reason so the UI can explain the upstream override.
	state, reason := growthTaskState(wb_cn.GrowthTask{TaskCode: "x", Claimable: true, AcceptStatus: "accepted", Target: 10, Current: 2})
	if state != "claimable" || reason == "" {
		t.Fatalf("got state=%q reason=%q", state, reason)
	}
}

func TestGrowthTaskExplicitClaimableFalseOverridesProgress(t *testing.T) {
	// Upstream explicitly says claimable=false even though progress reached
	// target: must NOT be derived as claimable.
	task := wb_cn.GrowthTask{TaskCode: "x", AcceptStatus: "accepted", Target: 3, Current: 3, Claimable: false, ClaimableExplicit: true}
	state, reason := growthTaskState(task)
	if state != "accepted" || reason != "explicit_claimable_false" {
		t.Fatalf("got state=%q reason=%q", state, reason)
	}
	// Explicit claimable=true still wins even with low progress.
	task2 := wb_cn.GrowthTask{TaskCode: "x", AcceptStatus: "accepted", Target: 5, Current: 1, Claimable: true, ClaimableExplicit: true}
	state, _ = growthTaskState(task2)
	if state != "claimable" {
		t.Fatalf("explicit claimable=true state=%q", state)
	}
	// Explicit claimed=true wins over status.
	task3 := wb_cn.GrowthTask{TaskCode: "x", AcceptStatus: "completed", Claimed: true, ClaimedExplicit: true}
	state, _ = growthTaskState(task3)
	if state != "claimed" {
		t.Fatalf("explicit claimed=true state=%q", state)
	}
}
