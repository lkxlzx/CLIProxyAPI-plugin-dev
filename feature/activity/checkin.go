package activity

// feature/activity: daily check-in. CodeArts (delivery → claim → confirm) and
// WorkBuddy CN (billing daily-checkin) flows, plus the shared codeartsSigned*
// helpers used by the daily activity report.

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_cn"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_intl"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// HandleCheckin runs daily check-in for one account (auth_index) or a batch.
// Batch mode accepts an optional region filter ("intl" / "cn" / "codearts") so
// the UI can expose one button per platform.
func HandleCheckin(body []byte) internal.ManagementResponse {
	var req struct {
		AuthIndex string `json:"auth_index"`
		Region    string `json:"region"`
	}
	if len(body) > 0 {
		_ = json.Unmarshal(body, &req)
	}
	wantRegion := strings.ToLower(strings.TrimSpace(req.Region))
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
		// Manual batch check-in also covers disabled accounts; only background
		// tickers skip them.
		acc, err := internal.AccountFromEntry(e)
		if err != nil || acc == nil {
			continue
		}
		// WorkBuddy (CN + intl) and CodeArts all support daily check-in.
		if acc.Provider != core.ProviderWBCN && acc.Provider != core.ProviderWBIntl && acc.Provider != core.ProviderCodeArts {
			continue
		}
		if wantRegion != "" && internal.ProviderRegion(acc.Provider) != wantRegion {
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
	case core.ProviderWBCN, core.ProviderWBIntl:
		return wbCheckin(acc, authIndex)
	default:
		return map[string]any{"ok": false, "message": "签到仅支持 WorkBuddy/CodeArts 账号"}
	}
}

