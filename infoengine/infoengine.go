// Package infoengine is the read-only account-data relay: fetch → cache →
// return. It performs NO business logic, NO parsing (parsing is in core), NO
// writes. It orchestrates core (load spec + parse) via engine, then caches the
// resulting business structs for the 7 feature modules.
package infoengine

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// Defaults
const (
	// Credits are polled by the UI every ~2.5s to (a) refresh balance and (b)
	// piggyback-refresh short-lived STS on CodeArts. The cache TTL must therefore
	// be BELOW the poll interval so every poll issues a REAL upstream request
	// (it only dedups concurrent bursts within the same ~2s window).
	DefaultCreditsTTL = 2 * time.Second
	DefaultModelsTTL  = 5 * time.Minute
	DefaultInfoTTL    = 2 * time.Minute
	DefaultColdBudget = 8 * time.Second

	// IdleCreditsTTL: for accounts with NO recent model requests, credits/activity
	// can't change in real time (no consumption), so we back off to one upstream
	// fetch per this window instead of hammering every poll. Wired via ActiveFunc.
	IdleCreditsTTL = 10 * time.Minute
	// ActiveWindow: an account is "active" if it issued a request within this
	// window; only then do we keep the fast real-time TTL.
	ActiveWindow = 2 * time.Minute
)

// ActiveFunc reports whether an account (by provider+uid) has had a recent model request.
// Injected by internal at init to avoid an import cycle (internal imports
// infoengine). nil => treat everything as active (default real-time behavior).
var ActiveFunc func(p core.Provider, uid string) bool

// CredentialFreshFunc, when set, is called before an account-scoped fetch
// (credits / info / models). It returns a refreshed account when the provider's
// short-lived credential is expired or expiring, otherwise the input account.
//
// Injected by internal (EnsureFreshCredentialByAccount) so infoengine stays
// free of host/refresh dependencies; nil means no refresh. Without it, CodeArts
// model fetches signed with a stale 2h STS return HTTP 401: the multi-source
// catalogue swallowed every error, returned (empty, nil), and the model centre
// stayed at 0 models until the next successful check-in rotated the token.
var (
	credFreshMu         sync.RWMutex
	CredentialFreshFunc func(acc *core.Account) *core.Account
)

// SetCredentialFreshFunc installs the pre-fetch credential refresh hook.
func SetCredentialFreshFunc(fn func(acc *core.Account) *core.Account) {
	credFreshMu.Lock()
	CredentialFreshFunc = fn
	credFreshMu.Unlock()
}

func freshCredential(acc *core.Account) *core.Account {
	if acc == nil {
		return nil
	}
	credFreshMu.RLock()
	fn := CredentialFreshFunc
	credFreshMu.RUnlock()
	if fn == nil {
		return acc
	}
	if fresh := fn(acc); fresh != nil {
		return fresh
	}
	return acc
}

// CreditLastGoodStore is the pluggable persistence hook for the last valid
// credit snapshot per account. Injected by internal at init so infoengine stays
// dependency-free (internal imports infoengine, not vice versa). It lets a
// process restart or a sustained upstream outage serve the last known balance
// instead of showing 0.
var (
	creditHookMu       sync.RWMutex
	CreditLastGoodLoad func(provider, uid string) *core.CreditSnapshot
	CreditLastGoodSave func(provider, uid string, snapshot *core.CreditSnapshot)
)

// SetCreditLastGoodHooks installs the persistence hooks (called once by the
// internal package init; tests may swap them). Guarded so background refresh
// goroutines never race with a concurrent hook swap.
func SetCreditLastGoodHooks(load func(provider, uid string) *core.CreditSnapshot, save func(provider, uid string, snapshot *core.CreditSnapshot)) {
	creditHookMu.Lock()
	CreditLastGoodLoad = load
	CreditLastGoodSave = save
	creditHookMu.Unlock()
}

func loadLastGoodCredit(p core.Provider, uid string) *core.CreditSnapshot {
	if uid == "" {
		return nil
	}
	creditHookMu.RLock()
	load := CreditLastGoodLoad
	creditHookMu.RUnlock()
	if load == nil {
		return nil
	}
	return load(string(p), uid)
}

func saveLastGoodCredit(p core.Provider, uid string, snap *core.CreditSnapshot) {
	if uid == "" || !creditSnapshotUsable(snap) {
		return
	}
	creditHookMu.RLock()
	save := CreditLastGoodSave
	creditHookMu.RUnlock()
	if save == nil {
		return
	}
	save(string(p), uid, snap)
}

