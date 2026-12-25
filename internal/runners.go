package internal

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_cn"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// authRefreshLock per-auth mutex + last map (from executor).
var (
	refreshLocksMu sync.Mutex
	refreshLocks   = map[string]*sync.Mutex{}
)

func ProviderForParse(explicit string, storage []byte) core.Provider {
	p := strings.ToLower(strings.TrimSpace(explicit))
	// An explicit, unambiguous region marker wins outright.
	switch p {
	case "codearts":
		return core.ProviderCodeArts
	case "workbuddy-cn":
		return core.ProviderWBCN
	}
	// "workbuddy" is the shared product-family name for BOTH CN and intl, so it
	// is NOT a reliable region signal — a host may pass Provider="workbuddy" for
	// a CN credential. Let the credential body's precise region target decide
	// first; only fall back to intl when the body gives no region hint.
	if p == "workbuddy" {
		if k := ProviderKeyFromStorage(storage); k == "workbuddy-cn" {
			return core.ProviderWBCN
		}
		return core.ProviderWBIntl
	}
	if k := ProviderKeyFromStorage(storage); k != "" {
		switch k {
		case "codearts":
			return core.ProviderCodeArts
		case "workbuddy-cn":
			return core.ProviderWBCN
		case "workbuddy":
			return core.ProviderWBIntl
		}
	}
	return ""
}

