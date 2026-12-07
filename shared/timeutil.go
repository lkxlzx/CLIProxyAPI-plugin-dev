package shared

// timeutil.go: all human-facing timestamps (credit package CycleEnd, "updated at",
// ledger entries) are expressed in China Standard Time (UTC+8) regardless of the
// host server's local timezone, so displays are consistent.

import "time"

// CSTLoc is China Standard Time (UTC+8), fixed (no DST).
var CSTLoc = time.FixedZone("CST", 8*60*60)

// NowCST returns the current time in CST.
func NowCST() time.Time { return time.Now().In(CSTLoc) }

// FormatCST formats a time in CST with the given layout.
func FormatCST(t time.Time, layout string) string { return t.In(CSTLoc).Format(layout) }

// NowCSTString returns "YYYY-MM-DD HH:mm:ss" in CST.
func NowCSTString() string { return NowCST().Format("2006-01-02 15:04:05") }

// TodayCST returns the current CST date as "YYYY-MM-DD". Use for date-bucketing
// (today-consumed, dedupe keys) so it matches the CST timestamps in the ledger.
func TodayCST() string { return NowCST().Format("2006-01-02") }

// CalendarDaysUntil returns the number of CALENDAR DAYS from today (CST) to the
// given time's calendar date: 0 = today, 1 = tomorrow, -1 = yesterday, etc. This
// is what "N 天后到期" must use — a raw `int(hours/24)` splits one calendar day
// across "0 天/今日" for a time <24h away and "1 天" for one >24h away, so two
// packages both expiring on the same date show different labels depending on the
// hour. Calendar-day math makes any date exactly N days away regardless of time.
func CalendarDaysUntil(exp time.Time) int {
	now := NowCST()
	e := exp.In(CSTLoc)
	n0 := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, CSTLoc)
	e0 := time.Date(e.Year(), e.Month(), e.Day(), 0, 0, 0, 0, CSTLoc)
	return int(e0.Sub(n0).Hours() / 24)
}
