package internal

import (
	"errors"
	"net/http"
	"time"
)

// PanelRefreshFailure deliberately omits items/accounts: a failed read is not
// an authoritative empty snapshot. Clients retain their last committed rows.
func PanelRefreshFailure(snapshot PanelSnapshot) ManagementResponse {
	body := map[string]any{"ok": false, "stale": true, "error": "account refresh failed", "instance_id": snapshot.InstanceID, "revision": snapshot.Revision}
	if !snapshot.LastSuccess.IsZero() {
		body["last_success_at"] = snapshot.LastSuccess.Format(time.RFC3339Nano)
	}
	return JSONResp(http.StatusBadGateway, body)
}

// PanelUpdateFailure distinguishes a stale edit from a host write failure.
func PanelUpdateFailure(err error) ManagementResponse {
	if errors.Is(err, errPanelIdentity) {
		return JSONResp(http.StatusConflict, map[string]any{"ok": false, "error": "账号已变化，请刷新后重试"})
	}
	return JSONResp(http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
}
