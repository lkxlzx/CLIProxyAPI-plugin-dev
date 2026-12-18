package wb_cn

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
)

func desktopFixtureAccount(product string) *core.Account {
	return &core.Account{
		Provider: core.ProviderWBCN, UID: "desktop-fixture", Domain: "www.codebuddy.cn",
		ProxyURL: "http://127.0.0.1:18080",
		Opaque: map[string]any{
			"product": product, "accessToken": "fixture-access", "refreshToken": "fixture-refresh",
			"deviceToken": "fixture-device", "departmentFullName": "fixture-department",
		},
	}
}

// The fixtures below retain every semantic header from the cited capture lines.
// Host and Content-Length belong to HTTP serialization; IDs and credentials are
// replaced with stable test values. Exact key counts also pin absent headers.
func TestWBDesktopDeviceTokenReadinessStates(t *testing.T) {
	startup := desktopFixtureAccount(prodWorkBuddy)
	delete(startup.Opaque, "deviceToken")
	delete(startup.Opaque, "deviceTokenReady")
	startTokens, err := tokensOf(startup)
	if err != nil {
		t.Fatal(err)
	}
	for _, makeHeaders := range []func(*core.Account, credTokens) http.Header{wbDesktopConfigHeaders, wbDesktopRefreshHeaders} {
		if got := makeHeaders(startup, startTokens).Get("X-Device-Token"); got != "" {
			t.Errorf("startup unexpectedly emitted device token %q", got)
		}
	}
	ready := desktopFixtureAccount(prodWorkBuddy)
	ready.Opaque["deviceToken"] = nil
	ready.Opaque["deviceTokenReady"] = true
	readyTokens, err := tokensOf(ready)
	if err != nil {
		t.Fatal(err)
	}
	want := wbDeviceToken(ready, readyTokens)
	for _, makeHeaders := range []func(*core.Account, credTokens) http.Header{wbDesktopConfigHeaders, wbDesktopRefreshHeaders} {
		if got := makeHeaders(ready, readyTokens).Get("X-Device-Token"); got != want || got == "" {
			t.Errorf("ready device token = %q, want shared token %q", got, want)
		}
	}
	bill := wbDesktopBillingHeaders(ready, readyTokens)
	if bill.Get("X-Device-Token") != want {
		t.Errorf("billing token = %q, want %q", bill.Get("X-Device-Token"), want)
	}
}

