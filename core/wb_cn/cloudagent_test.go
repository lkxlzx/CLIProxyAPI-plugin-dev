package wb_cn

// cloudagent_test.go: pins the Cloud Agent read paths to the official client
// (main/server.js CloudAgentService / CloudAssistantService).

import (
	"strings"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
)

func caAcc() *core.Account {
	return &core.Account{
		Provider: core.ProviderWBCN, UID: "u-ca", Domain: "www.workbuddy.cn",
		Opaque: map[string]any{"accessToken": "tok"},
	}
}

func TestCloudAgentSpecs(t *testing.T) {
	acc := caAcc()
	cases := []struct {
		name   string
		suffix string
		get    func() (*engine.RequestSpec, error)
	}{
		{"quota", "/v2/user/cloudagent/quota",
			func() (*engine.RequestSpec, error) { return (Core{}).CloudAgentQuotaSpec(acc) }},
		{"entitlement", "/v2/user/cloudagent/entitlement",
			func() (*engine.RequestSpec, error) { return (Core{}).CloudAgentEntitlementSpec(acc) }},
		{"agents", "/v2/user/cloudagent/agents",
			func() (*engine.RequestSpec, error) { return (Core{}).CloudAgentAgentsSpec(acc) }},
		{"granted", "/v2/user/cloudagent/agents/granted",
			func() (*engine.RequestSpec, error) { return (Core{}).CloudAgentGrantedSpec(acc) }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, err := c.get()
			if err != nil {
				t.Fatalf("spec: %v", err)
			}
			if s.Method != "GET" {
				t.Errorf("method = %s, want GET", s.Method)
			}
			if !strings.HasSuffix(s.URL, c.suffix) {
				t.Errorf("url = %s, want suffix %s", s.URL, c.suffix)
			}
			if s.Headers.Get("Authorization") == "" {
				t.Error("missing Authorization")
			}
			if c.name == "entitlement" {
				if s.Headers.Get("User-Agent") != "node" || s.Headers.Get("X-IDE-Type") != "" {
					t.Error("entitlement must use the captured node profile without IDE headers")
				}
			} else if got := s.Headers.Get("X-IDE-Type"); got != "WorkBuddy" {
				t.Errorf("X-IDE-Type = %q", got)
			}
		})
	}
}

func TestParseCloudAgentEntitlement(t *testing.T) {
	// orchestratorEnabled implies enabled; assistantsEnabled defaults to enabled&&installed.
	raw := `{"code":0,"data":{"orchestratorEnabled":true,"installed":true,"teamsEnabled":false,"exclusiveEnabled":true}}`
	e, err := ParseCloudAgentEntitlement([]byte(raw))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if !e.Enabled || !e.OrchestratorOn || !e.Installed || !e.ExclusiveEnabled {
		t.Errorf("entitlement = %+v", e)
	}
	if !e.AssistantsEnabled {
		t.Error("assistantsEnabled should default to enabled && installed")
	}

	// Explicit assistantsEnabled wins.
	raw2 := `{"code":0,"data":{"enabled":true,"installed":false,"assistantsEnabled":true}}`
	e2, err := ParseCloudAgentEntitlement([]byte(raw2))
	if err != nil {
		t.Fatalf("parse2: %v", err)
	}
	if !e2.AssistantsEnabled {
		t.Error("explicit assistantsEnabled must be honoured")
	}

	// Non-zero code errors.
	if _, err := ParseCloudAgentEntitlement([]byte(`{"code":14231,"msg":"not initialized"}`)); err == nil {
		t.Error("non-zero code must error")
	}
}

