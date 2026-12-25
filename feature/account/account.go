package account

import (
	"encoding/json"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// buildAccountView builds the UI-facing view for one account. Shared by the
// account list and the credits poll (which recomputes ui_summary after fresh
// balances arrive). recordLedger controls whether the local credit ledger is
// written; the credits poll already records it, so its summary rebuild skips
// the duplicate write.
func buildAccountView(e hostauth.HostAuthEntry, acc *core.Account, prov core.Provider, region string, recordLedger bool) map[string]any {
	view := map[string]any{
		"auth_index": e.AuthIndex,
		"auth_id":    e.ID,
		"name":       e.Name,
		"label":      shared.FirstNonEmpty(e.Label, e.Name),
		"provider":   string(prov),
		"region":     region,
		"disabled":   e.Disabled,
		"status":     internal.AcctStatus(e),
		"note":       e.Note,
		"success":    e.Success,
		"failed":     e.Failed,
	}
	// Last request: always a single point in time. The plugin's in-memory
	// executor record is exact; the host recent_requests history is only a
	// 10-minute bucket fallback converted to its end instant by
	// LastRequestFromEntry.
	if lastAt, hasAny := internal.LastRequestFromEntry(e); hasAny {
		view["last_request_at"] = lastAt
		view["latest_request_status"] = "已请求"
	}
	if rs, ok := internal.LookupRequestStatus(e.AuthIndex, e.ID); ok {
		view["latest_request_status"] = rs.Status
		view["latest_request"] = map[string]any{"status": rs.Status, "time": rs.Time.Format(time.RFC3339)}
		if _, has := view["last_request_at"]; !has {
			view["last_request_at"] = rs.Time.Format(time.RFC3339)
		}
		if rs.Message != "" {
			view["status_message"] = rs.Message
		}
	}
	if acc != nil {
		view["nickname"] = shared.FirstNonEmpty(acc.Nickname, acc.UID)
		view["uid_masked"] = shared.MaskUID(acc.UID)
		view["proxy_url"] = acc.ProxyURL
		// Surface every account-level attribute the credential carries so the
		// UI can use any of them (and future needs don't require backend
		// changes). Core-level values already set above take precedence.
		for k, v := range acc.Fields {
			if _, exists := view[k]; !exists {
				view[k] = v
			}
		}
		// Use the period-filtered token_quota view so the list's first paint
		// matches GET /plugins/token-quota (daily/monthly window usage, not
		// lifetime cumulative).
		if qv := tokenQuotaView(acc.Fields); qv != nil {
			view["token_quota"] = qv
		}
		// UI contract: token expiry as `token_expires_at` (unix seconds) for the
		// credential-validity column. The auth block's expiresAt is the CURRENT
		// token expiry (updated on refresh); the top-level expiresAt can be a
		// stale value from initial import, so auth_meta wins.
		if v, ok := view["token_expires_at"]; !ok || v == nil {
			if exp := internal.TokenExpiresAt(acc); exp > 0 {
				view["token_expires_at"] = exp
			}
		}
		// Canonical proxy: the UI reads `proxy`; make it authoritative from
		// acc.ProxyURL (proxy_url/proxy resolved) so a stale empty `proxy`
		// field carried in the credential never masks the real configured
		// value and the proxy tab shows/edits the actual setting.
		view["proxy"] = acc.ProxyURL
		view["proxy_url"] = acc.ProxyURL
		// Per-account credits floor (auth-doc field). accountFields already lifted
		// it into acc.Fields, so this needs no extra host round-trip and the list
		// can render the guard badge on first paint.
		view["credits_floor"] = shared.ToFloat(acc.Fields["credits_floor"])
	}
	// Credits + account info + models via infoengine, NON-BLOCKING cached
	// reads. The list must render immediately: a cold or failing upstream
	// (e.g. an unreachable CodeArts /snap-manager host) is warmed in the
	// background and its value shows up on a later poll. Blocking here made
	// the CodeArts tab show 0 until a 30s upstream timeout completed.
	// Read-only status (credits, check-in, daily activity, plan, models) is
	// populated for DISABLED accounts too: disabling an account only stops CPA
	// from routing model requests to it — it must not blank the panel's view
	// of that account. The account may still be used in the official client
	// (e.g. a check-in there), and the panel should reflect that. Side effects
	// that only matter for routed accounts (smart scheduling writes) stay
	// gated on !e.Disabled below.
	if acc != nil {
		var cr *core.CreditSnapshot
		var cerr error
		if e.Disabled {
			// Disabled accounts are not routed, so do not trigger any upstream
			// read for them: show the persisted last-good snapshot (if any).
			cr = internal.CreditLastGoodLoad(string(acc.Provider), acc.UID)
		} else {
			cr, cerr = internal.Info.GetCachedCredits(acc)
			if (cerr != nil || cr == nil) && acc.Provider == core.ProviderWBCN {
				// Cold cache / sustained upstream failure: restore the persisted
				// last-good snapshot (if any) so the row never shows 0 for an
				// enabled account whose balance was fetched before.
				cr = internal.CreditLastGoodLoad(string(acc.Provider), acc.UID)
				cerr = nil
			}
		}
		if cerr == nil && cr != nil {
			if recordLedger && !e.Disabled {
				internal.RecordCreditSnapshot(acc, e.AuthIndex, e.ID, cr.Remain, cr.Used, cr.Size, packageMaps(cr.Packages))
			}
			view["credits"] = creditSnapshotView(cr)
			view["credit_history"] = internal.CreditHistoryFor(acc)
			view["today_consumed"] = todayConsumedForCached(acc)
			if !e.Disabled {
				internal.ApplySmartSchedulingFor(acc, e.AuthIndex, cr)
			}
		}
		if acc.Provider == core.ProviderWBCN || acc.Provider == core.ProviderCodeArts {
			view["welfare_granted"] = internal.RoundCredit(internal.WelfareGrantedFor(acc))
		}
		// Check-in status for the "每日任务" board. NON-BLOCKING: the cached view
		// is served immediately and a stale/missing entry is refreshed in the
		// background, so the list poll never waits on an upstream probe (which
		// used to hold the HTTP request past the browser's timeout).
		if ckv := internal.CheckinViewCached(acc, e.AuthIndex); ckv != nil {
			view["checkin"] = ckv
		}
		if pkg := shared.FirstNonEmpty(acc.PackageName); pkg != "" {
			view["package"] = pkg
			view["plan"] = map[string]any{"name": pkg, "paid": acc.PlanPaid, "trial": acc.PlanTrial}
		}
		// Disabled accounts must not trigger background upstream account-info
		// fetches either; only use what is already cached (the call below would
		// spawn refreshAsync on a cache miss).
		var cachedInfo *core.AccountInfo
		if !e.Disabled {
			cachedInfo = internal.Info.GetCachedAccountInfo(acc)
		}
		if ai := cachedInfo; ai != nil {
			if _, has := view["plan"]; !has && ai.Package != "" {
				view["package"] = ai.Package
				view["plan"] = map[string]any{"name": ai.Package, "paid": ai.PlanPaid, "trial": ai.PlanTrial}
			}
			view["domain"] = ai.Domain
			view["platform"] = ai.Platform
			// Per-model token usage is recorded in token_quota.models (real
			// upstream usage). Merge it into the model catalog so the
			// "模型使用" table shows actual input/output/used tokens instead of
			// all-zero placeholders.
			perModel := tokenQuotaModels(acc)
			modelLimits := tokenQuotaModelLimits(acc.Fields)
			mu := make([]any, 0, len(ai.Models))
			qview := tokenQuotaView(acc.Fields)
			qModels, _ := qview["models"].(map[string]any)
			for _, m := range ai.Models {
				row := map[string]any{"model": m.ID, "name": m.Name, "total_tokens": 0, "used_tokens": 0}
				limit := modelLimits[m.ID]
				if u, ok := perModel[m.ID]; ok {
					row["input_tokens"] = u.input
					row["output_tokens"] = u.output
					row["cached_tokens"] = u.cached
					row["used_tokens"] = u.used
					row["total_tokens"] = u.used
					row["requests"] = u.requests
				}
				row["limit_tokens"] = limit
				row["limit"] = limit
				used := shared.ToInt(row["used_tokens"])
				row["used_percent"], row["status_text"], row["status_key"] = modelQuotaDisplay(int64(used), limit)
				if qm, ok := qModels[m.ID].(map[string]any); ok {
					row["effective_remaining"] = qm["effective_remaining"]
					row["effective_unlimited"] = qm["effective_unlimited"]
					row["effective_known"] = qm["effective_known"]
				}
				mu = append(mu, row)
			}
			view["model_usage"] = mu
		}
	}
	// Provider display fallbacks: CodeArts credentials don't carry platform /
	// chat endpoint / a human domain, and GetAccountInfo can blank them.
	if acc != nil && acc.Provider == core.ProviderCodeArts {
		if strings.TrimSpace(shared.Str(view["platform"])) == "" {
			view["platform"] = "CodeArts"
		}
		if strings.TrimSpace(shared.Str(view["domain"])) == "" || isOpaqueID(shared.Str(view["domain"])) {
			view["domain"] = "codearts.huaweicloud.com"
		}
	}
	if strings.TrimSpace(shared.Str(view["chat_endpoint"])) == "" && acc != nil {
		if ep := internal.ChatEndpointFor(acc); ep != "" {
			view["chat_endpoint"] = ep
		}
	}
	view["ui"] = internal.AccountUI(view)
	return view
}

func HandleAccountsList() internal.ManagementResponse {
	files, err := hostauth.ListAuthFiles()
	if err != nil {
		return internal.JSONResp(http.StatusInternalServerError, map[string]any{"error": err.Error(), "accounts": []any{}, "summary": map[string]any{}})
	}
	accounts := make([]map[string]any, 0, len(files))
	stats := map[string]int{"cn": 0, "intl": 0, "codearts": 0}
	var totalRemain, totalUsed, totalSize float64

	for _, e := range files {
		acc, _ := internal.AccountFromEntry(e)
		prov := core.Provider("")
		if acc != nil {
			prov = acc.Provider
		} else if p := hostauth.ProviderOfEntry(e); p != "" {
			prov = p
		}
		if prov == "" {
			continue // unknown provider — skip
		}
		region := internal.ProviderRegion(prov)
		view := buildAccountView(e, acc, prov, region, true)
		if c, ok := view["credits"].(map[string]any); ok && !e.Disabled {
			totalRemain += shared.ToFloat(c["remain"])
			totalUsed += shared.ToFloat(c["used"])
			totalSize += shared.ToFloat(c["size"])
		}
		stats[region]++
		accounts = append(accounts, view)
	}
	sort.SliceStable(accounts, func(i, j int) bool {
		return shared.Str(accounts[i]["label"]) < shared.Str(accounts[j]["label"])
	})
	summary := map[string]any{
		"account_count": len(accounts),
		"cn_count":      stats["cn"],
		"intl_count":    stats["intl"],
		"ca_count":      stats["codearts"],
		"remain":        shared.Round2(totalRemain),
		"used":          shared.Round2(totalUsed),
		"size":          shared.Round2(totalSize),
		"fetched_at":    time.Now().Format(time.RFC3339),
	}
	return internal.JSONResp(http.StatusOK, map[string]any{
		"summary":    summary,
		"ui_summary": internal.SumUI(accounts),
		"accounts":   accounts,
		"fetched_at": time.Now().Format(time.RFC3339),
	})
}

type perModelUsage struct {
	input, output, cached, used, requests int64
}

// tokenQuotaView builds the period-filtered token_quota view for the account
// detail endpoint: used/input/output/cached, per-model rows and remaining reflect
// the configured period window (daily/monthly/weekly bucket; total = lifetime).
// This keeps a detail refresh consistent with GET /plugins/token-quota, which
// is the panel's authoritative quota view.
func tokenQuotaView(fields map[string]any) map[string]any {
	tq, ok := fields["token_quota"].(map[string]any)
	if !ok {
		return nil
	}
	num := func(v any) int64 {
		switch n := v.(type) {
		case float64:
			return int64(n)
		case int64:
			return n
		case int:
			return int64(n)
		}
		return 0
	}
	str := func(v any) string {
		s, _ := v.(string)
		return s
	}
	period := strings.ToLower(strings.TrimSpace(str(tq["period"])))
	if period == "" {
		period = "monthly"
	}
	now := shared.NowCST()
	models := map[string]any{}
	modelLimits, _ := tq["model_limits"].(map[string]any)
	accountUsed := int64(0)
	limitTokens := num(tq["limit_tokens"])
	addModel := func(name string, m map[string]any) {
		limit := num(modelLimits[name])
		usedTok := num(m["used_tokens"])
		pct, statusText, statusKey := modelQuotaDisplay(usedTok, limit)
		// Unified availability: account shared remainder and model remainder;
		// take the smaller finite value, clamp at 0, keep unlimited/unknown
		// distinct.
		accRem := int64(-1)
		if limitTokens > 0 {
			accRem = limitTokens - accountUsed
			if accRem < 0 {
				accRem = 0
			}
		}
		modelRem := int64(-1)
		if limit > 0 {
			modelRem = limit - usedTok
			if modelRem < 0 {
				modelRem = 0
			}
		}
		effRem := int64(-1)
		switch {
		case accRem < 0 && modelRem < 0:
			effRem = -1
		case accRem < 0:
			effRem = modelRem
		case modelRem < 0:
			effRem = accRem
		default:
			effRem = accRem
			if modelRem < effRem {
				effRem = modelRem
			}
		}
		models[name] = map[string]any{
			"used_tokens":         usedTok,
			"input_tokens":        num(m["input_tokens"]),
			"output_tokens":       num(m["output_tokens"]),
			"cached_tokens":       num(m["cached_tokens"]),
			"requests":            num(m["requests"]),
			"limit_tokens":        limit,
			"limit":               limit,
			"used_percent":        pct,
			"status_text":         statusText,
			"status_key":          statusKey,
			"effective_remaining": effRem,
			"effective_unlimited": effRem < 0,
			"effective_known":     tq["enabled"] == true,
			"account_remaining":   accRem,
			"model_remaining":     modelRem,
		}
	}
	var used, input, output, cached int64
	if period == "total" {
		used, input, output, cached = num(tq["used_tokens"]), num(tq["input_tokens"]), num(tq["output_tokens"]), num(tq["cached_tokens"])
		accountUsed = used
		rawModels, _ := tq["models"].(map[string]any)
		for name, raw := range rawModels {
			if m, ok := raw.(map[string]any); ok {
				addModel(name, m)
			}
		}
	} else {
		periods, _ := tq["periods"].(map[string]any)
		buckets, _ := periods[period].(map[string]any)
		var key string
		switch period {
		case "daily":
			key = now.Format("2006-01-02")
		case "weekly":
			wd := int(now.Weekday())
			if wd == 0 {
				wd = 7
			}
			key = now.AddDate(0, 0, -(wd - 1)).Format("2006-01-02")
		default:
			key = now.Format("2006-01")
		}
		bucket, _ := buckets[key].(map[string]any)
		if bucket != nil {
			rawModels, _ := bucket["models"].(map[string]any)
			for _, raw := range rawModels {
				if m, ok := raw.(map[string]any); ok {
					used += num(m["used_tokens"])
					input += num(m["input_tokens"])
					output += num(m["output_tokens"])
					cached += num(m["cached_tokens"])
				}
			}
			accountUsed = used
			for name, raw := range rawModels {
				if m, ok := raw.(map[string]any); ok {
					addModel(name, m)
				}
			}
		}
	}
	remaining := int64(-1)
	if limitTokens > 0 {
		remaining = limitTokens - used
		if remaining < 0 {
			remaining = 0
		}
	}
	periodKey := "total"
	switch period {
	case "daily":
		periodKey = now.Format("2006-01-02")
	case "weekly":
		wd := int(now.Weekday())
		if wd == 0 {
			wd = 7
		}
		periodKey = now.AddDate(0, 0, -(wd - 1)).Format("2006-01-02")
	case "total":
	default:
		periodKey = now.Format("2006-01")
	}
	usedPct, _, _ := modelQuotaDisplay(used, limitTokens)
	statusText := "不限制"
	if limitTokens > 0 {
		_, statusText, _ = modelQuotaDisplay(used, limitTokens)
	}
	if tq["enabled"] != true {
		statusText = "未启用"
	}
	remainPct := 100.0
	if limitTokens > 0 {
		remainPct = float64(limitTokens-used) / float64(limitTokens) * 100
		if remainPct > 100 {
			remainPct = 100
		}
		if remainPct < 0 {
			remainPct = 0
		}
	}
	return map[string]any{
		"enabled":             tq["enabled"],
		"limit_tokens":        limitTokens,
		"unlimited":           limitTokens <= 0,
		"period":              period,
		"period_key":          periodKey,
		"used_tokens":         used,
		"input_tokens":        input,
		"output_tokens":       output,
		"cached_tokens":       cached,
		"remaining":           remaining,
		"effective_remaining": remaining,
		"effective_unlimited": remaining < 0,
		"effective_known":     tq["enabled"] == true,
		"used_percent":        usedPct,
		"remaining_percent":   remainPct,
		"status_text":         statusText,
		"model_limits":        tq["model_limits"],
		"models":              models,
	}
}

// tokenQuotaModels extracts per-model token usage from the credential's
// token_quota block, filtered to the account's configured period window
// (daily/monthly/weekly buckets under token_quota.periods; total = cumulative
// token_quota.models). Returns an empty map when unavailable.
func tokenQuotaModels(acc *core.Account) map[string]perModelUsage {
	out := map[string]perModelUsage{}
	if acc == nil {
		return out
	}
	tq, ok := acc.Fields["token_quota"].(map[string]any)
	if !ok {
		return out
	}
	num := func(v any) int64 {
		switch n := v.(type) {
		case float64:
			return int64(n)
		case int64:
			return n
		case int:
			return int64(n)
		}
		return 0
	}
	readModels := func(raw any) {
		models, ok := raw.(map[string]any)
		if !ok {
			return
		}
		for name, rawRow := range models {
			m, ok := rawRow.(map[string]any)
			if !ok {
				continue
			}
			out[name] = perModelUsage{
				input:    num(m["input_tokens"]),
				output:   num(m["output_tokens"]),
				cached:   num(m["cached_tokens"]),
				used:     num(m["used_tokens"]),
				requests: num(m["requests"]),
			}
		}
	}
	period := strings.ToLower(strings.TrimSpace(shared.Str(tq["period"])))
	if period == "" {
		period = "monthly"
	}
	if period == "total" {
		readModels(tq["models"])
		return out
	}
	periods, _ := tq["periods"].(map[string]any)
	buckets, _ := periods[period].(map[string]any)
	now := shared.NowCST()
	var key string
	switch period {
	case "daily":
		key = now.Format("2006-01-02")
	case "weekly":
		wd := int(now.Weekday())
		if wd == 0 {
			wd = 7
		}
		key = now.AddDate(0, 0, -(wd - 1)).Format("2006-01-02")
	default:
		key = now.Format("2006-01")
	}
	bucket, _ := buckets[key].(map[string]any)
	readModels(bucket["models"])
	return out
}

// isOpaqueID reports whether s looks like a raw backend id (e.g. a 32-char hex
// CodeArts domain_id) rather than a human-readable host/domain.
func isOpaqueID(s string) bool {
	if len(s) < 16 || strings.ContainsAny(s, ".:/ ") {
		return false
	}
	for _, r := range s {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
			return false
		}
	}
	return true
}

