package wb_cn

// credits.go: WorkBuddy CN credit snapshot from the SAME three sources the
// official 5.12.3 desktop client uses (main/account.js CloudAccountRepo):
//
//	enterprise account  → POST /v2/billing/meter/get-enterprise-user-usage
//	                      headers: X-Enterprise-Id
//	                      body:    {}
//	                      data:    {limit_num, used_num}   (limit_num == -1 → unlimited)
//
//	personal account    → POST /v2/billing/meter/get-user-resource-summary     {}
//	                      POST /v2/billing/meter/get-user-resource-paid-packages
//	                      POST /v2/billing/meter/get-user-resource-free-packages
//	                      body:    {PageNumber, PageSize, PackageCodes, Status,
//	                                IsDisplayTotalInfo, [NeedRenewInfo]}
//
// The old single-endpoint /billing/meter/get-user-resource that this plugin used
// before does not exist in the official client any more; it is kept only as a
// last-resort fallback so a server that still serves it keeps working.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// creditCapacitySlice marks a "slice" resource (CapacityType==4). These are NOT
// dropped: the official client's resolveResourceCapacity reads
// SlicePeriodUsageDetails[0] for them and otherwise uses the normal Cycle*/
// Capacity* series. They are real spendable credits.
const creditCapacitySlice = 4

const (
	creditsSummaryPath      = "/billing/meter/get-user-resource-summary"
	creditsPaidPath         = "/billing/meter/get-user-resource-paid-packages"
	creditsFreePath         = "/billing/meter/get-user-resource-free-packages"
	creditsEnterprisePath   = "/billing/meter/get-enterprise-user-usage"
	creditsLegacyPath       = "/billing/meter/get-user-resource"
	creditsPageSize         = 200     // official cap (account.js: Se = 200)
	creditsResourceStatuses = "[0,3]" // valid + used-up
)

