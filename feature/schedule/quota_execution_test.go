package schedule

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// Synthetic CPA. Only quota/account metadata, never credentials or a live provider.
type quotaHost struct {
	mu                            sync.Mutex
	dir                           string
	doc                           map[string]json.RawMessage
	readFail, saveFail, lostReply bool
	saves                         int
}

func newQuotaHost(t *testing.T, q tokenQuotaConfig) *quotaHost {
	t.Helper()
	h := &quotaHost{dir: t.TempDir(), doc: map[string]json.RawMessage{
		"provider": shared.MustJSON("workbuddy"), "account": shared.MustJSON(map[string]string{"uid": "synthetic"}), tokenQuotaKey: shared.MustJSON(q),
	}}
	hostauth.ResetAuthDir()
	prev := shared.StoreDirOverride()
	shared.SetStoreDirOverride(h.dir)
	shared.InjectHost(h.call)
	t.Cleanup(func() { shared.InjectHost(nil); shared.SetStoreDirOverride(prev); hostauth.ResetAuthDir() })
	return h
}

func (h *quotaHost) call(method string, raw []byte) ([]byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch method {
	case "host.auth.list":
		return shared.OK(map[string]any{"files": []hostauth.HostAuthEntry{{AuthIndex: "idx", ID: "acct.json", Name: "acct.json", Provider: "workbuddy", Path: filepath.Join(h.dir, "acct.json")}}})
	case "host.auth.get":
		var req map[string]string
		if h.readFail || json.Unmarshal(raw, &req) != nil || req["auth_index"] != "idx" {
			return nil, errors.New("synthetic read failed")
		}
		return shared.OK(hostauth.HostAuthGetResp{AuthIndex: "idx", Name: "acct.json", JSON: shared.MustJSON(h.doc)})
	case "host.auth.save":
		h.saves++
		if h.saveFail {
			return nil, errors.New("synthetic save failed")
		}
		var req struct {
			Name string
			JSON map[string]json.RawMessage
		}
		if json.Unmarshal(raw, &req) != nil || req.Name != "acct.json" {
			return nil, errors.New("unexpected target")
		}
		h.doc = req.JSON
		if h.lostReply {
			return nil, errors.New("synthetic acknowledgement lost")
		}
		return shared.OK(true)
	}
	return nil, errors.New("unexpected host call")
}

func usageSample(id string) []byte {
	return shared.MustJSON(map[string]any{"RequestID": id, "AuthIndex": "idx", "AuthID": "acct.json", "Model": "GLM(high)", "Provider": "workbuddy", "RequestedAt": "2025-12-31T23:59:59+08:00", "Detail": map[string]int{"InputTokens": 12, "OutputTokens": 8, "CacheReadTokens": 3}, "APIKey": "must-never-be-journaled"})
}

func TestQuotaInterceptDoesNotCountItself(t *testing.T) {
	newQuotaHost(t, tokenQuotaConfig{Enabled: true, LimitTokens: 9105, Period: "total"})
	body := []byte(`{"max_tokens":6006}`)
	for _, id := range []string{"lifecycle-id", ""} {
		_, err := HandleInterceptAfter(shared.MustJSON(map[string]any{"RequestID": id, "Body": body, "Model": "glm", "Metadata": map[string]string{"selected_auth_id": "acct.json"}}))
		if err != nil {
			t.Fatal(err)
		}
		if exceeded, _, _ := PrecheckTokenQuota("idx", "", "glm", body); exceeded {
			t.Fatalf("self-count for %q", id)
		}
	}
}

func TestQuotaUsageConcurrentDedup(t *testing.T) {
	h := newQuotaHost(t, tokenQuotaConfig{ModelLimits: map[string]int64{"glm": 100}})
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			if _, err := HandleUsageRecord(usageSample([]string{"one", "two"}[i%2])); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	q := loadQuota(h.doc)
	if h.saves != 2 || q.UsedTokens != 40 || q.Models["glm"].Requests != 2 {
		t.Fatalf("saves=%d ledger=%+v", h.saves, q)
	}
}

func TestQuotaUsageReportsFailures(t *testing.T) {
	h := newQuotaHost(t, tokenQuotaConfig{})
	h.saveFail = true
	if out, err := HandleUsageRecord(usageSample("save-error")); err == nil {
		t.Fatalf("lost update reported as success: %s", out)
	}
	if _, err := HandleUsageRecord([]byte(`{"Detail":{"TotalTokens":0}}`)); err != nil || h.saves != 1 {
		t.Fatal("zero usage must be a no-op")
	}
}

