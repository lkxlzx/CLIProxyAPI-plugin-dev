package wb_intl

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

const (
	creditCapacitySlice = 4
	creditsSummaryPath  = "/billing/meter/get-user-resource-summary"
	creditsPaidPath     = "/billing/meter/get-user-resource-paid-packages"
	creditsFreePath     = "/billing/meter/get-user-resource-free-packages"
	creditsPageSize     = 200
)

// These separate defaults come from the INTL desktop requests captured on
// 2026-12-10. An account's summary codes take precedence over either list.
var creditPaidPackageCodes = []string{
	"TCACA_code_002_AkiJS3ZHF5", "TCACA_code_005_maRGyrHhw1",
	"TCACA_code_003_FAnt7lcmRT", "TCACA_code_023_4xbGhMrE6q",
	"TCACA_code_026_BaESVICNoi", "TCACA_code_027_0FCGVA6vSa",
	"TCACA_code_043_6oIkxT7Z0S", "TCACA_code_009_0XmEQc2xOf",
	"TCACA_code_038_OhvqZtiPKr", "TCACA_code_036_lupO5WgNdG",
}
var creditFreePackageCodes = []string{
	"TCACA_code_001_PqouKr6QWV", "TCACA_code_008_cfWoLwvjU4",
	"TCACA_code_035_ArVxJcGDsm", "TCACA_code_006_DbXS0lrypC",
	"TCACA_code_039_KRcQj7wUat", "TCACA_code_040_mi9rCYg46x",
	"TCACA_code_007_nzdH5h4Nl0", "TCACA_code_028_NtpWi0jzXs",
	"TCACA_code_037_WxOD3MpI2o", "TCACA_code_029_6wCGEWquYy",
	"TCACA_code_030_BjSt89qTvr",
}

// creditSubsetPackageCodes is the narrower 5-code subset the captured client
// sends for both the valid-period (OnlyValidPeriod) and the historical-ended
// (Status [2,3]) queries. The full 11-code list is only used for the daily slice.
var creditSubsetPackageCodes = []string{
	"TCACA_code_007_nzdH5h4Nl0", "TCACA_code_029_6wCGEWquYy",
	"TCACA_code_030_BjSt89qTvr", "TCACA_code_008_cfWoLwvjU4",
	"TCACA_code_006_DbXS0lrypC",
}

// FetchCredits implements core.MultiCreditsFetcher. Only a total failure of all
// three split sources permits the older, differently enveloped billing endpoint.
func (Core) FetchCredits(acc *core.Account, do core.ModelDo) (*core.CreditSnapshot, error) {
	if acc == nil || do == nil {
		return nil, fmt.Errorf("credits require account and request executor")
	}
	t, err := tokensOf(acc)
	if err != nil {
		return nil, err
	}
	snap := &core.CreditSnapshot{Unit: "credit", Updated: shared.NowCSTString()}
	var summaryOK, detailOK bool
	var lastErr error
	if raw, e := do(creditsSpec(acc, t, creditsSummaryPath, nil)); e != nil {
		lastErr = e
	} else if summary, e := parseResourceSummary(raw); e != nil {
		lastErr = e
	} else {
		summaryOK = true
		applySummary(snap, summary)
	}
	// The captured client always sends its fixed per-route code list, never the
	// summary's (much shorter) code set: a summary for this account lists 2
	// packages while the free query still asks for all 11, returning 31 rows.
	// Narrowing the detail query to summary codes silently drops packages.
	//
	// Three "current" sources are queried: paid packages, the daily free slice,
	// and the valid-period view. Their rows overlap (verified in the capture: the
	// valid-period rows are a strict subset of the slice rows), so they are merged
	// with dedupe and counted once — otherwise a summary failure would double-count
	// the same balance.
	current := make([]core.CreditPackage, 0, 32)
	seen := map[string]bool{}
	for _, spec := range []*engine.RequestSpec{
		creditsSpec(acc, t, creditsPaidPath, nil),
		creditsSpec(acc, t, creditsFreePath, nil),
		validCreditsSpec(acc, t),
	} {
		raw, e := do(spec)
		if e != nil {
			lastErr = e
			continue
		}
		packages, e := parseResourcePackages(raw)
		if e != nil {
			lastErr = e
			continue
		}
		detailOK = true
		for _, p := range packages {
			key := creditPackageKey(p)
			if seen[key] {
				continue
			}
			seen[key] = true
			current = append(current, p)
		}
	}
	// A new account can have an empty summary before its packages appear
	// there. Only fall back to the deduplicated current rows when the
	// summary supplied neither capacities nor an explicit balance.
	if !snap.HasBalance() {
		for _, p := range current {
			snap.Remain += p.Remain
			snap.Used += p.Used
			snap.Size += p.Size
		}
	}
	snap.Packages = append(snap.Packages, current...)
	// The detail panel also lists historically ended packages, which none of the
	// current-state queries return. They carry no spendable balance, so they are
	// appended as display-only history and never contribute to Remain/Used/Size.
	// A package can also appear in the current set (its cycle ended today), so the
	// same dedupe applies. History alone cannot establish a current balance.
	if raw, e := do(expiredCreditsSpec(acc, t)); e == nil && snap.HasBalance() {
		if packages, pe := parseResourcePackages(raw); pe == nil {
			for _, p := range packages {
				key := creditPackageKey(p)
				if seen[key] {
					continue
				}
				seen[key] = true
				snap.Packages = append(snap.Packages, p)
			}
		}
	}
	if !summaryOK && !detailOK {
		raw, e := do(legacyCreditsSpec(acc, t))
		if e == nil {
			legacy, parseErr := parseBillingCredits(raw)
			if parseErr == nil && legacy != nil {
				return legacy, nil
			}
			e = parseErr
		}
		if e != nil {
			lastErr = e
		}
		return nil, fmt.Errorf("credits unavailable: %w", lastErr)
	}
	snap.Finalize()
	return snap, nil
}