// FetchCredits implements core.MultiCreditsFetcher. Enterprise accounts use the
// dedicated usage endpoint; personal accounts merge summary + paid + free.
// Sources are best-effort: a failure in one is reported in Package.Name of a
// synthetic entry only when EVERY source failed, otherwise the partial data is
// returned (the official client does the same via failedSources).
func (Core) FetchCredits(acc *core.Account, do core.ModelDo) (*core.CreditSnapshot, error) {
	t, err := tokensOf(acc)
	if err != nil {
		return nil, err
	}

	if strings.TrimSpace(t.EnterpriseID) != "" {
		if snap := fetchEnterpriseCredits(acc, t, do); snap != nil {
			return snap, nil
		}
		// Enterprise endpoint failed: fall through to the personal sources so the
		// panel still shows something rather than nothing.
	}

	snap := &core.CreditSnapshot{Unit: "credit", Updated: shared.NowCSTString()}
	var (
		summaryOK, paidOK, freeOK bool
		lastErr                   error
	)
	// Package codes to query the detail endpoints with. Defaults to the client's
	// fixed list, then narrows to what THIS account actually holds once the
	// summary comes back.
	packageCodes := creditPackageCodes

	if body, e := do(creditsSpec(acc, t, creditsSummaryPath, nil, nil)); e == nil {
		if n, err := parseResourceSummary(body); err == nil {
			// An empty summary (code=0 but no packages / no total) is a malformed
			// or failed upstream response, NOT a real zero balance. Treat it as a
			// failed source so the detail endpoints / legacy path can still supply
			// the balance, and so infoengine falls back to the last-good snapshot
			// instead of overwriting it with 0.
			if len(n.Packages) == 0 && n.TotalCredits <= 0 && len(n.Groups) == 0 {
				lastErr = fmt.Errorf("summary empty (no packages/total)")
			} else {
				summaryOK = true
				applySummary(snap, n)
				// The detail endpoints only return packages whose PackageCode we ask
				// for. The fixed twelve-code list misses account-specific codes
				// (TCACA_code_007_* / _030_* on a live account), which made the
				// package list look empty while the summary total was correct.
				// Feed it the codes this account actually holds.
				if codes := n.packageCodes(); len(codes) > 0 {
					packageCodes = codes
				}
			}
		} else {
			lastErr = err
		}
	} else {
		lastErr = e
	}

	for _, src := range []struct {
		path   string
		extra  map[string]any
		okFlag *bool
	}{
		{creditsPaidPath, map[string]any{"NeedRenewInfo": true}, &paidOK},
		{creditsFreePath, nil, &freeOK},
	} {
		body, e := do(creditsSpecWithCodes(acc, t, src.path, src.extra, packageCodes))
		if e != nil {
			lastErr = e
			continue
		}
		pkgs, err := parseResourcePackages(body)
		if err != nil {
			lastErr = err
			continue
		}
		*src.okFlag = true
		snap.Packages = append(snap.Packages, pkgs...)
	}

	// Legacy single endpoint: only consulted when nothing above produced data,
	// so a server that still exposes it (but not the split endpoints) works.
	if !summaryOK && !paidOK && !freeOK {
		if body, e := do(creditsSpec(acc, t, creditsLegacyPath, []int{0, 3}, map[string]any{
			"ProductCode": "p_tcaca",
		})); e == nil {
			if legacy, err := parseBillingCredits(body); err == nil && legacy != nil {
				return legacy, nil
			} else if err != nil {
				lastErr = err
			}
		} else {
			lastErr = e
		}
		if lastErr != nil {
			return nil, fmt.Errorf("credits unavailable: %w", lastErr)
		}
	}

	// Empty response from the parsing layer: summary with no packages/total OR
	// paid/free both returning zero rows. A real account always carries at least
	// one package with a capacity value; an all-zero snapshot is treated as
	// unusable so the caller (infoengine) falls back to the persisted last-good
	// balance instead of persisting 0 as the balance. A summary that only names
	// PackageCode entries without any capacity is a fixture/partial shape and is
	// still considered "present" (summaryOK), so only zero out when nothing at
	// all was reported.
	anyPackageCapacity := false
	for _, p := range snap.Packages {
		if p.Size > 0 || p.Remain > 0 || p.Used > 0 {
			anyPackageCapacity = true
			break
		}
	}
	if snap.Size == 0 && snap.Remain == 0 && snap.Used == 0 && !anyPackageCapacity && !summaryOK {
		if lastErr != nil {
			return nil, fmt.Errorf("credits unavailable: %w", lastErr)
		}
		return nil, fmt.Errorf("credits unavailable: empty snapshot")
	}

	snap.Finalize()
	return snap, nil
}

// creditPackageCodes are the twelve package codes the official desktop client
// always requests from the paid/free package endpoints (account.js: `ve`). The
// server rejects an empty/missing PackageCodes with code 10001
// ("PackageCodes required"), so these must be sent on every package query.
var creditPackageCodes = []string{
	"TCACA_code_002_AkiJS3ZHF5",
	"TCACA_code_005_maRGyrHhw1",
	"TCACA_code_003_FAnt7lcmRT",
	"TCACA_code_023_4xbGhMrE6q",
	"TCACA_code_026_BaESVICNoi",
	"TCACA_code_027_0FCGVA6vSa",
	"TCACA_code_043_6oIkxT7Z0S",
	"TCACA_code_008_cfWoLwvjU4",
	"TCACA_code_006_DbXS0lrypC",
	"TCACA_code_035_ArVxJcGDsm",
	"TCACA_code_039_KRcQj7wUat",
	"TCACA_code_040_mi9rCYg46x",
}

// wbDesktopFreePackageCodes is the ordered eleven-code list in wb L548. Keep
// this separate from the legacy/paid list: a summary's account-specific codes
// must not narrow the desktop free request.
var wbDesktopFreePackageCodes = []string{
	"TCACA_code_001_PqouKr6QWV",
	"TCACA_code_008_cfWoLwvjU4",
	"TCACA_code_035_ArVxJcGDsm",
	"TCACA_code_006_DbXS0lrypC",
	"TCACA_code_039_KRcQj7wUat",
	"TCACA_code_040_mi9rCYg46x",
	"TCACA_code_007_nzdH5h4Nl0",
	"TCACA_code_028_NtpWi0jzXs",
	"TCACA_code_037_WxOD3MpI2o",
	"TCACA_code_029_6wCGEWquYy",
	"TCACA_code_030_BjSt89qTvr",
}

