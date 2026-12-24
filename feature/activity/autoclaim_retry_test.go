package activity

import (
	"errors"
	"testing"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// A failed scheduled auto-claim run must not be stamped as done-today; it
// schedules a same-day retry. After maxAutoClaimRetries the day is closed.
func TestStampAutoClaimResultRetriesOnFailure(t *testing.T) {
	idx := "retry-idx"
	_ = updatePluginState(func(st *pluginStateFile) error {
		delete(st.AutoClaim, idx)
		return nil
	})
	defer func() {
		_ = updatePluginState(func(st *pluginStateFile) error {
			delete(st.AutoClaim, idx)
			return nil
		})
	}()
	now := time.Date(2026, 12, 21, 9, 5, 0, 0, shared.CSTLoc)

	stampAutoClaimResult(idx, "", errors.New("http 401"), now)
	cfg := loadPluginState().AutoClaim[idx]
	if cfg.LastRunDate == shared.TodayCST() {
		t.Fatal("failed run stamped as done today")
	}
	if cfg.FailCount != 1 || cfg.RetryAfter == "" {
		t.Fatalf("retry state = %+v", cfg)
	}
	ra, err := time.Parse(time.RFC3339, cfg.RetryAfter)
	if err != nil || !ra.After(now) {
		t.Fatalf("retry_after = %q, want future", cfg.RetryAfter)
	}
	if got := ra.Sub(now); got != autoClaimRetryDelay(1) {
		t.Fatalf("retry delay = %v, want %v", got, autoClaimRetryDelay(1))
	}

	// Second failure: backoff doubles, still not done today.
	stampAutoClaimResult(idx, "", errors.New("timeout"), now.Add(time.Hour))
	cfg = loadPluginState().AutoClaim[idx]
	if cfg.LastRunDate == shared.TodayCST() || cfg.FailCount != 2 {
		t.Fatalf("second failure state = %+v", cfg)
	}
	if autoClaimRetryDelay(2) <= autoClaimRetryDelay(1) {
		t.Fatal("retry backoff must grow")
	}

	// Third failure hits maxAutoClaimRetries: close the day using the injected
	// business clock, not the wall clock.
	stampAutoClaimResult(idx, "", errors.New("timeout"), now.Add(3*time.Hour))
	cfg = loadPluginState().AutoClaim[idx]
	wantDay := now.In(shared.CSTLoc).Format("2006-01-02")
	if cfg.LastRunDate != wantDay || cfg.RetryAfter != "" {
		t.Fatalf("max retries must close day: %+v", cfg)
	}

	// Success clears retry state and closes the day.
	stampAutoClaimResult(idx, "签到成功", nil, now.Add(4*time.Hour))
	cfg = loadPluginState().AutoClaim[idx]
	if cfg.LastRunDate != wantDay || cfg.FailCount != 0 || cfg.RetryAfter != "" || cfg.LastResult != "签到成功" {
		t.Fatalf("success state = %+v", cfg)
	}
}
