package schedule

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

func TestQuotaRejectsInvalidCapsAndReturnsResetView(t *testing.T) {
	q := tokenQuotaConfig{Enabled: true, Period: "total", LimitTokens: 1000, UsedTokens: 900, ModelLimits: map[string]int64{"demo": 1000}, Models: map[string]*tokenCounters{"demo": {UsedTokens: 900, Requests: 2, InputTokens: 860, OutputTokens: 40}}}
	h := newQuotaHost(t, q)
	for _, fields := range []string{
		`"limit_tokens":-1`, `"limit_tokens":null`, `"limit_tokens":"1,000"`, `"limit_tokens":0.5`,
		`"limit_tokens":1000,"period":"other"`,
		`"limit_tokens":1000,"model_limits":null`,
		`"limit_tokens":1000,"model_limits":{"demo":null}`,
		`"limit_tokens":1000,"model_limits":{"demo":-2}`,
		`"limit_tokens":1000,"model_limits":{" ":500}`,
		`"limit_tokens":1000,"model_limits":{"demo":10,"demo":0}`,
		`"limit_tokens":1000,"model_limits":{"Demo":10,"demo":0}`,
	} {
		resp := HandleTokenQuotaSet([]byte(`{"auth_index":"idx","enabled":true,` + fields + `}`))
		if resp.StatusCode != 400 || h.saves != 0 {
			t.Fatalf("accepted invalid %s: %d, writes=%d", fields, resp.StatusCode, h.saves)
		}
	}
	r := HandleTokenQuotaReset([]byte(`{"auth_index":"idx"}`))
	var data struct{ Account map[string]any }
	if r.StatusCode != 200 || json.Unmarshal(r.Body, &data) != nil || h.saves != 1 {
		t.Fatalf("reset failed: %s", r.Body)
	}
	account := data.Account
	if account["used_percent"] != float64(0) || account["effective_remaining"] != float64(1000) {
		t.Fatalf("stale total: %v", account)
	}
	rows := account["model_usage"].([]any)
	row := rows[0].(map[string]any)
	for _, key := range []string{"requests", "input_tokens", "output_tokens", "used_tokens", "used_percent"} {
		if row[key] != float64(0) {
			t.Errorf("stale %s: %v", key, row)
		}
	}
	if row["effective_remaining"] != float64(1000) {
		t.Errorf("remaining: %v", row)
	}
	if r := HandleTokenQuotaSet([]byte(`{"auth_index":"idx","enabled":true,"limit_tokens":0,"model_limits":{}}`)); r.StatusCode != 200 {
		t.Fatalf("explicit zero rejected: %s", r.Body)
	}
}

func TestSchedulingGetRecoversUnreadableState(t *testing.T) {
	h := newQuotaHost(t, tokenQuotaConfig{})
	prev := SchedEnabled()
	oldUnknown := schedUnreadable.Load()
	defer func() {
		if prev {
			atomic.StoreInt32(&schedEnabledFlag, 1)
		} else {
			atomic.StoreInt32(&schedEnabledFlag, 0)
		}
		schedUnreadable.Store(oldUnknown)
	}()
	path := filepath.Join(h.dir, "workbuddy-sched.dat")
	atomic.StoreInt32(&schedEnabledFlag, 0)
	schedUnreadable.Store(true)
	for _, tc := range []struct {
		data             string
		unknown, enabled bool
	}{{"{", true, false}, {`{"enabled":true}`, false, true}} {
		if err := os.WriteFile(path, []byte(tc.data), 0600); err != nil {
			t.Fatal(err)
		}
		r := HandleSchedulingGet()
		var result struct{ Unknown, Enabled bool }
		if json.Unmarshal(r.Body, &result) != nil || result.Unknown != tc.unknown || result.Enabled != tc.enabled {
			t.Fatalf("GET after %q: %s (store=%s)", tc.data, r.Body, shared.StoreDirOverride())
		}
	}
}
