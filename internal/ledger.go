package internal

// ledger.go: today's credit consumption from the OFFICIAL billing ledger.
//
// The panel's "今日消耗" card used to be a local diff: sum every `consume` row
// this plugin recorded into credit_history for today. That misses:
//   - turns retried upstream (charged once, recorded twice or not at all),
//   - turns made from the official desktop / web client on the same account,
//   - anything spent while the plugin was not running,
//   - the server's own rounding (the ledger row reads 8.16999999).
//
// POST /billing/meter/get-user-request-usage is the authoritative per-request
// record (verified live 2026-12-08: 853 rows for one account). We page it with a
// short TTL because the account list refreshes on a 2.5s beat and the ledger
// propagation lags 60–75s anyway — hammering it more often than that is pure
// waste and invites rate limiting.
//
// The intl realm serves the same path/envelope on www.workbuddy.ai (verified by
// a 2026-12-23 capture of the desktop's embedded /profile/plans-usage page: 615
// rows, same request body and response fields as CN).

import (
	"errors"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_cn"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_intl"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

const (
	// ledgerTTL matches the measured 60–75s propagation delay: polling faster
	// cannot surface a newer number.
	ledgerTTL = 60 * time.Second
	// ledgerMaxPages bounds the walk so a pathological response (total keeps
	// growing) cannot spin forever.
	ledgerMaxPages = 20
	// usageDetailPageSize is the per-request page size used by the official
	// ledger walk (the CN endpoint accepts up to 200; intl accepts 3000, so
	// 200 is safe for both).
	usageDetailPageSize = 200
)

// errNoLedger marks providers without an official request-usage ledger.
var errNoLedger = errors.New("provider has no official usage ledger")

type ledgerEntry struct {
	credit float64
	at     time.Time
	failed bool
}

var (
	ledgerMu    sync.Mutex
	ledgerCache = map[string]ledgerEntry{}
)

func ledgerKey(acc *core.Account) string {
	if acc == nil || acc.UID == "" {
		return ""
	}
	return string(acc.Provider) + "|" + acc.UID
}

// hasOfficialLedger reports whether the provider serves the official
// get-user-request-usage ledger.
func hasOfficialLedger(acc *core.Account) bool {
	return acc != nil && (acc.Provider == core.ProviderWBCN || acc.Provider == core.ProviderWBIntl)
}

// TodayConsumedFromAPILedger returns today's total credit spend straight from
// the official ledger. Returns (0, false) when the account/provider has no
// ledger (CodeArts) or the request failed — callers fall back to the local
// ledger in that case.
func TodayConsumedFromAPILedger(acc *core.Account) (float64, bool) {
	if !hasOfficialLedger(acc) {
		return 0, false
	}
	key := ledgerKey(acc)
	if key == "" {
		return 0, false
	}

	ledgerMu.Lock()
	if e, ok := ledgerCache[key]; ok && time.Since(e.at) < ledgerTTL {
		ledgerMu.Unlock()
		if e.failed {
			return 0, false
		}
		return e.credit, true
	}
	ledgerMu.Unlock()

	total, ok := fetchTodayFromLedger(acc)
	ledgerMu.Lock()
	ledgerCache[key] = ledgerEntry{credit: total, at: time.Now(), failed: !ok}
	ledgerMu.Unlock()
	if !ok {
		return 0, false
	}
	return total, true
}

// UsageRow is one row of the merged credit-flow view: official consumption
// rows (source=official, amount = -credit) plus locally recorded grant rows
// (source=local, amount > 0).
type UsageRow struct {
	Time         string  `json:"time"`
	Type         string  `json:"type"`
	Note         string  `json:"note,omitempty"`
	Amount       float64 `json:"amount"`
	Balance      float64 `json:"balance,omitempty"`
	HasBalance   bool    `json:"has_balance,omitempty"`
	Model        string  `json:"model,omitempty"`
	Client       string  `json:"client,omitempty"`
	RequestID    string  `json:"request_id,omitempty"`
	AgentPurpose string  `json:"agent_purpose,omitempty"`
	Source       string  `json:"source,omitempty"`
}

// officialUsageRows walks every official ledger page in [start, end].
// Page size 200 is the server cap for CN; intl accepts the same value.
func officialUsageRows(acc *core.Account, start, end string) ([]UsageRow, error) {
	if !hasOfficialLedger(acc) {
		return nil, errNoLedger
	}
	rows := make([]UsageRow, 0, 128)
	seen := 0
	for page := 1; page <= ledgerMaxPages; page++ {
		pageRows, total, err := fetchUsagePage(acc, start, end, page)
		if err != nil {
			return nil, err
		}
		rows = append(rows, pageRows...)
		seen += len(pageRows)
		if len(pageRows) == 0 || seen >= total {
			break
		}
	}
	return rows, nil
}

// fetchUsagePage fetches one page of the account's official ledger as
// UsageRows, returning the page's total row count for pagination.
func fetchUsagePage(acc *core.Account, start, end string, page int) ([]UsageRow, int, error) {
	if acc.Provider == core.ProviderWBIntl {
		spec, err := (wb_intl.Core{}).UsageDetailSpec(acc, wb_intl.UsageQuery{
			Start: start, End: end, PageNum: page, PageSize: usageDetailPageSize,
		})
		if err != nil {
			return nil, 0, err
		}
		raw, err := GrowthDoRaw(spec)
		if err != nil {
			return nil, 0, err
		}
		p, err := wb_intl.ParseUsagePage(raw)
		if err != nil {
			return nil, 0, err
		}
		rows := make([]UsageRow, 0, len(p.Records))
		for _, r := range p.Records {
			rows = append(rows, UsageRow{
				Time: r.RequestTime, Type: usageType(r.Credit),
				Note:   firstNonEmptyUsage(r.InputTrunc, r.Input, r.Model),
				Amount: -r.Credit, Model: r.Model, Client: r.Client,
				RequestID: r.RequestID, AgentPurpose: r.AgentPurpose, Source: "official",
			})
		}
		return rows, p.Total, nil
	}
	spec, err := (wb_cn.Core{}).UsageDetailSpec(acc, wb_cn.UsageQuery{
		Start: start, End: end, PageNum: page, PageSize: usageDetailPageSize,
	})
	if err != nil {
		return nil, 0, err
	}
	raw, err := GrowthDoRaw(spec)
	if err != nil {
		return nil, 0, err
	}
	p, err := wb_cn.ParseUsagePage(raw)
	if err != nil {
		return nil, 0, err
	}
	rows := make([]UsageRow, 0, len(p.Records))
	for _, r := range p.Records {
		rows = append(rows, UsageRow{
			Time: r.RequestTime, Type: usageType(r.Credit),
			Note:   firstNonEmptyUsage(r.InputTrunc, r.Input, r.Model),
			Amount: -r.Credit, Model: r.Model, Client: r.Client,
			RequestID: r.RequestID, AgentPurpose: r.AgentPurpose, Source: "official",
		})
	}
	return rows, p.Total, nil
}

func usageType(credit float64) string {
	if credit > 0 {
		return "consume"
	}
	return "free"
}

func firstNonEmptyUsage(vs ...string) string {
	for _, v := range vs {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}

// fetchTodayFromLedger walks every ledger page inside [today 00:00, now] and
// sums the credit column.
func fetchTodayFromLedger(acc *core.Account) (float64, bool) {
	now := shared.NowCST()
	start := shared.FormatCST(time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()), "2006-01-02 15:04:05")
	end := shared.FormatCST(now, "2006-01-02 15:04:05")

	rows, err := officialUsageRows(acc, start, end)
	if err != nil {
		return 0, false
	}
	total := 0.0
	for _, r := range rows {
		if r.Amount < 0 {
			total += -r.Amount
		}
	}
	return RoundCredit(total), true
}

// UsageRange is one of the preset windows offered by the UI.
type UsageRange struct {
	Key   string
	Start string
	End   string
}

// ResolveUsageRange maps a UI range key (today/7d/30d) or explicit start/end
// to a CST window. Explicit start/end win when both are present.
func ResolveUsageRange(rangeKey, start, end string, now time.Time) UsageRange {
	now = now.In(shared.CSTLoc)
	dayStart := func(t time.Time) time.Time {
		return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, shared.CSTLoc)
	}
	dayEnd := func(t time.Time) time.Time {
		return time.Date(t.Year(), t.Month(), t.Day(), 23, 59, 59, 0, shared.CSTLoc)
	}
	format := func(t time.Time) string { return t.Format("2006-01-02 15:04:05") }
	if strings.TrimSpace(start) != "" && strings.TrimSpace(end) != "" {
		return UsageRange{Key: "custom", Start: strings.TrimSpace(start), End: strings.TrimSpace(end)}
	}
	switch strings.ToLower(strings.TrimSpace(rangeKey)) {
	case "today", "1d":
		return UsageRange{Key: "today", Start: format(dayStart(now)), End: format(dayEnd(now))}
	case "30d", "month":
		return UsageRange{Key: "30d", Start: format(dayStart(now.AddDate(0, 0, -29))), End: format(dayEnd(now))}
	case "", "7d", "week":
		return UsageRange{Key: "7d", Start: format(dayStart(now.AddDate(0, 0, -6))), End: format(dayEnd(now))}
	default:
		return UsageRange{Key: "7d", Start: format(dayStart(now.AddDate(0, 0, -6))), End: format(dayEnd(now))}
	}
}

