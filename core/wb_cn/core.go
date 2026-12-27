package wb_cn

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

// Core implements core.Core for WorkBuddy 国内版.
type Core struct{}

func init() { core.Register(core.ProviderWBCN, Core{}) }

func (Core) Provider() core.Provider { return core.ProviderWBCN }

// ChatEndpoint describes the same outlet as specChat without building a request.
func (Core) ChatEndpoint(acc *core.Account) string {
	product, _ := acc.Opaque["product"].(string)
	base, _ := chatEndpoint(product)
	return base + pathChat
}

// ParseCredential parses a WorkBuddy credential into an Account.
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
		// tier carries the account's plan version (tier.package), written at
		// login/billing. Parsed here so the plan version is available to the
		// feature/UI layers without re-parsing the raw credential.
		Tier struct {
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
		Provider:    core.ProviderWBCN,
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
// the feature/UI-contract layer, minus secret material. The UI decides what to
// render; the core surfaces all of it so new needs never require a core change.
func accountFields(raw []byte) map[string]any {
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		return map[string]any{}
	}
	out := map[string]any{}
	// Copy top-level scalar/simple values (skip secret-bearing subtrees).
	for k, v := range doc {
		if shared.IsSecretField(k) {
			continue
		}
		out[k] = v
	}
	// Lift useful auth metadata (never the tokens themselves).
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

// BuildIdentity derives the per-account stable identity (deterministic, isolated).
func (Core) BuildIdentity(acc *core.Account) (core.Identity, error) {
	hostBase := shared.StableUUID("workbuddy-host") // placeholder seeding; real host base injected via Opaque if present
	if hb, ok := acc.Opaque["hostBase"].(string); ok && hb != "" {
		hostBase = hb
	}
	id := core.Identity{
		UserAgent: desktopUA,
		// provider+uid in the seed → same account stable, cross-account/cross-provider distinct.
		MachineID:   shared.StableUUID(hostBase, "machine", "workbuddy-cn", acc.UID),
		SessionID:   shared.StableUUID(hostBase, "session", "workbuddy-cn", acc.UID),
		DeviceToken: syntheticDeviceToken("workbuddy-cn|" + acc.UID),
	}
	return id, nil
}

// SpecChat builds a chat RequestSpec.
func (c Core) SpecChat(acc *core.Account, body []byte, model string, stream bool) (*engine.RequestSpec, error) {
	return c.specChat(acc, body, model, stream, "")
}

// SpecChatWithSession implements core.SessionAwareCore. sessionID is the Agent
// session identity the host forwards as X-Session-ID. It anchors the product's
// conversation state; each user interaction owns its own trace/parent pair.
func (c Core) SpecChatWithSession(acc *core.Account, body []byte, model string, stream bool, sessionID string) (*engine.RequestSpec, error) {
	return c.specChat(acc, body, model, stream, sessionID)
}

func (c Core) specChat(acc *core.Account, body []byte, model string, stream bool, sessionID string) (*engine.RequestSpec, error) {
	t, err := tokensOf(acc)
	if err != nil {
		return nil, err
	}
	id, _ := (Core{}).BuildIdentity(acc)
	product := t.Product
	chatBody, convID, purpose, err := buildChatBodyWithPurpose(body, model, product, acc.Models)
	if err != nil {
		return nil, err
	}
	// The Agent session is the trace/span key: it outlives one HTTP request,
	// while conversation_id may be absent on translated payloads. convID still
	// becomes the wire X-Conversation-Id, so fall back to it when no session id
	// was forwarded.
	traceKey := strings.TrimSpace(sessionID)
	if traceKey == "" {
		traceKey = convID
	}
	// Each active product owns its lifecycle. IDE purpose was already decided
	// before its body parameter pass; desktop keeps its existing decision path.
	isDesktop := normalizeProduct(product) == prodWorkBuddy
	isIDE := normalizeProduct(product) == prodIDE
	var desktop cnDesktopRequest
	var ide cnIDERequest
	if isIDE {
		ide = cnIDENext(acc, product, sessionID, purpose, chatBody)
		ide.applyBody(chatBody)
	} else if isDesktop {
		desktop = cnDesktopNext(acc, product, sessionID, model, chatBody)
		purpose = desktop.purpose
	} else {
		purpose = wbDesktopPurpose(model)
	}
	if isDesktop {
		desktop.applyBody(chatBody, model, acc.Models)
	} else if !isIDE {
		harness := cnNextHarness(acc, product, traceKey, chatBody)
		topic := strings.EqualFold(purpose, "conversation_topic")
		applyCNHarnessExtraVars(chatBody, harness, product, topic)
	}
	raw, _ := json.Marshal(chatBody)
	// The official desktop client gzips the chat body and sends
	// Content-Encoding: gzip (verified on 24 live /v2/chat/completions calls,
	// 2026-12-08). An uncompressed body is itself a fingerprint difference.
	gz, gerr := gzipBytes(raw)
	if gerr != nil {
		return nil, gerr
	}
	var h http.Header
	if isDesktop {
		h = cnDesktopHeaders(acc, t)
		desktop.applyHeaders(h)
	} else if isIDE {
		h = chatHeaders(acc, t, id, model, convID, traceKey, purpose, ide)
	} else {
		h = chatHeaders(acc, t, id, model, convID, traceKey, purpose)
		cnRecordMessage(acc, product, traceKey, chatBody, h.Get("X-Conversation-Message-Id"))
	}
	h.Set("Content-Encoding", "gzip")
	baseURL, _ := chatEndpoint(product)
	return &engine.RequestSpec{
		Method:    "POST",
		URL:       baseURL + pathChat,
		Headers:   h,
		Body:      gz,
		ProxyURL:  acc.ProxyURL,
		Stream:    stream,
		BucketKey: "workbuddy-cn|" + acc.UID,
		Decoder:   shared.SSEDecoder,
	}, nil
}

// gzipBytes compresses a chat body. The official client gzips every chat POST.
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
	payload := map[string]any{
		"PageNumber": 1, "PageSize": 100, "ProductCode": "p_tcaca", "Status": []int{0, 3},
	}
	body, _ := json.Marshal(payload)
	return &engine.RequestSpec{
		Method: "POST", URL: billingBase + pathBillingUse, Headers: billingHeaders(acc, t),
		Body: body, ProxyURL: acc.ProxyURL, BucketKey: "workbuddy-cn|" + acc.UID,
	}, nil
}

