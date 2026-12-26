package account

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
)

func TestUsageExportCoverage(t *testing.T) {
	win := internal.UsageRange{Key: "today"}
	meta := map[string]any{"snapshot_id": "reviewed", "usage": internal.UsageFetchMeta{Supported: true, OK: true, Complete: true, TotalKnown: true}, "grants": internal.UsageFetchMeta{Supported: true, OK: true, Error: "unknown historical coverage"}}
	query := map[string]string{"snapshot_id": "reviewed", "format": "csv"}
	read := func(source string) internal.ManagementResponse {
		return usageResponse("name", "nick", "idx", win, []internal.UsageRow{}, source, meta, func(k string) string { return query[k] })
	}
	if r := read("official"); r.StatusCode != 409 || !strings.Contains(string(r.Body), "unknown historical coverage") {
		t.Fatalf("partial not blocked: %s", r.Body)
	}
	query["allow_partial"] = "1"
	if r := read("official"); r.StatusCode != 200 || r.Headers.Get("X-Usage-Complete") != "false" || r.Headers.Get("X-Usage-Snapshot") != "reviewed" {
		t.Fatalf("partial export: %+v", r)
	}
	query["snapshot_id"] = "old"
	if r := read("official"); r.StatusCode != 409 {
		t.Fatal("partial opt-in bypassed snapshot mismatch")
	}
	query["snapshot_id"] = "reviewed"
	delete(query, "allow_partial")
	meta["grants"] = internal.UsageFetchMeta{Supported: true, OK: true, Complete: true}
	if r := read("official"); r.StatusCode != 200 || r.Headers.Get("X-Usage-Complete") != "true" {
		t.Fatalf("complete zero rows: %+v", r)
	}
	meta["usage"] = internal.UsageFetchMeta{Supported: true}
	meta["grants"] = internal.UsageFetchMeta{Supported: true}
	meta["local"] = internal.UsageFetchMeta{OK: true, Complete: true}
	if r := read("local"); r.StatusCode != 409 {
		t.Fatal("local fallback masked WB failure")
	}
	query["format"] = "json"
	var body map[string]any
	if err := json.Unmarshal(read("local").Body, &body); err != nil || body["usage_total"] != nil || body["complete"] != false {
		t.Fatalf("unknown total: %+v err=%v", body, err)
	}
	meta["usage"] = internal.UsageFetchMeta{}
	meta["grants"] = internal.UsageFetchMeta{}
	query["format"] = "csv"
	if r := read("local"); r.StatusCode != 200 {
		t.Fatalf("CodeArts local: %+v", r)
	}
}
