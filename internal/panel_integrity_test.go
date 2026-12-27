package internal

import (
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
)

func TestAccountStatusFollowsOwnerAndProductChanges(t *testing.T) {
	x := isolatedPanel(t, nil)
	e := hostauth.HostAuthEntry{AuthIndex: "owner-idx", ID: "owner-id", Name: "owner.json"}
	a := &core.Account{Provider: core.ProviderWBCN, UID: "a", Fields: map[string]any{"product": "ide"}}
	b := &core.Account{Provider: core.ProviderWBCN, UID: "b"}
	put := func(acc *core.Account) AccountBase {
		x.mu.Lock()
		defer x.mu.Unlock()
		x.ready = true
		return x.put(rowFor(e, e.Name, acc))
	}
	RecordAccountInspection(b, e.AuthIndex, e.ID, "", "error", 502, "before panel initialization")
	first := put(a)
	if _, ok := LookupRequestStatus(e.AuthIndex, e.ID); ok {
		t.Fatal("first panel scan kept another owner's status")
	}
	if _, ok := LastAccountCheck(e.AuthIndex); ok {
		t.Fatal("first panel scan kept another owner's inspection")
	}
	RecordAccountInspection(a, e.AuthIndex, e.ID, first.IdentityVersion, "auth", 401, "expired")
	if _, ok := LastAccountCheck(e.AuthIndex); !ok {
		t.Fatal("missing check timestamp")
	}
	a.Fields["product"] = "workbuddy"
	current := put(a)
	delta := x.changes(x.instance, 1)
	view := map[string]any{}
	x.snapshot().Rows[0].ApplyBase(view)
	if current.IdentityVersion != first.IdentityVersion || view["product"] != "workbuddy" || len(delta.Changes) != 1 || delta.Changes[0].Account.Product != "workbuddy" {
		t.Fatalf("product change: %v %v", view, delta)
	}
	if rs, ok := LookupRequestStatus(e.AuthIndex, e.ID); !ok || rs.Status != "auth" {
		t.Fatal("same owner lost status")
	}
	assertEmpty := func() {
		t.Helper()
		if _, ok := LastAccountCheck(e.AuthIndex); ok {
			t.Fatal("old check time leaked")
		}
		if _, ok := LookupRequestStatus(e.AuthIndex, e.ID); ok {
			t.Fatal("old status leaked")
		}
	}
	put(b)
	assertEmpty()
	RecordAccountRequestStatus(a, e.AuthIndex, "", "error", 502, "late")
	RecordAccountInspection(a, e.AuthIndex, e.ID, first.IdentityVersion, "auth", 401, "late")
	assertEmpty()
	RecordAccountRequestStatus(b, e.AuthIndex, "", "ok", 200, "")
	if s, ok := LookupRequestStatus(e.AuthIndex, e.ID); !ok || s.Status != "ok" {
		t.Fatal("new owner's result missing")
	}
	x.mu.Lock()
	x.remove(e.Name)
	x.mu.Unlock()
	assertEmpty()
	put(a)
	RecordAccountInspection(a, e.AuthIndex, e.ID, first.IdentityVersion, "auth", 401, "late")
	assertEmpty()
}

func TestHealthResultOnAllProjections(t *testing.T) {
	for _, tc := range []struct {
		status, label           string
		healthy, attention, low int
	}{
		{"auth", "需要处理", 0, 1, 0}, {"quota", "额度风险", 0, 0, 1}, {"error", "需要处理", 0, 1, 0}, {"failed", "需要处理", 0, 1, 0}, {"ok", "正常", 1, 0, 0},
	} {
		view := map[string]any{"auth_index": "health", "region": "cn", "status": "active", "latest_request_status": tc.status}
		view["ui"] = AccountUI(view)
		for name, ui := range map[string]map[string]any{"list": view["ui"].(map[string]any), "credits": AccountCreditsUI(view), "status": StatusUI(map[string]any{"last_status": tc.status, "status": "active"})} {
			result, _ := ui["health_result"].(map[string]any)
			if result["text"] != tc.label {
				t.Fatalf("%s %s: %v", tc.status, name, result)
			}
		}
		sum := SumUI([]map[string]any{view})
		if sum["healthy"] != tc.healthy || sum["attention"] != tc.attention || sum["low_quota"] != tc.low {
			t.Fatalf("%s summary: %v", tc.status, sum)
		}
	}
}