func TestWBDesktopHeaderFixtures(t *testing.T) {
	acc := desktopFixtureAccount(prodWorkBuddy)
	tok, err := tokensOf(acc)
	if err != nil {
		t.Fatal(err)
	}
	base := map[string]string{
		"X-Request-ID": "<generated>", "X-Client-Version": "5.12.3",
		"X-Client-Platform": "windows", "X-Client-Product": "WorkBuddy",
		"X-Device-Token": "fixture-device", "Authorization": "Bearer fixture-access",
		"X-User-Id": "desktop-fixture", "X-Domain": "www.workbuddy.cn",
	}
	cases := []struct {
		name string
		get  func(*core.Account, credTokens) http.Header
		more map[string]string
	}{
		{"wb136-config", wbDesktopConfigHeaders, map[string]string{
			"Accept": "application/json, text/plain, */*", "User-Agent": realmUA,
			"X-Product": "SaaS", "X-Requested-With": "XMLHttpRequest", "Connection": "close",
		}},
		{"live163-refresh", wbDesktopRefreshHeaders, map[string]string{
			"Accept": "application/json, text/plain, */*", "Content-Type": "application/json",
			"User-Agent": realmUA, "X-Product": "SaaS", "X-Refresh-Token": "fixture-refresh",
			"X-Auth-Refresh-Source": "plugin", "Connection": "keep-alive",
		}},
		{"wb547-billing", wbDesktopBillingHeaders, map[string]string{
			"Accept": "application/json", "Content-Type": "application/json", "User-Agent": "axios/1.16.1",
			"Accept-Language": "zh", "Accept-Encoding": "gzip, compress, deflate, br", "Connection": "keep-alive",
		}},
		{"wb8-checkin", wbDesktopCheckinHeaders, map[string]string{
			"Accept": "application/json", "Content-Type": "application/json", "User-Agent": wbDesktopElectronUA,
			"Accept-Encoding": "gzip, compress, deflate, br", "Connection": "keep-alive",
		}},
		{"wb72-live61-node", wbDesktopNodeHeaders, map[string]string{
			"Accept": "application/json", "Content-Type": "application/json", "User-Agent": "node",
			"Accept-Language": "*", "Sec-Fetch-Mode": "cors", "Accept-Encoding": "br, gzip, deflate", "Connection": "keep-alive",
		}},
		{"live92-ambassador", wbDesktopAxiosHeaders, map[string]string{
			"Accept": "application/json", "Content-Type": "application/json", "User-Agent": "axios/1.16.1",
			"Accept-Encoding": "gzip, compress, deflate, br", "Connection": "keep-alive",
		}},
		{"wb559-recommend", wbDesktopRecommendHeaders, map[string]string{
			"Accept": "application/json, text/plain, */*", "User-Agent": desktopUA,
			"X-Product": "SaaS", "Connection": "keep-alive",
		}},
		{"wb31-report-authenticated", func(a *core.Account, c credTokens) http.Header { return wbDesktopReportHeaders(a, c, true) }, map[string]string{
			"Accept": "application/json, text/plain, */*", "Content-Type": "application/json;charset=UTF-8",
			"User-Agent": desktopUA, "X-Product": "SaaS", "Connection": "keep-alive",
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			want := http.Header{}
			for k, v := range base {
				want.Set(k, v)
			}
			for k, v := range tc.more {
				want.Set(k, v)
			}
			got := tc.get(acc, tok)
			if got.Get("X-Request-ID") == "" {
				t.Fatal("missing request ID")
			}
			got.Set("X-Request-ID", "<generated>")
			if !reflect.DeepEqual(got, want) {
				t.Errorf("headers differ from capture fixture\ngot  %v\nwant %v", got, want)
			}
		})
	}
	h := wbDesktopReportHeaders(acc, tok, false)
	for _, k := range []string{"Authorization", "X-User-Id", "X-Domain", "X-Device-Token", "Origin", "Referer", "Content-Encoding", "X-Stainless-Runtime", "X-CodeBuddy-Request"} {
		if _, present := h[http.CanonicalHeaderKey(k)]; present {
			t.Errorf("anonymous report unexpectedly has %s", k)
		}
	}
	if len(h) != 9 {
		t.Errorf("anonymous report header count = %d, want 9", len(h))
	}
}

func TestWBDesktopCapturedEndpointProfiles(t *testing.T) {
	acc := desktopFixtureAccount(prodWorkBuddy)
	tok, _ := tokensOf(acc)
	cases := []struct {
		name, method, path string
		make               func(*core.Account) (*engine.RequestSpec, error)
		headers            func(*core.Account, credTokens) http.Header
	}{
		{"checkin-status-wb8", "POST", checkinStatusPath, (Core{}).CheckinStatusSpec, wbDesktopCheckinHeaders},
		{"checkin-action-wb545", "POST", checkinActionPath, (Core{}).CheckinActionSpec, wbDesktopCheckinHeaders},
		{"buddy-wb72", "GET", growthBuddyInfoPath, (Core{}).GrowthBuddyInfoSpec, wbDesktopNodeHeaders},
		{"ambassador-live92", "GET", ambassadorStatusPath, (Core{}).AmbassadorStatusSpec, wbDesktopAxiosHeaders},
		{"entitlement-live61", "GET", cloudAgentEntitlePath, (Core{}).CloudAgentEntitlementSpec, wbDesktopNodeHeaders},
		{"queries-wb559", "GET", recommendQueriesPath + "?mode=working&lang=zh", (Core{}).RecommendQueriesSpec, wbDesktopRecommendHeaders},
		{"scenes-live66", "GET", recommendScenesPath + "?target=local&locale=zh-CN&client=desktop&version=5.12.3", (Core{}).RecommendScenesSpec, wbDesktopRecommendHeaders},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, err := tc.make(acc)
			if err != nil {
				t.Fatal(err)
			}
			want := tc.headers(acc, tok)
			s.Headers.Del("X-Request-ID")
			want.Del("X-Request-ID")
			if !reflect.DeepEqual(s.Headers, want) {
				t.Errorf("endpoint headers differ\ngot %v\nwant %v", s.Headers, want)
			}
			if s.URL != chatBaseURL+tc.path || s.Method != tc.method {
				t.Errorf("route = %s %s", s.Method, s.URL)
			}
			if s.ProxyURL != acc.ProxyURL || s.BucketKey != growthBucketKey(acc) {
				t.Error("proxy or account isolation changed")
			}
			if tc.method == "POST" && string(s.Body) != "{}" {
				t.Errorf("checkin body = %s", s.Body)
			}
			if tc.method == "GET" && len(s.Body) != 0 {
				t.Errorf("GET unexpectedly has body %s", s.Body)
			}
		})
	}
}

