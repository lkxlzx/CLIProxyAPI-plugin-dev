package health

import (
	"encoding/json"
	"errors"
	"testing"

	_ "github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_cn"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

func TestStatusKeepsHostFieldsAndReportsRefreshFailure(t *testing.T) {
	entry := hostauth.HostAuthEntry{AuthIndex: "health-test", Name: "workbuddy-cn-health.json", Provider: "workbuddy-cn", Unavailable: true, StatusMessage: "host paused", Note: "test", Success: 7, Failed: 2}
	offline := false
	shared.InjectHost(func(method string, request []byte) ([]byte, error) {
		switch method {
		case "host.auth.list":
			if offline {
				return nil, errors.New("offline")
			}
			return shared.OK(map[string]any{"files": []hostauth.HostAuthEntry{entry}})
		case "host.auth.get":
			return shared.OK(hostauth.HostAuthGetResp{Name: entry.Name, AuthIndex: entry.AuthIndex, JSON: json.RawMessage(`{"provider":"workbuddy-cn","auth":{"accessToken":"fixture"},"account":{"uid":"test"}}`)})
		}
		return nil, errors.New(method)
	})
	t.Cleanup(func() { shared.InjectHost(nil); internal.StopAccountSync() })
	internal.RecordRequestStatus(entry.AuthIndex, "", "error", 503, "service busy")
	r := HandleAccountsStatus()
	var data struct {
		Items []map[string]any `json:"items"`
	}
	if r.StatusCode != 200 || json.Unmarshal(r.Body, &data) != nil || len(data.Items) != 1 {
		t.Fatalf("status=%d body=%s", r.StatusCode, r.Body)
	}
	item := data.Items[0]
	if item["unavailable"] != true || item["status_message"] != "host paused" || item["last_message"] != "service busy" || item["success"] != float64(7) || item["failed"] != float64(2) || item["note"] != "test" {
		t.Errorf("status fields: %v", item)
	}
	offline = true
	r = HandleAccountsStatus()
	var failure map[string]any
	if r.StatusCode != 502 || json.Unmarshal(r.Body, &failure) != nil || failure["stale"] != true || shared.Str(failure["last_success_at"]) == "" {
		t.Fatalf("offline=%d %s", r.StatusCode, r.Body)
	}
}