func TestSchedulingEligibilityIncludesAccountCapOnly(t *testing.T) {
	for _, tc := range []struct {
		enabled     bool
		limit, used int
		available   bool
	}{{true, 1000, 1000, false}, {true, 1000, 1100, false}, {true, 1000, 999, true}, {true, 0, 2000, true}, {false, 1000, 1000, true}} {
		quota := map[string]any{"enabled": tc.enabled, "limit_tokens": tc.limit, "used_tokens": tc.used, "models": map[string]any{"demo": map[string]any{"effective_remaining": 0}}}
		view := map[string]any{"status": "active", "token_quota": quota}
		view["ui"] = AccountUI(view)
		for _, v := range []map[string]any{view["ui"].(map[string]any), AccountCreditsUI(view)} {
			if v["scheduling_eligible"] != tc.available || v["token_quota_exhausted"] != !tc.available {
				t.Fatalf("%+v: %v", tc, v)
			}
		}
		sum := SumUI([]map[string]any{view})
		if (sum["sched_active"] == 1) != tc.available {
			t.Fatalf("%+v: %v", tc, sum)
		}
	}
}

func TestTaskTotalsUseSameAccountAndTaskScope(t *testing.T) {
	checked := map[string]any{"today_checked_in": true}
	ca := map[string]any{"region": "codearts", "checkin": checked}
	sum := SumUI([]map[string]any{ca})
	if sum["task_done"] != 1 || sum["task_total"] != 1 {
		t.Fatalf("CodeArts: %v", sum)
	}
	sum = SumUI([]map[string]any{ca, {"region": "cn", "checkin": checked, "daily": map[string]any{"lit": true}}, {"region": "intl", "checkin": checked, "disabled": true}, {"region": "cn", "checkin": map[string]any{"supported": false}}})
	if sum["task_done"] != 3 || sum["task_total"] != 3 {
		t.Fatalf("mixed tasks: %v", sum)
	}
}

func TestLocalHistoryDroppedRangeAndDayRollover(t *testing.T) {
	a := CreditHistoryAccount{Entries: []CreditHistoryEntry{
		{Type: "consume", Time: "2026-12-01 10:00:00", Amount: -9},
		{Type: "consume", Time: "2026-12-02 10:00:00", Amount: -2},
		{Type: "checkin", Time: "2026-12-02 11:00:00", Amount: 25},
	}}
	for i := 0; i < creditHistoryLimit; i++ {
		a.Entries = append(a.Entries, CreditHistoryEntry{Type: "consume", Time: "2026-12-02 12:00:00", Amount: -1})
		a.trimEntries()
	}
	if n, ok := a.consumedOn("2026-12-02"); n != 102 || !ok || a.DroppedGranted != 25 {
		t.Fatalf("daily totals: %v %v %v", n, ok, a.DroppedGranted)
	}
	if a.truncated("2026-12-02 11:00:01", "") || a.truncated("", "2026-12-01 09:59:59") || !a.truncated("2026-12-02 11:00:00", "") {
		t.Fatal("discarded transaction boundaries")
	}
	a.UnknownThrough = "2026-12-02 09:00:00"
	if _, ok := a.consumedOn("2026-12-02"); ok {
		t.Fatal("old loss reported complete")
	}
	if n, ok := a.consumedOn("2026-12-03"); !ok || n != 0 {
		t.Fatal("previous-day subtotal carried over")
	}
}
