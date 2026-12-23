package wb_cn

// checkin.go: WB CN daily check-in (billing domain). Mirrors the official
// 5.12.3 desktop client (main/account.js CloudAccountRepo):
//
//	POST /v2/billing/meter/checkin-activity-status   state probe (empty body)
//	POST /v2/billing/meter/daily-checkin             claim      (empty body)
//	POST /v2/billing/meter/checkin-status            legacy probe, kept as fallback
//
// Response fields below are the full set the client maps (activity/theme/season
// fields included); anything absent simply decodes to the zero value.

import (
	"encoding/json"
	"strconv"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
)

const (
	checkinActionPath = "/v2/billing/meter/daily-checkin"
	checkinStatusPath = "/v2/billing/meter/checkin-activity-status"
	checkinLegacyPath = "/v2/billing/meter/checkin-status"
)

// CheckinMilestone is one cumulative check-in milestone (intl 2026-12-23
// capture: [{days:3,type:"cumulative",credit:50,claimed:false}, ...]).
type CheckinMilestone struct {
	Days    int    `json:"days"`
	Type    string `json:"type"`
	Credit  int    `json:"credit"`
	Claimed bool   `json:"claimed"`
}

// CheckinRecommendation is the plan-upgrade hint attached to the check-in
// status (intl capture: {plan_label:"Pro+", credits:3400}).
type CheckinRecommendation struct {
	PlanLabel string `json:"plan_label"`
	Credits   int    `json:"credits"`
}

// CheckinStatus is the check-in state payload. JSON tags mirror the upstream
// snake_case names; the panel reads the Go fields.
type CheckinStatus struct {
	Active            bool     `json:"active"`
	TodayCheckedIn    bool     `json:"today_checked_in"`
	StreakDays        int      `json:"streak_days"`
	DailyCredit       int      `json:"daily_credit"`
	TodayCredit       int      `json:"today_credit"`
	IsStreakDay       bool     `json:"is_streak_day"`
	NextStreakDay     int      `json:"next_streak_day"`
	StreakBonusDays   int      `json:"streak_bonus_days"`
	StreakBonusCredit int      `json:"streak_bonus_credit"`
	CheckinDates      []string `json:"checkin_dates"`
	// WeekCheckinDays / WeekProgress are sent by the CN server (verified
	// 2026-12-08): week_progress is a 7-element bool array, Monday..Sunday.
	// The panel uses them when checkin_dates is null.
	WeekCheckinDays int    `json:"week_checkin_days"`
	WeekProgress    []bool `json:"week_progress"`
	TotalCredits    int    `json:"total_credits"`
	// Intl (verified 2026-12-23 capture): cumulative check-in days, bonus
	// credits, next-day reward, milestones and the upgrade recommendation.
	CumulativeDays int                    `json:"cumulative_days"`
	BonusCredit    int                    `json:"bonus_credit"`
	TomorrowCredit int                    `json:"tomorrow_credit"`
	Milestones     []CheckinMilestone     `json:"milestones"`
	Recommendation *CheckinRecommendation `json:"recommendation"`

	// Activity presentation. The official client renders these directly; carried
	// here so the panel can show the same copy and theme without extra calls.
	//
	// Season is an INT upstream (verified live 2026-12-08: `"season":10`). Typing
	// it as string made json.Unmarshal fail on the whole payload — which returned
	// nil from CheckinView and silently rendered every account as "not checked
	// in". Kept as int; use intSeason() when a string form is needed.
	StartTime       string `json:"start_time"`
	EndTime         string `json:"end_time"`
	ThemeName       string `json:"theme_name"`
	Season          int    `json:"season"`
	ActivityName    string `json:"activity_name"`
	ClaimButtonText string `json:"claim_button_text"`
	// ActionButton is an OBJECT upstream: {show,text,action}. Kept raw so the
	// panel can read whichever fields it needs.
	ActionButton map[string]any `json:"action_button"`
}

// CheckinResult is the outcome of a claim attempt.
type CheckinResult struct {
	// Status is one of the Checkin* constants below.
	Status            string `json:"status"`
	Credit            int    `json:"credit,omitempty"`
	DailyCredit       int    `json:"daily_credit,omitempty"`
	BonusCredit       int    `json:"bonus_credit,omitempty"`
	StreakDays        int    `json:"streak_days,omitempty"`
	CumulativeDays    int    `json:"cumulative_days,omitempty"`
	IsStreakDay       bool   `json:"is_streak_day,omitempty"`
	NextStreakDay     int    `json:"next_streak_day,omitempty"`
	StreakBonusDays   int    `json:"streak_bonus_days,omitempty"`
	StreakBonusCredit int    `json:"streak_bonus_credit,omitempty"`
	TomorrowCredit    int    `json:"tomorrow_credit,omitempty"`
	ServerTime        string `json:"server_time,omitempty"`
	Message           string `json:"message,omitempty"`
}

// Check-in status values, matching the client enum (account.js mapCheckinStatus).
const (
	CheckinClaimed        = "claimed"
	CheckinAlreadyClaimed = "already_claimed"
	CheckinNotEligible    = "not_eligible"
	CheckinEventEnded     = "event_ended"
	CheckinUnknown        = "unknown"
)

// mapCheckinCode translates an upstream business code into a status, matching
// the official client exactly: 1001 already claimed, 1002 not eligible,
// 1003 event ended, anything else unknown.
func mapCheckinCode(code int) string {
	switch code {
	case 1001:
		return CheckinAlreadyClaimed
	case 1002:
		return CheckinNotEligible
	case 1003:
		return CheckinEventEnded
	default:
		return CheckinUnknown
	}
}

