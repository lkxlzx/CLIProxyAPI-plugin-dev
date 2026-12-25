package internal

// request_hit.go: event-driven refresh of EVERYTHING cached for an account when
// a model request hits it.
//
// The old behaviour only marked the account "active", which lowered the credits
// cache TTL from 10 min to 2 s. That is passive: the credit number only moved
// after the next poll happened to fetch, and none of the other per-account data
// (credits, account info/plan, model catalogue, check-in view, official usage
// ledger, growth/task cache) was refreshed at the moment of the request — they
// sat on their own 5s–10min TTLs. This file gives the request path a single
// entry point:
//
//   - MarkAccountActive   → account is "hot" for activeWindow (fast TTLs from now on)
//   - InvalidateAccountAll → drop credits/info/models cache, check-in cache,
//     daily usage ledger cache and growth cache so the next poll MUST re-fetch
//   - kick a background refresh right now (so the very next 2.5s poll already
//     serves fresh values instead of waiting for a cold fetch)
//
// The frontend polls /accounts/credits, /accounts/status and /token-quota every
// 2.5s, so the freshly refreshed values surface within one poll.

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
)

// AccountRefreshHook is injected by feature packages that own extra caches
// (e.g. the growth/task cache) to drop them when an account is hit. Hooked to
// avoid an import cycle: internal must not import feature packages.
var (
	accountRefreshMu   sync.RWMutex
	AccountRefreshHook func(authIndex string)
)

// SetAccountRefreshHook installs the feature-side cache invalidation hook.
func SetAccountRefreshHook(fn func(authIndex string)) {
	accountRefreshMu.Lock()
	AccountRefreshHook = fn
	accountRefreshMu.Unlock()
}

func runAccountRefreshHook(authIndex string) {
	accountRefreshMu.RLock()
	fn := AccountRefreshHook
	accountRefreshMu.RUnlock()
	if fn != nil {
		fn(authIndex)
	}
}

// InvalidateLedgerCache drops the cached official-usage-ledger total for an
// account so the next read re-queries it (a request just consumed credits).
func InvalidateLedgerCache(acc *core.Account) {
	key := ledgerKey(acc)
	if key == "" {
		return
	}
	ledgerMu.Lock()
	delete(ledgerCache, key)
	ledgerMu.Unlock()
}

// InvalidateAccountAll drops every per-account cache: infoengine credits/info/
// models, the check-in view cache, the official usage ledger cache and any
// feature-side caches. It does NOT fetch. Safe with nil acc.
func InvalidateAccountAll(acc *core.Account, authIndex string) {
	if acc == nil && authIndex == "" {
		return
	}
	if acc != nil {
		Info.Invalidate(acc)
		InvalidateLedgerCache(acc)
		InvalidateUsageFlowCache(acc)
	}
	if authIndex != "" {
		InvalidateCheckinCache(authIndex)
		runAccountRefreshHook(authIndex)
	}
}

// RefreshAccountAllAsync invalidates every cached value for the account and
// kicks a background re-fetch of credits, account info and models. `force`
// (true when a request just completed) also re-fetches credits even though a
// request started moments ago already triggered one — the completion is the
// point where the balance actually changed. Later forced hits are coalesced up
// to forceCreditsMin (2s) so a burst of 100 requests does not fire 100 fetches.
func RefreshAccountAllAsync(acc *core.Account, authIndex string, force bool) {
	if acc == nil {
		return
	}
	InvalidateAccountAll(acc, authIndex)
	now := time.Now()
	key := accountRefreshKey(acc)
	creditsRefreshMu.Lock()
	last, seen := creditsRefreshAt[key]
	doCredits := !seen || (force && now.Sub(last) >= forceCreditsMin)
	if doCredits {
		creditsRefreshAt[key] = now
	}
	// Bound the coalescing map (one entry per account; sweep at a large cap).
	if len(creditsRefreshAt) > 512 {
		for k, t := range creditsRefreshAt {
			if now.Sub(t) > 10*time.Minute {
				delete(creditsRefreshAt, k)
			}
		}
	}
	creditsRefreshMu.Unlock()
	// Feature-owned caches (growth tasks, growth todo summary) are dropped in
	// the hook above. Growth todo count is derived from growthCache, so it goes
	// stale until the next growth poll; that is fine because the frontend polls
	// growth on the activity tab.
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), defaultReqTimeout)
		defer cancel()
		// Event-driven STS refresh: the account that just received a request
		// rotates its short-lived credential before the cached reads below run,
		// so active accounts never drift into an expired STS (no global
		// heartbeat needed). Throttled per account; failures fall back to the
		// ExpiresSoon gate on the read paths.
		acc = refreshCredentialOnHit(acc, authIndex)
		if doCredits {
			_, _ = Info.GetCreditsFresh(ctx, acc)
		}
		_, _ = Info.GetAccountInfo(ctx, acc)
		_, _ = Info.GetModels(ctx, acc)
	}()
}

