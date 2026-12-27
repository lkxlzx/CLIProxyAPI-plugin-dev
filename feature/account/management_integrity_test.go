package account

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/feature/floor"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/feature/schedule"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

func TestPanelEditsCheckCurrentDocumentUnderLock(t *testing.T) {
	previous := shared.StoreDirOverride()
	shared.SetStoreDirOverride(t.TempDir())
	hostauth.ResetAuthDir()
	defer func() {
		internal.StopAccountSync()
		shared.InjectHost(nil)
		hostauth.ResetAuthDir()
		shared.SetStoreDirOverride(previous)
	}()
	entry := hostauth.HostAuthEntry{AuthIndex: "proxy-mock", Name: "workbuddy-cn-proxy.json", Provider: "workbuddy-cn"}
	entry.ID = t.TempDir() + "/" + entry.Name
	credential := func(uid string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"provider":"workbuddy-cn","auth":{"accessToken":"fixture","product":"ide"},"account":{"uid":%q}}`, uid))
	}
	raw := credential("a")
	saves := 0
	allowSave, blockReadAfterSave := false, false
	shared.InjectHost(func(method string, body []byte) ([]byte, error) {
		switch method {
		case "host.auth.list":
			return shared.OK(map[string]any{"files": []hostauth.HostAuthEntry{entry}})
		case "host.auth.get":
			if blockReadAfterSave {
				return nil, fmt.Errorf("no post-save enrichment in fixture")
			}
			return shared.OK(hostauth.HostAuthGetResp{Name: entry.Name, AuthIndex: entry.AuthIndex, JSON: raw})
		case "host.auth.save":
			if lock := hostauth.AuthDocLock(entry.AuthIndex); lock.TryLock() {
				lock.Unlock()
				t.Error("save without document lock")
			}
			saves++
			if !allowSave {
				return nil, fmt.Errorf("unexpected save")
			}
			var saved struct{ JSON json.RawMessage }
			if err := json.Unmarshal(body, &saved); err != nil {
				return nil, err
			}
			raw = saved.JSON
			// The floor handler optionally reads a fresh balance after writing.
			// Keep this test entirely offline by making that read unavailable.
			var doc map[string]json.RawMessage
			_ = json.Unmarshal(raw, &doc)
			blockReadAfterSave = doc["credits_floor"] != nil
			return shared.OK(true)
		}
		return nil, fmt.Errorf("unexpected %s", method)
	})
	snapshot, err := internal.PanelAccountsFresh()
	if err != nil || len(snapshot.Rows) != 1 {
		t.Fatalf("panel: %+v %v", snapshot, err)
	}
	version := snapshot.Rows[0].Base.IdentityVersion
	var quotas struct{ Items []map[string]any }
	quotaResponse := schedule.HandleTokenQuotaGet()
	if err := json.Unmarshal(quotaResponse.Body, &quotas); err != nil || len(quotas.Items) != 1 || quotas.Items[0]["identity_version"] != version || quotas.Items[0]["auth_id"] != entry.Name {
		t.Fatalf("quota identity does not match the panel: %s (%v)", quotaResponse.Body, err)
	}
	if version == "" || snapshot.Rows[0].Base.Product != "ide" {
		t.Fatalf("initial panel metadata: %+v", snapshot.Rows[0].Base)
	}
	for _, tc := range []struct {
		name   string
		save   func([]byte) internal.ManagementResponse
		fields map[string]any
	}{
		{"product", HandleAccountProduct, map[string]any{"product": "workbuddy"}},
		{"proxy", HandleAccountProxy, map[string]any{"proxy_url": "http://example.invalid"}},
		{"quota", schedule.HandleTokenQuotaSet, map[string]any{"enabled": true, "limit_tokens": 100}},
		{"reset", schedule.HandleTokenQuotaReset, map[string]any{}},
		{"floor", floor.HandleCreditsFloorSet, map[string]any{"floor": 5}},
	} {
		tc.fields["auth_index"] = entry.AuthIndex
		save := func(v string, want int) {
			t.Helper()
			tc.fields["identity_version"] = v
			before := saves
			r := tc.save(shared.MustJSON(tc.fields))
			blockReadAfterSave = false
			if r.StatusCode != want || (want == 409 && saves != before) || (want == 200 && saves != before+1) {
				t.Fatalf("%s: status=%d want=%d saves=%d response=%s", tc.name, r.StatusCode, want, saves-before, r.Body)
			}
		}
		allowSave = false
		save("wrong", 409)
		prev := raw
		raw = credential("b") // The panel has not received a replacement event yet.
		save(version, 409)
		raw = prev
		allowSave = true
		save(version, 200)
		if tc.name == "proxy" {
			save("", 200)
		} // Legacy API clients omit the version.
		snapshot, err = internal.PanelAccounts(true)
		if err != nil || len(snapshot.Rows) != 1 || snapshot.Rows[0].Base.Product != "workbuddy" || snapshot.Rows[0].Base.IdentityVersion != version {
			t.Fatalf("%s changed generation or reverted product: %+v %v", tc.name, snapshot, err)
		}
	}
}

func TestLocalUsageTruncationAndDailyTotal(t *testing.T) {
	old := shared.StoreDirOverride()
	shared.SetStoreDirOverride(t.TempDir())
	defer shared.SetStoreDirOverride(old)
	acc := &core.Account{Provider: core.ProviderCodeArts, UID: "synthetic"}
	for n := 0; n <= 101; n++ {
		if !internal.RecordCreditSnapshot(acc, "idx", "fixture", float64(300-n), float64(n), 300, nil) {
			t.Fatalf("snapshot %d", n)
		}
	}
	view := map[string]any{}
	internal.ApplyTodayConsumedCached(view, acc)
	if view["today_consumed"] != float64(101) || view["today_consumed_status"] != "local" {
		t.Fatalf("consumption: %v", view)
	}
	win := internal.UsageRange{Key: "today", Start: shared.TodayCST() + " 00:00:00", End: shared.TodayCST() + " 23:59:59"}
	rows, source, meta := internal.MergedCreditHistoryDetailed(acc, win.Start, win.End)
	if len(rows) != 100 || source != "local" {
		t.Fatalf("rows=%d source=%s", len(rows), source)
	}
	query := map[string]string{}
	read := func() internal.ManagementResponse {
		return usageResponse("fixture", "test", "idx", win, rows, source, meta, func(k string) string { return query[k] })
	}
	var body map[string]any
	if r := read(); json.Unmarshal(r.Body, &body) != nil || body["truncated"] != true || body["complete"] != false || body["usage_fetched"] != float64(100) {
		t.Fatalf("coverage: %v", body["sources"])
	}
	query["format"] = "csv"
	if r := read(); r.StatusCode != 409 {
		t.Fatalf("unconfirmed partial export: %d", r.StatusCode)
	}
	query["allow_partial"] = "1"
	if r := read(); r.StatusCode != 200 || r.Headers.Get("X-Usage-Complete") != "false" {
		t.Fatalf("confirmed export: %d %v", r.StatusCode, r.Headers)
	}
}
