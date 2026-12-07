package internal

// anonmodels.go: fetch the WorkBuddy model catalogue WITHOUT any credential.
// /v3/config is served publicly (code:0 + data.models[] with per-model credits
// multiplier) for both realms — verified: CN returns 52 models, intl 32, all
// carrying the `credits` factor (e.g. x0.29). This lets the model center show
// live multipliers even with no usable account, and avoids binding the
// catalogue to a single account's token. Falls back to the account path when
// the anonymous fetch fails.

import (
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
)

var (
	errNoAnonRealm = errors.New("no anonymous realm for provider")
	errAnonEmpty   = errors.New("anonymous config returned no models")
)

type anonStatusError int

func (e anonStatusError) Error() string { return fmt.Sprintf("anonymous config HTTP %d", int(e)) }

func errAnonStatus(s int) error { return anonStatusError(s) }

type anonRealm struct {
	url     string
	ua      string
	xdomain string
}

var anonRealms = map[core.Provider]anonRealm{
	core.ProviderWBCN: {
		url:     "https://copilot.tencent.com/v3/config",
		ua:      "WorkBuddy/5.9.3 WorkBuddy/5.9.3 CLI/2.165.0",
		xdomain: "copilot.tencent.com",
	},
	core.ProviderWBIntl: {
		url:     "https://www.workbuddy.ai/v3/config",
		ua:      "WorkBuddy/5.9.4 workbuddy-ai/5.9.4 CLI/2.165.0",
		xdomain: "www.workbuddy.ai",
	},
}

type anonCacheEntry struct {
	models []core.ModelInfo
	at     time.Time
}

var (
	anonMu    sync.Mutex
	anonCache = map[core.Provider]anonCacheEntry{}
	anonTTL   = 5 * time.Minute
)

// AnonModels returns the live model catalogue for a realm WITHOUT credentials.
// Cached for anonTTL. Returns an error if the public fetch/parse fails so the
// caller can fall back to the account-bound path.
func AnonModels(prov core.Provider) ([]core.ModelInfo, error) {
	realm, ok := anonRealms[prov]
	if !ok {
		return nil, errNoAnonRealm
	}
	anonMu.Lock()
	if e, ok := anonCache[prov]; ok && time.Since(e.at) < anonTTL {
		m := e.models
		anonMu.Unlock()
		return m, nil
	}
	anonMu.Unlock()

	spec := engine.RequestSpec{
		Method: "GET",
		URL:    realm.url,
		Headers: http.Header{
			"Accept":     {"application/json, text/plain, */*"},
			"User-Agent": {realm.ua},
			"X-Domain":   {realm.xdomain},
			"X-User-Id":  {"anonymous"},
		},
		BucketKey: "anon|" + string(prov),
	}
	ctx, cancel := ReqCtx()
	defer cancel()
	body, status, err := Eng.Do(ctx, spec)
	if err != nil {
		return nil, err
	}
	if status >= 400 {
		return nil, errAnonStatus(status)
	}
	models, perr := core.Dispatch(prov).ParseModels(body)
	if perr != nil {
		return nil, perr
	}
	if len(models) == 0 {
		return nil, errAnonEmpty
	}
	anonMu.Lock()
	anonCache[prov] = anonCacheEntry{models: models, at: time.Now()}
	anonMu.Unlock()
	return models, nil
}
