package shared

import (
	"testing"
	"time"
)

// CalendarDaysUntil must bucket by calendar date, not by 24h windows: any time
// on tomorrow's date is "1 day", regardless of whether it's 12h or 22h away.
func TestCalendarDaysUntil(t *testing.T) {
	now := NowCST()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, CSTLoc)
	// Today at various hours → 0
	if d := CalendarDaysUntil(today.Add(1 * time.Hour)); d != 0 {
		t.Errorf("today+1h = %d want 0", d)
	}
	if d := CalendarDaysUntil(today.Add(23 * time.Hour)); d != 0 {
		t.Errorf("today+23h = %d want 0", d)
	}
	// Tomorrow early vs late → both 1
	if d := CalendarDaysUntil(today.Add(24*time.Hour + 7*time.Hour)); d != 1 {
		t.Errorf("tomorrow 07:00 = %d want 1", d)
	}
	if d := CalendarDaysUntil(today.Add(24*time.Hour + 19*time.Hour)); d != 1 {
		t.Errorf("tomorrow 19:00 = %d want 1", d)
	}
	// Yesterday → -1
	if d := CalendarDaysUntil(today.Add(-1 * time.Hour)); d != -1 {
		t.Errorf("yesterday = %d want -1", d)
	}
	// +3 days
	if d := CalendarDaysUntil(today.Add(3*24*time.Hour + 5*time.Hour)); d != 3 {
		t.Errorf("+3d = %d want 3", d)
	}
}