func (Core) SpecAccountInfo(acc *core.Account) (*engine.RequestSpec, error) {
	t, err := tokensOf(acc)
	if err != nil {
		return nil, err
	}
	if normalizeProduct(t.Product) == prodWorkBuddy {
		return creditsSpec(acc, t, creditsSummaryPath, nil, nil), nil
	}
	return (Core{}).SpecCredits(acc)
}

func (Core) SpecModels(acc *core.Account) (*engine.RequestSpec, error) {
	t, err := tokensOf(acc)
	if err != nil {
		return nil, err
	}
	base, h := realmBaseURL, configHeaders(t, acc.UID)
	if normalizeProduct(t.Product) == prodWorkBuddy {
		base, h = wbDesktopAPIBase(t), wbDesktopConfigHeaders(acc, t)
	}
	return &engine.RequestSpec{
		Method: "GET", URL: base + pathConfig, Headers: h,
		ProxyURL: acc.ProxyURL, BucketKey: "workbuddy-cn|" + acc.UID,
	}, nil
}

// ParseCredits parses billing get-user-resource into CreditSnapshot.
func (Core) ParseCredits(raw []byte) (*core.CreditSnapshot, error) {
	return parseBillingCredits(raw)
}

// ParseAccountInfo parses billing into AccountInfo (credits + package).
func (Core) ParseAccountInfo(raw []byte) (*core.AccountInfo, error) {
	var envelope struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, err
	}
	if _, hasPackages := envelope.Data["Packages"]; hasPackages || envelope.Data["CreditGroups"] != nil {
		summary, err := parseResourceSummary(raw)
		if err != nil {
			return nil, err
		}
		snap := &core.CreditSnapshot{Unit: "credit", Updated: shared.NowCSTString()}
		applySummary(snap, summary)
		snap.Finalize()
		return &core.AccountInfo{
			Domain: chatXDomain, Platform: "WorkBuddy", Credits: snap,
			Package: snap.PlanName, PlanPaid: snap.PlanPaid,
		}, nil
	}
	snap, err := parseBillingCredits(raw)
	if err != nil {
		return nil, err
	}
	return &core.AccountInfo{Domain: realmDomain, Platform: "WorkBuddy", Credits: snap}, nil
}

// ParseModels parses /v3/config into model list.
func (Core) ParseModels(raw []byte) ([]core.ModelInfo, error) {
	return parseRemoteConfig(raw)
}

// RefreshToken exchanges the refresh token for a new access token and updates
// acc.Opaque + acc.Raw so the caller can persist the rotated credential. The
// refresh endpoint is served by the account's own domain host, EXCEPT
// www.codebuddy.cn which is served by copilot.tencent.com.
func (Core) RefreshToken(acc *core.Account) error {
	t, err := tokensOf(acc)
	if err != nil {
		return err
	}
	if t.RefreshToken == "" {
		return fmt.Errorf("no refresh token")
	}
	var h http.Header
	base := refreshBase(acc, t)
	if normalizeProduct(t.Product) == prodWorkBuddy {
		h = wbDesktopRefreshHeaders(acc, t)
		base = wbDesktopAPIBase(t)
	} else {
		id, _ := (Core{}).BuildIdentity(acc)
		h = chatHeaders(acc, t, id, "", "", "", "")
		h.Set("X-Refresh-Token", t.RefreshToken)
		h.Set("X-Auth-Refresh-Source", "plugin")
		h.Set("X-CodeBuddy-Request", "1")
		h.Set("Accept-Language", acceptLanguage)
	}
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
			ExpiresIn    int64  `json:"expiresIn"` // seconds until access token expiry
			ExpiresAt    int64  `json:"expiresAt"` // some responses use absolute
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
		exp = jwtExpiry(env.Data.AccessToken) // fall back to the JWT exp claim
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
// advertised expiry. WB tokens are long-lived (JWT exp ~ hours), so a 10-minute
// lead avoids a request ever riding an expired token while keeping refresh
// traffic negligible.
const wbRefreshLead = 10 * time.Minute

// tokenExpiry resolves the access token's absolute expiry. The credential's
// auth.expiresAt is authoritative when present; otherwise the JWT exp claim is
// decoded. Returns ok=false when neither is available.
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
// lead window. Implements core.RefreshableCredential: without this the executor's
// `c.(core.RefreshableCredential)` assertion failed for WB and RefreshToken was
// only ever reachable from a manual renew.
//
// Unknown expiry deliberately reports false: forcing a refresh whenever the exp
// cannot be parsed would hammer the refresh endpoint on every request. The host's
// 401 retry path (auth.refresh) still refreshes unconditionally as a backstop.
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
		// Keep the redundant top-level expiresAt in sync (some viewers/UI read the
		// top-level field; leaving it stale made the validity column show the old
		// token expiry even after a successful refresh).
		doc["expiresAt"] = v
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
