package wb_cn

// creditsdetail_test.go: fixture is the live ledger page captured 2026-12-08.

import (
	"strings"
	"testing"
)

const ledgerJSON = `{"code":0,"msg":"OK","data":{"total":853,"data":[` +
	`{"requestId":"01a252ed19717bb4ad5917e87c184e16","credit":8.16999999,"model":"deepseek-v4.1-flash","client":"WorkBuddy","requestTime":"2026-12-08 07:53:00","inputTrunc":"审查代码","input":"审查代码","agentPurpose":"conversation","appType":"codebuddy","subscribeType":"free"},` +
	`{"requestId":"01a252e9b968748dac7c352f27a2b895","credit":3.07999999,"model":"deepseek-v4.1-flash","client":"WorkBuddy","requestTime":"2026-12-08 07:50:00","inputTrunc":"项目简介","input":"项目简介","agentPurpose":"conversation","appType":"codebuddy","subscribeType":"free"},` +
	`{"requestId":"01a252e9f3ca74a59fdf56e7558e3ca8","credit":0,"model":"wb-lite","client":"WorkBuddy","requestTime":"2026-12-08 07:49:00","inputTrunc":"生成会话标题 · 项目简介","input":"生成会话标题 · 项目简介","agentPurpose":"conversation_topic","appType":"codebuddy","subscribeType":"free"},` +
	`{"requestId":"01a252e75a9376af949ad093a3bab239","credit":4.12,"model":"step-5","client":"WorkBuddy","requestTime":"2026-12-08 07:47:00","inputTrunc":"在吗","input":"在吗","agentPurpose":"conversation","appType":"codebuddy","subscribeType":"free"},` +
	`{"requestId":"01a252e80f4779f69548ccb3e7a3a1e3","credit":0,"model":"wb-lite","client":"WorkBuddy","requestTime":"2026-12-08 07:47:00","inputTrunc":"生成会话标题 · 在吗","input":"生成会话标题 · 在吗","agentPurpose":"conversation_topic","appType":"codebuddy","subscribeType":"free"}]}}`

func TestParseUsagePageLive(t *testing.T) {
	p, err := ParseUsagePage([]byte(ledgerJSON))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if p.Total != 853 {
		t.Errorf("total = %d, want 853", p.Total)
	}
	if len(p.Records) != 5 {
		t.Fatalf("records = %d, want 5", len(p.Records))
	}
	// Page sum: 8.16999999 + 3.07999999 + 0 + 4.12 + 0 = 15.36999998
	if diff := p.SumCredit - 15.36999998; diff > 0.0001 || diff < -0.0001 {
		t.Errorf("SumCredit = %.8f, want 15.36999998", p.SumCredit)
	}
	r := p.Records[0]
	if r.Credit != 8.16999999 || r.Model != "deepseek-v4.1-flash" {
		t.Errorf("record0 = %+v", r)
	}
	if r.AgentPurpose != "conversation" || r.Client != "WorkBuddy" {
		t.Errorf("record0 metadata = %+v", r)
	}
	// Title generation rows are free.
	if !p.Records[2].IsFree() || p.Records[2].AgentPurpose != "conversation_topic" {
		t.Errorf("title row = %+v", p.Records[2])
	}
}

func TestUsageDetailSpecBody(t *testing.T) {
	acc := caAcc()
	spec, err := (Core{}).UsageDetailSpec(acc, UsageQuery{
		Start: "2026-11-08 00:00:00", End: "2026-12-08 23:59:59",
		PageNum: 1, PageSize: 5,
	})
	if err != nil {
		t.Fatalf("spec: %v", err)
	}
	if spec.Method != "POST" || !strings.HasSuffix(spec.URL, "/billing/meter/get-user-request-usage") {
		t.Errorf("spec = %s %s", spec.Method, spec.URL)
	}
	body := string(spec.Body)
	for _, want := range []string{
		`"startTime":"2026-11-08 00:00:00"`,
		`"endTime":"2026-12-08 23:59:59"`,
		`"pageNum":1`, `"pageSize":5`, `"appTypes":["codebuddy"]`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body missing %s: %s", want, body)
		}
	}
}

func TestUsageDetailSpecDefaults(t *testing.T) {
	acc := caAcc()
	spec, err := (Core{}).UsageDetailSpec(acc, UsageQuery{})
	if err != nil {
		t.Fatalf("spec: %v", err)
	}
	body := string(spec.Body)
	if !strings.Contains(body, `"pageNum":1`) {
		t.Errorf("default pageNum missing: %s", body)
	}
	if !strings.Contains(body, `"appTypes":["codebuddy"]`) {
		t.Errorf("default appTypes missing: %s", body)
	}
	// PageSize must be capped.
	spec2, _ := (Core{}).UsageDetailSpec(acc, UsageQuery{PageSize: 9999})
	if !strings.Contains(string(spec2.Body), `"pageSize":200`) {
		t.Errorf("pageSize not capped: %s", spec2.Body)
	}
}

func TestUsagePageHasMore(t *testing.T) {
	p := &UsagePage{Total: 853, PageNum: 1, PageSize: 5}
	if !p.HasMore() {
		t.Error("page 1 of 5 should have more")
	}
	p.PageNum = 171 // 171*5 = 855 >= 853
	if p.HasMore() {
		t.Error("last page should not have more")
	}
}

// TestLedgerSupersedesLocalSum documents why the ledger beats summing
// usage.credit: it includes rows this process never saw (other clients, past
// sessions) and the server's own rounding.
func TestLedgerSupersedesLocalSum(t *testing.T) {
	p, _ := ParseUsagePage([]byte(ledgerJSON))
	// 853 rows exist; this page shows 5. A local accumulator started today would
	// only know about requests it personally observed.
	if p.Total <= len(p.Records) {
		t.Fatalf("fixture should have more rows than one page: total=%d", p.Total)
	}
	// Rounding: the server reports 8.16999999, not 8.17. Summing floats locally
	// would drift; the ledger is exact.
	if p.Records[0].Credit == 8.17 {
		t.Error("fixture should preserve the server's raw rounding")
	}
}
