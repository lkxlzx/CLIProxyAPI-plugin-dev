package main

// feature/oauth + import: POST /plugins/import (paste JSON), OAuth start/poll.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
)

type importResult struct {
	OK       bool             `json:"ok"`
	Total    int              `json:"total"`
	Imported int              `json:"imported"`
	Failed   int              `json:"failed"`
	Skipped  int              `json:"skipped"`
	Name     string           `json:"name,omitempty"`
	UID      string           `json:"uid,omitempty"`
	Provider core.Provider    `json:"provider,omitempty"`
	Receipts []map[string]any `json:"receipts"`
	Issues   []string         `json:"issues,omitempty"`
	Error    string           `json:"error,omitempty"`
}

type importTarget struct {
	name       string
	account    *core.Account
	duplicates int
	conflict   bool
}

// Group the whole batch before doing any I/O. Do not let input order decide
// ownership of a filename shared by distinct sanitized/truncated identities.
func planImport(docs []json.RawMessage, name string) []*importTarget {
	targets, _ := planImportWithIssues(docs, name)
	return targets
}

func planImportWithIssues(docs []json.RawMessage, name string) ([]*importTarget, []string) {
	var targets []*importTarget
	var issues []string
	byName := make(map[string]*importTarget)
	for i, raw := range docs {
		raw = normalizeHubAccount(raw)
		if raw == nil {
			issues = append(issues, fmt.Sprintf("第 %d 条账号的分区信息冲突，请检查 provider、realm 和 domain", i+1))
			continue
		}
		prov := internal.ProviderForParse("", raw)
		c := core.Dispatch(prov)
		if c == nil {
			continue
		}
		acc, err := c.ParseCredential(raw)
		if err != nil || acc == nil || acc.Provider != prov || strings.TrimSpace(acc.UID) == "" {
			continue
		}
		// Legacy readers accept refresh-only documents, but both WorkBuddy
		// refresh implementations also need the access token. Reject the row
		// before duplicate grouping or any read/write of the existing account.
		if prov == core.ProviderWBCN || prov == core.ProviderWBIntl {
			access, _ := acc.Opaque["accessToken"].(string)
			if strings.TrimSpace(access) == "" {
				issues = append(issues, fmt.Sprintf("第 %d 条 WorkBuddy 账号缺少 accessToken", i+1))
				continue
			}
		}
		filename := string(prov) + "-" + internal.SanitizeUID(acc.UID) + ".json"
		if len(docs) == 1 && strings.TrimSpace(name) != "" {
			filename = internal.SanitizeUID(name)
			if !strings.HasSuffix(strings.ToLower(filename), ".json") {
				filename += ".json"
			}
		}
		key := internal.CredentialNameKey(filename)
		if prev := byName[key]; prev != nil {
			if prev.account.Provider != prov || prev.account.UID != acc.UID {
				prev.conflict = true
			}
			prev.duplicates++
			continue
		}
		target := &importTarget{name: filename, account: acc}
		byName[key] = target
		targets = append(targets, target)
	}
	return targets, issues
}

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
	result := importResult{Receipts: []map[string]any{}}
	if !json.Valid(body) {
		result.Error = "invalid credential JSON"
		return internal.JSONResp(http.StatusBadRequest, result)
	}
	_ = json.Unmarshal(body, &req)

	// Collect the individual credential documents to import.
	var docs []json.RawMessage
	switch {
	case len(req.RawJSON) > 0:
		docs = append(docs, req.RawJSON)
	case len(req.JSON) > 0:
		docs = append(docs, req.JSON)
	case req.Accounts != nil: // multi export {"accounts":[...]}
		docs = append(docs, req.Accounts...)
	default:
		// Bare body: array of creds, or a single credential object.
		trimmed := strings.TrimSpace(string(body))
		if strings.HasPrefix(trimmed, "[") {
			_ = json.Unmarshal(body, &docs) // already validated above
		} else if trimmed != "" && trimmed != "{}" && trimmed != "null" {
			docs = append(docs, json.RawMessage(body))
		}
	}
	if len(docs) == 0 {
		result.Error = "missing credential (raw_json / json / accounts / bare object)"
		return internal.JSONResp(http.StatusBadRequest, result)
	}

	result.Total = len(docs)
	status := http.StatusBadRequest
	loadTargets := sync.OnceValues(internal.ImportTargets)
	targets, issues := planImportWithIssues(docs, req.Name)
	result.Issues = issues
	for _, target := range targets {
		if target.conflict {
			continue
		}
		result.Skipped += target.duplicates
		listed, lookupErr := loadTargets()
		if lookupErr != nil {
			status = http.StatusInternalServerError
			continue
		}
		acc := target.account
		receipt, err := internal.SaveManagedCredential(target.name, acc, listed[internal.CredentialNameKey(target.name)])
		if err != nil {
			if !errors.Is(err, internal.ErrCredentialConflict) {
				status = http.StatusInternalServerError
			}
			continue
		}
		result.Name, result.UID, result.Provider = target.name, acc.UID, acc.Provider
		result.Receipts = append(result.Receipts, receipt)
	}
	result.Imported = len(result.Receipts)
	result.Failed = result.Total - result.Imported - result.Skipped
	result.OK = result.Imported > 0
	if result.OK {
		status = http.StatusOK
	} else if status == http.StatusInternalServerError {
		result.Error = "save auth failed"
	} else if len(issues) > 0 {
		result.Error = issues[0]
	} else {
		result.Error = "invalid credential or conflicting target"
	}
	return internal.JSONResp(status, result)
}

