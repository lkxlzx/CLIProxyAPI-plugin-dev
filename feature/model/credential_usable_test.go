package model

import (
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/codearts"
)

type usableCore struct {
	codearts.Core
	expiring bool
}

func (u usableCore) ExpiresSoon(*core.Account) bool { return u.expiring }

// A credential still expiring after the refresh attempt (dead refresh_token or
// failure backoff) cannot sign a model fetch: HandleModelsGet must not kick a
// warm + wait the full modelWarmBudget on it, otherwise every /models request
// blocks for seconds and the host logs "management handler ... context
// canceled" when the browser moves on.
func TestCredentialUsable(t *testing.T) {
	acc := &core.Account{Provider: core.ProviderCodeArts, UID: "u-ca"}
	if credentialUsable(usableCore{expiring: true}, acc) {
		t.Fatal("expiring credential must not be usable")
	}
	if !credentialUsable(usableCore{expiring: false}, acc) {
		t.Fatal("fresh credential must be usable")
	}
	if credentialUsable(usableCore{expiring: false}, nil) {
		t.Fatal("nil account must not be usable")
	}
}
