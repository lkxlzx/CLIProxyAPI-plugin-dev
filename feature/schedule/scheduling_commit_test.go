package schedule

import (
	"encoding/json"
	"sync/atomic"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

type schedFixture struct {
	index     string
	doc       json.RawMessage
	saves     int
	failFirst bool
}

func newSchedFixture(t *testing.T) *schedFixture {
	t.Helper()
	store := shared.StoreDirOverride()
	shared.SetStoreDirOverride(t.TempDir())
	hostauth.ResetAuthDir()
	f := &schedFixture{index: shared.StableUUID(t.Name(), t.TempDir()), doc: json.RawMessage(`{"priority":7,"weight":11}`)}
	shared.InjectHost(func(method string, body []byte) ([]byte, error) {
		switch method {
		case "host.auth.list":
			return shared.OK(map[string]any{"files": []map[string]any{{"auth_index": f.index, "name": "schedule.json"}}})
		case "host.auth.get":
			return shared.OK(map[string]any{"auth_index": f.index, "name": "schedule.json", "json": f.doc})
		case "host.auth.save":
			// RPCs themselves are serialized by shared.HostCall, so check the
			// actual lock ownership here instead of relying on elapsed time.
			if lock := hostauth.AuthDocLock(f.index); lock.TryLock() {
				lock.Unlock()
				t.Error("scheduling write outside document lock")
			}
			if !SchedEnabled() && schedToggleMu.TryLock() {
				schedToggleMu.Unlock()
				t.Error("toggle may publish a new state during cleanup")
			}
			f.saves++
			if f.failFirst && f.saves == 1 {
				return shared.OK(false)
			}
			var req struct{ JSON json.RawMessage }
			if err := json.Unmarshal(body, &req); err != nil {
				return nil, err
			}
			f.doc = req.JSON
		}
		return shared.OK(true)
	})
	previous := SchedEnabled()
	t.Cleanup(func() {
		internal.SetSchedEnabledHook(SchedEnabled)
		setScheduling(t, previous)
		shared.InjectHost(nil)
		hostauth.ResetAuthDir()
		shared.SetStoreDirOverride(store)
	})
	setScheduling(t, true)
	return f
}

func setScheduling(t *testing.T, on bool) {
	t.Helper()
	resp := HandleSchedulingSet(shared.MustJSON(map[string]bool{"enabled": on}))
	if resp.StatusCode != 200 {
		t.Errorf("toggle status=%d", resp.StatusCode)
	}
}

func (f *schedFixture) apply() {
	internal.ApplySmartSchedulingFor(&core.Account{}, f.index, &core.CreditSnapshot{})
}

func TestSchedulingStaleApplyAfterToggle(t *testing.T) {
	for _, reenable := range []bool{false, true} {
		t.Run(map[bool]string{false: "off", true: "off-on"}[reenable], func(t *testing.T) {
			f := newSchedFixture(t)
			f.doc = json.RawMessage(`{"priority":100,"weight":3,"sched_prev_priority":7,"sched_prev_weight":11,"sched_auto_priority":100,"sched_auto_weight":3}`)
			started, resume, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
			var first atomic.Bool
			internal.SetSchedEnabledHook(func() bool {
				enabled := SchedEnabled()
				if first.CompareAndSwap(false, true) {
					close(started)
					<-resume
				}
				return enabled
			})
			go func() { defer close(done); f.apply() }()
			<-started
			setScheduling(t, false)
			if reenable {
				setScheduling(t, true)
			}
			close(resume)
			<-done
			if f.saves != 1 || string(f.doc) != `{"priority":7,"weight":11}` {
				t.Fatalf("stale apply after cleanup: saves=%d doc=%s", f.saves, f.doc)
			}
			if reenable {
				f.apply()
				if f.saves != 2 {
					t.Fatal("old generation throttled the first new apply")
				}
			}
		})
	}
}

func TestSchedulingRetryCleanupAfterRejectedSave(t *testing.T) {
	f := newSchedFixture(t)
	f.doc = json.RawMessage(`{"priority":90,"weight":2,"sched_prev_priority":7,"sched_prev_weight":11,"sched_auto_priority":90,"sched_auto_weight":2}`)
	f.failFirst = true
	resp := HandleSchedulingSet([]byte(`{"enabled":false}`))
	var result struct {
		CleanupFailed bool `json:"cleanup_failed"`
	}
	if json.Unmarshal(resp.Body, &result) != nil || !result.CleanupFailed || SchedEnabled() {
		t.Fatal("disable did not expose partial cleanup failure")
	}
	if retry := HandleSchedulingCleanup(); retry.StatusCode != 200 || f.saves != 2 || string(f.doc) != `{"priority":7,"weight":11}` {
		t.Fatalf("retry did not restore original values: status=%d saves=%d", retry.StatusCode, f.saves)
	}
}

func TestSchedulingRetryOnlyThrottlesSuccess(t *testing.T) {
	f := newSchedFixture(t)
	f.failFirst = true
	f.apply()
	f.apply()
	if f.saves != 2 {
		t.Fatalf("failed write suppressed immediate retry: saves=%d", f.saves)
	}
	setScheduling(t, false)
	setScheduling(t, true)
	f.apply()
	if f.saves != 4 {
		t.Fatalf("new generation throttled after old success: saves=%d", f.saves)
	}
}