func wbDesktopPersonalCredits(t credTokens) bool {
	return normalizeProduct(t.Product) == prodWorkBuddy && strings.TrimSpace(t.EnterpriseID) == ""
}

func wbDesktopFreeCreditsSpec(acc *core.Account, t credTokens, now time.Time) *engine.RequestSpec {
	date := now.In(shared.CSTLoc).Format("2006-01-02")
	payload := map[string]any{
		"PageNumber": 1, "PageSize": creditsPageSize,
		"PackageCodes": wbDesktopFreePackageCodes, "Status": []int{0, 3},
		"SlicePeriodStartTime": date + " 00:00:00",
		"SlicePeriodEndTime":   date + " 23:59:59",
	}
	body, _ := json.Marshal(payload)
	return &engine.RequestSpec{
		Method: "POST", URL: wbDesktopAPIBase(t) + creditsFreePath,
		Headers: wbDesktopBillingHeaders(acc, t), Body: body,
		ProxyURL: acc.ProxyURL, BucketKey: growthBucketKey(acc),
	}
}

// creditsSpecWithCodes is creditsSpec for the package endpoints, taking the
// caller's PackageCodes except for the fixed personal free endpoints.
func creditsSpecWithCodes(acc *core.Account, t credTokens, path string, extra map[string]any, codes []string) *engine.RequestSpec {
	if wbDesktopPersonalCredits(t) && path == creditsFreePath {
		return wbDesktopFreeCreditsSpec(acc, t, shared.NowCST())
	}
	if len(codes) == 0 {
		codes = creditPackageCodes
	}
	payload := map[string]any{
		"PageNumber":         1,
		"PageSize":           creditsPageSize,
		"IsDisplayTotalInfo": true,
		"PackageCodes":       codes,
	}
	for k, v := range extra {
		payload[k] = v
	}
	body, _ := json.Marshal(payload)
	return &engine.RequestSpec{
		Method: "POST", URL: billingBase + path, Headers: billingHeaders(acc, t),
		Body: body, ProxyURL: acc.ProxyURL, BucketKey: "workbuddy-cn|" + acc.UID,
	}
}

// creditsSpec builds one billing request. statuses overrides the default
// [0,3]; extra fields are merged into the paging envelope.
func creditsSpec(acc *core.Account, t credTokens, path string, statuses []int, extra map[string]any) *engine.RequestSpec {
	if wbDesktopPersonalCredits(t) && path == creditsFreePath {
		return wbDesktopFreeCreditsSpec(acc, t, shared.NowCST())
	}
	payload := map[string]any{
		"PageNumber":         1,
		"PageSize":           creditsPageSize,
		"IsDisplayTotalInfo": true,
	}
	if statuses == nil {
		// Summary/enterprise take an empty body, exactly like the client.
		if path == creditsSummaryPath || path == creditsEnterprisePath {
			payload = map[string]any{}
		}
	} else {
		payload["Status"] = statuses
	}
	// Package endpoints require an explicit PackageCodes array (code 10001
	// otherwise); the client always sends its fixed twelve-code list.
	if path == creditsPaidPath || path == creditsFreePath {
		payload["PackageCodes"] = creditPackageCodes
	}
	for k, v := range extra {
		payload[k] = v
	}
	body, _ := json.Marshal(payload)
	base := billingBase
	var h http.Header
	h = billingHeaders(acc, t)
	if wbDesktopPersonalCredits(t) && path == creditsSummaryPath {
		base, h = wbDesktopAPIBase(t), wbDesktopBillingHeaders(acc, t)
	}
	return &engine.RequestSpec{
		Method: "POST", URL: base + path, Headers: h,
		Body: body, ProxyURL: acc.ProxyURL, BucketKey: "workbuddy-cn|" + acc.UID,
	}
}