// wbCheckin runs WorkBuddy daily check-in (CN + intl, billing daily-checkin) +
// welfare accrual. The intl realm serves the same paths/schema on
// www.workbuddy.ai (verified by the 2026-12-23 capture).
func wbCheckin(acc *core.Account, authIndex string) map[string]any {
	// Refresh an about-to-expire access token before the status/claim calls;
	// activity paths do not go through the executor's proactive-refresh lane.
	if fresh := internal.EnsureFreshCredential(core.Dispatch(acc.Provider), acc, authIndex); fresh != nil {
		acc = fresh
	}
	statusSpec := func(a *core.Account) (*engine.RequestSpec, error) {
		if a.Provider == core.ProviderWBIntl {
			return (wb_intl.Core{}).CheckinStatusSpec(a)
		}
		return (wb_cn.Core{}).CheckinStatusSpec(a)
	}
	actionSpec := func(a *core.Account) (*engine.RequestSpec, error) {
		if a.Provider == core.ProviderWBIntl {
			return (wb_intl.Core{}).CheckinActionSpec(a)
		}
		return (wb_cn.Core{}).CheckinActionSpec(a)
	}
	if sspec, err := statusSpec(acc); err == nil {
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
				return map[string]any{"ok": true, "already": true, "today_credit": st.TodayCredit,
					"daily_credit": st.DailyCredit, "streak_days": st.StreakDays,
					"cumulative_days": st.CumulativeDays, "bonus_credit": st.BonusCredit,
					"tomorrow_credit": st.TomorrowCredit, "total_credits": st.TotalCredits,
					"milestones": st.Milestones, "recommendation": st.Recommendation, "message": "今日已签到"}
			}
		}
	}
	aspec, err := actionSpec(acc)
	if err != nil {
		return map[string]any{"ok": false, "message": err.Error()}
	}
	if _, err := internal.GrowthDo(aspec); err != nil {
		if strings.Contains(err.Error(), "已签到") {
			// Claim rejected as already checked in today: probe once so the
			// typed 签到奖励 entry can still be recorded for today.
			if sspec, serr := statusSpec(acc); serr == nil {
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
	if sspec, err := statusSpec(acc); err == nil {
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
	res := map[string]any{"ok": true, "checked_in": checkedIn, "today_credit": credit, "streak_days": streak, "message": "签到成功"}
	if sspec, err := statusSpec(acc); err == nil {
		if data, derr := internal.GrowthDo(sspec); derr == nil {
			if st, perr := wb_cn.ParseCheckinStatus(data); perr == nil {
				res["daily_credit"] = st.DailyCredit
				res["cumulative_days"] = st.CumulativeDays
				res["bonus_credit"] = st.BonusCredit
				res["tomorrow_credit"] = st.TomorrowCredit
				res["total_credits"] = st.TotalCredits
				res["milestones"] = st.Milestones
				res["recommendation"] = st.Recommendation
			}
		}
	}
	return res
}

// codeartsCampaignID returns the campaign identifier as a string. The upstream
// payload may encode it as a JSON number (float64) or a string; passing the raw
// value through is fine for encoding/json, but the idempotency key needs a
// stable textual id.
func codeartsCampaignID(item map[string]any) any {
	if v, ok := item["campaignId"]; ok {
		return v
	}
	return ""
}

func codeartsCampaignIDStr(item map[string]any) string {
	return shared.Str(item["campaignId"])
}

// decodeCodeArtsDelivery decodes /v1/ops/delivery with UseNumber so numeric
// campaignId values keep their exact digit sequence (plain float64 decoding
// turns large ids into "1.23e+06" when formatted, corrupting claim requests
// and idempotency keys).
func decodeCodeArtsDelivery(raw []byte) (map[string]any, error) {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	var data map[string]any
	if err := dec.Decode(&data); err != nil {
		return nil, err
	}
	return data, nil
}

// codeartsBenefitCredit reads the credited amount of one delivery campaign.
// pendingTotalAmount is the amount that will actually land; benefitAmount is
// the nominal benefit figure and is used as a fallback.
func codeartsBenefitCredit(item map[string]any) float64 {
	if v := shared.ToFloat(item["pendingTotalAmount"]); v > 0 {
		return v
	}
	return shared.ToFloat(item["benefitAmount"])
}

// codeartsCheckin runs delivery→claim→confirm for one CodeArts account.
//
// Upstream delivery items use the lifecycle:
//
//	ELIGIBLE (claimable=true) --claim--> CLAIMED --confirm--> CONFIRMED
//
// A run can be interrupted after claim but before confirm (network error,
// timeout, plugin unload). The item then sits in CLAIMED: a claim-only loop that
// skips non-ELIGIBLE states can never finish it. This loop therefore resumes
// CLAIMED items with confirm only, and only calls claim for ELIGIBLE+claimable.
// Each stage's business code is checked (non-zero code = rejection); confirm
// errors are treated as "not finished" rather than silently counted as success.
func codeartsCheckin(acc *core.Account, authIndex string) map[string]any {
	// Pre-flight STS refresh: activity calls sign with the account's STS
	// credential. If the background ticker has not rotated an expiring token
	// yet, signing with the stale STS returns APIG.0301 Unauthorized and every
	// action fails without an actionable error. Refreshing here (under the same
	// per-auth lock as every other refresh path) keeps the signed calls valid.
	if fresh := internal.EnsureFreshCredential(core.Dispatch(core.ProviderCodeArts), acc, authIndex); fresh != nil {
		acc = fresh
	}
	ctx, cancel := internal.ReqCtx()
	defer cancel()
	listBody, err := internal.CodeartsSignedGet(ctx, acc, "/v1/ops/delivery?channel=IDE")
	if err != nil {
		return map[string]any{"ok": false, "message": err.Error()}
	}
	data, derr := decodeCodeArtsDelivery(listBody)
	if derr != nil {
		return map[string]any{"ok": false, "message": "decode delivery: " + derr.Error()}
	}
	items := internal.ExtractItems(data)
	claimed := 0
	total := 0.0
	// today's daily-checkin credit is used for the typed ledger row even when
	// the campaign was already confirmed before this run.
	todayCredit := 0.0
	failures := 0
	lastErr := ""
	today := shared.TodayCST()

	for _, item := range items {
		if !internal.IsCodeArtsCheckinCampaign(item) {
			continue
		}
		credit := codeartsBenefitCredit(item)
		campaignID := codeartsCampaignID(item)
		// Idempotency key is stable per (account, CST day, campaign) so a retry
		// after a partial failure replays the SAME logical claim instead of
		// minting a new key (which upstream treats as a fresh claim).
		idemKey := "claim_" + shared.Sha256Hex([]byte("codearts-checkin|" + acc.UID + "|" + today + "|" + codeartsCampaignIDStr(item)))[:32]
		status := strings.ToUpper(shared.Str(item["status"]))
		switch status {
		case "CONFIRMED", "CONSUMED":
			// Already completed upstream: count today's credit for the typed
			// ledger and stop (the campaign is done).
			if credit > 0 {
				todayCredit = credit
			}
			continue
		case "CLAIMED":
			// Previous run got as far as claim; finish the confirm stage.
			if err := codeartsConfirm(ctx, acc, campaignID); err != nil {
				failures++
				lastErr = "confirm: " + shared.Truncate(err.Error(), 140)
				continue
			}
			if credit > 0 {
				total += credit
				todayCredit = credit
			}
			claimed++
		case "ELIGIBLE":
			if !shared.Truthy(item["claimable"]) {
				continue
			}
			if err := codeartsClaim(ctx, acc, campaignID, idemKey); err != nil {
				// The idempotent replay can answer "already claimed" when a
				// previous attempt reached claim but never confirmed. In that
				// case fall through to confirm instead of counting a failure.
				if !isCodeArtsAlreadyClaimed(err) {
					failures++
					lastErr = "claim: " + shared.Truncate(err.Error(), 140)
					continue
				}
			}
			if err := codeartsConfirm(ctx, acc, campaignID); err != nil {
				// Claim succeeded when the upstream accepted the idempotent key.
				// If the claim response indicated already-claimed (a prior
				// attempt), confirm still needs to run; either way, a confirm
				// error leaves the item CLAIMED and the next run resumes it.
				failures++
				lastErr = "confirm: " + shared.Truncate(err.Error(), 140)
				continue
			}
			if credit > 0 {
				total += credit
				todayCredit = credit
			}
			claimed++
		}
	}
	internal.InvalidateCheckinCache(authIndex)
	internal.Info.Invalidate(acc)
	msg := "无可领取的签到活动"
	ok := true
	checkedToday := claimed > 0
	if claimed > 0 {
		msg = "签到成功"
	}
	if !checkedToday && todayCredit > 0 {
		// The campaign was already confirmed upstream today (claimed from the
		// official client, or by a previous plugin run): still record today's
		// typed check-in ledger entry once per day.
		checkedToday = true
		if msg == "无可领取的签到活动" {
			msg = "今日已签到"
		}
	}
	if checkedToday {
		if todayCredit > 0 {
			internal.AddWelfareGrantTypedDeduped(acc, todayCredit, "checkin", "签到奖励", "checkin:"+today, true)
		}
		// Persist today into the credential's check-in history so streak/weekly
		// dots accumulate locally (CodeArts returns no history from the server).
		internal.RecordCheckin(authIndex)
	}
	if failures > 0 && !checkedToday {
		ok = false
		if lastErr != "" {
			msg = "签到失败: " + lastErr
		}
	}
	if claimed == 0 && total == 0 && todayCredit > 0 {
		// Already confirmed upstream: report today's credited amount so the
		// caller shows the real 100-credit check-in instead of "+0".
		total = todayCredit
	}
	res := map[string]any{"ok": ok, "credits": total, "claimed": claimed, "message": msg}
	if failures > 0 {
		res["failed"] = failures
		if lastErr != "" {
			res["error"] = lastErr
		}
	}
	return res
}

// codeartsClaim posts the claim stage and rejects non-zero business codes.
func codeartsClaim(ctx context.Context, acc *core.Account, campaignID any, idemKey string) error {
	body, err := internal.CodeartsSignedPost(ctx, acc, "/v1/ops/claim", map[string]any{
		"campaignId": campaignID, "channel": "IDE", "idempotentKey": idemKey,
	})
	if err != nil {
		return err
	}
	return codeartsCheckBizCode(body, "claim")
}

// codeartsConfirm posts the confirm stage and rejects non-zero business codes.
func codeartsConfirm(ctx context.Context, acc *core.Account, campaignID any) error {
	body, err := internal.CodeartsSignedPost(ctx, acc, "/v1/ops/confirm", map[string]any{"campaignId": campaignID})
	if err != nil {
		return err
	}
	return codeartsCheckBizCode(body, "confirm")
}

// codeartsCheckBizCode reports an error when a CodeArts action envelope carries
// a non-zero business code. A response that is not JSON or omits code/errorCode
// is treated as accepted (some gateway builds return only HTTP status).
func codeartsCheckBizCode(raw []byte, action string) error {
	if len(raw) == 0 {
		return nil
	}
	var env map[string]any
	if json.Unmarshal(raw, &env) != nil || env == nil {
		return nil
	}
	code := shared.ToInt(env["code"])
	if errMsg := shared.Str(env["error_msg"]); errMsg != "" {
		return &codeartsBizError{action: action, code: code, msg: errMsg}
	}
	if code != 0 {
		msg := firstNonEmptyStr(shared.Str(env["msg"]), shared.Str(env["error_code"]), "code="+strconv.Itoa(code))
		return &codeartsBizError{action: action, code: code, msg: msg}
	}
	return nil
}

// isCodeArtsAlreadyClaimed reports whether a claim rejection means the campaign
// was already claimed earlier (so only the confirm stage remains).
func isCodeArtsAlreadyClaimed(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "already") || strings.Contains(err.Error(), "已领取") || strings.Contains(err.Error(), "已签到")
}

type codeartsBizError struct {
	action string
	code   int
	msg    string
}

func (e *codeartsBizError) Error() string {
	return e.action + " rejected: " + e.msg
}

func firstNonEmptyStr(vs ...string) string {
	for _, v := range vs {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
