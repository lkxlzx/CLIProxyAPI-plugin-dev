package activity

// feature/activity: daily check-in. CodeArts (delivery → claim → confirm) and
// WorkBuddy CN (billing daily-checkin) flows, plus the shared codeartsSigned*
// helpers used by the daily activity report.

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_cn"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// HandleCheckin runs daily check-in for one account (auth_index) or all.
func HandleCheckin(body []byte) internal.ManagementResponse {
	var req struct {
		AuthIndex string `json:"auth_index"`
	}
	if len(body) > 0 {
		_ = json.Unmarshal(body, &req)
	}
	if strings.TrimSpace(req.AuthIndex) != "" && req.AuthIndex != "all" {
		e, acc, err := internal.FindAccountEntry(req.AuthIndex)
		if err != nil || acc == nil {
			return internal.JSONResp(http.StatusNotFound, map[string]any{"ok": false, "error": "account not found"})
		}
		res := checkinOne(acc, e.AuthIndex)
		res["auth_index"] = e.AuthIndex
		// Normalize to a `status` string the single-account front-end reads
		// (ok | already | failed), in addition to the raw ok/already booleans.
		ok, _ := res["ok"].(bool)
		already, _ := res["already"].(bool)
		switch {
		case !ok:
			res["status"] = "failed"
		case already:
			res["status"] = "already"
		default:
			res["status"] = "ok"
		}
		return internal.JSONResp(http.StatusOK, res)
	}
	files, _ := hostauth.ListAuthFiles()
	var results []map[string]any
	allOK := true
	total := 0.0
	checked, already, failed := 0, 0, 0
	for _, e := range files {
		if e.Disabled {
			continue
		}
		acc, err := internal.AccountFromEntry(e)
		if err != nil || acc == nil {
			continue
		}
		// Check-in is CN/CodeArts only — never fire it at intl accounts (they
		// have no check-in; their daily activity is "daily_bonus").
		if acc.Provider != core.ProviderWBCN && acc.Provider != core.ProviderCodeArts {
			continue
		}
		r := checkinOne(acc, e.AuthIndex)
		r["auth_index"] = e.AuthIndex
		r["uid"] = acc.UID
		ok, _ := r["ok"].(bool)
		wasAlready, _ := r["already"].(bool)
		switch {
		case !ok:
			allOK = false
			failed++
		case wasAlready:
			already++
		default:
			checked++
		}
		if c, ok2 := r["credits"].(float64); ok2 {
			total += c
		}
		results = append(results, r)
	}
	return internal.JSONResp(http.StatusOK, map[string]any{
		"ok": allOK, "credits": total, "checked": checked, "already": already, "failed": failed, "results": results,
	})
}

// checkinOne dispatches a single account's daily check-in by provider.
func checkinOne(acc *core.Account, authIndex string) map[string]any {
	switch acc.Provider {
	case core.ProviderCodeArts:
		return codeartsCheckin(acc, authIndex)
	case core.ProviderWBCN:
		return wbCheckin(acc, authIndex)
	default:
		return map[string]any{"ok": false, "message": "签到仅支持国内版/CodeArts 账号"}
	}
}

