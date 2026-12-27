package wb_intl

import (
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// Non-sensitive fields from the 2026-12-10 INTL capture. No headers or account
// identifiers are retained. Detail totals intentionally cover only two rows;
// the summary remains authoritative even with an incomplete detail page.
const intlCreditSummaryFixture = `{"code":0,"data":{"Packages":[{"PackageCode":"TCACA_code_007_nzdH5h4Nl0","CycleTotalCapacity":"900","CycleRemainCapacity":"813.50000012","CycleUsedCapacity":"86.49999988","CycleFrozenCapacity":"0"},{"PackageCode":"TCACA_code_035_ArVxJcGDsm","CycleTotalCapacity":"100","CycleRemainCapacity":"100","CycleUsedCapacity":"0","CycleFrozenCapacity":"0"}],"TotalCredits":"913.50000012","SubscriptionPackageName":"免费版","IsPaidUser":false,"CreditGroups":[{"Kind":"plan_base","Name":"套餐基础积分","CycleTotalCapacity":"100","CycleRemainCapacity":"100","CycleUsedCapacity":"0"},{"Kind":"benefit","Name":"平台奖励积分","CycleTotalCapacity":"900","CycleRemainCapacity":"813.50000012","CycleUsedCapacity":"86.49999988"}]}}`
const intlCreditPaidFixture = `{"code":0,"data":{"Accounts":[],"TotalCount":0}}`
const intlCreditFreeFixture = `{"code":0,"data":{"Accounts":[{"CapacityType":1,"PackageCode":"TCACA_code_007_nzdH5h4Nl0","PackageName":"权益赠送包","CycleCapacitySizePrecise":"30","CycleCapacityRemainPrecise":"0","CycleCapacityUsedPrecise":"30","Status":3,"CycleStartTime":"2026-11-11 06:33:59","CycleEndTime":"2026-12-11 06:33:58","AccountAttributes":[{"Key":"grantReason","Value":"官方活动发放"}]},{"CapacityType":4,"PackageCode":"TCACA_code_035_ArVxJcGDsm","PackageName":"免费版订阅","CycleCapacitySizePrecise":"100","CycleCapacityRemainPrecise":"100","CycleCapacityUsedPrecise":"0","Status":0,"CycleStartTime":"2026-12-01 00:00:00","CycleEndTime":"2026-12-31 23:59:59"}],"TotalCount":31}}`
const intlCreditLegacyFixture = `{"code":0,"data":{"Response":{"Data":{"TotalCount":1,"Accounts":[{"PackageName":"legacy","CapacitySize":50,"CapacityRemain":42,"CapacityUsed":8}]}}}}`

// Real historical row from the capture: Status 2, ended 2026-11-17, zero size.
const intlCreditExpiredFixture = `{"code":0,"data":{"Accounts":[{"CapacityType":1,"PackageCode":"TCACA_code_006_DbXS0lrypC","PackageName":"权益赠送包","CycleCapacitySize":0,"CycleCapacityRemain":0,"CycleCapacityUsed":0,"CycleCapacitySizePrecise":"0","CycleCapacityRemainPrecise":"0","CycleCapacityUsedPrecise":"0","Status":2,"CycleStartTime":"2026-11-03 09:23:22","CycleEndTime":"2026-11-17 09:23:21","ExpiredTime":"2026-11-17 09:23:25","AccountAttributes":[{"Key":"grantReason","Value":"官方活动发放"}]}],"TotalCount":1}}`

// Valid-period query row from the capture: an open slice whose cycle ends in the
// future (the "still valid / expiring soon" view). Deliberately distinct from the
// free-slice fixture so merge/dedupe behaviour is observable.
const intlCreditValidFixture = `{"code":0,"data":{"Accounts":[{"CapacityType":1,"PackageCode":"TCACA_code_029_6wCGEWquYy","PackageName":"权益赠送包","CycleCapacitySize":30,"CycleCapacityRemain":14.35000016,"CycleCapacityUsed":15.64999984,"CycleCapacitySizePrecise":"30","CycleCapacityRemainPrecise":"14.35000016","CycleCapacityUsedPrecise":"15.64999984","Status":0,"CycleStartTime":"2026-12-14 01:23:30","CycleEndTime":"2027-01-10 01:40:58","AccountAttributes":[{"Key":"grantReason","Value":"官方活动发放"}]}],"TotalCount":1}}`

func intlCreditsAccount() *core.Account {
	return &core.Account{UID: "test-intl", ProxyURL: "http://127.0.0.1:7890", Opaque: map[string]any{"accessToken": "test-token", "domain": "www.workbuddy.ai"}}
}
func intlCreditClose(t *testing.T, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-8 {
		t.Fatalf("got %.12f want %.12f", got, want)
	}
}

func TestIntlFetchCreditsNormalAndRequestBodies(t *testing.T) {
	acc := intlCreditsAccount()
	var paths []string
	dayBefore := shared.NowCST().Format("2006-01-02")
	snap, err := (Core{}).FetchCredits(acc, func(spec *engine.RequestSpec) ([]byte, error) {
		path := strings.TrimPrefix(spec.URL, billingBase)
		paths = append(paths, path)
		if spec.Method != "POST" || spec.ProxyURL != acc.ProxyURL || spec.BucketKey != "workbuddy|test-intl" {
			t.Fatalf("bad routing envelope")
		}
		if spec.Headers.Get("Authorization") != "Bearer test-token" || spec.Headers.Get("X-Domain") != "www.workbuddy.ai" || spec.Headers.Get("User-Agent") != billingUA || spec.Headers.Get("Accept-Language") != "zh" {
			t.Fatalf("bad billing headers")
		}
		var body map[string]any
		if err := json.Unmarshal(spec.Body, &body); err != nil {
			t.Fatal(err)
		}
		if path == creditsSummaryPath {
			if string(spec.Body) != "{}" {
				t.Fatalf("summary body: %s", spec.Body)
			}
			return []byte(intlCreditSummaryFixture), nil
		}
		if body["PageNumber"] != float64(1) || body["PageSize"] != float64(200) {
			t.Fatalf("bad paging: %s", spec.Body)
		}
		// The expired-history query shares the free path but asks Status [2,3].
		if reflect.DeepEqual(body["Status"], []any{float64(2), float64(3)}) {
			if !reflect.DeepEqual(body["PackageCodes"], toAnyList(creditSubsetPackageCodes)) {
				t.Fatalf("expired codes: %s", spec.Body)
			}
			if body["OrderBy"] != "endTime" || body["SortBy"] != "desc" || body["IsDisplayTotalInfo"] != true || body["PackageEndTimeRangeBegin"] == nil || body["PackageEndTimeRangeEnd"] == nil {
				t.Fatalf("expired body: %s", spec.Body)
			}
			if len(body) != 9 {
				t.Fatalf("expired body size: %s", spec.Body)
			}
			return []byte(intlCreditExpiredFixture), nil
		}
		if !reflect.DeepEqual(body["Status"], []any{float64(0), float64(3)}) {
			t.Fatalf("bad status: %s", spec.Body)
		}
		// The valid-period query shares the free path and Status [0,3] but sets
		// OnlyValidPeriod and uses the 5-code subset.
		if body["OnlyValidPeriod"] == true {
			if !reflect.DeepEqual(body["PackageCodes"], toAnyList(creditSubsetPackageCodes)) {
				t.Fatalf("valid codes: %s", spec.Body)
			}
			if body["IsDisplayTotalInfo"] != true || len(body) != 6 {
				t.Fatalf("valid body: %s", spec.Body)
			}
			return []byte(intlCreditValidFixture), nil
		}
		// The captured client always sends its fixed per-route list; the
		// summary's 2 codes must NOT narrow the detail query.
		if path == creditsPaidPath {
			if !reflect.DeepEqual(body["PackageCodes"], toAnyList(creditPaidPackageCodes)) {
				t.Fatalf("paid codes must be the fixed default list: %s", spec.Body)
			}
			if len(body) != 5 || body["NeedRenewInfo"] != true {
				t.Fatalf("paid body: %s", spec.Body)
			}
			return []byte(intlCreditPaidFixture), nil
		}
		if !reflect.DeepEqual(body["PackageCodes"], toAnyList(creditFreePackageCodes)) {
			t.Fatalf("free codes must be the fixed default list: %s", spec.Body)
		}
		if path != creditsFreePath {
			t.Fatalf("unexpected path: %s", path)
		}
		start, _ := body["SlicePeriodStartTime"].(string)
		end, _ := body["SlicePeriodEndTime"].(string)
		dayAfter := shared.NowCST().Format("2006-01-02")
		if len(body) != 6 || (start != dayBefore+" 00:00:00" && start != dayAfter+" 00:00:00") || end != strings.TrimSuffix(start, " 00:00:00")+" 23:59:59" {
			t.Fatalf("free slice window: %s", spec.Body)
		}
		return []byte(intlCreditFreeFixture), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(paths, []string{creditsSummaryPath, creditsPaidPath, creditsFreePath, creditsFreePath, creditsFreePath}) {
		t.Fatalf("paths: %v", paths)
	}
	intlCreditClose(t, snap.Remain, 913.50000012)
	intlCreditClose(t, snap.Size, 1000)
	intlCreditClose(t, snap.Used, 86.49999988)
	intlCreditClose(t, snap.ServerTotal, 913.50000012)
	// 2 slice packages + 1 valid-period package + 1 history package. Totals stay
	// summary-derived, so neither the extra current row nor history inflates them.
	if snap.Percent != 91 || snap.PlanName != "免费版" || snap.PlanPaid || len(snap.Groups) != 2 || len(snap.Packages) != 4 || snap.Updated == "" || snap.Unit != "credit" {
		t.Fatalf("snapshot metadata: %+v", snap)
	}
	if snap.Packages[0].Name != "官方活动发放" || snap.Packages[0].TotalDays != 30 || snap.Packages[1].Remain != 100 {
		t.Fatalf("details: %+v", snap.Packages)
	}
	if snap.Packages[2].Remain != 14.35000016 || snap.Packages[2].Expired {
		t.Fatalf("valid-period package: %+v", snap.Packages[2])
	}
	if !snap.Packages[3].Expired || snap.Packages[3].Remain != 0 {
		t.Fatalf("history package: %+v", snap.Packages[3])
	}
}

func TestIntlFetchCreditsPartialAndAllFailures(t *testing.T) {
	for mask := 0; mask < 8; mask++ {
		for _, malformed := range []bool{false, true} {
			name := []string{"transport", "invalid"}[0]
			if malformed {
				name = "invalid"
			}
			t.Run(string(rune('0'+mask))+"/"+name, func(t *testing.T) {
				calls := 0
				expiredCalls, validCalls := 0, 0
				snap, err := (Core{}).FetchCredits(intlCreditsAccount(), func(spec *engine.RequestSpec) ([]byte, error) {
					calls++
					path := strings.TrimPrefix(spec.URL, billingBase)
					// The expired-history and valid-period queries reuse the free
					// path; tell them apart by body shape.
					if path == creditsFreePath && strings.Contains(string(spec.Body), `"Status":[2,3]`) {
						expiredCalls++
						if malformed {
							return []byte(`{"code":0,"data":{}}`), nil
						}
						return []byte(`{"code":0,"data":{"Accounts":[]}}`), nil
					}
					if path == creditsFreePath && strings.Contains(string(spec.Body), `"OnlyValidPeriod":true`) {
						validCalls++
						// A distinct package so the valid source is observable.
						return []byte(`{"code":0,"data":{"Accounts":[{"PackageName":"valid","CapacitySize":7,"CapacityRemain":7,"CapacityUsed":0,"Status":0,"CycleStartTime":"2026-12-01 00:00:00","CycleEndTime":"2027-01-01 00:00:00"}]}}`), nil
					}
					bit, body := 0, intlCreditSummaryFixture
					switch path {
					case creditsPaidPath:
						bit, body = 1, `{"code":0,"data":{"Accounts":[{"PackageName":"paid","CapacitySize":20,"CapacityRemain":15,"CapacityUsed":5}]}}`
					case creditsFreePath:
						bit, body = 2, intlCreditFreeFixture
					case pathBillingUse:
						if mask != 0 {
							t.Fatal("legacy used despite a successful split source")
						}
						return []byte(intlCreditLegacyFixture), nil
					}
					if mask&(1<<bit) == 0 {
						if malformed {
							return []byte(`{"code":0,"data":{}}`), nil
						}
						return nil, errors.New("source offline")
					}
					return []byte(body), nil
				})
				if err != nil {
					t.Fatal(err)
				}
				if expiredCalls != 1 || validCalls != 1 {
					t.Fatalf("expired/valid query calls: %d/%d", expiredCalls, validCalls)
				}
				if mask == 0 {
					// The valid-period source always succeeds here, so detailOK is
					// set and the legacy fallback is correctly never reached.
					if calls != 5 {
						t.Fatalf("fallback calls: %d", calls)
					}
					intlCreditClose(t, snap.Remain, 7)
					return
				}
				if calls != 5 {
					t.Fatalf("split calls: %d", calls)
				}
				if mask&1 != 0 {
					intlCreditClose(t, snap.Remain, 913.50000012)
					intlCreditClose(t, snap.Size, 1000)
				} else {
					// The valid-period source always succeeds here (+7).
					remain, size, used := 7.0, 7.0, 0.0
					if mask&2 != 0 {
						remain += 15
						size += 20
						used += 5
					}
					if mask&4 != 0 {
						remain += 100
						size += 130
						used += 30
					}
					intlCreditClose(t, snap.Remain, remain)
					intlCreditClose(t, snap.Size, size)
					intlCreditClose(t, snap.Used, used)
				}
			})
		}
	}
}

func TestIntlFetchCreditsAllFail(t *testing.T) {
	for _, legacy := range []string{"", `{"code":1}`, `not json`} {
		calls := 0
		snap, err := (Core{}).FetchCredits(intlCreditsAccount(), func(spec *engine.RequestSpec) ([]byte, error) {
			calls++
			if strings.HasSuffix(spec.URL, pathBillingUse) && legacy != "" {
				return []byte(legacy), nil
			}
			return nil, errors.New("offline")
		})
		if err == nil || snap != nil || calls != 6 {
			t.Fatalf("snap=%v err=%v calls=%d", snap, err, calls)
		}
	}
	if _, err := (Core{}).FetchCredits(nil, func(*engine.RequestSpec) ([]byte, error) { t.Fatal("unexpected request"); return nil, nil }); err == nil {
		t.Fatal("nil account accepted")
	}
	if _, err := (Core{}).FetchCredits(&core.Account{}, func(*engine.RequestSpec) ([]byte, error) { t.Fatal("unexpected request"); return nil, nil }); err == nil {
		t.Fatal("missing token accepted")
	}
}

func TestIntlCoreCreditsUseSummarySpec(t *testing.T) {
	acc := intlCreditsAccount()
	spec, err := (Core{}).SpecCredits(acc)
	if err != nil {
		t.Fatal(err)
	}
	if spec.Method != "POST" || spec.URL != billingBase+creditsSummaryPath || string(spec.Body) != "{}" || spec.BucketKey != "workbuddy|test-intl" || spec.ProxyURL != acc.ProxyURL {
		t.Fatalf("SpecCredits = %+v", spec)
	}
	snap, err := (Core{}).ParseCredits([]byte(intlCreditSummaryFixture))
	if err != nil || snap == nil || snap.PlanName != "免费版" {
		t.Fatalf("ParseCredits = %+v, %v", snap, err)
	}
	info, err := (Core{}).ParseAccountInfo([]byte(intlCreditSummaryFixture))
	if err != nil || info == nil || info.Package != "免费版" || info.Credits == nil || info.Credits.PlanName != "免费版" {
		t.Fatalf("ParseAccountInfo = %+v, %v", info, err)
	}
}

// The 2026-12-10 capture proves the desktop client does NOT derive the detail
// PackageCodes from the summary: the summary lists 2 packages while the free
// query still asks for all 11 and returns 31 slice rows. Narrowing the query to
// summary codes silently drops packages, so this pins the fixed lists even when
// the summary answers successfully with a much smaller code set.
func TestIntlCreditSummaryCodesDoNotNarrowDetailQuery(t *testing.T) {
	acc := intlCreditsAccount()
	var seen []string
	_, err := (Core{}).FetchCredits(acc, func(spec *engine.RequestSpec) ([]byte, error) {
		path := strings.TrimPrefix(spec.URL, billingBase)
		if path == creditsSummaryPath {
			return []byte(intlCreditSummaryFixture), nil
		}
		var body struct{ PackageCodes []string }
		if err := json.Unmarshal(spec.Body, &body); err != nil {
			t.Fatal(err)
		}
		// The expired-history and valid-period queries use the 5-code subset by
		// design; only the two full-list queries are checked here.
		if strings.Contains(string(spec.Body), `"Status":[2,3]`) {
			return []byte(intlCreditExpiredFixture), nil
		}
		if strings.Contains(string(spec.Body), `"OnlyValidPeriod":true`) {
			return []byte(intlCreditValidFixture), nil
		}
		seen = append(seen, path+"="+strings.Join(body.PackageCodes, ","))
		return []byte(intlCreditPaidFixture), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(seen) != 2 {
		t.Fatalf("detail calls: %v", seen)
	}
	if seen[0] != creditsPaidPath+"="+strings.Join(creditPaidPackageCodes, ",") {
		t.Errorf("paid query narrowed by summary codes: %s", seen[0])
	}
	if seen[1] != creditsFreePath+"="+strings.Join(creditFreePackageCodes, ",") {
		t.Errorf("free query narrowed by summary codes: %s", seen[1])
	}
}

// History packages must be displayed but never counted, and a package that
// appears in both the slice and the expired query must be listed once.
func TestIntlCreditHistoryIsDisplayOnlyAndDeduped(t *testing.T) {
	acc := intlCreditsAccount()
	// The slice fixture's first package and the expired fixture describe the same
	// package instance (same name/cycle/size) — it must not be appended twice.
	sameAsSlice := `{"code":0,"data":{"Accounts":[{"CapacityType":1,"PackageCode":"TCACA_code_007_nzdH5h4Nl0","PackageName":"权益赠送包","CycleCapacitySize":30,"CycleCapacityRemain":0,"CycleCapacityUsed":30,"CycleCapacitySizePrecise":"30","CycleCapacityRemainPrecise":"0","CycleCapacityUsedPrecise":"30","Status":3,"CycleStartTime":"2026-11-11 06:33:59","CycleEndTime":"2026-12-11 06:33:58","AccountAttributes":[{"Key":"grantReason","Value":"官方活动发放"}]}]}}`
	snap, err := (Core{}).FetchCredits(acc, func(spec *engine.RequestSpec) ([]byte, error) {
		switch {
		case strings.HasSuffix(spec.URL, creditsSummaryPath):
			return []byte(intlCreditSummaryFixture), nil
		case strings.HasSuffix(spec.URL, creditsPaidPath):
			return []byte(intlCreditPaidFixture), nil
		case strings.Contains(string(spec.Body), `"Status":[2,3]`):
			return []byte(sameAsSlice), nil
		default:
			return []byte(intlCreditFreeFixture), nil
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	// Totals come from the summary only; history rows must not move them.
	intlCreditClose(t, snap.Remain, 913.50000012)
	intlCreditClose(t, snap.Size, 1000)
	intlCreditClose(t, snap.Used, 86.49999988)
	// 2 slice packages, and the duplicate history row is dropped.
	if len(snap.Packages) != 2 {
		t.Fatalf("duplicate history row appended: %+v", snap.Packages)
	}
}

func TestIntlCreditDefaultCodesAndLegacySpec(t *testing.T) {
	acc := intlCreditsAccount()
	tokens, _ := tokensOf(acc)
	for path, want := range map[string][]string{creditsPaidPath: creditPaidPackageCodes, creditsFreePath: creditFreePackageCodes} {
		spec := creditsSpec(acc, tokens, path, nil)
		var body struct{ PackageCodes []string }
		if err := json.Unmarshal(spec.Body, &body); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(body.PackageCodes, want) {
			t.Fatalf("fallback codes: %v", body.PackageCodes)
		}
	}
	if len(creditPaidPackageCodes) != 10 || len(creditFreePackageCodes) != 11 || creditPaidPackageCodes[9] != "TCACA_code_036_lupO5WgNdG" || creditFreePackageCodes[10] != "TCACA_code_030_BjSt89qTvr" {
		t.Fatal("defaults differ from INTL capture")
	}
	legacy := legacyCreditsSpec(acc, tokens)
	var body map[string]any
	_ = json.Unmarshal(legacy.Body, &body)
	if legacy.URL != billingBase+pathBillingUse || len(body) != 4 || body["ProductCode"] != "p_tcaca" || body["PageSize"] != float64(100) {
		t.Fatalf("legacy request: %s %s", legacy.URL, legacy.Body)
	}
	if string(summaryCreditsSpec(acc, tokens).Body) != "{}" {
		t.Fatal("summary spec must be empty object")
	}
}

// toAnyList converts a code list to the []any shape a decoded JSON body holds.
func toAnyList(codes []string) []any {
	out := make([]any, len(codes))
	for i, c := range codes {
		out[i] = c
	}
	return out
}

func TestIntlCreditResponseValidation(t *testing.T) {
	invalid := []string{`null`, `[]`, `{}`, `{"code":1,"data":{"Packages":[],"Accounts":[]}}`, `{"code":"0","data":{"Packages":[],"Accounts":[]}}`, `{"code":0}`, `{"code":0,"data":null}`, `{"code":0,"data":{}}`, `{"code":0,"data":{"Packages":{},"Accounts":{}}}`, `{"code":0,"data":{"Packages":null,"Accounts":null}}`, `{"code":0,"data":{"Packages":[null],"Accounts":[null]}}`, `{"code":0,"data":{"Packages":[{}],"Accounts":[{}]}}`, `{"code":0,"data":{"Packages":[{"PackageCode":"x"}],"Accounts":[{"PackageCode":"x"}]}}`}
	for _, raw := range invalid {
		if _, err := parseSummaryCredits([]byte(raw)); err == nil {
			t.Fatalf("summary accepted invalid response: %s", raw)
		}
		if _, err := parseResourcePackages([]byte(raw)); err == nil {
			t.Fatalf("detail accepted invalid response: %s", raw)
		}
	}
	for _, raw := range []string{`{"code":0,"data":{"Packages":[]}}`, `{"code":0,"data":{"CreditGroups":[]}}`} {
		snap, err := parseSummaryCredits([]byte(raw))
		if err != nil || snap == nil || snap.Remain != 0 {
			t.Fatalf("empty summary: %v %v", snap, err)
		}
	}
	packages, err := parseResourcePackages([]byte(intlCreditPaidFixture))
	if err != nil || packages == nil || len(packages) != 0 {
		t.Fatalf("empty detail: %v %v", packages, err)
	}
	// A legitimate empty source suppresses fallback even when both other sources fail.
	calls := 0
	snap, err := (Core{}).FetchCredits(intlCreditsAccount(), func(spec *engine.RequestSpec) ([]byte, error) {
		calls++
		if strings.HasSuffix(spec.URL, creditsPaidPath) {
			return []byte(intlCreditPaidFixture), nil
		}
		if strings.Contains(string(spec.Body), `"Status":[2,3]`) {
			return []byte(intlCreditExpiredFixture), nil
		}
		return nil, errors.New("offline")
	})
	if err != nil || calls != 5 || snap == nil || snap.HasBalance() {
		t.Fatalf("empty paid list and historical packages cannot confirm zero or trigger fallback: calls=%d snap=%+v err=%v", calls, snap, err)
	}
}

func TestIntlEmptySummaryBalance(t *testing.T) {
	for _, tc := range []struct {
		name      string
		total     string
		remain    float64
		confirmed bool
	}{
		{"zero number", "0", 0, true},
		{"zero string", `"0.00"`, 0, true},
		{"positive total", `"32.125"`, 32.125, false},
		{"null", "null", 0, false},
		{"empty", `""`, 0, false},
		{"malformed", `"0 credits"`, 0, false},
		{"non-finite", `"NaN"`, 0, false},
		{"boolean", "false", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := `{"code":0,"data":{"Packages":[],"CreditGroups":[],"TotalCredits":` + tc.total + `}}`
			snap, err := parseSummaryCredits([]byte(raw))
			if err != nil || snap == nil || snap.ConfirmedZero != tc.confirmed || snap.Remain != tc.remain || snap.Size != tc.remain || snap.ServerTotal != tc.remain {
				t.Fatalf("summary balance = %+v, err=%v", snap, err)
			}
		})
	}
}

func TestIntlEmptySummaryUsesCurrentPackagesOnce(t *testing.T) {
	snap, err := (Core{}).FetchCredits(intlCreditsAccount(), func(spec *engine.RequestSpec) ([]byte, error) {
		switch {
		case strings.HasSuffix(spec.URL, creditsSummaryPath):
			return []byte(`{"code":0,"data":{"Packages":[],"SubscriptionPackageName":"免费版"}}`), nil
		case strings.HasSuffix(spec.URL, creditsPaidPath):
			return []byte(intlCreditPaidFixture), nil
		case strings.Contains(string(spec.Body), `"Status":[2,3]`):
			return []byte(`{"code":0,"data":{"Accounts":[{"PackageName":"ended","CapacitySize":12,"CapacityUsed":12,"Status":2}]}}`), nil
		default:
			// Both the daily slice and valid-period queries return this grant.
			return []byte(`{"code":0,"data":{"Accounts":[{"PackageName":"grant","CapacitySize":25,"CapacityRemain":20,"Status":0}]}}`), nil
		}
	})
	if err != nil || snap == nil || snap.ConfirmedZero || snap.Remain != 20 || snap.Size != 25 || snap.Used != 5 || snap.PlanName != "免费版" || len(snap.Packages) != 2 {
		t.Fatalf("current package balance = %+v, err=%v", snap, err)
	}
}

func TestIntlCreditSliceAndCycleFields(t *testing.T) {
	raw := `{"code":0,"data":{"Accounts":[{"CapacityType":4,"PackageName":"slice","CycleCapacitySize":999,"CycleCapacityRemain":888,"CycleStartTime":"2030-01-01 00:00:00","CycleEndTime":"2030-02-01 00:00:00","SlicePeriodUsageDetails":[{"SlicePeriodCapacitySize":9,"SlicePeriodCapacityRemain":8,"SlicePeriodCapacitySizePrecise":"100","SlicePeriodCapacityRemainPrecise":"75.125","SlicePeriodStartTime":"2030-01-02 00:00:00","SlicePeriodEndTime":"2030-01-02 23:59:59"}],"AccountAttributes":[{"Key":"grantReason","Value":"daily allowance"},{"Key":"grantSource","Value":"daily_checkin"}]},{"CapacityType":4,"PackageName":"fallback","CycleCapacitySizePrecise":"50","CycleCapacityRemainPrecise":"40","CycleStartTime":"2030-01-01 00:00:00","CycleEndTime":"2030-01-08 00:00:00"},{"PackageName":"expired","CapacitySize":1,"CapacityRemain":0,"CapacityUsed":1,"DeductionStartTime":1609459200000,"DeductionEndTime":1610064000000}]}}`
	packages, err := parseResourcePackages([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	p := packages[0]
	intlCreditClose(t, p.Remain, 75.125)
	intlCreditClose(t, p.Size, 100)
	intlCreditClose(t, p.Used, 24.875)
	if p.Name != "daily allowance" || p.GrantSource != "daily_checkin" || p.CycleStart != "2030-01-02 00:00:00" || p.CycleEnd != "2030-01-02 23:59:59" || p.TotalDays != 1 || p.Expired {
		t.Fatalf("slice fields: %+v", p)
	}
	if packages[1].Remain != 40 || packages[1].Size != 50 || packages[1].TotalDays != 7 {
		t.Fatalf("slice without details: %+v", packages[1])
	}
	if !packages[2].Expired || packages[2].TotalDays != 7 || packages[2].CycleStart != "2021-01-01 08:00:00" {
		t.Fatalf("timestamp fallback: %+v", packages[2])
	}
}

// The capture contains 28 rows with Status=3 whose ExpiredTime is already past
// while CycleEndTime is still in the future. Status is the authoritative
// liveness flag, so a CycleEnd-only test would wrongly report them as active.
func TestIntlCreditStatusOverridesCycleEnd(t *testing.T) {
	raw := `{"code":0,"data":{"Accounts":[
		{"PackageCode":"a","CycleCapacitySize":30,"CycleCapacityRemain":0,"CycleCapacityUsed":30,"Status":3,"CycleStartTime":"2026-11-11 06:33:59","CycleEndTime":"2099-12-11 06:33:58"},
		{"PackageCode":"b","CycleCapacitySize":30,"CycleCapacityRemain":30,"CycleCapacityUsed":0,"Status":0,"CycleStartTime":"2026-12-10 00:00:00","CycleEndTime":"2099-12-10 23:59:59"},
		{"PackageCode":"c","CycleCapacitySize":30,"CycleCapacityRemain":0,"CycleCapacityUsed":30,"Status":2,"CycleStartTime":"2026-11-03 09:23:22","CycleEndTime":"2099-11-17 09:23:21"}
	]}}`
	packages, err := parseResourcePackages([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if !packages[0].Expired || !packages[2].Expired {
		t.Errorf("Status 2/3 must be expired: %+v %+v", packages[0], packages[2])
	}
	if packages[1].Expired {
		t.Errorf("Status 0 with a future cycle must stay active: %+v", packages[1])
	}
}

func TestIntlCreditSummaryGroupsAndFrozen(t *testing.T) {
	for _, key := range []string{"Packages", "CreditGroups"} {
		raw := `{"code":0,"data":{"` + key + `":[{"CycleTotalCapacity":"100","CycleRemainCapacity":"70","CycleUsedCapacity":"20","CycleFrozenCapacity":"10"}],"TotalCredits":"70","SubscriptionPackageName":"Pro","IsPaidUser":true}}`
		snap, err := parseSummaryCredits([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		if snap.Remain != 70 || snap.Size != 100 || snap.Used != 30 || snap.Frozen != 10 || snap.ServerTotal != 70 || !snap.PlanPaid || snap.PlanName != "Pro" {
			t.Fatalf("summary %s: %+v", key, snap)
		}
	}
}
