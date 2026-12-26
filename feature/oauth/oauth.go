package oauth

// feature/oauth: auth ABI (auth.identifier / auth.parse / auth.login.start /
// auth.login.poll / auth.refresh) plus the /plugins/oauth/{start,poll} management
// routes. All delegate to each provider's core (optional OAuthCore capability).

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// ---- auth ABI envelopes ----

type authData struct {
	Provider         string            `json:"Provider"`
	ID               string            `json:"ID"`
	FileName         string            `json:"FileName"`
	Label            string            `json:"Label"`
	ProxyURL         string            `json:"ProxyURL"`
	Disabled         bool              `json:"Disabled"`
	StorageJSON      []byte            `json:"StorageJSON"`
	Metadata         map[string]any    `json:"Metadata"`
	Attributes       map[string]string `json:"Attributes"`
	NextRefreshAfter time.Time         `json:"NextRefreshAfter"`
}

type authParseResponse struct {
	Handled bool       `json:"Handled"`
	Auth    authData   `json:"Auth"`
	Auths   []authData `json:"Auths,omitempty"`
}

// forwardScopedErrorRules copies the credential file's request-scoped error
// rules into the auth Metadata under the canonical host key. Both the kebab and
// snake spellings are accepted in the file; the host only reads the snake key.
// Invalid shapes are ignored so a bad hand edit never fails credential parse.
func forwardScopedErrorRules(rawJSON []byte, metadata map[string]any) {
	if len(rawJSON) == 0 || metadata == nil {
		return
	}
	var doc map[string]any
	if err := json.Unmarshal(rawJSON, &doc); err != nil {
		return
	}
	rules, ok := doc["request_scoped_errors"]
	if !ok {
		rules, ok = doc["request-scoped-errors"]
	}
	if !ok || rules == nil {
		return
	}
	if list, isList := rules.([]any); !isList || len(list) == 0 {
		return
	}
	metadata["request_scoped_errors"] = rules
}

