package internal

// activity_aware.go: per-account "recently active" tracking that drives the
// idle back-off for credit/activity polling. An account with no model request
// in the last ActiveWindow doesn't consume credits, so there's no point polling
// upstream every 2.5s — we drop it to one fetch per ~10min.

import (
	"strings"
	"sync"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/infoengine"
)

const activeWindow = 1 * time.Minute

var (
	lastActivityMu sync.Mutex
	lastActivity   = map[string]time.Time{} // key = uid
)

func activityKey(provider, uid string) string { return string(provider) + "|uid:" + uid }

// MarkAccountActive records that just now this account issued a model request.
// Namespaced by provider so a user's intl+cn (same uid) don't cross-mark.
// Lazily sweeps entries older than activeWindow so the map stays bounded even
// after accounts are deleted (V3 #23).
func MarkAccountActive(provider core.Provider, uid string) {
	if uid == "" {
		return
	}
	lastActivityMu.Lock()
	now := time.Now()
	for k, t := range lastActivity {
		if now.Sub(t) > activeWindow {
			delete(lastActivity, k)
		}
	}
	lastActivity[activityKey(string(provider), uid)] = now
	lastActivityMu.Unlock()
}

// AccountIsActive reports whether the account has issued a request within the
// active window (default: false when never seen).
func AccountIsActive(provider core.Provider, uid string) bool {
	if uid == "" {
		return false
	}
	lastActivityMu.Lock()
	t, ok := lastActivity[activityKey(string(provider), uid)]
	lastActivityMu.Unlock()
	if !ok {
		return false
	}
	return time.Since(t) < activeWindow
}

// init wires the infoengine idle back-off to our activity tracker (done here to
// avoid an import cycle: internal imports infoengine, so infoengine takes a hook).
func init() {
	infoengine.ActiveFunc = AccountIsActive
}

// RunGlobalCreditTick is the backend's own refresh cadence (independent of any
// UI): it touches every enabled account's credits once. For ACTIVE accounts this
// keeps them real-time; for IDLE accounts the infoengine idle logic only lets a
// real upstream fetch happen at the next global tick after a package expiry, so
// this tick is what makes an idle account update right after something expires —
// even with no browser open.
func RunGlobalCreditTick() {
	files, err := hostauth.ListAuthFiles()
	if err != nil {
		return
	}
	for _, e := range files {
		if e.Disabled {
			continue
		}
		acc, aerr := AccountFromEntry(e)
		if aerr != nil || acc == nil {
			continue
		}
		// Non-blocking read: serves the cached snapshot and refreshes stale/cold
		// entries in the background. A blocking GetCredits here (30s timeout per
		// account) stalled the 2.5s global tick behind one slow upstream and held
		// engine slots needed by foreground management reads.
		cr, cerr := Info.GetCachedCredits(acc)
		// Piggyback smart-scheduling on the same pass (we just pulled credits for
		// this account) — a no-op when the toggle is off, and writes only when the
		// value changes. Avoids a second full-account traversal on a separate ticker.
		if cerr == nil && cr != nil {
			ApplySmartSchedulingFor(acc, e.AuthIndex, cr)
		}
	}
}

// ---- UI focus account (front-end hand-off for auto-travel) ----
// The front end reports what the operator is viewing on the growth panel each
// poll. Rules for the background 15s travel ticker:
//   - specific account X  → skip ONLY X (front end drives it); others polled
//   - "__all__"           → the operator is doing manual batch work on "all";
//     pause the WHOLE background ticker
//   - "" (no report)      → normal: poll every account
//
// The focus auto-expires (no report for focusTTL) so a closed browser never
// permanently suppresses background polling.
var (
	uiFocusMu      sync.Mutex
	uiFocusAccount string
	uiFocusUpdated time.Time
)

const focusTTL = 5 * time.Second

// UIFocusAll is the sentinel reporting "operator is on the All view (manual
// batch); pause the whole background ticker".
const UIFocusAll = "__all__"

// SetUIFocusAccount records the auth_index the front end is actively viewing.
// Pass UIFocusAll ("__all__") for the manual "all" view; "" clears the focus.
func SetUIFocusAccount(authIndex string) {
	uiFocusMu.Lock()
	uiFocusAccount = strings.TrimSpace(authIndex)
	uiFocusUpdated = time.Now()
	uiFocusMu.Unlock()
}

// UIFocusAccount returns the current, still-fresh focus value ("" if none/expired).
func UIFocusAccount() string {
	uiFocusMu.Lock()
	defer uiFocusMu.Unlock()
	if uiFocusAccount == "" || time.Since(uiFocusUpdated) > focusTTL {
		return ""
	}
	return uiFocusAccount
}
