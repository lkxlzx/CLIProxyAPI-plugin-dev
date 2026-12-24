package activity

import (
	"encoding/json"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
)

func TestGrowthBatchJobSnapshotStates(t *testing.T) {
	job := &growthBatchJob{batchID: "b1", kind: "travel", running: true, results: []map[string]any{}, logs: []string{}}
	job.addResult(map[string]any{"auth_index": "a1", "nickname": "A", "ok": true, "msg": "已出发"}, true)
	job.addResult(map[string]any{"auth_index": "a2", "nickname": "B", "ok": false, "error": "boom"}, false)
	snap := job.snapshot()
	if snap["ok_count"] != 1 || snap["failed"] != 1 || snap["partial"] != true {
		t.Fatalf("snapshot = %+v", snap)
	}
	if len(snap["logs"].([]string)) != 2 {
		t.Fatalf("logs = %v", snap["logs"])
	}
	job.finish("")
	snap = job.snapshot()
	if snap["running"] != false || snap["finished_at"] == "" {
		t.Fatalf("finished snapshot = %+v", snap)
	}
}

func TestGrowthBatchStatusUnknownAndFound(t *testing.T) {
	resp := HandleGrowthBatchStatus("no-such-batch")
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	var out map[string]any
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out["found"] != false || out["run_state"] != "unknown" {
		t.Fatalf("unknown batch response = %+v", out)
	}
	job := &growthBatchJob{batchID: "b-found", kind: "tasks", running: false, results: []map[string]any{}, logs: []string{}}
	job.addResult(map[string]any{"auth_index": "a1", "ok": true}, true)
	growthBatchJobs.Store("b-found", job)
	defer growthBatchJobs.Delete("b-found")
	resp = HandleGrowthBatchStatus("b-found")
	out = map[string]any{}
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		t.Fatalf("decode found: %v", err)
	}
	if out["found"] != true || out["run_state"] != "succeeded" || out["ok_count"] != float64(1) {
		t.Fatalf("found batch response = %+v", out)
	}
}

func TestGrowthBatchStatusEmptyID(t *testing.T) {
	resp := HandleGrowthBatchStatus("  ")
	if resp.StatusCode != 400 {
		t.Fatalf("empty batch id status = %d", resp.StatusCode)
	}
	_ = internal.JSONResp
}
