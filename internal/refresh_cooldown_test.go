package internal

import (
	"encoding/json"
	"fmt"
	"sync"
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
	if active, _ := refreshFailureActive("idx-1", credentialFingerprint(acc), time.Now()); !active {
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
	if active, _ := refreshFailureActive("idx-1", credentialFingerprint(acc), time.Now()); active {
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
		got, _ := noteRefreshFailure("idx-sched", "fp-sched", now)
		if got != w {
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
	noteRefreshFailure("idx-clear", "fp-clear", now)
	if active, _ := refreshFailureActive("idx-clear", "fp-clear", now); !active {
		t.Fatal("backoff not recorded")
	}
	ClearRefreshFailure("idx-clear")
	if active, _ := refreshFailureActive("idx-clear", "fp-clear", now); active {
		t.Fatal("ClearRefreshFailure did not drop the backoff")
	}
}

// A permanent rejection (spent refresh_token / 4xx) must park the credential
// far beyond the transient 10m cap, and a credential change (re-login, manual
// renew, import) must drop the parked state so the new token is refreshed.
func TestPermanentRefreshFailureParksUntilCredentialChanges(t *testing.T) {
	resetRefreshFailState()
	defer resetRefreshFailState()

	acc := &core.Account{Provider: core.ProviderCodeArts, UID: "u-perm",
		Raw: []byte(`{"uid":"u-perm","auth":{"refresh_token":"spent-1","cloud_dragon_token":"sts-1","expiration":"2026-01-01T00:00:00Z"}}`)}
	recordRefreshFailure("idx-perm", acc, fmt.Errorf("refresh rejected HTTP 400: invalid_grant"))

	now := time.Now()
	if active, _ := refreshFailureActive("idx-perm", credentialFingerprint(acc), now); !active {
		t.Fatal("permanent failure not parked")
	}
	// Still parked long after the transient 10m cap would have expired.
	if active, _ := refreshFailureActive("idx-perm", credentialFingerprint(acc), now.Add(48*time.Hour)); !active {
		t.Fatal("permanent failure expired like a transient backoff")
	}
	// Re-login: new refresh_token / STS → new fingerprint → parked state dropped.
	relogin := &core.Account{Provider: core.ProviderCodeArts, UID: "u-perm",
		Raw: []byte(`{"uid":"u-perm","auth":{"refresh_token":"fresh-2","cloud_dragon_token":"sts-2","expiration":"2026-01-01T00:00:00Z"}}`)}
	if active, _ := refreshFailureActive("idx-perm", credentialFingerprint(relogin), now); active {
		t.Fatal("stale permanent failure survived a credential change")
	}
}

// Transient errors keep retrying (exponential backoff, not parked).
func TestTransientRefreshFailureNotPermanent(t *testing.T) {
	resetRefreshFailState()
	defer resetRefreshFailState()

	acc := &core.Account{Provider: core.ProviderCodeArts, UID: "u-trans",
		Raw: []byte(`{"uid":"u-trans","auth":{"refresh_token":"r1"}}`)}
	recordRefreshFailure("idx-trans", acc, fmt.Errorf("refresh request: dial tcp: i/o timeout"))

	now := time.Now()
	if active, _ := refreshFailureActive("idx-trans", credentialFingerprint(acc), now); !active {
		t.Fatal("transient failure not backed off")
	}
	if active, _ := refreshFailureActive("idx-trans", credentialFingerprint(acc), now.Add(time.Hour)); active {
		t.Fatal("transient failure was parked permanently")
	}
}

// The fingerprint tracks token material only: a non-token edit to the same
// document (token_quota, check-in history, note) must NOT clear the backoff,
// otherwise every check-in write would re-arm the retry loop.
func TestCredentialFingerprintIgnoresNonTokenEdits(t *testing.T) {
	a := &core.Account{UID: "u-fp", Raw: []byte(`{"uid":"u-fp","auth":{"refresh_token":"r1","cloud_dragon_token":"s1","expiration":"2026-01-01T00:00:00Z"},"token_quota":{"used":1}}`)}
	b := &core.Account{UID: "u-fp", Raw: []byte(`{"uid":"u-fp","auth":{"refresh_token":"r1","cloud_dragon_token":"s1","expiration":"2026-01-01T00:00:00Z"},"token_quota":{"used":2}}`)}
	c := &core.Account{UID: "u-fp", Raw: []byte(`{"uid":"u-fp","auth":{"refresh_token":"r2","cloud_dragon_token":"s2","expiration":"2026-01-01T00:00:00Z"},"token_quota":{"used":1}}`)}
	if credentialFingerprint(a) != credentialFingerprint(b) {
		t.Fatal("non-token edit changed the fingerprint and would re-arm retries")
	}
	if credentialFingerprint(a) == credentialFingerprint(c) {
		t.Fatal("new refresh_token did not change the fingerprint")
	}
}

// Permanent marker classification.
func TestIsPermanentRefreshError(t *testing.T) {
	perm := []string{
		`refresh rejected HTTP 400: {"error":"invalid_grant"}`,
		"refresh rejected HTTP 401: expiredRefreshToken",
		"no refresh_token / dpop key",
		"refresh rejected HTTP 400: invalidDPoPHeader",
		"refresh rejected (HTTP 400): token used",
	}
	for _, m := range perm {
		if !isPermanentRefreshError(m) {
			t.Errorf("want permanent: %s", m)
		}
	}
	trans := []string{
		"context deadline exceeded",
		"refresh rejected HTTP 503: upstream unavailable",
		"refresh rejected HTTP 429: too many requests",
		"refresh request: dial tcp: i/o timeout",
		"refresh decode: unexpected end of JSON input",
		"refresh: no accessToken (code=500 msg=busy)",
	}
	for _, m := range trans {
		if isPermanentRefreshError(m) {
			t.Errorf("want transient: %s", m)
		}
	}
}

// A failed rotation logs exactly ONE WARN per failure chain — never ERROR —
// and forced retries on the same dead credential stay silent.
func TestRefreshFailureLogsWarnOncePerChain(t *testing.T) {
	resetRefreshFailState()
	defer resetRefreshFailState()

	var mu sync.Mutex
	var logs []map[string]any
	shared.InjectHost(func(method string, req []byte) ([]byte, error) {
		if method == "host.auth.get" {
			return shared.OK(map[string]any{"auth_index": "idx-log", "name": "codearts-log.json",
				"json": json.RawMessage(`{"uid":"u-log","auth":{"refresh_token":"spent-1"}}`)})
		}
		if method == "host.log" {
			var p map[string]any
			if json.Unmarshal(req, &p) == nil {
				mu.Lock()
				logs = append(logs, p)
				mu.Unlock()
			}
		}
		return shared.OK(map[string]any{})
	})
	defer shared.InjectHost(nil)

	fake := &failRefreshCore{}
	fake.fail.Store(true)
	prev := core.Dispatch(core.ProviderCodeArts)
	core.Register(core.ProviderCodeArts, fake)
	defer core.Register(core.ProviderCodeArts, prev)

	acc := &core.Account{Provider: core.ProviderCodeArts, UID: "u-log",
		Raw: []byte(`{"uid":"u-log","auth":{"refresh_token":"spent-1"}}`), Opaque: map[string]any{}}

	if got := RefreshCredentialLocked(fake, "idx-log", acc); got != nil {
		t.Fatalf("failed refresh returned non-nil account: %+v", got)
	}
	// Forced retry on the same dead credential must stay silent.
	if got := ForceRefreshCredentialLocked(fake, "idx-log", acc); got != nil {
		t.Fatalf("forced failed refresh returned non-nil account: %+v", got)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(logs) != 1 {
		t.Fatalf("host.log calls = %d, want 1 (one WARN per failure chain): %+v", len(logs), logs)
	}
	entry := logs[0]
	if lvl, _ := entry["level"].(string); lvl != "warn" {
		t.Fatalf("log level = %q, want warn (ERROR turns red in the host log)", lvl)
	}
	if msg, _ := entry["message"].(string); msg != "refresh failed" {
		t.Fatalf("log message = %q, want refresh failed", msg)
	}
	fields, _ := entry["fields"].(map[string]any)
	if fields == nil {
		t.Fatalf("missing fields: %+v", entry)
	}
	if fields["permanent"] != true || fields["retry_in"] != "never" {
		t.Fatalf("fields = %+v, want permanent=true retry_in=never", fields)
	}
}
