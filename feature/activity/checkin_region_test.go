package activity

import (
	"encoding/json"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
)

// Batch check-in must accept an optional region filter so the UI can expose one
// button per platform (intl / cn / codearts). With no matching accounts the
// batch returns empty results rather than touching other platforms.
func TestHandleCheckinRegionFilter(t *testing.T) {
	for _, region := range []string{"intl", "cn", "codearts", "unknown"} {
		body, _ := json.Marshal(map[string]any{"auth_index": "all", "region": region})
		resp := HandleCheckin(body)
		if resp.StatusCode != 200 {
			t.Fatalf("region %q status = %d", region, resp.StatusCode)
		}
		var out struct {
			OK      bool             `json:"ok"`
			Checked int              `json:"checked"`
			Already int              `json:"already"`
			Failed  int              `json:"failed"`
			Results []map[string]any `json:"results"`
		}
		if err := json.Unmarshal(resp.Body, &out); err != nil {
			t.Fatalf("region %q decode: %v", region, err)
		}
		// A region filter with no real auth files must not sign unrelated accounts.
		if region == "unknown" && (out.Checked != 0 || out.Already != 0 || out.Failed != 0) {
			t.Fatalf("unknown region ran accounts: %+v", out)
		}
	}
}

var _ = internal.JSONResp
