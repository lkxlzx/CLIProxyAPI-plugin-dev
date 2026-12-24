package schedule

import (
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

func TestQuotaEffectiveRemainingMinAndUnlimited(t *testing.T) {
	now := shared.NowCST()
	// Account limit 100, A used 60, B used 30 => shared remaining 10.
	// A model limit 65 with A used 60 => model remaining 5. Effective A = 5.
	// B has no model limit => effective B = shared 10.
	q := &tokenQuotaConfig{
		Enabled: true, LimitTokens: 100, Period: "daily",
		ModelLimits: map[string]int64{"A": 65},
	}
	q.ensureMaps()
	quotaAddToBuckets(q, now, 60, 0, 0, 0, "A")
	quotaAddToBuckets(q, now, 30, 0, 0, 0, "B")
	bucket := quotaBucket(q, now)
	a := quotaEffectiveRemaining(q, bucket, "A")
	if a.Remaining != 5 || a.Unlimited || !a.Known || a.LimitSource != "both" {
		t.Fatalf("A effective = %+v", a)
	}
	if a.AccountRemaining != 10 || a.ModelRemaining != 5 {
		t.Fatalf("A parts = %+v", a)
	}
	b := quotaEffectiveRemaining(q, bucket, "B")
	if b.Remaining != 10 || b.LimitSource != "account" {
		t.Fatalf("B effective = %+v", b)
	}
}

func TestQuotaEffectiveRemainingOverLimitClampsZero(t *testing.T) {
	now := shared.NowCST()
	q := &tokenQuotaConfig{Enabled: true, LimitTokens: 100, Period: "daily", ModelLimits: map[string]int64{"A": 50}}
	q.ensureMaps()
	quotaAddToBuckets(q, now, 70, 0, 0, 0, "A")
	bucket := quotaBucket(q, now)
	a := quotaEffectiveRemaining(q, bucket, "A")
	if a.Remaining != 0 || a.AccountRemaining != 30 || a.ModelRemaining != 0 {
		t.Fatalf("over-limit effective = %+v", a)
	}
}

func TestQuotaEffectiveRemainingUnlimitedAndUnknown(t *testing.T) {
	q := &tokenQuotaConfig{Enabled: true, LimitTokens: 0, Period: "daily"}
	q.ensureMaps()
	bucket := quotaBucket(q, shared.NowCST())
	eff := quotaEffectiveRemaining(q, bucket, "anything")
	if !eff.Unlimited || eff.Remaining != -1 || !eff.Known || eff.LimitSource != "unlimited" {
		t.Fatalf("unlimited effective = %+v", eff)
	}
	unknown := quotaEffectiveRemaining(nil, bucket, "anything")
	if unknown.Known {
		t.Fatalf("nil quota must be unknown, got %+v", unknown)
	}
}

func TestQuotaViewEmitsEffectiveRemainingForModels(t *testing.T) {
	now := shared.NowCST()
	q := &tokenQuotaConfig{Enabled: true, LimitTokens: 100, Period: "daily", ModelLimits: map[string]int64{"A": 65}}
	q.ensureMaps()
	quotaAddToBuckets(q, now, 60, 0, 0, 0, "A")
	quotaAddToBuckets(q, now, 30, 0, 0, 0, "B")
	view := q.view()
	if view["effective_remaining"] != int64(10) || view["effective_known"] != true {
		t.Fatalf("view effective fields = %+v", view)
	}
	mu, _ := view["model_usage"].([]any)
	byModel := map[string]map[string]any{}
	for _, raw := range mu {
		row, _ := raw.(map[string]any)
		if row != nil {
			byModel[shared.Str(row["model"])] = row
		}
	}
	if row := byModel["A"]; row == nil || row["effective_remaining"] != int64(5) {
		t.Fatalf("A row effective = %+v", row)
	}
	if row := byModel["B"]; row == nil || row["effective_remaining"] != int64(10) {
		t.Fatalf("B row effective = %+v", row)
	}
}

func TestQuotaStatusKeyWarnMatchesText(t *testing.T) {
	if got := quotaStatusKey(80, 100); got != "warn" {
		t.Fatalf("80%% status key = %q want warn", got)
	}
	if got := quotaStatusKey(100, 100); got != "exhausted" {
		t.Fatalf("100%% status key = %q want exhausted", got)
	}
	if got := quotaStatusKey(10, 100); got != "ok" {
		t.Fatalf("10%% status key = %q want ok", got)
	}
}