// normalizeHubAccount converts a hub "workbuddy-accounts" export entry (top-level
// accessToken/refreshToken/domain/realm/uid/nickname/plan) into the CPA credential
// schema the cores parse: {type,provider,auth:{...},account:{...},tier:{...}}.
// Already-CPA documents (which have an `auth` block) are returned unchanged.
// A nil result means the regional signals in a flat entry conflict.
func normalizeHubAccount(raw json.RawMessage) json.RawMessage {
	var probe map[string]json.RawMessage
	if json.Unmarshal(raw, &probe) != nil {
		return raw // not a JSON object — leave for upstream error
	}
	if _, hasAuth := probe["auth"]; hasAuth {
		return raw // already CPA-shaped
	}
	var hub struct {
		Provider      string `json:"provider"`
		OAuthProvider string `json:"oauth_provider"`
		Type          string `json:"type"`
		AccessToken   string `json:"accessToken"`
		RefreshToken  string `json:"refreshToken"`
		ExpiresAt     int64  `json:"expiresAt"`
		Domain        string `json:"domain"`
		Realm         string `json:"realm"`
		Platform      string `json:"platform"`
		Product       string `json:"product"`
		UID           string `json:"uid"`
		Nickname      string `json:"nickname"`
		EnterpriseID  string `json:"enterpriseId"`
		PackageName   string `json:"packageName"`
		Tier          struct {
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
	if internal.ProviderKeyFromStorage(raw) == string(core.ProviderCodeArts) {
		return raw
	}
	prov := hubProvider(hub.Domain, hub.Realm, hub.Provider, hub.OAuthProvider, hub.Type)
	if prov == "" {
		return nil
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

// "workbuddy" is also the product family on CN exports. Only region-specific
// markers can contradict a known domain or another explicit marker.
func hubProvider(domain string, markers ...string) core.Provider {
	var cn, intl bool
	for _, marker := range markers {
		switch strings.ToLower(strings.TrimSpace(marker)) {
		case "cn", "workbuddy-cn":
			cn = true
		case "intl", "international", "workbuddy-intl", "workbuddy-ai":
			intl = true
		}
	}
	domain = strings.TrimSpace(domain)
	if !strings.Contains(domain, "://") && !strings.HasPrefix(domain, "//") {
		domain = "//" + domain
	}
	if u, err := url.Parse(domain); err == nil {
		host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
		matches := func(root string) bool { return host == root || strings.HasSuffix(host, "."+root) }
		cn = cn || host == "copilot.tencent.com" || matches("workbuddy.cn") || matches("codebuddy.cn")
		intl = intl || matches("workbuddy.ai") || matches("codebuddy.ai")
	}
	if cn && intl {
		return ""
	}
	if cn {
		return core.ProviderWBCN
	}
	return core.ProviderWBIntl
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