// --- event-driven credential refresh ----------------------------------------

// hitRefreshMinGap bounds how often a request hit may force-rotate a
// short-lived credential. The first request on an account rotates immediately,
// later hits at most once per window; a ~2h CodeArts STS therefore stays valid
// for every account that is actually serving traffic. Idle accounts are covered
// by the ExpiresSoon gate on the read paths (model centre / test / check-in).
const hitRefreshMinGap = 20 * time.Minute

var (
	hitRefreshMu sync.Mutex
	hitRefreshAt = map[string]time.Time{}
)

// refreshCredentialOnHit rotates the short-lived credential of the account that
// just received a request (event-driven). Returns the fresh account when a
// rotation happened, otherwise the input account. The rotated token is
// persisted under the shared per-auth lock (refresh_token is single-use).
func refreshCredentialOnHit(acc *core.Account, authIndex string) *core.Account {
	if acc == nil {
		return acc
	}
	c := core.Dispatch(acc.Provider)
	rc, ok := c.(core.RefreshableCredential)
	if !ok {
		return acc
	}
	authIndex = strings.TrimSpace(authIndex)
	key := authIndex
	if key == "" {
		key = accountRefreshKey(acc)
	}
	if key == "" {
		return acc
	}
	now := time.Now()
	expiring := rc.ExpiresSoon(acc)
	hitRefreshMu.Lock()
	last, seen := hitRefreshAt[key]
	if !expiring && seen && now.Sub(last) < hitRefreshMinGap {
		hitRefreshMu.Unlock()
		return acc
	}
	hitRefreshAt[key] = now
	if len(hitRefreshAt) > 512 {
		for k, t := range hitRefreshAt {
			if now.Sub(t) > 2*hitRefreshMinGap {
				delete(hitRefreshAt, k)
			}
		}
	}
	hitRefreshMu.Unlock()

	var fresh *core.Account
	if expiring {
		fresh = RefreshCredentialLocked(c, authIndex, acc)
	} else {
		fresh = ForceRefreshCredentialLocked(c, authIndex, acc)
	}
	if fresh != nil {
		Info.Invalidate(fresh)
		return fresh
	}
	return acc
}

const forceCreditsMin = 2 * time.Second

var (
	creditsRefreshMu sync.Mutex
	creditsRefreshAt = map[string]time.Time{}
)

func accountRefreshKey(acc *core.Account) string {
	if acc == nil {
		return ""
	}
	return string(acc.Provider) + "|" + acc.UID
}

// OnAccountRequestHit is the single entry point the request path calls when a
// request is routed to an account (executor start and usage completion).
//
//   - marks the account active (fast real-time TTLs)
//   - invalidates every cached per-account value
//   - refreshes credits/info/models in the background
func OnAccountRequestHit(authIndex string, acc *core.Account, force bool) {
	if acc == nil && strings.TrimSpace(authIndex) == "" {
		return
	}
	if acc != nil {
		MarkAccountActive(acc.Provider, acc.UID)
		markAccountHitNotice(acc)
		RefreshAccountAllAsync(acc, strings.TrimSpace(authIndex), force)
		return
	}
	InvalidateAccountAll(nil, strings.TrimSpace(authIndex))
}

// --- one-shot hit notice (frontend pulls detail once per request hit) ---

var (
	hitNoticeMu sync.Mutex
	hitNotices  = map[string]bool{}
)

func hitNoticeKey(provider core.Provider, uid string) string {
	return string(provider) + "|" + uid
}

func markAccountHitNotice(acc *core.Account) {
	key := hitNoticeKey(acc.Provider, acc.UID)
	if key == "|" {
		return
	}
	hitNoticeMu.Lock()
	if len(hitNotices) > 512 {
		hitNotices = map[string]bool{}
	}
	hitNotices[key] = true
	hitNoticeMu.Unlock()
}

// ConsumeAccountHitNotice reports whether a request hit this account since the
// last poll, clearing the flag so the frontend only re-fetches the detail once
// per hit burst.
func ConsumeAccountHitNotice(provider core.Provider, uid string) bool {
	key := hitNoticeKey(provider, uid)
	if key == "|" {
		return false
	}
	hitNoticeMu.Lock()
	v := hitNotices[key]
	delete(hitNotices, key)
	hitNoticeMu.Unlock()
	return v
}

