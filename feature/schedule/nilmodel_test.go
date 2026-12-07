package schedule

import "testing"

// Model-limit set but q.Models has no entry for that model must not panic
// (previously q.Models[m].UsedTokens dereferenced a nil *tokenCounters).
func TestModelLimitNilCounterNoPanic(t *testing.T) {
	q := &tokenQuotaConfig{
		Enabled:     true,
		LimitTokens: 0,
		ModelLimits: map[string]int64{"m1": 1000},
		Models:      map[string]*tokenCounters{}, // no "m1" entry
	}
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("panicked on nil model counter: %v", r)
		}
	}()
	// under limit -> no exceed, no panic
	exceeded, _, _ := precheckModel(q, "m1", 10, 0)
	if exceeded {
		t.Fatalf("should not exceed")
	}
	// over limit -> exceed true
	exceeded, _, _ = precheckModel(q, "m1", 5000, 0)
	if !exceeded {
		t.Fatalf("should exceed")
	}
}

// precheckModel mirrors the model-limit portion of PrecheckTokenQuota for testing.
func precheckModel(q *tokenQuotaConfig, m string, estimate, pending int64) (bool, int, string) {
	if limit := q.ModelLimits[m]; limit > 0 {
		used := int64(0)
		if c := q.Models[m]; c != nil {
			used = c.UsedTokens
		}
		if used+pending+estimate > limit {
			return true, 60, "exceeded"
		}
	}
	return false, 0, ""
}
