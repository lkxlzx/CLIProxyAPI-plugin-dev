package schedule

import (
	"testing"
	"time"
)

// TestReservationReleaseByRequestID locks in the fix for the quota leak: the
// reservation map key must be the SAME RequestID usage.handle deletes, so a
// reservation made under account A is released by A's usage report and never
// inflates pending tokens for the rest of the TTL.
func TestReservationReleaseByRequestID(t *testing.T) {
	resetReservations()
	defer resetReservations()

	key := "uid:idx-1"
	now := time.Now()
	const reqID = "req-abc-123"
	quotaResMu.Lock()
	quotaReservations[reqID] = tokenQuotaReservation{
		RequestID: reqID, Key: key, Model: "glm", Tokens: 1000,
		ExpiresAt: now.Add(15 * time.Minute),
	}
	quotaResMu.Unlock()

	if got := quotaPendingTokens(key, "glm", now); got != 1000 {
		t.Fatalf("pending before release=%d want 1000", got)
	}
	// What HandleUsageRecord does: delete by rec.RequestID.
	quotaResMu.Lock()
	delete(quotaReservations, reqID)
	quotaResMu.Unlock()
	if got := quotaPendingTokens(key, "glm", now); got != 0 {
		t.Fatalf("pending after release=%d want 0", got)
	}
}

// TestReservationSyntheticKeyExpires asserts that a reservation created without
// a host RequestID is swept once its short TTL passes (bounds the leak).
func TestReservationSyntheticKeyExpires(t *testing.T) {
	resetReservations()
	defer resetReservations()

	now := time.Now()
	synthetic := "nores|uid:idx-2|20260101120000.000000000"
	quotaResMu.Lock()
	quotaReservations[synthetic] = tokenQuotaReservation{
		RequestID: synthetic, Key: "uid:idx-2", Model: "glm", Tokens: 500,
		ExpiresAt: now.Add(60 * time.Second),
	}
	quotaResMu.Unlock()

	if got := quotaPendingTokens("uid:idx-2", "glm", now); got != 500 {
		t.Fatalf("pending before expiry=%d want 500", got)
	}
	// A later sweep (triggered by any intercept) must drop it.
	later := now.Add(2 * time.Minute)
	if got := quotaPendingTokens("uid:idx-2", "glm", later); got != 0 {
		t.Fatalf("pending after TTL=%d want 0", got)
	}
}

// TestReservationIsolatedPerAccount guards against the "uid:" collapse: two
// accounts' pending tokens must never be summed together.
func TestReservationIsolatedPerAccount(t *testing.T) {
	resetReservations()
	defer resetReservations()

	now := time.Now()
	quotaResMu.Lock()
	quotaReservations["r1"] = tokenQuotaReservation{RequestID: "r1", Key: "uid:a", Model: "m", Tokens: 300, ExpiresAt: now.Add(time.Minute)}
	quotaReservations["r2"] = tokenQuotaReservation{RequestID: "r2", Key: "uid:b", Model: "m", Tokens: 700, ExpiresAt: now.Add(time.Minute)}
	quotaResMu.Unlock()

	if got := quotaPendingTokens("uid:a", "m", now); got != 300 {
		t.Fatalf("account a pending=%d want 300", got)
	}
	if got := quotaPendingTokens("uid:b", "m", now); got != 700 {
		t.Fatalf("account b pending=%d want 700", got)
	}
}

func resetReservations() {
	quotaResMu.Lock()
	quotaReservations = map[string]tokenQuotaReservation{}
	quotaResMu.Unlock()
}