// wbCheckin runs WB CN daily check-in (billing daily-checkin) + welfare accrual.
func wbCheckin(acc *core.Account, authIndex string) map[string]any {
	c := wb_cn.Core{}
	if sspec, err := c.CheckinStatusSpec(acc); err == nil {
		if data, derr := internal.GrowthDo(sspec); derr == nil {
			if st, perr := wb_cn.ParseCheckinStatus(data); perr == nil && st.TodayCheckedIn {
				// The server says today is already checked in (claimed by a
				// prior run, another client, or before the typed-ledger fix).
				// Record the typed 签到奖励 entry once per day so the credit
				// history shows the 100-credit check-in grant even when this
				// call did not perform the claim itself.
				credit := st.TodayCredit
				if credit <= 0 {
					credit = st.DailyCredit
				}
				if credit > 0 {
					internal.AddWelfareGrantTypedDeduped(acc, float64(credit), "checkin", "签到奖励", "checkin:"+shared.TodayCST(), true)
				}
				internal.RecordCheckin(authIndex) // persist today into checkin_history
				internal.InvalidateCheckinCache(authIndex)
				internal.Info.Invalidate(acc)
				return map[string]any{"ok": true, "already": true, "today_credit": st.TodayCredit, "streak_days": st.StreakDays, "message": "今日已签到"}
			}
		}
	}
	aspec, err := c.CheckinActionSpec(acc)
	if err != nil {
		return map[string]any{"ok": false, "message": err.Error()}
	}
	if _, err := internal.GrowthDo(aspec); err != nil {
		if strings.Contains(err.Error(), "已签到") {
			// Claim rejected as already checked in today: probe once so the
			// typed 签到奖励 entry can still be recorded for today.
			if sspec, serr := c.CheckinStatusSpec(acc); serr == nil {
				if data, derr := internal.GrowthDo(sspec); derr == nil {
					if st, perr := wb_cn.ParseCheckinStatus(data); perr == nil {
						credit := st.TodayCredit
						if credit <= 0 {
							credit = st.DailyCredit
						}
						if credit > 0 {
							internal.AddWelfareGrantTypedDeduped(acc, float64(credit), "checkin", "签到奖励", "checkin:"+shared.TodayCST(), true)
						}
					}
				}
			}
			internal.RecordCheckin(authIndex)
			internal.InvalidateCheckinCache(authIndex)
			internal.Info.Invalidate(acc)
			return map[string]any{"ok": true, "already": true, "message": "今日已签到"}
		}
		return map[string]any{"ok": false, "message": shared.Truncate(err.Error(), 160)}
	}
	credit := int64(0)
	streak := 0
	checkedIn := true
	if sspec, err := c.CheckinStatusSpec(acc); err == nil {
		if data, derr := internal.GrowthDo(sspec); derr == nil {
			if st, perr := wb_cn.ParseCheckinStatus(data); perr == nil {
				credit = int64(st.TodayCredit)
				if credit <= 0 {
					credit = int64(st.DailyCredit)
				}
				streak = st.StreakDays
				checkedIn = st.TodayCheckedIn
			}
		}
	}
	if credit > 0 {
		internal.AddWelfareGrantTypedDeduped(acc, float64(credit), "checkin", "签到奖励", "checkin:"+shared.TodayCST(), true)
	}
	// Persist today into the credential's checkin_history so the weekly dots are
	// driven by the recorded days, not a streak-derived guess (which can drift
	// on makeup cards / broken streaks / server-side streak semantics).
	internal.RecordCheckin(authIndex)
	internal.InvalidateCheckinCache(authIndex)
	internal.Info.Invalidate(acc)
	return map[string]any{"ok": true, "checked_in": checkedIn, "today_credit": credit, "streak_days": streak, "message": "签到成功"}
}

// codeartsCheckin runs delivery→claim→confirm for one CodeArts account.
func codeartsCheckin(acc *core.Account, authIndex string) map[string]any {
	ctx, cancel := internal.ReqCtx()
	defer cancel()
	listBody, err := internal.CodeartsSignedGet(ctx, acc, "/v1/ops/delivery?channel=IDE")
	if err != nil {
		return map[string]any{"ok": false, "message": err.Error()}
	}
	var data map[string]any
	if err := json.Unmarshal(listBody, &data); err != nil {
		return map[string]any{"ok": false, "message": "decode delivery: " + err.Error()}
	}
	items := internal.ExtractItems(data)
	claimed := 0
	total := 0.0
	for _, item := range items {
		if !internal.IsCodeArtsCheckinCampaign(item) {
			continue
		}
		status := strings.ToUpper(shared.Str(item["status"]))
		if status == "CONFIRMED" || status == "CONSUMED" {
			continue
		}
		if status != "ELIGIBLE" {
			continue
		}
		if !shared.Truthy(item["claimable"]) {
			continue
		}
		campaignID := item["campaignId"]
		if _, err := internal.CodeartsSignedPost(ctx, acc, "/v1/ops/claim", map[string]any{
			"campaignId": campaignID, "channel": "IDE",
			"idempotentKey": "claim_" + shared.RandomHex(8),
		}); err != nil {
			continue
		}
		_, _ = internal.CodeartsSignedPost(ctx, acc, "/v1/ops/confirm", map[string]any{"campaignId": campaignID})
		credit := shared.ToFloat(item["pendingTotalAmount"])
		if credit == 0 {
			credit = shared.ToFloat(item["benefitAmount"])
		}
		total += credit
		claimed++
	}
	internal.InvalidateCheckinCache(authIndex)
	internal.Info.Invalidate(acc)
	msg := "无可领取的签到活动"
	if claimed > 0 {
		msg = "签到成功"
		// Persist today into the credential's check-in history so streak/weekly
		// dots accumulate locally (CodeArts returns no history from the server).
		internal.RecordCheckin(authIndex)
	}
	return map[string]any{"ok": true, "credits": total, "claimed": claimed, "message": msg}
}
