package activity

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

func TestBatchTerminalOutcomes(t *testing.T) {
	for _, tc := range []struct {
		rows    []string
		want    string
		skipped int
	}{
		{nil, "failed", 0},
		{[]string{"failed", "failed"}, "failed", 0},
		{[]string{"ok", "failed"}, "partial", 0},
		{[]string{"partial"}, "partial", 0},
		{[]string{"skipped"}, "skipped", 1},
		{[]string{"skipped", "failed"}, "failed", 1},
		{[]string{"skipped", "ok"}, "succeeded", 1},
	} {
		job := &growthBatchJob{batchID: "deterministic-batch", running: true}
		growthBatchJobs.Store(job.batchID, job)
		defer growthBatchJobs.Delete(job.batchID)
		for _, r := range tc.rows {
			job.addResult(map[string]any{"status": r, "skipped": r == "skipped", "partial": r == "partial"}, r == "ok")
		}
		job.finish("")
		var out map[string]any
		if err := json.Unmarshal(HandleGrowthBatchStatus(job.batchID).Body, &out); err != nil {
			t.Fatal(err)
		}
		if out["run_state"] != tc.want || out["skipped"] != float64(tc.skipped) || out["ok_count"].(float64)+out["failed"].(float64)+float64(tc.skipped) != float64(len(tc.rows)) {
			t.Errorf("rows %v: %+v, want %s, skipped %d", tc.rows, out, tc.want, tc.skipped)
		}
	}
}

func TestTerminalJobTTLAndCapNeverDropActive(t *testing.T) {
	now := time.Unix(2000000000, 0)
	for _, batch := range []bool{false, true} {
		var jobs sync.Map
		put := func(id string, running bool, age time.Duration) {
			if batch {
				jobs.Store(id, &growthBatchJob{running: running, finishedAt: now.Add(-age)})
			} else {
				jobs.Store(id, &growthRunJob{running: running, finishedAt: now.Add(-age)})
			}
		}
		put("active", true, 48*time.Hour)
		put("expired", false, 24*time.Hour)
		put("older", false, 2*time.Minute)
		put("recent", false, time.Minute)
		pruneGrowthJobs(&jobs, now, time.Hour, 2)
		if _, ok := jobs.Load("expired"); ok {
			t.Error("expired status retained")
		}
		if _, ok := jobs.Load("older"); !ok {
			t.Error("running job consumed terminal quota")
		}
		pruneGrowthJobs(&jobs, now, time.Hour, 1)
		if _, ok := jobs.Load("older"); ok {
			t.Error("oldest terminal job retained")
		}
		for _, id := range []string{"active", "recent"} {
			if _, ok := jobs.Load(id); !ok {
				t.Errorf("lost %s", id)
			}
		}
	}
}

func TestActivityWorkersCancelJoinAndRestart(t *testing.T) {
	var w activityWorkers
	for range 2 {
		w.start(nil)
		started, exited := make(chan struct{}), make(chan struct{})
		if !w.launch(func(ctx context.Context) { close(started); waitActivity(ctx, time.Hour); close(exited) }) {
			t.Fatal("worker rejected")
		}
		<-started
		w.stop()
		select {
		case <-exited:
		default:
			t.Fatal("stop returned before worker exited")
		}
		if w.launch(func(context.Context) {}) {
			t.Fatal("worker admitted after stop")
		}
		w.stop()
	}
}