// HandleAuthParse implements auth.parse.
func HandleAuthParse(raw []byte) ([]byte, error) {
	var req struct {
		Provider string `json:"Provider"`
		Path     string `json:"Path"`
		FileName string `json:"FileName"`
		RawJSON  []byte `json:"RawJSON"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
	}
	if len(req.RawJSON) == 0 {
		return shared.OK(authParseResponse{Handled: false})
	}
	prov := internal.ProviderForParse(req.Provider, req.RawJSON)
	if prov == "" {
		return shared.OK(authParseResponse{Handled: false})
	}
	c := core.Dispatch(prov)
	acc, err := c.ParseCredential(req.RawJSON)
	if err != nil {
		return shared.OK(authParseResponse{Handled: false})
	}
	fileName := strings.TrimSpace(req.FileName)
	if fileName == "" {
		fileName = authFileName(prov, acc.UID)
	}
	// The host parses plugin auth files itself and only merges priority/weight/
	// disabled/proxy/prefix from the file (synthesizer/file.go). Any routing rule
	// the operator writes into the credential file therefore has to be carried
	// through ParseAuth's Metadata or it is silently dropped. Forward
	// request_scoped_errors verbatim: the host reads
	// auth.Metadata["request_scoped_errors"] to classify upstream errors
	// (e.g. CodeArts 429 concurrency -> action "continue" = fail over without
	// recording a cooldown).
	auth := buildAuthDataForAccount(prov, acc, req.RawJSON, fileName)
	return shared.OK(authParseResponse{Handled: true, Auth: auth})
}

// authFileName is the canonical auth file name for one credential: provider +
// account uid, so every entry point (auth.parse / plugin OAuth save / CPA
// credential OAuth) resolves to the same document instead of creating a
// duplicate credential for the same account.
func authFileName(prov core.Provider, uid string) string {
	return string(prov) + "-" + internal.SanitizeUID(uid) + ".json"
}

// buildAuthDataForAccount assembles the host-facing auth record for a parsed
// credential. Both auth.parse (host synthesizes a file record) and
// auth.login.poll (CPA credential management's own OAuth flow persists the
// record) must return the SAME shape: without ID/FileName the host cannot
// resolve a storage path for a freshly polled login (resolveAuthPath ends in
// "auth filestore: missing id"), and without Metadata/Attributes the host loses
// the region/uid/refresh markers its refresh gates read.
func buildAuthDataForAccount(prov core.Provider, acc *core.Account, raw []byte, fileName string) authData {
	metadata := map[string]any{"type": string(prov), "provider": string(prov), "uid": acc.UID}
	forwardScopedErrorRules(raw, metadata)
	// Expose a scheduling hint + a sentinel refresh_token so the host's
	// authHasRefreshCredential / 401 re-try / "refresh all" gates recognize this
	// credential. The REAL token stays in StorageJSON.auth.refresh_token; the
	// sentinel is never sent upstream (host refresh routes back through the
	// plugin, which reads StorageJSON).
	var nextRefresh time.Time
	if planner, ok := core.Dispatch(prov).(core.RefreshPlanner); ok {
		nextRefresh = planner.NextRefreshAfter(acc)
		metadata["refresh_token"] = "codearts-disk"
		if am, ok := acc.Fields["auth_meta"].(map[string]any); ok {
			if exp, ok := am["expiration"].(string); ok && strings.TrimSpace(exp) != "" {
				metadata["expires_at"] = exp
			}
		}
	}
	return authData{
		Provider:         string(prov),
		ID:               fileName,
		FileName:         fileName,
		Label:            internal.FirstNonEmptyLocal(acc.Nickname, acc.UID),
		StorageJSON:      raw,
		Metadata:         metadata,
		Attributes:       map[string]string{"provider": string(prov), "uid": acc.UID},
		NextRefreshAfter: nextRefresh,
	}
}

// HandleAuthLoginStart implements auth.login.start.
func HandleAuthLoginStart(raw []byte) ([]byte, error) {
	var req struct {
		Provider string         `json:"Provider"`
		Metadata map[string]any `json:"Metadata"`
	}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &req)
	}
	prov := internal.ProviderForParse(req.Provider, nil)
	if prov == "" {
		return nil, fmt.Errorf("auth.login.start: unknown provider %q", req.Provider)
	}
	oc, ok := core.Dispatch(prov).(core.OAuthCore)
	if !ok {
		return nil, fmt.Errorf("auth.login.start: provider %s does not support OAuth", prov)
	}
	start, err := oc.StartOAuth(req.Metadata)
	if err != nil {
		return nil, fmt.Errorf("auth.login.start: %w", err)
	}
	return shared.OK(map[string]any{
		"Provider": string(prov),
		"URL":      start.URL,
		"State":    start.State,
	})
}

// HandleAuthLoginPoll implements auth.login.poll.
func HandleAuthLoginPoll(raw []byte) ([]byte, error) {
	var req struct {
		Provider string         `json:"Provider"`
		State    string         `json:"State"`
		Metadata map[string]any `json:"Metadata"`
	}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &req)
	}
	state := internal.FirstNonEmptyLocal(req.State)
	if state == "" && req.Metadata != nil {
		state, _ = req.Metadata["state"].(string)
	}
	prov := internal.ProviderForParse(req.Provider, nil)
	if prov != "" {
		if oc, ok := core.Dispatch(prov).(core.OAuthCore); ok {
			if r, err := oc.PollOAuth(state, req.Metadata); err == nil {
				return authLoginPollResp(r), nil
			}
		}
	}
	for _, p := range []core.Provider{core.ProviderCodeArts, core.ProviderWBCN, core.ProviderWBIntl} {
		oc, ok := core.Dispatch(p).(core.OAuthCore)
		if !ok {
			continue
		}
		r, err := oc.PollOAuth(state, req.Metadata)
		if err != nil {
			continue
		}
		if r.Status != "error" {
			return authLoginPollResp(r), nil
		}
	}
	return shared.OK(map[string]any{"Status": "pending", "Message": "waiting"})
}

func authLoginPollResp(r *core.OAuthResult) []byte {
	out := map[string]any{"Status": r.Status, "Message": r.Message}
	if r.Status == "success" && r.Account != nil {
		// Same record shape as auth.parse: the host persists this login itself
		// (CPA credential management OAuth) and needs ID/FileName to resolve the
		// auth file path, plus Metadata for its region/uid/refresh markers.
		auth := buildAuthDataForAccount(r.Account.Provider, r.Account, r.Account.Raw, authFileName(r.Account.Provider, r.Account.UID))
		out["Auth"] = auth
	}
	b, _ := shared.OK(out)
	return b
}

// authRefreshResponse is the plugin's auth.refresh contract response. The host
// decodes this shape into pluginapi.AuthRefreshResponse{Auth, NextRefreshAfter};
// returning a bare authData made the host see an EMPTY Auth and fall back to its
// stale StorageJSON (so a successful upstream rotation never reached the host).
type authRefreshResponse struct {
	Auth             authData  `json:"Auth"`
	NextRefreshAfter time.Time `json:"NextRefreshAfter"`
}

// HandleAuthRefresh implements auth.refresh.
func HandleAuthRefresh(raw []byte) ([]byte, error) {
	var req struct {
		AuthID       string         `json:"AuthID"`
		AuthProvider string         `json:"AuthProvider"`
		StorageJSON  []byte         `json:"StorageJSON"`
		Metadata     map[string]any `json:"Metadata"`
	}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &req)
	}
	prov := internal.ProviderForParse(req.AuthProvider, req.StorageJSON)
	if prov == "" {
		return nil, fmt.Errorf("auth.refresh: unknown provider")
	}
	c := core.Dispatch(prov)
	acc, err := c.ParseCredential(req.StorageJSON)
	if err != nil {
		return nil, err
	}
	// The disk is the source of truth: the host's StorageJSON may already be
	// stale w.r.t. a rotation done elsewhere. Resolve the auth_index and re-read.
	authIndex := internal.ResolveAuthIndex(req.AuthID)
	lockKey := authIndex
	if lockKey == "" {
		lockKey = string(prov) + "|" + acc.UID
	}
	// Serialize with every other entry point on the SAME lock name; CA
	// refresh_token is single-use, so a concurrent refresh would spend it twice.
	refreshLock := internal.AuthRefreshLock(lockKey)
	refreshLock.Lock()
	if authIndex != "" {
		if rawCur, _, gerr := hostauth.GetAuth(authIndex); gerr == nil && len(rawCur) > 0 {
			if a2, perr := c.ParseCredential(rawCur); perr == nil && a2.UID == acc.UID {
				acc = a2
			}
		}
	}
	err = c.RefreshToken(acc)
	refreshLock.Unlock()
	if err != nil {
		// Share the per-auth failure classification with the automatic refresh
		// path: one WARN per failure chain, permanent rejections parked until
		// the credential changes. Never log ERROR here — the host prints every
		// plugin ERROR as a red line and retries this endpoint.
		internal.RecordRefreshFailure(lockKey, acc, err)
		return shared.UpstreamErr(401, 0, err.Error()), nil
	}
	// Host-driven refresh bypassed the failure-backoff gate; clear it so the
	// next automatic refresh (fast-path check) sees the rotated credential.
	internal.ClearRefreshFailure(lockKey)
	// Rotate the one-time refresh_token back to disk HERE, decoupled from the
	// host's store outcome. Otherwise a host save 500 leaves a spent token on
	// disk and the NEXT auto-refresh fails until a manual renew.
	if authIndex != "" && len(acc.Raw) > 0 {
		docLock := hostauth.AuthDocLock(authIndex)
		docLock.Lock()
		if curRaw, resp, gerr := hostauth.GetAuth(authIndex); gerr == nil {
			if serr := hostauth.SaveAuth(resp.Name, internal.MergePreservingManagedFields(curRaw, acc.Raw)); serr != nil {
				shared.Log("error", "auth.refresh persist failed", map[string]any{"auth": authIndex, "err": serr.Error()})
			}
		}
		docLock.Unlock()
	}
	var next time.Time
	if planner, ok := c.(core.RefreshPlanner); ok {
		next = planner.NextRefreshAfter(acc)
	}
	return shared.OK(authRefreshResponse{
		Auth:             authData{Provider: string(prov), StorageJSON: acc.Raw},
		NextRefreshAfter: next,
	})
}

// ---- /plugins/oauth management routes ----

// HandleOAuthStart implements POST /plugins/oauth/start.
func HandleOAuthStart(body []byte) internal.ManagementResponse {
	var req struct {
		Provider string         `json:"provider"`
		Realm    string         `json:"realm"`
		Metadata map[string]any `json:"metadata"`
	}
	_ = json.Unmarshal(body, &req)
	prov := internal.ProviderForParse(internal.FirstNonEmptyLocal(req.Provider, req.Realm), nil)
	if prov == "" {
		switch internal.FirstNonEmptyLocal(req.Realm, req.Provider) {
		case "cn", "workbuddy-cn":
			prov = core.ProviderWBCN
		case "intl", "workbuddy":
			prov = core.ProviderWBIntl
		case "codearts":
			prov = core.ProviderCodeArts
		}
	}
	if prov == "" {
		return internal.JSONResp(http.StatusBadRequest, map[string]any{"ok": false, "error": "provider required"})
	}
	oc, ok := core.Dispatch(prov).(core.OAuthCore)
	if !ok {
		return internal.JSONResp(http.StatusNotImplemented, map[string]any{"ok": false, "error": "oauth not supported for " + string(prov)})
	}
	start, err := oc.StartOAuth(req.Metadata)
	if err != nil {
		return internal.JSONResp(http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
	}
	return internal.JSONResp(http.StatusOK, map[string]any{"ok": true, "url": start.URL, "URL": start.URL, "state": start.State, "State": start.State})
}

// HandleOAuthPoll implements POST /plugins/oauth/poll.
func HandleOAuthPoll(body []byte) internal.ManagementResponse {
	var req struct {
		Provider string         `json:"provider"`
		State    string         `json:"state"`
		Metadata map[string]any `json:"metadata"`
	}
	_ = json.Unmarshal(body, &req)
	// Prefer the provider named by the caller. Polling every provider in a fixed
	// order made one region's unknown state look like another region's result.
	providers := []core.Provider{}
	if p := internal.ProviderForParse(internal.FirstNonEmptyLocal(req.Provider, ""), nil); p != "" {
		providers = append(providers, p)
	} else {
		providers = []core.Provider{core.ProviderCodeArts, core.ProviderWBCN, core.ProviderWBIntl}
	}
	var result *core.OAuthResult
	for _, prov := range providers {
		oc, ok := core.Dispatch(prov).(core.OAuthCore)
		if !ok {
			continue
		}
		r, err := oc.PollOAuth(req.State, req.Metadata)
		if err != nil {
			continue
		}
		if r.Status != "error" || result == nil {
			result = r
		}
		if r.Status == "success" || r.Status == "pending" {
			break
		}
	}
	if result == nil {
		return internal.JSONResp(http.StatusOK, map[string]any{"status": "error", "Status": "error", "message": "no oauth provider matched state"})
	}
	resp := map[string]any{"status": result.Status, "Status": result.Status, "message": result.Message, "Message": result.Message}
	if result.Status == "success" && result.Account != nil {
		saveName := authNameFor(result.Account)
		if err := hostauth.SaveAuth(saveName, result.Account.Raw); err == nil {
			resp["saved"] = true
			// Identify the credential in the account-list identifier space so the
			// panel can confirm the new row actually rendered and retry hydration
			// instead of relying on a single post-login list read.
			resp["auth_index"] = hostauth.EntryAuthIndexByName(saveName)
			resp["auth_name"] = saveName
			resp["uid"] = result.Account.UID
			resp["provider"] = string(result.Account.Provider)
			// A fresh login is a NEW credential: drop any failure backoff /
			// permanent rejection parked for the old one so its first request
			// is not answered from the stale failure state.
			internal.ClearRefreshFailure(saveName)
			internal.ClearRefreshFailure(string(result.Account.Provider) + "|" + result.Account.UID)
			// Drop any cached credits/info for this account so a re-login of an
			// existing uid doesn't serve stale data from before this fresh login.
			internal.Info.Invalidate(result.Account)
		} else {
			resp["saved"] = false
			resp["save_error"] = "save auth failed"
		}
	}
	return internal.JSONResp(http.StatusOK, resp)
}

func authNameFor(acc *core.Account) string {
	return authFileName(acc.Provider, acc.UID)
}
