package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/feature/health"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

func TestAccountChangeRoutes(t *testing.T) {
	out, err := managementRegistrationEnvelope()
	var reg managementRegistrationResponse
	if err != nil || shared.DecodeResult(out, &reg) != nil {
		t.Fatal("invalid management registration")
	}
	current := internal.PanelChanges("", 0)
	for _, prefix := range []string{"", "workbuddy/", "workbuddy-cn/", "codearts/"} {
		path := "/plugins/" + prefix + "accounts/changes"
		found := false
		for _, r := range reg.Routes {
			if r.Method == "GET" && r.Path == path {
				found = true
			}
		}
		if !found {
			t.Fatal("unregistered", path)
		}
		for _, tc := range []struct {
			since  string
			status int
			reset  bool
		}{
			{"", 400, false}, {"invalid", 400, false}, {"-1", 400, false}, {strconv.FormatUint(current.Revision, 10), 200, false}, {strconv.FormatUint(current.Revision+1, 10), 200, true},
		} {
			q := map[string][]string{"instance_id": {current.InstanceID}, "since": {tc.since}}
			raw, err := handleManagement(shared.MustJSON(internal.ManagementRequest{Method: "GET", Path: "/v0/management" + path, Query: q}))
			var resp internal.ManagementResponse
			if err != nil || shared.DecodeResult(raw, &resp) != nil || resp.StatusCode != tc.status {
				t.Fatalf("%s since=%q: %d %v", path, tc.since, resp.StatusCode, err)
			}
			if tc.status == 200 {
				var delta internal.AccountDelta
				if json.Unmarshal(resp.Body, &delta) != nil || delta.Reset != tc.reset || delta.Changed || delta.InstanceID != current.InstanceID || delta.Changes == nil {
					t.Fatalf("unexpected delta %s", resp.Body)
				}
			}
		}
	}
}

func TestPanelImportPendingMembership(t *testing.T) {
	dir := t.TempDir()
	hostauth.ResetAuthDir()
	shared.InjectHost(func(method string, req []byte) ([]byte, error) {
		switch method {
		case "host.auth.list":
			return shared.OK(map[string]any{"files": []any{}})
		case "host.auth.save":
			var doc hostauth.HostAuthGetResp
			if err := json.Unmarshal(req, &doc); err != nil {
				return nil, err
			}
			path := filepath.Join(dir, doc.Name)
			if err := os.WriteFile(path, doc.JSON, 0600); err != nil {
				return nil, err
			}
			return shared.OK(hostauth.SaveReceipt{Name: doc.Name, Path: path})
		default:
			t.Errorf("unexpected call for pending rows: %s", method)
			return nil, fmt.Errorf("unexpected %s", method)
		}
	})
	internal.StartAccountSync()
	t.Cleanup(func() { internal.StopAccountSync(); shared.InjectHost(nil) })
	resp := handleImport([]byte(`[{"uid":"31","realm":"cn","accessToken":"private-test-value"},{},{"uid":"32","realm":"intl","accessToken":"private-test-value"}]`))
	var result struct {
		Imported int
		Receipts []struct {
			Account  internal.AccountBase
			Revision uint64
			Instance string `json:"instance_id"`
		}
	}
	if resp.StatusCode != 200 || json.Unmarshal(resp.Body, &result) != nil || result.Imported != 2 || len(result.Receipts) != 2 || bytes.Contains(resp.Body, []byte("private-test-value")) || bytes.Contains(resp.Body, []byte(filepath.Base(dir)+`\\`)) {
		t.Fatal("invalid batch import receipt")
	}
	last := result.Receipts[1]
	if last.Account.Index != "" || last.Account.State != "pending_index" || last.Instance == "" {
		t.Fatalf("invalid pending account: %+v", last)
	}
	for _, route := range []string{"/plugins/accounts", "/plugins/accounts/status", "/plugins/accounts/credits"} {
		r := dispatchManagement("GET", route, internal.ManagementRequest{})
		var data struct {
			Instance        string `json:"instance_id"`
			Revision        uint64
			Accounts, Items []internal.AccountBase
		}
		if r.StatusCode != 200 || json.Unmarshal(r.Body, &data) != nil || data.Instance != last.Instance || data.Revision != last.Revision {
			t.Fatalf("inconsistent %s: %s", route, r.Body)
		}
		rows := append(data.Accounts, data.Items...)
		if route == "/plugins/accounts/credits" {
			if len(rows) != 0 {
				t.Fatal("credits attempted for unconfirmed account")
			}
			continue
		}
		if len(rows) != 2 || rows[0].Key == rows[1].Key || rows[0].Region == rows[1].Region {
			t.Fatalf("%s membership: %+v", route, rows)
		}
	}
}

func TestPanelStatusCost(t *testing.T) {
	for _, n := range []int{0, 18, 30, 100, 500} {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			dir := t.TempDir()
			files := make([]hostauth.HostAuthEntry, n)
			for i := range files {
				name := fmt.Sprintf("workbuddy-cn-%d.json", i)
				path := filepath.Join(dir, name)
				raw := fmt.Sprintf(`{"provider":"workbuddy-cn","auth":{"accessToken":"fixture"},"account":{"uid":"%d"}}`, i)
				if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
					t.Fatal(err)
				}
				files[i] = hostauth.HostAuthEntry{Name: name, Path: path, ID: name, AuthIndex: strconv.Itoa(i), Provider: "workbuddy"}
			}
			hostauth.ResetAuthDir()
			var lists, gets int
			shared.InjectHost(func(method string, _ []byte) ([]byte, error) {
				if method == "host.auth.list" {
					lists++
					return shared.OK(map[string]any{"files": files})
				}
				gets++
				return nil, fmt.Errorf("unexpected %s", method)
			})
			t.Cleanup(func() { shared.InjectHost(nil); hostauth.ResetAuthDir() })
			measure := func() time.Duration {
				start := time.Now()
				resp := health.HandleAccountsStatus()
				d := time.Since(start)
				var out struct{ Items []internal.AccountBase }
				if resp.StatusCode != 200 || json.Unmarshal(resp.Body, &out) != nil || len(out.Items) != n {
					t.Fatalf("want %d, got %d", n, len(out.Items))
				}
				return d
			}
			first, warm := measure(), measure()
			cursor := internal.PanelChanges("", 0)
			start := time.Now()
			for range 1000 {
				if d := internal.PanelChanges(cursor.InstanceID, cursor.Revision); d.Changed || d.Reset {
					t.Fatal("unstable cursor")
				}
			}
			t.Logf("n=%d status first=%s warm=%s unchanged delta mean=%s lists=%d gets=%d", n, first, warm, time.Since(start)/1000, lists, gets)
			if lists != 2 || gets != 0 {
				t.Fatal("unexpected RPC budget")
			}
		})
	}
}
