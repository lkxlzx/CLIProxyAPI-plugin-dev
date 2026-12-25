package internal

// anonmodels.go: fetch the WorkBuddy model catalogue WITHOUT any credential.
// /v3/config is served publicly (code:0 + data.models[] with per-model credits
// multiplier) for both realms — verified: CN returns 52 models, intl 32, all
// carrying the `credits` factor (e.g. x0.29). This lets the model center show
// live multipliers even with no usable account, and avoids binding the
// catalogue to a single account's token. Falls back to the account path when
// the anonymous fetch fails.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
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

type anonFailEntry struct {
	err error
	at  time.Time
}

var (
	anonMu      sync.Mutex
	anonCache   = map[core.Provider]anonCacheEntry{}
	anonFails   = map[core.Provider]anonFailEntry{}
	anonInfl    = map[core.Provider]chan struct{}{}
	anonTTL     = 5 * time.Minute
	anonFailTTL = 30 * time.Second
	anonStaleOK = 1 * time.Hour
)

// AnonModelsCached is the NON-BLOCKING read for management handlers: it serves
// the cached catalogue (stale allowed, up to anonStaleOK) and warms a missing
// or expired entry in the background. Returns (nil, nil) when nothing has been
// fetched yet and a warm is now in flight.
func AnonModelsCached(prov core.Provider) ([]core.ModelInfo, error) {
	if _, ok := anonRealms[prov]; !ok {
		return nil, errNoAnonRealm
	}
	now := time.Now()
	anonMu.Lock()
	e, hasCache := anonCache[prov]
	if hasCache && now.Sub(e.at) < anonTTL {
		m := e.models
		anonMu.Unlock()
		return m, nil
	}
	if f, ok := anonFails[prov]; ok && now.Sub(f.at) < anonFailTTL && !hasCache {
		err := f.err
		anonMu.Unlock()
		return nil, err
	}
	need := false
	if _, busy := anonInfl[prov]; !busy {
		ch := make(chan struct{})
		anonInfl[prov] = ch
		need = true
	}
	var stale []core.ModelInfo
	if hasCache && now.Sub(e.at) < anonStaleOK {
		stale = e.models
	}
	anonMu.Unlock()
	if need {
		go func() {
			defer func() {
				if r := recover(); r != nil {
					shared.Log("error", "anon models refresh panic", map[string]any{"provider": string(prov), "panic": fmt.Sprintf("%v", r)})
				}
				anonMu.Lock()
				ch := anonInfl[prov]
				delete(anonInfl, prov)
				anonMu.Unlock()
				if ch != nil {
					close(ch)
				}
			}()
			ctx, cancel := ReqCtx()
			defer cancel()
			_, _ = AnonModelsCtx(ctx, prov)
		}()
	}
	if stale != nil {
		return stale, nil
	}
	return nil, nil
}

// AnonModelsWait waits up to d for an in-flight warm of prov to finish, then
// returns the cached models (nil if still cold). Used by /models on first load
// so the model center still gets data quickly without a 30s block.
func AnonModelsWait(prov core.Provider, d time.Duration) []core.ModelInfo {
	anonMu.Lock()
	ch := anonInfl[prov]
	e, ok := anonCache[prov]
	anonMu.Unlock()
	if ch != nil {
		select {
		case <-ch:
		case <-time.After(d):
		}
		anonMu.Lock()
		e, ok = anonCache[prov]
		anonMu.Unlock()
	}
	if ok {
		return e.models
	}
	return nil
}

// AnonModels returns the live model catalogue for a realm WITHOUT credentials.
// Cached for anonTTL. Returns an error if the public fetch/parse fails so the
// caller can fall back to the account-bound path.
func AnonModels(prov core.Provider) ([]core.ModelInfo, error) {
	ctx, cancel := ReqCtx()
	defer cancel()
	return AnonModelsCtx(ctx, prov)
}

// AnonModelsCtx is AnonModels with a caller-supplied context/deadline so a
// management handler can bound how long a slow public config fetch holds it.
// Failures are negatively cached for anonFailTTL so a blocked/offline upstream
// does not cost the full timeout on every /models request.
func AnonModelsCtx(ctx context.Context, prov core.Provider) ([]core.ModelInfo, error) {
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
	if f, ok := anonFails[prov]; ok && time.Since(f.at) < anonFailTTL {
		err := f.err
		anonMu.Unlock()
		return nil, err
	}
	anonMu.Unlock()

	if ctx == nil {
		ctx = context.Background()
	}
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
	body, status, err := Eng.Do(ctx, spec)
	if err != nil {
		anonMu.Lock()
		anonFails[prov] = anonFailEntry{err: err, at: time.Now()}
		anonMu.Unlock()
		return nil, err
	}
	if status >= 400 {
		serr := errAnonStatus(status)
		anonMu.Lock()
		anonFails[prov] = anonFailEntry{err: serr, at: time.Now()}
		anonMu.Unlock()
		return nil, serr
	}
	models, perr := core.Dispatch(prov).ParseModels(body)
	if perr != nil {
		anonMu.Lock()
		anonFails[prov] = anonFailEntry{err: perr, at: time.Now()}
		anonMu.Unlock()
		return nil, perr
	}
	if len(models) == 0 {
		anonMu.Lock()
		anonFails[prov] = anonFailEntry{err: errAnonEmpty, at: time.Now()}
		anonMu.Unlock()
		return nil, errAnonEmpty
	}
	anonMu.Lock()
	delete(anonFails, prov)
	anonCache[prov] = anonCacheEntry{models: models, at: time.Now()}
	anonMu.Unlock()
	return models, nil
}
