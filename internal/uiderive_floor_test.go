package internal

import (
	"testing"
)

func TestAccountUIFloorTriggerBoundaries(t *testing.T) {
	cases := []struct {
		name      string
		view      map[string]any
		wantTrip  bool
		wantRisk  bool
		wantKnown bool
	}{
		{
			name: "below floor trips",
			view: map[string]any{
				"credits_floor": float64(300),
				"credits":       map[string]any{"remain": float64(299), "size": float64(1000), "remain_percent": float64(29.9), "usedPercent": float64(70.1)},
			},
			wantTrip: true, wantRisk: false, wantKnown: true,
		},
		{
			name: "equal floor trips",
			view: map[string]any{
				"credits_floor": float64(300),
				"credits":       map[string]any{"remain": float64(300), "size": float64(1000), "remain_percent": float64(30), "usedPercent": float64(70)},
			},
			wantTrip: true, wantRisk: false, wantKnown: true,
		},
		{
			name: "zero remain trips",
			view: map[string]any{
				"credits_floor": float64(300),
				"credits":       map[string]any{"remain": float64(0), "size": float64(1000), "remain_percent": float64(0), "usedPercent": float64(100)},
			},
			wantTrip: true, wantRisk: true, wantKnown: true,
		},
		{
			name: "above floor not tripped",
			view: map[string]any{
				"credits_floor": float64(300),
				"credits":       map[string]any{"remain": float64(301), "size": float64(1000), "remain_percent": float64(30.1), "usedPercent": float64(69.9)},
			},
			wantTrip: false, wantRisk: false, wantKnown: true,
		},
		{
			name: "unlimited never trips or risks",
			view: map[string]any{
				"credits_floor": float64(300),
				"credits":       map[string]any{"remain": float64(-1), "size": float64(-1), "remain_percent": float64(0), "usedPercent": float64(0), "unlimited": true},
			},
			wantTrip: false, wantRisk: false, wantKnown: true,
		},
		{
			name: "unknown credits never trips or risks",
			view: map[string]any{
				"credits_floor": float64(300),
			},
			wantTrip: false, wantRisk: false, wantKnown: false,
		},
	}
	for _, tc := range cases {
		ui := AccountUI(tc.view)
		if got := ui["floor_triggered"].(bool); got != tc.wantTrip {
			t.Errorf("%s: floor_triggered=%v want %v", tc.name, got, tc.wantTrip)
		}
		if got := ui["quota_risk"].(bool); got != tc.wantRisk {
			t.Errorf("%s: quota_risk=%v want %v", tc.name, got, tc.wantRisk)
		}
	}
}

func TestAccountCreditsUIUnknownNotRisk(t *testing.T) {
	ui := AccountCreditsUI(map[string]any{})
	if ui["quota_risk"] != false || ui["quota_low"] != false {
		t.Fatalf("unknown credits flagged risk/low: %+v", ui)
	}
	ui = AccountCreditsUI(map[string]any{"remain": 0.0, "size": 100.0, "remain_percent": 0.0, "usedPercent": 100.0})
	if ui["quota_risk"] != true {
		t.Fatalf("real zero balance not flagged risk: %+v", ui)
	}
}

