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
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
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
	// usageWalkBudget bounds a full ledger walk so a slow/black-holed upstream
	// cannot keep a management handler busy for minutes (the browser request
	// would be canceled mid-flight and the host logs "context canceled").
	usageWalkBudget = 12 * time.Second
	// usagePageTimeout bounds one ledger page request (engine default is 30s).
	usagePageTimeout = 10 * time.Second
)

// errNoLedger marks providers without an official request-usage ledger.
var errNoLedger = errors.New("provider has no official usage ledger")

type ledgerEntry struct {
	credit float64
	at     time.Time
	failed bool
}

var (
	ledgerMu       sync.Mutex
	ledgerCache    = map[string]ledgerEntry{}
	ledgerInflight = map[string]bool{}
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

// TodayConsumedFromAPILedgerCached is the NON-BLOCKING variant used by poll
// handlers. It returns the cached total immediately (stale allowed) and
// refreshes stale/missing entries in the background (deduplicated per account).
// A cold cache returns (0, false); the next poll has the authoritative value.
func TodayConsumedFromAPILedgerCached(acc *core.Account) (float64, bool) {
	if !hasOfficialLedger(acc) {
		return 0, false
	}
	key := ledgerKey(acc)
	if key == "" {
		return 0, false
	}
	ledgerMu.Lock()
	e, ok := ledgerCache[key]
	need := false
	if !ok || time.Since(e.at) >= ledgerTTL {
		if !ledgerInflight[key] {
			ledgerInflight[key] = true
			need = true
		}
	}
	ledgerMu.Unlock()
	if need {
		go func() {
			defer func() {
				if r := recover(); r != nil {
					ledgerMu.Lock()
					delete(ledgerInflight, key)
					ledgerMu.Unlock()
					shared.Log("error", "ledger refresh panic", map[string]any{"auth": key, "panic": fmt.Sprintf("%v", r)})
				}
			}()
			total, ok := fetchTodayFromLedger(acc)
			ledgerMu.Lock()
			ledgerCache[key] = ledgerEntry{credit: total, at: time.Now(), failed: !ok}
			delete(ledgerInflight, key)
			ledgerMu.Unlock()
		}()
	}
	if !ok || e.failed {
		return 0, false
	}
	return e.credit, true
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

// UsageFetchMeta records one source's capability, result and coverage. It is
// deliberately separate from the user-facing source label so a partial official
// result can never be reported as complete.
type UsageFetchMeta struct {
	Supported  bool   `json:"supported"`
	OK         bool   `json:"ok"`
	Rows       int    `json:"rows"`
	Fetched    int    `json:"fetched"`
	Total      int    `json:"total,omitempty"`
	TotalKnown bool   `json:"total_known"`
	Truncated  bool   `json:"truncated"`
	Complete   bool   `json:"complete"`
	Error      string `json:"error,omitempty"`
	Coverage   string `json:"coverage,omitempty"`
	AsOf       string `json:"as_of"`
}

type usagePageResult struct {
	rows       []UsageRow
	total      int
	totalKnown bool
	pages      int
	truncated  bool
	complete   bool
	reason     string
}

// officialUsagePageData walks every official ledger page in [start, end].
// Page size 200 is the server cap for CN; intl accepts the same value.
func officialUsagePageData(acc *core.Account, start, end string) (usagePageResult, error) {
	out := usagePageResult{rows: make([]UsageRow, 0, 128)}
	if !hasOfficialLedger(acc) {
		return out, errNoLedger
	}
	seen := 0
	lastTotal := 0
	totalKnown := false
	prevSig := ""
	deadline := time.Now().Add(usageWalkBudget)
	for page := 1; page <= ledgerMaxPages; page++ {
		if page > 1 && time.Now().After(deadline) {
			out.total = lastTotal
			out.totalKnown = totalKnown
			out.truncated = true
			out.reason = "time budget exceeded"
			return out, nil
		}
		pageRows, total, err := fetchUsagePage(acc, start, end, page)
		if err != nil {
			return out, err
		}
		out.pages = page
		if page == 1 {
			lastTotal = total
			totalKnown = total > 0
		}
		if len(pageRows) == 0 {
			out.total = lastTotal
			out.totalKnown = totalKnown
			out.complete = totalKnown && seen >= lastTotal
			if !out.complete {
				out.reason = "empty page before known total"
			}
			return out, nil
		}
		// Duplicate-page / no-progress guard: an upstream that ignores pageNum
		// keeps returning page 1 forever. Comparing the page signature stops
		// the walk instead of appending the same rows repeatedly or spinning
		// to the cap and calling the result truncated.
		sig := pageSignature(pageRows)
		if page > 1 && sig == prevSig {
			out.total = lastTotal
			out.totalKnown = totalKnown
			out.truncated = true
			out.reason = "duplicate page (no progress)"
			return out, nil
		}
		prevSig = sig
		out.rows = append(out.rows, pageRows...)
		seen += len(pageRows)
		if total > 0 {
			lastTotal = total
			totalKnown = true
		}
		if totalKnown && seen >= lastTotal {
			out.total = lastTotal
			out.totalKnown = true
			out.complete = true
			return out, nil
		}
	}
	out.total = lastTotal
	out.totalKnown = totalKnown
	out.truncated = true
	if totalKnown {
		out.reason = "page cap reached before known total"
	} else {
		out.reason = "page cap reached with unknown total"
	}
	return out, nil
}

// pageSignature builds a stable fingerprint of one page's rows. Request IDs
// are preferred; when absent, the row fields are joined. Used only to detect a
// repeated page (no forward progress), never for deduplication of real rows.
func pageSignature(rows []UsageRow) string {
	var b strings.Builder
	for _, r := range rows {
		b.WriteString(r.RequestID)
		b.WriteByte('|')
		b.WriteString(r.Time)
		b.WriteByte('|')
		b.WriteString(r.Type)
		b.WriteByte('|')
		b.WriteString(r.Model)
		b.WriteByte('|')
		b.WriteString(r.Note)
		b.WriteByte(';')
	}
	if b.Len() == 0 {
		return ""
	}
	return sha256HexShort(b.String())
}

func sha256HexShort(v string) string {
	sum := sha256.Sum256([]byte(v))
	return hex.EncodeToString(sum[:8])
}

// officialUsageRows walks every official ledger page in [start, end].
func officialUsageRows(acc *core.Account, start, end string) ([]UsageRow, error) {
	r, err := officialUsagePageData(acc, start, end)
	return r.rows, err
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
		if spec.Timeout <= 0 || spec.Timeout > usagePageTimeout {
			spec.Timeout = usagePageTimeout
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
	if spec.Timeout <= 0 || spec.Timeout > usagePageTimeout {
		spec.Timeout = usagePageTimeout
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
	rows, src, _ := MergedCreditHistoryDetailed(acc, start, end)
	return rows, src
}

// MergedCreditHistoryDetailed is MergedCreditHistory plus per-source metadata.
// The legacy string source remains "official" only when at least one official
// source contributed; metadata lets callers distinguish partial, empty and
// failed official results without silently mixing local history into them.
func MergedCreditHistoryDetailed(acc *core.Account, start, end string) ([]UsageRow, string, map[string]any) {
	now := shared.NowCSTString()
	meta := map[string]any{
		"usage":       UsageFetchMeta{Supported: hasOfficialLedger(acc), AsOf: now, Coverage: start + ".." + end},
		"grants":      UsageFetchMeta{Supported: acc != nil && (acc.Provider == core.ProviderWBCN || acc.Provider == core.ProviderWBIntl), AsOf: now, Coverage: start + ".." + end},
		"snapshot_id": usageSnapshotID(acc, start, end, now),
		"snapshot_at": now,
		"expires_at":  shared.NowCST().Add(usageFlowTTL).Format("2006-01-02 15:04:05"),
	}
	usageMeta := meta["usage"].(UsageFetchMeta)
	grantsMeta := meta["grants"].(UsageFetchMeta)
	rows := make([]UsageRow, 0, 128)
	officialOK := false
	if hasOfficialLedger(acc) {
		if pageData, err := officialUsagePageData(acc, start, end); err == nil {
			rows = append(rows, pageData.rows...)
			officialOK = true
			usageMeta.OK = true
			usageMeta.Rows = len(pageData.rows)
			usageMeta.Fetched = len(pageData.rows)
			usageMeta.Total = pageData.total
			usageMeta.TotalKnown = pageData.totalKnown
			usageMeta.Truncated = pageData.truncated
			usageMeta.Complete = pageData.complete
			if pageData.reason != "" {
				usageMeta.Error = pageData.reason
			}
		} else {
			usageMeta.Error = err.Error()
		}
	} else {
		usageMeta.Error = errNoLedger.Error()
	}
	grantRows, grantsOK, grantMeta := officialGrantRowsDetailed(acc, start, end)
	grantsMeta = grantMeta
	if grantsOK {
		rows = append(rows, grantRows...)
		grantsMeta.OK = true
		grantsMeta.Rows = len(grantRows)
		grantsMeta.Fetched = len(grantRows)
		grantsMeta.Complete = true
	}
	meta["usage"] = usageMeta
	meta["grants"] = grantsMeta
	if officialOK || grantsOK {
		sort.SliceStable(rows, func(i, j int) bool { return rows[i].Time > rows[j].Time })
		return rows, "official", meta
	}
	// Fallback: providers without the official ledger/package endpoints.
	localRows := make([]UsageRow, 0, 32)
	for _, e := range CreditHistoryFor(acc) {
		typ := shared.Str(e["type"])
		if typ == "snapshot" {
			continue
		}
		ts := shared.Str(e["time"])
		if !timeInWindow(ts, start, end) {
			continue
		}
		localRows = append(localRows, UsageRow{
			Time: ts, Type: typ, Note: shared.Str(e["note"]),
			Amount:  shared.ToFloat(e["amount"]),
			Balance: shared.ToFloat(e["balance"]), HasBalance: true, Source: "local",
		})
	}
	meta["local"] = UsageFetchMeta{Supported: true, OK: true, Rows: len(localRows), Fetched: len(localRows), Complete: true, AsOf: now, Coverage: start + ".." + end}
	sort.SliceStable(localRows, func(i, j int) bool { return localRows[i].Time > localRows[j].Time })
	return localRows, "local", meta
}

// usageSnapshotID identifies one query result for a fixed account and window.
// The UI passes it back on export so a CSV cannot silently mix a newer snapshot
// with rows the operator already reviewed.
func usageSnapshotID(acc *core.Account, start, end, asOf string) string {
	key := ""
	if acc != nil {
		key = string(acc.Provider) + "|" + acc.UID
	}
	sum := sha256.Sum256([]byte(key + "|" + start + "|" + end + "|" + asOf))
	return hex.EncodeToString(sum[:12])
}

// officialGrantRows derives grant rows from the account's credit packages:
// each welfare-sourced package (grantSource = daily_checkin /
// daily_active_reward / growth_travel / growth_task_* / lottery_draw) is one
// grant at its CycleStart time with the package's full Size.
func officialGrantRows(acc *core.Account, start, end string) ([]UsageRow, bool) {
	rows, ok, _ := officialGrantRowsDetailed(acc, start, end)
	return rows, ok
}

func officialGrantRowsDetailed(acc *core.Account, start, end string) ([]UsageRow, bool, UsageFetchMeta) {
	meta := UsageFetchMeta{Supported: acc != nil && (acc.Provider == core.ProviderWBCN || acc.Provider == core.ProviderWBIntl), AsOf: shared.NowCSTString(), Coverage: start + ".." + end}
	if acc == nil {
		meta.Error = "nil account"
		return nil, false, meta
	}
	if !meta.Supported {
		meta.Error = "provider has no official welfare-package ledger"
		return nil, false, meta
	}
	// The credit-package snapshot is the source of grant rows (grantSource +
	// CycleStart + Size). Read the cached snapshot only: the credit poll keeps
	// it fresh, and a foreground refresh here blocked the modal and stacked up
	// when the panel re-opened every poll. Fall back to the persisted last-good
	// snapshot when the cache is cold.
	var cr *core.CreditSnapshot
	if cached, err := Info.GetCachedCredits(acc); err == nil && cached != nil && len(cached.Packages) > 0 {
		cr = cached
	} else if lg := CreditLastGoodLoad(string(acc.Provider), acc.UID); lg != nil && len(lg.Packages) > 0 {
		cr = lg
	} else {
		meta.Error = "package snapshot unavailable"
		return nil, false, meta
	}
	if strings.TrimSpace(cr.Updated) != "" {
		meta.AsOf = cr.Updated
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
		// CycleStart is the package's grant/issue time. CycleEnd is the expiry
		// boundary and must NOT be used as a grant date; a package without a
		// start timestamp has no provable grant date and is skipped rather than
		// guessed into today's welfare total.
		ts := strings.TrimSpace(p.CycleStart)
		if ts == "" {
			meta.Error = "package missing CycleStart"
			continue
		}
		if !timeInWindow(ts, start, end) {
			continue
		}
		rows = append(rows, UsageRow{
			Time: ts, Type: typ, Note: note, Amount: p.Size, Source: "official",
		})
	}
	return rows, true, meta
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
