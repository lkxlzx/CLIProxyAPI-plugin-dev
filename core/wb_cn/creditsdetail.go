package wb_cn

// creditsdetail.go: the credit ledger the billing page renders. This is the
// authoritative per-request record — better than summing usage.credit locally
// because it survives retries, offline periods, and other clients on the same
// account, and it carries the server's own rounding (8.16999999).
//
//	POST /billing/meter/get-user-request-usage
//	body: {"startTime":"YYYY-MM-DD HH:mm:ss","endTime":"...",
//	       "pageNum":1,"pageSize":5,"appTypes":["codebuddy"]}
//
// Verified live 2026-12-08: data.total = 853 rows, each row:
//	{requestId, credit, model, client, requestTime, input, inputTrunc,
//	 agentPurpose, appType, subscribeType}

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

const (
	usageDetailPath = "/billing/meter/get-user-request-usage"
	// usageDefaultPageSize matches what the billing page requests.
	usageDefaultPageSize = 20
	// usageMaxPageSize caps a single page (the server accepts more but the UI
	// never asks for it).
	usageMaxPageSize = 200
)

// UsageQuery parameterises a ledger request.
type UsageQuery struct {
	// Start / End are "2006-01-02 15:04:05" in CST. Empty defaults to the last
	// 30 days ending now.
	Start    string
	End      string
	PageNum  int
	PageSize int
	// AppTypes defaults to ["codebuddy"].
	AppTypes []string
}

func (q UsageQuery) normalized() UsageQuery {
	now := shared.NowCST()
	if q.End == "" {
		q.End = now.Format("2006-01-02 15:04:05")
	}
	if q.Start == "" {
		q.Start = now.AddDate(0, 0, -30).Format("2006-01-02 15:04:05")
	}
	if q.PageNum <= 0 {
		q.PageNum = 1
	}
	if q.PageSize <= 0 {
		q.PageSize = usageDefaultPageSize
	}
	if q.PageSize > usageMaxPageSize {
		q.PageSize = usageMaxPageSize
	}
	if len(q.AppTypes) == 0 {
		q.AppTypes = []string{"codebuddy"}
	}
	return q
}

// UsageRecord is one ledger row.
type UsageRecord struct {
	RequestID     string  `json:"requestId"`
	Credit        float64 `json:"credit"`
	Model         string  `json:"model"`
	Client        string  `json:"client"`
	RequestTime   string  `json:"requestTime"`
	Input         string  `json:"input"`
	InputTrunc    string  `json:"inputTrunc"`
	AgentPurpose  string  `json:"agentPurpose"`
	AppType       string  `json:"appType"`
	SubscribeType string  `json:"subscribeType"`
}

// IsFree reports whether the row cost nothing (title generation, etc).
func (r UsageRecord) IsFree() bool { return r.Credit == 0 }

// UsagePage is one page of the ledger.
type UsagePage struct {
	TotalKnown bool          `json:"total_known"`
	Total      int           `json:"total"`
	PageNum    int           `json:"pageNum"`
	PageSize   int           `json:"pageSize"`
	Records    []UsageRecord `json:"records"`
	// SumCredit is the credit total of THIS page only (the server does not
	// aggregate per page).
	SumCredit float64 `json:"sumCredit"`
}

// HasMore reports whether another page exists.
func (p UsagePage) HasMore() bool { return p.PageNum*p.PageSize < p.Total }

// UsageDetailSpec builds a ledger request.
func (Core) UsageDetailSpec(acc *core.Account, q UsageQuery) (*engine.RequestSpec, error) {
	t, err := tokensOf(acc)
	if err != nil {
		return nil, err
	}
	q = q.normalized()
	body, _ := json.Marshal(map[string]any{
		"startTime": q.Start,
		"endTime":   q.End,
		"pageNum":   q.PageNum,
		"pageSize":  q.PageSize,
		"appTypes":  q.AppTypes,
	})
	h := billingHeaders(acc, t)
	return &engine.RequestSpec{
		Method: "POST", URL: billingBase + usageDetailPath, Headers: h,
		Body: body, ProxyURL: acc.ProxyURL, BucketKey: "workbuddy-cn|" + acc.UID,
	}, nil
}

// ParseUsagePage decodes a ledger page.
func ParseUsagePage(raw []byte) (*UsagePage, error) {
	var root struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			Total *int          `json:"total"`
			Data  []UsageRecord `json:"data"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, fmt.Errorf("usage detail not JSON: %w", err)
	}
	if root.Code != 0 {
		return nil, fmt.Errorf("usage detail code=%d msg=%s", root.Code, root.Msg)
	}
	if root.Data.Data == nil {
		return nil, fmt.Errorf("usage detail missing record list")
	}
	p := &UsagePage{Records: root.Data.Data}
	if total := root.Data.Total; total != nil {
		if *total < 0 {
			return nil, fmt.Errorf("usage detail negative total: %d", *total)
		}
		p.Total, p.TotalKnown = *total, true
	}
	for _, r := range p.Records {
		p.SumCredit += r.Credit
	}
	return p, nil
}

// PageOf reports which page element i belongs to (1-based), for callers that
// walk the whole ledger.
func (p *UsagePage) PageOf(i int) int {
	if p.PageSize <= 0 {
		return 1
	}
	return i/p.PageSize + 1
}

// DefaultUsageRange is the window the billing page opens with: the last 30 days.
func DefaultUsageRange(now time.Time) (start, end string) {
	return now.AddDate(0, 0, -30).Format("2006-01-02 15:04:05"),
		now.Format("2006-01-02 15:04:05")
}