// fetchEnterpriseCredits reads {limit_num, used_num}; -1 means unlimited.
func fetchEnterpriseCredits(acc *core.Account, t credTokens, do core.ModelDo) *core.CreditSnapshot {
	h := billingHeaders(acc, t)
	h.Set("X-Enterprise-Id", strings.TrimSpace(t.EnterpriseID))
	spec := &engine.RequestSpec{
		Method: "POST", URL: billingBase + creditsEnterprisePath, Headers: h,
		Body: []byte("{}"), ProxyURL: acc.ProxyURL, BucketKey: "workbuddy-cn|" + acc.UID,
	}
	body, err := do(spec)
	if err != nil {
		return nil
	}
	var root struct {
		Code int            `json:"code"`
		Msg  string         `json:"msg"`
		Data map[string]any `json:"data"`
	}
	if json.Unmarshal(body, &root) != nil || root.Code != 0 || root.Data == nil {
		return nil
	}
	limit := shared.ToFloat(root.Data["limit_num"])
	used := shared.ToFloat(root.Data["used_num"])

	snap := &core.CreditSnapshot{Unit: "credit", Updated: shared.NowCSTString()}
	if limit == -1 {
		// Unlimited plan: the official client reports -1/-1 and the UI renders
		// "无限". Keep remain/size negative so callers can detect it.
		snap.Remain = -1
		snap.Size = -1
		snap.Packages = []core.CreditPackage{{
			Name: "企业套餐（不限量）", Remain: -1, Size: -1,
		}}
		return snap
	}
	snap.Used = used
	snap.Size = limit
	snap.Remain = limit - used
	snap.Packages = []core.CreditPackage{{
		Name: "企业套餐", Remain: snap.Remain, Used: used, Size: limit,
	}}
	snap.Finalize()
	return snap
}

// resourceSummary is the normalized shape of get-user-resource-summary.
// Live shape (2026-12-08):
//
//	{"Packages":[{...}], "CreditGroups":[{Kind,Name,CycleTotalCapacity,...}],
//	 "TotalCredits":"2578.79...", "SubscriptionPackageName":"体验版",
//	 "IsPaidUser":false, "SubscriptionPackageCode":""}
type resourceSummary struct {
	Packages []summaryPackage
	Groups   []summaryGroup
	PlanName string
	PlanPaid bool
	// TotalCredits is the server's own total (data.TotalCredits). Verified equal
	// to the sum of Packages[].CycleRemainCapacity and CreditGroups[].remain.
	TotalCredits float64
}

// packageCodes returns the distinct PackageCodes this account actually holds.
// The detail endpoints filter by PackageCodes, so this list is what decides
// whether the package rows show up at all.
func (s *resourceSummary) packageCodes() []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(s.Packages))
	for _, p := range s.Packages {
		if p.PackageCode == "" || seen[p.PackageCode] {
			continue
		}
		seen[p.PackageCode] = true
		out = append(out, p.PackageCode)
	}
	return out
}

// summaryGroup is one CreditGroups bucket.
type summaryGroup struct {
	Kind   string
	Name   string
	Total  float64
	Remain float64
	Used   float64
}

type summaryPackage struct {
	PackageCode string
	CycleTotal  float64
	CycleRemain float64
	// CycleUsed is the server's own used figure. Kept for reconciliation only:
	// the official renderer does NOT read it (see applySummary). Captured
	// samples satisfy Total == Remain + Used + Frozen exactly, so it always
	// agrees with the derived value today.
	CycleUsed   float64
	CycleFrozen float64
}

