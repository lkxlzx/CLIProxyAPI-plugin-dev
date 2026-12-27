package wb_intl

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// Core implements core.Core for WorkBuddy 国际版.
type Core struct{}

func init() { core.Register(core.ProviderWBIntl, Core{}) }

func (Core) Provider() core.Provider { return core.ProviderWBIntl }

// ChatEndpoint describes the same outlet as specChat without building a request.
func (Core) ChatEndpoint(acc *core.Account) string {
	product, _ := acc.Opaque["product"].(string)
	base, _ := chatEndpoint(product)
	return base + pathChat
}

func (Core) ParseCredential(raw []byte) (*core.Account, error) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil, fmt.Errorf("empty credential")
	}
	var doc struct {
		Type     string     `json:"type"`
		Provider string     `json:"provider"`
		Product  string     `json:"product"`
		Auth     credTokens `json:"auth"`
		Account  struct {
			UID          string `json:"uid"`
			EnterpriseID string `json:"enterpriseId"`
			Nickname     string `json:"nickname"`
		} `json:"account"`
		Label string `json:"label"`
		Tier  struct {
			Package string `json:"package"`
			Paid    bool   `json:"paid"`
			Trial   int    `json:"trial"`
		} `json:"tier"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("credential parse: %w", err)
	}
	if doc.Auth.AccessToken == "" && doc.Auth.RefreshToken == "" {
		return nil, fmt.Errorf("missing accessToken")
	}
	doc.Auth.EnterpriseID = doc.Account.EnterpriseID
	opaque := map[string]any{}
	b, _ := json.Marshal(doc.Auth)
	_ = json.Unmarshal(b, &opaque)
	opaque["enterpriseId"] = doc.Account.EnterpriseID
	fields := accountFields(raw)
	// Chat routing uses auth.product even when the top-level copy is stale.
	fields["product"] = normalizeProduct(doc.Auth.Product)
	return &core.Account{
		Provider:    core.ProviderWBIntl,
		UID:         doc.Account.UID,
		Nickname:    firstNonEmpty(doc.Account.Nickname, doc.Account.UID),
		Domain:      firstNonEmpty(doc.Auth.Domain, realmDomain),
		PackageName: strings.TrimSpace(doc.Tier.Package),
		PlanPaid:    doc.Tier.Paid,
		PlanTrial:   doc.Tier.Trial != 0,
		Raw:         raw,
		Opaque:      opaque,
		Fields:      fields,
	}, nil
}

// accountFields exposes every account-level attribute the credential carries to
// the feature/UI-contract layer, minus secret material.
func accountFields(raw []byte) map[string]any {
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		return map[string]any{}
	}
	out := map[string]any{}
	for k, v := range doc {
		if shared.IsSecretField(k) {
			continue
		}
		out[k] = v
	}
	if auth, ok := doc["auth"].(map[string]any); ok {
		meta := map[string]any{}
		for _, k := range []string{"domain", "realm", "platform", "product", "expiresAt"} {
			if v, ok := auth[k]; ok {
				meta[k] = v
			}
		}
		if len(meta) > 0 {
			out["auth_meta"] = meta
		}
	}
	return out
}

func tokensOf(acc *core.Account) (credTokens, error) {
	var t credTokens
	b, _ := json.Marshal(acc.Opaque)
	if err := json.Unmarshal(b, &t); err != nil {
		return t, err
	}
	if e, ok := acc.Opaque["enterpriseId"].(string); ok {
		t.EnterpriseID = e
	}
	if t.AccessToken == "" {
		return t, fmt.Errorf("workbuddy accessToken missing")
	}
	return t, nil
}

// BuildIdentity derives per-account stable identity; chat headers add the
// imported or deterministic device-token envelope when INTL sends it.
func (Core) BuildIdentity(acc *core.Account) (core.Identity, error) {
	var t credTokens
	b, _ := json.Marshal(acc.Opaque)
	_ = json.Unmarshal(b, &t)
	hostBase := shared.StableUUID("workbuddy-host")
	if hb, ok := acc.Opaque["hostBase"].(string); ok && hb != "" {
		hostBase = hb
	}
	return core.Identity{
		UserAgent:   desktopUA,
		MachineID:   shared.StableUUID(hostBase, "machine", "workbuddy", acc.UID),
		SessionID:   shared.StableUUID(hostBase, "session", "workbuddy", acc.UID),
		DeviceToken: wbDeviceToken(acc, t),
	}, nil
}

func (c Core) SpecChat(acc *core.Account, body []byte, model string, stream bool) (*engine.RequestSpec, error) {
	return c.specChat(acc, body, model, stream, "")
}

func (c Core) SpecChatWithSession(acc *core.Account, body []byte, model string, stream bool, sessionID string) (*engine.RequestSpec, error) {
	return c.specChat(acc, body, model, stream, sessionID)
}

func (Core) specChat(acc *core.Account, body []byte, model string, stream bool, sessionID string) (*engine.RequestSpec, error) {
	t, err := tokensOf(acc)
	if err != nil {
		return nil, err
	}
	id, _ := (Core{}).BuildIdentity(acc)
	product := t.Product
	chatBody, convID, err := buildChatBodyWithModels(body, model, product, acc.Models)
	if err != nil {
		return nil, err
	}
	var h http.Header
	if normalizeProduct(product) == prodIDE {
		h = chatHeaders(acc, t, id, model, convID)
	} else {
		purpose := intlDesktopPurpose(chatBody)
		interaction := intlChatInteraction(acc, product, body, sessionID, purpose)
		// harnessMetadata must be part of the body before compression, and it
		// carries this interaction's stepIndex/contextWindowId/previous id.
		applyHarnessExtraVars(chatBody, interaction, purpose)
		// growthEvent rides along only on the first request of a new user turn.
		applyGrowthEvent(chatBody, interaction, purpose, model, acc.Models)
		h = chatHeadersWithContext(acc, t, id, model, interaction.conversationID, purpose, interaction)
		// Remember this request's message id so the next continuation can echo it
		// as harnessMetadata.previous.conversationMessageId.
		intlRecordMessage(acc, product, body, sessionID, purpose, h.Get("X-Conversation-Message-ID"))
	}
	h.Set("Content-Encoding", "gzip")
	raw, _ := json.Marshal(chatBody)
	gz, gerr := gzipBytes(raw)
	if gerr != nil {
		return nil, gerr
	}
	baseURL, _ := chatEndpoint(product)
	return &engine.RequestSpec{
		Method: "POST", URL: baseURL + pathChat, Headers: h,
		Body: gz, ProxyURL: acc.ProxyURL, Stream: stream,
		BucketKey: "workbuddy|" + acc.UID, Decoder: shared.SSEDecoder,
	}, nil
}

// gzipBytes compresses a chat body (the official client gzips every chat POST).
func gzipBytes(data []byte) ([]byte, error) {
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write(data); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (Core) SpecCredits(acc *core.Account) (*engine.RequestSpec, error) {
	t, err := tokensOf(acc)
	if err != nil {
		return nil, err
	}
	return summaryCreditsSpec(acc, t), nil
}

func (Core) SpecAccountInfo(acc *core.Account) (*engine.RequestSpec, error) {
	return (Core{}).SpecCredits(acc)
}

func (Core) SpecModels(acc *core.Account) (*engine.RequestSpec, error) {
	t, err := tokensOf(acc)
	if err != nil {
		return nil, err
	}
	return &engine.RequestSpec{
		Method: "GET", URL: realmBaseURL + pathConfig, Headers: configHeaders(acc, t),
		ProxyURL: acc.ProxyURL, BucketKey: "workbuddy|" + acc.UID,
	}, nil
}

func (Core) ParseCredits(raw []byte) (*core.CreditSnapshot, error) { return parseSummaryCredits(raw) }

func (Core) ParseAccountInfo(raw []byte) (*core.AccountInfo, error) {
	snap, err := parseSummaryCredits(raw)
	if err != nil {
		return nil, err
	}
	return &core.AccountInfo{
		Domain: realmDomain, Platform: "WorkBuddy", Credits: snap,
		Package: snap.PlanName, PlanPaid: snap.PlanPaid,
	}, nil
}

func (Core) ParseModels(raw []byte) ([]core.ModelInfo, error) { return parseRemoteConfig(raw) }

// RefreshToken exchanges the refresh token for a new access token and updates
// acc.Opaque + acc.Raw so the caller can persist the rotated credential. The
// refresh endpoint is served by the account's own domain host. EXCEPT
// www.codebuddy.cn which is served by copilot.tencent.com.
func (Core) RefreshToken(acc *core.Account) error {
	t, err := tokensOf(acc)
	if err != nil {
		return err
	}
	if t.RefreshToken == "" {
		return fmt.Errorf("no refresh token")
	}
	h := refreshHeaders(acc, t)

	base := refreshBase(acc, t)
	req, err := http.NewRequest("POST", base+pathAuthRefresh, strings.NewReader("{}"))
	if err != nil {
		return err
	}
	for k, vs := range h {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	client := &http.Client{Timeout: 30 * time.Second}
	if acc.ProxyURL != "" {
		if u, perr := url.Parse(acc.ProxyURL); perr == nil {
			client.Transport = &http.Transport{Proxy: http.ProxyURL(u)}
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("refresh request: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		return fmt.Errorf("refresh rejected (HTTP %d): %s", resp.StatusCode, shared.Truncate(shared.RedactSecrets(string(raw)), 160))
	}
	// Refresh answers {code,msg,data:{accessToken,refreshToken,expiresAt,domain}}
	// (data possibly nested one level).
	var env struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			AccessToken  string `json:"accessToken"`
			RefreshToken string `json:"refreshToken"`
			ExpiresIn    int64  `json:"expiresIn"`
			ExpiresAt    int64  `json:"expiresAt"`
			Domain       string `json:"domain"`
			TokenType    string `json:"tokenType"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("refresh decode: %w", err)
	}
	if strings.TrimSpace(env.Data.AccessToken) == "" {
		return fmt.Errorf("refresh: no accessToken (code=%d msg=%s)", env.Code, env.Msg)
	}
	// Update tokens in the opaque map + Raw doc.
	acc.Opaque["accessToken"] = env.Data.AccessToken
	if env.Data.RefreshToken != "" {
		acc.Opaque["refreshToken"] = env.Data.RefreshToken
	}
	exp := env.Data.ExpiresAt
	if exp == 0 && env.Data.ExpiresIn > 0 {
		exp = time.Now().Unix() + env.Data.ExpiresIn
	}
	if exp == 0 {
		exp = jwtExpiry(env.Data.AccessToken)
	}
	if exp > 0 {
		acc.Opaque["expiresAt"] = float64(exp)
	}
	if env.Data.Domain != "" {
		acc.Opaque["domain"] = env.Data.Domain
		acc.Domain = env.Data.Domain
	}
	return rebuildRaw(acc)
}