// creditSnapshotUsable reports whether a snapshot carries a meaningful balance
// rather than a failed/zero-shaped response. A legitimate account can have
// remain=0 with size>0 (fully spent); an "empty" snapshot (size<=0 and
// remain<=0 and no packages) is treated as unusable so it can never overwrite
// the last good value.
func creditSnapshotUsable(snap *core.CreditSnapshot) bool {
	if snap == nil {
		return false
	}
	if snap.Remain > 0 || snap.Size > 0 || snap.Used > 0 || len(snap.Packages) > 0 {
		return true
	}
	// Enterprise unlimited plans report -1/-1: that is a valid state.
	return snap.Remain < 0 || snap.Size < 0
}

func accountActive(p core.Provider, uid string) bool {
	if ActiveFunc == nil {
		return true
	}
	return ActiveFunc(p, uid)
}

// InfoEngine is the read-only data relay.
type InfoEngine struct {
	eng *engine.Engine

	creditsTTL, modelsTTL, infoTTL time.Duration

	mu            sync.Mutex
	cache         map[string]*entry // key = kind|provider|uid
	sf            map[string]*call
	invalidatedAt map[string]time.Time // key -> last invalidate time (guards async-refresh overwrite)

	now func() time.Time
}

type entry struct {
	val       any
	err       error // cached failure; served until failureTTL elapses
	fetchedAt time.Time
	failures  int // consecutive failed fetches; val stays last-good until threshold
}

type call struct {
	wg   sync.WaitGroup
	done chan struct{}
	val  any
	err  error
}

// New builds an InfoEngine over an engine.
func New(eng *engine.Engine) *InfoEngine {
	return &InfoEngine{
		eng:           eng,
		creditsTTL:    DefaultCreditsTTL,
		modelsTTL:     DefaultModelsTTL,
		infoTTL:       DefaultInfoTTL,
		cache:         map[string]*entry{},
		invalidatedAt: map[string]time.Time{},
		sf:            map[string]*call{},
		now:           time.Now,
	}
}

// maxCacheEntries bounds the infoengine cache. Stale entries are returned with
// stale-while-revalidate but the map itself is capped by count with LRU eviction
// so it stays bounded across many accounts (V3 #23).
const maxCacheEntries = 512

// failureTTL bounds how long a failed fetch is remembered. Without it a failing
// upstream (e.g. an unreachable CodeArts /snap-manager host) is re-fetched on
// every panel poll because only successes are cached: each poll then blocks
// synchronously for the full transport timeout (30s) and the account list
// never renders. Remembering the failure turns repeated polls into instant
// cache hits and lets the background refresh retry at a sane cadence instead.
const failureTTL = 15 * time.Second

// maxConsecutiveFailures is how many fetches must fail in a row before a stale
// cached value is dropped in favour of showing zero. Below the threshold the
// last good value is served instead, so a single transient upstream hiccup on
// an active (2s TTL) account does not make the panel flash 0 -> value -> 0.
const maxConsecutiveFailures = 10

// invalidatedTTL bounds invalidatedAt entries (they only matter while an
// in-flight refresh could overwrite fresh data — after this window they're
// meaningless and can be dropped). V3 #23.
const invalidatedTTL = 10 * time.Minute

// sweepLocked evicts the oldest cache entry beyond maxCacheEntries and drops
// stale invalidatedAt markers. Caller must hold ie.mu.
func (ie *InfoEngine) sweepLocked(now time.Time) {
	for k, t := range ie.invalidatedAt {
		if now.Sub(t) > invalidatedTTL {
			delete(ie.invalidatedAt, k)
		}
	}
	if len(ie.cache) >= maxCacheEntries {
		oldest := ""
		var oldestT time.Time
		for k, e := range ie.cache {
			if oldest == "" || e.fetchedAt.Before(oldestT) {
				oldest, oldestT = k, e.fetchedAt
			}
		}
		if oldest != "" {
			delete(ie.cache, oldest)
		}
	}
}

func key(kind, acc string) string { return kind + "|" + acc }

func cacheKey(p core.Provider, uid string) string { return string(p) + "|" + uid }

