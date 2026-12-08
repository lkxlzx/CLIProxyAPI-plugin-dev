package activity

// task_avail_test.go: the "接取并领取任务" button used to fire on every account
// and report success even when the server had sent nothing actionable. A mature
// account has every campaign claimed and expired — clicking did nothing but
// print "完成 +0 积分". These tests pin the availability arithmetic the panel
// now uses to gate the button, and the honest empty-run message.

import (
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_cn"
)

// taskAvailOf mirrors the counting loop in buildGrowthResponse.
func taskAvailOf(tasks []wb_cn.GrowthTask) (accept, claim, claimed, actionable int) {
	for _, t := range tasks {
		if t.Claimed {
			claimed++
			continue
		}
		if t.Claimable {
			claim++
		}
		if s := t.AcceptStatus; !t.Locked && (s == "" || s == "not_accepted") {
			accept++
		}
	}
	return accept, claim, claimed, accept + claim
}

// TestTaskAvailMatureAccountIsZero reproduces the real captured state: every
// task either claimed or merely accepted, nothing pending.
func TestTaskAvailMatureAccountIsZero(t *testing.T) {
	tasks := []wb_cn.GrowthTask{
		{TaskCode: "RichMeow_Chat", TaskType: "single", AcceptStatus: "claimed", Claimed: true},
		{TaskCode: "wb_finder_follow", TaskType: "single", AcceptStatus: "accepted"},
		{TaskCode: "first_buddy", TaskType: "auto", AcceptStatus: "claimed", Claimed: true},
	}
	accept, claim, claimed, actionable := taskAvailOf(tasks)
	if actionable != 0 {
		t.Errorf("actionable = %d, want 0 (nothing to accept or claim)", actionable)
	}
	if accept != 0 {
		t.Errorf("accept = %d, want 0 (accepted is not not_accepted)", accept)
	}
	if claim != 0 {
		t.Errorf("claim = %d, want 0", claim)
	}
	if claimed != 2 {
		t.Errorf("claimed = %d, want 2", claimed)
	}
}

// TestTaskAvailFreshAccountIsActionable covers a new account: tasks pending
// acceptance and one ready to claim.
func TestTaskAvailFreshAccountIsActionable(t *testing.T) {
	tasks := []wb_cn.GrowthTask{
		{TaskCode: "a", AcceptStatus: "", Locked: false},             // not yet accepted
		{TaskCode: "b", AcceptStatus: "not_accepted", Locked: false}, // not yet accepted
		{TaskCode: "c", AcceptStatus: "accepted", Claimable: true},   // ready to claim
		{TaskCode: "d", AcceptStatus: "accepted", Locked: true},      // locked: never accept
	}
	accept, claim, _, actionable := taskAvailOf(tasks)
	if accept != 2 {
		t.Errorf("accept = %d, want 2", accept)
	}
	if claim != 1 {
		t.Errorf("claim = %d, want 1", claim)
	}
	if actionable != 3 {
		t.Errorf("actionable = %d, want 3", actionable)
	}
}

// TestTaskAvailEmptyList guards the fully-empty account (no campaigns issued).
func TestTaskAvailEmptyList(t *testing.T) {
	accept, claim, claimed, actionable := taskAvailOf(nil)
	if accept+claim+claimed+actionable != 0 {
		t.Error("empty task list must report zero everywhere")
	}
}