func TestAutoRunIdentityAndGuard(t *testing.T) {
	resetPluginStateForTest(t)
	now := time.Date(2026, 12, 22, 1, 0, 0, 0, time.UTC)
	pluginStateOverride.AutoClaim["idx"] = autoClaimConfig{Enabled: true, Time: "09:00", RunState: "partial", RunID: "stale", LastResult: "old"}
	a, err := beginAutoRun("idx", now, true)
	if err != nil || a.RunID == "" || a.RunID == "stale" || a.RunState != "running" || a.LastResult != "" {
		t.Fatalf("scheduled start %+v %v", a, err)
	}
	b, err := beginAutoRun("idx", now, false)
	if err != nil || b.RunID == a.RunID || b.RunState != "running" {
		t.Fatalf("manual start %+v %v", b, err)
	}
	finishAutoRun("idx", a.RunID, "stale", nil, now)
	if got := loadPluginState().AutoClaim["idx"]; got.RunID != b.RunID || got.RunState != "running" || got.LastRunDate != "" {
		t.Fatalf("stale completion overwrote current run: %+v", got)
	}
	finishAutoRun("idx", b.RunID, "ok", nil, now)
	finishAutoRun("idx", b.RunID, "", errors.New("late"), now)
	if got := loadPluginState().AutoClaim["idx"]; got.RunState != "succeeded" || got.LastResult != "ok" {
		t.Fatalf("duplicate completion: %+v", got)
	}
	if _, err := beginAutoRun("idx", now, true); err == nil {
		t.Fatal("already completed schedule restarted")
	}
}

func TestDailyStepPersistenceAndResumeBothDirections(t *testing.T) {
	for _, manualFirst := range []bool{false, true} {
		resetPluginStateForTest(t)
		day := "2026-12-26"
		chats, reports := 0, 0
		chat := func() (bool, error) { chats++; return false, nil }
		report := func() error {
			reports++
			if reports == 1 {
				return errors.New("http 400")
			}
			return nil
		}
		run := func(manual bool) (string, error) {
			cfg := loadPluginState().AutoClaim["idx"]
			if !manual {
				var err error
				cfg, err = beginAutoRun("idx", time.Date(2026, 12, 26, 9, 0, 0, 0, shared.CSTLoc), false)
				if err != nil {
					t.Fatal(err)
				}
			}
			id := cfg.RunID
			if manual {
				id = ""
			}
			p := newActionProgress("idx", id, day, cfg)
			return p.daily(context.Background(), chat, report)
		}
		if _, err := run(manualFirst); err == nil {
			t.Fatal("report failure hidden")
		}
		if got := loadPluginState().AutoClaim["idx"].ActionProgress; got["daily_bonus:chat"] != "succeeded" || got["daily_bonus:report"] != "failed" {
			t.Fatalf("progress %v", got)
		}
		if status, err := run(!manualFirst); status != "ok" || err != nil {
			t.Fatalf("resume %s %v", status, err)
		}
		if status, err := run(manualFirst); status != "already" || err != nil {
			t.Fatalf("already %s %v", status, err)
		}
		if chats != 1 || reports != 2 {
			t.Fatalf("chat/report replayed: %d/%d", chats, reports)
		}
		day = "2026-12-27"
		if _, err := run(true); err != nil || chats != 2 || reports != 3 {
			t.Fatalf("date reset %d/%d %v", chats, reports, err)
		}
	}
}

func TestDailyNeverReplaysUnknownOrUnpersisted(t *testing.T) {
	resetPluginStateForTest(t)
	const day = "2026-12-26"
	for _, key := range []string{"daily_bonus", "daily_bonus:chat", "daily_bonus:report"} {
		for _, state := range []string{"unknown", "in_progress"} {
			cfg := autoClaimConfig{ProgressDate: day, ActionProgress: map[string]string{key: state}}
			p := newActionProgress("idx", "", day, cfg)
			status, err := p.daily(context.Background(), func() (bool, error) { t.Fatal("chat replayed"); return false, nil }, func() error { t.Fatal("report replayed"); return nil })
			if status != "unknown" || err == nil {
				t.Fatalf("%s=%s: %s %v", key, state, status, err)
			}
		}
	}
	for _, step := range []string{"chat", "report"} {
		p := newActionProgress(step, "", day, autoClaimConfig{})
		status, err := p.daily(context.Background(), func() (bool, error) {
			if step == "chat" {
				return true, context.DeadlineExceeded
			}
			return false, nil
		}, func() error { return context.DeadlineExceeded })
		if err == nil || status != "unknown" || loadPluginState().AutoClaim[step].ActionProgress["daily_bonus:"+step] != "unknown" {
			t.Fatalf("%s not stored as unknown: %s %v", step, status, err)
		}
	}
	pluginStateSaveErr = errTestPersist
	p := newActionProgress("fail", "", day, autoClaimConfig{})
	if _, err := p.daily(context.Background(), func() (bool, error) { t.Fatal("chat without durable marker"); return false, nil }, func() error { t.Fatal("report without durable marker"); return nil }); err == nil {
		t.Fatal("persist error ignored")
	}
}

