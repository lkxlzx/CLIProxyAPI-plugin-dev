package internal

import "testing"

func TestSummaryDoesNotTotalIncompleteConsumption(t *testing.T) {
	sum := SumUI([]map[string]any{
		{"region": "cn", "today_consumed": 4.0},
		{"region": "cn", "today_consumed_status": "partial", "today_consumed_partial": 2.0},
		{"region": "intl", "today_consumed_status": "unknown"},
		{"region": "codearts", "today_consumed": 0.0, "today_consumed_status": "local"},
		{"region": "codearts", "disabled": true},
	})
	if sum["cn_consume"] != nil || sum["cn_consume_status"] != "partial" || sum["intl_consume"] != nil || sum["intl_consume_status"] != "unknown" || sum["codearts_consume"] != 0.0 {
		t.Fatalf("summary=%v", sum)
	}
}