func TestWBDesktopFreeBodyFixtureAndCSTBoundary(t *testing.T) {
	const fixture = `{"PageNumber":1,"PageSize":200,"PackageCodes":["TCACA_code_001_PqouKr6QWV","TCACA_code_008_cfWoLwvjU4","TCACA_code_035_ArVxJcGDsm","TCACA_code_006_DbXS0lrypC","TCACA_code_039_KRcQj7wUat","TCACA_code_040_mi9rCYg46x","TCACA_code_007_nzdH5h4Nl0","TCACA_code_028_NtpWi0jzXs","TCACA_code_037_WxOD3MpI2o","TCACA_code_029_6wCGEWquYy","TCACA_code_030_BjSt89qTvr"],"Status":[0,3],"SlicePeriodStartTime":"2026-12-10 00:00:00","SlicePeriodEndTime":"2026-12-10 23:59:59"}`
	acc := desktopFixtureAccount(prodWorkBuddy)
	tok, _ := tokensOf(acc)
	// The UTC date is the previous day; the request must use the CST day.
	s := wbDesktopFreeCreditsSpec(acc, tok, time.Date(2026, 12, 9, 16, 0, 0, 0, time.UTC))
	var got, want map[string]any
	if err := json.Unmarshal(s.Body, &got); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(fixture), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("body differs from wb L548\ngot %s\nwant %s", s.Body, fixture)
	}
	if s.URL != chatBaseURL+creditsFreePath {
		t.Errorf("free route = %s", s.URL)
	}
	summary := creditsSpec(acc, tok, creditsSummaryPath, nil, nil)
	if summary.URL != chatBaseURL+creditsSummaryPath || string(summary.Body) != "{}" {
		t.Errorf("summary route/body = %s %s", summary.URL, summary.Body)
	}
	if summary.Headers.Get("User-Agent") != "axios/1.16.1" || s.Headers.Get("X-Product") != "" {
		t.Error("billing must use axios without SaaS")
	}
}

func TestWBDesktopSummaryDoesNotNarrowFreeCodes(t *testing.T) {
	acc := desktopFixtureAccount(prodWorkBuddy)
	seenFree := false
	_, err := (Core{}).FetchCredits(acc, func(s *engine.RequestSpec) ([]byte, error) {
		switch {
		case strings.HasSuffix(s.URL, creditsSummaryPath):
			return []byte(`{"code":0,"data":{"Packages":[{"PackageCode":"one"},{"PackageCode":"two"},{"PackageCode":"three"}]}}`), nil
		case strings.HasSuffix(s.URL, creditsFreePath):
			seenFree = true
			var payload struct {
				Codes  []string `json:"PackageCodes"`
				Status []int    `json:"Status"`
			}
			if err := json.Unmarshal(s.Body, &payload); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(payload.Codes, wbDesktopFreePackageCodes) || len(payload.Codes) != 11 || !reflect.DeepEqual(payload.Status, []int{0, 3}) {
				t.Errorf("free request narrowed after summary: %s", s.Body)
			}
			if strings.Contains(string(s.Body), "IsDisplayTotalInfo") {
				t.Errorf("free request contains uncaptured display flag: %s", s.Body)
			}
		}
		return []byte(`{"code":0,"data":{"Accounts":[]}}`), nil
	})
	if err != nil || !seenFree {
		t.Fatalf("FetchCredits err=%v seenFree=%v", err, seenFree)
	}
}

