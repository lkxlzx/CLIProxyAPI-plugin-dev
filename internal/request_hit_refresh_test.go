package internal

import (
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/codearts"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// hitCore is a fake CodeArts core: ExpiresSoon is controllable, RefreshToken
// counts rotations and stamps a persisted doc.
type hitCore struct {
	codearts.Core
	expiresSoon bool
	calls       int32
}

func (m *hitCore) ParseCredential(raw []byte) (*core.Account, error) {
	var doc struct {
		UID string `json:"uid"`
	}
	_ = json.Unmarshal(raw, &doc)
	return &core.Account{Provider: core.ProviderCodeArts, UID: doc.UID, Raw: raw, Opaque: map[string]any{}}, nil
}

func (m *hitCore) RefreshToken(acc *core.Account) error {
	atomic.AddInt32(&m.calls, 1)
	acc.Raw = []byte(`{"uid":"u-hit","rotated":true}`)
	return nil
}

func (m *hitCore) ExpiresSoon(*core.Account) bool { return m.expiresSoon }

// hitHost mocks host.auth.list/get/save so the locked refresh path persists.
type hitHost struct {
	mu    sync.Mutex
	docs  map[string]json.RawMessage
	saves int
}

func (h *hitHost) call(method string, req []byte) ([]byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch method {
	case "host.auth.list":
		return shared.OK(map[string]any{"files": []map[string]any{
			{"auth_index": "idx-1", "name": "codearts-1.json", "provider": "codearts"},
			{"auth_index": "idx-2", "name": "codearts-2.json", "provider": "codearts"},
		}})
	case "host.auth.get":
		var r struct {
			AuthIndex string `json:"auth_index"`
		}
		_ = json.Unmarshal(req, &r)
		name := "codearts-1.json"
		if r.AuthIndex == "idx-2" {
			name = "codearts-2.json"
		}
		return shared.OK(map[string]any{
			"auth_index": r.AuthIndex, "name": name, "path": "x", "json": h.docs[r.AuthIndex],
		})
	case "host.auth.save":
		h.saves++
		var r struct {
			Name string          `json:"name"`
			JSON json.RawMessage `json:"json"`
		}
		_ = json.Unmarshal(req, &r)
		idx := "idx-1"
		if r.Name == "codearts-2.json" {
			idx = "idx-2"
		}
		if len(r.JSON) > 0 {
			h.docs[idx] = r.JSON
		}
		return shared.OK(map[string]any{})
	default:
		return shared.OK(map[string]any{})
	}
}

func resetHitRefreshState() {
	hitRefreshMu.Lock()
	hitRefreshAt = map[string]time.Time{}
	hitRefreshMu.Unlock()
}

func newHitAccount(uid string) *core.Account {
	return &core.Account{
		Provider: core.ProviderCodeArts, UID: uid,
		Raw: []byte(`{"uid":"` + uid + `"}`), Opaque: map[string]any{},
	}
}

// A request hit rotates the account's short-lived credential immediately, even
// while it is still valid (event-driven), and persists the rotated token.
func TestRequestHitRotatesCredential(t *testing.T) {
	host := &hitHost{docs: map[string]json.RawMessage{
		"idx-1": json.RawMessage(`{"uid":"u-hit"}`),
		"idx-2": json.RawMessage(`{"uid":"u-hit2"}`),
	}}
	shared.InjectHost(host.call)
	defer shared.InjectHost(nil)

	fake := &hitCore{}
	prev := core.Dispatch(core.ProviderCodeArts)
	core.Register(core.ProviderCodeArts, fake)
	defer core.Register(core.ProviderCodeArts, prev)
	resetHitRefreshState()
	defer resetHitRefreshState()

	acc := newHitAccount("u-hit")
	fresh := refreshCredentialOnHit(acc, "idx-1")
	if got := atomic.LoadInt32(&fake.calls); got != 1 {
		t.Fatalf("first request hit rotated %d times, want 1", got)
	}
	if fresh == nil || string(fresh.Raw) != `{"uid":"u-hit","rotated":true}` {
		t.Fatalf("hit did not return the fresh account: %+v", fresh)
	}
	if host.saves != 1 {
		t.Fatalf("rotated credential persisted %d times, want 1", host.saves)
	}

	// A second hit right away is throttled (same account).
	refreshCredentialOnHit(acc, "idx-1")
	if got := atomic.LoadInt32(&fake.calls); got != 1 {
		t.Fatalf("immediate second hit rotated %d times, want 1 (throttled)", got)
	}

	// A different account rotates independently on its own hit.
	acc2 := newHitAccount("u-hit2")
	refreshCredentialOnHit(acc2, "idx-2")
	if got := atomic.LoadInt32(&fake.calls); got != 2 {
		t.Fatalf("second account hit rotated total %d times, want 2", got)
	}

	// After the throttle window the same account rotates again.
	hitRefreshMu.Lock()
	hitRefreshAt["idx-1"] = time.Now().Add(-hitRefreshMinGap - time.Second)
	hitRefreshMu.Unlock()
	refreshCredentialOnHit(acc, "idx-1")
	if got := atomic.LoadInt32(&fake.calls); got != 3 {
		t.Fatalf("hit after throttle window rotated total %d times, want 3", got)
	}
}

// An expiring credential is refreshed on the hit even inside the throttle
// window: correctness beats pacing.
func TestRequestHitRefreshesExpiringDespiteThrottle(t *testing.T) {
	host := &hitHost{docs: map[string]json.RawMessage{
		"idx-1": json.RawMessage(`{"uid":"u-hit"}`),
	}}
	shared.InjectHost(host.call)
	defer shared.InjectHost(nil)

	fake := &hitCore{expiresSoon: true}
	prev := core.Dispatch(core.ProviderCodeArts)
	core.Register(core.ProviderCodeArts, fake)
	defer core.Register(core.ProviderCodeArts, prev)
	resetHitRefreshState()
	defer resetHitRefreshState()

	acc := newHitAccount("u-hit")
	refreshCredentialOnHit(acc, "idx-1")
	refreshCredentialOnHit(acc, "idx-1")
	if got := atomic.LoadInt32(&fake.calls); got != 2 {
		t.Fatalf("expiring credential rotated %d times across two hits, want 2", got)
	}
}
