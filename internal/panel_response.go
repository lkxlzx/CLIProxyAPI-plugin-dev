package internal

import (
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
