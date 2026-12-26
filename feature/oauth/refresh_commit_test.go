package oauth

import (
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/feature/health"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

const refreshIndex = "renew-test-index"

func refreshDoc(provider, uid, token, note, product string) []byte {
	return shared.MustJSON(map[string]any{
		"provider": provider, "account": map[string]any{"uid": uid}, "note": note,
		"auth": map[string]any{"refreshToken": token, "accessToken": token, "product": product},
	})
}

// Use the real credential parser. Only the provider exchange and CPA callbacks
// are fakes; the exchange mutates both Raw and Opaque, just as the core does.
type refreshFixture struct {
	core.Core
	calls         atomic.Int32
	doc           []byte
	request       []byte
	gets, saves   int
	failGet       int
	failSave      bool
	exchangeErr   error
	beforeSave    func()
	duringRefresh func()
}

func (f *refreshFixture) ExpiresSoon(*core.Account) bool { return true }

func (f *refreshFixture) RefreshToken(a *core.Account) error {
	f.calls.Add(1)
	a.Raw = refreshDoc("workbuddy-cn", "user", "rotated", "old", "desktop")
	a.Opaque["refreshToken"] = "rotated"
	if f.duringRefresh != nil {
		f.duringRefresh()
	}
	return f.exchangeErr
}

func newRefreshFixture(t *testing.T) *refreshFixture {
	t.Helper()
	original := core.Dispatch(core.ProviderWBCN)
	f := &refreshFixture{Core: original, doc: refreshDoc("workbuddy-cn", "user", "original", "old", "desktop")}
	f.request = shared.MustJSON(map[string]any{"AuthID": "file-id", "AuthProvider": "workbuddy-cn", "StorageJSON": f.doc})
	core.Register(core.ProviderWBCN, f)
	hostauth.ResetAuthDir()
	shared.InjectHost(func(method string, body []byte) ([]byte, error) {
		switch method {
		case "host.auth.list":
			return shared.OK(map[string]any{"files": []map[string]any{{"id": "file-id", "auth_index": refreshIndex, "name": "workbuddy-cn-test.json"}}})
		case "host.auth.get":
			f.gets++
			if f.gets == f.failGet {
				return nil, errors.New("read unavailable")
			}
			return shared.OK(map[string]any{"auth_index": refreshIndex, "name": "workbuddy-cn-test.json", "json": json.RawMessage(f.doc)})
		case "host.auth.save":
			f.saves++
			if f.beforeSave != nil {
				f.beforeSave()
			}
			if f.failSave {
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
	t.Cleanup(func() {
		shared.InjectHost(nil)
		hostauth.ResetAuthDir()
		core.Register(core.ProviderWBCN, original)
		internal.ClearKnownRefreshFailures(refreshIndex, "file-id")
	})
	return f
}

func checkRefreshReply(t *testing.T, reply []byte, token, note, product string) {
	t.Helper()
	var result authRefreshResponse
	if err := shared.DecodeResult(reply, &result); err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Note string
		Auth struct{ RefreshToken, Product string }
	}
	if err := json.Unmarshal(result.Auth.StorageJSON, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Auth.RefreshToken != token || doc.Note != note || doc.Auth.Product != product {
		t.Fatal("response does not contain the committed token and management fields")
	}
}

func TestAuthRefreshSerializesUntilConfirmedSave(t *testing.T) {
	f := newRefreshFixture(t)
	saving, release := make(chan struct{}), make(chan struct{})
	f.beforeSave = func() {
		if f.saves != 1 {
			return
		}
		if lock := internal.AuthRefreshLock(refreshIndex); lock.TryLock() {
			lock.Unlock()
			t.Error("refresh lock released before save acknowledgement")
		}
		close(saving)
		<-release
	}
	replies := make(chan []byte, 2)
	run := func() {
		reply, err := HandleAuthRefresh(f.request)
		if err != nil {
			t.Error(err)
		}
		replies <- reply
	}
	go run()
	select {
	case <-saving:
	case <-replies:
		t.Fatal("first renewal ended before saving")
	case <-time.After(5 * time.Second):
		t.Fatal("no save callback")
	}
	started := make(chan struct{})
	go func() { close(started); run() }()
	<-started
	close(release)
	first, second := <-replies, <-replies
	checkRefreshReply(t, first, "rotated", "old", "desktop")
	checkRefreshReply(t, second, "rotated", "old", "desktop")
	if f.calls.Load() != 1 || f.saves != 1 {
		t.Fatalf("exchanges=%d saves=%d, want one of each", f.calls.Load(), f.saves)
	}
}

func TestAuthRefreshRevalidatesCredentialAndMetadata(t *testing.T) {
	for _, tc := range []struct {
		name, provider, uid, token, wantToken string
		wantSaves                             int
	}{
		{"metadata", "workbuddy-cn", "user", "original", "rotated", 1},
		{"new credential", "workbuddy-cn", "user", "peer", "peer", 0},
		{"new UID", "workbuddy-cn", "other", "original", "", 0},
		{"new provider", "workbuddy", "user", "original", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRefreshFixture(t)
			f.duringRefresh = func() { f.doc = refreshDoc(tc.provider, tc.uid, tc.token, "edited", "editor") }
			reply, err := HandleAuthRefresh(f.request)
			if err != nil {
				t.Fatal(err)
			}
			if f.saves != tc.wantSaves {
				t.Fatalf("saves=%d, want %d", f.saves, tc.wantSaves)
			}
			if tc.wantToken == "" {
				if shared.DecodeResult(reply, &authRefreshResponse{}) == nil {
					t.Fatal("accepted a replacement identity")
				}
				return
			}
			checkRefreshReply(t, reply, tc.wantToken, "edited", "editor")
			acc, err := f.ParseCredential(f.doc)
			if err != nil || acc.Opaque["refreshToken"] != tc.wantToken || acc.Opaque["product"] != "editor" || internal.StringFromAuthRaw(f.doc, "note") != "edited" {
				t.Fatal("saved credential or metadata incorrect")
			}
		})
	}
}

func TestAuthRefreshReadAndSaveFailures(t *testing.T) {
	for _, tc := range []struct {
		name     string
		failGet  int
		failSave bool
		calls    int32
	}{
		{"initial read", 1, false, 0}, {"commit read", 2, false, 1}, {"save", 0, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRefreshFixture(t)
			f.failGet, f.failSave = tc.failGet, tc.failSave
			reply, err := HandleAuthRefresh(f.request)
			var env shared.Envelope
			if err != nil || json.Unmarshal(reply, &env) != nil || env.OK || env.Error == nil || env.Error.HTTPStatus < 500 {
				t.Fatal("host must receive a persistence error envelope")
			}
			if f.calls.Load() != tc.calls {
				t.Fatalf("exchanges=%d, want %d", f.calls.Load(), tc.calls)
			}
		})
	}
}

func TestAuthRefreshRejectedAfterProviderMutation(t *testing.T) {
	f := newRefreshFixture(t)
	f.exchangeErr = errors.New("invalid_grant")
	acc, err := f.ParseCredential(f.doc)
	if err != nil {
		t.Fatal(err)
	}
	reply, err := HandleAuthRefresh(f.request)
	var env shared.Envelope
	if err != nil || json.Unmarshal(reply, &env) != nil || env.OK || env.Error == nil || env.Error.HTTPStatus != 401 || env.Error.Code != "upstream_http_error" {
		t.Fatal("expected host upstream-error envelope")
	}
	if got := internal.RefreshCredentialLocked(f, refreshIndex, acc); got != nil || f.calls.Load() != 1 || f.saves != 0 {
		t.Fatal("backoff must park the original token even when the provider mutated its input")
	}
}

func TestRenewFailurePreservesBackoffForOriginalToken(t *testing.T) {
	f := newRefreshFixture(t)
	f.failSave = true
	acc, err := f.ParseCredential(f.doc)
	if err != nil {
		t.Fatal(err)
	}
	res := health.HandleAccountRenew([]byte(`{"auth_index":"renew-test-index"}`))
	var body struct {
		OK, Saved bool
		Error     string
	}
	if json.Unmarshal(res.Body, &body) != nil || body.OK || body.Saved || body.Error == "" {
		t.Fatal("manual renew incorrectly acknowledged a failed save")
	}
	if got := internal.RefreshCredentialLocked(f, refreshIndex, acc); got != nil || f.calls.Load() != 1 {
		t.Fatal("failed rotation was retried immediately against the original token")
	}
	f.failSave = false
	if got := internal.ForceRefreshCredentialLocked(f, refreshIndex, acc); got == nil || f.calls.Load() != 2 {
		t.Fatal("forced retry did not recover")
	}
}