// MergedCreditHistory returns the account's credit-flow rows for [start, end]:
// official consumption rows from get-user-request-usage, plus grant rows
// derived from the official credit packages (grantSource + CycleStart +
// Size — daily check-in / daily activity / growth / travel / lottery). Sorted
// newest first.
//
// Everything is official data; the local ledger is only a fallback for
// providers without the official endpoints (CodeArts) or when the upstream
// calls fail.
func MergedCreditHistory(acc *core.Account, start, end string) ([]UsageRow, string) {
	rows := make([]UsageRow, 0, 128)
	officialOK := false
	if hasOfficialLedger(acc) {
		if official, err := officialUsageRows(acc, start, end); err == nil {
			rows = append(rows, official...)
			officialOK = true
		}
	}
	grantRows, grantsOK := officialGrantRows(acc, start, end)
	if grantsOK {
		rows = append(rows, grantRows...)
	}
	if officialOK || grantsOK {
		sort.SliceStable(rows, func(i, j int) bool { return rows[i].Time > rows[j].Time })
		return rows, "official"
	}
	// Fallback: providers without the official ledger/package endpoints.
	for _, e := range CreditHistoryFor(acc) {
		typ := shared.Str(e["type"])
		if typ == "snapshot" {
			continue
		}
		ts := shared.Str(e["time"])
		if !timeInWindow(ts, start, end) {
			continue
		}
		rows = append(rows, UsageRow{
			Time: ts, Type: typ, Note: shared.Str(e["note"]),
			Amount:  shared.ToFloat(e["amount"]),
			Balance: shared.ToFloat(e["balance"]), HasBalance: true, Source: "local",
		})
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].Time > rows[j].Time })
	return rows, "local"
}

