package internal

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_cn"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_intl"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

func TestLedgerTotalPresence(t *testing.T) {
	for _, tc := range []struct {
		body           string
		known, invalid bool
	}{
		{`{"data":[],"total":0}`, true, false},
		{`{"data":[]}`, false, false},
		{`{"data":[],"total":null}`, false, false},
		{`{"data":[],"total":-1}`, false, true},
		{`{"total":0}`, false, true},
		{`{"total":0,"data":null}`, false, true},
	} {
		raw := []byte(`{"code":0,"data":` + tc.body + `}`)
		cn, cnErr := wb_cn.ParseUsagePage(raw)
		intl, intlErr := wb_intl.ParseUsagePage(raw)
		if (cnErr != nil) != tc.invalid || (intlErr != nil) != tc.invalid || (!tc.invalid && (cn.TotalKnown != tc.known || intl.TotalKnown != tc.known)) {
			t.Errorf("%s: CN=%+v err=%v intl=%+v err=%v", tc.body, cn, cnErr, intl, intlErr)
		}
	}
}

func TestLedgerWalkBoundaries(t *testing.T) {
	for _, n := range []int{0, 199, 200, 201, 3999, 4000, 4001} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			got, err := walkUsagePages(time.Now, func(page int, timeout time.Duration) ([]UsageRow, int, bool, error) {
				if timeout <= 0 || timeout > usagePageTimeout {
					t.Fatalf("timeout=%s", timeout)
				}
				start := (page - 1) * usageDetailPageSize
				rows := make([]UsageRow, min(usageDetailPageSize, n-start))
				for i := range rows {
					rows[i] = UsageRow{RequestID: fmt.Sprint(start + i), Amount: -1}
				}
				return rows, n, true, nil
			})
			if err != nil || got.complete != (n <= 4000) || got.truncated != (n > 4000) || !got.totalKnown || got.total != n || len(got.rows) != min(n, 4000) {
				t.Fatalf("n=%d rows=%d complete=%t reason=%s err=%v", n, len(got.rows), got.complete, got.reason, err)
			}
			e := todayLedgerResult(got, err, shared.NowCST())
			if e.credit != float64(min(n, 4000)) || e.meta.Complete != got.complete {
				t.Fatalf("entry=%+v", e)
			}
		})
	}
}

func TestLedgerWalkIncomplete(t *testing.T) {
	for _, tc := range []struct {
		name  string
		rows  int
		known bool
	}{
		{"unknown empty", 0, false}, {"unknown", 1, false}, {"unknown cap", 20, false},
		{"early empty", 1, true}, {"duplicate", 1, true}, {"cycle", 2, true},
		{"failure", 1, true}, {"budget", 1, true}, {"inconsistent", 2, false},
		{"changed", 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := shared.NowCST()
			got, err := walkUsagePages(func() time.Time { return now }, func(page int, timeout time.Duration) ([]UsageRow, int, bool, error) {
				total, known := 3, true
				if tc.name == "unknown" || tc.name == "unknown cap" || tc.name == "unknown empty" {
					total, known = 0, false
				}
				if tc.name == "budget" {
					now = now.Add(usageWalkBudget)
				}
				if tc.name == "unknown empty" || page > 1 && (tc.name == "early empty" || tc.name == "unknown") {
					return nil, total, known, nil
				}
				if tc.name == "failure" && page > 1 {
					return nil, 0, false, errors.New("mock failure")
				}
				if tc.name == "duplicate" || tc.name == "cycle" && page == 3 {
					page = 1
				}
				if tc.name == "inconsistent" {
					if page > 2 {
						return nil, 0, true, nil
					}
					total = 0
				}
				if tc.name == "changed" && page > 1 {
					total = 2
				}
				return []UsageRow{{RequestID: fmt.Sprint(page), Amount: -2}}, total, known, nil
			})
			if got.complete || len(got.rows) != tc.rows || got.totalKnown != tc.known || (got.reason == "" && err == nil) {
				t.Fatalf("result=%+v err=%v", got, err)
			}
			e := todayLedgerResult(got, err, now)
			if e.meta.Complete || e.meta.Fetched != tc.rows || e.credit != float64(tc.rows*2) {
				t.Fatalf("entry=%+v", e)
			}
		})
	}
}

