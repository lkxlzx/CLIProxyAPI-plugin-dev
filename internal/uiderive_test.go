package internal

import (
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
)

func TestAccountUIDerivesStatusAndQuota(t *testing.T) {
	view := map[string]any{
		"disabled":              false,
		"status":                "active",
		"latest_request_status": "success",
		"credits": map[string]any{
			"remain": 2688.91, "used": 90.09, "size": 2779.0,
			"remain_percent": 96.0, "usedPercent": 3.0,
			"packages": []any{},
		},
	}
	ui := AccountUI(view)
	if ui["effective_status"] != "active" || ui["status_text"] != "可用" {
		t.Fatalf("status = %v/%v", ui["effective_status"], ui["status_text"])
	}
	if ui["quota_risk"] != false || ui["quota_low"] != false {
		t.Fatalf("risk/low = %v/%v", ui["quota_risk"], ui["quota_low"])
	}
	if ui["progress_class"] != "" {
		t.Errorf("progress_class = %v want empty (96%% are healthy)", ui["progress_class"])
	}
	if ui["progress_width"] != 96.0 {
		t.Errorf("progress_width = %v want 96", ui["progress_width"])
	}
}

func TestAccountUIErrorStatus(t *testing.T) {
	view := map[string]any{
		"disabled":              false,
		"latest_request_status": "error",
		"credits":               map[string]any{"remain": 0.0, "size": 100.0, "remain_percent": 0.0, "packages": []any{}},
	}
	ui := AccountUI(view)
	if ui["effective_status"] != "error" || ui["status_text"] != "异常" {
		t.Fatalf("expected error status, got %v/%v", ui["effective_status"], ui["status_text"])
	}
	if ui["quota_risk"] != true {
		t.Errorf("quota_risk should be true")
	}
	if ui["progress_class"] != "danger" {
		t.Errorf("progress_class = %v want danger", ui["progress_class"])
	}
	if ui["status_class"] != "badge-error" {
		t.Errorf("status_class = %v", ui["status_class"])
	}
}

func TestExpirySummaryBuckets(t *testing.T) {
	credits := map[string]any{
		"remain": 100.0,
		"packages": []any{
			map[string]any{"remain": 50.0, "days": 2.0, "expired": false},
			map[string]any{"remain": 30.0, "days": 10.0, "expired": false},
			map[string]any{"remain": 20.0, "days": 25.0, "expired": false},
		},
	}
	exp := ExpirySummary(credits)
	if exp["bucket_3"] != 50.0 {
		t.Errorf("bucket_3 = %v want 50", exp["bucket_3"])
	}
	if exp["bucket_7"] != 50.0 {
		t.Errorf("bucket_7 = %v want 50", exp["bucket_7"])
	}
	if exp["bucket_15"] != 80.0 {
		t.Errorf("bucket_15 = %v want 80", exp["bucket_15"])
	}
	if exp["total"] != 80.0 {
		t.Errorf("total = %v want 80", exp["total"])
	}
	if exp["tightest_days"] != 3 {
		t.Errorf("tightest_days = %v want 3", exp["tightest_days"])
	}
	if exp["nearest_days"] != 2.0 {
		t.Errorf("nearest_days = %v want 2", exp["nearest_days"])
	}
}

func TestPackageViewExpiryDerivation(t *testing.T) {
	expired := PackageView(core.CreditPackage{Name: "x", Remain: 5, Size: 10, Days: -2, Expired: true})
	if expired["expiry_label"] != "已过期" || expired["status_cls"] != "danger" {
		t.Errorf("expired label = %v/%v", expired["expiry_label"], expired["status_cls"])
	}
	soon := PackageView(core.CreditPackage{Name: "y", Remain: 5, Size: 10, Days: 3})
	if soon["expiry_label"] != "3 天后到期" || soon["status_cls"] != "danger" {
		t.Errorf("soon label = %v/%v", soon["expiry_label"], soon["status_cls"])
	}
	far := PackageView(core.CreditPackage{Name: "z", Remain: 5, Size: 10, Days: 20})
	if far["status_cls"] != "ok" {
		t.Errorf("far status_cls = %v want ok", far["status_cls"])
	}
	if far["expiry_label"] != "20 天后到期" {
		t.Errorf("far expiry_label = %v", far["expiry_label"])
	}
}