func TestConfirmedDailyManualAndAutoDoNotReplay(t *testing.T) {
	resetPluginStateForTest(t)
	acc := &core.Account{Provider: core.ProviderWBCN, UID: "offline"}
	day := shared.TodayCST()
	for _, state := range []string{"succeeded", "unknown", "in_progress"} {
		cfg := autoClaimConfig{Actions: []string{"daily_bonus"}, ProgressDate: day, ActionProgress: map[string]string{"daily_bonus": state}}
		pluginStateOverride.AutoClaim["shared"] = cfg
		status, err := manualDailyActivity(acc, "shared")
		_, runErr := runAutoActions(context.Background(), acc, "shared", cfg, day)
		if state == "succeeded" {
			if err != nil || runErr != nil || status != "already" {
				t.Fatalf("confirmed status=%s err=%v run=%v", status, err, runErr)
			}
		} else if err == nil || runErr == nil || status != "unknown" {
			t.Fatalf("ambiguous status=%s err=%v run=%v", status, err, runErr)
		}
	}
}

func TestDailyPostWriteFailureKeepsDurableIntent(t *testing.T) {
	resetPluginStateForTest(t)
	p := newActionProgress("paid", "", "2026-12-26", autoClaimConfig{})
	status, err := p.daily(context.Background(), func() (bool, error) { pluginStateSaveErr = errTestPersist; return false, nil }, func() error { t.Fatal("unpersisted chat advanced to report"); return nil })
	if status != "unknown" || err == nil {
		t.Fatalf("status=%s err=%v", status, err)
	}
	pluginStateSaveErr = nil
	cfg := loadPluginState().AutoClaim["paid"]
	if !cfg.ProgressOnly || cfg.Enabled || cfg.ActionProgress["daily_bonus:chat"] != "in_progress" {
		t.Fatalf("lost intent or modified schedule %+v", cfg)
	}
}

func TestDailyChatIncompleteIsUnknown(t *testing.T) {
	for _, body := range []string{"", `{}`, "data: {broken}", `data: {"choices":[{"delta":{"content":"x"}}]}`} {
		if unknown, err := dailyChatResponse([]byte(body), 200); !unknown || err == nil {
			t.Fatalf("body=%q unknown=%t err=%v", body, unknown, err)
		}
	}
	if unknown, err := dailyChatResponse(nil, 400); unknown || err == nil {
		t.Fatal("a rejected request is not unknown")
	}
}

func TestStaleProgressAndScheduleGuards(t *testing.T) {
	resetPluginStateForTest(t)
	now := time.Date(2026, 12, 25, 16, 5, 0, 0, time.UTC)
	cfg := autoClaimConfig{Time: "00:04", Enabled: true, RunID: "new", RunState: "running", RetryAfter: now.Add(time.Hour).Format(time.RFC3339), LastAttemptDate: "2026-12-26"}
	pluginStateOverride.AutoClaim["a"] = cfg
	p := newActionProgress("a", "old", "2026-12-26", cfg)
	if !errors.Is(p.save("travel", "succeeded"), errStaleRun) {
		t.Fatal("stale run allowed to write progress")
	}
	if autoDue(cfg, now) {
		t.Fatal("retry not due")
	}
	cfg.LastAttemptDate = "2026-12-25"
	if !autoDue(cfg, now) {
		t.Fatal("yesterday's retry silenced the new CST day")
	}
	cfg.Enabled = false
	if autoDue(cfg, now) {
		t.Fatal("disabled schedule admitted")
	}
}