// parseResourceSummary decodes get-user-resource-summary. The payload shape is
// not documented upstream, so it tolerates the common spellings the client code
// implies (parseResourceSummary / sumSummaryCapacity read these names).
func parseResourceSummary(body []byte) (*resourceSummary, error) {
	var root map[string]any
	if err := json.Unmarshal(body, &root); err != nil {
		return nil, fmt.Errorf("summary not JSON: %w", err)
	}
	if code := shared.ToInt(root["code"]); code != 0 && root["code"] != nil {
		return nil, fmt.Errorf("summary code=%d msg=%s", code, shared.Str(root["msg"]))
	}
	data := asMap(root["data"])
	if data == nil {
		data = root
	}
	// Packages may live under "packages" / "Packages" / "resources".
	list := asSlice(data["packages"])
	if len(list) == 0 {
		list = asSlice(data["Packages"])
	}
	if len(list) == 0 {
		list = asSlice(data["resources"])
	}
	if len(list) == 0 {
		list = asSlice(data["Resources"])
	}
	out := &resourceSummary{
		PlanName:     shared.Str(data["SubscriptionPackageName"]),
		PlanPaid:     toBoolLoose(data["IsPaidUser"]),
		TotalCredits: shared.ToFloat(data["TotalCredits"]),
	}
	// CreditGroups: the official panel's grouped breakdown.
	for _, it := range asSlice(data["CreditGroups"]) {
		g := asMap(it)
		if g == nil {
			continue
		}
		total := firstFloat(g, "CycleTotalCapacity", "cycleTotalCapacity")
		remain := firstFloat(g, "CycleRemainCapacity", "cycleRemainCapacity")
		used := firstFloat(g, "CycleUsedCapacity", "cycleUsedCapacity")
		out.Groups = append(out.Groups, summaryGroup{
			Kind:   shared.Str(g["Kind"]),
			Name:   shared.Str(g["Name"]),
			Total:  total,
			Remain: remain,
			Used:   used,
		})
	}
	for _, it := range list {
		m := asMap(it)
		if m == nil {
			continue
		}
		// Live shape (2026-12-07):
		//   {"Packages":[{"PackageCode":"TCACA_code_007_...",
		//                 "CycleTotalCapacity":"1683","CycleRemainCapacity":"1678.79",
		//                 "CycleUsedCapacity":"4.21","CapacityUnit":"credits",...}]}
		// Values arrive as strings, so shared.ToFloat handles both forms.
		out.Packages = append(out.Packages, summaryPackage{
			PackageCode: firstNonEmpty(shared.Str(m["packageCode"]), shared.Str(m["PackageCode"]),
				shared.Str(m["commodityCode"]), shared.Str(m["CommodityCode"])),
			CycleTotal: firstFloat(m,
				"CycleTotalCapacity", "cycleTotalCapacity",
				"cycleTotal", "CycleTotal", "total", "Total"),
			CycleRemain: firstFloat(m,
				"CycleRemainCapacity", "cycleRemainCapacity",
				"cycleRemain", "CycleRemain", "remaining", "Remaining"),
			CycleUsed: firstFloat(m,
				"CycleUsedCapacity", "cycleUsedCapacity",
				"cycleUsed", "CycleUsed", "used", "Used"),
			CycleFrozen: firstFloat(m,
				"CycleFrozenCapacity", "cycleFrozenCapacity"),
		})
	}
	return out, nil
}

// applySummary folds summary totals into the snapshot. Totals come from the
// Packages list (what the client sums via sumSummaryCapacity); Groups are then
// carried through for display, not for arithmetic.
func applySummary(snap *core.CreditSnapshot, s *resourceSummary) {
	for _, p := range s.Packages {
		snap.Size += p.CycleTotal
		snap.Remain += p.CycleRemain
		snap.Frozen += p.CycleFrozen
		// Derive Used as Total-Remain, matching the official client.
		//
		// resolveResourceCapacity() in the shipped renderer
		// (renderer/assets/common-BLmDe5ma.js) computes
		//     used = Math.max(0, total - left)
		// and NEVER reads CycleUsedCapacity — parseResourceSummary extracts it
		// but no render path consumes it. Mirroring the official formula is the
		// only way the panel and the desktop client can't disagree.
		// (Total == Remain + Used + Frozen holds in every captured sample, so
		// Frozen is effectively always 0 and the two formulas agree today; where
		// they could diverge, the official formula wins.)
		if derived := p.CycleTotal - p.CycleRemain; derived > 0 {
			snap.Used += derived
		}
	}
	// The server's TotalCredits is authoritative; keep it so a local sum that
	// missed a package is visible as Remain != ServerTotal.
	if s.TotalCredits > 0 {
		snap.ServerTotal = s.TotalCredits
	}
	for _, g := range s.Groups {
		snap.Groups = append(snap.Groups, core.CreditGroup{
			Kind: g.Kind, Name: g.Name,
			Remain: g.Remain, Used: g.Used, Size: g.Total,
		})
	}
	if s.PlanName != "" {
		snap.PlanName = s.PlanName
	}
	if s.PlanPaid {
		snap.PlanPaid = true
	}
}