// wbRefreshLead is how early a WorkBuddy access token is refreshed before its
// advertised expiry (mirrors the CN core).
const wbRefreshLead = 10 * time.Minute

// tokenExpiry resolves the access token's absolute expiry (auth.expiresAt, else
// the JWT exp claim).
func tokenExpiry(acc *core.Account) (time.Time, bool) {
	if acc == nil {
		return time.Time{}, false
	}
	if v, ok := acc.Opaque["expiresAt"]; ok {
		switch n := v.(type) {
		case float64:
			if n > 0 {
				return time.Unix(int64(n), 0), true
			}
		case int64:
			if n > 0 {
				return time.Unix(n, 0), true
			}
		case int:
			if n > 0 {
				return time.Unix(int64(n), 0), true
			}
		}
	}
	if t, err := tokensOf(acc); err == nil {
		if exp := jwtExpiry(t.AccessToken); exp > 0 {
			return time.Unix(exp, 0), true
		}
	}
	return time.Time{}, false
}

// ExpiresSoon reports whether the access token is expired or inside the refresh
// lead window. Implements core.RefreshableCredential so the executor's proactive
// refresh actually reaches this core. Unknown expiry reports false (never force
// a refresh on every request); the host 401 retry still refreshes as a backstop.
func (Core) ExpiresSoon(acc *core.Account) bool {
	exp, ok := tokenExpiry(acc)
	if !ok {
		return false
	}
	return time.Until(exp) < wbRefreshLead
}