func HandleAccountDetail(idx string) internal.ManagementResponse {
	e, sa, err := internal.FindAccountEntry(idx)
	if err != nil {
		return internal.JSONResp(http.StatusNotFound, map[string]any{"ok": false, "error": "account not found"})
	}
	acc, perr := internal.AccountFromEntry(e)
	if perr != nil {
		return internal.JSONResp(http.StatusNotFound, map[string]any{"ok": false, "error": perr.Error()})
	}
	// FindAccountEntry builds a slim entry and cannot carry disabled/status/note.
	// Prefer the complete host list entry so detail never overwrites a real
	// disabled/note value with Go zero values.
	if files, ferr := hostauth.ListAuthFiles(); ferr == nil {
		for _, fe := range files {
			if fe.AuthIndex == e.AuthIndex {
				e = fe
				break
			}
		}
	}
	view := map[string]any{
		"auth_index": e.AuthIndex, "auth_id": e.ID, "name": e.Name, "label": shared.FirstNonEmpty(e.Label, e.Name), "uid": acc.UID,
		"nickname": acc.Nickname, "domain": acc.Domain, "proxy_url": acc.ProxyURL,
		"provider": string(acc.Provider), "region": internal.ProviderRegion(acc.Provider),
		"package_name": acc.PackageName, "plan_paid": acc.PlanPaid, "plan_trial": acc.PlanTrial,
		"disabled": e.Disabled, "status": internal.AcctStatus(e), "note": e.Note,
		"success": e.Success, "failed": e.Failed,
	}
	// Expose all account-level attributes to the UI.
	for k, v := range acc.Fields {
		if _, exists := view[k]; !exists {
			view[k] = v
		}
	}
	// Keep the credential-validity column populated on every detail refresh;
	// the detail endpoint is used by event-driven refreshes as well as manual
	// refresh buttons, and omitting this field reset the UI's tokenExpiresAt.
	if exp := internal.TokenExpiresAt(acc); exp > 0 {
		view["token_expires_at"] = exp
	}
	// The raw token_quota block carries lifetime counters, but the UI displays
	// period-window usage. Override it with the period-filtered view so a detail
	// refresh never swaps the modal back to the cumulative total.
	if qv := tokenQuotaView(acc.Fields); qv != nil {
		view["token_quota"] = qv
	}
	// Keep the schedule priority/weight visible on the detail view too, matching
	// the list/status views (they come through acc.Fields above only when set).
	if pkg := shared.FirstNonEmpty(acc.PackageName); pkg != "" {
		view["plan"] = map[string]any{"name": pkg, "paid": acc.PlanPaid, "trial": acc.PlanTrial}
	}
	// Canonical proxy for the detail/proxy tab (UI reads `proxy`).
	view["proxy"] = acc.ProxyURL
	view["proxy_url"] = acc.ProxyURL
	// Normalise the credits floor to a float regardless of how the auth doc stored
	// it (raw number vs string), so the modal input renders a number.
	view["credits_floor"] = shared.ToFloat(acc.Fields["credits_floor"])
	// Request counters + last-request outcome — reuse the host's unified request
	// records (lifetime success/failed + recent_requests buckets) instead of a
	// plugin-side stats engine. The full entry was selected above; retain the
	// lookup as a fallback for hosts that omit it from the list.
	if files, ferr := hostauth.ListAuthFiles(); ferr == nil {
		for _, fe := range files {
			if fe.AuthIndex != e.AuthIndex {
				continue
			}
			view["success"] = fe.Success
			view["failed"] = fe.Failed
			if lastAt, hasAny := internal.LastRequestFromEntry(fe); hasAny {
				view["last_request_at"] = lastAt
				view["latest_request_status"] = "已请求"
			}
			if rs, ok := internal.LookupRequestStatus(fe.AuthIndex, fe.ID); ok {
				view["latest_request_status"] = rs.Status
				if rs.Message != "" {
					view["status_message"] = rs.Message
				}
			}
			break
		}
	}
	// Provider-specific display fields the codearts credential lacks but the UI
	// renders unconditionally: platform + chat endpoint. WB carries platform in
	// its credential already; for codearts derive them from the provider.
	if strings.TrimSpace(shared.Str(view["platform"])) == "" && acc.Provider == core.ProviderCodeArts {
		view["platform"] = "CodeArts"
	}
	if acc.Provider == core.ProviderCodeArts {
		if d := shared.Str(view["domain"]); d == "" || isOpaqueID(d) {
			view["domain"] = "codearts.huaweicloud.com"
		}
	}
	if strings.TrimSpace(shared.Str(view["chat_endpoint"])) == "" {
		if ep := internal.ChatEndpointFor(acc); ep != "" {
			view["chat_endpoint"] = ep
		}
	}
	// Async STS refresh: the detail endpoint is polled (event-driven hits and
	// modal refreshes), so it must not block on a token-refresh round-trip.
	internal.EnsureFreshCredentialAsync(core.Dispatch(acc.Provider), acc, e.AuthIndex)
	// Non-blocking cached reads: the detail poll must return immediately and let
	// the background refresh update the cache for the next poll. Blocking here
	// (cold cache → up to 30s per upstream call) let the browser abort the
	// request, which surfaced as host "context canceled" warnings.
	cr, cerr := internal.Info.GetCachedCredits(acc)
	if (cerr != nil || cr == nil) && acc != nil && acc.Provider == core.ProviderWBCN {
		cr = internal.CreditLastGoodLoad(string(acc.Provider), acc.UID)
		cerr = nil
	}
	if cerr == nil && cr != nil {
		// Use the SAME shape as the list view: creditSnapshotView emits both
		// percent/remain_percent and updated/updated_at. Serializing the raw
		// CreditSnapshot struct only had "percent"/"updated", so the detail
		// refresh reset the UI's remain_percent to 0 while keeping the balances.
		view["credits"] = creditSnapshotView(cr)
		// Same enrichment the list view does. Without this the detail modal had
		// no 今日消耗 / 余额流水 / 签到, so opening an account showed less than the
		// row it was opened from.
		view["credit_history"] = internal.CreditHistoryFor(acc)
		view["today_consumed"] = todayConsumedForCached(acc)
	}
	// Check-in state is cached for a few seconds, so this costs no extra upstream
	// call when the list poll just fetched it.
	if ckv := internal.CheckinViewCached(acc, e.AuthIndex); ckv != nil {
		view["checkin"] = ckv
	}
	if ai := internal.Info.GetCachedAccountInfo(acc); ai != nil {
		if _, ok := view["package"]; !ok {
			view["package"] = ai.Package
		}
		view["models"] = ai.Models
	}
	_ = sa
	view["ui"] = internal.AccountUI(view)
	return internal.JSONResp(http.StatusOK, map[string]any{"ok": true, "account": view})
}