func TestSumUIDashboardAggregates(t *testing.T) {
	views := []map[string]any{
		{
			"region": "cn", "disabled": false,
			"status": "active", "latest_request_status": "success",
			"credits":        map[string]any{"remain": 2688.91, "used": 90.09, "size": 2779.0, "remain_percent": 96.0, "packages": []any{}},
			"today_consumed": 5.0,
			"ui":             map[string]any{"effective_status": "active", "quota_risk": false, "quota_low": false, "credits_remain": 2688.91, "requests": 3.0, "priority_band": map[string]any{"key": "20"}},
		},
		{
			"region": "intl", "disabled": false,
			"status": "active", "latest_request_status": "error",
			"credits": map[string]any{"remain": 0.0, "used": 0.0, "size": 0.0, "remain_percent": 0.0, "packages": []any{}},
			"ui":      map[string]any{"effective_status": "error", "quota_risk": true, "quota_low": false, "credits_remain": 0.0, "requests": 2.0, "priority_band": map[string]any{"key": "0"}},
		},
	}
	sum := SumUI(views)
	if sum["account_count"] != 2 || sum["cn_count"] != 1 || sum["intl_count"] != 1 {
		t.Fatalf("counts = %v/%v/%v", sum["account_count"], sum["cn_count"], sum["intl_count"])
	}
	if sum["healthy"] != 1 || sum["attention"] != 1 || sum["low_quota"] != 1 {
		t.Fatalf("health = %v/%v/%v", sum["healthy"], sum["attention"], sum["low_quota"])
	}
	if sum["sched_active"] != 1 || sum["sched_requests"] != int64(5) {
		t.Fatalf("sched = %v/%v", sum["sched_active"], sum["sched_requests"])
	}
	bc, _ := sum["sched_band_counts"].(map[string]int)
	if bc["20"] != 1 || bc["0"] != 1 {
		t.Errorf("band counts = %v", bc)
	}
}

func TestStatusUIResolvesLastStatus(t *testing.T) {
	it := map[string]any{
		"disabled":    false,
		"status":      "active",
		"last_status": "error",
	}
	ui := StatusUI(it)
	if ui["effective_status"] != "error" {
		t.Fatalf("effective_status = %v want error (from last_status)", ui["effective_status"])
	}
	if ui["status_text"] != "异常" {
		t.Errorf("status_text = %v", ui["status_text"])
	}
}

func TestSumUIUsesActivityHooks(t *testing.T) {
	oldAuto, oldTodo := AutoClaimEnabledCountFunc, GrowthTodoCountFunc
	AutoClaimEnabledCountFunc = func(activeAuthIndexes []string) int { return 3 }
	GrowthTodoCountFunc = func() int { return 5 }
	defer func() { AutoClaimEnabledCountFunc, GrowthTodoCountFunc = oldAuto, oldTodo }()

	sum := SumUI(nil)
	if sum["auto_on"] != 3 {
		t.Errorf("auto_on = %v want 3", sum["auto_on"])
	}
	if sum["todo"] != 5 {
		t.Errorf("todo = %v want 5", sum["todo"])
	}
}

func TestSchedExpiryAndDaysLabels(t *testing.T) {
	exp := ExpirySummary(map[string]any{
		"packages": []any{
			map[string]any{"remain": 10.0, "days": 2.0, "expired": false},
		},
	})
	if got := schedExpiryLabel(exp); got != "2天后到期" {
		t.Errorf("schedExpiryLabel = %q want 2天后到期", got)
	}
	dl := schedDaysText(exp["nearest_days"], exp["nearest_known"])
	if dl["cls"] != "badge-error" || dl["text"] != "2.0 天" {
		t.Errorf("days_label = %v", dl)
	}
}

// creditSnapshotView stores packages as []map[string]any, not []any; expiry
// aggregates must still see them (regression: they used to be silently zero).
func TestExpirySummaryHandlesMapSlice(t *testing.T) {
	credits := map[string]any{
		"remain": 100.0,
		"packages": []map[string]any{
			{"remain": 50.0, "days": 2.0, "expired": false},
			{"remain": 30.0, "days": 10.0, "expired": false},
		},
	}
	exp := ExpirySummary(credits)
	if exp["bucket_3"] != 50.0 || exp["bucket_15"] != 80.0 || exp["total"] != 80.0 {
		t.Fatalf("expiry summary with []map packages = %v", exp)
	}
	if got := todayExpiringCredits(map[string]any{
		"packages": []map[string]any{{"remain": 7.0, "days": 0.0, "expired": false}},
	}); got != 7.0 {
		t.Fatalf("todayExpiringCredits with []map packages = %v, want 7", got)
	}
}

func TestSumUIAutoClaimOnlyActives(t *testing.T) {
	var gotIdx []string
	oldAuto, oldTodo := AutoClaimEnabledCountFunc, GrowthTodoCountFunc
	AutoClaimEnabledCountFunc = func(activeAuthIndexes []string) int {
		gotIdx = activeAuthIndexes
		return len(activeAuthIndexes)
	}
	GrowthTodoCountFunc = nil
	defer func() { AutoClaimEnabledCountFunc, GrowthTodoCountFunc = oldAuto, oldTodo }()

	views := []map[string]any{
		{"auth_index": "a1", "disabled": false, "ui": map[string]any{"effective_status": "active"}},
		{"auth_index": "a2", "disabled": true, "ui": map[string]any{"effective_status": "disabled"}},
	}
	sum := SumUI(views)
	if len(gotIdx) != 1 || gotIdx[0] != "a1" {
		t.Fatalf("active auth indexes = %v, want [a1]", gotIdx)
	}
	if sum["auto_on"] != 1 {
		t.Errorf("auto_on = %v want 1", sum["auto_on"])
	}
}