func TestQuotaUsageRejectsConflictingIdentity(t *testing.T) {
	h := newQuotaHost(t, tokenQuotaConfig{})
	_, err := HandleUsageRecord([]byte(`{"RequestID":"r","AuthID":"other.json","AuthIndex":"idx","Detail":{"TotalTokens":9}}`))
	if err == nil || h.saves != 0 {
		t.Fatalf("conflicting references: err=%v saves=%d", err, h.saves)
	}
}

func TestQuotaUsageLateBuckets(t *testing.T) {
	h := newQuotaHost(t, tokenQuotaConfig{ModelLimits: map[string]int64{"glm": 100}})
	for range 2 {
		if _, err := HandleUsageRecord(usageSample("late")); err != nil {
			t.Fatal(err)
		}
	}
	q := loadQuota(h.doc)
	at, _ := time.Parse(time.RFC3339, "2025-12-31T23:59:59+08:00")
	for _, p := range []string{"daily", "weekly", "monthly", "total"} {
		q.Period = p
		b := quotaBucket(q, at)
		if b.UsedTokens != 20 || b.InputTokens != 12 || b.OutputTokens != 8 || b.CachedTokens != 3 || b.Requests != 1 || b.Models["glm"].Requests != 1 {
			t.Fatalf("%s: %+v", p, b)
		}
	}
}

func TestQuotaUsageUnverifiedOwnerIsNotRebound(t *testing.T) {
	h := newQuotaHost(t, tokenQuotaConfig{Enabled: true, Period: "total", LimitTokens: 100})
	h.readFail = true // Neither host.auth.get nor the trusted file is available.
	if _, err := HandleUsageRecord(usageSample("unverified")); err == nil {
		t.Fatal("expected read failure")
	}
	h.readFail = false
	h.doc["account"] = shared.MustJSON(map[string]string{"uid": "replacement"})
	if quotaBlocked("idx", "glm", []byte(`{"max_tokens":20}`)) {
		t.Error("unverified usage reduced the replacement's quota")
	}
	if err := replayPendingUsage(nil); err == nil || h.saves != 0 {
		t.Errorf("rebound pending usage: saves=%d err=%v", h.saves, err)
	}
	if _, err := HandleUsageRecord(usageSample("unverified")); err == nil || h.saves != 0 {
		t.Error("redelivery rebound unverified usage")
	}
	pending, err := filepath.Glob(filepath.Join(h.dir, usageDirName, "*.pending"))
	if err != nil || len(pending) != 1 {
		t.Fatalf("unverified usage not retained: %v %v", pending, err)
	}
}

func TestQuotaUsageReadFailurePinsOwnerFromTrustedFile(t *testing.T) {
	h := newQuotaHost(t, tokenQuotaConfig{})
	if err := os.WriteFile(filepath.Join(h.dir, "acct.json"), shared.MustJSON(h.doc), 0600); err != nil {
		t.Fatal(err)
	}
	h.readFail = true
	if _, err := HandleUsageRecord(usageSample("read-error")); err == nil {
		t.Fatal("expected read failure")
	}
	h.readFail = false
	h.doc["account"] = shared.MustJSON(map[string]string{"uid": "new-owner"})
	if err := replayPendingUsage(nil); err == nil || h.saves != 0 {
		t.Fatalf("replayed against new owner: saves=%d err=%v", h.saves, err)
	}
}

func TestQuotaUsageWithoutID(t *testing.T) {
	h := newQuotaHost(t, tokenQuotaConfig{})
	for range 2 {
		if _, err := HandleUsageRecord(usageSample("")); err != nil {
			t.Fatal(err)
		}
		if _, err := HandleUsageRecord([]byte(`{"AuthID":"acct.json","Detail":{"TotalTokens":1}}`)); err != nil {
			t.Fatal(err)
		}
	}
	if q := loadQuota(h.doc); q.UsedTokens != 22 {
		t.Fatalf("fallback identity conflated deliveries: %d", q.UsedTokens)
	}
}

func TestQuotaUsageJournalFailureVisible(t *testing.T) {
	h := newQuotaHost(t, tokenQuotaConfig{})
	h.readFail = true
	bad := filepath.Join(h.dir, "not-a-directory")
	if err := os.WriteFile(bad, []byte("bad"), 0600); err != nil {
		t.Fatal(err)
	}
	shared.SetStoreDirOverride(bad)
	if out, err := HandleUsageRecord(usageSample("journal-error")); err == nil {
		t.Fatalf("lost event: %s", out)
	}
}
