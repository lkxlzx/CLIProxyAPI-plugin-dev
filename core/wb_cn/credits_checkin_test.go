package wb_cn

// credits_checkin_test.go: pins the credit/check-in alignment with the official
// 5.12.3 desktop client (main/account.js CloudAccountRepo).

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
)

// stubDo records requested URLs and returns canned bodies per path suffix.
type stubDo struct {
	calls  []string
	bodies map[string]string
	fail   map[string]bool
}

func (s *stubDo) do(spec *engine.RequestSpec) ([]byte, error) {
	s.calls = append(s.calls, spec.URL)
	for suffix, fail := range s.fail {
		if fail && strings.HasSuffix(spec.URL, suffix) {
			return nil, &testErr{suffix}
		}
	}
	for suffix, body := range s.bodies {
		if strings.HasSuffix(spec.URL, suffix) {
			return []byte(body), nil
		}
	}
	return []byte(`{"code":0,"data":{}}`), nil
}

type testErr struct{ what string }

func (e *testErr) Error() string { return "stub error: " + e.what }

func personalAcc() *core.Account {
	return &core.Account{
		Provider: core.ProviderWBCN, UID: "u-personal", Domain: "www.codebuddy.cn",
		Opaque: map[string]any{"accessToken": "tok"},
	}
}

func enterpriseAcc() *core.Account {
	return &core.Account{
		Provider: core.ProviderWBCN, UID: "u-ent", Domain: "www.codebuddy.cn",
		Opaque: map[string]any{"accessToken": "tok", "enterpriseId": "ent-123"},
	}
}

func TestFetchCredits_PersonalUsesThreeSources(t *testing.T) {
	stub := &stubDo{bodies: map[string]string{
		"/billing/meter/get-user-resource-summary": `{"code":0,"data":{"packages":[
			{"packageCode":"TCACA_code_002","cycleTotal":100,"cycleRemain":40}]}}`,
		"/billing/meter/get-user-resource-paid-packages": `{"code":0,"data":{"TotalCount":1,"Accounts":[
			{"PackageCode":"TCACA_code_002","PackageName":"付费包","CapacitySize":100,"CapacityUsed":60,"CapacityRemain":40,
			 "CycleEndTime":"2030-01-01 00:00:00"}]}}`,
		"/billing/meter/get-user-resource-free-packages": `{"code":0,"data":{"TotalCount":1,"Accounts":[
			{"PackageCode":"TCACA_code_006","PackageName":"免费包","CapacitySize":20,"CapacityUsed":0,"CapacityRemain":20}]}}`,
	}}
	snap, err := (Core{}).FetchCredits(personalAcc(), stub.do)
	if err != nil {
		t.Fatalf("FetchCredits error: %v", err)
	}
	// Must hit summary + paid + free, and must NOT touch the legacy path.
	joined := strings.Join(stub.calls, "\n")
	for _, want := range []string{"get-user-resource-summary", "paid-packages", "free-packages"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing source %q in calls:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "get-user-resource\"") || strings.HasSuffix(joined, "get-user-resource") {
		t.Errorf("legacy endpoint called while new sources available")
	}
	if len(snap.Packages) != 2 {
		t.Errorf("packages = %d, want 2 (paid + free)", len(snap.Packages))
	}
}

func TestFetchCredits_EnterpriseUsesUsageEndpoint(t *testing.T) {
	stub := &stubDo{bodies: map[string]string{
		"/billing/meter/get-enterprise-user-usage": `{"code":0,"data":{"limit_num":1000,"used_num":250}}`,
	}}
	snap, err := (Core{}).FetchCredits(enterpriseAcc(), stub.do)
	if err != nil {
		t.Fatalf("FetchCredits error: %v", err)
	}
	if len(stub.calls) != 1 || !strings.HasSuffix(stub.calls[0], "get-enterprise-user-usage") {
		t.Fatalf("enterprise must call only the usage endpoint, got %v", stub.calls)
	}
	if snap.Size != 1000 || snap.Used != 250 || snap.Remain != 750 {
		t.Errorf("snapshot = size %v used %v remain %v, want 1000/250/750", snap.Size, snap.Used, snap.Remain)
	}
}

func TestFetchCredits_EnterpriseUnlimited(t *testing.T) {
	stub := &stubDo{bodies: map[string]string{
		"/billing/meter/get-enterprise-user-usage": `{"code":0,"data":{"limit_num":-1,"used_num":42}}`,
	}}
	snap, err := (Core{}).FetchCredits(enterpriseAcc(), stub.do)
	if err != nil {
		t.Fatalf("FetchCredits error: %v", err)
	}
	if snap.Remain != -1 || snap.Size != -1 {
		t.Errorf("unlimited should report -1/-1, got remain=%v size=%v", snap.Remain, snap.Size)
	}
}

