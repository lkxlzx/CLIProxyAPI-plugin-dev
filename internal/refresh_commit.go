package internal

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

var (
	ErrRefreshRejected   = errors.New("credential refresh rejected")
	ErrCredentialChanged = errors.New("credential identity changed")
)

// RenewCredential is the explicit host/manual entry point. Force bypasses the
// expiry and failure gates, not a peer's already committed token rotation.
func RenewCredential(c core.Core, authID string, acc *core.Account) (*core.Account, error) {
	return refreshCredentialLocked(c, authID, acc, true)
}

func refreshCredentialLocked(c core.Core, authID string, acc *core.Account, force bool) (*core.Account, error) {
	if c == nil || acc == nil || strings.TrimSpace(acc.UID) == "" || acc.Provider != c.Provider() {
		return nil, ErrCredentialChanged
	}
	requested := credentialFingerprint(acc)
	// Keep polls inside a known failure window free of host RPCs.
	if !force {
		if active, _ := refreshFailureActive(authID, requested, time.Now()); active {
			return nil, errors.New("credential refresh in backoff")
		}
	}
	index := ResolveAuthIndex(authID)
	if index == "" {
		return nil, errors.New("credential refresh requires a save target")
	}
	lock := AuthRefreshLock(index)
	lock.Lock()
	defer lock.Unlock()

	current, name, err := readRefreshCredential(c, index, acc.UID)
	if err != nil {
		return nil, err
	}
	// RefreshToken mutates both Raw and Opaque. Never derive the expected
	// version (or the failure backoff key) from current after that call.
	version := credentialFingerprint(current)
	if version != requested {
		return current, nil
	}
	if !force {
		if active, _ := refreshFailureActive(index, version, time.Now()); active {
			return nil, errors.New("credential refresh in backoff")
		}
		if rc, ok := c.(core.RefreshableCredential); !ok || !rc.ExpiresSoon(current) {
			return current, nil
		}
	}
	if err := c.RefreshToken(current); err != nil {
		recordRefreshFailureFor(index, version, err, isPermanentRefreshError(err.Error()))
		return nil, fmt.Errorf("%w: %w", ErrRefreshRejected, err)
	}
	saved, err := commitRefresh(c, index, name, acc.UID, version, current.Raw)
	if err != nil {
		// A local read/write error is not an upstream token rejection. Back off
		// retries against the possibly spent original, never the replacement.
		if !errors.Is(err, ErrCredentialChanged) {
			recordRefreshFailureFor(index, version, err, false)
		}
		return nil, err
	}
	ClearKnownRefreshFailures(index, authID)
	return saved, nil
}

func readRefreshCredential(c core.Core, index, uid string) (*core.Account, string, error) {
	raw, resp, err := hostauth.GetAuth(index)
	if err != nil {
		return nil, "", fmt.Errorf("current credential read failed: %w", err)
	}
	if len(raw) == 0 || strings.TrimSpace(resp.Name) == "" {
		return nil, "", errors.New("current credential or file name missing")
	}
	if resp.AuthIndex != "" && resp.AuthIndex != index {
		return nil, "", ErrCredentialChanged
	}
	acc, err := parseRefreshCredential(c, resp.Name, uid, raw)
	return acc, resp.Name, err
}

func parseRefreshCredential(c core.Core, name, uid string, raw []byte) (*core.Account, error) {
	// The two WorkBuddy parsers accept the same shape. Check the document's
	// own provider, not just the provider reported by the selected parser.
	if p := ProvForAccountEntry(hostauth.HostAuthEntry{Name: name}, raw); p != c.Provider() {
		return nil, ErrCredentialChanged
	}
	acc, err := c.ParseCredential(raw)
	if err != nil || acc == nil {
		return nil, errors.New("invalid credential document")
	}
	if acc.Provider != c.Provider() || acc.UID != uid {
		return nil, ErrCredentialChanged
	}
	acc.ProxyURL = shared.FirstNonEmpty(StringFromAuthRaw(raw, "proxy_url"), StringFromAuthRaw(raw, "proxy"))
	return acc, nil
}

// The caller holds the refresh stripe throughout. The document stripe is
// acquired second and only for commit, never during the provider exchange.
func commitRefresh(c core.Core, index, name, uid, version string, rotated []byte) (*core.Account, error) {
	lock := hostauth.AuthDocLock(index)
	lock.Lock()
	defer lock.Unlock()
	latest, latestName, err := readRefreshCredential(c, index, uid)
	if err != nil {
		return nil, err
	}
	if latestName != name {
		return nil, ErrCredentialChanged
	}
	if credentialFingerprint(latest) != version {
		return latest, nil
	}
	if len(rotated) == 0 {
		return nil, errors.New("refreshed but no credential to save")
	}
	merged := MergePreservingManagedFields(latest.Raw, rotated)
	committed, err := parseRefreshCredential(c, name, uid, merged)
	if err != nil {
		return nil, err
	}
	if err := hostauth.SaveAuth(name, merged); err != nil {
		return nil, fmt.Errorf("refreshed but save failed: %w", err)
	}
	return committed, nil
}
