package internal

// checkin.go: shared per-account check-in state view used by the account board
// and the activity/growth panels. Ported from feature_account.go's
// checkinView/caCheckinView/randomTestMessage helpers so multiple feature
// subpackages can share one implementation (cache + provider branching).

import (
	"context"
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/codearts"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_cn"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// testMessages are lightweight, unambiguous prompts used by the account test
// button. Each tells the model to answer ONLY the asked thing, so a correct
// non-empty reply is a clear signal the credential round-trips.
var testMessages = []string{"只回答今天几号", "只回答今天星期几", "只回答：在 或者 不在"}

// RandomTestMessage returns one of testMessages at random.
func RandomTestMessage() string {
	n := len(testMessages)
	if n == 0 {
		return "ping"
	}
	h := shared.RandomHex(1)
	var b int
	if len(h) >= 2 {
		if v, err := strconv.ParseUint(h[:2], 16, 8); err == nil {
			b = int(v)
		}
	}
	return testMessages[b%n]
}

type ckEntry struct {
	val map[string]any
	at  time.Time
}

var (
	ckMu    sync.Mutex
	ckCache = map[string]ckEntry{}
)

// ckSweepTTL bounds the check-in view cache. Entries past this TTL are lazily
// swept on write so the map stays bounded across many accounts (V3 #23).
const ckSweepTTL = 10 * time.Minute

// ckViewTTL is how long a computed check-in view is served before re-querying
// upstream. The panel polls credits every 2.5s; a 40s cache made a completed
// check-in (done elsewhere / upstream state change) lag far behind the poll, so
// it's kept just above a few poll cycles — enough to avoid hammering the CA
// delivery API while staying near-real-time. A local check-in still invalidates
// the cache immediately (InvalidateCheckinCache), so this only affects passive
// state changes.
const ckViewTTL = 8 * time.Second

func sweepCkCacheLocked(now time.Time) {
	for k, e := range ckCache {
		if now.Sub(e.at) > ckSweepTTL {
			delete(ckCache, k)
		}
	}
}

// CheckinView builds the panel's `checkin` block for the daily-task board.
func CheckinView(acc *core.Account, authIndex string) map[string]any {
	if acc.Provider == core.ProviderCodeArts {
		ckKey := "ca|" + authIndex
		ckMu.Lock()
		if e, ok := ckCache[ckKey]; ok && time.Since(e.at) < ckViewTTL {
			v := e.val
			ckMu.Unlock()
			return v
		}
		ckMu.Unlock()
		// Pre-flight STS refresh so the delivery probe does not sign with an
		// expired token and report "not checked in" (or nil) while the campaign
		// is actually already confirmed.
		if fresh := EnsureFreshCredential(core.Dispatch(core.ProviderCodeArts), acc, authIndex); fresh != nil {
			acc = fresh
		}
		v := caCheckinView(acc)
		if v != nil {
			// Backfill: the delivery API may already report today as checked-in
			// (CONFIRMED/CLAIMED/CONSUMED) without this plugin having claimed it
			// (upstream already done, web UI, or a prior version that didn't
			// persist). Record today so the weekly dots accumulate from ANY
			// check-in source, not only our own claim path, and backfill the
			// typed 签到奖励 credit-history row once per day.
			if b, _ := v["today_checked_in"].(bool); b {
				today := shared.TodayCST()
				if !checkinHistoryHas(acc, today) {
					RecordCheckin(authIndex)
				}
				credit := shared.ToFloat(v["today_credit"])
				if credit <= 0 {
					credit = shared.ToFloat(v["daily_credit"])
				}
				if credit > 0 {
					AddWelfareGrantTypedDeduped(acc, credit, "checkin", "签到奖励", "checkin:"+today, true)
				}
			}
			ckMu.Lock()
			sweepCkCacheLocked(time.Now())
			ckCache[ckKey] = ckEntry{val: v, at: time.Now()}
			ckMu.Unlock()
		}
		return v
	}
	if acc.Provider != core.ProviderWBCN {
		return nil
	}
	ckKey := "wb|" + authIndex
	ckMu.Lock()
	if e, ok := ckCache[ckKey]; ok && time.Since(e.at) < ckViewTTL {
		v := e.val
		ckMu.Unlock()
		return v
	}
	ckMu.Unlock()
	c := wb_cn.Core{}
	spec, err := c.CheckinStatusSpec(acc)
	if err != nil {
		return nil
	}
	// Bound the status probe: the list poll calls this for every account, so a
	// black-holed upstream must not hold a poll goroutine for the full 30s.
	if spec.Timeout <= 0 || spec.Timeout > 10*time.Second {
		spec.Timeout = 10 * time.Second
	}
	data, derr := GrowthDo(spec)
	if derr != nil {
		// Negative-cache the failure for one view TTL so a broken/disabled
		// account's probe is not retried on every 2.5s poll.
		ckMu.Lock()
		sweepCkCacheLocked(time.Now())
		ckCache[ckKey] = ckEntry{val: nil, at: time.Now()}
		ckMu.Unlock()
		return nil
	}
	st, perr := wb_cn.ParseCheckinStatus(data)
	if perr != nil {
		ckMu.Lock()
		sweepCkCacheLocked(time.Now())
		ckCache[ckKey] = ckEntry{val: nil, at: time.Now()}
		ckMu.Unlock()
		return nil
	}
	// The server's week_progress is preferred when present (see below); otherwise
	// fall back to persisted history. Rather than rely on a streak-derived guess
	// (which drifts on makeup cards / broken streaks / server streak semantics),
	// drive the weekly dots from the persisted checkin_history in the credential.
	// Bootstrap: if no history has been recorded yet, fall back to the
	// streak-derived view so the panel isn't blank, and seed today's date.
	hist := loadCheckinHistory(acc)
	today := shared.TodayCST()
	histSet := map[string]bool{}
	for _, d := range hist {
		histSet[d] = true
	}
	if st.TodayCheckedIn {
		histSet[today] = true
		// Backfill: persist today when the server reports checked-in but the
		// credential history doesn't have it yet (check-in done elsewhere or by a
		// prior version). Without this the weekly dots only track this plugin's
		// own claim path.
		if !checkinHistoryHas(acc, today) {
			RecordCheckin(authIndex)
		}
		// Same backfill for the local credit ledger: a check-in completed
		// outside this plugin's claim path (or before typed entries existed)
		// still gets its 签到奖励 row once per day.
		credit := st.TodayCredit
		if credit <= 0 {
			credit = st.DailyCredit
		}
		if credit > 0 {
			AddWelfareGrantTypedDeduped(acc, float64(credit), "checkin", "签到奖励", "checkin:"+today, true)
		}
	}
	var recent []any
	streakOut := st.StreakDays
	// The CN server sends week_progress: a 7-element bool array (Mon..Sun) that
	// is the authoritative weekly view — verified live 2026-12-08. Prefer it.
	serverWeek := append([]bool(nil), st.WeekProgress...)
	serverWeekEmpty := true
	if len(serverWeek) == 7 {
		for _, ok := range serverWeek {
			if ok {
				serverWeekEmpty = false
				break
			}
		}
	} else {
		serverWeek = nil
	}
	// checkin_dates may also be present; fold it in as a secondary source.
	for _, d := range st.CheckinDates {
		if d = strings.TrimSpace(d); len(d) >= 10 {
			if _, err := time.Parse("2006-01-02", d[:10]); err == nil {
				histSet[d[:10]] = true
				serverWeekEmpty = false
			}
		}
	}
	// Streak: the SERVER is authoritative when it reports a positive value.
	// Local reconstruction drifts on makeup cards, broken streaks and the
	// server's own streak semantics (it can also lag a check-in done elsewhere).
	// We only fall back to the local history when the server gives us nothing —
	// streak_days==0 while today IS checked in is self-contradictory, so treat
	// that one case as "server did not compute it".
	streakOut = st.StreakDays
	if streakOut <= 0 && st.TodayCheckedIn && len(histSet) > 0 {
		streakOut = checkinStreak(histSet, today)
	}
	switch {
	case len(histSet) >= 1:
		// Weekly dots come from the union of local history and whatever the
		// server sent (checkin_dates merged into histSet above). week_progress
		// is all-false on this server even after a successful check-in — it
		// never backfills — so it cannot be the sole source. Taking the UNION
		// means a fresh install (empty local history) still renders the days the
		// server knows about instead of an empty row.
		recent = checkinRecent(histSet, today, 7)
	case serverWeek != nil:
		// No dated history at all, but the server sent its own week map —
		// render it verbatim.
		recent = make([]any, 0, len(serverWeek))
		for _, ok := range serverWeek {
			recent = append(recent, ok)
		}
	case !serverWeekEmpty:
		// Only checkin_dates was available — derive the week from them.
		recent = checkinRecent(histSet, today, 7)
	default:
		// Bootstrap (no recorded history yet): derive from the daily-checkin
		// streak_days, matching hub/V2 (checkin streak_days is the check-in
		// streak; growth-center streak.days is a separate "consecutive login"
		// metric shown elsewhere).
		recent = weekFromStreak(st.StreakDays, st.TodayCheckedIn, 7)
	}
	res := map[string]any{
		"supported":        true,
		"today_checked_in": st.TodayCheckedIn,
		"streak_days":      streakOut,
		"daily_credit":     st.DailyCredit,
		"today_credit":     st.TodayCredit,
		"recent_days":      recent,

		// Activity presentation, passed through untouched. The official client
		// renders these directly (Buddy 加油站 / 第 N 赛季 / 活动起止 / 按钮文案),
		// so the panel can match it without a second request. Parsed by
		// CheckinStatus since the payload was first captured.
		"theme_name":          st.ThemeName,
		"season":              st.Season,
		"activity_name":       st.ActivityName,
		"claim_button_text":   st.ClaimButtonText,
		"start_time":          st.StartTime,
		"end_time":            st.EndTime,
		"active":              st.Active,
		"week_checkin_days":   st.WeekCheckinDays,
		"total_credits":       st.TotalCredits,
		"is_streak_day":       st.IsStreakDay,
		"next_streak_day":     st.NextStreakDay,
		"streak_bonus_days":   st.StreakBonusDays,
		"streak_bonus_credit": st.StreakBonusCredit,
		"action_button":       st.ActionButton,
	}
	ckMu.Lock()
	sweepCkCacheLocked(time.Now())
	ckCache[ckKey] = ckEntry{val: res, at: time.Now()}
	ckMu.Unlock()
	return res
}

// caCheckinView resolves CodeArts check-in state from the official delivery API.
func caCheckinView(acc *core.Account) map[string]any {
	checkedIn := false
	credit := 0
	// SINGLE SOURCE OF TRUTH: the CodeArts delivery API. The daily check-in
	// campaign is the item with type=="USER_LOGIN" (extra.triggerEvent==
	// "user.login"). Today-is-checked-in iff its status is one of
	// CONFIRMED/CLAIMED/CONSUMED; "ELIGIBLE"/"ENTRY"/null means not yet.
	// We deliberately have NO package/ledger fallback — an old "赠送积分包"
	// lingering from a previous day would wrongly report "already checked in"
	// (verified against the real API). If the delivery fetch itself fails we
	// report not-checked-in so the user/auto-claim can still attempt it.
	dailyCredit := 0
	cctx, ccancel := ReqCtx()
	defer ccancel()
	if body, err := CodeartsSignedGet(cctx, acc, "/v1/ops/delivery?channel=IDE"); err == nil {
		var data map[string]any
		if json.Unmarshal(body, &data) == nil {
			for _, item := range ExtractItems(data) {
				if !IsCodeArtsCheckinCampaign(item) {
					continue
				}
				// Daily check-in credit = the campaign's benefit amount, read from
				// the linked delivery item regardless of today's status (so the
				// "每日 X 积分" shows the real value, not a hardcoded 0/100).
				// pendingTotalAmount is what will actually land; benefitAmount is
				// the nominal figure and the fallback (mirrors codeartsCheckin).
				amt := int(shared.ToFloat(item["pendingTotalAmount"]))
				if amt <= 0 {
					amt = int(shared.ToFloat(item["benefitAmount"]))
				}
				if amt > 0 {
					dailyCredit = amt
				}
				// Only CONFIRMED/CONSUMED means the check-in settled. A CLAIMED
				// item is mid-flight (claim accepted, confirm not yet done) —
				// reporting it as checked-in hid half-finished campaigns and
				// suppressed the confirm resume in codeartsCheckin.
				st := strings.ToUpper(shared.Str(item["status"]))
				if st == "CONFIRMED" || st == "CONSUMED" {
					checkedIn = true
					if amt > 0 {
						credit = amt
					}
					break
				}
			}
		}
	}
	if dailyCredit == 0 {
		dailyCredit = 100 // CodeArts daily check-in is a fixed 100 credits
	}
	if credit == 0 && checkedIn {
		credit = dailyCredit
	}
	// The CodeArts server does NOT return check-in history, so streak and the
	// weekly dots are reconstructed from the credential file's persisted
	// checkin_history (dates recorded on each successful check-in). Today's
	// checked-in state is authoritative from the delivery API above; merge it
	// into the history set so a check-in completed elsewhere still counts.
	hist := loadCheckinHistory(acc)
	today := shared.TodayCST()
	histSet := map[string]bool{}
	for _, d := range hist {
		histSet[d] = true
	}
	if checkedIn {
		histSet[today] = true
	} else {
		// The delivery status is authoritative for today. A stale today entry
		// in checkin_history (e.g. recorded after claim but before confirm on
		// an older build) must not report today as done while the campaign is
		// still CLAIMED/ELIGIBLE — that hid the confirm-resume path in
		// codeartsCheckin and disabled the check-in button.
		delete(histSet, today)
	}
	streak := checkinStreak(histSet, today)
	recent := checkinRecent(histSet, today, 7)
	return map[string]any{
		"supported":        true,
		"today_checked_in": checkedIn,
		"streak_days":      streak,
		"daily_credit":     dailyCredit,
		"today_credit":     credit,
		"recent_days":      recent,
	}
}

// weekFromStreak reconstructs the last `days` days' check-in marks (oldest→
// newest, today last) from a server-reported consecutive streak and today's
// checked-in flag. Used when the server does not return per-day history.
// If today is checked in, the streak includes today → the last `streak` days
// are true. If not, the run ended yesterday → the last day is false and the
// `streak` days before it are true.
func weekFromStreak(streak int, todayChecked bool, days int) []any {
	out := make([]any, days)
	if streak < 0 {
		streak = 0
	}
	for i := 0; i < days; i++ {
		// position i counts from oldest; distance from newest = days-1-i
		fromEnd := days - 1 - i
		var on bool
		if todayChecked {
			on = fromEnd < streak
		} else {
			on = fromEnd >= 1 && fromEnd <= streak
		}
		out[i] = on
	}
	return out
}

// checkinStreak counts consecutive checked-in days ending at today (today
// itself counts if present; otherwise count back from yesterday).
func checkinStreak(set map[string]bool, today string) int {
	t, err := time.Parse("2006-01-02", today)
	if err != nil {
		return 0
	}
	// If today isn't checked in yet, streak still reflects the run up to
	// yesterday (so a not-yet-checked account shows its ongoing streak).
	cur := t
	if !set[today] {
		cur = t.AddDate(0, 0, -1)
	}
	n := 0
	for {
		key := cur.Format("2006-01-02")
		if !set[key] {
			break
		}
		n++
		cur = cur.AddDate(0, 0, -1)
	}
	return n
}

// checkinRecent returns a bool slice (oldest→newest, length days) marking which
// of the last `days` days were checked in, ending at today.
func checkinRecent(set map[string]bool, today string, days int) []any {
	t, err := time.Parse("2006-01-02", today)
	if err != nil {
		return []any{}
	}
	out := make([]any, 0, days)
	for i := days - 1; i >= 0; i-- {
		key := t.AddDate(0, 0, -i).Format("2006-01-02")
		out = append(out, set[key])
	}
	return out
}

func ExtractItems(data map[string]any) []map[string]any {
	inner, _ := data["data"].(map[string]any)
	rawItems, _ := inner["items"].([]any)
	out := make([]map[string]any, 0, len(rawItems))
	for _, it := range rawItems {
		if m, ok := it.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func IsCodeArtsCheckinCampaign(item map[string]any) bool {
	// A delivery campaign may award a coupon/token instead of credits; only
	// credit campaigns count as the daily check-in. benefitUnit=="CREDIT" or
	// absent (older payloads omit the unit) are accepted.
	if unit := strings.ToUpper(shared.Str(item["benefitUnit"])); unit != "" && unit != "CREDIT" {
		return false
	}
	if strings.EqualFold(shared.Str(item["type"]), "USER_LOGIN") {
		return true
	}
	extra, _ := item["extra"].(map[string]any)
	return strings.EqualFold(shared.Str(extra["triggerEvent"]), "user.login")
}

// codeartsSignedGet issues a signed CodeArts GET via the core's signer.
func CodeartsSignedGet(ctx context.Context, acc *core.Account, path string) ([]byte, error) {
	sp, err := codearts.ActionSpec(acc, "GET", path, nil)
	if err != nil {
		return nil, err
	}
	out, status, err := Eng.Do(ctx, *sp)
	if err != nil {
		return nil, err
	}
	if status >= 400 {
		return nil, &httpError{status, shared.Truncate(string(out), 200)}
	}
	return out, nil
}

// CodeartsSignedPost issues a signed CodeArts POST via the core's signer.
func CodeartsSignedPost(ctx context.Context, acc *core.Account, path string, payload map[string]any) ([]byte, error) {
	body, _ := json.Marshal(payload)
	sp, err := codearts.ActionSpec(acc, "POST", path, body)
	if err != nil {
		return nil, err
	}
	out, status, err := Eng.Do(ctx, *sp)
	if err != nil {
		return nil, err
	}
	if status >= 400 {
		return nil, &httpError{status, shared.Truncate(string(out), 200)}
	}
	return out, nil
}

type httpError struct {
	status int
	msg    string
}

func (e *httpError) Error() string { return e.msg }

// InvalidateCheckinCache drops the cached check-in view for one auth so the board
// reflects a just-completed check-in immediately (otherwise the 40s TTL shows the
// stale "not checked in" state after a successful claim).
func InvalidateCheckinCache(authIndex string) {
	authIndex = strings.TrimSpace(authIndex)
	if authIndex == "" {
		return
	}
	ckMu.Lock()
	delete(ckCache, "ca|"+authIndex)
	delete(ckCache, "wb|"+authIndex)
	ckMu.Unlock()
}

// checkinHistoryKey is the credential doc field holding recorded check-in dates
// (YYYY-MM-DD). The CodeArts server returns no history, so this is the source
// of truth for streak/weekly dots, persisted in the auth file itself.
const checkinHistoryKey = "checkin_history"

// checkinHistoryHas reports whether the account's persisted check-in history
// already contains the given date. Used to decide whether to backfill.
func checkinHistoryHas(acc *core.Account, date string) bool {
	for _, d := range loadCheckinHistory(acc) {
		if d == date {
			return true
		}
	}
	return false
}

// loadCheckinHistory reads the persisted check-in dates for an account from its
// credential file. Returns nil when unavailable.
func loadCheckinHistory(acc *core.Account) []string {
	if acc == nil {
		return nil
	}
	raw, ok := acc.Fields[checkinHistoryKey]
	if !ok {
		return nil
	}
	arr, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, v := range arr {
		if s := shared.Str(v); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// activityHistoryKey is the credential field holding the intl "daily activity"
// dates (YYYY-MM-DD). The intl programme has no server-side history either, so
// the panel's weekly dots / streak come from this persisted set.
const activityHistoryKey = "activity_history"

// recordDateHistory persists today's date into the credential's `key` date
// array (deduped, sorted). Shared by check-in history and daily-activity history.
func recordDateHistory(authIndex, key string) {
	authIndex = strings.TrimSpace(authIndex)
	if authIndex == "" {
		return
	}
	today := shared.TodayCST()
	_ = hostauth.UpdateAuth(authIndex, func(doc map[string]json.RawMessage) (bool, error) {
		var hist []string
		if h, ok := doc[key]; ok {
			_ = json.Unmarshal(h, &hist)
		}
		seen := map[string]bool{}
		set := make([]string, 0, len(hist)+1)
		for _, d := range hist {
			d = strings.TrimSpace(d)
			if d == "" || seen[d] {
				continue
			}
			seen[d] = true
			set = append(set, d)
		}
		if seen[today] {
			return false, nil // already recorded; no write needed
		}
		set = append(set, today)
		sort.Slice(set, func(i, j int) bool { return set[i] < set[j] })
		out, _ := json.Marshal(set)
		doc[key] = out
		return true, nil
	})
	// Drop cached view so the board reflects the new streak immediately.
	InvalidateCheckinCache(authIndex)
}

// RecordCheckin persists today's date into checkin_history (CN/CodeArts).
func RecordCheckin(authIndex string) { recordDateHistory(authIndex, checkinHistoryKey) }

// RecordActivity persists today's date into activity_history (intl daily activity).
func RecordActivity(authIndex string) { recordDateHistory(authIndex, activityHistoryKey) }

// ActivityView builds the panel's `daily` block for an INTERNATIONAL account:
// {supported, lit, streak, reward, recent_days}, derived from the persisted
// activity_history (today lit iff today is recorded). Mirrors the CN checkin
// shape so the front end can render either with the same component.
func ActivityView(acc *core.Account, authIndex string) map[string]any {
	if acc == nil || acc.Provider != core.ProviderWBIntl {
		return nil
	}
	histSet := map[string]bool{}
	if raw, ok := acc.Fields[activityHistoryKey]; ok {
		if arr, ok2 := raw.([]any); ok2 {
			for _, v := range arr {
				if s := shared.Str(v); s != "" {
					histSet[s] = true
				}
			}
		}
	}
	today := shared.TodayCST()
	lit := histSet[today]
	streak := checkinStreak(histSet, today)
	recent := checkinRecent(histSet, today, 7)
	// lit_days = the actual lit dates (streak == its length); recent_days = the
	// last-7-days bool window (for the dot row). `streak` is also emitted
	// explicitly so the front end never has to infer it.
	litDays := make([]string, 0, len(histSet))
	var lastLit string
	for d := range histSet {
		litDays = append(litDays, d)
		if d > lastLit {
			lastLit = d
		}
	}
	sort.Strings(litDays)
	reward := dailyActiveRewardCredits(acc)
	return map[string]any{
		"supported":      true,
		"lit":            lit,
		"score":          streak,
		"streak":         streak,
		"lit_days":       litDays,
		"last_lit":       lastLit,
		"reward_credits": reward,
		"recent_days":    recent,
	}
}

// dailyActiveRewardDefault is the fallback reward shown before the first
// daily_active_reward package is observed. Upstream changed the intl daily
// activity reward from 30 to 25 credits (operator-verified 2026-12-23); the
// live package size always wins when available so the value tracks upstream.
const dailyActiveRewardDefault = 25

// dailyActiveRewardCredits resolves the intl daily-activity reward size from
// the most recent daily_active_reward package in the cached credit snapshot.
// Reads the cache only (no upstream call) so ActivityView stays cheap.
func dailyActiveRewardCredits(acc *core.Account) float64 {
	if acc == nil {
		return dailyActiveRewardDefault
	}
	cr, err := Info.GetCachedCredits(acc)
	if err != nil || cr == nil {
		return dailyActiveRewardDefault
	}
	return dailyActiveRewardFromSnapshot(cr)
}

// dailyActiveRewardFromSnapshot extracts the latest daily_active_reward package
// size from a credit snapshot, falling back to the default when none exists.
func dailyActiveRewardFromSnapshot(cr *core.CreditSnapshot) float64 {
	if cr == nil {
		return dailyActiveRewardDefault
	}
	best := 0.0
	for _, p := range cr.Packages {
		if !strings.EqualFold(strings.TrimSpace(p.GrantSource), "daily_active_reward") {
			continue
		}
		if p.Size > 0 && p.Size >= best {
			best = p.Size
		}
	}
	if best > 0 {
		return best
	}
	return dailyActiveRewardDefault
}
