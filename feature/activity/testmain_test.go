package activity

import (
	"os"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// TestMain redirects sidecar state (plugin state, credit history) to a temp
// directory so tests never write into the real host config dir.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "wb-activity-test-*")
	if err == nil {
		shared.SetStoreDirOverride(dir)
	}
	code := m.Run()
	if err == nil {
		shared.SetStoreDirOverride("")
		_ = os.RemoveAll(dir)
	}
	os.Exit(code)
}