func summaryCreditsSpec(acc *core.Account, t credTokens) *engine.RequestSpec {
	return creditsSpec(acc, t, creditsSummaryPath, nil)
}

// creditRequest is the wire body of the paid/free detail queries. A struct (not
// a map) keeps the captured key order: PageNumber, PageSize, PackageCodes,
// Status, then the per-route tail. Encoding a map would emit alphabetical order
// and change the request fingerprint.
type creditRequest struct {
	PageNumber           int      `json:"PageNumber"`
	PageSize             int      `json:"PageSize"`
	PackageCodes         []string `json:"PackageCodes"`
	Status               []int    `json:"Status"`
	NeedRenewInfo        bool     `json:"NeedRenewInfo,omitempty"`
	SlicePeriodStartTime string   `json:"SlicePeriodStartTime,omitempty"`
	SlicePeriodEndTime   string   `json:"SlicePeriodEndTime,omitempty"`
}

func creditsSpec(acc *core.Account, t credTokens, path string, codes []string) *engine.RequestSpec {
	var body []byte
	if path == creditsSummaryPath {
		body = []byte("{}")
	} else {
		if len(codes) == 0 {
			if path == creditsPaidPath {
				codes = creditPaidPackageCodes
			} else {
				codes = creditFreePackageCodes
			}
		}
		req := creditRequest{PageNumber: 1, PageSize: creditsPageSize, PackageCodes: codes, Status: []int{0, 3}}
		if path == creditsPaidPath {
			req.NeedRenewInfo = true
		} else {
			day := shared.NowCST().Format("2006-01-02")
			req.SlicePeriodStartTime = day + " 00:00:00"
			req.SlicePeriodEndTime = day + " 23:59:59"
		}
		body, _ = json.Marshal(req)
	}
	return &engine.RequestSpec{Method: "POST", URL: billingBase + path,
		Headers: billingHeaders(acc, t), Body: body, ProxyURL: acc.ProxyURL,
		BucketKey: "workbuddy|" + acc.UID}
}

// creditPackageKey identifies a package instance across queries so history rows
// are not listed twice when a cycle ends within the current slice window.
func creditPackageKey(p core.CreditPackage) string {
	return p.Name + "|" + p.CycleStart + "|" + p.CycleEnd + "|" + strconv.FormatFloat(p.Size, 'f', -1, 64)
}