func TestWBDesktopUnobservedGrowthProfilesStayUnchanged(t *testing.T) {
	acc := desktopFixtureAccount(prodWorkBuddy)
	cases := []struct {
		name string
		make func(*core.Account) (*engine.RequestSpec, error)
	}{
		{"banner", (Core{}).ActivityBannerSpec}, {"generic-banner", (Core{}).ActivityBannerGenericSpec},
		{"invite-code", (Core{}).InviteCodeSpec}, {"invite-records", (Core{}).InviteRecordsSpec},
		{"travel-claim-desktop-path", (Core{}).GrowthTravelClaimSpecDN},
		{"tasks", (Core{}).GrowthListTasksSpec}, {"streak", (Core{}).GrowthStreakSpec},
		{"lottery-chances", (Core{}).GrowthLotteryChancesSpec}, {"lottery-summary", (Core{}).GrowthLotterySummarySpec},
		{"travel-status", (Core{}).GrowthTravelStatusSpec}, {"buddy-quota", (Core{}).GrowthBuddyQuotaSpec},
		{"energy", (Core{}).GrowthEnergySpec}, {"lottery-draw", (Core{}).GrowthLotteryDrawSpec},
		{"profile", (Core{}).GrowthProfileSpec}, {"badges", (Core{}).GrowthBadgesSpec},
		{"buddy-list", (Core{}).GrowthBuddyListSpec}, {"buddy-templates", (Core{}).GrowthBuddyTemplatesSpec},
		{"travel-config", (Core{}).GrowthTravelConfigSpec}, {"travel-records", (Core{}).GrowthTravelRecordsSpec},
		{"redeem-summary", (Core{}).GrowthRedeemSummarySpec}, {"lottery-prizes", (Core{}).GrowthLotteryPrizesSpec},
		{"lottery-rewards", (Core{}).GrowthLotteryRewardsSpec}, {"lottery-draws", (Core{}).GrowthLotteryDrawsSpec},
		{"faq", (Core{}).GrowthFAQSpec}, {"heatmap", (Core{}).GrowthHeatmapSpec},
		{"accept", func(a *core.Account) (*engine.RequestSpec, error) {
			return (Core{}).GrowthAcceptTasksSpec(a, []string{"task"})
		}},
		{"claim", func(a *core.Account) (*engine.RequestSpec, error) { return (Core{}).GrowthClaimSpec(a, "task") }},
		{"depart", func(a *core.Account) (*engine.RequestSpec, error) { return (Core{}).GrowthTravelDepartSpec(a, 1) }},
		{"travel-claim", func(a *core.Account) (*engine.RequestSpec, error) { return (Core{}).GrowthTravelClaimSpec(a, 1) }},
		{"buddy-open", func(a *core.Account) (*engine.RequestSpec, error) { return (Core{}).GrowthBuddyOpenSpec(a, 1) }},
		{"redeem", func(a *core.Account) (*engine.RequestSpec, error) { return (Core{}).GrowthRedeemSpec(a, 1) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, err := tc.make(acc)
			if err != nil {
				t.Fatal(err)
			}
			if s.Headers.Get("User-Agent") != growthBrowserUA || s.Headers.Get("Referer") != chatBaseURL+growthCenterReferer || s.Headers.Get("X-Client-Platform") != growthBrowserPlatform {
				t.Errorf("unobserved endpoint received desktop profile: %v", s.Headers)
			}
		})
	}
}

