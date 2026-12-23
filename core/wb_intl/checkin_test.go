package wb_intl

import (
	"encoding/json"
	"strings"
	"testing"
)

// Fixtures from the 2026-12-23 capture (client 5.12.5): intl check-in uses the
// same paths/schema as CN on www.workbuddy.ai, with the Electron desktop
// identity headers.
const intlCheckinStatusJSON = `{"code":0,"msg":"OK","requestId":"x","data":{"active":true,"today_checked_in":false,"daily_credit":25,"today_credit":25,"total_credits":0,"cumulative_days":0,"streak_days":0,"checkin_dates":[],"start_time":"2026-12-10 00:00:00","end_time":"2026-12-31 23:59:59","milestones":[{"days":3,"type":"cumulative","credit":50,"claimed":false},{"days":7,"type":"cumulative","credit":50,"claimed":false},{"days":14,"type":"cumulative","credit":100,"claimed":false}],"bonus_credit":0,"tomorrow_credit":0,"recommendation":{"plan_label":"Pro+","credits":3400}}}`

const intlCheckinResultJSON = `{"code":0,"msg":"OK","requestId":"9d607dc8529208a0f9e55be409fa474a","data":{"credit":25,"daily_credit":25,"bonus_credit":0,"streak_days":1,"cumulative_days":1,"is_streak_day":false,"server_time":"2026-12-23 09:06:13","tomorrow_credit":25}}`

func TestIntlCheckinSpecMatchesCapture(t *testing.T) {
	acc := intlCreditsAccount()
	status, err := (Core{}).CheckinStatusSpec(acc)
	if err != nil {
		t.Fatal(err)
	}
	if status.Method != "POST" || status.URL != "https://www.workbuddy.ai/v2/billing/meter/checkin-activity-status" {
		t.Fatalf("status spec = %s %s", status.Method, status.URL)
	}
	if string(status.Body) != "{}" {
		t.Fatalf("status body = %q", status.Body)
	}
	if ua := status.Headers.Get("User-Agent"); !strings.Contains(ua, "WorkBuddyAI/5.12.5") || !strings.Contains(ua, "workbuddy-ai/5.12.5") {
		t.Errorf("status UA = %q", ua)
	}
	for k, want := range map[string]string{
		"X-Client-Version": "5.12.5", "X-Client-Platform": "windows",
		"X-Client-Product": "workbuddy-ai", "X-Domain": "www.workbuddy.ai",
		"X-User-Id": "test-intl", "Authorization": "Bearer test-token",
	} {
		if got := status.Headers.Get(k); got != want {
			t.Errorf("%s = %q want %q", k, got, want)
		}
	}

	action, err := (Core{}).CheckinActionSpec(acc)
	if err != nil {
		t.Fatal(err)
	}
	if action.Method != "POST" || action.URL != "https://www.workbuddy.ai/v2/billing/meter/daily-checkin" || string(action.Body) != "{}" {
		t.Fatalf("action spec = %s %s %s", action.Method, action.URL, action.Body)
	}
	if action.Headers.Get("User-Agent") != status.Headers.Get("User-Agent") {
		t.Errorf("action UA differs from status UA")
	}
}

func TestIntlParseCheckinStatus(t *testing.T) {
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal([]byte(intlCheckinStatusJSON), &env); err != nil {
		t.Fatal(err)
	}
	st, err := ParseCheckinStatus(env.Data)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Active || st.TodayCheckedIn || st.DailyCredit != 25 || st.TodayCredit != 25 {
		t.Fatalf("status = %+v", st)
	}
	if st.StartTime != "2026-12-10 00:00:00" || st.EndTime != "2026-12-31 23:59:59" {
		t.Fatalf("window = %q..%q", st.StartTime, st.EndTime)
	}
}

func TestIntlParseCheckinResult(t *testing.T) {
	res, err := ParseCheckinResult([]byte(intlCheckinResultJSON))
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "claimed" || res.Credit != 25 || res.StreakDays != 1 {
		t.Fatalf("result = %+v", res)
	}
}

// The full captured status payload (after check-in) must decode every field,
// including cumulative_days / bonus_credit / tomorrow_credit / milestones /
// recommendation.
func TestIntlParseCheckinStatusFullFields(t *testing.T) {
	raw := `{"code":0,"msg":"OK","data":{"active":true,"today_checked_in":true,"daily_credit":25,"today_credit":25,"total_credits":25,"cumulative_days":1,"streak_days":1,"checkin_dates":["2026-12-23"],"start_time":"2026-12-10 00:00:00","end_time":"2026-12-31 23:59:59","milestones":[{"days":3,"type":"cumulative","credit":50,"claimed":false},{"days":7,"type":"cumulative","credit":50,"claimed":false},{"days":14,"type":"cumulative","credit":100,"claimed":false}],"bonus_credit":0,"tomorrow_credit":25,"recommendation":{"plan_label":"Pro+","credits":3400}}}`
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal([]byte(raw), &env); err != nil {
		t.Fatal(err)
	}
	st, err := ParseCheckinStatus(env.Data)
	if err != nil {
		t.Fatal(err)
	}
	if !st.TodayCheckedIn || st.TotalCredits != 25 || st.CumulativeDays != 1 || st.TomorrowCredit != 25 {
		t.Fatalf("status = %+v", st)
	}
	if len(st.Milestones) != 3 || st.Milestones[2].Days != 14 || st.Milestones[2].Credit != 100 || st.Milestones[2].Type != "cumulative" {
		t.Fatalf("milestones = %+v", st.Milestones)
	}
	if st.Recommendation == nil || st.Recommendation.PlanLabel != "Pro+" || st.Recommendation.Credits != 3400 {
		t.Fatalf("recommendation = %+v", st.Recommendation)
	}
}

// The action response must decode the intl-only fields (daily_credit,
// bonus_credit, cumulative_days, server_time, tomorrow_credit).
func TestIntlParseCheckinResultFields(t *testing.T) {
	raw := `{"code":0,"msg":"OK","data":{"credit":25,"daily_credit":25,"bonus_credit":0,"streak_days":1,"cumulative_days":1,"is_streak_day":false,"server_time":"2026-12-23 09:06:13","tomorrow_credit":25}}`
	res, err := ParseCheckinResult([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if res.Credit != 25 || res.DailyCredit != 25 || res.CumulativeDays != 1 || res.TomorrowCredit != 25 || res.ServerTime != "2026-12-23 09:06:13" {
		t.Fatalf("result = %+v", res)
	}
}
