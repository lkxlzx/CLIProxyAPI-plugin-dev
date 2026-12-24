package internal

import (
	"testing"
)

func TestRecentRequestErrorClassification(t *testing.T) {
	cases := []struct {
		status    string
		wantNil   bool
		wantKind  string
		transient bool
	}{
		{"", true, "", false},
		{"ok", true, "", false},
		{"success", true, "", false},
		{"auth", false, "auth", false},
		{"quota", false, "quota", true},
		{"failed", false, "failed", true},
		{"error", false, "error", true},
		{"mixed", false, "mixed", true},
		{"weird", false, "other", true},
	}
	for _, tc := range cases {
		view := map[string]any{"latest_request_status": tc.status, "status_message": "boom"}
		got := recentRequestError(view)
		if tc.wantNil {
			if got != nil {
				t.Errorf("status %q: got %+v want nil", tc.status, got)
			}
			continue
		}
		if got == nil {
			t.Fatalf("status %q: got nil", tc.status)
		}
		if got["kind"] != tc.wantKind || got["transient"] != tc.transient {
			t.Errorf("status %q: kind=%v transient=%v want %q/%v", tc.status, got["kind"], got["transient"], tc.wantKind, tc.transient)
		}
	}
}

func TestEffectiveStatusTreatsAuthAsErrorButNotQuota(t *testing.T) {
	base := map[string]any{"disabled": false, "status": "active"}
	base["latest_request_status"] = "auth"
	if got := EffectiveStatus(base); got != "error" {
		t.Errorf("auth latest status = %q want error", got)
	}
	base["latest_request_status"] = "quota"
	if got := EffectiveStatus(base); got == "error" {
		t.Errorf("quota (429) latest status must not be permanent error, got %q", got)
	}
	base["latest_request_status"] = "failed"
	if got := EffectiveStatus(base); got == "error" {
		t.Errorf("generic failed must not be permanent error, got %q", got)
	}
}

func TestStatusUISeparatesRecentErrorAndEligibility(t *testing.T) {
	it := map[string]any{
		"disabled": false, "status": "active",
		"last_status": "quota", "last_message": "rate limited",
	}
	ui := StatusUI(it)
	if ui["effective_status"] != "active" {
		t.Fatalf("effective_status = %v want active (host active, transient 429)", ui["effective_status"])
	}
	re, _ := ui["recent_error"].(map[string]any)
	if re == nil || re["kind"] != "quota" || re["transient"] != true {
		t.Fatalf("recent_error = %+v", re)
	}
	if ui["scheduling_eligible"] != true {
		t.Fatalf("scheduling_eligible = %v want true", ui["scheduling_eligible"])
	}
	disabled := map[string]any{"disabled": true, "status": "disabled"}
	ui2 := StatusUI(disabled)
	if ui2["scheduling_eligible"] != false {
		t.Fatalf("disabled scheduling_eligible = %v want false", ui2["scheduling_eligible"])
	}
}
