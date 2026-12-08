package wb_cn

// travel_test.go: the fixtures are the exact payloads captured 2026-12-08,
// covering all three states plus the claim transition.

import (
	"strings"
	"testing"
)

const travelArrivedJSON = `{"code":0,"msg":"OK","data":{
	"state":"arrived","buddy_id":3220775,"record_id":94035003,
	"location":{"id":4,"code":"ancient_town","name":"古镇客栈","duration_hours":1,"cover_url":""},
	"depart_at":1796472769,"arrive_at":1796476369,"server_now":1796686972,
	"letter":{"id":12,"text":"亲爱的铲屎官：","guide_text":"来看看"},
	"use_deeplink":"workbuddy://discover?cardId=x",
	"daily_limit_reached":false,"duration_hours":1,"reward_credit":7}}`

const travelIdleJSON = `{"code":0,"msg":"OK","data":{
	"state":"idle","buddy_id":0,"record_id":0,"location":null,
	"depart_at":0,"arrive_at":0,"server_now":1796687171,
	"letter":null,"use_deeplink":"","daily_limit_reached":false,
	"duration_hours":0,"reward_credit":0}}`

const travelTravelingJSON = `{"code":0,"msg":"OK","data":{
	"state":"traveling","buddy_id":3220775,"record_id":97543085,
	"location":{"id":1,"code":"coffee","name":"咖啡馆","duration_hours":3,"cover_url":""},
	"depart_at":1796687184,"arrive_at":1796697984,"server_now":1796687206,
	"letter":null,"use_deeplink":"","daily_limit_reached":true,
	"duration_hours":3,"reward_credit":8}}`

const travelClaimJSON = `{"code":0,"msg":"OK","data":{
	"state":"idle","record_id":94035003,
	"letter":{"id":12,"text":"亲爱的铲屎官：","guide_text":"来看看"},
	"reward_credit":7,"use_deeplink":"workbuddy://discover?cardId=x"}}`

func TestTravelArrivedIsClaimable(t *testing.T) {
	st, err := ParseTravelStatus([]byte(travelArrivedJSON))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if st.State != TravelStateArrived || st.RewardCredit != 7 {
		t.Fatalf("status = %+v", st)
	}
	v := DeriveTravelView(st, 0)
	if !v.CanClaim {
		t.Error("arrived must be claimable")
	}
	if v.CanDepart {
		t.Error("arrived must not be departable")
	}
	if v.RemainingSeconds != 0 {
		t.Errorf("remaining = %d, want 0 when arrived", v.RemainingSeconds)
	}
	if v.LocationName != "古镇客栈" {
		t.Errorf("location = %q", v.LocationName)
	}
	if v.TimeUntilReady() != 0 {
		t.Errorf("TimeUntilReady = %d, want 0", v.TimeUntilReady())
	}
}

func TestTravelIdleCanDepart(t *testing.T) {
	st, _ := ParseTravelStatus([]byte(travelIdleJSON))
	v := DeriveTravelView(st, 0)
	if v.State != TravelStateIdle || !v.CanDepart || v.CanClaim {
		t.Errorf("view = %+v", v)
	}
	if v.TimeUntilReady() != -1 {
		t.Errorf("TimeUntilReady = %d, want -1 for idle", v.TimeUntilReady())
	}
}

// TestTravelCountdown pins the countdown arithmetic: remaining = arrive_at -
// server_now, and the depart->arrive span equals duration_hours*3600.
func TestTravelCountdown(t *testing.T) {
	st, _ := ParseTravelStatus([]byte(travelTravelingJSON))

	// Verified on the live payload: arrive-depart == 3h exactly.
	if got := st.ArriveAt - st.DepartAt; got != int64(st.DurationHours)*3600 {
		t.Errorf("arrive-depart = %d, want %d", got, int64(st.DurationHours)*3600)
	}

	v := DeriveTravelView(st, 0)
	if v.State != TravelStateTraveling {
		t.Fatalf("state = %q", v.State)
	}
	want := st.ArriveAt - st.ServerNow // 1796697984 - 1796687206 = 10778
	if v.RemainingSeconds != want {
		t.Errorf("remaining = %d, want %d", v.RemainingSeconds, want)
	}
	if want != 10778 {
		t.Fatalf("fixture drifted: want 10778, got %d", want)
	}
	if v.CanClaim || v.CanDepart {
		t.Errorf("traveling must allow neither claim nor depart: %+v", v)
	}
	if v.DailyLimitReached != true {
		t.Error("daily_limit_reached should be surfaced")
	}
	if v.TimeUntilReady() != want {
		t.Errorf("TimeUntilReady = %d, want %d", v.TimeUntilReady(), want)
	}
	if v.ReadyAt == "" {
		t.Error("ReadyAt must be set while traveling")
	}
}