func TestParseCloudAgentQuotaAndAgents(t *testing.T) {
	m, err := ParseCloudAgentQuota([]byte(`{"code":0,"data":{"limit":100,"used":5}}`))
	if err != nil {
		t.Fatalf("quota: %v", err)
	}
	if m["limit"] != float64(100) {
		t.Errorf("quota = %+v", m)
	}

	a, err := ParseCloudAgentAgents([]byte(`{"code":0,"data":{"agents":[{"id":"a1"}]}}`))
	if err != nil {
		t.Fatalf("agents: %v", err)
	}
	if _, ok := a["agents"]; !ok {
		t.Errorf("agents payload = %+v", a)
	}
}

// TestCreditsPackageCodes pins the twelve package codes the client always sends.
// The server rejects an empty PackageCodes with code 10001.
func TestCreditsPackageCodes(t *testing.T) {
	if got := len(creditPackageCodes); got != 12 {
		t.Errorf("creditPackageCodes = %d entries, want 12", got)
	}
	for _, c := range creditPackageCodes {
		if !strings.HasPrefix(c, "TCACA_code_") {
			t.Errorf("unexpected package code %q", c)
		}
	}

	acc := caAcc()
	tk, _ := tokensOf(acc)
	for _, path := range []string{creditsPaidPath, creditsFreePath} {
		spec := creditsSpec(acc, tk, path, nil, nil)
		body := string(spec.Body)
		if !strings.Contains(body, `"PackageCodes":[`) {
			t.Errorf("%s body lacks PackageCodes: %s", path, body)
		}
		firstCode := "TCACA_code_002_AkiJS3ZHF5"
		if path == creditsFreePath {
			firstCode = "TCACA_code_001_PqouKr6QWV"
		}
		if !strings.Contains(body, firstCode) {
			t.Errorf("%s body lacks its first package code %s", path, firstCode)
		}
	}
	// Summary must stay empty — the server rejects extra fields there.
	sum := creditsSpec(acc, tk, creditsSummaryPath, nil, nil)
	if string(sum.Body) != "{}" {
		t.Errorf("summary body = %s, want {}", sum.Body)
	}
}

// TestParseResourcePackagesKeepsSlices verifies CapacityType==4 (slice) packages
// are KEPT and valued from SlicePeriodUsageDetails when present, matching the
// official resolveResourceCapacity. An earlier version dropped them, which left
// accounts whose only package is a slice with an empty detail list even though
// the summary total still counted those credits.
func TestParseResourcePackagesKeepsSlices(t *testing.T) {
	raw := `{"code":0,"data":{"TotalCount":2,"Accounts":[
		{"PackageCode":"real","PackageName":"真积分","CapacityType":1,
		 "CycleCapacitySize":100,"CycleCapacityRemain":60,"CycleCapacityUsed":40},
		{"PackageCode":"slice","PackageName":"切片","CapacityType":4,
		 "CycleCapacitySize":999,"CycleCapacityRemain":999,"CycleCapacityUsed":0,
		 "SlicePeriodUsageDetails":[{"SlicePeriodCapacitySizePrecise":"500",
		   "SlicePeriodCapacityRemainPrecise":"300"}]}]}}`
	pkgs, err := parseResourcePackages([]byte(raw))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(pkgs) != 2 {
		t.Fatalf("packages = %d, want 2 (slice kept)", len(pkgs))
	}
	if pkgs[0].Name != "真积分" || pkgs[0].Size != 100 {
		t.Errorf("real package = %+v", pkgs[0])
	}
	// The slice must take its numbers from SlicePeriodUsageDetails, not Cycle*.
	if pkgs[1].Size != 500 || pkgs[1].Remain != 300 || pkgs[1].Used != 200 {
		t.Errorf("slice package = %+v, want size=500 remain=300 used=200", pkgs[1])
	}
}

