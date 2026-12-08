package wb_cn

// growthapi_test.go: fixtures are the real payloads captured 2026-12-08.

import (
	"strings"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
)

func TestGrowthAPISpecs(t *testing.T) {
	acc := caAcc()
	cases := []struct {
		name   string
		suffix string
		get    func() (*engine.RequestSpec, error)
	}{
		{"profile", "/v2/activity/growth/profile",
			func() (*engine.RequestSpec, error) { return (Core{}).GrowthProfileSpec(acc) }},
		{"badges", "/v2/activity/growth/badges",
			func() (*engine.RequestSpec, error) { return (Core{}).GrowthBadgesSpec(acc) }},
		{"buddy-list", "/activity/growth/buddy/list",
			func() (*engine.RequestSpec, error) { return (Core{}).GrowthBuddyListSpec(acc) }},
		{"buddy-templates", "/activity/growth/buddy/templates",
			func() (*engine.RequestSpec, error) { return (Core{}).GrowthBuddyTemplatesSpec(acc) }},
		{"travel-config", "/activity/growth/buddy/travel/config",
			func() (*engine.RequestSpec, error) { return (Core{}).GrowthTravelConfigSpec(acc) }},
		{"travel-records", "/activity/growth/buddy/travel/records",
			func() (*engine.RequestSpec, error) { return (Core{}).GrowthTravelRecordsSpec(acc) }},
		{"redeem-summary", "/activity/growth/redeem/summary",
			func() (*engine.RequestSpec, error) { return (Core{}).GrowthRedeemSummarySpec(acc) }},
		{"lottery-prizes", "/activity/growth/lottery/prizes",
			func() (*engine.RequestSpec, error) { return (Core{}).GrowthLotteryPrizesSpec(acc) }},
		{"lottery-rewards", "/activity/growth/lottery/rewards",
			func() (*engine.RequestSpec, error) { return (Core{}).GrowthLotteryRewardsSpec(acc) }},
		{"lottery-draws", "/activity/growth/lottery/draws",
			func() (*engine.RequestSpec, error) { return (Core{}).GrowthLotteryDrawsSpec(acc) }},
		{"faq", "/activity/growth/faq",
			func() (*engine.RequestSpec, error) { return (Core{}).GrowthFAQSpec(acc) }},
		{"heatmap", "/activity/growth/heatmap",
			func() (*engine.RequestSpec, error) { return (Core{}).GrowthHeatmapSpec(acc) }},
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
			// Growth calls use the browser identity.
			if !strings.HasPrefix(s.Headers.Get("User-Agent"), "Mozilla/5.0") {
				t.Errorf("UA = %q, want Mozilla", s.Headers.Get("User-Agent"))
			}
			if s.Headers.Get("X-Client-Platform") != "workbuddy" {
				t.Errorf("platform = %q", s.Headers.Get("X-Client-Platform"))
			}
		})
	}
}

func TestParseGrowthProfileLive(t *testing.T) {
	raw := `{"code":0,"msg":"OK","data":{"completed":2,"first_visit":false,"level":2,
		"level_icon":"https://acc-1258344699.cos.accelerate.myqcloud.com/web/workbuddy/assets/badge-assets/badge-02.png",
		"level_name":"养虾入门","max_level":false,"total":6}}`
	p, err := ParseGrowthProfile([]byte(raw))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if p.Level != 2 || p.LevelName != "养虾入门" || p.Completed != 2 || p.Total != 6 {
		t.Errorf("profile = %+v", p)
	}
	if p.MaxLevel {
		t.Error("max_level should be false")
	}
}

