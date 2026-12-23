package internal

import (
	"net/http"
	"testing"
)

// Management responses carry no-store headers so a browser / host cache can
// never keep serving an old panel or stale usage data after an upgrade.
func TestManagementResponsesNoStore(t *testing.T) {
	for name, resp := range map[string]ManagementResponse{
		"json": JSONResp(http.StatusOK, map[string]any{"ok": true}),
		"html": HTMLResp([]byte("<html></html>")),
	} {
		if got := resp.Headers.Get("Cache-Control"); got == "" || got[:8] != "no-store" {
			t.Errorf("%s Cache-Control = %q, want no-store...", name, got)
		}
	}
}
