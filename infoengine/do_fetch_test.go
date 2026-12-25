package infoengine

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
)

// A waiter sharing an in-flight singleflight fetch must honour its own context
// deadline. Previously doFetch waited on the leader with wg.Wait(), ignoring
// the caller's timeout and keeping a management handler blocked for the full
// upstream timeout.
func TestDoFetchWaiterHonorsContext(t *testing.T) {
	release := make(chan struct{})
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	m := &mockCore{base: srv.URL}
	core.Register(core.ProviderWBCN, m)
	ie := New(engine.New())
	acc := &core.Account{Provider: core.ProviderWBCN, UID: "waiter-ctx"}
	k := key("credits", cacheKey(acc.Provider, acc.UID))

	// Start the leader fetch and wait until it is registered in the singleflight map.
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = ie.GetCredits(context.Background(), acc)
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		ie.mu.Lock()
		_, inFlight := ie.sf[k]
		ie.mu.Unlock()
		if inFlight {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("leader fetch never started")
		}
		time.Sleep(5 * time.Millisecond)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := ie.doFetch(ctx, k, acc, func(c core.Core) (any, error) {
		return nil, errors.New("waiter must not start a second fetch")
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiter err = %v, want context.DeadlineExceeded", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("waiter blocked %v, want it to return at its own deadline", elapsed)
	}

	released = true
	close(release)
	<-done
}
