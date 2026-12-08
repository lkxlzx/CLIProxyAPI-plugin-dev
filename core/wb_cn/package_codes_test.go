package wb_cn

// package_codes_test.go: regression guard for the 2026-12-08 finding that the
// package detail endpoints filter by PackageCodes. The client's fixed twelve
// codes do not include account-specific ones (TCACA_code_007_*, _030_*), so a
// live account returned 1 package out of the 3 its summary reported.

import (
	"encoding/json"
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

	custom := []string{"TCACA_code_007_nzdH5h4Nl0", "TCACA_code_030_BjSt89qTvr"}
	spec := creditsSpecWithCodes(acc, credTokens{AccessToken: "t"}, creditsFreePath, nil, custom)
	var body struct {
		PackageCodes []string `json:"PackageCodes"`
	}
	if err := json.Unmarshal(spec.Body, &body); err != nil {
		t.Fatalf("body: %v", err)
	}
	if len(body.PackageCodes) != 2 || body.PackageCodes[0] != custom[0] {
		t.Errorf("PackageCodes = %v, want %v", body.PackageCodes, custom)
	}

	// Empty -> fall back to the built-in list (server rejects a missing array).
	spec2 := creditsSpecWithCodes(acc, credTokens{AccessToken: "t"}, creditsFreePath, nil, nil)
	var body2 struct {
		PackageCodes []string `json:"PackageCodes"`
	}
	json.Unmarshal(spec2.Body, &body2)
	if len(body2.PackageCodes) != len(creditPackageCodes) {
		t.Errorf("fallback codes = %d, want %d", len(body2.PackageCodes), len(creditPackageCodes))
	}
	_ = c
}