func TestParseGrowthBadgesLive(t *testing.T) {
	raw := `{"code":0,"msg":"OK","data":{"badges":[
		{"task_id":1,"code":"first_chat","title":"完成一次对话","earned":false,
		 "url":"https://x/badge1.png","share_uuid":"","record_id":0,
		 "claimed":false,"claimable":false,"badge_name":"养虾尝试","task_type":"beginner"},
		{"task_id":2,"code":"skill_installed","title":"完成技能安装","earned":true,
		 "url":"https://x/badge2.png","badge_name":"养虾入门","task_type":"beginner"}]}}`
	bs, err := ParseGrowthBadges([]byte(raw))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(bs) != 2 {
		t.Fatalf("badges = %d, want 2", len(bs))
	}
	if bs[0].Code != "first_chat" || bs[0].BadgeName != "养虾尝试" || bs[0].Earned {
		t.Errorf("badge0 = %+v", bs[0])
	}
	if !bs[1].Earned {
		t.Errorf("badge1 should be earned")
	}
}

func TestParseRedeemSummaryLive(t *testing.T) {
	raw := `{"code":0,"msg":"OK","data":{"starter_count":0,"advanced_count":0,
		"legendary_count":0,"starter_status":"locked","advanced_status":"locked",
		"legendary_status":"locked","total_consumed":0,"remaining_days":1,"month_total_days":1}}`
	r, err := ParseGrowthRedeemSummary([]byte(raw))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if r.StarterStatus != "locked" || r.RemainingDays != 1 || r.MonthTotalDays != 1 {
		t.Errorf("redeem = %+v", r)
	}
}

func TestParseLotteryPrizesLive(t *testing.T) {
	raw := `{"code":0,"msg":"OK","data":{"prizes":[
		{"prize_code":"积分_1","prize_name":"10 积分","prize_type":"credit",
		 "credit_amount":10,"probability_pct":45,"icon_url":""},
		{"prize_code":"实物奖励","prize_name":"杯子","prize_type":"physical",
		 "credit_amount":0,"probability_pct":0.0003,"icon_url":""}]}}`
	ps, err := ParseLotteryPrizes([]byte(raw))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(ps) != 2 {
		t.Fatalf("prizes = %d, want 2", len(ps))
	}
	if ps[0].PrizeType != "credit" || ps[0].CreditAmount != 10 || ps[0].ProbabilityPct != 45 {
		t.Errorf("prize0 = %+v", ps[0])
	}
	if ps[1].PrizeType != "physical" {
		t.Errorf("prize1 = %+v", ps[1])
	}
}

// TestParseGrowthDataBizError pins the business-error path.
func TestParseGrowthDataBizError(t *testing.T) {
	_, err := ParseGrowthProfile([]byte(`{"code":14231,"msg":"not initialized"}`))
	if err == nil {
		t.Fatal("expected error")
	}
	be, ok := err.(*GrowthBizError)
	if !ok {
		t.Fatalf("error type %T, want *GrowthBizError", err)
	}
	if be.Code != 14231 {
		t.Errorf("code = %d", be.Code)
	}
}

// TestParseGrowthHeatmap covers both wire shapes. The heatmap was the one
// growth endpoint with a path constant but no spec/parser, so it could not be
// called at all.
func TestParseGrowthHeatmap(t *testing.T) {
	const envelope = `{"code":0,"msg":"OK","data":{"cells":[
		{"date":"2026-12-06","score":0,"has_new_buddy":false},
		{"date":"2026-12-07","score":3,"has_new_buddy":false},
		{"date":"2026-12-08","score":5,"has_new_buddy":true}]}}`
	const unwrapped = `{"cells":[
		{"date":"2026-12-06","score":0,"has_new_buddy":false},
		{"date":"2026-12-07","score":3,"has_new_buddy":false},
		{"date":"2026-12-08","score":5,"has_new_buddy":true}]}`

	for name, raw := range map[string]string{"envelope": envelope, "unwrapped": unwrapped} {
		h, err := ParseGrowthHeatmap([]byte(raw))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(h.Cells) != 3 {
			t.Fatalf("%s: cells = %d, want 3", name, len(h.Cells))
		}
		if h.Cells[2].Score != 5 || !h.Cells[2].HasNewBuddy {
			t.Errorf("%s: last cell = %+v", name, h.Cells[2])
		}
		if got := h.ActiveDays(); got != 2 {
			t.Errorf("%s: ActiveDays = %d, want 2", name, got)
		}
	}
}
