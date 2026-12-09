package wb_cn

import (
	"net/http"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
)

// chatHdrFor builds chat headers for a fixed conversation so lifecycle tests can
// compare successive turns.
func chatHdrFor(t *testing.T, acc *core.Account, conv string) http.Header {
	t.Helper()
	body := []byte(`{"model":"deepseek-v4.1-flash","conversation_id":"` + conv +
		`","messages":[{"role":"user","content":"hi"}]}`)
	spec, err := (Core{}).SpecChat(acc, body, "deepseek-v4.1-flash", true)
	if err != nil {
		t.Fatalf("SpecChat: %v", err)
	}
	return spec.Headers
}
