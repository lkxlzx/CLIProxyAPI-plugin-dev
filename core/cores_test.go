package core_test

import (
	"sync"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	_ "github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/codearts"
	_ "github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_cn"
	_ "github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_intl"
)

func buildID(t *testing.T, p core.Provider, uid string) core.Identity {
	t.Helper()
	c := core.Dispatch(p)
	if c == nil {
		t.Fatalf("no core for %s", p)
	}
	id, err := c.BuildIdentity(&core.Account{Provider: p, UID: uid})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// Fingerprint isolation contract: same account stable; different account /
// provider distinct (the core requirement).
func TestFingerprintIsolation(t *testing.T) {
	providers := []core.Provider{core.ProviderWBIntl, core.ProviderWBCN, core.ProviderCodeArts}
	seen := map[string]string{} // fingerprint -> "provider|uid"
	for _, p := range providers {
		for _, uid := range []string{"u1", "u2", "u3"} {
			sig := buildID(t, p, uid)
			for _, field := range []string{sig.MachineID, sig.SessionID, sig.DeviceToken} {
				if field == "" {
					continue // e.g. intl has no device token
				}
				key := string(p) + "|" + uid
				if prev, ok := seen[field]; ok && prev != key {
					t.Fatalf("fingerprint collision: %q used by %s and %s", field, prev, key)
				}
				seen[field] = key
			}
		}
	}
}

// Same account must be byte-identical across repeated + concurrent calls.
func TestFingerprintStable(t *testing.T) {
	p := core.ProviderWBCN
	base := buildID(t, p, "stable-uid")
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got := buildID(t, p, "stable-uid")
			if got.MachineID != base.MachineID || got.SessionID != base.SessionID || got.DeviceToken != base.DeviceToken {
				t.Errorf("unstable fingerprint under concurrency")
			}
		}()
	}
	wg.Wait()
}
