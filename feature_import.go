package main

// feature/oauth + import: POST /plugins/import (paste JSON), OAuth start/poll.

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
)

// handleImport imports a credential document from any of these shapes:
//   - {"raw_json": {...creds...}, "name": "..."}  (explicit wrapper)
//   - {"json": {...creds...}}
//   - {...creds...}                                  (bare single credential — what the UI pastes)
//   - {"format":"workbuddy-accounts","accounts":[...]} or {"accounts":[...]}  (multi export)
//   - [ {...creds...}, {...} ]                       (array of credentials)
//
// Returns {"imported": N, ...} so the UI can report how many were saved.
func handleImport(body []byte) internal.ManagementResponse {
	var req struct {
		RawJSON  json.RawMessage   `json:"raw_json"`
		JSON     json.RawMessage   `json:"json"`
		Accounts []json.RawMessage `json:"accounts"`
		Name     string            `json:"name"`
	}
	_ = json.Unmarshal(body, &req)

	// Collect the individual credential documents to import.
	var docs []json.RawMessage
	switch {
	case len(req.RawJSON) > 0:
		docs = append(docs, req.RawJSON)
	case len(req.JSON) > 0:
		docs = append(docs, req.JSON)
	case len(req.Accounts) > 0: // multi export {"accounts":[...]}
		docs = append(docs, req.Accounts...)
	default:
		// Bare body: array of creds, or a single credential object.
		trimmed := strings.TrimSpace(string(body))
		if strings.HasPrefix(trimmed, "[") {
			var arr []json.RawMessage
			if json.Unmarshal(body, &arr) != nil {
				return internal.JSONResp(http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid JSON array"})
			}
			docs = append(docs, arr...)
		} else if trimmed != "" && trimmed != "{}" && trimmed != "null" {
			docs = append(docs, json.RawMessage(body))
		}
	}
	if len(docs) == 0 {
		return internal.JSONResp(http.StatusBadRequest, map[string]any{"ok": false, "error": "missing credential (raw_json / json / accounts / bare object)"})
	}

	saved := 0
	receipts := make([]map[string]any, 0, len(docs))
	lastName, lastUID, lastProv := "", "", ""
	for _, raw := range docs {
		// A hub `workbuddy-accounts` export entry puts accessToken/refreshToken/
		// uid/realm at the TOP level; the CPA credential schema the cores parse
		// expects them under `auth`/`account`. Convert first, and save the
		// converted doc (not the hub shape) so later AccountFromEntry parses work.
		raw = normalizeHubAccount(raw)
		prov := internal.ProviderForParse("", raw)
		if prov == "" {
			if len(docs) == 1 {
				return internal.JSONResp(http.StatusBadRequest, map[string]any{"ok": false, "error": "unrecognized credential provider"})
			}
			continue // skip bad entry in a batch
		}
		acc, err := core.Dispatch(prov).ParseCredential(raw)
		if err != nil {
			if len(docs) == 1 {
				return internal.JSONResp(http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			}
			continue
		}
		name := strings.TrimSpace(req.Name)
		if name == "" || len(docs) > 1 {
			name = string(prov) + "-" + internal.SanitizeUID(acc.UID) + ".json"
		} else {
			// Sanitise a caller-supplied filename to prevent path traversal
			// ("../") or directory separators reaching the host auth save.
			name = internal.SanitizeUID(name)
			if !strings.HasSuffix(strings.ToLower(name), ".json") {
				name += ".json"
			}
		}
		receipt, err := hostauth.SaveAuthWithReceipt(name, raw)
		if err != nil {
			if len(docs) == 1 {
				return internal.JSONResp(http.StatusInternalServerError, map[string]any{"ok": false, "error": "save auth failed"})
			}
			continue
		}
		internal.Info.Invalidate(acc)
		saved++
		lastName, lastUID, lastProv = receipt.Name, acc.UID, string(prov)
		receipts = append(receipts, internal.PublishSavedAccount(receipt, acc))
	}
	if saved == 0 {
		return internal.JSONResp(http.StatusBadRequest, map[string]any{"ok": false, "error": "no credential imported"})
	}
	return internal.JSONResp(http.StatusOK, map[string]any{
		"ok": true, "imported": saved, "name": lastName, "uid": lastUID, "provider": lastProv, "receipts": receipts,
	})
}

// normalizeHubAccount converts a hub "workbuddy-accounts" export entry (top-level
// accessToken/refreshToken/domain/realm/uid/nickname/plan) into the CPA credential
// schema the cores parse: {type,provider,auth:{...},account:{...},tier:{...}}.
// Already-CPA documents (which have an `auth` block) are returned unchanged.
func normalizeHubAccount(raw json.RawMessage) json.RawMessage {
	var probe map[string]json.RawMessage
	if json.Unmarshal(raw, &probe) != nil {
		return raw // not a JSON object — leave for upstream error
	}
	if _, hasAuth := probe["auth"]; hasAuth {
		return raw // already CPA-shaped
	}
	var hub struct {
		AccessToken  string `json:"accessToken"`
		RefreshToken string `json:"refreshToken"`
		ExpiresAt    int64  `json:"expiresAt"`
		Domain       string `json:"domain"`
		Realm        string `json:"realm"`
		Platform     string `json:"platform"`
		Product      string `json:"product"`
		UID          string `json:"uid"`
		Nickname     string `json:"nickname"`
		EnterpriseID string `json:"enterpriseId"`
		PackageName  string `json:"packageName"`
		Tier         struct {
			Package string `json:"package"`
			Paid    bool   `json:"paid"`
		} `json:"tier"`
	}
	if json.Unmarshal(raw, &hub) != nil {
		return raw
	}
	// Only convert if it actually looks like a hub entry (top-level token + uid).
	if hub.AccessToken == "" && hub.RefreshToken == "" {
		return raw
	}
	if hub.UID == "" {
		return raw
	}
	// Decide region: explicit realm wins, else infer from domain.
	realm := strings.ToLower(strings.TrimSpace(hub.Realm))
	isCN := realm == "cn" || realm == "workbuddy-cn"
	if realm == "" {
		d := strings.ToLower(hub.Domain)
		isCN = strings.Contains(d, "workbuddy.cn") || strings.Contains(d, "codebuddy.cn")
	}
	prov := "workbuddy"
	if isCN {
		prov = "workbuddy-cn"
	}
	pkg := strings.TrimSpace(firstNonEmptyStr(hub.Tier.Package, hub.PackageName))
	doc := map[string]any{
		"type": prov, "provider": prov, "product": hub.Product,
		"auth": map[string]any{
			"accessToken": hub.AccessToken, "refreshToken": hub.RefreshToken,
			"expiresAt": hub.ExpiresAt, "domain": hub.Domain, "realm": hub.Realm,
			"platform": hub.Platform, "product": hub.Product,
		},
		"account": map[string]any{"uid": hub.UID, "nickname": hub.Nickname, "enterpriseId": hub.EnterpriseID},
		"tier":    map[string]any{"package": pkg, "paid": hub.Tier.Paid},
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return raw
	}
	return out
}

// firstNonEmptyStr returns the first non-empty trimmed string.
func firstNonEmptyStr(vs ...string) string {
	for _, v := range vs {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
