package internal

import (
	"encoding/json"
	"fmt"
	"strconv"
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

	refreshWaitMu sync.Mutex
	refreshWait   = map[string]*refreshWaitCall{}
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
	// A failure (or permanent rejection) already recorded for this credential
	// makes the background rotation a no-op; skip spawning the goroutine on
	// every 2.5s poll.
	if active, _ := refreshFailureActive(key, credentialFingerprint(acc), time.Now()); active {
		return acc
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

// RefreshCredentialWithin starts (or joins) a background rotation for acc and
// waits at most budget for it to finish. It returns the rotated account when
// the rotation completed successfully within budget, otherwise nil — the
// rotation keeps running in the background, so the caller answers with the
// credential it already has and the next poll sees the rotated one.
//
// Why this exists: management handlers such as /plugins/models used to call
// the synchronous RefreshCredentialLocked once per account. A slow token
// endpoint (or a dead refresh_token that takes the full 30s timeout) held the
// handler open for seconds; the browser aborted the request and the host
// logged "management handler ... context canceled". Bounding the wait keeps
// every management handler responsive while still letting a fast rotation
// complete inline (so the warm that follows uses the fresh token).
func RefreshCredentialWithin(c core.Core, authID string, acc *core.Account, budget time.Duration) *core.Account {
	if c == nil || acc == nil {
		return nil
	}
	rc, ok := c.(core.RefreshableCredential)
	if !ok || !rc.ExpiresSoon(acc) {
		return nil
	}
	key := strings.TrimSpace(authID)
	if key == "" {
		key = string(acc.Provider) + "|" + acc.UID
	}
	// A credential already parked by a failed rotation (or permanently
	// rejected) needs no goroutine: answer immediately so the caller renders
	// the cached catalogue instead of waiting out the budget.
	if active, _ := refreshFailureActive(key, credentialFingerprint(acc), time.Now()); active {
		return nil
	}
	refreshWaitMu.Lock()
	call, inflight := refreshWait[key]
	if !inflight {
		call = &refreshWaitCall{done: make(chan struct{})}
		refreshWait[key] = call
	}
	refreshWaitMu.Unlock()
	if !inflight {
		go func() {
			defer func() {
				if r := recover(); r != nil {
					shared.Log("error", "credential refresh panic", map[string]any{"auth": key, "panic": fmt.Sprintf("%v", r)})
				}
				refreshWaitMu.Lock()
				delete(refreshWait, key)
				refreshWaitMu.Unlock()
				close(call.done)
			}()
			call.fresh = RefreshCredentialLocked(c, authID, acc)
			if call.fresh != nil {
				Info.Invalidate(call.fresh)
			}
		}()
	}
	if budget <= 0 {
		return nil
	}
	timer := time.NewTimer(budget)
	defer timer.Stop()
	select {
	case <-call.done:
		return call.fresh
	case <-timer.C:
		return nil
	}
}

// refreshWaitCall is one in-flight bounded refresh shared by all callers that
// ask for the same auth while it is running.
type refreshWaitCall struct {
	done  chan struct{}
	fresh *core.Account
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
	// its retry_in) is logged, once per backoff window. A credential whose
	// fingerprint changed (re-login / import / manual renew) drops the stale
	// failure so the new credential is refreshed normally.
	if !force && authID != "" {
		if active, _ := refreshFailureActive(authID, credentialFingerprint(acc), time.Now()); active {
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
		if active, _ := refreshFailureActive(lockKey, credentialFingerprint(acc), time.Now()); active {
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
		// Classify permanent rejections (spent/invalid refresh_token, missing
		// DPOP material, 4xx from the token endpoint) vs transient failures.
		// Permanent ones stop automatic retries entirely until the credential
		// changes; both are logged once at WARN (never ERROR), so a dead
		// account can no longer flood the host log with red lines.
		recordRefreshFailure(lockKey, acc, rerr)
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
	// refreshPermanentBackoff parks a credential the token endpoint rejected
	// for good (spent/invalid refresh_token, missing DPOP material, 4xx) until
	// the credential itself changes — re-login / import / manual renew produce
	// a new fingerprint and drop the entry. A concrete duration keeps retry_in
	// printable without pretending the retry will happen.
	refreshPermanentBackoff = 365 * 24 * time.Hour
)

type refreshFailEntry struct {
	fails       int
	until       time.Time
	fingerprint string
	permanent   bool
}

var (
	refreshFailMu sync.Mutex
	refreshFails  = map[string]refreshFailEntry{}
)

// credentialFingerprint derives a short stable id for the TOKEN MATERIAL of
// acc (UID + provider-specific opaque tokens + the token-bearing fields of the
// raw document). The failure backoff is keyed by auth_index; binding it to
// the fingerprint lets a re-login, import or manual renew invalidate the
// stale backoff automatically (the token material changed), while unrelated
// edits to the same document (check-in history, quota, note) keep the
// backoff in force — otherwise every check-in write would re-arm the retry
// loop this backoff exists to stop.
func credentialFingerprint(acc *core.Account) string {
	if acc == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString(strconv.Quote(acc.UID))
	if len(acc.Opaque) > 0 {
		if raw, err := json.Marshal(acc.Opaque); err == nil {
			b.WriteByte('|')
			b.Write(raw)
		}
	}
	if len(acc.Raw) > 0 {
		var doc map[string]json.RawMessage
		if json.Unmarshal(acc.Raw, &doc) == nil {
			tokens := map[string]json.RawMessage{}
			for k := range credentialFieldKeys {
				if v, ok := doc[k]; ok {
					tokens[k] = v
				}
			}
			if auth, ok := doc["auth"]; ok {
				var am map[string]json.RawMessage
				if json.Unmarshal(auth, &am) == nil {
					for k := range credentialFieldKeys {
						if v, ok := am[k]; ok {
							tokens["auth."+k] = v
						}
					}
				}
			}
			if len(tokens) > 0 {
				// json.Marshal sorts map keys, so the encoding is deterministic.
				if raw, err := json.Marshal(tokens); err == nil {
					b.WriteByte('|')
					b.Write(raw)
				}
			}
		}
	}
	sum := shared.Sha256Hex([]byte(b.String()))
	if len(sum) > 16 {
		sum = sum[:16]
	}
	return sum
}

// refreshFailureActive reports whether lockKey is still inside its failure
// backoff window and how long remains. An entry recorded for a DIFFERENT
// credential fingerprint is dropped: the account was re-logged-in / renewed
// since the failure, so the new credential must be refreshed immediately.
func refreshFailureActive(lockKey, fingerprint string, now time.Time) (bool, time.Duration) {
	refreshFailMu.Lock()
	e, ok := refreshFails[lockKey]
	if ok && fingerprint != "" && e.fingerprint != "" && e.fingerprint != fingerprint {
		delete(refreshFails, lockKey)
		refreshFailMu.Unlock()
		return false, 0
	}
	refreshFailMu.Unlock()
	if !ok || !now.Before(e.until) {
		return false, 0
	}
	return true, e.until.Sub(now)
}

// noteRefreshFailure records a transient failed rotation and returns the
// backoff applied (30s, 60s, 2m, 4m, 8m, then 10m cap) plus whether this is
// the FIRST failure of the chain (the only one that gets logged).
func noteRefreshFailure(lockKey, fingerprint string, now time.Time) (time.Duration, bool) {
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
	e.fingerprint = fingerprint
	e.permanent = false
	d := refreshFailBase << min(e.fails-1, 5)
	if d > refreshFailMax || d <= 0 {
		d = refreshFailMax
	}
	e.until = now.Add(d)
	refreshFails[lockKey] = e
	return d, e.fails == 1
}

// noteRefreshPermanentFailure parks lockKey for good. It reports whether the
// transition into the permanent state should be logged (first failure, or a
// transient chain that just turned permanent) — repeated forced attempts on
// the same dead credential stay silent.
func noteRefreshPermanentFailure(lockKey, fingerprint string, now time.Time) (time.Duration, bool) {
	refreshFailMu.Lock()
	defer refreshFailMu.Unlock()
	e := refreshFails[lockKey]
	wasPermanent := e.permanent && e.fingerprint == fingerprint
	e.fails++
	e.fingerprint = fingerprint
	e.permanent = true
	e.until = now.Add(refreshPermanentBackoff)
	refreshFails[lockKey] = e
	return refreshPermanentBackoff, !wasPermanent
}

// permanentRefreshMarkers classify a refresh error as unrecoverable without a
// new credential: the single-use refresh_token was already spent or revoked
// (invalid_grant / expiredRefreshToken / token used), the DPOP material is
// missing, or the token endpoint answered 4xx. Transport errors, timeouts,
// 429 and 5xx are NOT listed and keep the exponential retry ladder.
var permanentRefreshMarkers = []string{
	"invalid_grant",
	"expiredrefreshtoken",
	"refresh token expired",
	"refresh_token expired",
	"token used",
	"already used",
	"invaliddpopheader",
	"invalid_dpop",
	"invalid dpop",
	"no refresh_token",
	"no refresh token",
	"invalid refresh",
	"invalid_token",
	"http 400",
	"http 401",
}

func isPermanentRefreshError(msg string) bool {
	m := strings.ToLower(msg)
	for _, marker := range permanentRefreshMarkers {
		if strings.Contains(m, marker) {
			return true
		}
	}
	return false
}

// recordRefreshFailure classifies a failed rotation, updates the per-auth
// backoff and emits ONE WARN line per failure chain — never an ERROR.
//
// Why WARN and why once: every shared.Log("error", ...) becomes a red ERROR
// line in the host log (host_callbacks.go), and a dead account used to print
// "refresh failed" once per backoff window forever. The chain is logged when
// it starts (and again only if a transient chain turns permanent); later
// attempts inside the window are silent, and a permanent rejection stops
// automatic retries until the credential changes.
func recordRefreshFailure(lockKey string, acc *core.Account, err error) {
	if err == nil {
		return
	}
	fp := credentialFingerprint(acc)
	now := time.Now()
	msg := err.Error()
	permanent := isPermanentRefreshError(msg)
	var (
		backoff time.Duration
		emit    bool
	)
	if permanent {
		backoff, emit = noteRefreshPermanentFailure(lockKey, fp, now)
	} else {
		backoff, emit = noteRefreshFailure(lockKey, fp, now)
	}
	if !emit {
		return
	}
	fields := map[string]any{
		"auth": lockKey,
		"err":  shared.Truncate(shared.RedactSecrets(msg), 200),
	}
	if permanent {
		fields["permanent"] = true
		fields["retry_in"] = "never"
	} else {
		fields["retry_in"] = backoff.String()
	}
	shared.Log("warn", "refresh failed", fields)
}

// RecordRefreshFailure records a failed rotation performed outside
// refreshCredentialLocked (host-driven auth.refresh) so it shares the same
// classification, backoff and single-WARN logging instead of emitting its own
// ERROR line on every host retry.
func RecordRefreshFailure(lockKey string, acc *core.Account, err error) {
	recordRefreshFailure(lockKey, acc, err)
}

// clearRefreshFailure drops the backoff state after a successful rotation.
func clearRefreshFailure(lockKey string) {
	refreshFailMu.Lock()
	delete(refreshFails, lockKey)
	refreshFailMu.Unlock()
}

// ClearKnownRefreshFailures invalidates aliases already resolved by a save or
// an index lookup. Unlike ClearRefreshFailure it never enumerates host auths.
func ClearKnownRefreshFailures(keys ...string) {
	refreshFailMu.Lock()
	defer refreshFailMu.Unlock()
	for _, key := range keys {
		if key = strings.TrimSpace(key); key != "" {
			delete(refreshFails, key)
		}
	}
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
	"accessToken": true, "refreshToken": true, "idToken": true, "deviceToken": true,
	"access_token": true, "refresh_token": true, "id_token": true,
	"expires_at": true, "expiresAt": true, "expiry": true,
	"access_key_id": true, "secret_access_key": true, "cloud_dragon_token": true,
	"security_token": true, "securitytoken": true, "expiration": true,
	"access": true, "secret": true,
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
	if json.Unmarshal(cur, &curDoc) != nil || json.Unmarshal(fresh, &freshDoc) != nil || freshDoc == nil {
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
		if k == "account" && freshDoc[k] != nil {
			// Preserve extra account metadata without restoring stale identity
			// (nickname, enterprise or domain) over a fresh login.
			var previous, current map[string]json.RawMessage
			if json.Unmarshal(v, &previous) == nil && json.Unmarshal(freshDoc[k], &current) == nil && current != nil {
				for field, value := range previous {
					if _, supplied := current[field]; !supplied && field != "enterpriseId" && field != "domain_id" {
						current[field] = value
					}
				}
				freshDoc[k], _ = json.Marshal(current)
			}
			continue
		}
		freshDoc[k] = v
	}
	// Preserve the current auth block's non-token metadata (product, domain,
	// realm, expiresAt for host display) while keeping fresh token fields.
	if curAuth, ok := curDoc["auth"]; ok {
		if freshAuth, ok2 := freshDoc["auth"]; ok2 {
			var ca, fa map[string]json.RawMessage
			if json.Unmarshal(curAuth, &ca) == nil && json.Unmarshal(freshAuth, &fa) == nil && fa != nil {
				for k, v := range ca {
					if credentialFieldKeys[k] {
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
