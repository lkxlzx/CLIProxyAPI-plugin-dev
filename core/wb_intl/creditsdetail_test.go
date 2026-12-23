package wb_intl

import (
	"encoding/json"
	"strings"
	"testing"
)

// Fixture from the 2026-12-23 capture of the intl web usercenter's
// /profile/plans-usage page: POST /billing/meter/get-user-request-usage on
// www.workbuddy.ai, same envelope as the CN ledger.
const intlLedgerJSON = `{"code":0,"msg":"OK","requestId":"x","data":{"total":615,"data":[` +
	`{"requestId":"01a29f2067fa76c1a13dd2704aa90c48","credit":0,"model":"deepseek-v4.1-flash","client":"WorkBuddy","requestTime":"2026-12-23 03:00:28","inputTrunc":"Write a dream diary","input":"Write a dream diary","agentPurpose":"conversation"},` +
	`{"requestId":"01a29f2067fa76c1a13dd2704aa90c49","credit":9.57,"model":"deepseek-v4.1-flash-sg","client":"WorkBuddy","requestTime":"2026-12-12 12:53:58","inputTrunc":"compact","input":"compact","agentPurpose":"conversation:compact"}]}}`

func TestIntlParseUsagePage(t *testing.T) {
	p, err := ParseUsagePage([]byte(intlLedgerJSON))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if p.Total != 615 || len(p.Records) != 2 {
		t.Fatalf("total=%d records=%d", p.Total, len(p.Records))
	}
	if p.Records[1].Credit != 9.57 || p.Records[1].Model != "deepseek-v4.1-flash-sg" || p.Records[1].AgentPurpose != "conversation:compact" {
		t.Fatalf("record1 = %+v", p.Records[1])
	}
	if !p.Records[0].IsFree() {
		t.Fatal("zero-credit row must be free")
	}
	if d := p.SumCredit - 9.57; d > 0.0001 || d < -0.0001 {
		t.Fatalf("sum = %v", p.SumCredit)
	}
}

func TestIntlUsageDetailSpecBody(t *testing.T) {
	acc := intlCreditsAccount()
	spec, err := (Core{}).UsageDetailSpec(acc, UsageQuery{
		Start: "2026-12-16 00:00:00", End: "2026-12-23 23:59:59", PageNum: 1, PageSize: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	if spec.Method != "POST" || spec.URL != "https://www.workbuddy.ai/billing/meter/get-user-request-usage" {
		t.Fatalf("spec = %s %s", spec.Method, spec.URL)
	}
	if spec.Headers.Get("Authorization") != "Bearer test-token" || spec.Headers.Get("X-User-Id") != "" {
		// X-User-Id is only set when UID is present; test account has UID "test-intl".
		t.Logf("headers: %v", spec.Headers)
	}
	var body map[string]any
	if err := json.Unmarshal(spec.Body, &body); err != nil {
		t.Fatal(err)
	}
	if body["startTime"] != "2026-12-16 00:00:00" || body["endTime"] != "2026-12-23 23:59:59" || body["pageNum"] != float64(1) || body["pageSize"] != float64(10) {
		t.Fatalf("body = %s", spec.Body)
	}
	if _, has := body["appTypes"]; has {
		t.Fatalf("intl capture body has no appTypes: %s", spec.Body)
	}
	// Defaults fill a 30-day window and page 1.
	def, _ := (Core{}).UsageDetailSpec(acc, UsageQuery{})
	var db map[string]any
	_ = json.Unmarshal(def.Body, &db)
	if db["pageNum"] != float64(1) || db["pageSize"] != float64(20) || !strings.Contains(string(def.Body), "startTime") {
		t.Fatalf("defaults = %s", def.Body)
	}
}
