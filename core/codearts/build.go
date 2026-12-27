package codearts

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// buildChatBody converts a chat-completions payload into CodeArts /api/v2/chat/
// completions body and returns (body, chatID). uid namespaces the derived
// chat_id so two accounts with the same first prompt don't collide on the
// upstream concurrent-session cap / prompt cache (V3 #7).
func buildChatBody(payload []byte, model, uid string, models []core.ModelInfo) (map[string]any, string, error) {
	var in map[string]any
	if len(payload) > 0 {
		if err := json.Unmarshal(payload, &in); err != nil {
			return nil, "", fmt.Errorf("request body must be JSON object: %w", err)
		}
	} else {
		in = map[string]any{}
	}
	allowed := map[string]bool{
		"model": true, "messages": true, "temperature": true, "top_p": true,
		"max_tokens": true, "max_completion_tokens": true, "reasoning_effort": true,
		"tools": true, "tool_choice": true, "stop": true, "frequency_penalty": true,
		"presence_penalty": true, "seed": true, "response_format": true, "top_k": true,
		"parallel_tool_calls": true,
	}
	body := map[string]any{}
	for k, v := range in {
		if allowed[k] {
			body[k] = v
		}
	}
	if strings.TrimSpace(model) == "" {
		model = shared.Str(in["model"])
	}
	if model == "" {
		model = "GLM-5.2"
	}
	body["model"] = model
	applyReasoningEffort(body, in)
	msgsRaw, _ := in["messages"].([]any)
	if len(msgsRaw) == 0 {
		return nil, "", fmt.Errorf("messages is empty")
	}
	// Normalize roles/content (developer→system, array→string), tools, and orphan
	// tool calls so bodies translated from OpenAI Chat / Responses / Anthropic all
	// reach CodeArts in the exact shape it accepts. Without this the upstream
	// rejects Responses-shaped requests with "The request param is invalid".
	msgs := normalizeMessages(msgsRaw)
	if len(msgs) == 0 {
		return nil, "", fmt.Errorf("messages is empty after normalization")
	}
	body["messages"] = msgs
	normalizeToolDeclarations(body)
	normalizeStop(body)
	if mc, ok := body["max_completion_tokens"]; ok && mc != nil {
		if _, has := body["max_tokens"]; !has || body["max_tokens"] == nil {
			body["max_tokens"] = mc
			delete(body, "max_completion_tokens")
		}
	}
	// Clamp the output-token request to the model's real advertised limit from
	// the discovered catalogue (never hardcode per model).
	clampOutputTokens(body, models)
	chatID := deriveChatID(msgs, uid)
	body["chat_id"] = chatID
	body["prompt_cache_key"] = chatID
	body["stream"] = true
	body["tool_stream"] = true
	return body, chatID, nil
}

// deriveChatID namespaces the hash with the account uid so two accounts asking
// the same first question don't share a chat_id (upstream concurrent-session
// limit TM.00001041 / prompt-cache bleed). Root V2 used a content-only hash —
// the uid namespace is the fix for cross-account collision.
func deriveChatID(msgs []any, uid string) string {
	seed := "codearts|" + strings.TrimSpace(uid) + "|"
	for _, it := range msgs {
		m, ok := it.(map[string]any)
		if !ok || shared.Str(m["role"]) != "user" {
			continue
		}
		if text, ok := m["content"].(string); ok && text != "" {
			return shared.Sha256Hex([]byte(seed + text))[:32]
		}
		if parts, ok := m["content"].([]any); ok {
			for _, p := range parts {
				if pm, ok := p.(map[string]any); ok {
					if t := shared.Str(pm["text"]); t != "" {
						return shared.Sha256Hex([]byte(seed + t))[:32]
					}
				}
			}
		}
	}
	return shared.RandomHex(16)
}

// creditMetric is one credit row from the package statistics endpoint.
type creditMetric struct {
	ConfirmedZero bool    `json:"-"`
	Amount        float64 `json:"amount"`
	Used          float64 `json:"used"`
	Remain        float64 `json:"remain"`
	Expiring      float64 `json:"expiring"`
	// EndDate is the per-bucket expiry when the gateway includes it; the
	// top-level end_date is often null while metric rows still carry their own.
	EndDate string `json:"end_date,omitempty"`
}

