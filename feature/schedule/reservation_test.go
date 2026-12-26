package schedule

import (
	"bytes"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

func TestQuotaExecutorAtomicLastSlot(t *testing.T) {
	for _, tc := range []struct {
		name   string
		limit  int64
		models map[string]int64
	}{
		{"account", 9105, nil}, {"model", 0, map[string]int64{"glm": 9105}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			newQuotaHost(t, tokenQuotaConfig{Enabled: true, Period: "total", LimitTokens: tc.limit, ModelLimits: tc.models})
			body := []byte(`{"max_tokens":6006}`)
			var wg sync.WaitGroup
			winners := make(chan *QuotaLease, 32)
			for i := range 32 {
				wg.Go(func() {
					model := []string{"glm", "GLM(high)"}[i%2]
					if tc.limit != 0 && i%2 == 1 {
						model = "other"
					}
					lease, _, msg := AdmitTokenQuota("idx", model, body)
					if msg == "" {
						winners <- lease
					}
				})
			}
			wg.Wait()
			close(winners)
			if len(winners) != 1 {
				for l := range winners {
					l.Release()
				}
				t.Fatal("expected exactly one admission")
			}
			first := <-winners
			defer first.Release()
			if _, err := HandleUsageRecord([]byte(`{"RequestID":"unrelated","Detail":{}}`)); err != nil {
				t.Fatal(err)
			}
			if !quotaBlocked("idx", "glm", body) {
				t.Fatal("active executor lease lost")
			}
			if tc.limit == 0 && quotaBlocked("idx", "other", body) {
				t.Fatal("unrelated model blocked")
			}
			first.Release()
			second, _, msg := AdmitTokenQuota("idx", "glm", body)
			if msg != "" {
				t.Fatalf("retry: %s", msg)
			}
			defer second.Release()
			first.Release()
			if !quotaBlocked("idx", "glm", body) {
				t.Fatal("old release removed a new lease")
			}
		})
	}
}

func quotaBlocked(idx, model string, body []byte) bool {
	blocked, _, _ := PrecheckTokenQuota(idx, "", model, body)
	return blocked
}

func TestQuotaUsageRestartReplay(t *testing.T) {
	for _, mode := range []string{"read", "save", "lost-reply"} {
		t.Run(mode, func(t *testing.T) {
			h := newQuotaHost(t, tokenQuotaConfig{Enabled: true, Period: "total", LimitTokens: 100, ModelLimits: map[string]int64{"glm": 100}})
			if mode == "read" {
				// A failed RPC can still bind the event to the trusted local file.
				if err := os.WriteFile(filepath.Join(h.dir, "acct.json"), shared.MustJSON(h.doc), 0600); err != nil {
					t.Fatal(err)
				}
			}
			h.readFail, h.saveFail, h.lostReply = mode == "read", mode == "save", mode == "lost-reply"
			if out, err := HandleUsageRecord(usageSample("execution-id")); err == nil {
				t.Fatalf("failure not reported: %s", out)
			}
			pending, err := filepath.Glob(filepath.Join(h.dir, "workbuddy-usage", "*.pending"))
			if err != nil || len(pending) != 1 {
				t.Fatalf("no durable record: %v %v", pending, err)
			}
			data, err := os.ReadFile(pending[0])
			if err != nil || bytes.Contains(data, []byte("must-never-be-journaled")) {
				t.Fatal("journal payload not minimized")
			}
			h.readFail, h.saveFail, h.lostReply = false, false, false
			hostauth.ResetAuthDir()
			if !quotaBlocked("idx", "glm", []byte(`{"max_tokens":20}`)) {
				t.Fatal("pending usage missing from gate")
			}
			if quotaBlocked("idx", "glm", []byte(`{"max_tokens":15}`)) {
				t.Fatal("pending usage counted twice")
			}
			// New worker must discover pending work on disk without a new CPA delivery.
			StartUsageReplay()
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				if _, err := os.Stat(pending[0]); os.IsNotExist(err) {
					break
				}
				time.Sleep(time.Millisecond * 5)
			}
			StopUsageReplay()
			if _, err := os.Stat(pending[0]); !os.IsNotExist(err) {
				t.Fatal("pending work not drained")
			}
			if _, err := HandleUsageRecord(usageSample("execution-id")); err != nil {
				t.Fatal(err)
			}
			q := loadQuota(h.doc)
			if q.UsedTokens != 20 || q.Models["glm"].Requests != 1 {
				t.Fatalf("ledger=%+v", q)
			}
			if mode == "lost-reply" && h.saves != 1 {
				t.Fatalf("repeat save after lost acknowledgement: %d", h.saves)
			}
		})
	}
}

func TestQuotaUsageArchivePreservesUncertainLateReceipt(t *testing.T) {
	h := newQuotaHost(t, tokenQuotaConfig{})
	h.lostReply = true
	if _, err := HandleUsageRecord(usageSample("uncertain")); err == nil {
		t.Fatal("expected lost acknowledgement")
	}
	h.lostReply = false
	for i := range maxUsageReceipts {
		if _, err := HandleUsageRecord(usageSample(time.Unix(int64(i), 0).UTC().String())); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(loadQuota(h.doc).UsageEvents); n > maxUsageReceipts {
		t.Fatalf("unbounded credential receipts: %d", n)
	}
	if err := replayPendingUsage(nil); err != nil {
		t.Fatal(err)
	}
	if _, err := HandleUsageRecord(usageSample("uncertain")); err != nil {
		t.Fatal(err)
	}
	if q := loadQuota(h.doc); q.UsedTokens != 20*(maxUsageReceipts+1) || h.saves != maxUsageReceipts+1 {
		t.Fatalf("late duplicate: saves=%d used=%d", h.saves, q.UsedTokens)
	}
}

func TestQuotaUsageCodeArtsOwner(t *testing.T) {
	flat, _ := usageOwner("idx", "file.json", []byte(`{"type":"codearts","user_id":"a"}`))
	nested, _ := usageOwner("idx", "file.json", []byte(`{"type":"codearts","account":{"uid":"a"}}`))
	replaced, _ := usageOwner("idx", "file.json", []byte(`{"type":"codearts","user_id":"b"}`))
	if flat != nested || flat == replaced {
		t.Fatal("CodeArts identity not canonical")
	}
}

func TestQuotaUsageJournalIsScopedToAuthDirectory(t *testing.T) {
	h := newQuotaHost(t, tokenQuotaConfig{})
	h.saveFail = true
	if _, err := HandleUsageRecord(usageSample("scoped")); err == nil {
		t.Fatal("expected failure")
	}
	h.saveFail = false
	h.dir = t.TempDir()
	hostauth.ResetAuthDir()
	shared.SetStoreDirOverride("")
	if err := replayPendingUsage(nil); err != nil || h.saves != 1 {
		t.Fatalf("unexpected cross-directory replay: saves=%d err=%v", h.saves, err)
	}
}

func TestQuotaUsageReplayRejectsReplacedAccount(t *testing.T) {
	h := newQuotaHost(t, tokenQuotaConfig{})
	h.saveFail = true
	if _, err := HandleUsageRecord(usageSample("exec")); err == nil {
		t.Fatal("expected failure")
	}
	h.saveFail = false
	h.doc["account"] = shared.MustJSON(map[string]string{"uid": "new-owner"})
	if err := replayPendingUsage(nil); err == nil || h.saves != 1 {
		t.Fatalf("reassigned account: saves=%d err=%v", h.saves, err)
	}
	if _, err := HandleUsageRecord(usageSample("exec")); err == nil || h.saves != 1 {
		t.Fatal("duplicate rebound queued usage to another account")
	}
}
