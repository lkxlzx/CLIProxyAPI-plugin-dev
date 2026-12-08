package wb_cn

// growthapi.go: the growth-center endpoints the web page (/profile/growth-center)
// calls but the plugin had no bindings for. All verified live on 2026-12-08 with
// a personal account (code 0, real payloads).
//
//	GET /v2/activity/growth/profile          level progress
//	GET /v2/activity/growth/badges           badge wall
//	GET /activity/growth/buddy/list          owned buddies
//	GET /activity/growth/buddy/templates     buddy templates
//	GET /activity/growth/buddy/travel/config travel locations
//	GET /activity/growth/buddy/travel/records travel history
//	GET /activity/growth/redeem/summary      streak-redeem tiers
//	GET /activity/growth/lottery/prizes      prize table
//	GET /activity/growth/lottery/rewards     claimed rewards
//	GET /activity/growth/lottery/draws       draw history
//	GET /activity/growth/faq                 FAQ blob
//
// These use the browser identity (see browserHeaders) like the rest of the
// growth surface.

import (
	"encoding/json"
	"fmt"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
)

const (
	growthProfilePath       = "/v2/activity/growth/profile"
	growthBadgesPath        = "/v2/activity/growth/badges"
	growthBuddyListPath     = "/activity/growth/buddy/list"
	growthBuddyTemplates    = "/activity/growth/buddy/templates"
	growthTravelConfigPath  = "/activity/growth/buddy/travel/config"
	growthTravelRecordsPath = "/activity/growth/buddy/travel/records"
	growthRedeemSummaryPath = "/activity/growth/redeem/summary"
	growthLotteryPrizesPath = "/activity/growth/lottery/prizes"
	growthLotteryRewards    = "/activity/growth/lottery/rewards"
	growthLotteryDraws      = "/activity/growth/lottery/draws"
	growthFAQPath           = "/activity/growth/faq"
)

// --- specs ---

func growthGet(acc *core.Account, path string) (*engine.RequestSpec, error) {
	t, err := tokensOf(acc)
	if err != nil {
		return nil, err
	}
	h := browserHeaders(acc, t)
	return &engine.RequestSpec{
		Method: "GET", URL: growthWebBaseCN + path, Headers: h,
		ProxyURL: acc.ProxyURL, BucketKey: growthBucketKey(acc),
	}, nil
}

// GrowthProfileSpec fetches level progress.
func (Core) GrowthProfileSpec(acc *core.Account) (*engine.RequestSpec, error) {
	return growthGet(acc, growthProfilePath)
}

// GrowthBadgesSpec fetches the badge wall.
func (Core) GrowthBadgesSpec(acc *core.Account) (*engine.RequestSpec, error) {
	return growthGet(acc, growthBadgesPath)
}

// GrowthBuddyListSpec lists owned buddies.
func (Core) GrowthBuddyListSpec(acc *core.Account) (*engine.RequestSpec, error) {
	return growthGet(acc, growthBuddyListPath)
}

// GrowthBuddyTemplatesSpec lists buddy templates.
func (Core) GrowthBuddyTemplatesSpec(acc *core.Account) (*engine.RequestSpec, error) {
	return growthGet(acc, growthBuddyTemplates)
}

// GrowthTravelConfigSpec lists travel locations.
func (Core) GrowthTravelConfigSpec(acc *core.Account) (*engine.RequestSpec, error) {
	return growthGet(acc, growthTravelConfigPath)
}

// GrowthTravelRecordsSpec lists past trips.
func (Core) GrowthTravelRecordsSpec(acc *core.Account) (*engine.RequestSpec, error) {
	return growthGet(acc, growthTravelRecordsPath)
}

// GrowthRedeemSummarySpec fetches streak-redeem tier state.
func (Core) GrowthRedeemSummarySpec(acc *core.Account) (*engine.RequestSpec, error) {
	return growthGet(acc, growthRedeemSummaryPath)
}

// GrowthLotteryPrizesSpec fetches the prize table.
func (Core) GrowthLotteryPrizesSpec(acc *core.Account) (*engine.RequestSpec, error) {
	return growthGet(acc, growthLotteryPrizesPath)
}

// GrowthLotteryRewardsSpec fetches claimed lottery rewards.
func (Core) GrowthLotteryRewardsSpec(acc *core.Account) (*engine.RequestSpec, error) {
	return growthGet(acc, growthLotteryRewards)
}

// GrowthLotteryDrawsSpec fetches draw history.
func (Core) GrowthLotteryDrawsSpec(acc *core.Account) (*engine.RequestSpec, error) {
	return growthGet(acc, growthLotteryDraws)
}

// GrowthFAQSpec fetches the growth FAQ.
func (Core) GrowthFAQSpec(acc *core.Account) (*engine.RequestSpec, error) {
	return growthGet(acc, growthFAQPath)
}

// GrowthHeatmapSpec fetches the yearly activity heatmap (one cell per day).
func (Core) GrowthHeatmapSpec(acc *core.Account) (*engine.RequestSpec, error) {
	return growthGet(acc, growthHeatmapPath)
}

// --- domain types ---

// GrowthHeatmapCell is one day in the heatmap. `score` is the activity level
// the official growth-center grid colours by; `has_new_buddy` marks a day a
// buddy was first obtained.
type GrowthHeatmapCell struct {
	Date        string `json:"date"`
	Score       int    `json:"score"`
	HasNewBuddy bool   `json:"has_new_buddy"`
}