type packageInfo struct {
	PackageName string
	EndDate     string
	Credits     map[string]*creditMetric
	Models      []core.ModelInfo
}

func parsePackageInfo(raw []byte) (*packageInfo, error) {
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, err
	}
	pkg, _ := data["package"].(map[string]any)
	metrics, _ := data["metrics"].([]any)
	info := &packageInfo{
		PackageName: shared.FirstNonEmpty(shared.Str(pkg["package_name_cn"]), shared.Str(pkg["package_name_en"])),
		EndDate:     shared.Str(data["end_date"]),
		Credits: map[string]*creditMetric{
			"total":     creditByName(metrics, "usageTotalPackageCredit"),
			"basic":     creditByName(metrics, "usageBasicPackageCredit"),
			"on_demand": creditByName(metrics, "usageOnDemandPackageCredit"),
			"bonus":     creditByName(metrics, "usageBonusPackageCredit"),
		},
	}
	if mm, ok := data["model_metrics"].([]any); ok {
		for _, it := range mm {
			m, _ := it.(map[string]any)
			id := shared.Str(m["model_id"])
			if id == "" {
				continue
			}
			info.Models = append(info.Models, core.ModelInfo{
				ID: id, Name: shared.FirstNonEmpty(shared.Str(m["model_name"]), id),
				Description: shared.Str(m["model_desc"]),
			})
		}
	}
	return info, nil
}

func (p *packageInfo) modelInfos() []core.ModelInfo { return p.Models }

func creditByName(metrics []any, name string) *creditMetric {
	for _, it := range metrics {
		m, ok := it.(map[string]any)
		if !ok || shared.Str(m["name"]) != name {
			continue
		}
		amount, amountOK := creditValue(m["package_credit_amount"])
		used, usedOK := creditValue(m["package_credit_used"])
		remain, remainOK := creditValue(m["package_credit_remain"])
		expiring, _ := creditValue(m["package_credit_expiring_amount"])
		return &creditMetric{
			ConfirmedZero: amountOK && usedOK && remainOK && amount == 0 && used == 0 && remain == 0,
			Amount:        amount, Used: used, Remain: remain, Expiring: expiring,
			EndDate: shared.Str(m["end_date"]),
		}
	}
	return nil
}

// A missing or malformed metric also converts to 0 through shared.ToFloat.
// Only explicit numeric zeroes can confirm an otherwise empty balance.
func creditValue(raw any) (float64, bool) {
	switch v := raw.(type) {
	case float64:
		return v, true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			return f, true
		}
	}
	return 0, false
}

// parseEndDate parses a CodeArts end-date in any of the accepted shapes. Returns
// the parsed time and whether it parsed at all (0,false on failure).
func parseEndDate(endDate string) (time.Time, bool) {
	t := strings.TrimSpace(endDate)
	if t == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{"2006-01-02", time.RFC3339, "2006-01-02 15:04:05"} {
		if d, err := time.ParseInLocation(layout, t, shared.CSTLoc); err == nil {
			if layout == "2006-01-02" {
				d = d.Add(24*time.Hour - time.Second) // date-only → end of day
			}
			return d, true
		}
	}
	// Bare unix timestamp (s or ms).
	if f, err := strconv.ParseFloat(t, 64); err == nil && f > 0 {
		if int64(f) > 1_000_000_000_000 {
			return time.UnixMilli(int64(f)), true
		}
		return time.Unix(int64(f), 0), true
	}
	return time.Time{}, false
}

// daysUntil returns the CALENDAR day distance to endDate (0=today, 1=tomorrow,
// negative=already past). See shared.CalendarDaysUntil.
func daysUntil(endDate string) int {
	if d, ok := parseEndDate(endDate); ok {
		return shared.CalendarDaysUntil(d)
	}
	return 0
}