// GetCredits returns the (cached) credit snapshot for the account. On a failed
// or empty fetch it falls back to the in-memory last-good snapshot, then the
// persisted last-good snapshot so a process restart or upstream outage never
// blanks the balance.
func (ie *InfoEngine) GetCredits(ctx context.Context, acc *core.Account) (*core.CreditSnapshot, error) {
	v, err := ie.get(ctx, "credits", acc, ie.creditsTTL, func(c core.Core) (any, error) {
		return ie.fetchCredits(ctx, c, acc)
	})
	if err == nil {
		if s, ok := v.(*core.CreditSnapshot); ok && creditSnapshotUsable(s) {
			return s, nil
		}
	}
	if s := ie.creditsFallback(acc); s != nil {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	return v.(*core.CreditSnapshot), nil
}

// creditsFallback returns the last-good credit snapshot from the in-memory
// cache or the persisted store (used when an upstream fetch fails or returns an
// unusable/zero snapshot).
func (ie *InfoEngine) creditsFallback(acc *core.Account) *core.CreditSnapshot {
	if acc == nil {
		return nil
	}
	k := key("credits", cacheKey(acc.Provider, acc.UID))
	ie.mu.Lock()
	e := ie.cache[k]
	ie.mu.Unlock()
	if e != nil {
		if s, ok := e.val.(*core.CreditSnapshot); ok && creditSnapshotUsable(s) {
			return s
		}
	}
	if s := loadLastGoodCredit(acc.Provider, acc.UID); creditSnapshotUsable(s) {
		return s
	}
	return nil
}

// GetCreditsFresh is GetCredits for the FOREGROUND credit poll. The only real
// difference from GetCredits is that a STALE entry for an ACTIVE account is
// refreshed SYNCHRONOUSLY (via singleflight, so concurrent callers share the
// fetch) instead of the stale-while-revalidate path that returns the old value
// and refreshes in the background — that path is why an account actively burning
// credits looked stuck. IDLE accounts keep their long cache (an idle balance only
// changes on expiry, so the cached value IS the real value — no need to re-hit
// upstream every 2.5s). On a sync-refresh error we fall back to the last cached
// value rather than failing the poll.
func (ie *InfoEngine) GetCreditsFresh(ctx context.Context, acc *core.Account) (*core.CreditSnapshot, error) {
	k := key("credits", cacheKey(acc.Provider, acc.UID))
	idle := !accountActive(acc.Provider, acc.UID)
	ie.mu.Lock()
	e := ie.cache[k]
	ie.mu.Unlock()
	now := ie.now()
	if e != nil {
		// Remembered failure still inside failureTTL: don't block the foreground
		// poll on another full-timeout fetch; serve last-good (or nil) and retry
		// in the background instead.
		if e.err != nil {
			if now.Sub(e.fetchedAt) < failureTTL {
				if s, ok := e.val.(*core.CreditSnapshot); ok && creditSnapshotUsable(s) {
					return s, nil
				}
				if s := ie.creditsFallback(acc); s != nil {
					return s, nil
				}
				return nil, e.err
			}
		} else {
			var fresh bool
			if idle {
				fresh = idleCreditsFresh(e.val, now, e.fetchedAt) // idle: long cache is fine
			} else {
				fresh = now.Sub(e.fetchedAt) < ie.creditsTTL // active: 2s real-time window
			}
			if fresh {
				if s, ok := e.val.(*core.CreditSnapshot); ok && creditSnapshotUsable(s) {
					return s, nil
				}
			}
		}
	}
	return ie.RefreshCredits(ctx, acc)
}

// RefreshCredits bypasses the freshness window for a known billing event, but
// keeps the current balance visible during the singleflight fetch.
func (ie *InfoEngine) RefreshCredits(ctx context.Context, acc *core.Account) (*core.CreditSnapshot, error) {
	k := key("credits", cacheKey(acc.Provider, acc.UID))
	v, err := ie.doFetch(ctx, k, acc, func(c core.Core) (any, error) {
		return ie.fetchCredits(ctx, c, acc)
	})
	if err != nil {
		if s := ie.creditsFallback(acc); s != nil {
			return s, nil // fall back to last-good on transient upstream error
		}
		return nil, err
	}
	if s, ok := v.(*core.CreditSnapshot); ok && s != nil {
		if !creditSnapshotUsable(s) {
			// An unusable/zero-shaped snapshot from upstream is treated as a
			// failure: keep serving the last good value rather than flashing 0.
			if fb := ie.creditsFallback(acc); fb != nil {
				return fb, nil
			}
		}
		return s, nil
	}
	if s := ie.creditsFallback(acc); s != nil {
		return s, nil
	}
	return v.(*core.CreditSnapshot), nil
}

// GetAccountInfo returns the (cached) account detail.
func (ie *InfoEngine) GetAccountInfo(ctx context.Context, acc *core.Account) (*core.AccountInfo, error) {
	v, err := ie.get(ctx, "info", acc, ie.infoTTL, func(c core.Core) (any, error) {
		return ie.fetchAccountInfo(ctx, c, acc)
	})
	if err != nil {
		return nil, err
	}
	return v.(*core.AccountInfo), nil
}

// GetModels returns the (cached) catalogue for the account.
func (ie *InfoEngine) GetModels(ctx context.Context, acc *core.Account) ([]core.ModelInfo, error) {
	v, err := ie.get(ctx, "models", acc, ie.modelsTTL, func(c core.Core) (any, error) {
		return ie.fetchModels(ctx, c, acc)
	})
	if err != nil {
		return nil, err
	}
	return v.([]core.ModelInfo), nil
}

// GetCachedModels returns the cached model catalogue WITHOUT an upstream call —
// nil when nothing is cached yet (the caller degrades gracefully). The chat path
// uses it to clamp max_tokens against the model's real advertised output limit,
// which the catalogue already carries (ModelInfo.MaxOut), instead of hardcoding.
func (ie *InfoEngine) GetCachedModels(acc *core.Account) []core.ModelInfo {
	if acc == nil {
		return nil
	}
	k := key("models", cacheKey(acc.Provider, acc.UID))
	ie.mu.Lock()
	e := ie.cache[k]
	ie.mu.Unlock()
	if e == nil {
		return nil
	}
	// doFetch retains the last successful catalogue on transient failures.
	// It remains authoritative for the executor's output limit until replaced.
	if m, ok := e.val.([]core.ModelInfo); ok {
		return m
	}
	return nil
}

// RefreshOnHit runs in the request-hit worker. Bypass the TTL without deleting
// live entries or invalidating an already running refresh for this account.
func (ie *InfoEngine) RefreshOnHit(ctx context.Context, acc *core.Account, credits bool) {
	if credits {
		_, _ = ie.RefreshCredits(ctx, acc)
	}
	ck := cacheKey(acc.Provider, acc.UID)
	_, _ = ie.doFetch(ctx, key("info", ck), acc, func(c core.Core) (any, error) {
		return ie.fetchAccountInfo(ctx, c, acc)
	})
	_, _ = ie.doFetch(ctx, key("models", ck), acc, func(c core.Core) (any, error) {
		return ie.fetchModels(ctx, c, acc)
	})
}

// Invalidate drops cached data for the account after a write action.
func (ie *InfoEngine) Invalidate(acc *core.Account) {
	k := cacheKey(acc.Provider, acc.UID)
	ie.mu.Lock()
	defer ie.mu.Unlock()
	now := ie.now()
	for _, kind := range []string{"credits", "info", "models"} {
		kk := key(kind, k)
		delete(ie.cache, kk)
		ie.invalidatedAt[kk] = now // block an in-flight refresh from re-writing stale data
	}
}

// get: cache hit → return; miss/stale → singleflight fetch → cache → return.
// Cold start (no prior cache) blocks up to coldBudget; otherwise stale-while-
// revalidate returns stale immediately and refreshes in background.
func (ie *InfoEngine) get(ctx context.Context, kind string, acc *core.Account, ttl time.Duration, fetch func(core.Core) (any, error)) (any, error) {
	ck := cacheKey(acc.Provider, acc.UID)
	k := key(kind, ck)

	idle := !accountActive(acc.Provider, acc.UID)
	// Active accounts keep the fast real-time TTL. Idle accounts don't consume
	// credits, so their balance can only change when a credit package EXPIRES —
	// therefore we only need to re-fetch them at the next GLOBAL refresh tick
	// after their nearest package expiry, not on a fixed timer.
	if idle && kind != "credits" && ttl < IdleCreditsTTL {
		ttl = IdleCreditsTTL
	}
	ie.mu.Lock()
	e := ie.cache[k]
	ie.mu.Unlock()

	now := ie.now()
	if e != nil {
		// A remembered failure: serve the error until failureTTL, refreshing in
		// the background so a recovered upstream is picked up without blocking
		// the caller on every poll.
		if e.err != nil {
			if now.Sub(e.fetchedAt) < failureTTL {
				// Serve the retained last-good value if the failure has not yet
				// crossed maxConsecutiveFailures; otherwise surface the error.
				if e.val != nil {
					return e.val, nil
				}
				return nil, e.err
			}
			ie.refreshAsync(ctx, k, acc, fetch)
			if e.val != nil {
				return e.val, nil
			}
			return nil, e.err
		}
		fresh := false
		if idle && kind == "credits" {
			fresh = idleCreditsFresh(e.val, now, e.fetchedAt)
		} else {
			fresh = now.Sub(e.fetchedAt) < ttl
		}
		if fresh {
			return e.val, nil // fresh hit
		}
		// stale: return stale, refresh in background (stale-while-revalidate)
		ie.refreshAsync(ctx, k, acc, fetch)
		return e.val, nil
	}

	// cold: block (bounded)
	return ie.doFetch(ctx, k, acc, fetch)
}

// GetCachedCredits returns the cached credit snapshot WITHOUT any upstream call.
// A cold or expired entry returns (nil, nil) and kicks off a background refresh.
// This is the non-blocking read the account LIST should use: the list must render
// immediately even when an upstream is slow or unreachable, with the fresh value
// arriving on a later poll. A remembered failure within failureTTL is reported as
// (nil, nil) too — the list is not the place to surface credit errors.
func (ie *InfoEngine) GetCachedCredits(acc *core.Account) (*core.CreditSnapshot, error) {
	if acc == nil {
		return nil, nil
	}
	ck := cacheKey(acc.Provider, acc.UID)
	k := key("credits", ck)
	ie.mu.Lock()
	e := ie.cache[k]
	ie.mu.Unlock()
	now := ie.now()
	if e != nil {
		if e.err != nil {
			if now.Sub(e.fetchedAt) >= failureTTL {
				ie.refreshAsync(context.Background(), k, acc, func(c core.Core) (any, error) {
					return ie.fetchCredits(context.Background(), c, acc)
				})
			}
			// Serve the last good snapshot during a transient outage (doFetch keeps
			// it in e.val until maxConsecutiveFailures); only a truly-broken account
			// (value dropped past the threshold) reports nil -> the panel shows 0.
			if s, ok := e.val.(*core.CreditSnapshot); ok && creditSnapshotUsable(s) {
				return s, nil
			}
			if s := ie.creditsFallback(acc); s != nil {
				return s, nil
			}
			return nil, nil
		}
		if s, ok := e.val.(*core.CreditSnapshot); ok && creditSnapshotUsable(s) {
			// Serve the cached value regardless of TTL; refresh stale entries in
			// the background so the list never blocks. Idle accounts (no recent
			// model request => credits cannot change) use the LONG idle TTL here
			// too: the panel polls ~2.5s and calls this per account, so a fixed 2s
			// TTL made every idle account fire a fresh upstream fetch every poll.
			ttl := ie.creditsTTL
			if !accountActive(acc.Provider, acc.UID) {
				ttl = IdleCreditsTTL
			}
			if now.Sub(e.fetchedAt) >= ttl {
				ie.refreshAsync(context.Background(), k, acc, func(c core.Core) (any, error) {
					return ie.fetchCredits(context.Background(), c, acc)
				})
			}
			return s, nil
		}
		if s := ie.creditsFallback(acc); s != nil {
			if now.Sub(e.fetchedAt) >= failureTTL {
				ie.refreshAsync(context.Background(), k, acc, func(c core.Core) (any, error) {
					return ie.fetchCredits(context.Background(), c, acc)
				})
			}
			return s, nil
		}
		return nil, nil
	}
	// Cold: warm the cache in the background. Prefer the persisted last-good
	// snapshot immediately so a process restart never flashes 0 while the fresh
	// fetch is in flight.
	ie.refreshAsync(context.Background(), k, acc, func(c core.Core) (any, error) {
		return ie.fetchCredits(context.Background(), c, acc)
	})
	if s := ie.creditsFallback(acc); s != nil {
		return s, nil
	}
	return nil, nil
}

// GetCachedAccountInfo is the non-blocking counterpart of GetAccountInfo for the
// account list: cached value or (nil, nil) plus a background refresh.
func (ie *InfoEngine) GetCachedAccountInfo(acc *core.Account) *core.AccountInfo {
	if acc == nil {
		return nil
	}
	ck := cacheKey(acc.Provider, acc.UID)
	k := key("info", ck)
	ie.mu.Lock()
	e := ie.cache[k]
	ie.mu.Unlock()
	now := ie.now()
	if e != nil {
		if e.err != nil {
			if now.Sub(e.fetchedAt) >= failureTTL {
				ie.refreshAsync(context.Background(), k, acc, func(c core.Core) (any, error) {
					return ie.fetchAccountInfo(context.Background(), c, acc)
				})
			}
			if ai, ok := e.val.(*core.AccountInfo); ok {
				return ai // retain last-good during transient failure
			}
			return nil
		}
		if ai, ok := e.val.(*core.AccountInfo); ok {
			if now.Sub(e.fetchedAt) >= ie.infoTTL {
				ie.refreshAsync(context.Background(), k, acc, func(c core.Core) (any, error) {
					return ie.fetchAccountInfo(context.Background(), c, acc)
				})
			}
			return ai
		}
		return nil
	}
	ie.refreshAsync(context.Background(), k, acc, func(c core.Core) (any, error) {
		return ie.fetchAccountInfo(context.Background(), c, acc)
	})
	return nil
}

// GlobalRefreshPeriod is the grid the UI's high-frequency poll runs on (~2.5s).
// An idle account is re-fetched at the FIRST such tick after its nearest package
// expiry — i.e. the same cadence active accounts refresh on, but only once (right
// after an expiry event), then it goes quiet again until the next expiry.
const GlobalRefreshPeriod = 2500 * time.Millisecond

func nextGlobalTickAfter(t time.Time) time.Time {
	p := int64(GlobalRefreshPeriod / time.Millisecond)
	ms := t.UnixMilli()
	return time.UnixMilli((ms/p + 1) * p)
}

// idleCreditsFresh decides whether a cached credit snapshot for an IDLE account
// is still valid: valid until the next global refresh tick after the nearest
// future package expiry. No future expiry => valid until a far horizon (it won't
// change without consumption).
func idleCreditsFresh(v any, now, fetchedAt time.Time) bool {
	snap, ok := v.(*core.CreditSnapshot)
	if !ok || snap == nil {
		return false
	}
	var nearest time.Time
	for _, p := range snap.Packages {
		if p.Expired || p.Remain <= 0 {
			continue
		}
		exp, ok := parseExpiryLoose(p.CycleEnd)
		if !ok {
			continue
		}
		if !exp.After(now) {
			// Package rolled over (expiry passed) since fetch. It needs ONE refetch
			// at the first global tick AFTER its expiry — but only if we haven't
			// already refreshed past that tick (fetchedAt >= that tick). Otherwise
			// it's already been handled and must not cause perpetual refetching.
			tick := nextGlobalTickAfter(exp)
			if now.Before(tick) {
				return true // the handling tick hasn't arrived yet -> hold
			}
			if fetchedAt.Before(tick) {
				return false // rollover happened, not yet refetched -> refetch now
			}
			continue // already refetched after rollover -> ignore this package
		}
		if nearest.IsZero() || exp.Before(nearest) {
			nearest = exp
		}
	}
	if nearest.IsZero() {
		// No live package with a known future expiry → stable (idle, no consumption).
		return true
	}
	// Fresh until the first global tick AT/after the nearest future expiry.
	deadline := nextGlobalTickAfter(nearest)
	return now.Before(deadline)
}

// parseExpiryLoose parses a CreditPackage.CycleEnd (either "YYYY-MM-DD HH:mm:ss"
// or a unix seconds/ms number string) back into a time.
func parseExpiryLoose(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02"} {
		if d, err := time.ParseInLocation(layout, s, shared.CSTLoc); err == nil {
			return d, true
		}
	}
	if d, err := time.Parse(time.RFC3339, s); err == nil {
		return d, true
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil && f > 0 {
		n := int64(f)
		if n > 1_000_000_000_000 {
			return time.UnixMilli(n), true
		}
		return time.Unix(n, 0), true
	}
	return time.Time{}, false
}

func (ie *InfoEngine) refreshAsync(ctx context.Context, k string, acc *core.Account, fetch func(core.Core) (any, error)) {
	// Deduplicate: if a fetch for this key is already in flight, do not spawn
	// another waiter goroutine (the poll paths call this every 2.5s).
	ie.mu.Lock()
	_, busy := ie.sf[k]
	ie.mu.Unlock()
	if busy {
		return
	}
	go func() {
		bg := context.Background()
		_, _ = ie.doFetch(bg, k, acc, fetch)
	}()
}

// RefreshModelsAsync triggers a background fetch of the account's model
// catalogue regardless of cache freshness (used by UI-focus hand-off so the
// focused account's catalogue goes live on the next poll). No-op return; the
// result lands in the cache for subsequent GetModels calls.
func (ie *InfoEngine) RefreshModelsAsync(acc *core.Account) {
	if acc == nil {
		return
	}
	k := key("models", cacheKey(acc.Provider, acc.UID))
	ie.refreshAsync(context.Background(), k, acc, func(c core.Core) (any, error) {
		return ie.fetchModels(context.Background(), c, acc)
	})
}

// modelWarmRegisterGrace bounds how long WaitModels waits for a just-kicked
// warm to register its singleflight call. A goroutine that is actually running
// registers within microseconds; no registration in this window means the kick
// was deduplicated away or already finished.
const modelWarmRegisterGrace = 750 * time.Millisecond

// WaitModels waits up to d for a background model warm (kicked by
// RefreshModelsAsync) to land in the cache and returns the catalogue as soon as
// it is available. It returns nil when the budget elapses or the in-flight
// fetch finished without leaving a catalogue (upstream failure, or a result
// discarded by a concurrent Invalidate).
//
// Why this exists: HandleModelsGet is non-blocking, so a cold catalogue used to
// answer before its own warm finished and the model centre rendered 0 models
// until the next manual refresh. Waiting on the singleflight call gives the
// FIRST request the warm result without running a cold upstream fetch on the
// handler goroutine (and without waiting the full upstream timeout on failure).
func (ie *InfoEngine) WaitModels(acc *core.Account, d time.Duration) []core.ModelInfo {
	if acc == nil {
		return nil
	}
	if m := ie.GetCachedModels(acc); len(m) > 0 {
		return m
	}
	if d <= 0 {
		return nil
	}
	k := key("models", cacheKey(acc.Provider, acc.UID))
	deadline := time.Now().Add(d)
	start := time.Now()
	sawInflight := false
	for {
		if m := ie.GetCachedModels(acc); len(m) > 0 {
			return m
		}
		ie.mu.Lock()
		c := ie.sf[k]
		ie.mu.Unlock()
		if c != nil {
			sawInflight = true
			wait := time.Until(deadline)
			if wait <= 0 {
				return ie.GetCachedModels(acc)
			}
			t := time.NewTimer(wait)
			select {
			case <-c.done:
				t.Stop()
			case <-t.C:
				t.Stop()
				return ie.GetCachedModels(acc)
			}
			// doFetch closes done BEFORE it stores the result and removes the
			// singleflight entry; wait (briefly) for that removal so the read
			// below observes the stored catalogue.
			for time.Now().Before(deadline) {
				ie.mu.Lock()
				_, still := ie.sf[k]
				ie.mu.Unlock()
				if !still {
					break
				}
				time.Sleep(2 * time.Millisecond)
			}
			return ie.GetCachedModels(acc)
		}
		now := time.Now()
		if !now.Before(deadline) {
			return nil
		}
		if !sawInflight && now.Sub(start) > modelWarmRegisterGrace {
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// doFetch runs fetch under singleflight (per key) and stores result.
func (ie *InfoEngine) doFetch(ctx context.Context, k string, acc *core.Account, fetch func(core.Core) (any, error)) (any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ie.mu.Lock()
	if c, ok := ie.sf[k]; ok {
		ie.mu.Unlock()
		// A waiter must honour its own context deadline: waiting on another
		// caller's slow fetch with wg.Wait() ignored the caller's timeout and
		// kept a management handler blocked for the full upstream timeout.
		select {
		case <-c.done:
			return c.val, c.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	c := &call{done: make(chan struct{})}
	c.wg.Add(1)
	ie.sf[k] = c
	fetchStart := ie.now() // when this fetch began (before touching upstream)
	ie.mu.Unlock()

	// Always signal waiters even if fetch panics, otherwise concurrent callers
	// block forever.
	func() {
		defer c.wg.Done()
		defer func() {
			if r := recover(); r != nil {
				c.err = fmt.Errorf("infoengine fetch panic: %v", r)
			}
		}()
		c.val, c.err = fetch(core.Dispatch(acc.Provider))
	}()
	// Signal waiters as soon as the fetch result is published (c.val/c.err are
	// written before this close, so receiving from the closed channel gives
	// waiters a happens-before edge without holding ie.mu).
	close(c.done)

	ie.mu.Lock()
	delete(ie.sf, k)
	// Don't cache if an Invalidate happened AFTER this fetch began — the fetched
	// data may predate the write that triggered the invalidation (stale-while-
	// revalidate overwrite). The current caller still gets c.val this round.
	if !ie.invalidatedAt[k].After(fetchStart) {
		if ie.cache[k] == nil {
			ie.sweepLocked(ie.now()) // replacements need no eviction
		}
		if c.err == nil {
			ie.cache[k] = &entry{val: c.val, fetchedAt: ie.now()}
		} else {
			// A failed fetch must NOT clobber the last good value: keep c.val=nil but
			// retain the prior snapshot and bump the consecutive-failure count, so an
			// active account keeps showing its last balance instead of flashing 0 on
			// every transient error. Only past maxConsecutiveFailures do we drop the
			// stale value (account considered truly broken -> show 0).
			prev := ie.cache[k]
			var keep any
			failures := 1
			if prev != nil {
				keep = prev.val
				failures = prev.failures + 1
			}
			// Unlike balances, model limits remain useful through an extended
			// outage. Only a replacement, eviction or hard invalidation clears them.
			if failures >= maxConsecutiveFailures && !strings.HasPrefix(k, "models|") {
				keep = nil
			}
			ie.cache[k] = &entry{val: keep, err: c.err, fetchedAt: ie.now(), failures: failures}
		}
	}
	ie.mu.Unlock()

	// Credits need extra protection: an upstream response that parses into an
	// ALL-ZERO snapshot (e.g. summary returned an empty data object) is not a
	// real balance. Treat it as a failure and keep/persist the last good value
	// so the panel never flashes 0 after a transient upstream failure. A valid
	// snapshot is persisted so a process restart or long outage can serve it.
	if isCreditKey(k) {
		if c.err == nil {
			if snap, ok := c.val.(*core.CreditSnapshot); ok {
				if creditSnapshotUsable(snap) {
					saveLastGoodCredit(acc.Provider, acc.UID, snap)
				} else {
					if fb := ie.creditsFallback(acc); fb != nil {
						return fb, nil
					}
				}
			}
		} else {
			if fb := ie.creditsFallback(acc); fb != nil {
				return fb, nil
			}
		}
	}
	return c.val, c.err
}

// isCreditKey reports whether a cache key holds a credits snapshot.
func isCreditKey(k string) bool { return strings.HasPrefix(k, "credits|") }

// --- fetchers: load spec (core) → engine → parse (core) ---

func (ie *InfoEngine) fetchCredits(ctx context.Context, c core.Core, acc *core.Account) (any, error) {
	acc = freshCredential(acc)
	// Providers with a multi-source credit model (e.g. WorkBuddy CN: summary +
	// paid/free packages, or an enterprise usage endpoint) assemble it
	// themselves via the engine callback; others use the single spec/parse pair.
	if mcf, ok := c.(core.MultiCreditsFetcher); ok {
		do := func(spec *engine.RequestSpec) ([]byte, error) {
			body, status, err := ie.eng.Do(ctx, *spec)
			if err != nil {
				return nil, err
			}
			if status >= 400 {
				return nil, &upstreamStatusError{"credits", status}
			}
			return body, nil
		}
		return mcf.FetchCredits(acc, do)
	}
	spec, err := c.SpecCredits(acc)
	if err != nil {
		return nil, err
	}
	body, status, err := ie.eng.Do(ctx, *spec)
	if err != nil {
		return nil, err
	}
	if status >= 400 {
		// Never cache an error body as a successful snapshot.
		return nil, &upstreamStatusError{"credits", status}
	}
	return c.ParseCredits(body)
}

func (ie *InfoEngine) fetchAccountInfo(ctx context.Context, c core.Core, acc *core.Account) (any, error) {
	acc = freshCredential(acc)
	spec, err := c.SpecAccountInfo(acc)
	if err != nil {
		return nil, err
	}
	body, status, err := ie.eng.Do(ctx, *spec)
	if err != nil {
		return nil, err
	}
	if status >= 400 {
		return nil, &upstreamStatusError{"account info", status}
	}
	return c.ParseAccountInfo(body)
}

func (ie *InfoEngine) fetchModels(ctx context.Context, c core.Core, acc *core.Account) (any, error) {
	acc = freshCredential(acc)
	// Providers with a multi-source catalogue (e.g. CodeArts) assemble it
	// themselves via the engine callback; others use the single spec/parse pair.
	if mmf, ok := c.(core.MultiModelFetcher); ok {
		do := func(spec *engine.RequestSpec) ([]byte, error) {
			body, status, err := ie.eng.Do(ctx, *spec)
			if err != nil {
				return nil, err
			}
			if status >= 400 {
				return nil, &upstreamStatusError{"models", status}
			}
			return body, nil
		}
		models, err := mmf.FetchModels(acc, do)
		if err != nil {
			return nil, err
		}
		if len(models) == 0 {
			// An empty catalogue is not a usable result: caching it would blank
			// the model centre for the whole TTL. Treat it as a failure so the
			// last-good catalogue is kept and the next poll retries.
			return nil, fmt.Errorf("infoengine: empty model catalogue")
		}
		return models, nil
	}
	spec, err := c.SpecModels(acc)
	if err != nil {
		return nil, err
	}
	body, status, err := ie.eng.Do(ctx, *spec)
	if err != nil {
		return nil, err
	}
	if status >= 400 {
		return nil, &upstreamStatusError{"models", status}
	}
	models, err := c.ParseModels(body)
	if err != nil {
		return nil, err
	}
	if len(models) == 0 {
		return nil, fmt.Errorf("infoengine: empty model catalogue")
	}
	return models, nil
}

// upstreamStatusError reports a non-2xx upstream response so the relay never
// caches an error body as a valid snapshot.
type upstreamStatusError struct {
	kind   string
	status int
}

func (e *upstreamStatusError) Error() string {
	return "infoengine: " + e.kind + " upstream HTTP " + strconv.Itoa(e.status)
}