// CheckinStatusSpec probes today's check-in state.
func (Core) CheckinStatusSpec(acc *core.Account) (*engine.RequestSpec, error) {
	return checkinSpec(acc, checkinStatusPath)
}

// CheckinActionSpec performs the daily check-in.
func (Core) CheckinActionSpec(acc *core.Account) (*engine.RequestSpec, error) {
	return checkinSpec(acc, checkinActionPath)
}

// CheckinLegacyStatusSpec probes the older /billing/meter/checkin-status path,
// used only when checkin-activity-status is unavailable.
func (Core) CheckinLegacyStatusSpec(acc *core.Account) (*engine.RequestSpec, error) {
	return checkinSpec(acc, checkinLegacyPath)
}

func checkinSpec(acc *core.Account, path string) (*engine.RequestSpec, error) {
	t, err := tokensOf(acc)
	if err != nil {
		return nil, err
	}
	base, h := billingBase, billingHeaders(acc, t)
	if normalizeProduct(t.Product) == prodWorkBuddy && (path == checkinStatusPath || path == checkinActionPath) {
		base, h = wbDesktopAPIBase(t), wbDesktopCheckinHeaders(acc, t)
	}
	return &engine.RequestSpec{
		Method: "POST", URL: base + path, Headers: h,
		Body: []byte("{}"), ProxyURL: acc.ProxyURL, BucketKey: growthBucketKey(acc),
	}, nil
}

// ParseCheckinStatus decodes the status data block.
func ParseCheckinStatus(data json.RawMessage) (*CheckinStatus, error) {
	out := &CheckinStatus{}
	if len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// ParseCheckinEnvelope decodes a full {code,msg,data} status envelope and
// returns the status only when code == 0.
func ParseCheckinEnvelope(raw []byte) (*CheckinStatus, error) {
	var root struct {
		Code int             `json:"code"`
		Msg  string          `json:"msg"`
		Data json.RawMessage `json:"data"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &root); err != nil {
			return nil, err
		}
	}
	if root.Code != 0 {
		return nil, &CheckinError{Code: root.Code, Msg: root.Msg}
	}
	return ParseCheckinStatus(root.Data)
}

// ParseCheckinResult decodes a claim response into a structured result. The
// claim payload is flat in the client (e?.credit / e?.streak_days), but some
// builds nest it under data, so both layouts are accepted.
func ParseCheckinResult(raw []byte) (*CheckinResult, error) {
	type claimFields struct {
		Credit            int    `json:"credit"`
		DailyCredit       int    `json:"daily_credit"`
		BonusCredit       int    `json:"bonus_credit"`
		StreakDays        int    `json:"streak_days"`
		CumulativeDays    int    `json:"cumulative_days"`
		IsStreakDay       bool   `json:"is_streak_day"`
		NextStreakDay     int    `json:"next_streak_day"`
		StreakBonusDays   int    `json:"streak_bonus_days"`
		StreakBonusCredit int    `json:"streak_bonus_credit"`
		TomorrowCredit    int    `json:"tomorrow_credit"`
		ServerTime        string `json:"server_time"`
	}
	var root struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		claimFields
		Data *claimFields `json:"data"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &root); err != nil {
			return nil, err
		}
	}
	if root.Code != 0 {
		return &CheckinResult{Status: mapCheckinCode(root.Code), Message: root.Msg}, nil
	}
	f := root.claimFields
	if d := root.Data; d != nil {
		// Nested payload wins only where it carries a value.
		if d.Credit != 0 {
			f.Credit = d.Credit
		}
		if d.DailyCredit != 0 {
			f.DailyCredit = d.DailyCredit
		}
		if d.BonusCredit != 0 {
			f.BonusCredit = d.BonusCredit
		}
		if d.StreakDays != 0 {
			f.StreakDays = d.StreakDays
		}
		if d.CumulativeDays != 0 {
			f.CumulativeDays = d.CumulativeDays
		}
		if d.TomorrowCredit != 0 {
			f.TomorrowCredit = d.TomorrowCredit
		}
		if d.ServerTime != "" {
			f.ServerTime = d.ServerTime
		}
		f.IsStreakDay = f.IsStreakDay || d.IsStreakDay
		if d.NextStreakDay != 0 {
			f.NextStreakDay = d.NextStreakDay
		}
		if d.StreakBonusDays != 0 {
			f.StreakBonusDays = d.StreakBonusDays
		}
		if d.StreakBonusCredit != 0 {
			f.StreakBonusCredit = d.StreakBonusCredit
		}
	}
	return &CheckinResult{
		Status:            CheckinClaimed,
		Credit:            f.Credit,
		DailyCredit:       f.DailyCredit,
		BonusCredit:       f.BonusCredit,
		StreakDays:        f.StreakDays,
		CumulativeDays:    f.CumulativeDays,
		IsStreakDay:       f.IsStreakDay,
		NextStreakDay:     f.NextStreakDay,
		StreakBonusDays:   f.StreakBonusDays,
		StreakBonusCredit: f.StreakBonusCredit,
		TomorrowCredit:    f.TomorrowCredit,
		ServerTime:        f.ServerTime,
		Message:           root.Msg,
	}, nil
}

// CheckinError carries a non-zero upstream business code.
type CheckinError struct {
	Code int
	Msg  string
}

func (e *CheckinError) Error() string {
	if e.Msg != "" {
		return "checkin code=" + strconv.Itoa(e.Code) + " msg=" + e.Msg
	}
	return "checkin code=" + strconv.Itoa(e.Code)
}

// CheckinStatusOf maps a Code to its CheckinResult.Status.
func (e *CheckinError) CheckinStatusOf() string { return mapCheckinCode(e.Code) }