// RefreshToken exchanges refresh_token for new STS tokens. Mutates acc.Opaque.
func (Core) RefreshToken(acc *core.Account) error {
	t, err := tokensOf(acc)
	if err != nil {
		return err
	}
	if t.RefreshToken == "" || t.DPoPPrivateKey == nil {
		return fmt.Errorf("no refresh_token / dpop key")
	}
	form := url.Values{}
	form.Set("client_id", firstNonEmpty(t.ClientID, clientID))
	form.Set("code_verifier", t.CodeVerifier)
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", t.RefreshToken)
	fullURL := stsHost + epOAuthTokens
	proof, err := dpopProof(*t.DPoPPrivateKey, fullURL)
	if err != nil {
		return err
	}
	req, _ := http.NewRequest("POST", fullURL, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("DPoP", proof)
	// Use a bounded client that honours the account's egress proxy — the default
	// client has no timeout (refresh could hang forever holding the per-auth lock)
	// and ignores ProxyURL (proxy-configured accounts would fail).
	client := &http.Client{Timeout: 30 * time.Second}
	if acc.ProxyURL != "" {
		if u, perr := url.Parse(acc.ProxyURL); perr == nil {
			client.Transport = &http.Transport{Proxy: http.ProxyURL(u)}
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		// Include a redacted excerpt of the upstream body: OAuth error codes
		// (invalid_grant / expiredRefreshToken / invalidDPoPHeader / token used)
		// are what tell a refresh failure apart from a transport hiccup, and the
		// host logs the error string via internal.RefreshCredentialLocked.
		return fmt.Errorf("refresh rejected HTTP %d: %s", resp.StatusCode, shared.Truncate(shared.RedactSecrets(string(raw)), 200))
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return err
	}
	// Accept both the modern `credentials` object and the legacy `credential`
	// object ({access, secret, securitytoken, expires_at}). Token responses have
	// used both shapes across gateway versions; reading only `credentials` made
	// a valid rotation surface as "no security_token" and left the account on
	// an expired STS until check-in failed with APIG.0301.
	creds, _ := payload["credentials"].(map[string]any)
	if shared.Str(creds["security_token"]) == "" {
		if legacy, ok := payload["credential"].(map[string]any); ok && shared.Str(legacy["securitytoken"]) != "" {
			creds = map[string]any{
				"access_key_id":     legacy["access"],
				"secret_access_key": legacy["secret"],
				"security_token":    legacy["securitytoken"],
				"expiration":        legacy["expires_at"],
			}
		}
	}
	nt := credTokens{
		AccessKeyID: shared.Str(creds["access_key_id"]), SecretAccessKey: shared.Str(creds["secret_access_key"]),
		SecurityToken: shared.Str(creds["security_token"]), Expiration: shared.Str(creds["expiration"]),
		RefreshToken: firstNonEmpty(shared.Str(payload["refresh_token"]), t.RefreshToken),
		CodeVerifier: t.CodeVerifier, ClientID: t.ClientID, DPoPPrivateKey: t.DPoPPrivateKey,
		UpdatedAt: time.Now().Unix(),
	}
	// Record refresh_token's own expiry (the credential's real validity window).
	nt.RefreshExpiresAt = refreshTokenExpiry(nt.RefreshToken)
	if nt.RefreshExpiresAt == 0 {
		nt.RefreshExpiresAt = t.RefreshExpiresAt
	}
	if nt.SecurityToken == "" {
		return fmt.Errorf("refresh: no security_token")
	}
	b, _ := json.Marshal(nt)
	acc.Opaque = map[string]any{}
	_ = json.Unmarshal(b, &acc.Opaque)
	// Persist the rotated STS creds AND the new refresh_token into acc.Raw so the
	// caller saves them. CA refresh tokens are single-use: if the rotated one is
	// not written back, the next refresh reuses a spent token and always fails.
	return rebuildRawCA(acc)
}

// rebuildRawCA re-marshals the credential document into acc.Raw with the
// refreshed STS tokens / refresh_token so the host persists them.
func rebuildRawCA(acc *core.Account) error {
	var doc map[string]any
	if err := json.Unmarshal(acc.Raw, &doc); err != nil {
		return err
	}
	auth, _ := doc["auth"].(map[string]any)
	if auth == nil {
		auth = map[string]any{}
		doc["auth"] = auth
	}
	for k, v := range acc.Opaque {
		auth[k] = v
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	acc.Raw = out
	return nil
}