func TestCanceledTaskDoesNotWaitOnOtherWork(t *testing.T) {
	acc := &core.Account{Provider: core.ProviderWBCN, UID: "busy"}
	release, err := lockTask(context.Background(), acc.UID)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := runGrowthTaskAutomationDetailed(ctx, acc, true); got.Failed == 0 {
		t.Fatal("cancelled task reported success")
	}
}

// Synthetic host only. A non-applicable action lets the real handlers complete
// without any upstream calls, while exercising lock and run ownership wiring.
func TestRunNowDisabledAndScheduledEligibility(t *testing.T) {
	resetPluginStateForTest(t)
	disabled := true
	shared.InjectHost(func(method string, _ []byte) ([]byte, error) {
		switch method {
		case "host.auth.list":
			return shared.MustJSON(map[string]any{"ok": true, "result": map[string]any{"files": []map[string]any{{"auth_index": "fixture", "disabled": disabled}}}}), nil
		case "host.auth.get":
			return []byte(`{"ok":true,"result":{"auth_index":"fixture","json":{"type":"workbuddy-cn","account":{"uid":"fixture"},"auth":{"accessToken":"offline-only"}}}}`), nil
		default:
			return nil, errors.New("unexpected host method")
		}
	})
	defer shared.InjectHost(nil)
	saved := HandleAutoClaimSet([]byte(`{"auth_index":"fixture","enabled":true,"time":"00:00","actions":["not-applicable"],"interval_seconds":30}`))
	if saved.StatusCode != 200 {
		t.Fatalf("save plan: %s", saved.Body)
	}
	resp := HandleAutoClaimSet([]byte(`{"auth_index":"fixture","enabled":false,"time":"09:00","interval_seconds":1,"run_now":true}`))
	workers.wg.Wait()
	var out struct {
		RunID    string          `json:"run_id"`
		RunState string          `json:"run_state"`
		Item     autoClaimConfig `json:"item"`
	}
	if err := json.Unmarshal(resp.Body, &out); err != nil || out.RunID == "" || out.RunID != out.Item.RunID || out.RunState != "running" || out.Item.RunState != "running" {
		t.Fatalf("RunNow response %s: %v", resp.Body, err)
	}
	cfg := loadPluginState().AutoClaim["fixture"]
	if !cfg.Enabled || cfg.Time != "00:00" || cfg.IntervalSeconds != 30 {
		t.Fatalf("immediate run overwrote the saved plan: %+v", cfg)
	}
	if cfg.RunID != out.RunID || cfg.RunState != "failed" {
		t.Fatalf("completion %+v", cfg)
	}
	// Use the next CST date to clear retry backoff deterministically.
	now, err := time.Parse(time.RFC3339, cfg.LastRunAt)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(24 * time.Hour)
	runAutoClaimTick(context.Background(), now)
	if got := loadPluginState().AutoClaim["fixture"]; got.RunID != cfg.RunID {
		t.Fatal("disabled account ran on schedule")
	}
	disabled = false
	runAutoClaimTick(context.Background(), now)
	if got := loadPluginState().AutoClaim["fixture"]; got.RunID == cfg.RunID || got.RunState != "failed" {
		t.Fatalf("new scheduled run %+v", got)
	}
}

func TestDashboardCountReadsStateWithoutRelocking(t *testing.T) {
	resetPluginStateForTest(t)
	pluginStateOverride.AutoClaim["enabled"] = autoClaimConfig{Enabled: true}
	pluginStateOverride.AutoClaim["manual"] = autoClaimConfig{ProgressOnly: true}
	if got := autoClaimEnabledCount([]string{"enabled", "manual", "absent"}); got != 1 {
		t.Fatalf("enabled count %d", got)
	}
}
