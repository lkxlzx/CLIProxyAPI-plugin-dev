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

import (
	"sync"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_cn"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

const (
	// ledgerTTL matches the measured 60–75s propagation delay: polling faster
	// cannot surface a newer number.
	ledgerTTL = 60 * time.Second
	// ledgerMaxPages bounds the walk so a pathological response (total keeps
	// growing) cannot spin forever.
	ledgerMaxPages = 20
)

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

// TodayConsumedFromAPILedger returns today's total credit spend straight from
// the official ledger. Returns (0, false) when the account/provider has no
// ledger (intl, CodeArts) or the request failed — callers fall back to the
// local ledger in that case.
func TodayConsumedFromAPILedger(acc *core.Account) (float64, bool) {
	if acc == nil || acc.Provider != core.ProviderWBCN {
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

// fetchTodayFromLedger walks every ledger page inside [today 00:00, now] and
// sums the credit column. Page size 200 is the server cap.
func fetchTodayFromLedger(acc *core.Account) (float64, bool) {
	now := shared.NowCST()
	start := shared.FormatCST(time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()), "2006-01-02 15:04:05")
	end := shared.FormatCST(now, "2006-01-02 15:04:05")

	c := wb_cn.Core{}
	total := 0.0
	seen := 0
	for page := 1; page <= ledgerMaxPages; page++ {
		spec, err := c.UsageDetailSpec(acc, wb_cn.UsageQuery{
			Start: start, End: end, PageNum: page, PageSize: 200,
		})
		if err != nil {
			return 0, false
		}
		raw, err := GrowthDoRaw(spec)
		if err != nil {
			return 0, false
		}
		p, err := wb_cn.ParseUsagePage(raw)
		if err != nil {
			return 0, false
		}
		for _, r := range p.Records {
			total += r.Credit
		}
		seen += len(p.Records)
		if len(p.Records) == 0 || seen >= p.Total {
			break
		}
	}
	return RoundCredit(total), true
}
