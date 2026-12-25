package internal

import (
	"context"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/infoengine"

	// Register the three cores (their init() calls core.Register).
	_ "github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/codearts"
	_ "github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_cn"
	_ "github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_intl"
)

// Global singletons: Eng = the single network layer; Info = read-only data relay.
var (
	Eng  = engine.New()
	Info = infoengine.New(Eng)
)

// RefreshModelsAsync triggers a background re-fetch of the account's model
// catalogue (UI-focus hand-off). See infoengine.RefreshModelsAsync.
func RefreshModelsAsync(acc *core.Account) { Info.RefreshModelsAsync(acc) }

// WaitModels waits up to d for a background model warm to land in the cache
// and returns the catalogue, or nil on timeout/failure. See
// infoengine.WaitModels.
func WaitModels(acc *core.Account, d time.Duration) []core.ModelInfo {
	return Info.WaitModels(acc, d)
}

// defaultReqTimeout bounds a single upstream call when the caller has no
// request-scoped context (host RPC carries none). Mirrors the root V2 pattern
// (cli_sidecar WithTimeout). V3 #10.
const defaultReqTimeout = 30 * time.Second

// ReqCtx returns a bounded context for a single upstream call. Use this instead
// of a bare context.Background() so a hung upstream cannot occupy a concurrency
// slot forever (orphan request). V3 #10.
func ReqCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), defaultReqTimeout)
}

// ReqCtxFor returns a bounded context honouring a spec/timeout override.
func ReqCtxFor(d time.Duration) (context.Context, context.CancelFunc) {
	if d <= 0 {
		d = defaultReqTimeout
	}
	return context.WithTimeout(context.Background(), d)
}
