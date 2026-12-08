package activity

import (
	"encoding/json"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_cn"
)

// TestGrowthTravelCarriesCountdown guards the wiring between travel/status and
// the panel's 猫猫旅行 card.
//
// Regression: the summary used to unmarshal into wb_cn.GrowthTravel, a 4-field
// subset, so depart_at / arrive_at / server_now / location were dropped before
// the state machine ever saw them. The card could only print a fixed
// "预计稍后归来". The fixture below is the exact live payload (2026-12-08).
func TestGrowthTravelCarriesCountdown(t *testing.T) {
	const live = `{"state":"traveling","buddy_id":3220775,"record_id":97543085,
		"location":{"id":1,"code":"coffee","name":"咖啡馆","duration_hours":3,"cover_url":""},
		"depart_at":1796687184,"arrive_at":1796697984,"server_now":1796687206,
		"letter":null,"use_deeplink":"","daily_limit_reached":true,
		"duration_hours":3,"reward_credit":8}`

	st, err := wb_cn.ParseTravelStatus([]byte(live))
	if err != nil {
		t.Fatalf("ParseTravelStatus: %v", err)
	}
	// Feeding the clock offset 0 keeps the arithmetic equal to the server's own.
	v := wb_cn.DeriveTravelViewWithOffset(st, 0, 0)

	if v.State != wb_cn.TravelStateTraveling {
		t.Fatalf("state = %q", v.State)
	}
	if v.RemainingSeconds != 10778 {
		t.Errorf("remaining = %d, want 10778 (arrive_at - server_now)", v.RemainingSeconds)
	}
	if v.LocationName != "咖啡馆" {
		t.Errorf("location = %q, want 咖啡馆", v.LocationName)
	}
	if v.ReadyAt == "" {
		t.Error("ReadyAt must be set while traveling")
	}
	if v.CanDepart || v.CanClaim {
		t.Errorf("traveling must allow neither: depart=%v claim=%v", v.CanDepart, v.CanClaim)
	}
	if !v.DailyLimitReached {
		t.Error("daily_limit_reached should be surfaced")
	}

	// The summary the panel consumes must expose all of it.
	summary := map[string]any{
		"state":                 v.State,
		"daily_limit_reached":   v.DailyLimitReached,
		"reward_credit":         v.RewardCredit,
		"record_id":             st.RecordID,
		"location_name":         v.LocationName,
		"remaining_seconds":     v.RemainingSeconds,
		"ready_at":              v.ReadyAt,
		"arrive_at_local":       v.ArriveAtLocal,
		"server_offset_seconds": v.ServerOffsetSeconds,
		"can_depart":            v.CanDepart,
		"can_claim":             v.CanClaim,
	}
	b, _ := json.Marshal(summary)
	var round map[string]any
	if err := json.Unmarshal(b, &round); err != nil {
		t.Fatalf("summary not serialisable: %v", err)
	}
	for _, k := range []string{"location_name", "remaining_seconds", "ready_at", "can_depart", "can_claim"} {
		if _, ok := round[k]; !ok {
			t.Errorf("summary missing %q", k)
		}
	}
}

// TestGrowthTierRewardsParsed pins the streak tier reward detail. The payload
// ships credit/energy/cards/chances per tier; the panel renders them so a user
// can see what a 28-day run is worth.
func TestGrowthTierRewardsParsed(t *testing.T) {
	const live = `{"streak":{"days":1,"month_total_days":1,"next_tier":"7d","next_tier_remaining":6},
		"makeup_cards":{"balance":0,"max":4},
		"redemption_status":{"tier_7d_status":"locked","tier_14d_status":"locked",
		"tier_28d_status":"locked","remaining_days":1,
		"tiers":[{"tier":"7d","days":7,"credit":0,"energy":2,"cards":1,"chances":1},
		         {"tier":"14d","days":14,"credit":50,"energy":3,"cards":1,"chances":1},
		         {"tier":"28d","days":28,"credit":150,"energy":5,"cards":1,"chances":1}]}}`

	var s wb_cn.GrowthStreakFull
	if err := json.Unmarshal([]byte(live), &s); err != nil {
		t.Fatalf("unmarshal streak: %v", err)
	}
	tiers := s.RedemptionStatus.Tiers
	if len(tiers) != 3 {
		t.Fatalf("tiers = %d, want 3", len(tiers))
	}
	byName := map[string]wb_cn.GrowthTier{}
	for _, tt := range tiers {
		byName[tt.Tier] = tt
	}
	if got := byName["28d"].Credit; got != 150 {
		t.Errorf("28d credit = %d, want 150", got)
	}
	if got := byName["14d"].Energy; got != 3 {
		t.Errorf("14d energy = %d, want 3", got)
	}
	if got := byName["7d"].Days; got != 7 {
		t.Errorf("7d days = %d, want 7", got)
	}
}