func TestWBDesktopIDEAndUnobservedBillingIsolation(t *testing.T) {
	acc := desktopFixtureAccount(prodIDE)
	tok, _ := tokensOf(acc)
	for _, path := range []string{checkinStatusPath, checkinActionPath, checkinLegacyPath} {
		s, err := checkinSpec(acc, path)
		if err != nil {
			t.Fatal(err)
		}
		if s.URL != billingBase+path || s.Headers.Get("User-Agent") != desktopUA || s.Headers.Get("X-Product") != "SaaS" || s.Headers.Get("X-Client-Version") != "" {
			t.Errorf("IDE checkin changed: %s %v", s.URL, s.Headers)
		}
	}
	for _, makeSpec := range []func(*core.Account) (*engine.RequestSpec, error){(Core{}).GrowthBuddyInfoSpec, (Core{}).AmbassadorStatusSpec} {
		s, err := makeSpec(acc)
		if err != nil {
			t.Fatal(err)
		}
		if s.Headers.Get("User-Agent") != growthBrowserUA || s.Headers.Get("Referer") == "" {
			t.Error("IDE activity received desktop profile")
		}
	}
	for _, makeSpec := range []func(*core.Account) (*engine.RequestSpec, error){(Core{}).RecommendQueriesSpec, (Core{}).RecommendScenesSpec, (Core{}).CloudAgentEntitlementSpec} {
		s, err := makeSpec(acc)
		if err != nil {
			t.Fatal(err)
		}
		if s.Headers.Get("X-IDE-Type") != "WorkBuddy" || s.Headers.Get("Content-Type") != "application/json" || strings.Contains(s.URL, "?mode=") {
			t.Error("IDE cloudagent/recommend profile changed")
		}
	}
	for _, product := range []string{prodIDE, prodWorkBuddy} {
		acc.Opaque["product"] = product
		tok, _ = tokensOf(acc)
		for _, path := range []string{creditsPaidPath, creditsEnterprisePath, creditsLegacyPath} {
			s := creditsSpecWithCodes(acc, tok, path, map[string]any{"NeedRenewInfo": true}, []string{"account-code"})
			if s.URL != billingBase+path || s.Headers.Get("X-Product") != "SaaS" || s.Headers.Get("User-Agent") != desktopUA || !strings.Contains(string(s.Body), "IsDisplayTotalInfo") {
				t.Errorf("uncaptured billing path changed: %s %v %s", s.URL, s.Headers, s.Body)
			}
		}
	}
	acc.Opaque["product"] = prodIDE
	tok, _ = tokensOf(acc)
	free := creditsSpecWithCodes(acc, tok, creditsFreePath, nil, []string{"account-code"})
	if free.URL != billingBase+creditsFreePath || strings.Contains(string(free.Body), "SlicePeriodStartTime") || !strings.Contains(string(free.Body), "account-code") {
		t.Errorf("IDE free request changed: %s %s", free.URL, free.Body)
	}
	acc.Opaque["product"] = prodWorkBuddy
	acc.Opaque["enterpriseId"] = "enterprise-fixture"
	tok, _ = tokensOf(acc)
	for _, path := range []string{creditsSummaryPath, creditsFreePath} {
		s := creditsSpec(acc, tok, path, nil, nil)
		if s.URL != billingBase+path || s.Headers.Get("X-Enterprise-Id") != "enterprise-fixture" || s.Headers.Get("User-Agent") != desktopUA {
			t.Errorf("enterprise request changed: %s %v", s.URL, s.Headers)
		}
	}
}

func TestWBDesktopReportKeepsPluginEvent(t *testing.T) {
	acc := desktopFixtureAccount(prodWorkBuddy)
	s, err := (Core{}).ReportActivitySpec(acc)
	if err != nil {
		t.Fatal(err)
	}
	var events []map[string]any
	if err := json.Unmarshal(s.Body, &events); err != nil {
		t.Fatal(err)
	}
	if s.URL != chatBaseURL+billingReportPath || len(events) != 1 || events[0]["eventCode"] != "chat_request_send" {
		t.Errorf("plugin report changed: %s %s", s.URL, s.Body)
	}
	for _, field := range []string{"qimei36", "cpuModel", "gpuModel", "commit", "extName"} {
		if _, present := events[0][field]; present {
			t.Errorf("plugin must not fabricate desktop telemetry %s", field)
		}
	}
	acc.Opaque["product"] = prodIDE
	s, err = (Core{}).ReportActivitySpec(acc)
	if err != nil {
		t.Fatal(err)
	}
	if s.URL != billingBase+billingReportPath || s.Headers.Get("Content-Type") != "application/json" {
		t.Error("IDE report profile changed")
	}
}