func TestLedgerGrantSnapshotCoverage(t *testing.T) {
	start, end := "2026-12-26 00:00:00", "2026-12-26 23:59:59"
	snap := &core.CreditSnapshot{Updated: "2026-12-25 12:00:00", Packages: []core.CreditPackage{{GrantSource: "daily_checkin", Size: 10, CycleStart: "2026-12-25 09:00:00"}}}
	rows, meta := grantSnapshotRows(snap, start, end)
	if len(rows) != 0 || !meta.OK || meta.Complete || meta.AsOf != snap.Updated || meta.Coverage == start+".."+end || meta.Error == "" {
		t.Fatalf("yesterday: %+v %+v", rows, meta)
	}
	snap.Updated = "2026-12-26 10:00:00"
	snap.Packages = append(snap.Packages, core.CreditPackage{GrantSource: "daily_checkin", Size: 11, CycleEnd: "2026-12-26 01:00:00"}, core.CreditPackage{GrantSource: "daily_checkin", Size: 12, CycleStart: "2026-12-26 invalid"})
	rows, meta = grantSnapshotRows(snap, "2026-11-27 00:00:00", end)
	if len(rows) != 1 || rows[0].Amount != 10 || !meta.OK || meta.Complete || meta.Error == "" || meta.Rows != 1 {
		t.Fatalf("invalid dates: %+v %+v", rows, meta)
	}
	snap.Packages = []core.CreditPackage{}
	rows, meta = grantSnapshotRows(snap, start, end)
	if len(rows) != 0 || !meta.OK || meta.Complete {
		t.Fatalf("empty package snapshot: %+v %+v", rows, meta)
	}
}

func TestLedgerTodayStatusAndLocal(t *testing.T) {
	acc := &core.Account{Provider: core.ProviderWBCN, UID: "mock-today-status"}
	key := ledgerKey(acc)
	t.Cleanup(func() { InvalidateLedgerCache(acc) })
	for _, tc := range []struct {
		status         string
		page           usagePageResult
		total, partial any
	}{
		{"unknown", usagePageResult{}, nil, nil},
		{"partial", usagePageResult{rows: []UsageRow{{Amount: -2.5}, {Amount: 1}}, truncated: true, pages: 1}, nil, 2.5},
		{"complete", usagePageResult{complete: true, totalKnown: true, pages: 1}, float64(0), nil},
	} {
		e := todayLedgerResult(tc.page, nil, shared.NowCST())
		ledgerMu.Lock()
		ledgerCache[key] = e
		ledgerMu.Unlock()
		view := map[string]any{"today_consumed": 99, "today_consumed_partial": 99}
		ApplyTodayConsumedCached(view, acc)
		if view["today_consumed_status"] != tc.status || view["today_consumed"] != tc.total || view["today_consumed_partial"] != tc.partial {
			t.Fatalf("%s: %+v", tc.status, view)
		}
		if _, ok := TodayConsumedFromAPILedgerCached(acc); ok != (tc.status == "complete") {
			t.Fatalf("legacy result for %s: ok=%t", tc.status, ok)
		}
		if _, ok := TodayConsumedFromAPILedger(acc); ok != (tc.status == "complete") {
			t.Fatalf("blocking result for %s: ok=%t", tc.status, ok)
		}
	}
	view := map[string]any{}
	ApplyTodayConsumedCached(view, &core.Account{Provider: core.ProviderCodeArts, UID: "mock-ca-local"})
	if view["today_consumed_status"] != "local" || view["today_consumed"] != float64(0) {
		t.Fatalf("local=%+v", view)
	}
}