// warmAccountFromAuthIndex resolves the auth_index to an account and refreshes
// it. Used by usage.handle where only the auth index is known.
func WarmAccountFromAuthIndex(authIndex string) {
	authIndex = strings.TrimSpace(authIndex)
	if authIndex == "" {
		return
	}
	// Prefer AccountFromEntry: it parses the raw credential directly and
	// populates ProxyURL (FindAccountEntry's entry is slim and may lack it).
	acc, err := AccountFromEntry(hostauth.HostAuthEntry{AuthIndex: authIndex})
	if err != nil || acc == nil {
		if _, acc2, err2 := FindAccountEntry(authIndex); err2 == nil && acc2 != nil {
			acc = acc2
		}
	}
	if acc == nil {
		// Best effort: still drop the cheap local caches.
		InvalidateCheckinCache(authIndex)
		runAccountRefreshHook(authIndex)
		return
	}
	OnAccountRequestHit(authIndex, acc, true)
	ScheduleSettleRefreshes(authIndex, acc)
}

// settleRefreshDelays are the follow-up credit refreshes after a request
// completes. Billing/usage snapshots propagate with a lag (CN's official
// ledger lags ~60-75s; intl's resource summary lags similarly). The account is
// only "active" (real-time credit TTL) for activeWindow=1min after a request,
// so a snapshot settled after that window would never be fetched for an intl
// account (no official per-request ledger — its only signal is the snapshot
// delta) and the local credit_history / today_consumed would freeze. These
// delayed passes re-mark the account active, invalidate the caches and record
// the settled snapshot into the local ledger.
var settleRefreshDelays = []time.Duration{5 * time.Second, 15 * time.Second, 45 * time.Second, 90 * time.Second, 150 * time.Second}

var (
	settleMu     sync.Mutex
	settleStamps = map[string]time.Time{}
)

// settlementCoalesce coalesces bursts: a new request within this window after
// the previous request only extends the existing schedule.
const settlementCoalesce = 3 * time.Second

// ScheduleSettleRefreshes schedules delayed credit refreshes for the account
// so a lagging upstream snapshot (settled minutes after the request) is still
// observed. Safe to call for every provider; only the credit fetch runs.
func ScheduleSettleRefreshes(authIndex string, acc *core.Account) {
	if acc == nil || acc.UID == "" {
		return
	}
	authIndex = strings.TrimSpace(authIndex)
	now := time.Now()
	settleMu.Lock()
	if last, ok := settleStamps[string(acc.Provider)+"|"+acc.UID]; ok && now.Sub(last) < settlementCoalesce {
		settleMu.Unlock()
		return
	}
	settleStamps[string(acc.Provider)+"|"+acc.UID] = now
	if len(settleStamps) > 512 {
		for k, t := range settleStamps {
			if now.Sub(t) > 10*time.Minute {
				delete(settleStamps, k)
			}
		}
	}
	settleMu.Unlock()
	for _, d := range settleRefreshDelays {
		delay := d
		time.AfterFunc(delay, func() { settleRefreshOnce(authIndex, acc) })
	}
}

// settleRefreshOnce is one delayed pass: re-mark active so the foreground poll
// keeps real-time TTLs, drop caches, fetch a fresh credit snapshot and record
// it into the local ledger (so credit_history / today_consumed move even if
// no UI is polling).
func settleRefreshOnce(authIndex string, acc *core.Account) {
	if acc == nil || acc.UID == "" {
		return
	}
	MarkAccountActive(acc.Provider, acc.UID)
	InvalidateAccountAll(acc, authIndex)
	ctx, cancel := context.WithTimeout(context.Background(), defaultReqTimeout)
	defer cancel()
	cr, err := Info.GetCreditsFresh(ctx, acc)
	if err != nil || cr == nil {
		return
	}
	RecordCreditSnapshot(acc, authIndex, "", cr.Remain, cr.Used, cr.Size, creditPackageMaps(cr.Packages))
}

// creditPackageMaps converts packages to the map form stored in credit history
// (mirrors feature/account.packageMaps; kept here to avoid an import cycle).
func creditPackageMaps(pkgs []core.CreditPackage) []map[string]any {
	out := make([]map[string]any, 0, len(pkgs))
	for _, p := range pkgs {
		out = append(out, map[string]any{
			"name": p.Name, "remain": p.Remain, "used": p.Used, "size": p.Size,
			"days": p.Days, "cycle_end": p.CycleEnd, "expired": p.Expired,
			"grant_source": p.GrantSource, "grantSource": p.GrantSource,
			"cycle_start": p.CycleStart, "cycleStart": p.CycleStart,
			"total_days": p.TotalDays, "totalDays": p.TotalDays,
		})
	}
	return out
}