// NextRefreshAfter is the host scheduling hint (exp - lead).
func (Core) NextRefreshAfter(acc *core.Account) time.Time {
	if exp, ok := tokenExpiry(acc); ok {
		return exp.Add(-wbRefreshLead)
	}
	return time.Time{}
}

// refreshBase resolves the host serving the refresh endpoint.
func refreshBase(acc *core.Account, t credTokens) string {
	domain := strings.TrimSpace(firstNonEmpty(t.Domain, acc.Domain))
	domain = strings.TrimPrefix(strings.TrimPrefix(domain, "https://"), "http://")
	if domain == "" || strings.EqualFold(domain, "www.codebuddy.cn") {
		return realmBaseURL // copilot.tencent.com serves codebuddy.cn refresh
	}
	return "https://" + domain
}

// rebuildRaw re-marshals the credential document into acc.Raw, reflecting the
// updated auth tokens so the host persists the rotated credential.
func rebuildRaw(acc *core.Account) error {
	var doc map[string]any
	if err := json.Unmarshal(acc.Raw, &doc); err != nil {
		return err
	}
	auth, _ := doc["auth"].(map[string]any)
	if auth == nil {
		auth = map[string]any{}
		doc["auth"] = auth
	}
	auth["accessToken"] = acc.Opaque["accessToken"]
	if v, ok := acc.Opaque["refreshToken"]; ok {
		auth["refreshToken"] = v
	}
	if v, ok := acc.Opaque["expiresAt"]; ok {
		auth["expiresAt"] = v
	}
	if v, ok := acc.Opaque["domain"]; ok {
		auth["domain"] = v
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	acc.Raw = out
	return nil
}

// jwtExpiry extracts the exp (unix seconds) claim from a JWT access token.
func jwtExpiry(tok string) int64 {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return 0
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return 0
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if json.Unmarshal(payload, &claims) != nil {
		return 0
	}
	return claims.Exp
}
