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
	"strings"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

const (
	creditsSummaryPath      = "/v2/billing/meter/get-user-resource-summary"
	creditsPaidPath         = "/v2/billing/meter/get-user-resource-paid-packages"
	creditsFreePath         = "/v2/billing/meter/get-user-resource-free-packages"
	creditsEnterprisePath   = "/v2/billing/meter/get-enterprise-user-usage"
	creditsLegacyPath       = "/v2/billing/meter/get-user-resource"
	creditsPageSize         = 200 // official cap (account.js: Se = 200)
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

	if body, e := do(creditsSpec(acc, t, creditsSummaryPath, nil, nil)); e == nil {
		if n, err := parseResourceSummary(body); err == nil {
			summaryOK = true
			applySummary(snap, n)
		} else {
			lastErr = err
		}
	} else {
		lastErr = e
	}

	for _, src := range []struct {
		path    string
		extra   map[string]any
		okFlag  *bool
	}{
		{creditsPaidPath, map[string]any{"NeedRenewInfo": true}, &paidOK},
		{creditsFreePath, nil, &freeOK},
	} {
		body, e := do(creditsSpec(acc, t, src.path, nil, src.extra))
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

	snap.Finalize()
	return snap, nil
}

// creditsSpec builds one billing request. statuses overrides the default
// [0,3]; extra fields are merged into the paging envelope.
func creditsSpec(acc *core.Account, t credTokens, path string, statuses []int, extra map[string]any) *engine.RequestSpec {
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
	for k, v := range extra {
		payload[k] = v
	}
	body, _ := json.Marshal(payload)
	return &engine.RequestSpec{
		Method: "POST", URL: billingBase + path, Headers: billingHeaders(acc, t),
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
type resourceSummary struct {
	Packages []summaryPackage
}

type summaryPackage struct {
	PackageCode string
	CycleTotal  float64
	CycleRemain float64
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
	out := &resourceSummary{}
	for _, it := range list {
		m := asMap(it)
		if m == nil {
			continue
		}
		out.Packages = append(out.Packages, summaryPackage{
			PackageCode: firstNonEmpty(shared.Str(m["packageCode"]), shared.Str(m["PackageCode"]),
				shared.Str(m["commodityCode"]), shared.Str(m["CommodityCode"])),
			CycleTotal:  firstFloat(m, "cycleTotal", "CycleTotal", "total", "Total"),
			CycleRemain: firstFloat(m, "cycleRemain", "CycleRemain", "remaining", "Remaining"),
		})
	}
	return out, nil
}

// applySummary folds summary totals into the snapshot.
func applySummary(snap *core.CreditSnapshot, s *resourceSummary) {
	for _, p := range s.Packages {
		snap.Size += p.CycleTotal
		snap.Remain += p.CycleRemain
		if p.CycleTotal > p.CycleRemain {
			snap.Used += p.CycleTotal - p.CycleRemain
		}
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
		out = append(out, core.CreditPackage{
			Name: name, Remain: remain, Used: used, Size: size,
			Days: days, CycleEnd: cycleEnd, Expired: expired,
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
