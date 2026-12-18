package wb_cn

// package_codes_test.go: regression guard for the 2026-12-08 finding that the
// package detail endpoints filter by PackageCodes. The client's fixed twelve
// codes do not include account-specific ones (TCACA_code_007_*, _030_*), so a
// live account returned 1 package out of the 3 its summary reported.

import (
	"encoding/json"
	"reflect"
	"testing"
)

// TestSummaryPackageCodes verifies we extract exactly the codes the account
// holds, de-duplicated and in order.
func TestSummaryPackageCodes(t *testing.T) {
	raw := `{"code":0,"msg":"OK","data":{"Packages":[
		{"PackageCode":"TCACA_code_007_nzdH5h4Nl0","CycleTotalCapacity":"1790","CycleRemainCapacity":"1770.28"},
		{"PackageCode":"TCACA_code_008_cfWoLwvjU4","CycleTotalCapacity":"500","CycleRemainCapacity":"500"},
		{"PackageCode":"TCACA_code_030_BjSt89qTvr","CycleTotalCapacity":"300","CycleRemainCapacity":"300"},
		{"PackageCode":"TCACA_code_007_nzdH5h4Nl0","CycleTotalCapacity":"10","CycleRemainCapacity":"10"}]}}`
	s, err := parseResourceSummary([]byte(raw))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	codes := s.packageCodes()
	if len(codes) != 3 {
		t.Fatalf("codes = %v, want 3 distinct", codes)
	}
	want := []string{"TCACA_code_007_nzdH5h4Nl0", "TCACA_code_008_cfWoLwvjU4", "TCACA_code_030_BjSt89qTvr"}
	for i, w := range want {
		if codes[i] != w {
			t.Errorf("codes[%d] = %q, want %q", i, codes[i], w)
		}
	}
}

// TestPackageSpecUsesGivenCodes proves the detail request carries the caller's
// codes, falling back to the built-in list only when empty.
func TestPackageSpecUsesGivenCodes(t *testing.T) {
	acc := caAcc()
	c := Core{}
	desktop := credTokens{AccessToken: "t", Product: prodWorkBuddy}

	custom := []string{"TCACA_code_007_nzdH5h4Nl0", "TCACA_code_030_BjSt89qTvr"}
	spec := creditsSpecWithCodes(acc, desktop, creditsFreePath, nil, custom)
	var body struct {
		PackageCodes []string `json:"PackageCodes"`
	}
	if err := json.Unmarshal(spec.Body, &body); err != nil {
		t.Fatalf("body: %v", err)
	}
	// The desktop free request always carries the captured eleven-code list; the
	// summary-derived list must not narrow it.
	if !reflect.DeepEqual(body.PackageCodes, wbDesktopFreePackageCodes) {
		t.Errorf("desktop PackageCodes = %v, want %v", body.PackageCodes, wbDesktopFreePackageCodes)
	}

	// Non-desktop package queries still honour the caller's list, and an empty
	// list falls back to the built-in one (the server rejects a missing array).
	ide := credTokens{AccessToken: "t", Product: prodIDE}
	spec2 := creditsSpecWithCodes(acc, ide, creditsFreePath, nil, custom)
	var body2 struct {
		PackageCodes []string `json:"PackageCodes"`
	}
	json.Unmarshal(spec2.Body, &body2)
	if !reflect.DeepEqual(body2.PackageCodes, custom) {
		t.Errorf("IDE PackageCodes = %v, want %v", body2.PackageCodes, custom)
	}
	spec3 := creditsSpecWithCodes(acc, ide, creditsFreePath, nil, nil)
	var body3 struct {
		PackageCodes []string `json:"PackageCodes"`
	}
	json.Unmarshal(spec3.Body, &body3)
	if len(body3.PackageCodes) != len(creditPackageCodes) {
		t.Errorf("fallback codes = %d, want %d", len(body3.PackageCodes), len(creditPackageCodes))
	}
	_ = c
}
