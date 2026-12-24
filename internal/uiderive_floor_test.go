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