// validRequest is the wire body of the valid-period query. Key order matches
// the capture: PageNumber, PageSize, Status, OnlyValidPeriod,
// IsDisplayTotalInfo, PackageCodes.
type validRequest struct {
	PageNumber         int      `json:"PageNumber"`
	PageSize           int      `json:"PageSize"`
	Status             []int    `json:"Status"`
	OnlyValidPeriod    bool     `json:"OnlyValidPeriod"`
	IsDisplayTotalInfo bool     `json:"IsDisplayTotalInfo"`
	PackageCodes       []string `json:"PackageCodes"`
}

// validCreditsSpec queries packages whose period is still open (Status 0/3,
// OnlyValidPeriod). The capture uses the 5-code subset and 30 rows whose
// CycleEndTime ranges into the future — the "still valid / expiring soon" view.
func validCreditsSpec(acc *core.Account, t credTokens) *engine.RequestSpec {
	req := validRequest{
		PageNumber: 1, PageSize: creditsPageSize, Status: []int{0, 3},
		OnlyValidPeriod: true, IsDisplayTotalInfo: true,
		PackageCodes: creditSubsetPackageCodes,
	}
	body, _ := json.Marshal(req)
	return &engine.RequestSpec{Method: "POST", URL: billingBase + creditsFreePath,
		Headers: billingHeaders(acc, t), Body: body, ProxyURL: acc.ProxyURL,
		BucketKey: "workbuddy|" + acc.UID}
}

// expiredRequest is the wire body of the historical-ended-package query. Key
// order matches the capture exactly (a struct, not a map, keeps it stable).
type expiredRequest struct {
	PageNumber               int      `json:"PageNumber"`
	PageSize                 int      `json:"PageSize"`
	Status                   []int    `json:"Status"`
	PackageEndTimeRangeBegin string   `json:"PackageEndTimeRangeBegin"`
	PackageEndTimeRangeEnd   string   `json:"PackageEndTimeRangeEnd"`
	OrderBy                  string   `json:"OrderBy"`
	SortBy                   string   `json:"SortBy"`
	IsDisplayTotalInfo       bool     `json:"IsDisplayTotalInfo"`
	PackageCodes             []string `json:"PackageCodes"`
}

// expiredCreditsSpec queries historically ended packages (Status 2/3 ended before
// now, newest first). The captured client uses the same 5-code subset as the
// valid-period query and a far-past lower bound (1925-12-10), i.e. "everything
// that has ended".
func expiredCreditsSpec(acc *core.Account, t credTokens) *engine.RequestSpec {
	now := shared.NowCST()
	req := expiredRequest{
		PageNumber: 1, PageSize: creditsPageSize, Status: []int{2, 3},
		PackageEndTimeRangeBegin: now.AddDate(-101, 0, 0).Format("2006-01-02 15:04:05"),
		PackageEndTimeRangeEnd:   now.Format("2006-01-02 15:04:05"),
		OrderBy:                  "endTime",
		SortBy:                   "desc",
		IsDisplayTotalInfo:       true,
		PackageCodes:             creditSubsetPackageCodes,
	}
	body, _ := json.Marshal(req)
	return &engine.RequestSpec{Method: "POST", URL: billingBase + creditsFreePath,
		Headers: billingHeaders(acc, t), Body: body, ProxyURL: acc.ProxyURL,
		BucketKey: "workbuddy|" + acc.UID}
}

// legacyCreditsSpec preserves the old endpoint and its original request body.
func legacyCreditsSpec(acc *core.Account, t credTokens) *engine.RequestSpec {
	body, _ := json.Marshal(map[string]any{
		"PageNumber": 1, "PageSize": 100, "ProductCode": "p_tcaca", "Status": []int{0, 3},
	})
	return &engine.RequestSpec{Method: "POST", URL: billingBase + pathBillingUse,
		Headers: billingHeaders(acc, t), Body: body, ProxyURL: acc.ProxyURL,
		BucketKey: "workbuddy|" + acc.UID}
}

type resourceSummary struct {
	Packages     []map[string]any
	Groups       []map[string]any
	PlanName     string
	PlanPaid     bool
	TotalCredits *float64
}

