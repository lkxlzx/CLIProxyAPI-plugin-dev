package internal

import (
	"testing"
)

func TestAccountCheckTimeIsSeparateFromRequestStatus(t *testing.T) {
	RecordAccountCheck("check-idx-1")
	ts, ok := LastAccountCheck("check-idx-1")
	if !ok || ts.IsZero() {
		t.Fatal("recorded check time missing")
	}
	if _, ok := LastAccountCheck("other-idx"); ok {
		t.Fatal("unrelated account should have no check time")
	}
}
