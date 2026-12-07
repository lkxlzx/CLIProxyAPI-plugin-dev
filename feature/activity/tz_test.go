package activity

import (
	"testing"
	"time"
)

// nextRunFor must reason in CST regardless of the host timezone. A UTC host at
// 23:00 (= CST next-day 07:00) with a 09:00 schedule must target that CST day's
// 09:00, not compute against UTC wall-clock.
func TestNextRunForUsesCST(t *testing.T) {
	utc := time.UTC
	// 2026-12-04 23:00 UTC == 2026-12-05 07:00 CST
	now := time.Date(2026, 12, 4, 23, 0, 0, 0, utc)
	cfg := autoClaimConfig{Enabled: true, Time: "09:00"}
	got := nextRunFor(cfg, now)
	if got == "" {
		t.Fatal("empty next")
	}
	parsed, err := time.Parse(time.RFC3339, got)
	if err != nil {
		t.Fatalf("bad rfc3339 %q: %v", got, err)
	}
	// Expect 2026-12-05 09:00 CST.
	want := time.Date(2026, 12, 5, 9, 0, 0, 0, time.FixedZone("CST", 8*3600))
	if !parsed.Equal(want) {
		t.Fatalf("nextRunFor=%v (CST %v), want %v", parsed, parsed.In(time.FixedZone("CST", 8*3600)), want)
	}
}