func TestSchedulingGateAcrossPanelProjections(t *testing.T) {
	for _, tc := range []struct {
		name     string
		fields   map[string]any
		status   string
		eligible bool
	}{
		{"active", nil, "active", true},
		{"disabled flag", map[string]any{"disabled": true}, "disabled", false},
		{"disabled status", map[string]any{"status": "disabled"}, "disabled", false},
		{"unavailable flag", map[string]any{"unavailable": true}, "error", false},
		{"unavailable status", map[string]any{"status": "unavailable"}, "error", false},
		{"pending", map[string]any{"status": "pending"}, "pending", false},
		{"refreshing", map[string]any{"status": "refreshing"}, "pending", false},
		{"pending index", map[string]any{"auth_index": ""}, "pending", false},
		{"pending state", map[string]any{"credential_state": "pending_index"}, "pending", false},
		{"auth failure", map[string]any{"latest_request_status": "auth"}, "error", false},
		{"explicit trigger", map[string]any{"floor_triggered": true}, "active", false},
		{"floor endpoint trigger", map[string]any{"trigger": true}, "active", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			view := map[string]any{"auth_index": "fixture", "status": "active", "latest_request_status": "success"}
			for key, value := range tc.fields {
				view[key] = value
			}
			ui := AccountUI(view)
			status := StatusUI(view)
			if ui["effective_status"] != tc.status || status["effective_status"] != tc.status {
				t.Fatalf("account/status effective statuses = %v/%v, want %s", ui["effective_status"], status["effective_status"], tc.status)
			}
			for source, fields := range map[string]map[string]any{"account": ui, "credits": AccountCreditsUI(view), "status": status} {
				if fields["scheduling_eligible"] != tc.eligible {
					t.Errorf("%s eligibility = %v, want %t", source, fields["scheduling_eligible"], tc.eligible)
				}
			}
			if _, ok := status["floor_triggered"]; ok {
				t.Fatal("status poll must not replace cached floor qualification")
			}
		})
	}
}

func TestSchedulingFloorPollAndSummary(t *testing.T) {
	var views []map[string]any
	for _, tc := range []struct {
		remain any
		trips  bool
	}{{0, true}, {300, true}, {301, false}, {-1, false}, {nil, false}} {
		credits := map[string]any{"remain": tc.remain, "size": 1000}
		view := map[string]any{"status": "active", "credits_floor": 300, "credits": credits, "success": 1}
		ui := AccountUI(view)
		poll := AccountCreditsUI(map[string]any{"status": "active", "credits_floor": 300, "remain": tc.remain, "size": 1000})
		for _, fields := range []map[string]any{ui, poll, StatusUI(view)} {
			if fields["scheduling_eligible"] != !tc.trips {
				t.Errorf("remain=%v eligibility=%v", tc.remain, fields["scheduling_eligible"])
			}
		}
		if poll["floor_active"] != true || poll["floor_triggered"] != tc.trips || ui["floor_triggered"] != tc.trips {
			t.Errorf("remain=%v trigger: account=%v poll=%v", tc.remain, ui["floor_triggered"], poll["floor_triggered"])
		}
		view["ui"] = ui
		views = append(views, view)
	}
	// Explicit ineligibility takes precedence over an active display badge.
	views = append(views, map[string]any{"ui": map[string]any{"effective_status": "active", "scheduling_eligible": false}})
	for _, block := range []map[string]any{{"disabled": true}, {"auth_index": ""}} {
		block["ui"] = map[string]any{"effective_status": "active", "scheduling_eligible": true, "requests": 10}
		views = append(views, block)
	}
	sum := SumUI(views)
	if sum["sched_active"] != 3 || sum["sched_requests"] != int64(5) {
		t.Fatalf("eligible=%v requests=%v, want 3/5", sum["sched_active"], sum["sched_requests"])
	}
}

func TestAccountUISchedulingEligibleReflectsFloor(t *testing.T) {
	active := map[string]any{
		"status": "active", "latest_request_status": "success",
		"credits_floor": float64(300),
		"credits":       map[string]any{"remain": float64(200), "size": float64(1000), "remain_percent": float64(20), "usedPercent": float64(80)},
	}
	if ui := AccountUI(active); ui["scheduling_eligible"] != false {
		t.Fatalf("floor-triggered active account should not be scheduling eligible: %v", ui["scheduling_eligible"])
	}
	above := map[string]any{
		"status": "active", "latest_request_status": "success",
		"credits_floor": float64(300),
		"credits":       map[string]any{"remain": float64(500), "size": float64(1000), "remain_percent": float64(50), "usedPercent": float64(50)},
	}
	if ui := AccountUI(above); ui["scheduling_eligible"] != true {
		t.Fatalf("above-floor active account should be eligible: %v", ui["scheduling_eligible"])
	}
	disabled := map[string]any{"disabled": true, "status": "disabled"}
	if ui := AccountUI(disabled); ui["scheduling_eligible"] != false {
		t.Fatalf("disabled account should not be eligible: %v", ui["scheduling_eligible"])
	}
}
