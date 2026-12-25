package internal

import (
	"testing"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
)

// The 最近请求 column must show the exact last request time, never a 10-minute
// host bucket label like "09:00-09:10". In-memory plugin status wins; when
// absent the newest host bucket is converted to its end instant.
func TestLastRequestFromEntryExactWins(t *testing.T) {
	now := time.Now()
	RecordRequestStatus("test-exact-index", "", "ok", 200, "")
	defer func() {
		reqStatusMu.Lock()
		delete(reqStatuses, "index:test-exact-index")
		delete(reqStatuses, "id:test-exact-index")
		reqStatusMu.Unlock()
	}()
	e := hostauth.HostAuthEntry{
		AuthIndex: "test-exact-index",
		Success:   1,
		RecentRequests: []hostauth.HostRecentRequest{
			{Time: "09:00-09:10", Success: 1},
		},
	}
	got, hasAny := LastRequestFromEntry(e)
	if !hasAny || got == "09:00-09:10" {
		t.Fatalf("got %q hasAny=%v, want exact RFC3339 timestamp", got, hasAny)
	}
	ts, err := time.Parse(time.RFC3339, got)
	if err != nil {
		t.Fatalf("not RFC3339: %q (%v)", got, err)
	}
	if now.Sub(ts) > 5*time.Second || ts.Sub(now) > time.Second {
		t.Fatalf("timestamp %v is not near now %v", ts, now)
	}
}

func TestLastRequestFromEntryBucketEndFallback(t *testing.T) {
	now := time.Date(2026, 12, 18, 9, 20, 0, 0, time.Local)
	t0, ok := recentBucketEnd("09:00-09:10", now)
	if !ok || t0.Format("15:04") != "09:10" {
		t.Fatalf("bucket end = %v ok=%v, want 09:10", t0, ok)
	}
	if _, ok := recentBucketEnd("not-a-bucket", now); ok {
		t.Fatal("malformed label should not parse")
	}

	e := hostauth.HostAuthEntry{
		AuthIndex: "test-bucket-fallback",
		Success:   1,
		RecentRequests: []hostauth.HostRecentRequest{
			{Time: "08:00-08:10"},
			{Time: "09:00-09:10", Success: 2, Failed: 1},
			{Time: "09:10-09:20"},
		},
	}
	// Use the injectable clock: with the real clock falling inside 09:00–09:10
	// the bucket end is capped to "now" and its minute is not 10.
	got, hasAny := lastRequestFromEntryAt(e, now)
	if !hasAny || got == "09:00-09:10" {
		t.Fatalf("got %q hasAny=%v, want point-in-time fallback", got, hasAny)
	}
	ts, err := time.Parse(time.RFC3339, got)
	if err != nil {
		t.Fatalf("not RFC3339: %q (%v)", got, err)
	}
	// The bucket "09:00-09:10" ends at 09:10 on the fallback day (today, or
	// yesterday if 09:10 is still in the future). Its minute must be 10.
	if ts.Minute() != 10 {
		t.Errorf("bucket end minute = %d, want 10 (time %v)", ts.Minute(), ts)
	}
}