func TestFetchCredits_EnterpriseFallsBackToPersonal(t *testing.T) {
	// Enterprise endpoint fails → personal sources still consulted.
	stub := &stubDo{
		fail: map[string]bool{"/billing/meter/get-enterprise-user-usage": true},
		bodies: map[string]string{
			"/billing/meter/get-user-resource-summary": `{"code":0,"data":{"packages":[
				{"packageCode":"x","cycleTotal":50,"cycleRemain":10}]}}`,
			"/billing/meter/get-user-resource-paid-packages": `{"code":0,"data":{"Accounts":[]}}`,
			"/billing/meter/get-user-resource-free-packages": `{"code":0,"data":{"Accounts":[]}}`,
		},
	}
	snap, err := (Core{}).FetchCredits(enterpriseAcc(), stub.do)
	if err != nil {
		t.Fatalf("FetchCredits error: %v", err)
	}
	if snap.Size != 50 {
		t.Errorf("summary fallback size = %v, want 50", snap.Size)
	}
}

func TestFetchCredits_LegacyFallbackWhenNewPathsFail(t *testing.T) {
	stub := &stubDo{
		fail: map[string]bool{
			"/get-user-resource-summary":       true,
			"/get-user-resource-paid-packages": true,
			"/get-user-resource-free-packages": true,
		},
		bodies: map[string]string{
			"/billing/meter/get-user-resource": `{"code":0,"data":{"Response":{"Data":{
				"TotalCount":1,"Accounts":[{"PackageCode":"p","PackageName":"旧包","CapacitySize":10,"CapacityUsed":3,"CapacityRemain":7}]}}}}`,
		},
	}
	snap, err := (Core{}).FetchCredits(personalAcc(), stub.do)
	if err != nil {
		t.Fatalf("FetchCredits error: %v", err)
	}
	if snap.Size != 10 || snap.Used != 3 {
		t.Errorf("legacy fallback = size %v used %v, want 10/3", snap.Size, snap.Used)
	}
}

func TestFetchCredits_TotalFailureSurfacesError(t *testing.T) {
	stub := &stubDo{fail: map[string]bool{
		"/get-user-resource-summary":       true,
		"/get-user-resource-paid-packages": true,
		"/get-user-resource-free-packages": true,
		"/billing/meter/get-user-resource": true,
	}}
	if _, err := (Core{}).FetchCredits(personalAcc(), stub.do); err == nil {
		t.Fatal("expected error when every source fails")
	}
}

func TestCreditsSpec_PagingEnvelope(t *testing.T) {
	tk, _ := tokensOf(personalAcc())
	spec := creditsSpec(personalAcc(), tk, creditsPaidPath, nil, map[string]any{"NeedRenewInfo": true})
	var body map[string]any
	if err := json.Unmarshal(spec.Body, &body); err != nil {
		t.Fatalf("body not JSON: %v", err)
	}
	if body["PageSize"] != float64(200) {
		t.Errorf("PageSize = %v, want 200 (official cap)", body["PageSize"])
	}
	if body["IsDisplayTotalInfo"] != true {
		t.Errorf("IsDisplayTotalInfo missing — TotalCount would be absent")
	}
	if body["NeedRenewInfo"] != true {
		t.Errorf("NeedRenewInfo missing for paid packages")
	}
	// Summary takes an empty body, like the client.
	sum := creditsSpec(personalAcc(), tk, creditsSummaryPath, nil, nil)
	if string(sum.Body) != "{}" {
		t.Errorf("summary body = %s, want {}", sum.Body)
	}
}

// --- check-in ---

func TestMapCheckinCode(t *testing.T) {
	cases := map[int]string{
		1001: CheckinAlreadyClaimed,
		1002: CheckinNotEligible,
		1003: CheckinEventEnded,
		9999: CheckinUnknown,
	}
	for code, want := range cases {
		if got := mapCheckinCode(code); got != want {
			t.Errorf("mapCheckinCode(%d) = %q, want %q", code, got, want)
		}
	}
}

func TestCheckinStatusParsesFullFieldSet(t *testing.T) {
	raw := `{"code":0,"data":{
		"active":true,"today_checked_in":true,"streak_days":5,"daily_credit":10,
		"today_credit":10,"is_streak_day":false,"next_streak_day":7,
		"streak_bonus_days":7,"streak_bonus_credit":50,
		"checkin_dates":["2026-12-03","2026-12-04","2026-12-05","2026-12-06","2026-12-07"],
		"total_credits":120,"start_time":"2026-11-01","end_time":"2026-12-31",
		"theme_name":"winter","season":3,"activity_name":"冬日签到",
		"claim_button_text":"签到领取","action_button":{"show":true,"text":"领取","action":"claim"}}}`
	st, err := ParseCheckinEnvelope([]byte(raw))
	if err != nil {
		t.Fatalf("ParseCheckinEnvelope: %v", err)
	}
	if st.NextStreakDay != 7 || st.StreakBonusDays != 7 || st.StreakBonusCredit != 50 {
		t.Errorf("streak fields not parsed: %+v", st)
	}
	if st.Season != 3 || st.ThemeName != "winter" || st.ActivityName != "冬日签到" {
		t.Errorf("activity fields not parsed: %+v", st)
	}
	if st.ClaimButtonText != "签到领取" {
		t.Errorf("claim_button_text = %q", st.ClaimButtonText)
	}
	// action_button is an object upstream: {show,text,action}.
	if st.ActionButton == nil || st.ActionButton["action"] != "claim" {
		t.Errorf("action_button = %+v", st.ActionButton)
	}
	if len(st.CheckinDates) != 5 {
		t.Errorf("checkin_dates = %d, want 5", len(st.CheckinDates))
	}
}

