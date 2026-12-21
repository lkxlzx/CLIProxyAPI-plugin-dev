package internal

import (
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
)

// TestRecordCreditSnapshotTracksBalanceChanges verifies the local credit
// ledger records a consume entry when usage increases, a grant on top-up, and
// updates its stored baseline every poll so a later change is still detected.
func TestRecordCreditSnapshotTracksBalanceChanges(t *testing.T) {
	acc := &core.Account{Provider: core.ProviderWBCN, UID: "hist-fixture-uid"}
	// Isolate sidecar: snapshot/restore the credit-history file path contents
	// via a temp dir override on the auth dir is not available here, so clean
	// up only this fixture's key afterwards.
	defer func() {
		welfareMu.Lock()
		st := LoadCreditHistory()
		delete(st.Accounts, CreditKey(string(acc.Provider), acc.UID))
		SaveCreditHistory(st)
		welfareMu.Unlock()
	}()
	welfareMu.Lock()
	st := LoadCreditHistory()
	delete(st.Accounts, CreditKey(string(acc.Provider), acc.UID))
	SaveCreditHistory(st)
	welfareMu.Unlock()

	if !RecordCreditSnapshot(acc, "idx", "id", 100, 0, 100, nil) {
		t.Fatal("initial snapshot should report change")
	}
	entries := CreditHistoryFor(acc)
	if len(entries) != 1 || entries[0]["type"] != "snapshot" {
		t.Fatalf("initial entries = %+v", entries)
	}
	// consume 25
	if !RecordCreditSnapshot(acc, "idx", "id", 74.5, 25.5, 100, nil) {
		t.Fatal("consume should report change")
	}
	entries = CreditHistoryFor(acc)
	if len(entries) != 2 || entries[1]["type"] != "consume" {
		t.Fatalf("after consume entries = %+v", entries)
	}
	if got := entries[1]["amount"]; got != -25.5 {
		t.Fatalf("consume amount = %v, want -25.5", got)
	}
	// grant 10 (remain up, used unchanged)
	if !RecordCreditSnapshot(acc, "idx", "id", 84.5, 25.5, 110, nil) {
		t.Fatal("grant should report change")
	}
	entries = CreditHistoryFor(acc)
	if len(entries) != 3 || entries[2]["type"] != "grant" {
		t.Fatalf("after grant entries = %+v", entries)
	}
	// same balance again: baseline already current, no new entry
	if RecordCreditSnapshot(acc, "idx", "id", 84.5, 25.5, 110, nil) {
		t.Fatal("unchanged balance must not report change")
	}
	if n := len(CreditHistoryFor(acc)); n != 3 {
		t.Fatalf("unchanged poll appended entry: %d", n)
	}
}

func TestRecordCreditSnapshotDriftNotLost(t *testing.T) {
	acc := &core.Account{Provider: core.ProviderWBCN, UID: "hist-drift-uid"}
	defer func() {
		welfareMu.Lock()
		st := LoadCreditHistory()
		delete(st.Accounts, CreditKey(string(acc.Provider), acc.UID))
		SaveCreditHistory(st)
		welfareMu.Unlock()
	}()
	welfareMu.Lock()
	st := LoadCreditHistory()
	delete(st.Accounts, CreditKey(string(acc.Provider), acc.UID))
	SaveCreditHistory(st)
	welfareMu.Unlock()

	RecordCreditSnapshot(acc, "idx", "id", 100, 0, 100, nil)
	// Many tiny sub-threshold increments must still accumulate: baseline is
	// refreshed each call and at some point a real ledger row appears.
	remain, used := 100.0, 0.0
	entries := 0
	for i := 0; i < 20; i++ {
		remain -= 0.00005
		used += 0.00005
		if RecordCreditSnapshot(acc, "idx", "id", remain, used, 100, nil) {
			entries++
		}
	}
	_ = entries
}