// TestTravelCountdownUsesServerClock proves a skewed local clock cannot make
// the buddy arrive early: remaining is anchored to server_now.
func TestTravelCountdownUsesServerClock(t *testing.T) {
	st, _ := ParseTravelStatus([]byte(travelTravelingJSON))

	// Pretend the local clock is 1 hour BEHIND the server.
	localNow := st.ServerNow - 3600
	v := DeriveTravelView(st, localNow) // offset measured here = -3600
	// Offset = local - server = -3600; remaining recomputed as
	// arrive_at - (local - offset) == arrive_at - server_now.
	want := st.ArriveAt - st.ServerNow
	if v.RemainingSeconds != want {
		t.Errorf("remaining with skew = %d, want %d", v.RemainingSeconds, want)
	}
	if v.ServerOffsetSeconds != -3600 {
		t.Errorf("offset = %d, want -3600", v.ServerOffsetSeconds)
	}

	// Pretend the local clock is 2 hours AHEAD: still the same remaining.
	v2 := DeriveTravelView(st, st.ServerNow+7200)
	if v2.RemainingSeconds != want {
		t.Errorf("remaining with +2h skew = %d, want %d", v2.RemainingSeconds, want)
	}
}

// TestTravelElapsedBecomesArrived covers the edge where the response aged past
// arrive_at while the server still said traveling: a stale poll must not keep
// reporting a positive countdown.
func TestTravelElapsedBecomesArrived(t *testing.T) {
	st, _ := ParseTravelStatus([]byte(travelTravelingJSON))

	// Measure the offset once at response time (here: zero skew), then advance
	// the local clock 4 hours past arrive_at WITHOUT re-measuring, which is what
	// a long-lived scheduler does between polls.
	offset := int64(0)
	localNow := st.ArriveAt + 14400
	v := DeriveTravelViewWithOffset(st, localNow, offset)
	if v.State != TravelStateArrived {
		t.Errorf("state = %q, want arrived once elapsed", v.State)
	}
	if !v.CanClaim {
		t.Error("elapsed travel must be claimable")
	}
	if v.RemainingSeconds != 0 {
		t.Errorf("remaining = %d, want 0", v.RemainingSeconds)
	}
}

func TestParseTravelClaim(t *testing.T) {
	r, err := ParseTravelClaim([]byte(travelClaimJSON))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if !r.Claimed {
		t.Error("state idle after claim means claimed")
	}
	if r.RewardCredit != 7 || r.RecordID != 94035003 {
		t.Errorf("result = %+v", r)
	}
	if r.Letter == nil || r.Letter.ID != 12 {
		t.Errorf("letter = %+v", r.Letter)
	}
}

func TestParseTravelConfig(t *testing.T) {
	raw := `{"code":0,"msg":"OK","data":{"locations":[
		{"id":1,"code":"coffee","name":"咖啡馆","duration_hours_min":1,
		 "duration_hours_max":4,"reward_credit_min":5,"reward_credit_max":10,"sort":1},
		{"id":4,"code":"ancient_town","name":"古镇客栈","duration_hours_min":1,
		 "duration_hours_max":1,"reward_credit_min":5,"reward_credit_max":10,"sort":4}]}}`
	locs, err := ParseTravelConfig([]byte(raw))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(locs) != 2 {
		t.Fatalf("locations = %d", len(locs))
	}
	if locs[0].Code != "coffee" || locs[0].DurationHoursMax != 4 {
		t.Errorf("loc0 = %+v", locs[0])
	}
	if locs[1].RewardCreditMin != 5 {
		t.Errorf("loc1 = %+v", locs[1])
	}
}

func TestTravelViewDescribe(t *testing.T) {
	st, _ := ParseTravelStatus([]byte(travelTravelingJSON))
	v := DeriveTravelView(st, 0)
	if d := v.Describe(); !strings.Contains(d, "10778") {
		t.Errorf("describe = %q, want the remaining seconds", d)
	}
	idle, _ := ParseTravelStatus([]byte(travelIdleJSON))
	if d := DeriveTravelView(idle, 0).Describe(); !strings.Contains(d, "可以出发") {
		t.Errorf("idle describe = %q", d)
	}
}