// officialGrantRows derives grant rows from the account's credit packages:
// each welfare-sourced package (grantSource = daily_checkin /
// daily_active_reward / growth_travel / growth_task_* / lottery_draw) is one
// grant at its CycleStart time with the package's full Size.
func officialGrantRows(acc *core.Account, start, end string) ([]UsageRow, bool) {
	if acc == nil {
		return nil, false
	}
	// The credit-package snapshot is the source of grant rows (grantSource +
	// CycleStart + Size). Prefer a foreground refresh so a just-granted package
	// (e.g. today's check-in) is visible immediately instead of waiting for the
	// idle 10-minute cache TTL; fall back to the cached / last-good snapshot.
	var cr *core.CreditSnapshot
	ctx, cancel := ReqCtxFor(8 * time.Second)
	if fresh, err := Info.GetCreditsFresh(ctx, acc); err == nil && fresh != nil && len(fresh.Packages) > 0 {
		cr = fresh
	}
	cancel()
	if cr == nil {
		if cached, err := Info.GetCachedCredits(acc); err == nil && cached != nil && len(cached.Packages) > 0 {
			cr = cached
		} else if lg := CreditLastGoodLoad(string(acc.Provider), acc.UID); lg != nil && len(lg.Packages) > 0 {
			cr = lg
		} else {
			return nil, false
		}
	}
	rows := make([]UsageRow, 0, 16)
	for _, p := range cr.Packages {
		src := strings.ToLower(strings.TrimSpace(p.GrantSource))
		if src == "" || p.Size <= 0 {
			continue
		}
		typ, note := grantTypeForSource(src, p.Name)
		if typ == "" {
			continue
		}
		ts := p.CycleStart
		if ts == "" {
			ts = p.CycleEnd
		}
		if !timeInWindow(ts, start, end) {
			continue
		}
		rows = append(rows, UsageRow{
			Time: ts, Type: typ, Note: note, Amount: p.Size, Source: "official",
		})
	}
	return rows, true
}

// grantTypeForSource maps a package grantSource to the UI flow type + label.
func grantTypeForSource(src, pkgName string) (string, string) {
	switch {
	case src == "daily_checkin":
		return "checkin", "签到奖励"
	case src == "daily_active_reward":
		return "daily", "每日活跃"
	case src == "growth_travel":
		return "travel", "猫猫旅行"
	case src == "lottery_draw":
		return "lottery", "连登抽奖"
	case strings.HasPrefix(src, "growth_task"):
		if n := strings.TrimSpace(pkgName); n != "" {
			return "growth", "成长任务：" + n
		}
		return "growth", "成长任务"
	}
	return "", ""
}

// timeInWindow compares a "2006-01-02 15:04:05" CST timestamp against the
// window bounds (same format). Unparseable timestamps are excluded.
func timeInWindow(ts, start, end string) bool {
	if ts == "" {
		return false
	}
	if start != "" && ts < start {
		return false
	}
	if end != "" && ts > end {
		return false
	}
	return true
}
