package wb_cn

// activity_test.go: pins the activity surface to the official 5.12.3 client
// paths (main/account.js, main/server.js,
// main/connector-harness-marketplace.js).

import (
	"strings"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
)

func actAcc() *core.Account {
	return &core.Account{
		Provider: core.ProviderWBCN, UID: "u-act", Domain: "www.workbuddy.cn",
		Opaque: map[string]any{"accessToken": "tok", "departmentFullName": "研发部"},
	}
}

func TestActivitySpecsUseOfficialPaths(t *testing.T) {
	acc := actAcc()

	specs := []struct {
		name   string
		method string
		suffix string
		get    func() (*engine.RequestSpec, error)
	}{
		{"banner", "GET", "/v2/activity/workbuddy/banner",
			func() (*engine.RequestSpec, error) { return (Core{}).ActivityBannerSpec(acc) }},
		{"banner-generic", "GET", "/v2/activity/banner",
			func() (*engine.RequestSpec, error) { return (Core{}).ActivityBannerGenericSpec(acc) }},
		{"invite-code", "GET", "/activity/workbuddy/invitation/v2/my-code",
			func() (*engine.RequestSpec, error) { return (Core{}).InviteCodeSpec(acc) }},
		{"invite-records", "GET", "/activity/workbuddy/invitation/v2/invite-records",
			func() (*engine.RequestSpec, error) { return (Core{}).InviteRecordsSpec(acc) }},
		{"ambassador", "GET", "/v2/activity/ambassador/status",
			func() (*engine.RequestSpec, error) { return (Core{}).AmbassadorStatusSpec(acc) }},
		{"buddy-info", "GET", "/v2/activity/growth/buddy/info",
			func() (*engine.RequestSpec, error) { return (Core{}).GrowthBuddyInfoSpec(acc) }},
		{"travel-claim", "POST", "/activity/growth/buddy/travel/claim",
			func() (*engine.RequestSpec, error) { return (Core{}).GrowthTravelClaimSpecDN(acc) }},
	}
	for _, c := range specs {
		t.Run(c.name, func(t *testing.T) {
			s, err := c.get()
			if err != nil {
				t.Fatalf("spec error: %v", err)
			}
			if s.Method != c.method {
				t.Errorf("method = %s, want %s", s.Method, c.method)
			}
			if !strings.HasSuffix(s.URL, c.suffix) {
				t.Errorf("url = %s, want suffix %s", s.URL, c.suffix)
			}
		})
	}
}

func TestActivitySpecsUseBrowserIdentity(t *testing.T) {
	acc := actAcc()
	spec, err := (Core{}).ActivityBannerSpec(acc)
	if err != nil {
		t.Fatal(err)
	}
	// Growth endpoints are called by the web growth center, so they MUST carry
	// the browser identity measured on 2026-12-08.
	if ua := spec.Headers.Get("User-Agent"); !strings.HasPrefix(ua, "Mozilla/5.0") {
		t.Errorf("activity UA = %q, want a Mozilla browser UA", ua)
	}
	if got := spec.Headers.Get("X-Client-Platform"); got != "workbuddy" {
		t.Errorf("X-Client-Platform = %q, want workbuddy", got)
	}
	if ref := spec.Headers.Get("Referer"); !strings.Contains(ref, "/profile/growth-center") {
		t.Errorf("Referer = %q, want growth-center", ref)
	}
	// Desktop IDE triple must NOT appear on web-identity calls.
	for _, k := range []string{"X-IDE-Type", "X-IDE-Name", "X-IDE-Version"} {
		if v := spec.Headers.Get(k); v != "" {
			t.Errorf("%s = %q on a browser-identity call", k, v)
		}
	}
	// Department header still flows from the credential.
	if got := spec.Headers.Get("X-Department-Info"); got != "研发部" {
		t.Errorf("X-Department-Info = %q, want 研发部", got)
	}
}

func TestGrowthLegacySpecsUseBrowserIdentity(t *testing.T) {
	acc := actAcc()
	spec, err := (Core{}).GrowthLotteryDrawSpec(acc)
	if err != nil {
		t.Fatal(err)
	}
	if ua := spec.Headers.Get("User-Agent"); !strings.HasPrefix(ua, "Mozilla/5.0") {
		t.Errorf("legacy growth UA = %q, want Mozilla", ua)
	}
	if spec.Headers.Get("X-Client-Platform") != "workbuddy" {
		t.Errorf("legacy growth platform = %q", spec.Headers.Get("X-Client-Platform"))
	}
	claim, err := (Core{}).GrowthClaimSpec(acc, "task-1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(claim.Headers.Get("User-Agent"), "Mozilla/5.0") {
		t.Error("task claim must use the browser UA")
	}
	if claim.URL != growthWebBaseCN+"/v2/activity/growth/tasks/task-1/claim" {
		t.Errorf("claim url = %s", claim.URL)
	}
	if string(claim.Body) != "{}" || claim.Headers.Get("Content-Type") != "application/json" {
		t.Errorf("claim body/content-type = %q / %q", claim.Body, claim.Headers.Get("Content-Type"))
	}
	// Growth list/accept/travel/streak all live on the growth host, not the
	// realm login host (copilot.tencent.com).
	for _, tc := range []struct {
		name string
		make func(*core.Account) (*engine.RequestSpec, error)
		body string
	}{
		{"list", (Core{}).GrowthListTasksSpec, ""},
		{"streak", (Core{}).GrowthStreakSpec, ""},
		{"travel-status", (Core{}).GrowthTravelStatusSpec, ""},
		{"travel-claim", func(a *core.Account) (*engine.RequestSpec, error) { return (Core{}).GrowthTravelClaimSpec(a, 1) }, "{}"},
		{"energy", (Core{}).GrowthEnergySpec, ""},
		{"buddy-quota", (Core{}).GrowthBuddyQuotaSpec, ""},
		{"accept", func(a *core.Account) (*engine.RequestSpec, error) { return (Core{}).GrowthAcceptTasksSpec(a, []string{"RichMeow_Chat"}) }, `{"task_codes":["RichMeow_Chat"]}`},
	} {
		s, err := tc.make(acc)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if !strings.HasPrefix(s.URL, growthWebBaseCN+"/") {
			t.Errorf("%s url = %s, want host %s", tc.name, s.URL, growthWebBaseCN)
		}
		if s.Headers.Get("X-Domain") != chatXDomain {
			t.Errorf("%s X-Domain = %q, want %q", tc.name, s.Headers.Get("X-Domain"), chatXDomain)
		}
		if tc.body != "" && string(s.Body) != tc.body {
			t.Errorf("%s body = %s, want %s", tc.name, s.Body, tc.body)
		}
	}
}