// TestCheckinStatusLivePayload pins the exact wire shape captured 2026-12-08.
// Regression guard: `season` is an INT upstream. When it was typed as string
// the entire unmarshal failed, CheckinView returned nil, and every account
// silently rendered as "not checked in".
func TestCheckinStatusLivePayload(t *testing.T) {
	const live = `{"code":0,"msg":"OK","data":{"active":true,"today_checked_in":true,
		"streak_days":0,"daily_credit":100,"today_credit":100,"is_streak_day":false,
		"next_streak_day":0,"streak_bonus_days":0,"streak_bonus_credit":0,
		"checkin_dates":null,"week_checkin_days":0,
		"week_progress":[false,false,false,false,false,false,false],"total_credits":0,
		"start_time":"2026-09-30 00:00:00","end_time":"2026-12-31 23:59:59",
		"theme_name":"Buddy加油站","season":10,"activity_name":"Buddy应用",
		"claim_button_text":"立即领取","action_button":{"show":true,
		"text":"体验Buddy应用","action":"workbuddy://home?openBuddySwitcher=true"}}}`
	st, err := ParseCheckinEnvelope([]byte(live))
	if err != nil {
		t.Fatalf("live payload failed to parse: %v", err)
	}
	if !st.TodayCheckedIn {
		t.Error("today_checked_in must be true")
	}
	if st.DailyCredit != 100 || st.TodayCredit != 100 {
		t.Errorf("credits = daily %d today %d, want 100/100", st.DailyCredit, st.TodayCredit)
	}
	if st.Season != 10 {
		t.Errorf("season = %d, want 10", st.Season)
	}
	if st.ThemeName != "Buddy加油站" || st.ActivityName != "Buddy应用" {
		t.Errorf("theme = %q activity = %q", st.ThemeName, st.ActivityName)
	}
	if len(st.WeekProgress) != 7 {
		t.Errorf("week_progress len = %d, want 7", len(st.WeekProgress))
	}
	if st.ActionButton == nil || st.ActionButton["action"] != "workbuddy://home?openBuddySwitcher=true" {
		t.Errorf("action_button = %+v", st.ActionButton)
	}
}

func TestCheckinStatusErrorEnvelope(t *testing.T) {
	_, err := ParseCheckinEnvelope([]byte(`{"code":1003,"msg":"活动已结束"}`))
	if err == nil {
		t.Fatal("expected error for non-zero code")
	}
	ce, ok := err.(*CheckinError)
	if !ok {
		t.Fatalf("error type %T, want *CheckinError", err)
	}
	if ce.CheckinStatusOf() != CheckinEventEnded {
		t.Errorf("status = %q, want %q", ce.CheckinStatusOf(), CheckinEventEnded)
	}
}

func TestCheckinResultClaim(t *testing.T) {
	raw := `{"code":0,"msg":"ok","credit":10,"streak_days":6,"is_streak_day":true,
		"next_streak_day":7,"streak_bonus_days":7,"streak_bonus_credit":50}`
	res, err := ParseCheckinResult([]byte(raw))
	if err != nil {
		t.Fatalf("ParseCheckinResult: %v", err)
	}
	if res.Status != CheckinClaimed {
		t.Errorf("status = %q, want %q", res.Status, CheckinClaimed)
	}
	if res.Credit != 10 || res.StreakDays != 6 || !res.IsStreakDay {
		t.Errorf("claim fields: %+v", res)
	}
	if res.StreakBonusCredit != 50 {
		t.Errorf("streak bonus credit = %d, want 50", res.StreakBonusCredit)
	}
}

func TestCheckinResultNested(t *testing.T) {
	raw := `{"code":0,"data":{"credit":20,"streak_days":3}}`
	res, err := ParseCheckinResult([]byte(raw))
	if err != nil {
		t.Fatalf("ParseCheckinResult: %v", err)
	}
	if res.Credit != 20 || res.StreakDays != 3 {
		t.Errorf("nested claim not merged: %+v", res)
	}
}

func TestCheckinResultBusinessError(t *testing.T) {
	for code, want := range map[int]string{
		1001: CheckinAlreadyClaimed,
		1002: CheckinNotEligible,
		1003: CheckinEventEnded,
	} {
		res, err := ParseCheckinResult([]byte(`{"code":` + itoaTest(code) + `,"msg":"x"}`))
		if err != nil {
			t.Fatalf("code %d: %v", code, err)
		}
		if res.Status != want {
			t.Errorf("code %d → %q, want %q", code, res.Status, want)
		}
	}
}

func itoaTest(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
