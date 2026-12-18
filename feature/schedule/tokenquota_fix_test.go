package schedule

import (
	"testing"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// The Token 限额 UI stores per-model caps under model_limits keyed by the base
// model id; hosts may report the model with a thinking suffix ("m(high)") or a
// different case. The gate must normalize before matching, otherwise a saved
// 200M model limit is never found and appears to do nothing.
func TestQuotaModelNameNormalizesThinkingSuffix(t *testing.T) {
	cases := map[string]string{
		"deepseek-v4.1-flash":       "deepseek-v4.1-flash",
		"deepseek-v4.1-flash(high)": "deepseek-v4.1-flash",
		"DeepSeek-V4.1-Flash(max)":  "DeepSeek-V4.1-Flash",
		"  glm-5.3  ":               "glm-5.3",
		"":                          "unknown",
		"model-with-(paren)-inside": "model-with-(paren)-inside",
	}
	for in, want := range cases {
		if got := quotaModelName(in); got != want {
			t.Errorf("quotaModelName(%q)=%q want %q", in, got, want)
		}
	}
}

func TestModelLimitForMatchesCaseInsensitively(t *testing.T) {
	q := &tokenQuotaConfig{ModelLimits: map[string]int64{"deepseek-v4.1-flash": 200000000}}
	if limit, key := modelLimitFor(q, "DeepSeek-V4.1-Flash"); limit != 200000000 || key != "deepseek-v4.1-flash" {
		t.Errorf("limit/key = %d/%q want 200000000/deepseek-v4.1-flash", limit, key)
	}
	if limit, _ := modelLimitFor(q, "other-model"); limit != 0 {
		t.Errorf("unexpected limit %d for unconfigured model", limit)
	}
}

// The configured per-model cap must appear in the GET view even before any
// usage exists; earlier the view only emitted models already in q.Models, so a
// freshly saved cap rendered as 0 / "未限制".
func TestQuotaViewShowsConfiguredModelLimitsWithoutUsage(t *testing.T) {
	q := &tokenQuotaConfig{
		Enabled:     true,
		LimitTokens: 0,
		Period:      "total",
		ModelLimits: map[string]int64{"deepseek-v4.1-flash": 200000000},
		Models:      map[string]*tokenCounters{},
	}
	v := q.view()
	mu, _ := v["model_usage"].([]any)
	if len(mu) != 1 {
		t.Fatalf("model_usage = %v want one configured model", mu)
	}
	row, _ := mu[0].(map[string]any)
	if row["model"] != "deepseek-v4.1-flash" || row["limit_tokens"] != int64(200000000) || row["limit"] != int64(200000000) {
		t.Errorf("model_usage row = %v", row)
	}
	models, _ := v["models"].(map[string]any)
	if _, ok := models["deepseek-v4.1-flash"]; !ok {
		t.Errorf("models missing configured model: %v", models)
	}
}

// The UI offers "total (permanent cumulative)"; periodElapsed treated every
// non-daily/weekly period as monthly, so a total quota reset each month.
func TestPeriodElapsedTotalNeverResets(t *testing.T) {
	old := time.Now().AddDate(-1, -3, 0).Unix()
	if periodElapsed("total", old) {
		t.Error("total period must be permanent (no reset)")
	}
	if !periodElapsed("monthly", old) {
		t.Error("monthly period must reset after months")
	}
	start := time.Now().Unix()
	if periodElapsed("daily", start) {
		t.Error("daily period must not reset within same day")
	}
	if !periodElapsed("weekly", old) {
		t.Error("weekly period must reset after a week")
	}
}

// The quota period filters usage — a daily 200M limit must count ONLY today's
// CST usage, not the lifetime accumulated total. Usage is recorded into
// per-period window buckets while the lifetime counters are retained.
func TestQuotaPeriodWindowFiltersUsage(t *testing.T) {
	now := shared.NowCST()
	yesterday := now.AddDate(0, 0, -1)
	today := now
	q := &tokenQuotaConfig{Enabled: true, LimitTokens: 200_000_000, Period: "daily"}
	q.ensureMaps()
	// Record two requests: one yesterday and one today, same model.
	quotaAddToBuckets(q, yesterday, 150_000_000, 100_000_000, 50_000_000, 0, "deepseek-v4.1-flash")
	quotaAddToBuckets(q, today, 60_000_000, 40_000_000, 20_000_000, 0, "deepseek-v4.1-flash")
	q.UsedTokens = 210_000_000 // lifetime cumulative exceeds the daily limit

	view := q.view()
	if got := view["used_tokens"]; got != int64(60_000_000) {
		t.Fatalf("daily used_tokens=%v want today's 60,000,000 (not lifetime 210M)", got)
	}
	if got := view["remaining"]; got != int64(140_000_000) {
		t.Fatalf("daily remaining=%v want 140,000,000", got)
	}
	if got := view["cumulative_tokens"]; got != int64(210_000_000) {
		t.Fatalf("cumulative_tokens=%v want 210,000,000 preserved", got)
	}
	// Daily limit should NOT be exceeded by yesterday's usage: today is 60M < 200M.
	if quotaLimitExceededForTest(q, today) {
		t.Fatal("daily quota must not exceed from yesterday's accumulated usage")
	}
	// Monthly window sees both days (210M).
	q.Period = "monthly"
	if got := q.view()["used_tokens"]; got != int64(210_000_000) {
		t.Fatalf("monthly used_tokens=%v want 210,000,000", got)
	}
	if !quotaLimitExceededForTest(q, today) {
		t.Fatal("monthly quota should exceed at 210M > 200M")
	}
	// Total is lifetime cumulative too.
	q.Period = "total"
	if got := q.view()["used_tokens"]; got != int64(210_000_000) {
		t.Fatalf("total used_tokens=%v want 210,000,000", got)
	}
}

// quotaBucketModel selection must be case-insensitive and the model row must
// reflect the same period window as the account total.
func TestQuotaPeriodWindowPerModel(t *testing.T) {
	now := shared.NowCST()
	q := &tokenQuotaConfig{
		Enabled:     true,
		LimitTokens: 0,
		Period:      "daily",
		ModelLimits: map[string]int64{"deepseek-v4.1-flash": 200_000_000},
	}
	q.ensureMaps()
	quotaAddToBuckets(q, now, 5_000, 3_000, 2_000, 0, "deepseek-v4.1-flash")
	view := q.view()
	mu, _ := view["model_usage"].([]any)
	if len(mu) != 1 {
		t.Fatalf("model_usage=%v want one row", mu)
	}
	row, _ := mu[0].(map[string]any)
	if row["used_tokens"] != int64(5_000) || row["limit_tokens"] != int64(200_000_000) || row["total_tokens"] != int64(5_000) {
		t.Fatalf("model_usage row=%v", row)
	}
}

func quotaLimitExceededForTest(q *tokenQuotaConfig, now time.Time) bool {
	if q == nil || !q.Enabled || q.LimitTokens <= 0 {
		return false
	}
	return quotaBucket(q, now).UsedTokens >= q.LimitTokens
}

// parseQuotaTimestamp must accept the Go time.Time RFC3339 JSON form and
// reject empty/invalid values (so usage falls back to receipt time).
func TestParseQuotaTimestamp(t *testing.T) {
	ts, ok := parseQuotaTimestamp("2026-12-18T10:00:00.123456789+08:00")
	if !ok || ts.Year() != 2026 || ts.Month() != 12 || ts.Day() != 18 {
		t.Fatalf("parse RFC3339 = %v ok=%v", ts, ok)
	}
	if _, ok := parseQuotaTimestamp(""); ok {
		t.Fatal("empty must be invalid")
	}
	if _, ok := parseQuotaTimestamp("not-a-time"); ok {
		t.Fatal("garbage must be invalid")
	}
}