func TestParseActivityBanner(t *testing.T) {
	raw := `{"code":0,"data":{
		"activity_id":"act-1","status":"None","activity_online_status":true,
		"banner_content":"双十二活动","detail_link":"https://x/y",
		"activity_level":2,"start_time":"2026-12-01","end_time":"2026-12-31",
		"action":{"type":"open_url","label":"去看看","url":"https://x/z","fallback_url":"https://x/w"}}}`
	b, err := ParseActivityBanner([]byte(raw))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if b == nil {
		t.Fatal("banner nil")
	}
	if !b.Active || b.ID != "act-1" || b.BannerContent != "双十二活动" {
		t.Errorf("banner = %+v", b)
	}
	if b.Action == nil || b.Action.Type != "open_url" || b.Action.Label != "去看看" {
		t.Errorf("action = %+v", b.Action)
	}
}

func TestParseActivityBannerNoBanner(t *testing.T) {
	for _, raw := range []string{`{"code":0,"data":null}`, `{"code":1001,"msg":"none"}`} {
		b, err := ParseActivityBanner([]byte(raw))
		if err != nil {
			t.Errorf("should not error for %s: %v", raw, err)
		}
		if b != nil {
			t.Errorf("expected nil banner for %s, got %+v", raw, b)
		}
	}
}

func TestParseActivityBannerRejectsUnknownAction(t *testing.T) {
	raw := `{"code":0,"data":{"activity_id":"a","activity_online_status":true,"status":"None",
		"action":{"type":"run_script","url":"x"}}}`
	b, err := ParseActivityBanner([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if b.Action != nil {
		t.Errorf("unknown action type must be dropped, got %+v", b.Action)
	}
}

func TestParseInviteCode(t *testing.T) {
	c, err := ParseInviteCode([]byte(`{"code":0,"data":{"invite_code":" ABC123 ","expires_at":"2027-01-01"}}`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if c == nil || c.InviteCode != "ABC123" || c.ExpiresAt != "2027-01-01" {
		t.Errorf("code = %+v", c)
	}
	// Empty code → nil, not error.
	c, err = ParseInviteCode([]byte(`{"code":0,"data":{"invite_code":""}}`))
	if err != nil || c != nil {
		t.Errorf("empty code: %+v err=%v", c, err)
	}
}

func TestParseInviteRecords(t *testing.T) {
	raw := `{"code":0,"data":{"friends":[
		{"user_id":"u1","user_name":"张三","email":"a@b.c","registered_at":"2026-11-01",
		 "activated":true,"credits_tags":[10,20]},
		{"user_id":"u2","activated":false,"credits_tags":[]}],
		"total_invited":2,"total_used":1,"total_credits":30}}`
	r, err := ParseInviteRecords([]byte(raw))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(r.Friends) != 2 || r.TotalInvited != 2 || r.TotalUsed != 1 || r.TotalCredits != 30 {
		t.Errorf("records = %+v", r)
	}
	if !r.Friends[0].Activated || len(r.Friends[0].CreditsTags) != 2 {
		t.Errorf("friend0 = %+v", r.Friends[0])
	}
	if r.Friends[1].Activated {
		t.Error("friend1 should not be activated")
	}
}

func TestParseAmbassadorStatus(t *testing.T) {
	for _, raw := range []string{
		`{"code":0,"data":{"is_ambassador":true}}`,
		`{"code":0,"data":{"isAmbassador":true}}`,
	} {
		v, err := ParseAmbassadorStatus([]byte(raw))
		if err != nil {
			t.Errorf("%s: %v", raw, err)
		}
		if !v {
			t.Errorf("%s: want true", raw)
		}
	}
	if v, _ := ParseAmbassadorStatus([]byte(`{"code":0,"data":{}}`)); v {
		t.Error("empty data should be false")
	}
}

func TestParseGrowthBuddyInfo(t *testing.T) {
	m, err := ParseGrowthBuddyInfo([]byte(`{"code":0,"data":{"level":3,"energy":120}}`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if m["level"] != float64(3) || m["energy"] != float64(120) {
		t.Errorf("buddy info = %+v", m)
	}
}

func TestParseTravelClaimOK(t *testing.T) {
	if ok, err := ParseTravelClaimOK([]byte(`{"code":0}`)); !ok || err != nil {
		t.Errorf("code 0: ok=%v err=%v", ok, err)
	}
	if ok, err := ParseTravelClaimOK([]byte(``)); !ok || err != nil {
		t.Errorf("empty body: ok=%v err=%v", ok, err)
	}
	if ok, _ := ParseTravelClaimOK([]byte(`{"code":1004,"msg":"not arrived"}`)); ok {
		t.Error("non-zero code must be false")
	}
}
