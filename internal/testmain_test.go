package internal

import (
	"os"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// TestMain redirects every sidecar file (credit history, last-good snapshots,
// scheduling state) to a per-process temp dir. Without this, tests that call
// RecordCreditSnapshot or CreditLastGoodSave write into the real host config
// dir (os.UserConfigDir()/CLIProxyAPI) because hostauth.AuthDir() is empty in
// unit tests.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "wb-internal-test-*")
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
