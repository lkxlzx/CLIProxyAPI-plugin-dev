package internal

import (
	"encoding/json"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/codearts"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// failRefreshCore is a fake CodeArts core whose refresh always looks expiring
// and can be switched between failing and succeeding.
type failRefreshCore struct {
	codearts.Core
	fail  atomic.Bool
	calls int32
}

func (m *failRefreshCore) ParseCredential(raw []byte) (*core.Account, error) {
	var doc struct {
		UID string `json:"uid"`
	}
	_ = json.Unmarshal(raw, &doc)
	return &core.Account{Provider: core.ProviderCodeArts, UID: doc.UID, Raw: raw, Opaque: map[string]any{}}, nil
}

func (m *failRefreshCore) RefreshToken(acc *core.Account) error {
	atomic.AddInt32(&m.calls, 1)
	if m.fail.Load() {
		return fmt.Errorf("refresh rejected HTTP 400: invalid_grant")
	}
	acc.Raw = []byte(`{"uid":"` + acc.UID + `","rotated":true}`)
	return nil
}

func (m *failRefreshCore) ExpiresSoon(*core.Account) bool { return true }

func resetRefreshFailState() {
	refreshFailMu.Lock()
	refreshFails = map[string]refreshFailEntry{}
	refreshFailMu.Unlock()
}

// A failed rotation must not be retried on every poll: after the first failure
// the gate short-circuits non-forced refreshes until the backoff expires, a
// forced refresh still bypasses it, and a successful rotation clears it.
func TestRefreshFailureBacksOffAndClearsOnSuccess(t *testing.T) {
	host := &hitHost{docs: map[string]json.RawMessage{
		"idx-1": json.RawMessage(`{"uid":"u-fail"}`),
		"idx-2": json.RawMessage(`{"uid":"u-fail2"}`),
	}}
	shared.InjectHost(host.call)
	defer shared.InjectHost(nil)

	fake := &failRefreshCore{}
	fake.fail.Store(true)
	prev := core.Dispatch(core.ProviderCodeArts)
	core.Register(core.ProviderCodeArts, fake)
	defer core.Register(core.ProviderCodeArts, prev)
	resetRefreshFailState()
	defer resetRefreshFailState()

	acc := &core.Account{
		Provider: core.ProviderCodeArts, UID: "u-fail",
		Raw: []byte(`{"uid":"u-fail"}`), Opaque: map[string]any{},
	}

	// 1st attempt hits upstream and fails.
	if got := RefreshCredentialLocked(fake, "idx-1", acc); got != nil {
		t.Fatalf("failed refresh returned non-nil account: %+v", got)
	}
	if got := atomic.LoadInt32(&fake.calls); got != 1 {
		t.Fatalf("calls = %d, want 1", got)
	}
	if active, _ := refreshFailureActive("idx-1", time.Now()); !active {
		t.Fatalf("failure backoff not recorded")
	}

	// 2nd non-forced attempt inside the backoff window must NOT hit upstream.
	if got := RefreshCredentialLocked(fake, "idx-1", acc); got != nil {
		t.Fatalf("backed-off refresh returned non-nil account: %+v", got)
	}
	if got := atomic.LoadInt32(&fake.calls); got != 1 {
		t.Fatalf("backed-off attempt hit upstream: calls = %d, want 1", got)
	}

	// A forced (manual) refresh bypasses the backoff.
	if got := ForceRefreshCredentialLocked(fake, "idx-1", acc); got != nil {
		t.Fatalf("forced failed refresh returned non-nil account: %+v", got)
	}
	if got := atomic.LoadInt32(&fake.calls); got != 2 {
		t.Fatalf("forced attempt calls = %d, want 2", got)
	}

	// Once the upstream accepts again, a forced rotation succeeds and clears
	// the backoff so the next normal refresh is attempted immediately.
	fake.fail.Store(false)
	if got := ForceRefreshCredentialLocked(fake, "idx-1", acc); got == nil {
		t.Fatalf("forced refresh should succeed")
	}
	if active, _ := refreshFailureActive("idx-1", time.Now()); active {
		t.Fatalf("backoff not cleared after success")
	}
	if got := RefreshCredentialLocked(fake, "idx-1", acc); got == nil {
		t.Fatalf("refresh after success should be attempted")
	}
	if got := atomic.LoadInt32(&fake.calls); got != 4 {
		t.Fatalf("calls after success = %d, want 4", got)
	}
}

// Backoff grows exponentially from 30s and caps at 10m.
func TestRefreshFailureBackoffSchedule(t *testing.T) {
	resetRefreshFailState()
	defer resetRefreshFailState()

	now := time.Unix(1_700_000_000, 0)
	want := []time.Duration{
		30 * time.Second, 60 * time.Second, 2 * time.Minute,
		4 * time.Minute, 8 * time.Minute, 10 * time.Minute, 10 * time.Minute,
	}
	for i, w := range want {
		if got := noteRefreshFailure("idx-sched", now); got != w {
			t.Errorf("failure #%d backoff = %v, want %v", i+1, got, w)
		}
	}
}

// A manual renew / host auth.refresh rotates the credential outside
// refreshCredentialLocked; it must clear the backoff so the fast-path check
// does not keep answering nil for a now-fresh account.
func TestClearRefreshFailure(t *testing.T) {
	resetRefreshFailState()
	defer resetRefreshFailState()

	now := time.Now()
	noteRefreshFailure("idx-clear", now)
	if active, _ := refreshFailureActive("idx-clear", now); !active {
		t.Fatal("backoff not recorded")
	}
	ClearRefreshFailure("idx-clear")
	if active, _ := refreshFailureActive("idx-clear", now); active {
		t.Fatal("ClearRefreshFailure did not drop the backoff")
	}
}
