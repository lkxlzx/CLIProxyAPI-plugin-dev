package internal

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

func TestUsageGenerationInvalidation(t *testing.T) {
	for _, order := range []string{"old-first", "new-first"} {
		t.Run(order, func(t *testing.T) {
			acc := &core.Account{Provider: core.ProviderWBCN, UID: "mock-generation"}
			defer InvalidateUsageFlowCache(acc)
			start, end := "2026-12-26 00:00:00", "2026-12-26 23:59:59"
			key := usageFlowKey(acc, start, end)
			launch := func(label string) (chan struct{}, chan struct{}) {
				started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
				go func() {
					defer close(done)
					cachedUsageFlow(acc, start, end, func() ([]UsageRow, string, map[string]any) {
						close(started)
						<-release
						return []UsageRow{{Note: label}}, "official", map[string]any{"snapshot_id": label}
					})
				}()
				select {
				case <-started:
				case <-time.After(time.Second):
					t.Fatal("reused invalidated flight")
				}
				return release, done
			}
			old, oldDone := launch("old")
			if order == "old-first" {
				InvalidateUsageFlowCache(acc)
			} else {
				InvalidateUsageFlowCache(nil)
			}
			fresh, freshDone := launch("fresh")
			if order == "old-first" {
				close(old)
				<-oldDone
				usageFlowMu.Lock()
				flight := usageFlowSF[key]
				_, cached := usageFlowCache[key]
				usageFlowMu.Unlock()
				if flight == nil || cached {
					t.Error("old completion removed new registration or repopulated cache")
				}
				close(fresh)
				<-freshDone
			} else {
				close(fresh)
				<-freshDone
				close(old)
				<-oldDone
			}
			read := func() []UsageRow {
				rows, _, _ := cachedUsageFlow(acc, start, end, func() ([]UsageRow, string, map[string]any) { t.Fatal("unexpected reload"); return nil, "", nil })
				return rows
			}
			if rows := read(); len(rows) != 1 || rows[0].Note != "fresh" {
				t.Fatalf("cached rows=%+v", rows)
			} else {
				rows[0].Note = "mutated"
			}
			if read()[0].Note != "fresh" {
				t.Fatal("caller mutated shared snapshot")
			}
		})
	}
}

func TestUsageGenerationSnapshotIdentity(t *testing.T) {
	acc := &core.Account{Provider: core.ProviderCodeArts, UID: "mock-snapshots"}
	defer InvalidateUsageFlowCache(acc)
	read := func(start string) any {
		rows, source, meta := CachedMergedCreditHistoryDetailed(acc, start, "2026-12-26 23:59:59")
		if source != "local" || rows == nil || len(rows) != 0 {
			t.Fatalf("local empty window: %s %+v", source, rows)
		}
		return meta["snapshot_id"]
	}
	id := read("2026-12-26 00:00:00")
	if id == nil || read("2026-12-26 00:00:00") != id || read("2026-12-20 00:00:00") == id {
		t.Fatal("snapshot did not bind to window")
	}
	InvalidateUsageFlowCache(acc)
	if read("2026-12-26 00:00:00") == id {
		t.Fatal("invalidation reused same-second snapshot")
	}
}

func TestLedgerTodayInvalidatedFlightAndMidnight(t *testing.T) {
	acc := &core.Account{Provider: core.ProviderWBIntl, UID: "mock-ledger-flight"}
	defer InvalidateLedgerCache(acc)
	start, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	now := shared.NowCST()
	result := func(credit float64) ledgerEntry {
		return todayLedgerResult(usagePageResult{complete: true, totalKnown: true, total: 1, pages: 1, rows: []UsageRow{{Amount: -credit}}}, nil, now)
	}
	go func() {
		defer close(done)
		readTodayLedger(acc, false, now, func() ledgerEntry { close(start); <-release; return result(1) })
	}()
	<-start
	InvalidateLedgerCache(acc)
	second := make(chan ledgerEntry, 1)
	go func() { second <- readTodayLedger(acc, false, now, func() ledgerEntry { return result(2) }) }()
	var fresh ledgerEntry
	select {
	case fresh = <-second:
	case <-time.After(time.Second):
		t.Error("new daily read joined the invalidated flight")
	}
	close(release)
	<-done
	if fresh.credit != 2 {
		t.Fatalf("new generation=%+v", fresh)
	}
	if v, ok := TodayConsumedFromAPILedgerCached(acc); !ok || v != 2 {
		t.Fatalf("old flight overwrote cache: %v %v", v, ok)
	}
	day2 := now.AddDate(0, 0, 1)
	cold := readTodayLedger(acc, true, day2, func() ledgerEntry { return todayLedgerResult(usagePageResult{}, nil, day2) })
	if !cold.failed || cold.credit != 0 {
		t.Fatalf("served previous CST day: %+v", cold)
	}
}

// A caller already waiting at the instant of invalidation must re-read the
// current generation, even while the original leader is still blocked.
func TestUsageGenerationWaitingReaders(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		acc := &core.Account{Provider: core.ProviderWBCN, UID: "mock-flow-waiter"}
		defer InvalidateUsageFlowCache(acc)
		release := make(chan struct{})
		go cachedUsageFlow(acc, "a", "b", func() ([]UsageRow, string, map[string]any) {
			<-release
			return nil, "old", nil
		})
		synctest.Wait()
		result := make(chan string, 1)
		go func() {
			_, source, _ := cachedUsageFlow(acc, "a", "b", func() ([]UsageRow, string, map[string]any) {
				return nil, "new", nil
			})
			result <- source
		}()
		synctest.Wait()
		if len(result) > 0 {
			t.Error("concurrent callers did not coalesce")
		}
		InvalidateUsageFlowCache(acc)
		synctest.Wait()
		select {
		case got := <-result:
			if got != "new" {
				t.Errorf("waiter got %s", got)
			}
		default:
			t.Error("waiter still blocked on old generation")
		}
		close(release)
		synctest.Wait()
	})
}
