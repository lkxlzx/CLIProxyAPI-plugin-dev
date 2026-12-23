package wb_cn

// credits_official_test.go: pins the formulas and field choices to what the
// shipped desktop client actually does (renderer/assets/
// SubscriptionUsagePanel-*.js, common-BLmDe5ma.js), not to what looked
// plausible from the wire format alone.

import (
	"encoding/json"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
)

// TestFinalizeMirrorsOfficialPercent pins the two percentages to the official
// implementations:
//
//	calcRemainPercent(total,left) = floor(left/total*100)   // "剩余{percent}%"
//	calcUsedPercent(total,used)   = round(used/total*100)   // progress bar
func TestFinalizeMirrorsOfficialPercent(t *testing.T) {
	cases := []struct {
		remain, used, size float64
		wantRemain         float64
		wantUsed           float64
	}{
		{remain: 1778.79, used: 4.21, size: 1783, wantRemain: 99, wantUsed: 0},
		{remain: 500, used: 500, size: 1000, wantRemain: 50, wantUsed: 50},
		{remain: 0, used: 7, size: 7, wantRemain: 0, wantUsed: 100},
		{remain: 3, used: 0, size: 7, wantRemain: 42, wantUsed: 0},
		{remain: 999, used: 1, size: 1000, wantRemain: 99, wantUsed: 0},
	}
	for _, c := range cases {
		snap := core.CreditSnapshot{Remain: c.remain, Used: c.used, Size: c.size}
		snap.Finalize()
		if snap.Percent != c.wantRemain {
			t.Errorf("remain pct %v/%v = %v, want %v (floor)", c.remain, c.size, snap.Percent, c.wantRemain)
		}
		if snap.UsedPercent != c.wantUsed {
			t.Errorf("used pct %v/%v = %v, want %v (round)", c.used, c.size, snap.UsedPercent, c.wantUsed)
		}
	}
}

// TestApplySummaryDerivesUsedLikeOfficial verifies we sum Total-Remain, which is
// exactly resolveResourceCapacity()'s `used = max(0, total - left)`. The server
// also ships CycleUsedCapacity, but the official renderer never reads it.
func TestApplySummaryDerivesUsedLikeOfficial(t *testing.T) {
	s := &resourceSummary{
		Packages: []summaryPackage{
			{CycleTotal: 1783, CycleRemain: 1778.79, CycleUsed: 999}, // bogus Used must be ignored
			{CycleTotal: 500, CycleRemain: 500},
		},
	}
	snap := &core.CreditSnapshot{}
	applySummary(snap, s)
	if snap.Size != 2283 {
		t.Errorf("size = %v, want 2283", snap.Size)
	}
	if d := abs(snap.Remain - 2278.79); d > 1e-9 {
		t.Errorf("remain = %v, want 2278.79 (delta %v)", snap.Remain, d)
	}
	if d := abs(snap.Used - 4.21); d > 1e-6 {
		t.Errorf("used = %v, want 4.21 (Total-Remain, not CycleUsedCapacity); delta %v", snap.Used, d)
	}
}

// abs keeps the float comparisons above readable.
func abs(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

// TestGrantSourceClassification pins the welfare origins observed on the wire.
func TestGrantSourceClassification(t *testing.T) {
	welfare := []string{"daily_checkin", "daily_active_reward", "growth_travel", "lottery_draw",
		"growth_task_Sequential_Tasks_2", "GROWTH_TRAVEL"}
	paid := []string{"", "subscribe", "purchase", "plan_base"}

	for _, s := range welfare {
		if !IsWelfareGrantSource(s) {
			t.Errorf("%q should count as welfare", s)
		}
	}
	for _, s := range paid {
		if IsWelfareGrantSource(s) {
			t.Errorf("%q must not count as welfare", s)
		}
	}
}

// TestPackageCarriesGrantSourceAndCycle verifies the new package fields survive
// the free-packages parse path, using the real AccountAttributes shape.
func TestPackageCarriesGrantSourceAndCycle(t *testing.T) {
	body := `{"code":0,"data":{"Accounts":[{
		"CapacityType":1,"PackageCode":"TCACA_code_007_x",
		"CycleStartTime":"2026-12-02 14:41:38","CycleEndTime":"2026-12-09 14:41:37",
		"CycleCapacityRemainPrecise":"1.79","CycleCapacitySizePrecise":"6",
		"CycleCapacityUsedPrecise":"4.21",
		"AccountAttributes":[{"Key":"grantSource","Value":"growth_travel","Type":3},
		                     {"Key":"grantReason","Value":"成长计划奖励","Type":0}]}]}}`
	pkgs, err := parseResourcePackages([]byte(body))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(pkgs) != 1 {
		t.Fatalf("pkgs = %d", len(pkgs))
	}
	p := pkgs[0]
	if p.GrantSource != "growth_travel" {
		t.Errorf("grantSource = %q", p.GrantSource)
	}
	if p.CycleStart != "2026-12-02 14:41:38" {
		t.Errorf("cycleStart = %q", p.CycleStart)
	}
	if p.TotalDays != 7 {
		t.Errorf("totalDays = %d, want 7", p.TotalDays)
	}
	if p.Name != "成长计划奖励" {
		t.Errorf("name = %q, want the grantReason", p.Name)
	}
}

// TestPackageFieldsSerialise guards the UI contract: the panel reads lowercase
// camelCase keys, and a missing tag used to emit "GrantSource".
func TestPackageFieldsSerialise(t *testing.T) {
	p := core.CreditPackage{Name: "n", GrantSource: "daily_checkin", CycleStart: "s", TotalDays: 7}
	b, _ := json.Marshal(p)
	var m map[string]any
	json.Unmarshal(b, &m)
	for _, k := range []string{"grantSource", "cycleStart", "totalDays"} {
		if _, ok := m[k]; !ok {
			t.Errorf("missing json key %q in %s", k, b)
		}
	}
}