// creditResponseData rejects success-looking error envelopes such as {}, null,
// or {code:0,data:null}; a legitimate empty response still needs its typed list.
func creditResponseData(raw []byte) (map[string]any, error) {
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, fmt.Errorf("credits JSON: %w", err)
	}
	if root == nil {
		return nil, fmt.Errorf("credits response is not an object")
	}
	if code, exists := root["code"]; exists {
		n, ok := code.(float64)
		if !ok || n != 0 {
			return nil, fmt.Errorf("credits response has unsuccessful code")
		}
	}
	data, ok := root["data"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("credits response missing data object")
	}
	return data, nil
}

func creditObjectList(data map[string]any, key string) ([]map[string]any, bool, error) {
	value, exists := data[key]
	if !exists {
		return nil, false, nil
	}
	list, ok := value.([]any)
	if !ok {
		return nil, true, fmt.Errorf("credits %s is not an array", key)
	}
	out := make([]map[string]any, 0, len(list))
	for _, value := range list {
		row, ok := value.(map[string]any)
		if !ok || len(row) == 0 {
			return nil, true, fmt.Errorf("credits %s contains invalid row", key)
		}
		out = append(out, row)
	}
	return out, true, nil
}

func parseResourceSummary(raw []byte) (*resourceSummary, error) {
	data, err := creditResponseData(raw)
	if err != nil {
		return nil, err
	}
	packages, hasPackages, err := creditObjectList(data, "Packages")
	if err != nil {
		return nil, err
	}
	groups, hasGroups, err := creditObjectList(data, "CreditGroups")
	if err != nil {
		return nil, err
	}
	if !hasPackages && !hasGroups {
		return nil, fmt.Errorf("summary missing Packages/CreditGroups")
	}
	for _, rows := range [][]map[string]any{packages, groups} {
		for _, row := range rows {
			if row["CycleTotalCapacity"] == nil || row["CycleRemainCapacity"] == nil {
				return nil, fmt.Errorf("summary row missing capacity")
			}
		}
	}
	// TotalCredits may be a number or a decimal string. Require the entire
	// value to be numeric so missing or malformed totals never imply zero.
	var total *float64
	if err := json.Unmarshal([]byte(shared.Str(data["TotalCredits"])), &total); err != nil || total != nil && *total < 0 {
		total = nil
	}
	return &resourceSummary{Packages: packages, Groups: groups,
		PlanName: shared.Str(data["SubscriptionPackageName"]), PlanPaid: shared.Truthy(data["IsPaidUser"]),
		TotalCredits: total}, nil
}

func applySummary(snap *core.CreditSnapshot, s *resourceSummary) {
	rows := s.Packages
	if len(rows) == 0 {
		rows = s.Groups
	}
	for _, p := range rows {
		total, remain := shared.ToFloat(p["CycleTotalCapacity"]), shared.ToFloat(p["CycleRemainCapacity"])
		snap.Size += total
		snap.Remain += remain
		snap.Frozen += shared.ToFloat(p["CycleFrozenCapacity"])
		if total > remain {
			snap.Used += total - remain
		}
	}
	for _, g := range s.Groups {
		snap.Groups = append(snap.Groups, core.CreditGroup{Kind: shared.Str(g["Kind"]), Name: shared.Str(g["Name"]),
			Size: shared.ToFloat(g["CycleTotalCapacity"]), Remain: shared.ToFloat(g["CycleRemainCapacity"]), Used: shared.ToFloat(g["CycleUsedCapacity"])})
	}
	snap.PlanName, snap.PlanPaid = s.PlanName, s.PlanPaid
	if s.TotalCredits != nil {
		snap.ServerTotal = *s.TotalCredits
		if !snap.HasBalance() {
			snap.Remain = snap.ServerTotal
			snap.ConfirmedZero = snap.ServerTotal == 0
		}
	}
}

// parseSummaryCredits is shared by Core.ParseCredits and Core.ParseAccountInfo.
func parseSummaryCredits(raw []byte) (*core.CreditSnapshot, error) {
	summary, err := parseResourceSummary(raw)
	if err != nil {
		return nil, err
	}
	snap := &core.CreditSnapshot{Unit: "credit", Updated: shared.NowCSTString()}
	applySummary(snap, summary)
	snap.Finalize()
	return snap, nil
}

