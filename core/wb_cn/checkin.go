package wb_cn

// checkin.go: WB CN daily check-in (billing domain). Ported from V2 checkin.go.
//   POST /v2/billing/meter/daily-checkin            action
//   POST /v2/billing/meter/checkin-activity-status  status probe

import (
	"encoding/json"

	"github.com/lkxlzx/workbuddy-plugin/v3/core"
	"github.com/lkxlzx/workbuddy-plugin/v3/engine"
)

const (
	checkinActionPath = "/v2/billing/meter/daily-checkin"
	checkinStatusPath = "/v2/billing/meter/checkin-activity-status"
)

// CheckinStatus is the check-in state payload.
type CheckinStatus struct {
	TodayCheckedIn bool `json:"today_checked_in"`
	StreakDays     int  `json:"streak_days"`
	DailyCredit    int  `json:"daily_credit"`
	TodayCredit    int  `json:"today_credit"`
	Active         bool `json:"active"`
	WeekDays       int  `json:"week_checkin_days,omitempty"`
	// WeekProgress is the current week's 7-day check-in marks (today is last).
	WeekProgress []bool   `json:"week_progress,omitempty"`
	CheckinDates []string `json:"checkin_dates,omitempty"`
	TotalCredits int      `json:"total_credits,omitempty"`
	IsStreakDay  bool     `json:"is_streak_day,omitempty"`
}

// CheckinStatusSpec probes today's check-in state.
func (Core) CheckinStatusSpec(acc *core.Account) (*engine.RequestSpec, error) {
	t, err := tokensOf(acc)
	if err != nil {
		return nil, err
	}
	h := billingHeaders(acc, t)
	return &engine.RequestSpec{
		Method: "POST", URL: billingBase + checkinStatusPath, Headers: h, Body: []byte("{}"),
		ProxyURL: acc.ProxyURL, BucketKey: growthBucketKey(acc),
	}, nil
}

// CheckinActionSpec performs the daily check-in.
func (Core) CheckinActionSpec(acc *core.Account) (*engine.RequestSpec, error) {
	t, err := tokensOf(acc)
	if err != nil {
		return nil, err
	}
	h := billingHeaders(acc, t)
	return &engine.RequestSpec{
		Method: "POST", URL: billingBase + checkinActionPath, Headers: h, Body: []byte("{}"),
		ProxyURL: acc.ProxyURL, BucketKey: growthBucketKey(acc),
	}, nil
}

// ParseCheckinStatus decodes the check-in status data block.
func ParseCheckinStatus(data json.RawMessage) (*CheckinStatus, error) {
	out := &CheckinStatus{}
	if len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}
