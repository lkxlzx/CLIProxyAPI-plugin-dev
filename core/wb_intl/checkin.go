package wb_intl

// checkin.go: WorkBuddy 国际版每日签到（billing domain）。
//
// 2026-12-23 抓包（客户端 5.12.5）确认与国内版同路径同结构：
//
//	POST https://www.workbuddy.ai/v2/billing/meter/checkin-activity-status  {}
//	  → data:{active,today_checked_in,daily_credit:25,today_credit,total_credits,
//	          cumulative_days,streak_days,checkin_dates,start_time,end_time,
//	          milestones,bonus_credit,tomorrow_credit,recommendation}
//	POST https://www.workbuddy.ai/v2/billing/meter/daily-checkin           {}
//	  → data:{credit:25,daily_credit:25,bonus_credit:0,streak_days:1,
//	          cumulative_days:1,is_streak_day:false,server_time,tomorrow_credit:25}
//
// 请求头用桌面 Electron 身份：UA
// "Mozilla/5.0 (Windows NT 10.0; Win64; x64) ... WorkBuddyAI/5.12.5
//  workbuddy-ai/5.12.5 Chrome/138... Electron/37...", X-Client-Version 5.12.5,
//  X-Client-Platform windows, X-Client-Product workbuddy-ai, X-User-Id,
//  X-Domain www.workbuddy.ai, X-Device-Token, Bearer Authorization.
//
// 响应字段与国内版完全一致，因此复用 wb_cn 的 CheckinStatus / CheckinResult
// 解析器，只在这里提供 intl 的 host + header 构造。

import (
	"encoding/json"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_cn"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
)

const (
	checkinActionPath = "/v2/billing/meter/daily-checkin"
	checkinStatusPath = "/v2/billing/meter/checkin-activity-status"
	// intlCheckinUA is the Electron UA captured on the 2026-12-23 intl check-in
	// requests (client 5.12.5).
	intlCheckinUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) WorkBuddyAI/5.12.5 workbuddy-ai/5.12.5 Chrome/138.0.7204.251 Electron/37.10.3 Safari/537.36"
	// intlCheckinClientVersion matches the captured X-Client-Version.
	intlCheckinClientVersion = "5.12.5"
)

// CheckinStatusSpec probes today's intl check-in state.
func (Core) CheckinStatusSpec(acc *core.Account) (*engine.RequestSpec, error) {
	return intlCheckinSpec(acc, checkinStatusPath)
}

// CheckinActionSpec performs the intl daily check-in.
func (Core) CheckinActionSpec(acc *core.Account) (*engine.RequestSpec, error) {
	return intlCheckinSpec(acc, checkinActionPath)
}

// CheckinLegacyStatusSpec keeps parity with the CN core API surface; the intl
// capture only ever called checkin-activity-status.
func (Core) CheckinLegacyStatusSpec(acc *core.Account) (*engine.RequestSpec, error) {
	return intlCheckinSpec(acc, checkinStatusPath)
}

// intlBucketKey scopes per-account concurrency for intl billing requests.
func intlBucketKey(acc *core.Account) string { return "workbuddy|" + acc.UID }

func intlCheckinSpec(acc *core.Account, path string) (*engine.RequestSpec, error) {
	t, err := tokensOf(acc)
	if err != nil {
		return nil, err
	}
	h := billingHeaders(acc, t)
	// The captured check-in requests use the Electron desktop identity, not the
	// axios billing profile: swap UA and X-Client-Version to the captured ones,
	// and drop Accept-Language (absent from the captured check-in headers).
	h.Set("User-Agent", intlCheckinUA)
	h.Set("X-Client-Version", intlCheckinClientVersion)
	h.Del("Accept-Language")
	return &engine.RequestSpec{
		Method: "POST", URL: billingBase + path, Headers: h,
		Body: []byte("{}"), ProxyURL: acc.ProxyURL, BucketKey: intlBucketKey(acc),
	}, nil
}

// ParseCheckinStatus decodes the intl status payload (same schema as CN).
func ParseCheckinStatus(data json.RawMessage) (*wb_cn.CheckinStatus, error) {
	return wb_cn.ParseCheckinStatus(data)
}

// ParseCheckinResult decodes the intl claim payload (same schema as CN).
func ParseCheckinResult(raw []byte) (*wb_cn.CheckinResult, error) {
	return wb_cn.ParseCheckinResult(raw)
}
