package internal

// credential_fresh.go: pre-fetch credential freshness for read paths that only
// hold a parsed *core.Account (no auth_index).
//
// CodeArts signs every snap call with a short-lived (~2h) STS token. The
// model-centre / model-list / credential-test paths fetch through infoengine
// with whatever credential was parsed from the auth document; when the STS has
// expired those calls return HTTP 401, the multi-source catalogue came back
// empty and the model centre showed 0 models while daily check-in (which calls
// EnsureFreshCredential with the auth_index first) kept working.
//
// infoengine cannot import internal (cycle), so it calls the hook installed
// here. The hook resolves the auth_index from the host auth list so the rotated
// credential is persisted under the shared per-auth lock — refreshing without
// persisting would spend the single-use refresh_token and break the account.

import (
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/infoengine"
)

func init() {
	infoengine.SetCredentialFreshFunc(EnsureFreshCredentialByAccount)
}

// ResolveAuthIndexByAccount finds the host auth_index whose credential parses
// to the same provider+UID as acc. Returns "" when no match is found.
func ResolveAuthIndexByAccount(acc *core.Account) string {
	if acc == nil || acc.UID == "" {
		return ""
	}
	files, err := hostauth.ListAuthFiles()
	if err != nil {
		return ""
	}
	for _, e := range files {
		raw, _, gerr := hostauth.GetAuth(e.AuthIndex)
		if gerr != nil || len(raw) == 0 {
			continue
		}
		// Classify from the credential body (entry fields are only a fallback):
		// a host "workbuddy" family label or generic file name must not hide a
		// workbuddy-cn / codearts entry from this lookup.
		if p := ProvForAccountEntry(e, raw); p != "" && p != acc.Provider {
			continue
		}
		a2, perr := core.Dispatch(acc.Provider).ParseCredential(raw)
		if perr == nil && a2 != nil && a2.UID == acc.UID {
			return e.AuthIndex
		}
	}
	return ""
}

// EnsureFreshCredentialByAccount refreshes an expiring credential when the
// caller only has the parsed account. It is a no-op when the provider is not
// refreshable, the credential is still fresh, or the auth_index cannot be
// resolved (so the rotated token could not be persisted).
func EnsureFreshCredentialByAccount(acc *core.Account) *core.Account {
	if acc == nil {
		return nil
	}
	c := core.Dispatch(acc.Provider)
	rc, ok := c.(core.RefreshableCredential)
	if !ok || !rc.ExpiresSoon(acc) {
		return acc
	}
	idx := ResolveAuthIndexByAccount(acc)
	if idx == "" {
		return acc
	}
	if fresh := RefreshCredentialLocked(c, idx, acc); fresh != nil {
		return fresh
	}
	return acc
}
