package internal

import (
	"strconv"
	"sync"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
)

func TestCredentialLocksSurviveChurn(t *testing.T) {
	for _, tc := range []struct {
		name     string
		get      func(string) *sync.Mutex
		capacity int
	}{{"document", hostauth.AuthDocLock, 512}, {"refresh", AuthRefreshLock, 256}} {
		t.Run(tc.name, func(t *testing.T) {
			// Hold all distinct competitors; the outstanding, not-yet-locked
			// pointer is the only eviction candidate in the old implementation.
			first := tc.get("reserved")
			held := make(map[*sync.Mutex]bool)
			for i := 0; i < tc.capacity*8; i++ {
				m := tc.get("other-" + strconv.Itoa(i))
				if m == first || held[m] {
					continue
				}
				if !m.TryLock() {
					t.Fatal("unexpected contention")
				}
				defer m.Unlock()
				held[m] = true
			}
			if len(held) == 0 {
				t.Fatal("unrelated accounts serialized globally")
			}
			first.Lock()
			defer first.Unlock()
			second := tc.get("reserved")
			if second.TryLock() {
				second.Unlock()
				t.Fatal("same key entered twice")
			}
			if second != first {
				t.Fatal("outstanding lock replaced")
			}
		})
	}
	if AuthRefreshLock("idx") == hostauth.AuthDocLock("idx") {
		t.Fatal("nested locks share a stripe")
	}
}
