package internal

// uiderive.go: all presentation-level derivations the panel used to compute in
// JS are computed here instead, so the front end is a pure field mapping (no
// arithmetic, no threshold/status logic, no scheduling maths). Every account
// payload carries a `ui` object with these precomputed values.

import (
	"math"
	"strings"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// mapSlice coerces a JSON/Go slice of package rows into []map[string]any.
// creditSnapshotView stores packages as []map[string]any (not []any), so a bare
// []any assertion silently yielded nil and zeroed every expiry aggregate.
func mapSlice(v any) []map[string]any {
	switch t := v.(type) {
	case []map[string]any:
		return t
	case []any:
		out := make([]map[string]any, 0, len(t))
		for _, raw := range t {
			if m, ok := raw.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	}
	return nil
}

// schedBands mirrors the priority tier legend the panel renders. The backend
// owns these thresholds so the UI just picks the matching band by `key`.
var schedBands = []map[string]any{
	{"key": "100", "min": 100, "max": 1e9, "color": "#ef9a9a", "label": "已过期"},
	{"key": "80", "min": 80, "max": 99, "color": "#f6bf6b", "label": "≤3天"},
	{"key": "60", "min": 60, "max": 79, "color": "#f9d29a", "label": "≤7天"},
	{"key": "40", "min": 40, "max": 59, "color": "#409eff", "label": "≤15天"},
	{"key": "20", "min": 20, "max": 39, "color": "#8ec5ff", "label": "≤30天"},
	{"key": "0", "min": -1e9, "max": 19, "color": "#a5b4c3", "label": "无临期"},
}

// SchedBands returns the priority band legend (for the frontend to render).
func SchedBands() []map[string]any { return schedBands }

func schedBandFor(pri int64) map[string]any {
	for _, b := range schedBands {
		min := shared.ToFloat(b["min"])
		max := shared.ToFloat(b["max"])
		if float64(pri) >= min && float64(pri) <= max {
			return b
		}
	}
	return schedBands[len(schedBands)-1]
}

// A missing key is allowed for partial projections. An explicitly empty index
// identifies a display-only row, even if the host reports a previous success.
func pendingIndex(view map[string]any) bool {
	idx, present := view["auth_index"]
	return (present && shared.Str(idx) == "") || shared.Str(view["credential_state"]) == "pending_index"
}

// EffectiveStatus resolves the single display status the "可用状态" badge shows:
// disabled | error | pending | active | unknown.
func EffectiveStatus(view map[string]any) string {
	status := shared.Str(view["status"])
	if shared.Truthy(view["disabled"]) || status == "disabled" {
		return "disabled"
	}
	if shared.Truthy(view["unavailable"]) || status == "unavailable" || status == "error" {
		return "error"
	}
	if pendingIndex(view) || status == "pending" || status == "refreshing" {
		return "pending"
	}
	// Recent request failures that are NOT permanent credential loss must stay
	// distinguishable: 429 (quota) is a transient limit, 4xx (failed) may be a
	// request problem, and auth failures are surfaced separately in the health
	// board. Treating every non-success as a hard "error" parked accounts
	// forever after a single 429.
	if lr := shared.Str(view["latest_request_status"]); lr == "error" || lr == "mixed" || lr == "auth" {
		return "error"
	}
	if shared.Str(view["latest_request_status"]) == "success" || status == "active" || status == "available" {
		return "active"
	}
	return "unknown"
}

// StatusText maps the effective status to its display label.
func StatusText(eff string, mixed bool) string {
	switch eff {
	case "disabled":
		return "已禁用"
	case "error":
		if mixed {
			return "部分异常"
		}
		return "异常"
	case "pending":
		return "刷新中"
	case "active":
		return "可用"
	default:
		return "未知"
	}
}

// ProgressClass maps a 0..100 remaining percent to the panel's CSS class.
func ProgressClass(percent float64) string {
	if percent <= 20 {
		return "danger"
	}
	if percent <= 45 {
		return "warn"
	}
	return ""
}

// packageDaysLeft returns the package's displayed days-left: prefer the numeric
// days field, else derive from cycleEnd (CST).
func packageDaysLeft(p map[string]any) (float64, bool) {
	for _, k := range []string{"days_left", "days", "Days"} {
		if p[k] != nil && p[k] != "" {
			return shared.ToFloat(p[k]), true
		}
	}
	// fall back to cycleEnd parsing
	ce := shared.Str(p["cycleEnd"])
	if ce == "" {
		ce = shared.Str(p["cycle_end_time"])
	}
	if ce != "" {
		for _, layout := range []string{"2006-01-02 15:04:05", time.RFC3339, "2006-01-02"} {
			loc := shared.CSTLoc
			if t, err := time.ParseInLocation(layout, ce, loc); err == nil {
				return t.Sub(shared.NowCST()).Hours() / 24, true
			}
		}
	}
	return 0, false
}

// pkgIsExpired tells whether a package is already expired.
func pkgIsExpired(p map[string]any) bool {
	if shared.Truthy(p["expired"]) {
		return true
	}
	if d, ok := packageDaysLeft(p); ok && d < 0 {
		return true
	}
	return false
}

// ExpiryBadge returns {cls,text} for a package's expiry tag.
func ExpiryBadge(p map[string]any) map[string]any {
	if p == nil {
		return map[string]any{"cls": "muted", "text": "—"}
	}
	if pkgIsExpired(p) {
		return map[string]any{"cls": "badge-error", "text": "已过期"}
	}
	if ce := shared.Str(p["cycleEnd"]); ce != "" {
		if t, ok := parseLooseTime(ce); ok {
			ms := t.Sub(shared.NowCST()).Milliseconds()
			if ms <= 24*3600*1000 {
				return map[string]any{"cls": "badge-error", "text": "24小时内到期"}
			}
			if ms <= 3*24*3600*1000 {
				return map[string]any{"cls": "tag-expiring", "text": "3天内到期"}
			}
			return map[string]any{"cls": "muted", "text": ""}
		}
	}
	if d, ok := packageDaysLeft(p); ok {
		if d <= 1 {
			return map[string]any{"cls": "badge-error", "text": "24小时内到期"}
		}
		if d <= 3 {
			return map[string]any{"cls": "tag-expiring", "text": "3天内到期"}
		}
	}
	return map[string]any{"cls": "muted", "text": ""}
}

func parseLooseTime(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{"2006-01-02 15:04:05", time.RFC3339, "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, s, shared.CSTLoc); err == nil {
			return t, true
		}
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// ExpirySummary computes the account's near-expiry package stats and the
// "expiring credits" aggregate (≤3/≤7/≤15 day buckets) server-side.
// Returns: total(≤15d), tightest bucket (3/7/15 or 0), amount at tightest,
// nearest valid expiry days (or -1 when unknown), hasExpiredWithRemain.
func ExpirySummary(credits map[string]any) map[string]any {
	pkgs := mapSlice(credits["packages"])
	var sums = map[int]float64{3: 0, 7: 0, 15: 0}
	hasExpired := false
	nearest := -1.0
	nearestKnown := false
	for _, p := range pkgs {
		if p == nil {
			continue
		}
		remain := shared.ToFloat(p["remain"])
		if remain <= 0 {
			continue
		}
		expired := pkgIsExpired(p)
		if expired {
			hasExpired = true
			continue
		}
		days, ok := packageDaysLeft(p)
		if !ok {
			continue
		}
		if days < 0 {
			days = 0
		}
		for b := range sums {
			if days <= float64(b) {
				sums[b] += remain
			}
		}
		if !nearestKnown || days < nearest {
			nearest = days
			nearestKnown = true
		}
	}
	tightest := 0
	amount := 0.0
	for _, b := range []int{3, 7, 15} {
		if sums[b] > 0 {
			tightest = b
			amount = sums[b]
			break
		}
	}
	out := map[string]any{
		"total":                   shared.Round2(sums[15]),
		"tightest_days":           tightest,
		"tightest_amount":         shared.Round2(amount),
		"has_expired_with_remain": hasExpired,
		"nearest_days":            nearest,
		"nearest_known":           nearestKnown,
		"bucket_3":                shared.Round2(sums[3]),
		"bucket_7":                shared.Round2(sums[7]),
		"bucket_15":               shared.Round2(sums[15]),
	}
	return out
}

// creditsKnown reports whether the credits block carries an actual snapshot
// (vs. a missing/unknown balance that defaults to 0).
func creditsKnown(credits map[string]any) bool {
	if credits == nil {
		return false
	}
	_, hasRemain := credits["remain"]
	_, hasSize := credits["size"]
	return hasRemain && hasSize
}

// The quota view already selects the current period. Only exhaustion of the
// shared account cap blocks every model. Per-model caps still allow routing.
func tokenQuotaExhausted(view map[string]any) bool {
	q, _ := view["token_quota"].(map[string]any)
	limit := shared.ToFloat(q["limit_tokens"])
	return shared.Truthy(q["enabled"]) && limit > 0 && shared.ToFloat(q["used_tokens"]) >= limit
}

// schedulingGate accepts nested account credits or the flattened credits poll.
// Like PrecheckCreditsFloor, equality trips the guard, but an unknown balance
// or an unlimited plan isn't zero. Never discard an explicit guard result.
func schedulingGate(view, credits map[string]any, eff string) (floorActive, triggered, eligible bool) {
	floor := shared.ToFloat(view["credits_floor"])
	floorActive = floor > 0
	triggered = shared.Truthy(view["floor_triggered"]) || shared.Truthy(view["trigger"])
	if floorActive && credits["remain"] != nil && credits["size"] != nil && !shared.Truthy(credits["unlimited"]) {
		remain := shared.ToFloat(credits["remain"])
		triggered = triggered || (remain >= 0 && shared.ToFloat(credits["size"]) >= 0 && remain <= floor)
	}
	return floorActive, triggered, eff == "active" && !triggered && !tokenQuotaExhausted(view)
}

// AccountUI builds the precomputed presentation fields for one account view.
// The frontend reads these directly and performs no arithmetic.
func AccountUI(view map[string]any) map[string]any {
	eff := EffectiveStatus(view)
	mixed := shared.Str(view["latest_request_status"]) == "mixed"
	statusText := StatusText(eff, mixed)

	credits, _ := view["credits"].(map[string]any)
	floorActive, triggered, eligible := schedulingGate(view, credits, eff)
	remain := shared.ToFloat(credits["remain"])
	used := shared.ToFloat(credits["used"])
	size := shared.ToFloat(credits["size"])
	percent := shared.ToFloat(credits["remain_percent"])
	if _, ok := credits["remain_percent"]; !ok {
		percent = shared.ToFloat(credits["percent"])
	}
	usedPercent := shared.ToFloat(credits["usedPercent"])
	unlimited := shared.Truthy(credits["unlimited"]) || remain < 0 || size < 0

	// quota risk / low flags (drive the quota filter and badge). Unlimited
	// (sentinel -1) accounts and accounts with no credits snapshot (unknown)
	// are never low/at risk — an unloaded row must not render as exhausted.
	knownCredits := creditsKnown(credits)
	quotaRisk := knownCredits && !unlimited && (remain <= 0 || percent <= 0)
	quotaLow := knownCredits && !unlimited && !quotaRisk && percent <= 20

	// expiry summary
	exp := ExpirySummary(credits)

	// scheduling values: prefer persisted priority/weight, else compute from
	// the same scheduling helpers the backend writes with.
	priority := int64(0)
	if v, ok := view["priority"]; ok && v != nil {
		priority = int64(shared.ToFloat(v))
	} else if p, ok := view["priority"]; ok {
		_ = p
	} else {
		priority = computeSchedPriorityFromCredits(credits)
	}
	weight := int64(0)
	if v, ok := view["weight"]; ok && v != nil {
		weight = int64(shared.ToFloat(v))
	} else {
		weight = computeSchedWeightFromCredits(credits)
	}
	band := schedBandFor(priority)
	expTight := exp["tightest_days"].(int)
	expAmount := shared.ToFloat(exp["tightest_amount"])

	// request counter
	req := int64(shared.ToFloat(view["success"]) + shared.ToFloat(view["failed"]))

	return map[string]any{
		"effective_status":    eff,
		"status_text":         statusText,
		"status_class":        statusBadgeClass(eff),
		"status_pill":         statusPillClass(eff),
		"quota_risk":          quotaRisk,
		"quota_low":           quotaLow,
		"unlimited":           unlimited,
		"remain_percent":      percent,
		"used_percent":        usedPercent,
		"progress_class":      ProgressClass(percent),
		"progress_width":      clampPct(percent),
		"used_progress_class": ProgressClass(usedPercent),
		"used_progress_width": clampPct(usedPercent),
		"priority":            priority,
		"weight":              weight,
		"weight_bar_width":    clampWeightBar(weight),
		"priority_band":       band,
		"requests":            req,
		"expiry_summary":      exp,
		"near_expiry_days":    exp["nearest_days"],
		"near_expiry_known":   exp["nearest_known"],
		"has_expired_package": exp["has_expired_with_remain"],
		"expiring_credits":    exp["total"],
		"expiring_tightest":   expTight,
		"expiring_amount":     expAmount,
		"quota_badge_text":    quotaBadgeText(quotaRisk, quotaLow),
		"priority_basis_text": priorityBasisText(priority, band, weight),
		"credits_remain":      remain,
		"credits_used":        used,
		"credits_size":        size,
		"floor_active":        floorActive,
		"floor_triggered":     triggered,
		"scheduling_eligible": eligible,
		"expiry_label":        schedExpiryLabel(exp),
		"days_label":          schedDaysText(exp["nearest_days"], exp["nearest_known"]),
		"health_result":       healthResult(eff, shared.Str(view["latest_request_status"]), quotaRisk, quotaLow),
		"recent_error":        recentRequestError(view),

		"token_quota_exhausted": tokenQuotaExhausted(view),
	}
}

// recentRequestError classifies the latest request outcome without conflating
// it with scheduling eligibility or credential validity. Returns a stable code
// and label; nil when the latest request was healthy or unknown.
func recentRequestError(view map[string]any) map[string]any {
	lr := shared.Str(view["latest_request_status"])
	if lr == "" || lr == "ok" || lr == "success" {
		return nil
	}
	msg := shared.FirstNonEmpty(shared.Str(view["last_message"]), shared.Str(view["status_message"]))
	out := map[string]any{"status": lr, "message": msg}
	switch lr {
	case "auth":
		out["kind"] = "auth"
		out["label"] = "最近鉴权失败"
		out["transient"] = false
	case "quota":
		out["kind"] = "quota"
		out["label"] = "最近额度受限（429）"
		out["transient"] = true
	case "failed":
		out["kind"] = "failed"
		out["label"] = "最近请求失败"
		out["transient"] = true
	case "error":
		out["kind"] = "error"
		out["label"] = "最近上游错误"
		out["transient"] = true
	case "mixed":
		out["kind"] = "mixed"
		out["label"] = "最近请求部分失败"
		out["transient"] = true
	default:
		out["kind"] = "other"
		out["label"] = "最近请求异常"
		out["transient"] = true
	}
	return out
}

// healthResult is the 健康巡检 result column {cls,text}.
func healthResult(eff, latest string, risk, low bool) map[string]any {
	bad := eff == "disabled" || eff == "error" || latest == "failed"
	if bad {
		return map[string]any{"cls": "warn", "text": "需要处理"}
	}
	if risk || low || latest == "quota" {
		return map[string]any{"cls": "warn", "text": "额度风险"}
	}
	return map[string]any{"cls": "ok", "text": "正常"}
}

func statusBadgeClass(eff string) string {
	switch eff {
	case "disabled":
		return "badge-disabled"
	case "error":
		return "badge-error"
	case "active":
		return "badge-active"
	default:
		return "badge-plan"
	}
}

func statusPillClass(eff string) string {
	if eff == "disabled" || eff == "error" {
		return "danger"
	}
	return "ok"
}

func quotaBadgeText(risk, low bool) string {
	switch {
	case risk:
		return "额度耗尽"
	case low:
		return "低额度"
	default:
		return ""
	}
}

func priorityBasisText(priority int64, band map[string]any, weight int64) string {
	if priority > 0 {
		label := shared.Str(band["label"])
		if weight > 0 {
			return "优先级 " + itoa64(priority) + "（" + label + "） · 权重 " + itoa64(weight)
		}
		return "优先级 " + itoa64(priority) + "（" + label + "）"
	}
	return "无临期 · 默认权重"
}

func itoa64(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func clampPct(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

func clampWeightBar(w int64) int64 {
	if w <= 0 {
		return 0
	}
	if w > 64 {
		return 100
	}
	return (w * 100) / 64
}

// computeSchedPriorityFromCredits mirrors ComputeAutoPriority tier logic against
// a credits view map (used only when the credential has no persisted value).
func computeSchedPriorityFromCredits(credits map[string]any) int64 {
	pkgs := mapSlice(credits["packages"])
	best := -1
	expiredWithRemain := false
	for _, p := range pkgs {
		if p == nil {
			continue
		}
		if shared.ToFloat(p["remain"]) <= 0 {
			continue
		}
		if pkgIsExpired(p) {
			expiredWithRemain = true
			continue
		}
		d, ok := packageDaysLeft(p)
		if !ok {
			continue
		}
		if int(math.Floor(d)) < best || best < 0 {
			best = int(math.Floor(d))
		}
	}
	if best < 0 {
		if expiredWithRemain {
			return 100
		}
		return 0
	}
	if best <= 0 {
		return 100
	}
	if best >= 30 {
		return 0
	}
	tier := 10 - (best / 3)
	if tier < 1 {
		tier = 1
	}
	if tier > 10 {
		tier = 10
	}
	return int64(tier) * 10
}

func computeSchedWeightFromCredits(credits map[string]any) int64 {
	exp := ExpirySummary(credits)
	total := shared.ToFloat(exp["total"])
	// Match the original panel fallback: Math.round(total / 300), clamp 1..64.
	w := int64(math.Round(total / 300))
	if w < 1 {
		w = 1
	}
	if w > 64 {
		w = 64
	}
	return w
}

// SumUI computes the top-level dashboard summary the frontend previously
// derived by reducing over the account array.
func SumUI(views []map[string]any) map[string]any {
	var cnCount, intlCount, caCount, healthy, attention, lowQuota, disabled, unknown int
	var cnRemain, intlRemain, caRemain float64
	consumption := map[string]*consumptionTotal{"cn": {}, "intl": {}, "codearts": {}}
	var cnExpiring, intlExpiring, caExpiring float64
	var checked, lit, autoOn, todo, taskTotal, taskDone int
	for _, v := range views {
		ui, _ := v["ui"].(map[string]any)
		region := shared.Str(v["region"])
		eff := shared.Str(ui["effective_status"])
		isDisabled := shared.Truthy(v["disabled"])
		credits, _ := v["credits"].(map[string]any)
		if credits == nil {
			unknown++
		}
		switch region {
		case "cn":
			cnCount++
		case "intl":
			intlCount++
		case "codearts":
			caCount++
		}
		latest := shared.Str(v["latest_request_status"])
		risk := shared.Truthy(ui["quota_risk"]) || shared.Truthy(ui["quota_low"]) || latest == "quota"
		if !isDisabled && eff == "active" && !risk && latest != "failed" {
			healthy++
		}
		if !isDisabled && (eff == "error" || latest == "failed") {
			attention++
		}
		if !isDisabled && risk {
			lowQuota++
		}
		if isDisabled {
			disabled++
		}
		if !isDisabled {
			remain := shared.ToFloat(ui["credits_remain"])
			if remain < 0 {
				// Unlimited-sentinel accounts (-1/-1) must not reduce the pool sum.
				remain = 0
			}
			if total := consumption[region]; total != nil {
				total.add(v)
			}
			todayExp := todayExpiringCredits(credits)
			switch region {
			case "cn":
				cnRemain += remain
				cnExpiring += todayExp
			case "intl":
				intlRemain += remain
				intlExpiring += todayExp
			case "codearts":
				caRemain += remain
				caExpiring += todayExp
			}
			if region == "cn" || region == "intl" || region == "codearts" {
				ck, _ := v["checkin"].(map[string]any)
				if ck["supported"] != false {
					taskTotal++
					if shared.Truthy(ck["today_checked_in"]) {
						checked++
					}
				}
				if daily, ok := v["daily"].(map[string]any); ok && daily["supported"] != false {
					taskTotal++
					if shared.Truthy(daily["lit"]) {
						lit++
					}
				}
			}
			if shared.Truthy(v["auto_claim_enabled"]) {
				autoOn++
			}
		}
	}
	taskDone = checked + lit
	// Auto-claim enabled count and pending growth-task total are provided by
	// the activity feature via hooks (they own the state/cache). Only count
	// non-disabled accounts that exist in the current view, matching the
	// original "active accounts with autoClaim.enabled" semantics.
	if AutoClaimEnabledCountFunc != nil {
		activeIdx := make([]string, 0, len(views))
		for _, v := range views {
			if shared.Truthy(v["disabled"]) {
				continue
			}
			if idx := shared.Str(v["auth_index"]); idx != "" {
				activeIdx = append(activeIdx, idx)
			}
		}
		autoOn = AutoClaimEnabledCountFunc(activeIdx)
	}
	if GrowthTodoCountFunc != nil {
		todo = GrowthTodoCountFunc()
	} else {
		todo = 0
	}
	bandCounts := map[string]int{}
	schedActive := 0
	var schedRequests int64
	for _, v := range views {
		ui, _ := v["ui"].(map[string]any)
		if shared.Truthy(v["disabled"]) || shared.Str(v["status"]) == "disabled" || pendingIndex(v) {
			continue
		}
		// Requests and bands describe the whole table, including parked rows.
		// Only the participating count requires both status and floor clearance.
		eff := EffectiveStatus(v)
		if eff == "unknown" {
			eff = shared.Str(ui["effective_status"])
		}
		eligible, ok := ui["scheduling_eligible"].(bool)
		if !ok { // older summary inputs without an explicit routing decision
			credits, _ := v["credits"].(map[string]any)
			_, _, eligible = schedulingGate(v, credits, eff)
		}
		if eligible && eff == "active" && !shared.Truthy(ui["floor_triggered"]) && !tokenQuotaExhausted(v) {
			schedActive++
		}
		schedRequests += int64(shared.ToFloat(ui["requests"]))
		if b, ok := ui["priority_band"].(map[string]any); ok {
			bandCounts[shared.Str(b["key"])]++
		}
	}
	sum := map[string]any{
		"sched_active":      schedActive,
		"sched_requests":    schedRequests,
		"sched_band_counts": bandCounts,
		"account_count":     len(views),
		"cn_count":          cnCount,
		"intl_count":        intlCount,
		"ca_count":          caCount,
		"healthy":           healthy,
		"attention":         attention,
		"low_quota":         lowQuota,
		"disabled":          disabled,
		"unknown":           unknown,
		"cn_remain":         shared.Round2(cnRemain),
		"intl_remain":       shared.Round2(intlRemain),
		"codearts_remain":   shared.Round2(caRemain),
		"cn_expiring":       shared.Round2(cnExpiring),
		"intl_expiring":     shared.Round2(intlExpiring),
		"codearts_expiring": shared.Round2(caExpiring),
		"checked":           checked,
		"lit":               lit,
		"task_done":         taskDone,
		"task_total":        taskTotal,
		"auto_on":           autoOn,
		"todo":              todo,
	}
	for region, total := range consumption {
		status := "complete"
		var amount any = shared.Round2(total.value)
		if total.incomplete {
			amount, status = nil, "unknown"
			if total.hasData {
				status = "partial"
			}
		} else if region == "codearts" {
			status = "local"
		}
		sum[region+"_consume"], sum[region+"_consume_status"] = amount, status
	}
	return sum
}

// An incomplete account makes its regional total incomplete, not zero.
type consumptionTotal struct {
	value               float64
	hasData, incomplete bool
}

func (t *consumptionTotal) add(v map[string]any) {
	status := shared.Str(v["today_consumed_status"])
	if v["today_consumed"] == nil || status == "partial" || status == "unknown" {
		t.incomplete = true
		t.hasData = t.hasData || status == "partial"
		return
	}
	t.hasData = true
	t.value += shared.ToFloat(v["today_consumed"])
}

// PackageView augments a package map with the backend-computed display fields
// (expiry badge, expiry class, cycle text) so the frontend never parses dates.
func PackageView(p core.CreditPackage) map[string]any {
	m := map[string]any{
		"name":         p.Name,
		"remain":       p.Remain,
		"used":         p.Used,
		"size":         p.Size,
		"days":         p.Days,
		"cycle_end":    p.CycleEnd,
		"cycleEnd":     p.CycleEnd,
		"expired":      p.Expired,
		"cycle_start":  p.CycleStart,
		"cycleStart":   p.CycleStart,
		"total_days":   p.TotalDays,
		"totalDays":    p.TotalDays,
		"grant_source": p.GrantSource,
		"grantSource":  p.GrantSource,
	}
	badge := ExpiryBadge(m)
	m["expiry_badge"] = badge
	m["expiry_cls"] = badge["cls"]
	m["expiry_text"] = badge["text"]
	// Row-level expiry display for the package table: status class + label.
	days := p.Days
	expired := p.Expired
	statusCls := "ok"
	if expired || days <= 3 {
		statusCls = "danger"
	} else if days <= 7 {
		statusCls = "warn"
	}
	expiryLabel := ""
	switch {
	case expired:
		expiryLabel = "已过期"
	case days <= 0:
		expiryLabel = "今日到期"
	default:
		expiryLabel = itoa64(int64(days)) + " 天后到期"
	}
	m["status_cls"] = statusCls
	m["expiry_label"] = expiryLabel
	return m
}

// AccountCreditsUI derives the minimal presentation fields carried by the
// /plugins/accounts/credits poll item (which only has remain/used/size/percent
// + packages, not the full account view).
func AccountCreditsUI(it map[string]any) map[string]any {
	remain := shared.ToFloat(it["remain"])
	used := shared.ToFloat(it["used"])
	size := shared.ToFloat(it["size"])
	percent := shared.ToFloat(it["remain_percent"])
	usedPercent := shared.ToFloat(it["usedPercent"])
	credits := map[string]any{
		"remain": remain, "used": used, "size": size,
		"remain_percent": percent, "usedPercent": usedPercent,
		"packages": it["packages"],
	}
	exp := ExpirySummary(credits)
	unlimited := remain < 0 || size < 0
	known := it["remain"] != nil && it["size"] != nil
	quotaRisk := known && !unlimited && (remain <= 0 || percent <= 0)
	quotaLow := known && !unlimited && !quotaRisk && percent <= 20
	eff := EffectiveStatus(it)
	floorActive, triggered, eligible := schedulingGate(it, it, eff)
	return map[string]any{
		"health_result":         healthResult(eff, shared.Str(it["latest_request_status"]), quotaRisk, quotaLow),
		"token_quota_exhausted": tokenQuotaExhausted(it),

		"floor_active":        floorActive,
		"floor_triggered":     triggered,
		"scheduling_eligible": eligible,
		"quota_risk":          quotaRisk,
		"quota_low":           quotaLow,
		"unlimited":           unlimited,
		"quota_badge_text":    quotaBadgeText(quotaRisk, quotaLow),
		"remain_percent":      percent,
		"used_percent":        usedPercent,
		"progress_class":      ProgressClass(percent),
		"progress_width":      clampPct(percent),
		"used_progress_class": ProgressClass(usedPercent),
		"used_progress_width": clampPct(usedPercent),
		"expiry_summary":      exp,
		"expiring_credits":    exp["total"],
		"expiring_tightest":   exp["tightest_days"],
		"expiring_amount":     exp["tightest_amount"],
		"near_expiry_days":    exp["nearest_days"],
		"near_expiry_known":   exp["nearest_known"],
	}
}

// todayExpiringCredits sums the remaining credits of packages that expire TODAY
// (days == 0) and are not yet expired — the "今日到期积分" card metric.
func todayExpiringCredits(credits map[string]any) float64 {
	if credits == nil {
		return 0
	}
	pkgs := mapSlice(credits["packages"])
	total := 0.0
	for _, p := range pkgs {
		if p == nil {
			continue
		}
		remain := shared.ToFloat(p["remain"])
		if remain <= 0 {
			continue
		}
		if pkgIsExpired(p) {
			continue
		}
		if d, ok := packageDaysLeft(p); ok && int(d) == 0 {
			total += remain
		}
	}
	return shared.Round2(total)
}

// StatusUI derives the status fields for the fast status poll item (which has
// no credits block), so the panel can render status badges before the full
// account list arrives.
func StatusUI(it map[string]any) map[string]any {
	// The status endpoint names the latest outcome `last_status`; normalize it
	// to latest_request_status so EffectiveStatus resolves it consistently.
	norm := it
	if _, ok := norm["latest_request_status"]; !ok {
		if ls := shared.Str(it["last_status"]); ls != "" {
			norm = make(map[string]any, len(it)+1)
			for k, v := range it {
				norm[k] = v
			}
			norm["latest_request_status"] = ls
		}
	}
	eff := EffectiveStatus(norm)
	mixed := shared.Str(norm["latest_request_status"]) == "mixed"
	// A status-only response has no authority to clear a previously tripped
	// floor. Omit floor fields; the client combines this gate with its snapshot.
	credits, _ := norm["credits"].(map[string]any)
	if credits == nil {
		credits = norm
	}
	_, _, eligible := schedulingGate(norm, credits, eff)
	return map[string]any{
		"effective_status":    eff,
		"status_text":         StatusText(eff, mixed),
		"status_class":        statusBadgeClass(eff),
		"status_pill":         statusPillClass(eff),
		"health_result":       healthResult(eff, shared.Str(norm["latest_request_status"]), false, false),
		"recent_error":        recentRequestError(norm),
		"scheduling_eligible": eligible,
	}
}

// schedExpiryLabel is the 调度中心 "临期" label.
func schedExpiryLabel(exp map[string]any) string {
	if shared.Truthy(exp["has_expired_with_remain"]) {
		return "已过期"
	}
	if !shared.Truthy(exp["nearest_known"]) {
		return "无临期"
	}
	days := shared.ToFloat(exp["nearest_days"])
	switch {
	case days <= 0:
		return "今天到期"
	case days < 1:
		return formatFloat1(days) + "天后到期"
	default:
		return itoa64(int64(math.Round(days))) + "天后到期"
	}
}

func formatFloat1(v float64) string {
	scaled := int64(v*10 + 0.5)
	return itoa64(scaled/10) + "." + string([]byte{byte('0' + scaled%10)})
}

// schedDaysText returns {text, cls} for the 临期 column.
func schedDaysText(daysAny any, known any) map[string]any {
	if !shared.Truthy(known) {
		return map[string]any{"text": "—", "cls": "muted"}
	}
	days := shared.ToFloat(daysAny)
	switch {
	case days <= 3:
		return map[string]any{"text": formatFloat1(days) + " 天", "cls": "badge-error"}
	case days <= 7:
		return map[string]any{"text": formatFloat1(days) + " 天", "cls": "badge-trial"}
	default:
		return map[string]any{"text": itoa64(int64(math.Round(days))) + " 天", "cls": "muted"}
	}
}

// Hooks populated by feature/activity (avoids an internal -> feature import).
var (
	AutoClaimEnabledCountFunc func(activeAuthIndexes []string) int
	GrowthTodoCountFunc       func() int
)
