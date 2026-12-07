package schedule

import "testing"

func TestEstimateTokenQuotaRequest(t *testing.T) {
	body := []byte(`{"messages":[{"content":"hello world this is a test message for token estimation"}],"max_tokens":100}`)
	est := estimateTokenQuotaRequest(body)
	if est < 100 || est > 10000 {
		t.Errorf("estimate out of range: %d", est)
	}
	if got := estimateTokenQuotaRequest(nil); got != 8192 {
		t.Errorf("empty estimate=%d want 8192", got)
	}
}
