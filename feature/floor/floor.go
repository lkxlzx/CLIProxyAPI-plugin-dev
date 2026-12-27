package floor

// floor.go: per-account "credits floor" guard. When an account's remaining
// credits fall to or below its configured floor, the executor's admission gate
// rejects the request with 429 so CPA fails over to another account instead of
// draining this one to zero.
//
// Stored as a bare number in the auth doc (like priority/weight), not a nested
// object: absent or <= 0 means "no protection".
//
// Checked via the NON-BLOCKING infoengine cache. The executor marks the account
// active before this runs, so an account with traffic is inside the fast (2s)
// credits TTL — the balance is near-real-time and no extra upstream call is
// needed. A cold cache / failed fetch yields nil and is deliberately PASSED
// (an upstream hiccup must not park every account at once).

import (
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// creditsFloorKey is the auth-doc field holding the per-account floor.
const creditsFloorKey = "credits_floor"

// FloorRetryAfter is the cooldown hinted when a request is rejected for being
// at/below the floor. Long enough that CPA stops hammering a parked account,
// short enough that a top-up becomes usable within a few minutes.
const FloorRetryAfter = 300

// LoadFloor reads the configured floor from an auth document. Absent / malformed
// / negative -> 0 (no protection). Exported for the account list projection.
func LoadFloor(doc map[string]json.RawMessage) float64 {
	if doc == nil {
		return 0
	}
	raw, ok := doc[creditsFloorKey]
	if !ok || len(raw) == 0 {
		return 0
	}
	var f float64
	if json.Unmarshal(raw, &f) != nil {
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return 0
		}
		parsed, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
		if err != nil {
			return 0
		}
		f = parsed
	}
	if math.IsNaN(f) || math.IsInf(f, 0) || f <= 0 {
		return 0
	}
	return f
}

// floorForAuth loads the floor for one auth_index from its credential document.
func floorForAuth(authIndex string) float64 {
	authIndex = strings.TrimSpace(authIndex)
	if authIndex == "" {
		return 0
	}
	raw, _, err := hostauth.GetAuth(authIndex)
	if err != nil || len(raw) == 0 {
		return 0
	}
	var doc map[string]json.RawMessage
	if json.Unmarshal(raw, &doc) != nil {
		return 0
	}
	return LoadFloor(doc)
}

// PrecheckCreditsFloor is the executor admission gate: returns exceeded=true
// (with a cooldown hint) when the account's remaining credits are at or below
// its configured floor. A zero floor passes immediately; an unknown balance is
// passed with a warning rather than parked.
func PrecheckCreditsFloor(authIndex string, acc *core.Account) (bool, int, string) {
	if acc == nil {
		return false, 0, ""
	}
	floor := floorForAuth(authIndex)
	if floor <= 0 {
		return false, 0, "" // not configured: zero cost, zero effect
	}
	snap, err := internal.Info.GetCachedCredits(acc)
	if snap == nil || err != nil {
		// Cold cache or transient upstream failure: pass through and record it.
		// Parking on unknown would let one upstream hiccup 429 every account.
		shared.Log("warn", "credits floor: balance unknown, passing through", map[string]any{
			"auth":  string(acc.Provider) + "|" + acc.UID,
			"floor": floor,
			"err":   errStr(err),
		})
		return false, 0, ""
	}
	// Unlimited plans (sentinel remain/size < 0) have no numeric balance to
	// compare against the floor; never park them.
	if snap.Remain < 0 || snap.Size < 0 {
		return false, 0, ""
	}
	if snap.Remain > floor {
		return false, 0, ""
	}
	msg := "account credits at or below floor (remain=" + fmtFloat(snap.Remain) +
		" floor=" + fmtFloat(floor) + ") — failing over to another account"
	return true, FloorRetryAfter, msg
}