// TestParseResourcePackagesSliceWithoutDetail covers the real payload observed
// on 2026-12-08: CapacityType==4 with NO SlicePeriodUsageDetails but valid
// Cycle* values. It must fall back to the generic series, not vanish.
func TestParseResourcePackagesSliceWithoutDetail(t *testing.T) {
	raw := `{"code":0,"data":{"TotalCount":1,"Accounts":[
		{"PackageCode":"TCACA_code_008_cfWoLwvjU4","PackageName":"CodeBuddy个人体验版",
		 "CapacityType":4,"CycleCapacitySize":500,"CycleCapacityRemain":500,
		 "CycleCapacitySizePrecise":"500","CycleCapacityRemainPrecise":"500",
		 "CycleEndTime":"2026-12-31 23:59:59","CycleStartTime":"2026-12-01 00:00:00"}]}}`
	pkgs, err := parseResourcePackages([]byte(raw))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(pkgs) != 1 {
		t.Fatalf("packages = %d, want 1", len(pkgs))
	}
	p := pkgs[0]
	if p.Size != 500 || p.Remain != 500 {
		t.Errorf("package = %+v, want size=500 remain=500", p)
	}
	if p.CycleEnd != "2026-12-31 23:59:59" {
		t.Errorf("cycleEnd = %q", p.CycleEnd)
	}
}

// TestParseResourceSummaryLiveShape pins the field names actually returned by
// get-user-resource-summary (captured 2026-12-07): capitalised "Packages" and
// "CycleTotalCapacity"/"CycleRemainCapacity" as STRINGS.
func TestParseResourceSummaryLiveShape(t *testing.T) {
	raw := `{"code":0,"msg":"OK","data":{"Packages":[
		{"PackageCode":"TCACA_code_007_nzdH5h4Nl0","CycleTotalCapacity":"1683",
		 "CycleRemainCapacity":"1678.79","CycleUsedCapacity":"4.21",
		 "CycleFrozenCapacity":"0","CapacityUnit":"credits","TotalCount":29},
		{"PackageCode":"TCACA_code_008_cfWoLwvjU4","CycleTotalCapacity":"500",
		 "CycleRemainCapacity":"500","CycleUsedCapacity":"0","CapacityUnit":"credits"}]}}`
	s, err := parseResourceSummary([]byte(raw))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(s.Packages) != 2 {
		t.Fatalf("packages = %d, want 2", len(s.Packages))
	}
	if s.Packages[0].CycleTotal != 1683 {
		t.Errorf("CycleTotal = %v, want 1683 (string-encoded)", s.Packages[0].CycleTotal)
	}
	if s.Packages[0].CycleRemain < 1678.7 || s.Packages[0].CycleRemain > 1678.8 {
		t.Errorf("CycleRemain = %v, want ~1678.79", s.Packages[0].CycleRemain)
	}

	// Folded into a snapshot the totals must add up.
	snap := &core.CreditSnapshot{Unit: "credit"}
	applySummary(snap, s)
	if snap.Size < 2182 || snap.Size > 2184 {
		t.Errorf("snapshot size = %v, want ~2183 (1683+500)", snap.Size)
	}
}