// GrowthHeatmap is the full grid plus a few derived stats.
type GrowthHeatmap struct {
	Cells []GrowthHeatmapCell `json:"cells"`
}

// GrowthProfile mirrors /v2/activity/growth/profile.
type GrowthProfile struct {
	Completed  int    `json:"completed"`
	FirstVisit bool   `json:"first_visit"`
	Level      int    `json:"level"`
	LevelIcon  string `json:"level_icon"`
	LevelName  string `json:"level_name"`
	MaxLevel   bool   `json:"max_level"`
	Total      int    `json:"total"`
}

// GrowthBadge is one badge on the wall.
type GrowthBadge struct {
	TaskID    int    `json:"task_id"`
	Code      string `json:"code"`
	Title     string `json:"title"`
	Earned    bool   `json:"earned"`
	URL       string `json:"url"`
	ShareUUID string `json:"share_uuid"`
	RecordID  int64  `json:"record_id"`
	Claimed   bool   `json:"claimed"`
	Claimable bool   `json:"claimable"`
	BadgeName string `json:"badge_name"`
	TaskType  string `json:"task_type"`
}

// RedeemTier is one redeem tier state.
type RedeemTier struct {
	Level  string `json:"level"`
	Count  int    `json:"count"`
	Status string `json:"status"`
}

// GrowthRedeemSummary mirrors /activity/growth/redeem/summary.
type GrowthRedeemSummary struct {
	StarterCount    int    `json:"starter_count"`
	AdvancedCount   int    `json:"advanced_count"`
	LegendaryCount  int    `json:"legendary_count"`
	StarterStatus   string `json:"starter_status"`
	AdvancedStatus  string `json:"advanced_status"`
	LegendaryStatus string `json:"legendary_status"`
	TotalConsumed   int    `json:"total_consumed"`
	RemainingDays   int    `json:"remaining_days"`
	MonthTotalDays  int    `json:"month_total_days"`
}

// LotteryPrize is one prize row.
type LotteryPrize struct {
	PrizeCode      string  `json:"prize_code"`
	PrizeName      string  `json:"prize_name"`
	PrizeType      string  `json:"prize_type"`
	CreditAmount   float64 `json:"credit_amount"`
	ProbabilityPct float64 `json:"probability_pct"`
	IconURL        string  `json:"icon_url"`
}

// --- parsers ---

// growthData unmarshals the {code,msg,data} envelope into v.
func growthData(raw []byte, v any, what string) error {
	var root struct {
		Code int             `json:"code"`
		Msg  string          `json:"msg"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &root); err != nil {
		return fmt.Errorf("%s not JSON: %w", what, err)
	}
	if root.Code != 0 {
		return &GrowthBizError{Code: root.Code, Msg: root.Msg}
	}
	if len(root.Data) == 0 || string(root.Data) == "null" {
		return nil
	}
	return json.Unmarshal(root.Data, v)
}

// ParseGrowthProfile decodes the level-progress payload.
func ParseGrowthProfile(raw []byte) (*GrowthProfile, error) {
	out := &GrowthProfile{}
	if err := growthData(raw, out, "growth profile"); err != nil {
		return nil, err
	}
	return out, nil
}

// ParseGrowthBadges decodes the badge wall.
func ParseGrowthBadges(raw []byte) ([]GrowthBadge, error) {
	var d struct {
		Badges []GrowthBadge `json:"badges"`
	}
	if err := growthData(raw, &d, "growth badges"); err != nil {
		return nil, err
	}
	return d.Badges, nil
}

// ParseGrowthRedeemSummary decodes the redeem-tier state.
func ParseGrowthRedeemSummary(raw []byte) (*GrowthRedeemSummary, error) {
	out := &GrowthRedeemSummary{}
	if err := growthData(raw, out, "redeem summary"); err != nil {
		return nil, err
	}
	return out, nil
}

// ParseLotteryPrizes decodes the prize table.
func ParseLotteryPrizes(raw []byte) ([]LotteryPrize, error) {
	var d struct {
		Prizes []LotteryPrize `json:"prizes"`
	}
	if err := growthData(raw, &d, "lottery prizes"); err != nil {
		return nil, err
	}
	return d.Prizes, nil
}

// ParseGrowthList decodes the generic {items,total,page,page_size} paged shape
// used by buddy/list, travel/records, lottery/rewards and lottery/draws.
func ParseGrowthList(raw []byte) (map[string]any, error) {
	out := map[string]any{}
	if err := growthData(raw, &out, "growth list"); err != nil {
		return nil, err
	}
	return out, nil
}

// ParseGrowthHeatmap decodes the activity heatmap.
//
// Accepts both the envelope and the already-unwrapped data object, same as
// ParseTravelStatus (GrowthDo unwraps before handing the payload over).
func ParseGrowthHeatmap(raw []byte) (*GrowthHeatmap, error) {
	out := &GrowthHeatmap{}
	var probe struct {
		Cells json.RawMessage `json:"cells"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return nil, fmt.Errorf("heatmap not JSON: %w", err)
	}
	if len(probe.Cells) == 0 {
		if err := growthData(raw, out, "heatmap"); err != nil {
			return nil, err
		}
		return out, nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return nil, fmt.Errorf("heatmap not JSON: %w", err)
	}
	return out, nil
}

// ActiveDays counts cells with any activity.
func (h GrowthHeatmap) ActiveDays() int {
	n := 0
	for _, c := range h.Cells {
		if c.Score > 0 {
			n++
		}
	}
	return n
}