func SanitizeUID(uid string) string {
	uid = strings.TrimSpace(uid)
	var b strings.Builder
	for _, r := range uid {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == '@' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	out := b.String()
	if len(out) > 64 {
		out = out[:64]
	}
	return out
}

func GrowthDo(spec *engine.RequestSpec) (json.RawMessage, error) {
	ctx, cancel := ReqCtxFor(spec.Timeout)
	defer cancel()
	out, status, err := Eng.Do(ctx, *spec)
	if err != nil {
		return nil, err
	}
	if status >= 400 {
		var env wb_cn.GrowthAPIEnvelope
		msg := ""
		if json.Unmarshal(out, &env) == nil && env.Code != 0 {
			msg = env.Msg
		}
		if msg == "" {
			msg = shared.Truncate(shared.RedactSecrets(string(out)), 120)
		}
		return nil, fmt.Errorf("http %d: %s", status, msg)
	}
	return wb_cn.UnwrapGrowthData(out)
}

func GrowthDoRaw(spec *engine.RequestSpec) ([]byte, error) {
	ctx, cancel := ReqCtxFor(spec.Timeout)
	defer cancel()
	out, status, err := Eng.Do(ctx, *spec)
	if err != nil {
		return nil, err
	}
	if status >= 400 {
		return nil, fmt.Errorf("http %d: %s", status, shared.Truncate(shared.RedactSecrets(string(out)), 120))
	}
	return out, nil
}

// EnsureFreshCredential refreshes a short-lived credential (CodeArts STS ~2h)
// before an activity/check-in call. The executor refresh path runs before model
// requests and the STS ticker runs in the background, but activity calls
// (delivery/claim/confirm, credit probes) have their own call sites; if the
// ticker has not rotated the token yet (e.g. right after plugin load, or after
// a failed rotation), signing with the expired STS returns APIG.0301. Calling
// this before each signed action keeps the action path off stale credentials.
// Returns the fresh account on success, or the original account when no refresh
// is needed / refresh failed (caller still attempts the request).
func EnsureFreshCredential(c core.Core, acc *core.Account, authIndex string) *core.Account {
	if c == nil || acc == nil {
		return acc
	}
	rc, ok := c.(core.RefreshableCredential)
	if !ok || !rc.ExpiresSoon(acc) {
		return acc
	}
	if fresh := RefreshCredentialLocked(c, authIndex, acc); fresh != nil {
		return fresh
	}
	return acc
}

var (
	refreshAsyncMu       sync.Mutex
	refreshAsyncInflight = map[string]bool{}
)

// EnsureFreshCredentialAsync is the NON-BLOCKING counterpart of
// EnsureFreshCredential for read-only poll handlers: an expiring credential is
// refreshed in the background (deduplicated per auth index) instead of making
// the handler wait on a token-refresh HTTP round-trip. The caller keeps using
// the current account; the next poll sees the rotated credential.
func EnsureFreshCredentialAsync(c core.Core, acc *core.Account, authIndex string) *core.Account {
	if c == nil || acc == nil {
		return acc
	}
	rc, ok := c.(core.RefreshableCredential)
	if !ok || !rc.ExpiresSoon(acc) {
		return acc
	}
	key := ResolveAuthIndex(authIndex)
	if key == "" {
		key = string(acc.Provider) + "|" + acc.UID
	}
	refreshAsyncMu.Lock()
	if refreshAsyncInflight[key] {
		refreshAsyncMu.Unlock()
		return acc
	}
	refreshAsyncInflight[key] = true
	refreshAsyncMu.Unlock()
	go func() {
		defer func() {
			refreshAsyncMu.Lock()
			delete(refreshAsyncInflight, key)
			refreshAsyncMu.Unlock()
			if r := recover(); r != nil {
				shared.Log("error", "async credential refresh panic", map[string]any{"auth": key, "panic": fmt.Sprintf("%v", r)})
			}
		}()
		if fresh := RefreshCredentialLocked(c, authIndex, acc); fresh != nil {
			Info.Invalidate(fresh)
		}
	}()
	return acc
}

// RefreshCredentialLocked refreshes acc under the shared per-auth lock. The
// lock name is the resolved auth_index so every entry point (executor, ticker,
// manual renew, auth.refresh) serializes on the SAME key — the CA refresh_token
// is single-use, so two concurrent refreshes would spend it twice.
//
// Returns nil when the refresh failed; callers must NOT treat nil as "already
// fresh". On success the rotated credential is persisted here, so the host's
// disk-write outcome can no longer leave a spent token on disk.
func RefreshCredentialLocked(c core.Core, authID string, acc *core.Account) *core.Account {
	return refreshCredentialLocked(c, authID, acc, false)
}

// ForceRefreshCredentialLocked rotates the credential even when it is still
// inside its lead window. Used by the hourly STS heartbeat: refreshing once an
// hour keeps the ~2h CodeArts STS permanently valid instead of waiting until it
// drifts into the expiry window. Same lock / re-read / persist semantics as
// RefreshCredentialLocked (the rotated single-use refresh_token is persisted
// under the per-document lock).
func ForceRefreshCredentialLocked(c core.Core, authID string, acc *core.Account) *core.Account {
	return refreshCredentialLocked(c, authID, acc, true)
}

func refreshCredentialLocked(c core.Core, authID string, acc *core.Account, force bool) *core.Account {
	if c == nil || acc == nil {
		return nil
	}
	// Failure backoff fast path: when authID already is the auth_index (every
	// management poll passes e.AuthIndex) an active backoff is answered before
	// any host RPC (ResolveAuthIndex / auth.get), so polls stay cheap and no
	// "skipped" log line is emitted — only the original "refresh failed" (with
	// its retry_in) is logged, once per backoff window.
	if !force && authID != "" {
		if active, _ := refreshFailureActive(authID, time.Now()); active {
			return nil
		}
	}
	authIndex := ResolveAuthIndex(authID)
	lockKey := authIndex
	if lockKey == "" {
		lockKey = string(acc.Provider) + "|" + acc.UID
	}
	lock := AuthRefreshLock(lockKey)
	lock.Lock()
	defer lock.Unlock()
	// Failure backoff: a failed rotation (spent single-use refresh_token,
	// upstream 4xx, transport error) must not be retried on every management
	// poll — status/detail are polled every ~2.5s, so a credential that still
	// reads as expiring on disk would otherwise hammer the upstream and spam
	// "refresh failed" once per poll. Forced/manual refreshes bypass the gate.
	// Checked before the re-read below: a peer's successful rotation clears
	// the state, so an active backoff means there is nothing fresh to reuse.
	if !force {
		if active, _ := refreshFailureActive(lockKey, time.Now()); active {
			return nil
		}
	}
	// Under the lock: re-read the persisted credential. A peer may have rotated
	// while we waited — reuse its result instead of spending another token.
	if authIndex != "" {
		if raw, _, gerr := hostauth.GetAuth(authIndex); gerr == nil && len(raw) > 0 {
			if a2, perr := c.ParseCredential(raw); perr == nil && a2.UID == acc.UID {
				acc = a2
			}
		}
	}
	if rc, ok := c.(core.RefreshableCredential); !ok || (!force && !rc.ExpiresSoon(acc)) {
		return acc // already fresh (refreshed by a peer)
	}
	if rerr := c.RefreshToken(acc); rerr != nil {
		backoff := noteRefreshFailure(lockKey, time.Now())
		shared.Log("error", "refresh failed", map[string]any{"auth": lockKey, "err": rerr.Error(), "retry_in": backoff.String()})
		return nil // real failure — caller must not treat this as success
	}
	clearRefreshFailure(lockKey)
	if len(acc.Raw) > 0 && authIndex != "" {
		// Persist the rotated credential under the shared per-document lock, and
		// merge in any concurrent non-credential edits (proxy/product/disabled/
		// checkin_history/token_quota) made while the refresh was in flight so the
		// whole-document overwrite doesn't clobber them (and vice-versa).
		docLock := hostauth.AuthDocLock(authIndex)
		docLock.Lock()
		if curRaw, resp, gerr := hostauth.GetAuth(authIndex); gerr == nil {
			merged := MergePreservingManagedFields(curRaw, acc.Raw)
			if serr := hostauth.SaveAuth(resp.Name, merged); serr != nil {
				// CRITICAL for CA: refresh_token is single-use — if the rotated
				// credential isn't persisted, the next refresh reuses a spent token
				// and the account breaks. Surface it in the log.
				shared.Log("error", "refresh persist failed", map[string]any{"auth": authIndex, "err": serr.Error()})
			}
		}
		docLock.Unlock()
	}
	return acc
}

// --- refresh failure backoff ------------------------------------------------
//
// A failed credential rotation is sticky: the on-disk credential still reads
// as expiring (the rotation never landed), so every read path that checks
// ExpiresSoon (account list/detail polls every ~2.5s, model warm, check-in,
// growth) would retry the upstream refresh forever. That produced a
// once-per-second "refresh failed" log storm and burned upstream rate limit
// for accounts whose refresh_token was already invalidated. Failures now back
// off exponentially per auth; a successful rotation (or a forced/manual
// renew) clears the state.

const (
	refreshFailBase = 30 * time.Second
	refreshFailMax  = 10 * time.Minute
)

type refreshFailEntry struct {
	fails int
	until time.Time
}

var (
	refreshFailMu sync.Mutex
	refreshFails  = map[string]refreshFailEntry{}
)

// refreshFailureActive reports whether lockKey is still inside its failure
// backoff window and how long remains.
func refreshFailureActive(lockKey string, now time.Time) (bool, time.Duration) {
	refreshFailMu.Lock()
	e, ok := refreshFails[lockKey]
	refreshFailMu.Unlock()
	if !ok || !now.Before(e.until) {
		return false, 0
	}
	return true, e.until.Sub(now)
}

// noteRefreshFailure records a failed rotation and returns the backoff applied:
// 30s, 60s, 2m, 4m, 8m, then 10m cap.
func noteRefreshFailure(lockKey string, now time.Time) time.Duration {
	refreshFailMu.Lock()
	defer refreshFailMu.Unlock()
	if len(refreshFails) > 512 {
		for k, e := range refreshFails {
			if !now.Before(e.until) {
				delete(refreshFails, k)
			}
		}
	}
	e := refreshFails[lockKey]
	e.fails++
	d := refreshFailBase << min(e.fails-1, 5)
	if d > refreshFailMax || d <= 0 {
		d = refreshFailMax
	}
	e.until = now.Add(d)
	refreshFails[lockKey] = e
	return d
}

// clearRefreshFailure drops the backoff state after a successful rotation.
func clearRefreshFailure(lockKey string) {
	refreshFailMu.Lock()
	delete(refreshFails, lockKey)
	refreshFailMu.Unlock()
}

// ClearRefreshFailure drops the failure backoff for an auth after a rotation
// performed outside refreshCredentialLocked (manual renew, host auth.refresh).
// Without it the fast-path backoff check would keep answering nil for an
// account whose credential was just rotated successfully. key may be an
// auth_index, a file name, or a "provider|uid" lock key.
func ClearRefreshFailure(key string) {
	key = strings.TrimSpace(key)
	if key == "" {
		return
	}
	clearRefreshFailure(key)
	if idx := ResolveAuthIndex(key); idx != "" && idx != key {
		clearRefreshFailure(idx)
	}
}

// credentialFieldKeys are token-bearing fields that MUST always come from the
// freshly rotated credential and never be overwritten by the older on-disk
// document. They cover OAuth camelCase (WorkBuddy) AND CodeArts' snake_case
// STS material (cloud_dragon_token / access_key_id / secret_access_key /
// expiration / refresh_expires_at / updated_at / ...).
//
// Omitting the CodeArts fields let `cur` overwrite the rotated STS with the
// expired one: every successful refresh saved the OLD cloud_dragon_token and
// expiration back to disk, so ExpiresSoon stayed true, every poll refreshed
// again and the upstream eventually rejected the churned refresh_token
// ("refresh failed" in the host log) while the model centre stayed at 0.
var credentialFieldKeys = map[string]bool{
	"accessToken": true, "refreshToken": true, "idToken": true,
	"access_token": true, "refresh_token": true, "id_token": true,
	"expires_at": true, "expiresAt": true, "expiry": true,
	"access_key_id": true, "secret_access_key": true, "cloud_dragon_token": true,
	"security_token": true, "securitytoken": true, "expiration": true,
	"refresh_expires_at": true, "dpop_private_key": true, "code_verifier": true,
	"client_id": true, "updated_at": true,
}

// mergePreservingManagedFields writes the freshly rotated credential (fresh)
// while carrying over every non-credential field from the current on-disk
// document (cur), so a token rotation cannot clobber a concurrently-set proxy,
// quota, floor, note or future plugin-managed field. Credential-bearing fields
// come from fresh; all other current fields are authoritative.
func MergePreservingManagedFields(cur, fresh []byte) []byte {
	var curDoc, freshDoc map[string]json.RawMessage
	if json.Unmarshal(cur, &curDoc) != nil || json.Unmarshal(fresh, &freshDoc) != nil {
		return fresh // can't merge safely — prefer the rotated credential
	}
	// Credential fields that MUST come from the freshly rotated document.
	credentialKeys := map[string]bool{
		"type": true, "provider": true, "oauth_provider": true,
		"email": true, "project_id": true,
	}
	for k := range credentialFieldKeys {
		credentialKeys[k] = true
	}
	for k, v := range curDoc {
		if credentialKeys[k] {
			continue
		}
		if k == "auth" {
			continue
		}
		freshDoc[k] = v
	}
	// Preserve the current auth block's non-token metadata (product, domain,
	// realm, expiresAt for host display) while keeping fresh token fields.
	if curAuth, ok := curDoc["auth"]; ok {
		if freshAuth, ok2 := freshDoc["auth"]; ok2 {
			var ca, fa map[string]json.RawMessage
			if json.Unmarshal(curAuth, &ca) == nil && json.Unmarshal(freshAuth, &fa) == nil {
				for k, v := range ca {
					if credentialFieldKeys[k] || k == "access" || k == "secret" {
						continue
					}
					fa[k] = v
				}
				if b, e := json.Marshal(fa); e == nil {
					freshDoc["auth"] = b
				}
			}
		} else {
			freshDoc["auth"] = curAuth
		}
	}
	out, err := json.Marshal(freshDoc)
	if err != nil {
		return fresh
	}
	return out
}

func ResolveAuthIndex(ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return ""
	}
	files, err := hostauth.ListAuthFiles()
	if err != nil {
		return ref // last resort: assume it already is an auth_index
	}
	for _, f := range files {
		if f.AuthIndex == ref {
			return ref
		}
	}
	for _, f := range files {
		if f.ID == ref {
			return f.AuthIndex
		}
	}
	return ref
}

// maxRefreshLocks bounds the refresh-locks map. Each entry is a *sync.Mutex for
// an auth id. Idle (unheld) locks beyond the cap are evicted with TryLock — a
// held lock is never deleted (V3 #23). Recreating an evicted lock is harmless
// (it just re-locks).
const maxRefreshLocks = 256

func AuthRefreshLock(authID string) *sync.Mutex {
	refreshLocksMu.Lock()
	defer refreshLocksMu.Unlock()
	// Evict idle locks beyond the cap. TryLock succeeds only on an unheld lock,
	// so deleting it is safe; a held lock is kept.
	if len(refreshLocks) >= maxRefreshLocks {
		for k, m := range refreshLocks {
			if m.TryLock() {
				m.Unlock()
				delete(refreshLocks, k)
				break
			}
		}
	}
	m := refreshLocks[authID]
	if m == nil {
		m = &sync.Mutex{}
		refreshLocks[authID] = m
	}
	return m
}

// FirstNonEmptyLocal returns the first non-empty trimmed string.
func FirstNonEmptyLocal(vs ...string) string { return shared.FirstNonEmpty(vs...) }
