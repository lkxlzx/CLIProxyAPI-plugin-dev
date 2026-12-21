package internal

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"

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

// RefreshCredentialLocked refreshes acc under the shared per-auth lock. The
// lock name is the resolved auth_index so every entry point (executor, ticker,
// manual renew, auth.refresh) serializes on the SAME key — the CA refresh_token
// is single-use, so two concurrent refreshes would spend it twice.
//
// Returns nil when the refresh failed; callers must NOT treat nil as "already
// fresh". On success the rotated credential is persisted here, so the host's
// disk-write outcome can no longer leave a spent token on disk.
func RefreshCredentialLocked(c core.Core, authID string, acc *core.Account) *core.Account {
	if c == nil || acc == nil {
		return nil
	}
	authIndex := ResolveAuthIndex(authID)
	lockKey := authIndex
	if lockKey == "" {
		lockKey = string(acc.Provider) + "|" + acc.UID
	}
	lock := AuthRefreshLock(lockKey)
	lock.Lock()
	defer lock.Unlock()
	// Under the lock: re-read the persisted credential. A peer may have rotated
	// while we waited — reuse its result instead of spending another token.
	if authIndex != "" {
		if raw, _, gerr := hostauth.GetAuth(authIndex); gerr == nil && len(raw) > 0 {
			if a2, perr := c.ParseCredential(raw); perr == nil && a2.UID == acc.UID {
				acc = a2
			}
		}
	}
	if rc, ok := c.(core.RefreshableCredential); !ok || !rc.ExpiresSoon(acc) {
		return acc // already fresh (refreshed by a peer)
	}
	if rerr := c.RefreshToken(acc); rerr != nil {
		shared.Log("error", "refresh failed", map[string]any{"auth": lockKey, "err": rerr.Error()})
		return nil // real failure — caller must not treat this as success
	}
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

// mergePreservingManagedFields writes the freshly rotated credential (fresh)
// while carrying over the plugin-managed side fields from the current on-disk
// document (cur), so a token rotation doesn't drop a concurrently-set proxy or
// quota. Token/secret fields always come from fresh (the rotated credential).
func MergePreservingManagedFields(cur, fresh []byte) []byte {
	var curDoc, freshDoc map[string]json.RawMessage
	if json.Unmarshal(cur, &curDoc) != nil || json.Unmarshal(fresh, &freshDoc) != nil {
		return fresh // can't merge safely — prefer the rotated credential
	}
	// Side fields the plugin owns and may have edited during the refresh window.
	for _, k := range []string{"proxy_url", "product", "disabled", "checkin_history", "token_quota", "sched_auto_priority", "sched_auto_weight", "sched_prev_priority", "sched_prev_weight"} {
		if v, ok := curDoc[k]; ok {
			freshDoc[k] = v
		}
	}
	// The host-managed auth block (product mirror etc.) — keep current edits only
	// for the product sub-field; credential tokens in `auth` come from fresh.
	if curAuth, ok := curDoc["auth"]; ok {
		if freshAuth, ok2 := freshDoc["auth"]; ok2 {
			var ca, fa map[string]json.RawMessage
			if json.Unmarshal(curAuth, &ca) == nil && json.Unmarshal(freshAuth, &fa) == nil {
				if p, okp := ca["product"]; okp {
					fa["product"] = p
				}
				if b, e := json.Marshal(fa); e == nil {
					freshDoc["auth"] = b
				}
			}
		} else {
			// fresh has no auth block (unexpected after a refresh) — preserve the
			// current one rather than silently dropping product/domain side fields.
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
