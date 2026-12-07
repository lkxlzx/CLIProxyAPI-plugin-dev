package infoengine

import (
	"testing"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

func TestIdleCreditsFresh(t *testing.T) {
	// Pin the base clock to CST. The product interprets CycleEnd strings as
	// shared.CSTLoc; a bare time.Now() follows the machine zone, so on a UTC CI
	// runner `now` and the parsed expiry land 8h apart and the tick math breaks.
	// This test must be independent of the host zone.
	now := time.Now().In(shared.CSTLoc)
	fetched := now // assume fetched just now

	expSoon := now.Add(1 * time.Minute).Format("2006-01-02 15:04:05")
	snapSoon := &core.CreditSnapshot{Packages: []core.CreditPackage{{Name: "p", Remain: 100, CycleEnd: expSoon}}}
	if !idleCreditsFresh(snapSoon, now, fetched) {
		t.Fatalf("A before expiry should be fresh")
	}

	// Parse in the SAME location the product uses (shared.CSTLoc), not time.Local:
	// CI runs in UTC while the product interprets expiry strings as Asia/Shanghai,
	// an 8h offset that flips the tick math and makes this test fail.
	expTime, _ := time.ParseInLocation("2006-01-02 15:04:05", expSoon, shared.CSTLoc)
	afterTick := nextGlobalTickAfter(expTime).Add(1 * time.Millisecond)
	if idleCreditsFresh(snapSoon, afterTick, fetched) {
		t.Fatalf("B after tick (not yet refetched) should be stale")
	}
	// After we DID refetch at/after that tick -> fresh again (no perpetual refetch).
	if !idleCreditsFresh(snapSoon, afterTick, afterTick) {
		t.Fatalf("C after refetch should be fresh (no perpetual)")
	}

	// Already-expired package that was fetched AFTER its rollover -> hold.
	expPast := now.Add(-1 * time.Hour).Format("2006-01-02 15:04:05")
	snapPast := &core.CreditSnapshot{Packages: []core.CreditPackage{{Name: "p", Remain: 100, CycleEnd: expPast}}}
	if !idleCreditsFresh(snapPast, now, now) {
		t.Fatalf("D old-expired should hold")
	}

	// Multi: nearest future = expSoon -> stale right after its tick.
	expFar := now.Add(10 * time.Minute).Format("2006-01-02 15:04:05")
	snapMulti := &core.CreditSnapshot{Packages: []core.CreditPackage{
		{Name: "far", Remain: 50, CycleEnd: expFar},
		{Name: "soon", Remain: 50, CycleEnd: expSoon},
	}}
	if idleCreditsFresh(snapMulti, afterTick, fetched) {
		t.Fatalf("E multi nearest expiry -> stale after tick")
	}
}

func TestNextGlobalTickAfter(t *testing.T) {
	base := time.UnixMilli(1_700_000_000_000)
	got := nextGlobalTickAfter(base)
	if got.UnixMilli()%2500 != 0 {
		t.Fatalf("not on 2.5s grid")
	}
	if !got.After(base) || got.Sub(base) > 2500*time.Millisecond {
		t.Fatalf("bad delta %v", got.Sub(base))
	}
}