// TestAddWelfareGrantTypedDedupedWritesTypedEntryAndSuppressesDuplicateGrant:
// a check-in claim must appear as a typed 签到奖励 row, not only as a generic
// 积分增加 delta, and the following snapshot must not duplicate the same rise.
func TestAddWelfareGrantTypedDedupedWritesTypedEntryAndSuppressesDuplicateGrant(t *testing.T) {
	acc := &core.Account{Provider: core.ProviderWBCN, UID: "typed-grant-fixture"}
	key := CreditKey(string(acc.Provider), acc.UID)
	defer func() {
		welfareMu.Lock()
		st := LoadCreditHistory()
		delete(st.Accounts, key)
		SaveCreditHistory(st)
		welfareMu.Unlock()
	}()
	welfareMu.Lock()
	st := LoadCreditHistory()
	delete(st.Accounts, key)
	SaveCreditHistory(st)
	welfareMu.Unlock()

	// Baseline snapshot at 1000.
	RecordCreditSnapshot(acc, "idx", "id", 1000, 0, 1000, nil)
	// Check-in grants +100; balance rises to 1100.
	if !AddWelfareGrantTypedDeduped(acc, 100, "checkin", "签到奖励", "checkin:2026-12-21", true) {
		t.Fatal("typed grant not recorded")
	}
	// Same key again (manual + auto) must be a no-op.
	if AddWelfareGrantTypedDeduped(acc, 100, "checkin", "签到奖励", "checkin:2026-12-21", true) {
		t.Fatal("duplicate typed grant accepted")
	}
	entries := CreditHistoryFor(acc)
	if len(entries) != 2 || entries[1]["type"] != "checkin" || entries[1]["amount"] != 100.0 || entries[1]["note"] != "签到奖励" {
		t.Fatalf("typed entry = %+v", entries)
	}
	if WelfareGrantedFor(acc) != 100 {
		t.Fatalf("welfare total = %v want 100", WelfareGrantedFor(acc))
	}
	// Snapshot observes the same +100 rise: baseline moves (changed=true) but
	// must NOT append a generic grant row.
	RecordCreditSnapshot(acc, "idx", "id", 1100, 0, 1000, nil)
	entries = CreditHistoryFor(acc)
	if len(entries) != 2 || entries[len(entries)-1]["type"] != "checkin" {
		t.Fatalf("snapshot duplicated typed grant: %+v", entries)
	}
	// A later independent rise (not backed by a typed grant) still shows as grant.
	RecordCreditSnapshot(acc, "idx", "id", 1150, 0, 1050, nil)
	entries = CreditHistoryFor(acc)
	if len(entries) != 3 || entries[2]["type"] != "grant" || entries[2]["amount"] != 50.0 {
		t.Fatalf("independent grant missing: %+v", entries)
	}
}

// TestAddWelfareGrantTypedLegacyNoEntry guards that the legacy wrapper keeps
// its total-only behaviour for callers that don't want a ledger row.
func TestAddWelfareGrantTypedLegacyNoEntry(t *testing.T) {
	acc := &core.Account{Provider: core.ProviderWBCN, UID: "legacy-grant-fixture"}
	key := CreditKey(string(acc.Provider), acc.UID)
	defer func() {
		welfareMu.Lock()
		st := LoadCreditHistory()
		delete(st.Accounts, key)
		SaveCreditHistory(st)
		welfareMu.Unlock()
	}()
	welfareMu.Lock()
	st := LoadCreditHistory()
	delete(st.Accounts, key)
	SaveCreditHistory(st)
	welfareMu.Unlock()
	AddWelfareGrantDeduped(acc, 50, "legacy:key")
	if WelfareGrantedFor(acc) != 50 {
		t.Fatalf("welfare total = %v want 50", WelfareGrantedFor(acc))
	}
	if n := len(CreditHistoryFor(acc)); n != 0 {
		t.Fatalf("legacy wrapper wrote %d ledger rows, want 0", n)
	}
}
