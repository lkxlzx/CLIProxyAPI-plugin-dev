package internal

import (
	"encoding/json"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
)

// A cold infoengine cache (e.g. after process restart) or sustained upstream
// failure must restore the last VALID credit snapshot from the sidecar store
// instead of showing 0 for an enabled account.
func TestCreditLastGoodPersistsAndRestores(t *testing.T) {
	provider, uid := "workbuddy-cn", "uid-restore-fixture"
	// Isolate the sidecar: save/restore the in-memory cache around the test.
	creditLastGoodMu.Lock()
	prev := creditLastGood
	creditLastGood = &creditLastGoodFile{Version: 1, Items: map[string]json.RawMessage{}}
	creditLastGoodMu.Unlock()
	defer func() {
		creditLastGoodMu.Lock()
		creditLastGood = prev
		creditLastGoodMu.Unlock()
	}()

	if got := CreditLastGoodLoad(provider, uid); got != nil {
		t.Fatalf("expected empty store, got %+v", got)
	}
	good := &core.CreditSnapshot{Remain: 2779, Used: 90.09, Size: 2869.09, Percent: 96}
	good.Finalize()
	CreditLastGoodSave(provider, uid, good)

	got := CreditLastGoodLoad(provider, uid)
	if got == nil || got.Remain != 2779 {
		t.Fatalf("restored snapshot = %+v, want remain 2779", got)
	}
	if got.Percent != good.Percent || got.UsedPercent != good.UsedPercent {
		t.Errorf("restored percentages = %v/%v want %v/%v", got.Percent, got.UsedPercent, good.Percent, good.UsedPercent)
	}

	// An all-zero / empty snapshot must never overwrite the last good one.
	CreditLastGoodSave(provider, uid, &core.CreditSnapshot{})
	CreditLastGoodSave(provider, uid, nil)
	got = CreditLastGoodLoad(provider, uid)
	if got == nil || got.Remain != 2779 {
		t.Fatalf("zero snapshot clobbered last-good: %+v", got)
	}
}

// A fully-spent account (remain=0, size>0) is a legitimate state and must be
// persisted, unlike an empty all-zero snapshot.
func TestCreditLastGoodKeepsFullySpentBalance(t *testing.T) {
	provider, uid := "workbuddy", "uid-spent-fixture"
	creditLastGoodMu.Lock()
	prev := creditLastGood
	creditLastGood = &creditLastGoodFile{Version: 1, Items: map[string]json.RawMessage{}}
	creditLastGoodMu.Unlock()
	defer func() {
		creditLastGoodMu.Lock()
		creditLastGood = prev
		creditLastGoodMu.Unlock()
	}()
	CreditLastGoodSave(provider, uid, &core.CreditSnapshot{Remain: 0, Used: 500, Size: 500})
	got := CreditLastGoodLoad(provider, uid)
	if got == nil || got.Used != 500 || got.Size != 500 {
		t.Fatalf("fully-spent snapshot lost: %+v", got)
	}
	CreditLastGoodSave(provider, uid, &core.CreditSnapshot{ConfirmedZero: true, Updated: "2026-12-26 08:00:00"})
	CreditLastGoodSave(provider, uid, &core.CreditSnapshot{})
	if got := CreditLastGoodLoad(provider, uid); got == nil || !got.ConfirmedZero || got.Size != 0 || got.Updated == "" {
		t.Fatalf("confirmed zero snapshot lost: %+v", got)
	}
}
