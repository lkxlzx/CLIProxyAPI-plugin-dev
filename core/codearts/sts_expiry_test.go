package codearts

import (
	"testing"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// TestParseISOHonoursCST is the regression guard for the STS auto-renew failure:
// a zone-less timestamp is CST wall-clock time, and parsing it as UTC made the
// expiry land 8h late so ExpiresSoon never fired.
func TestParseISOHonoursCST(t *testing.T) {
	const wall = "2026-12-07 21:00:00"
	got, err := ParseISO(wall)
	if err != nil {
		t.Fatalf("ParseISO(%q): %v", wall, err)
	}
	want := time.Date(2026, 12, 7, 21, 0, 0, 0, shared.CSTLoc)
	if !got.Equal(want) {
		t.Fatalf("zone-less timestamp parsed as %v (offset %v), want %v",
			got, got.Sub(want), want)
	}
	if _, off := got.Zone(); off != 8*3600 {
		t.Fatalf("expected CST (+08:00), got offset %d", off)
	}

	// Date-only form must also be CST midnight, not UTC midnight.
	day, err := ParseISO("2026-12-07")
	if err != nil {
		t.Fatalf("ParseISO date-only: %v", err)
	}
	if wantDay := time.Date(2026, 12, 7, 0, 0, 0, 0, shared.CSTLoc); !day.Equal(wantDay) {
		t.Fatalf("date-only parsed as %v, want %v", day, wantDay)
	}
}

// TestParseISOZoneBearingUnchanged asserts explicit-offset forms keep their own
// instant (the fix must not reinterpret them as CST).
func TestParseISOZoneBearingUnchanged(t *testing.T) {
	z, err := ParseISO("2026-12-07T13:00:00Z")
	if err != nil {
		t.Fatalf("RFC3339 Z: %v", err)
	}
	if _, off := z.UTC().Zone(); off != 0 {
		t.Fatalf("Z form must stay UTC, got %v", z)
	}
	if z.Hour() != 13 {
		t.Fatalf("Z form hour changed: %v", z)
	}
	// +08:00 form is the same instant as 05:00Z.
	plus8, err := ParseISO("2026-12-07T13:00:00+08:00")
	if err != nil {
		t.Fatalf("RFC3339 +08:00: %v", err)
	}
	if !plus8.Equal(z.Add(-8 * time.Hour)) {
		t.Fatalf("+08:00 form wrong instant: %v", plus8)
	}
}

// TestExpiresSoonWithCSTWallClock reproduces the reported symptom: an account
// whose STS dies in 30 minutes, stored as a zone-less CST string, MUST report
// ExpiresSoon=true. Before the CST fix this returned false (expiry read as 8h
// later) and automatic renewal never ran.
func TestExpiresSoonWithCSTWallClock(t *testing.T) {
	now := time.Now()
	exp := now.Add(30 * time.Minute).In(shared.CSTLoc)
	acc := &core.Account{UID: "u-cst", Opaque: map[string]any{
		"access_key_id": "ak", "cloud_dragon_token": "st",
		"expiration": exp.Format("2006-01-02 15:04:05"),
		"updated_at": float64(now.Add(-90 * time.Minute).Unix()),
	}}
	if !(Core{}).ExpiresSoon(acc) {
		t.Fatal("STS expiring in 30m (CST wall-clock) must be ExpiresSoon")
	}
	// A genuinely fresh token must NOT be flagged, or renewal would loop.
	fresh := &core.Account{UID: "u-fresh", Opaque: map[string]any{
		"access_key_id": "ak", "cloud_dragon_token": "st",
		"expiration": now.Add(2 * time.Hour).In(shared.CSTLoc).Format("2006-01-02 15:04:05"),
		"updated_at": float64(now.Unix()),
	}}
	if (Core{}).ExpiresSoon(fresh) {
		t.Fatal("fresh 2h token must not be ExpiresSoon")
	}
}

// TestExpiresSoonFallsBackToIssuedAt covers the belt-and-braces age check: when
// the advertised expiration is wrong/absent, an STS issued longer ago than its
// lifetime still counts as needing refresh.
func TestExpiresSoonFallsBackToIssuedAt(t *testing.T) {
	now := time.Now()
	// Advertised expiry is far in the future (a lying/odd field) but the token
	// was issued 4h ago — well past its ~2h lifetime.
	liar := &core.Account{UID: "u-liar", Opaque: map[string]any{
		"access_key_id": "ak", "cloud_dragon_token": "st",
		"expiration": now.Add(6 * time.Hour).Format(time.RFC3339),
		"updated_at": float64(now.Add(-4 * time.Hour).Unix()),
	}}
	if !(Core{}).ExpiresSoon(liar) {
		t.Fatal("token issued 4h ago must be refreshed regardless of advertised expiry")
	}
	// Same advertised expiry, issued recently: must pass.
	honest := &core.Account{UID: "u-honest", Opaque: map[string]any{
		"access_key_id": "ak", "cloud_dragon_token": "st",
		"expiration": now.Add(6 * time.Hour).Format(time.RFC3339),
		"updated_at": float64(now.Add(-10 * time.Minute).Unix()),
	}}
	if (Core{}).ExpiresSoon(honest) {
		t.Fatal("recently issued token must not be refreshed")
	}
}

// TestParseCreditsUsesPerMetricEndDate guards the statistics payload where
// top-level end_date is null but each metric row carries its own end_date.
func TestParseCreditsUsesPerMetricEndDate(t *testing.T) {
	future := time.Now().AddDate(0, 0, 10).Format("2006-01-02 15:04:05")
	body := `{"end_date":null,"metrics":[` +
		`{"name":"usageTotalPackageCredit","package_credit_amount":500,"package_credit_used":100,"package_credit_remain":400,"package_credit_expiring_amount":0,"end_date":"` + future + `"},` +
		`{"name":"usageBonusPackageCredit","package_credit_amount":100,"package_credit_used":0,"package_credit_remain":100,"package_credit_expiring_amount":0,"end_date":"` + future + `"}]}`
	snap, err := (Core{}).ParseCredits([]byte(body))
	if err != nil {
		t.Fatalf("ParseCredits: %v", err)
	}
	if len(snap.Packages) == 0 {
		t.Fatal("no packages parsed")
	}
	for _, p := range snap.Packages {
		if p.CycleEnd != future {
			t.Errorf("package %s cycleEnd = %q, want %q", p.Name, p.CycleEnd, future)
		}
		if p.Days <= 0 || p.Expired {
			t.Errorf("package %s days=%d expired=%v, want positive/not expired", p.Name, p.Days, p.Expired)
		}
	}
}