func errStr(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func fmtFloat(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

// ---- management surface ----

// HandleCreditsFloorGet implements GET /plugins/credits-floor: one row per
// enabled account with its configured floor, current remaining and whether the
// floor is currently tripped (so the panel can show a "已触底" badge).
func HandleCreditsFloorGet() internal.ManagementResponse {
	files, err := hostauth.ListAuthFiles()
	if err != nil {
		return internal.JSONResp(http.StatusInternalServerError, map[string]any{"error": err.Error(), "items": []any{}})
	}
	items := make([]map[string]any, 0, len(files))
	for _, e := range files {
		if e.Disabled {
			continue
		}
		acc, aerr := internal.AccountFromEntry(e)
		if aerr != nil || acc == nil {
			continue
		}
		floor := floorForAuth(e.AuthIndex)
		row := map[string]any{
			"auth_index":    e.AuthIndex,
			"auth_id":       e.ID,
			"name":          e.Name,
			"provider":      string(acc.Provider),
			"nickname":      shared.FirstNonEmpty(acc.Nickname, acc.UID),
			"credits_floor": floor,
			"trigger":       false,
		}
		if snap, cerr := internal.Info.GetCachedCredits(acc); cerr == nil && snap != nil {
			row["remain"] = snap.Remain
			// Match PrecheckCreditsFloor: unlimited plans (sentinel remain/size < 0)
			// have no numeric balance and never trip the floor.
			unlimited := snap.Remain < 0 || snap.Size < 0
			row["unlimited"] = unlimited
			row["trigger"] = floor > 0 && !unlimited && snap.Remain <= floor
		}
		items = append(items, row)
	}
	return internal.JSONResp(http.StatusOK, map[string]any{"items": items})
}

// HandleCreditsFloorSet implements POST /plugins/credits-floor:
// {auth_index, floor}. Only an explicit zero clears the guard.
func HandleCreditsFloorSet(body []byte) internal.ManagementResponse {
	var req struct {
		IdentityVersion string   `json:"identity_version"`
		AuthIndex       string   `json:"auth_index"`
		Floor           *float64 `json:"floor"`
	}
	if err := json.Unmarshal(body, &req); err != nil || req.Floor == nil {
		return internal.JSONResp(http.StatusBadRequest, map[string]any{"ok": false, "error": "floor is required and must be a number"})
	}
	authIndex := strings.TrimSpace(req.AuthIndex)
	if authIndex == "" {
		return internal.JSONResp(http.StatusBadRequest, map[string]any{"ok": false, "error": "auth_index is required"})
	}
	floor := *req.Floor
	if math.IsNaN(floor) || math.IsInf(floor, 0) || floor < 0 {
		return internal.JSONResp(http.StatusBadRequest, map[string]any{"ok": false, "error": "floor must be a finite number >= 0"})
	}
	err := internal.UpdatePanelAuth(authIndex, req.IdentityVersion, func(doc map[string]json.RawMessage) (bool, error) {
		if floor <= 0 {
			if _, ok := doc[creditsFloorKey]; !ok {
				return false, nil // already unprotected
			}
			delete(doc, creditsFloorKey)
			return true, nil
		}
		raw, _ := json.Marshal(floor)
		doc[creditsFloorKey] = raw
		return true, nil
	})
	if err != nil {
		return internal.PanelUpdateFailure(err)
	}
	// Drop cached credits/info so the panel's 已触底 badge reflects the new floor
	// on the next poll instead of after the TTL.
	if e, acc, ferr := internal.FindAccountEntry(authIndex); ferr == nil && acc != nil {
		_ = e
		internal.Info.Invalidate(acc)
	}
	resp := map[string]any{"ok": true, "auth_index": authIndex, "credits_floor": floor}
	// Include current balance/trigger when available so the panel badge matches
	// the executor immediately after saving, not only after the next poll.
	if e, acc, ferr := internal.FindAccountEntry(authIndex); ferr == nil && acc != nil {
		_ = e
		if snap, cerr := internal.Info.GetCachedCredits(acc); cerr == nil && snap != nil {
			unlimited := snap.Remain < 0 || snap.Size < 0
			resp["remain"] = snap.Remain
			resp["unlimited"] = unlimited
			resp["trigger"] = floor > 0 && !unlimited && snap.Remain <= floor
		}
	}
	return internal.JSONResp(http.StatusOK, resp)
}
