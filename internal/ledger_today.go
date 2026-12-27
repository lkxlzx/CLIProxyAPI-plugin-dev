package internal

import (
	"sync"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

type ledgerEntry struct {
	credit float64
	at     time.Time
	day    string
	failed bool // no usable total or subtotal
	meta   UsageFetchMeta
}

type ledgerFlight struct {
	day    string
	done   chan struct{}
	result ledgerEntry
}

var (
	ledgerMu       sync.Mutex
	ledgerCache    = map[string]ledgerEntry{}
	ledgerInflight = map[string]*ledgerFlight{}
)

func todayLedgerResult(p usagePageResult, err error, now time.Time) ledgerEntry {
	now = now.In(shared.CSTLoc)
	day, end := now.Format(time.DateOnly), now.Format(time.DateTime)
	if err != nil {
		p.complete = false
		p.reason = err.Error()
	}
	var total float64
	for _, r := range p.rows {
		if r.Amount < 0 {
			total -= r.Amount
		}
	}
	return ledgerEntry{credit: RoundCredit(total), day: day, at: now, failed: !p.complete && len(p.rows) == 0, meta: p.metadata(end, day+" 00:00:00", end)}
}

func todayLedger(acc *core.Account, cached bool) ledgerEntry {
	now := shared.NowCST()
	return readTodayLedger(acc, cached, now, func() ledgerEntry {
		p, err := officialUsagePageData(acc, now.Format(time.DateOnly)+" 00:00:00", now.Format(time.DateTime))
		return todayLedgerResult(p, err, now)
	})
}

// Both blocking and poll callers share the same per-account, per-CST-day
// flight. A stale value is only useful within that day. Invalidating detaches
// the flight; its completion must not replace or unregister a newer one.
func readTodayLedger(acc *core.Account, cached bool, now time.Time, load func() ledgerEntry) ledgerEntry {
	key := ledgerKey(acc)
	if !hasOfficialLedger(acc) || key == "" {
		return ledgerEntry{failed: true}
	}
	day := shared.FormatCST(now, time.DateOnly)
	ledgerMu.Lock()
	e, ok := ledgerCache[key]
	if !ok || (e.day != "" && e.day != day) {
		e = ledgerEntry{failed: true, meta: UsageFetchMeta{Supported: true}}
	} else if now.Sub(e.at) < ledgerTTL {
		ledgerMu.Unlock()
		return e
	}
	if f := ledgerInflight[key]; f != nil && f.day == day {
		ledgerMu.Unlock()
		if cached {
			return e
		}
		<-f.done
		return f.result
	}
	f := &ledgerFlight{day: day, done: make(chan struct{})}
	ledgerInflight[key] = f
	ledgerMu.Unlock()
	refresh := func() {
		defer func() {
			if recover() != nil {
				f.result = ledgerEntry{day: day, at: now, failed: true, meta: UsageFetchMeta{Supported: true, Error: "ledger refresh failed"}}
				shared.Log("error", "ledger refresh failed", nil)
			}
			ledgerMu.Lock()
			if ledgerInflight[key] == f {
				ledgerCache[key] = f.result
				delete(ledgerInflight, key)
			}
			close(f.done)
			ledgerMu.Unlock()
		}()
		f.result = load()
	}
	if cached {
		go refresh()
		return e
	}
	refresh()
	return f.result
}

func (e ledgerEntry) total() (float64, bool) {
	if e.failed || (e.meta.Supported && !e.meta.Complete) {
		return 0, false
	}
	return e.credit, true
}

// TodayConsumedFromAPILedger only reports success for a complete official walk.
func TodayConsumedFromAPILedger(acc *core.Account) (float64, bool) {
	return todayLedger(acc, false).total()
}

// TodayConsumedFromAPILedgerCached serves same-day totals without blocking.
func TodayConsumedFromAPILedgerCached(acc *core.Account) (float64, bool) {
	return todayLedger(acc, true).total()
}

// ApplyTodayConsumedCached explicitly clears old numbers when polling finds
// incomplete coverage. A subtotal is never interchangeable with a total.
func ApplyTodayConsumedCached(view map[string]any, acc *core.Account) {
	view["today_consumed"], view["today_consumed_partial"] = nil, nil
	view["today_consumed_status"] = "unknown"
	if acc != nil && acc.Provider == core.ProviderCodeArts {
		total, complete := localCreditHistory(acc).consumedOn(shared.TodayCST())
		if complete {
			view["today_consumed"], view["today_consumed_status"] = total, "local"
		} else {
			view["today_consumed_partial"], view["today_consumed_status"] = total, "partial"
		}
		view["today_consumed_meta"] = UsageFetchMeta{Supported: false, Complete: complete, Truncated: !complete}
		return
	}
	e := todayLedger(acc, true)
	view["today_consumed_meta"] = e.meta
	if v, ok := e.total(); ok {
		view["today_consumed"], view["today_consumed_status"] = v, "complete"
	} else if e.meta.Fetched > 0 {
		view["today_consumed_partial"], view["today_consumed_status"] = e.credit, "partial"
	}
}
