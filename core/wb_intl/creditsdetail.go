package wb_intl

// creditsdetail.go: the intl credit-usage ledger. The web usercenter's
// 「消耗明细」 page (embedded at /profile/plans-usage?embed) calls
// POST /billing/meter/get-user-request-usage on www.workbuddy.ai with the same
// body/response shape as the CN billing ledger (captured 2026-12-23):
//
//	{"startTime":"2026-12-16 00:00:00","endTime":"2026-12-23 23:59:59",
//	 "pageNum":1,"pageSize":10}
//	→ data:{total, data:[{requestId,credit,model,client,requestTime,
//	                       inputTrunc,input,agentPurpose}]}
//
// The web page authenticates with its session cookie; the desktop plugin uses
// the account's Bearer credential (billingHeaders), mirroring the CN ledger.

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

const (
	usageDetailPath      = "/billing/meter/get-user-request-usage"
	usageDefaultPageSize = 20
	usageMaxPageSize     = 3000 // the web export asks for 3000 to pull a full window
)

// UsageQuery parameterises an intl ledger request.
type UsageQuery struct {
	// Start / End are "2006-01-02 15:04:05" in CST. Empty defaults to the last
	// 30 days ending now.
	Start    string
	End      string
	PageNum  int
	PageSize int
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
	return q
}

// UsageRecord is one intl ledger row.
type UsageRecord struct {
	RequestID    string  `json:"requestId"`
	Credit       float64 `json:"credit"`
	Model        string  `json:"model"`
	Client       string  `json:"client"`
	RequestTime  string  `json:"requestTime"`
	Input        string  `json:"input"`
	InputTrunc   string  `json:"inputTrunc"`
	AgentPurpose string  `json:"agentPurpose"`
}

// IsFree reports whether the row cost nothing (title generation, etc).
func (r UsageRecord) IsFree() bool { return r.Credit == 0 }

// UsagePage is one page of the intl ledger.
type UsagePage struct {
	TotalKnown bool          `json:"total_known"`
	Total      int           `json:"total"`
	PageNum    int           `json:"pageNum"`
	PageSize   int           `json:"pageSize"`
	Records    []UsageRecord `json:"records"`
	SumCredit  float64       `json:"sumCredit"`
}

// HasMore reports whether another page exists.
func (p UsagePage) HasMore() bool { return p.PageNum*p.PageSize < p.Total }

// UsageDetailSpec builds an intl ledger request. The captured web request
// carries no appTypes field; the desktop billing header envelope is reused.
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
	})
	return &engine.RequestSpec{
		Method: "POST", URL: billingBase + usageDetailPath,
		Headers: billingHeaders(acc, t), Body: body,
		ProxyURL: acc.ProxyURL, BucketKey: intlBucketKey(acc),
	}, nil
}

// ParseUsagePage decodes an intl ledger page (same envelope as CN).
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

// DefaultUsageRange is the window the usage page opens with: the last 30 days.
func DefaultUsageRange(now time.Time) (start, end string) {
	return now.AddDate(0, 0, -30).Format("2006-01-02 15:04:05"),
		now.Format("2006-01-02 15:04:05")
}