func parseResourcePackages(raw []byte) ([]core.CreditPackage, error) {
	data, err := creditResponseData(raw)
	if err != nil {
		return nil, err
	}
	accounts, exists, err := creditObjectList(data, "Accounts")
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, fmt.Errorf("packages missing Accounts")
	}
	packages := make([]core.CreditPackage, 0, len(accounts))
	for _, a := range accounts {
		// A technical identifier alone is not a usable account detail response.
		valid := false
		for _, key := range []string{"CycleCapacitySize", "CycleCapacitySizePrecise", "CapacitySize", "CapacitySizePrecise", "SlicePeriodUsageDetails"} {
			if a[key] != nil {
				valid = true
				break
			}
		}
		if !valid {
			return nil, fmt.Errorf("package missing capacity")
		}
		remain, used, size := packageCreditValues(a)
		start, end := creditCycleBounds(a)
		p := core.CreditPackage{Name: firstNonEmpty(grantReason(a), shared.Str(a["PackageName"]), shared.Str(a["PackageCode"]), "积分包"),
			Remain: remain, Used: used, Size: size, CycleStart: start, CycleEnd: end, GrantSource: grantSourceOf(a)}
		// Status is the authoritative liveness flag: the capture has 28 rows with
		// Status=3 whose ExpiredTime is already past while CycleEndTime is still in
		// the future, so a CycleEnd-only test reports those as active. Status 0 is
		// the only "in effect" value; 2 and 3 are both terminated.
		if status, ok := packageStatus(a); ok && status != 0 {
			p.Expired = true
		}
		if exp, ok := parseCreditExpiry(end); ok {
			if !p.Expired {
				p.Expired = !exp.After(shared.NowCST())
			}
			p.Days = shared.CalendarDaysUntil(exp)
			p.CycleEnd = shared.FormatCST(exp, "2006-01-02 15:04:05")
			if begin, ok := parseCreditExpiry(start); ok {
				if days := int(exp.Sub(begin).Hours()/24 + 0.5); days > 0 {
					p.TotalDays = days
				}
			}
		}
		if begin, ok := parseCreditExpiry(start); ok {
			p.CycleStart = shared.FormatCST(begin, "2006-01-02 15:04:05")
		} else {
			p.CycleStart = ""
		}
		packages = append(packages, p)
	}
	return packages, nil
}

// packageStatus returns the package's Status field when the row carries one.
// 0 = in effect, 2/3 = terminated (see parseResourcePackages).
func packageStatus(a map[string]any) (int, bool) {
	value, ok := a["Status"]
	if !ok || value == nil {
		return 0, false
	}
	return shared.ToInt(value), true
}

// Slice fields describe the spendable period rather than the subscription's
// outer monthly window. Reuse these helpers from build.go's capacity parser.
func firstSliceDetail(a map[string]any) map[string]any {
	list, _ := a["SlicePeriodUsageDetails"].([]any)
	if len(list) == 0 {
		return nil
	}
	m, _ := list[0].(map[string]any)
	return m
}
func preciseOr(m map[string]any, preciseKey, plainKey string) float64 {
	if p := shared.Str(m[preciseKey]); p != "" {
		return shared.ToFloat(p)
	}
	return shared.ToFloat(m[plainKey])
}
func creditCycleBounds(a map[string]any) (string, string) {
	if shared.ToInt(a["CapacityType"]) == creditCapacitySlice {
		if detail := firstSliceDetail(a); detail != nil {
			start, end := shared.Str(detail["SlicePeriodStartTime"]), shared.Str(detail["SlicePeriodEndTime"])
			if start != "" || end != "" {
				return start, end
			}
		}
	}
	return firstNonEmpty(shared.Str(a["CycleStartTime"]), shared.Str(a["DeductionStartTime"])),
		firstNonEmpty(shared.Str(a["CycleEndTime"]), shared.Str(a["DeductionEndTime"]), shared.Str(a["ExpiredTime"]))
}
func grantSourceOf(a map[string]any) string {
	attrs, _ := a["AccountAttributes"].([]any)
	for _, value := range attrs {
		m, _ := value.(map[string]any)
		if strings.EqualFold(shared.Str(m["Key"]), "grantSource") {
			return shared.Str(m["Value"])
		}
	}
	return ""
}
