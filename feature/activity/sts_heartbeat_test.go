package activity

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

// hbCore is a fake CodeArts core: ExpiresSoon is controllable, RefreshToken
// counts rotations and stamps a persisted doc.
type hbCore struct {
	codearts.Core
	expiresSoon bool
	calls       int32
}

func (m *hbCore) ParseCredential(raw []byte) (*core.Account, error) {
	var doc struct {
		UID string `json:"uid"`
	}
	_ = json.Unmarshal(raw, &doc)
	return &core.Account{Provider: core.ProviderCodeArts, UID: doc.UID, Raw: raw, Opaque: map[string]any{}}, nil
}

func (m *hbCore) RefreshToken(acc *core.Account) error {
	atomic.AddInt32(&m.calls, 1)
	acc.Raw = []byte(`{"uid":"u-hb","rotated":true}`)
	return nil
}

func (m *hbCore) ExpiresSoon(*core.Account) bool { return m.expiresSoon }

// hbHost mocks the host auth RPCs used by ListAuthFiles / GetAuth / SaveAuth.
type hbHost struct {
	mu    sync.Mutex
	doc   json.RawMessage
	saves int
}

func (h *hbHost) call(method string, req []byte) ([]byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch method {
	case "host.auth.list":
		return shared.OK(map[string]any{"files": []map[string]any{{
			"auth_index": "idx-hb", "name": "codearts-hb.json", "provider": "codearts",
		}}})
	case "host.auth.get":
		return shared.OK(map[string]any{
			"auth_index": "idx-hb", "name": "codearts-hb.json", "path": "x", "json": h.doc,
		})
	case "host.auth.save":
		h.saves++
		var r struct {
			JSON json.RawMessage `json:"json"`
		}
		_ = json.Unmarshal(req, &r)
		if len(r.JSON) > 0 {
			h.doc = r.JSON
		}
		return shared.OK(map[string]any{})
	default:
		return shared.OK(map[string]any{})
	}
}

func resetSTSHeartbeatState() {
	stsRefreshMu.Lock()
	stsRefreshNext = map[string]time.Time{}
	stsRefreshFailed = map[string]int{}
	stsHeartbeatAt = map[string]time.Time{}
	stsRefreshMu.Unlock()
}

func TestSTSHeartbeatRotatesHourly(t *testing.T) {
	host := &hbHost{doc: json.RawMessage(`{"uid":"u-hb"}`)}
	shared.InjectHost(host.call)
	defer shared.InjectHost(nil)

	fake := &hbCore{}
	core.Register(core.ProviderCodeArts, fake)
	defer core.Register(core.ProviderCodeArts, codearts.Core{})
	resetSTSHeartbeatState()
	defer resetSTSHeartbeatState()

	t0 := time.Now()
	// First tick only stamps the heartbeat baseline (token still valid).
	runSTSRefreshTick(t0)
	if got := atomic.LoadInt32(&fake.calls); got != 0 {
		t.Fatalf("first tick rotated %d times, want 0 (baseline only)", got)
	}
	// 30s later: still inside the hour.
	runSTSRefreshTick(t0.Add(30 * time.Second))
	if got := atomic.LoadInt32(&fake.calls); got != 0 {
		t.Fatalf("tick at +30s rotated %d times, want 0", got)
	}
	// After one interval: forced heartbeat rotation, even though the token is
	// not expiring (ExpiresSoon=false).
	runSTSRefreshTick(t0.Add(stsHeartbeatInterval + time.Minute))
	if got := atomic.LoadInt32(&fake.calls); got != 1 {
		t.Fatalf("hourly heartbeat rotated %d times, want 1", got)
	}
	if host.saves != 1 {
		t.Fatalf("rotated credential persisted %d times, want 1", host.saves)
	}
	// A minute later: the heartbeat clock restarted, no second rotation.
	runSTSRefreshTick(t0.Add(stsHeartbeatInterval + 2*time.Minute))
	if got := atomic.LoadInt32(&fake.calls); got != 1 {
		t.Fatalf("tick one minute after heartbeat rotated %d times, want 1", got)
	}
}

func TestSTSExpiringStillRefreshesBetweenHeartbeats(t *testing.T) {
	host := &hbHost{doc: json.RawMessage(`{"uid":"u-hb"}`)}
	shared.InjectHost(host.call)
	defer shared.InjectHost(nil)

	fake := &hbCore{expiresSoon: true}
	core.Register(core.ProviderCodeArts, fake)
	defer core.Register(core.ProviderCodeArts, codearts.Core{})
	resetSTSHeartbeatState()
	defer resetSTSHeartbeatState()

	t0 := time.Now()
	runSTSRefreshTick(t0)
	if got := atomic.LoadInt32(&fake.calls); got != 1 {
		t.Fatalf("expiring token rotated %d times on first tick, want 1", got)
	}
}
