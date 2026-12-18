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
		if doCredits {
			_, _ = Info.GetCreditsFresh(ctx, acc)
		}
		_, _ = Info.GetAccountInfo(ctx, acc)
		_, _ = Info.GetModels(ctx, acc)
	}()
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
}