func HandleAccountDisabled(body []byte) internal.ManagementResponse {
	var req struct {
		AuthIndex string `json:"auth_index"`
		Disabled  bool   `json:"disabled"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return internal.JSONResp(http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
	}
	err := hostauth.UpdateAuth(req.AuthIndex, func(doc map[string]json.RawMessage) (bool, error) {
		disabledRaw, _ := json.Marshal(req.Disabled)
		doc["disabled"] = disabledRaw
		return true, nil
	})
	if err != nil {
		return internal.JSONResp(http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
	}
	return internal.JSONResp(http.StatusOK, map[string]any{"ok": true, "disabled": req.Disabled})
}

func HandleAccountProxy(body []byte) internal.ManagementResponse {
	var req struct {
		AuthIndex string  `json:"auth_index"`
		ProxyURL  *string `json:"proxy_url"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return internal.JSONResp(http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
	}
	if req.ProxyURL == nil {
		// Missing field is not a clear request: never wipe a configured proxy
		// because a caller omitted the key.
		return internal.JSONResp(http.StatusBadRequest, map[string]any{"ok": false, "error": "proxy_url is required (send empty string to clear)"})
	}
	proxyVal := strings.TrimSpace(*req.ProxyURL)
	// Validate the proxy URL before persisting: a malformed/unsupported value
	// would later fail url.Parse in the engine and SILENTLY fall back to a
	// direct connection (leaking the real egress IP while the user believes a
	// proxy is set). Mirrors V2: scheme ∈ {http,https,socks5,socks5h} + host.
	if p := proxyVal; p != "" {
		u, perr := url.Parse(p)
		if perr != nil || u.Scheme == "" || u.Host == "" {
			return internal.JSONResp(http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid proxy_url"})
		}
		switch strings.ToLower(u.Scheme) {
		case "http", "https", "socks5", "socks5h":
		default:
			return internal.JSONResp(http.StatusBadRequest, map[string]any{"ok": false, "error": "unsupported proxy scheme: " + u.Scheme})
		}
	}
	err := hostauth.UpdateAuth(req.AuthIndex, func(doc map[string]json.RawMessage) (bool, error) {
		if proxyVal == "" {
			delete(doc, "proxy_url")
			delete(doc, "proxy")
		} else {
			proxyRaw, _ := json.Marshal(proxyVal)
			doc["proxy_url"] = proxyRaw
			// Keep the legacy `proxy` key in sync so a stale old value cannot
			// reappear when a reader falls back to it.
			doc["proxy"] = proxyRaw
		}
		return true, nil
	})
	if err != nil {
		return internal.JSONResp(http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
	}
	return internal.JSONResp(http.StatusOK, map[string]any{"ok": true, "proxy_url": proxyVal})
}

func HandleRefresh() internal.ManagementResponse {
	return HandleAccountsList()
}

func HandleAccountsCredits() internal.ManagementResponse {
	files, err := hostauth.ListAuthFiles()
	if err != nil {
		return internal.JSONResp(http.StatusInternalServerError, map[string]any{"error": err.Error(), "items": []any{}})
	}
	// The 2.5s foreground poll must return promptly. It used to block on a
	// synchronous GetCreditsFresh (20s budget) + blocking CheckinView (10s) +
	// synchronous official-ledger walk per account; whenever that exceeded the
	// browser's fetch timeout the request was canceled and the host logged
	// "management handler ... context canceled". Every read below is now the
	// non-blocking cached variant that refreshes stale entries in the
	// background (deduplicated), so the handler returns in milliseconds and the
	// next poll carries the fresh value.

	// Include disabled accounts in the poll: their read-only status (check-in,
	// daily activity, cached credits) must stay visible and live. Only the
	// credit fetch differs: disabled accounts use the persisted last-good
	// snapshot instead of any upstream read.
	entries := make([]hostauth.HostAuthEntry, 0, len(files))
	for _, e := range files {
		entries = append(entries, e)
	}
	results := make([]map[string]any, len(entries))
	views := make([]map[string]any, len(entries))
	const maxConc = 8
	sem := make(chan struct{}, maxConc)
	var wg sync.WaitGroup
	for i := range entries {
		wg.Add(1)
		go func(j int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			e := entries[j]
			acc, aerr := internal.AccountFromEntry(e)
			if aerr != nil || acc == nil {
				return
			}
			// Piggyback a short-lived STS refresh in the BACKGROUND so CodeArts
			// never 401s on the read without blocking the poll.
			acc = internal.EnsureFreshCredentialAsync(core.Dispatch(acc.Provider), acc, e.AuthIndex)
			it := map[string]any{"auth_index": e.AuthIndex, "auth_id": e.ID, "disabled": e.Disabled}
			// Event-driven flag: set once per request hit (consumed by the
			// frontend to pull the full account detail), never an always-true
			// active-window flag that would re-fetch detail on every 2.5s poll.
			if internal.ConsumeAccountHitNotice(acc.Provider, acc.UID) {
				it["refresh_account"] = true
				it["data_refreshed_at"] = time.Now().Format(time.RFC3339)
			}
			var cr *core.CreditSnapshot
			var cerr error
			if e.Disabled {
				// Disabled accounts are not routed: no upstream read, just the
				// persisted last-good snapshot.
				cr = internal.CreditLastGoodLoad(string(acc.Provider), acc.UID)
			} else {
				cr, cerr = internal.Info.GetCachedCredits(acc)
				if (cerr != nil || cr == nil) && acc.Provider != core.ProviderCodeArts {
					// Cold cache / sustained upstream failure: keep showing the
					// persisted last-good balance instead of dropping remain/used/size
					// (which rendered 0). The background refresh fills the cache for
					// the next poll.
					cr = internal.CreditLastGoodLoad(string(acc.Provider), acc.UID)
					cerr = nil
				}
			}
			if cerr == nil && cr != nil {
				it["remain"] = cr.Remain
				it["used"] = cr.Used
				it["size"] = cr.Size
				it["remain_percent"] = cr.Percent
				// usedPercent drives the 额度 column's percentage + progress bar.
				// Omitting it let the poll backfill remain/used/size while the bar
				// stayed stuck at 0.0% until a full /accounts reload.
				it["usedPercent"] = cr.UsedPercent
				it["updated_at"] = cr.Updated
				pkgs := make([]map[string]any, 0, len(cr.Packages))
				for _, p := range cr.Packages {
					pkgs = append(pkgs, internal.PackageView(p))
				}
				it["packages"] = pkgs
				// Always persist the refreshed baseline AND surface the updated
				// local ledger in this same poll response so the frontend's
				// credit_history follows actual usage changes. Disabled accounts
				// carry the last-good snapshot only, so never append ledger rows
				// from it.
				if !e.Disabled {
					internal.RecordCreditSnapshot(acc, e.AuthIndex, e.ID, cr.Remain, cr.Used, cr.Size, packageMaps(cr.Packages))
				}
				it["credit_history"] = internal.CreditHistoryFor(acc)
				it["today_consumed"] = todayConsumedForCached(acc)
			}
			// Piggyback check-in / daily-activity state so the same poll refreshes the
			// "每日任务" board (cached, non-blocking; stale entries refresh in the
			// background).
			if ckv := internal.CheckinViewCached(acc, e.AuthIndex); ckv != nil {
				it["checkin"] = ckv
			}
			it["ui"] = internal.AccountCreditsUI(it)
			// Build the summary view AFTER the fresh credits fetch above so the
			// summary reflects the balances just polled (not the previous cache).
			view := buildAccountView(e, acc, acc.Provider, internal.ProviderRegion(acc.Provider), false)
			// Carry the account's plan / period token quota in the SAME poll so
			// an event-driven hit updates every panel field at once, not only
			// credits (the frontend merges token_quota/model_usage/plan from
			// this response).
			if exp, ok := view["token_expires_at"]; ok && exp != nil {
				it["token_expires_at"] = exp
			}
			if pl, ok := view["plan"]; ok && pl != nil {
				it["plan"] = pl
			}
			if tq, ok := view["token_quota"]; ok && tq != nil {
				it["token_quota"] = tq
			}
			if mu, ok := view["model_usage"].([]any); ok {
				it["model_usage"] = mu
			}
			views[j] = view
			results[j] = it
		}(i)
	}
	wg.Wait()

	items := make([]map[string]any, 0, len(results))
	viewByIndex := make(map[string]map[string]any, len(entries))
	for i, r := range results {
		if r != nil {
			items = append(items, r)
			if views[i] != nil {
				viewByIndex[entries[i].AuthIndex] = views[i]
			}
		}
	}
	// Summary covers EVERY auth file (including disabled accounts) so the
	// account-count / realm / disabled counters match the account list.
	summaryViews := make([]map[string]any, 0, len(files))
	for _, e := range files {
		if v, ok := viewByIndex[e.AuthIndex]; ok {
			summaryViews = append(summaryViews, v)
			continue
		}
		acc, _ := internal.AccountFromEntry(e)
		prov := core.Provider("")
		if acc != nil {
			prov = acc.Provider
		} else if p := hostauth.ProviderOfEntry(e); p != "" {
			prov = p
		}
		if prov == "" {
			continue
		}
		summaryViews = append(summaryViews, buildAccountView(e, acc, prov, internal.ProviderRegion(prov), false))
	}
	return internal.JSONResp(http.StatusOK, map[string]any{
		"items":       items,
		"ui_summary":  internal.SumUI(summaryViews),
		"server_date": shared.TodayCST(),
	})
}

// todayConsumedFor prefers the official billing ledger (authoritative: survives
// retries, cross-client spend, offline periods and carries the server's own
// rounding) and falls back to this plugin's local balance diff when the ledger
// is unavailable — intl/CodeArts have no ledger, and a transient billing error
// must not blank the card.
func todayConsumedFor(acc *core.Account) float64 {
	if v, ok := internal.TodayConsumedFromAPILedger(acc); ok {
		return v
	}
	return internal.TodayConsumedFromLedger(acc)
}

// todayConsumedForCached is the NON-BLOCKING variant for poll handlers: it
// serves the cached official-ledger total and refreshes stale entries in the
// background, falling back to the local ledger while the cache is cold. A
// synchronous ledger walk (up to 20 pages) inside the 2.5s poll blocked the
// request long enough for the browser to abort it.
func todayConsumedForCached(acc *core.Account) float64 {
	if v, ok := internal.TodayConsumedFromAPILedgerCached(acc); ok {
		return v
	}
	return internal.TodayConsumedFromLedger(acc)
}

// creditSnapshotView is the UI-facing credits object shared by the list and
// detail endpoints. It emits both the aliases the frontend reads
// (remain_percent/updated_at) and the raw names (percent/updated), keeping the
// two endpoints shape-identical so a detail refresh cannot zero out percent.
func creditSnapshotView(cr *core.CreditSnapshot) map[string]any {
	if cr == nil {
		return map[string]any{}
	}
	pkgs := make([]map[string]any, 0, len(cr.Packages))
	for _, p := range cr.Packages {
		pkgs = append(pkgs, internal.PackageView(p))
	}
	unlimited := cr.Remain < 0 || cr.Size < 0
	return map[string]any{
		"remain": cr.Remain, "used": cr.Used, "size": cr.Size, "percent": cr.Percent,
		"remain_percent": cr.Percent, "usedPercent": cr.UsedPercent,
		"unlimited": unlimited,
		"expiring":  cr.Expiring, "unit": cr.Unit,
		"updated": cr.Updated, "updated_at": cr.Updated, "packages": pkgs,
		"groups":      cr.Groups,
		"planName":    cr.PlanName,
		"planPaid":    cr.PlanPaid,
		"serverTotal": cr.ServerTotal,
		"frozen":      cr.Frozen,
	}
}

func packageMaps(pkgs []core.CreditPackage) []map[string]any {
	out := make([]map[string]any, 0, len(pkgs))
	for _, p := range pkgs {
		out = append(out, map[string]any{
			"name": p.Name, "remain": p.Remain, "used": p.Used, "size": p.Size,
			"days": p.Days, "cycle_end": p.CycleEnd, "expired": p.Expired,
			// Preserve the structured origin so the ledger can classify grants
			// (daily_active_reward etc.) instead of emitting only generic rows.
			"grant_source": p.GrantSource, "grantSource": p.GrantSource,
			"cycle_start": p.CycleStart, "cycleStart": p.CycleStart,
			"total_days": p.TotalDays, "totalDays": p.TotalDays,
		})
	}
	return out
}

func HandleAccountProduct(body []byte) internal.ManagementResponse {
	var req struct {
		AuthIndex string `json:"auth_index"`
		Product   string `json:"product"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return internal.JSONResp(http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
	}
	err := hostauth.UpdateAuth(req.AuthIndex, func(doc map[string]json.RawMessage) (bool, error) {
		prodRaw, _ := json.Marshal(strings.TrimSpace(req.Product))
		doc["product"] = prodRaw
		// Mirror into auth.product (the chat headers read it from the auth block).
		if authRaw, ok := doc["auth"]; ok {
			var auth map[string]json.RawMessage
			if json.Unmarshal(authRaw, &auth) == nil {
				auth["product"] = prodRaw
				if ab, jerr := json.Marshal(auth); jerr == nil {
					doc["auth"] = ab
				}
			}
		}
		return true, nil
	})
	if err != nil {
		return internal.JSONResp(http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
	}
	return internal.JSONResp(http.StatusOK, map[string]any{"ok": true, "auth_index": req.AuthIndex, "product": req.Product})
}

// tokenQuotaModelLimits reads the configured per-model limits from the
// credential's token_quota block.
func tokenQuotaModelLimits(fields map[string]any) map[string]int64 {
	out := map[string]int64{}
	tq, _ := fields["token_quota"].(map[string]any)
	if tq == nil {
		return out
	}
	ml, _ := tq["model_limits"].(map[string]any)
	for k, v := range ml {
		out[k] = int64(shared.ToFloat(v))
	}
	return out
}

// modelQuotaDisplay computes the per-model used percentage and status text.
func modelQuotaDisplay(used, limit int64) (float64, string, string) {
	if limit > 0 {
		pct := float64(used) / float64(limit) * 100
		if pct > 100 {
			pct = 100
		}
		if pct < 0 {
			pct = 0
		}
		if used >= limit {
			return pct, "已超限", "exhausted"
		}
		if float64(used) >= float64(limit)*0.8 {
			return pct, "接近限额", "warn"
		}
		return pct, "正常", "ok"
	}
	return 0, "正常", "ok"
}