// parseResourcePackages decodes paid/free package pages into CreditPackages.
func parseResourcePackages(body []byte) ([]core.CreditPackage, error) {
	var root struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			Accounts   []map[string]any `json:"Accounts"`
			TotalCount int              `json:"TotalCount"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &root); err != nil {
		return nil, fmt.Errorf("packages not JSON: %w", err)
	}
	if root.Code != 0 {
		return nil, fmt.Errorf("packages code=%d msg=%s", root.Code, root.Msg)
	}
	out := make([]core.CreditPackage, 0, len(root.Data.Accounts))
	for _, a := range root.Data.Accounts {
		// CapacityType==4 ("slice") packages are REAL spendable credits and must
		// be listed. The official client does not skip them — it reads
		// SlicePeriodUsageDetails when present, else the Cycle*/Capacity* series.
		// Skipping them left accounts whose only package is a slice with an empty
		// detail list while the summary total still counted them.
		remain, used, size := packageCreditValues(a)
		name := firstNonEmpty(grantReason(a), shared.Str(a["PackageName"]),
			shared.Str(a["PackageCode"]), "积分包")
		cycleEnd := firstNonEmpty(shared.Str(a["CycleEndTime"]),
			shared.Str(a["DeductionEndTime"]), shared.Str(a["ExpiredTime"]))
		days := 0
		expired := false
		if exp, ok := parseCreditExpiry(cycleEnd); ok {
			expired = !exp.After(shared.NowCST())
			days = shared.CalendarDaysUntil(exp)
			cycleEnd = shared.FormatCST(exp, "2006-01-02 15:04:05")
		}
		// Period start + total length. Upstream sends CycleStartTime next to
		// CycleEndTime; without it the panel can only say "4 天后到期" and cannot
		// show how far into the package's own window we are.
		cycleStart := shared.Str(a["CycleStartTime"])
		totalDays := 0
		if startExp, sok := parseCreditExpiry(cycleStart); sok {
			cycleStart = shared.FormatCST(startExp, "2006-01-02 15:04:05")
			if endExp, eok := parseCreditExpiry(cycleEnd); eok {
				if n := int(endExp.Sub(startExp).Hours()/24 + 0.5); n > 0 {
					totalDays = n
				}
			}
		} else {
			cycleStart = ""
		}
		out = append(out, core.CreditPackage{
			Name: name, Remain: remain, Used: used, Size: size,
			Days: days, CycleEnd: cycleEnd, Expired: expired,
			CycleStart: cycleStart, TotalDays: totalDays,
			GrantSource: grantSourceOf(a),
		})
	}
	return out, nil
}

func firstFloat(m map[string]any, keys ...string) float64 {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			return shared.ToFloat(v)
		}
	}
	return 0
}

// asMap / asSlice are lenient JSON accessors: a wrong type yields the zero
// value rather than panicking, so an unexpected upstream shape degrades to
// "no data" instead of crashing the info engine.
func asMap(v any) map[string]any { m, _ := v.(map[string]any); return m }
func asSlice(v any) []any        { s, _ := v.([]any); return s }

// toBoolLoose reads a truthy JSON value (bool, "true", 1) leniently.
func toBoolLoose(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case string:
		return strings.EqualFold(strings.TrimSpace(t), "true") || strings.TrimSpace(t) == "1"
	case float64:
		return t != 0
	}
	return false
}

// ReconcileUsage compares locally accumulated usage.credit against the delta the
// server reports. Measured behaviour (2026-12-08, 0.14-credit turn):
//
//	usage.credit == 0.14
//	used before   = 19.58
//	used after    = 19.72   (Δ +0.14, visible ~60-75s after the response)
//
// So the two accounting paths agree exactly; only the propagation lag differs.
// This helper exists to make that check explicit in tests and diagnostics.
func ReconcileUsage(creditedSum float64, usedBefore, usedAfter float64, tolerance float64) bool {
	if tolerance <= 0 {
		tolerance = 0.005
	}
	delta := usedAfter - usedBefore
	diff := creditedSum - delta
	if diff < 0 {
		diff = -diff
	}
	return diff <= tolerance
}