// TestChatSpecGzipsBody pins the chat body compression. The official desktop
// client sends Content-Encoding: gzip on /v2/chat/completions (24 live calls,
// 2026-12-08); an uncompressed body is a fingerprint difference.
func TestChatSpecGzipsBody(t *testing.T) {
	acc := caAcc()
	body := []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`)
	spec, err := (Core{}).SpecChat(acc, body, "m", true)
	if err != nil {
		t.Fatalf("SpecChat: %v", err)
	}
	if got := spec.Headers.Get("Content-Encoding"); got != "gzip" {
		t.Errorf("Content-Encoding = %q, want gzip", got)
	}
	// Body must actually be gzip (magic 0x1f 0x8b).
	if len(spec.Body) < 2 || spec.Body[0] != 0x1f || spec.Body[1] != 0x8b {
		t.Errorf("body is not gzip-compressed (len=%d)", len(spec.Body))
	}
}

// TestOnlyChatIsCompressed pins the compression policy measured on 2026-12-08:
// chat is gzip 24/24; every other endpoint (growth, billing, cloudagent,
// recommend) sends a plaintext body. Regressing this would make the plugin
// advertise a body encoding the official client never uses on those routes.
func TestOnlyChatIsCompressed(t *testing.T) {
	acc := caAcc()

	specs := map[string]func() (*engine.RequestSpec, error){
		"activity-banner":  func() (*engine.RequestSpec, error) { return (Core{}).ActivityBannerSpec(acc) },
		"growth-lottery":   func() (*engine.RequestSpec, error) { return (Core{}).GrowthLotteryDrawSpec(acc) },
		"cloudagent-quota": func() (*engine.RequestSpec, error) { return (Core{}).CloudAgentQuotaSpec(acc) },
		"recommend-scenes": func() (*engine.RequestSpec, error) { return (Core{}).RecommendScenesSpec(acc) },
		"checkin-status":   func() (*engine.RequestSpec, error) { return (Core{}).CheckinStatusSpec(acc) },
	}
	for name, mk := range specs {
		s, err := mk()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if enc := s.Headers.Get("Content-Encoding"); enc != "" {
			t.Errorf("%s must not set Content-Encoding (got %q)", name, enc)
		}
	}
}

// TestParseResourceSummaryLiveCreditGroups covers the full live summary shape
// captured 2026-12-08: CreditGroups buckets plus subscription identity.
func TestParseResourceSummaryLiveCreditGroups(t *testing.T) {
	raw := `{"code":0,"msg":"OK","data":{
		"Packages":[
			{"PackageCode":"TCACA_code_007_nzdH5h4Nl0","CycleTotalCapacity":"1783",
			 "CycleRemainCapacity":"1778.79","CycleUsedCapacity":"4.21","CapacityUnit":"credits"},
			{"PackageCode":"TCACA_code_008_cfWoLwvjU4","CycleTotalCapacity":"500",
			 "CycleRemainCapacity":"500","CycleUsedCapacity":"0","CapacityUnit":"credits"}],
		"TotalCredits":"2578.79",
		"SubscriptionPackageCode":"",
		"SubscriptionPackageName":"体验版",
		"IsPaidUser":false,
		"CreditGroups":[
			{"Kind":"plan_base","Name":"套餐基础积分","CycleTotalCapacity":"500","CycleRemainCapacity":"500","CycleUsedCapacity":"0"},
			{"Kind":"plan_bonus","Name":"套餐赠送积分","CycleTotalCapacity":"0","CycleRemainCapacity":"0","CycleUsedCapacity":"0"},
			{"Kind":"addon","Name":"购买积分","CycleTotalCapacity":"0","CycleRemainCapacity":"0","CycleUsedCapacity":"0"},
			{"Kind":"benefit","Name":"平台奖励积分","CycleTotalCapacity":"2083","CycleRemainCapacity":"2078.79","CycleUsedCapacity":"4.21"}]}}`
	s, err := parseResourceSummary([]byte(raw))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if s.PlanName != "体验版" {
		t.Errorf("PlanName = %q, want 体验版", s.PlanName)
	}
	if s.PlanPaid {
		t.Error("PlanPaid should be false")
	}
	if len(s.Groups) != 4 {
		t.Fatalf("groups = %d, want 4", len(s.Groups))
	}
	if s.Groups[3].Kind != "benefit" || s.Groups[3].Name != "平台奖励积分" {
		t.Errorf("group3 = %+v", s.Groups[3])
	}
	if s.Groups[3].Remain < 2078.7 || s.Groups[3].Remain > 2078.8 {
		t.Errorf("group3 remain = %v", s.Groups[3].Remain)
	}

	// Folded snapshot must carry groups + plan through.
	snap := &core.CreditSnapshot{Unit: "credit"}
	applySummary(snap, s)
	if len(snap.Groups) != 4 || snap.PlanName != "体验版" {
		t.Errorf("snapshot = groups:%d plan:%q", len(snap.Groups), snap.PlanName)
	}
	// Totals still come from Packages, not Groups.
	if snap.Size < 2282 || snap.Size > 2284 {
		t.Errorf("size = %v, want ~2283 (1783+500)", snap.Size)
	}
}

// TestSummaryServerTotalMatchesPackages pins the three-way agreement measured on
// the live summary: data.TotalCredits == sum(Packages.remain) ==
// sum(CreditGroups.remain). If any differs the panel's "总积分" is wrong.
func TestSummaryServerTotalMatchesPackages(t *testing.T) {
	raw := `{"code":0,"msg":"OK","data":{
		"TotalCredits":"2570.42",
		"SubscriptionPackageName":"体验版",
		"IsPaidUser":false,
		"Packages":[
			{"PackageCode":"TCACA_code_007_nzdH5h4Nl0","CycleTotalCapacity":"1783",
			 "CycleRemainCapacity":"1770.42","CycleUsedCapacity":"12.58","CycleFrozenCapacity":"0"},
			{"PackageCode":"TCACA_code_008_cfWoLwvjU4","CycleTotalCapacity":"500",
			 "CycleRemainCapacity":"500","CycleUsedCapacity":"0","CycleFrozenCapacity":"0"},
			{"PackageCode":"TCACA_code_030_BjSt89qTvr","CycleTotalCapacity":"300",
			 "CycleRemainCapacity":"300","CycleUsedCapacity":"0","CycleFrozenCapacity":"0"}],
		"CreditGroups":[
			{"Kind":"plan_base","Name":"套餐基础积分","CycleTotalCapacity":"500","CycleRemainCapacity":"500","CycleUsedCapacity":"0"},
			{"Kind":"benefit","Name":"平台奖励积分","CycleTotalCapacity":"2083","CycleRemainCapacity":"2070.42","CycleUsedCapacity":"12.58"}]}}`
	s, err := parseResourceSummary([]byte(raw))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if s.TotalCredits != 2570.42 {
		t.Errorf("TotalCredits = %v, want 2570.42", s.TotalCredits)
	}
	var pkgRemain float64
	for _, p := range s.Packages {
		pkgRemain += p.CycleRemain
	}
	if diff := pkgRemain - s.TotalCredits; diff > 0.01 || diff < -0.01 {
		t.Errorf("sum(Packages.remain)=%v != TotalCredits=%v", pkgRemain, s.TotalCredits)
	}
	var grpRemain float64
	for _, g := range s.Groups {
		grpRemain += g.Remain
	}
	if diff := grpRemain - s.TotalCredits; diff > 0.01 || diff < -0.01 {
		t.Errorf("sum(CreditGroups.remain)=%v != TotalCredits=%v", grpRemain, s.TotalCredits)
	}

	snap := &core.CreditSnapshot{Unit: "credit"}
	applySummary(snap, s)
	if snap.ServerTotal != 2570.42 {
		t.Errorf("snapshot.ServerTotal = %v", snap.ServerTotal)
	}
	if diff := snap.Remain - snap.ServerTotal; diff > 0.01 || diff < -0.01 {
		t.Errorf("snapshot.Remain=%v != ServerTotal=%v", snap.Remain, snap.ServerTotal)
	}
}

// TestReconcileUsage pins the live measurement: a 0.14-credit turn moved the
// server's used counter by exactly 0.14 (observed after ~60-75s).
func TestReconcileUsage(t *testing.T) {
	if !ReconcileUsage(0.14, 19.58, 19.72, 0.005) {
		t.Error("0.14 credit vs +0.14 used delta should reconcile")
	}
	if ReconcileUsage(0.27, 19.58, 19.72, 0.005) {
		t.Error("a 0.27 credit sum must NOT reconcile against a +0.14 delta")
	}
	// Propagating lag: server has not caught up yet.
	if ReconcileUsage(0.14, 19.58, 19.58, 0.005) {
		t.Error("un-propagated server counter must not reconcile")
	}
}
