package internal

import (
	"testing"
)

func TestPageSignatureDistinguishesRows(t *testing.T) {
	a := []UsageRow{{RequestID: "r1", Time: "2026-12-24 01:00:00", Type: "consume", Model: "m"}}
	b := []UsageRow{{RequestID: "r2", Time: "2026-12-24 01:00:00", Type: "consume", Model: "m"}}
	if pageSignature(a) == pageSignature(b) {
		t.Fatal("different request ids produced the same page signature")
	}
	if pageSignature(a) != pageSignature(a) {
		t.Fatal("same page signature is unstable")
	}
	// Rows without request ids still fingerprint by content.
	c := []UsageRow{{Time: "2026-12-24 02:00:00", Type: "consume", Note: "n"}}
	d := []UsageRow{{Time: "2026-12-24 02:00:00", Type: "consume", Note: "n"}}
	if pageSignature(c) != pageSignature(d) {
		t.Fatal("identical content rows must match")
	}
}

func TestUsageSnapshotIDStableForSameInputs(t *testing.T) {
	a := usageSnapshotID(nil, "2026-12-01 00:00:00", "2026-12-24 23:59:59", "2026-12-24 10:00:00")
	b := usageSnapshotID(nil, "2026-12-01 00:00:00", "2026-12-24 23:59:59", "2026-12-24 10:00:00")
	if a == "" || a != b {
		t.Fatalf("snapshot id unstable: %q vs %q", a, b)
	}
	c := usageSnapshotID(nil, "2026-12-01 00:00:00", "2026-12-24 23:59:59", "2026-12-24 10:00:01")
	if a == c {
		t.Fatal("different as_of must change snapshot id")
	}
}
