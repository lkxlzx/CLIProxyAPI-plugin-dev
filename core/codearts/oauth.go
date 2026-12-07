package codearts

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
)

// oauthSession holds one in-flight CodeArts OAuth login.
type oauthSession struct {
	verifier  string
	jwk       ecJWK
	ticketID  string
	secret    string
	state     string // the state token this login was started with (callback check)
	port      int
	expiresAt time.Time

	mu   sync.Mutex
	code string
	srv  *http.Server
}

// caOAuthClient bounds OAuth/login network calls (no DefaultClient hang).
var caOAuthClient = &http.Client{Timeout: 30 * time.Second}

// setCode records the authorization code once. Returns false if a code was
// already captured (one-shot consumption — a second /oauth/callback hit with a
// forged code must not overwrite the legitimate one). V3 #9.
func (s *oauthSession) setCode(c string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.code != "" {
		return false // already captured; reject re-injection
	}
	s.code = c
	return true
}
func (s *oauthSession) getCode() string  { s.mu.Lock(); defer s.mu.Unlock(); return s.code }
func (s *oauthSession) stop() {
	s.mu.Lock()
	srv := s.srv
	s.srv = nil
	s.mu.Unlock()
	if srv != nil {
		_ = srv.Close()
	}
}

var (
	oauthMu       sync.Mutex
	oauthSessions = map[string]*oauthSession{}
	// completedLogins bridges the gap after a successful login: the session is
	// stopped/deleted on success, so a concurrent/next 2s poll would otherwise
	// see "unknown state" and surface a false failure though the account was saved.
	completedLogins = map[string]completedLogin{}
)

type completedLogin struct {
	result *core.OAuthResult
	at     time.Time
}

// StartOAuth builds the Huawei authorize URL and starts a local callback server.
func (Core) StartOAuth(metadata map[string]any) (*core.OAuthStart, error) {
	port := 8788
	if metadata != nil {
		if p, ok := metadata["port"].(float64); ok && p > 0 {
			port = int(p)
		}
	}
	verifier, challenge, err := pkcePair()
	if err != nil {
		return nil, err
	}
	key, err := generateKeyPair()
	if err != nil {
		return nil, err
	}
	jwk := jwkFromKey(key)
	ticketID := randomHex(16)
	secret := randomHex(16)
	state := randomHex(8)

	q := url.Values{}
	q.Set("theme", "2")
	q.Set("locale", "zh-cn")
	q.Set("uri_scheme", clientID)
	q.Set("client_id", clientID)
	q.Set("port", fmt.Sprintf("%d", port))
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "SHA-256")
	q.Set("ticket_id", ticketID)
	q.Set("state", state) // echoed back on the callback when the portal supports it
	q.Set("plugin-name", pluginIdent)
	q.Set("plugin-version", pluginVer)
	authURL := portalHost + "/authorize?" + q.Encode()

	sess := &oauthSession{verifier: verifier, jwk: jwk, ticketID: ticketID, secret: secret, state: state, port: port, expiresAt: time.Now().Add(5 * time.Minute)}
	if err := startCallback(sess); err != nil {
		// Non-fatal: manual paste still works.
		_ = err
	}
	oauthMu.Lock()
	oauthSessions[state] = sess
	oauthMu.Unlock()
	// Auto-clean this login (local callback server + port 8788) after its TTL so
	// an ABANDONED login (user never polls) doesn't leave a zombie http.Server
	// holding the callback port — which would make every subsequent CA login fail
	// with "address already in use".
	time.AfterFunc(5*time.Minute+5*time.Second, func() {
		oauthMu.Lock()
		cur, ok := oauthSessions[state]
		oauthMu.Unlock()
		if ok && cur == sess {
			sess.stop()
			oauthMu.Lock()
			delete(oauthSessions, state)
			oauthMu.Unlock()
		}
	})
	return &core.OAuthStart{URL: authURL, State: state}, nil
}

func startCallback(s *oauthSession) error {
	mux := http.NewServeMux()
	// Strict path: ONLY /oauth/callback accepts a code. The "/" catch-all handler
	// is removed so any local process hitting 127.0.0.1:port/<other-path> can't
	// inject a forged code (CSRF-style injection). V3 #9.
	mux.HandleFunc(redirectPath, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != redirectPath {
			http.NotFound(w, r)
			return
		}
		code := r.URL.Query().Get("code")
		if code == "" {
			_, _ = w.Write([]byte(`<h2>授权未完成</h2>`))
			return
		}
		// Verify the callback state matches THIS login when the provider echoes
		// one. A local process probing the loopback port could otherwise feed a
		// code belonging to a different/forged flow; the one-shot lock only stops
		// overwriting a legit code that already arrived, not a first-in forgery.
		if got := r.URL.Query().Get("state"); got != "" && s.state != "" && got != s.state {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<h2>授权校验失败（state 不匹配）</h2>`))
			return
		}
		// One-shot consumption: the FIRST code wins; a later forged code is rejected
		// instead of overwriting the legitimate login.
		if !s.setCode(code) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<h2>授权已提交，请勿重复操作</h2>`))
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<h2>CodeArts 授权成功</h2><p>请返回控制台。</p>`))
	})
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", s.port))
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	s.mu.Lock()
	s.srv = srv
	s.mu.Unlock()
	go func() { _ = srv.Serve(ln) }()
	return nil
}

// PollOAuth completes a CodeArts login. Two paths (mirrors V2):
//  1. a captured/pasted authorization code → exchange at STS;
//  2. otherwise poll the login ticket: the Huawei portal completes the
//     authorization server-side and the snap gateway records the STS token
//     behind the ticket. This is the primary path — exchanging the raw code
//     directly is frequently rejected ("invalid authorization code").
func (Core) PollOAuth(state string, metadata map[string]any) (*core.OAuthResult, error) {
	oauthMu.Lock()
	// A poll landing right after login finished must return the cached success,
	// not "unknown state" (the session is deleted on success).
	if c, ok := completedLogins[state]; ok && time.Since(c.at) < 5*time.Minute {
		result := c.result
		oauthMu.Unlock()
		return result, nil
	}
	sess := oauthSessions[state]
	oauthMu.Unlock()
	if sess == nil {
		return &core.OAuthResult{Status: "error", Message: "unknown state; restart login"}, nil
	}
	if time.Now().After(sess.expiresAt) {
		sess.stop()
		oauthMu.Lock()
		delete(oauthSessions, state)
		oauthMu.Unlock()
		return &core.OAuthResult{Status: "error", Message: "login expired"}, nil
	}

	code := sess.getCode()
	if code == "" && metadata != nil {
		if c, ok := metadata["code"].(string); ok {
			code = c
		}
	}
	if code != "" {
		payload, err := exchangeCode(code, sess.verifier, sess.port, sess.jwk)
		if err != nil {
			return &core.OAuthResult{Status: "pending", Message: "exchange failed: " + err.Error()}, nil
		}
		return finishLogin(state, sess, payload)
	}

	// Primary path: poll the login ticket. Only finishLogin once a real STS
	// security token is present; otherwise keep waiting.
	payload, err := pollTicket(sess.ticketID, sess.secret)
	if err != nil || !hasSecurityToken(payload) {
		return &core.OAuthResult{Status: "pending", Message: "waiting for browser authorization"}, nil
	}
	return finishLogin(state, sess, payload)
}

// hasSecurityToken reports whether a token payload carries an STS security token.
func hasSecurityToken(payload map[string]any) bool {
	if creds, ok := payload["credentials"].(map[string]any); ok && str(creds["security_token"]) != "" {
		return true
	}
	if legacy, ok := payload["credential"].(map[string]any); ok && str(legacy["securitytoken"]) != "" {
		return true
	}
	return false
}

// exchangeCode posts the PKCE authorization code to the STS token endpoint.
func exchangeCode(code, verifier string, port int, jwk ecJWK) (map[string]any, error) {
	form := url.Values{}
	form.Set("client_id", clientID)
	form.Set("code", code)
	form.Set("code_verifier", verifier)
	form.Set("grant_type", "authorization_code")
	form.Set("redirect_uri", fmt.Sprintf("http://127.0.0.1:%d%s", port, redirectPath))
	fullURL := stsHost + epOAuthTokens
	proof, err := dpopProof(jwk, fullURL)
	if err != nil {
		return nil, err
	}
	req, _ := http.NewRequest("POST", fullURL, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("DPoP", proof)
	resp, err := caOAuthClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("%s", string(raw))
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	return payload, nil
}

// pollTicket asks the snap gateway for the STS token behind a login ticket.
func pollTicket(ticketID, secret string) (map[string]any, error) {
	q := url.Values{}
	q.Set("ticket_id", ticketID)
	q.Set("secret", secret)
	fullURL := snapManagerBase() + epLoginTicket + "?" + q.Encode()
	req, _ := http.NewRequest("GET", fullURL, nil)
	req.Header.Set("plugin-name", pluginIdent)
	req.Header.Set("plugin-version", pluginVer)
	resp, err := caOAuthClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("ticket poll HTTP %d: %s", resp.StatusCode, string(raw))
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	return payload, nil
}

// finishLogin normalizes a token payload (modern `credentials` or legacy
// `credential`), builds the account, and persists the credential doc.
func finishLogin(state string, sess *oauthSession, payload map[string]any) (*core.OAuthResult, error) {
	creds, _ := payload["credentials"].(map[string]any)
	if str(creds["security_token"]) == "" {
		if legacy, ok := payload["credential"].(map[string]any); ok && str(legacy["securitytoken"]) != "" {
			creds = map[string]any{
				"access_key_id":     legacy["access"],
				"secret_access_key": legacy["secret"],
				"security_token":    legacy["securitytoken"],
				"expiration":        legacy["expires_at"],
			}
		}
	}
	t := credTokens{
		AccessKeyID: str(creds["access_key_id"]), SecretAccessKey: str(creds["secret_access_key"]),
		SecurityToken: str(creds["security_token"]), Expiration: str(creds["expiration"]),
		RefreshToken: str(payload["refresh_token"]), CodeVerifier: sess.verifier,
		ClientID: clientID, DPoPPrivateKey: &sess.jwk, UpdatedAt: time.Now().Unix(),
	}
	t.RefreshExpiresAt = refreshTokenExpiry(t.RefreshToken)
	if t.SecurityToken == "" {
		return &core.OAuthResult{Status: "pending", Message: "no security_token in response"}, nil
	}
	// The ticket/code token response often omits identity (user_id/user_name/
	// domain). Resolve it from the fresh STS creds via caller-identity →
	// current/user so the credential stores the REAL username, not a uid stub.
	uid := str(payload["user_id"])
	name := str(payload["user_name"])
	domain := str(payload["domain_id"])
	if uid == "" || name == "" || domain == "" {
		lu, ln, ld := lookupIdentityCA(t)
		uid = firstNonEmpty(uid, lu)
		name = firstNonEmpty(name, ln)
		domain = firstNonEmpty(domain, ld)
	}
	if uid == "" {
		uid = "codearts-" + randomHex(8)
	}
	if name == "" {
		name = uid
	}
	opaque := map[string]any{}
	b, _ := json.Marshal(t)
	_ = json.Unmarshal(b, &opaque)
	acc := &core.Account{
		Provider: core.ProviderCodeArts, UID: uid, Nickname: name,
		Domain: domain, Opaque: opaque,
	}
	// Persist the identity the official client keeps (userId/userName). No
	// fabricated fields: the display name IS user_name; label mirrors it for
	// the panel, and no hard-coded note.
	doc := map[string]any{
		"type": "codearts", "provider": "codearts", "oauth_provider": "codearts",
		"auth":    t,
		"account": map[string]any{"uid": uid, "domain_id": domain, "nickname": name},
		"user_id": uid, "user_name": name, "label": name,
	}
	acc.Raw, _ = json.Marshal(doc)
	sess.stop()
	result := &core.OAuthResult{Status: "success", Message: "login complete", Account: acc}
	oauthMu.Lock()
	delete(oauthSessions, state)
	completedLogins[state] = completedLogin{result: result, at: time.Now()}
	for k, c := range completedLogins {
		if time.Since(c.at) > 5*time.Minute {
			delete(completedLogins, k)
		}
	}
	oauthMu.Unlock()
	return result, nil
}

func str(v any) string { s, _ := v.(string); return s }

// lookupIdentityCA resolves user_id / user_name / domain_id from the fresh STS
// credential: caller-identity (principal) first, then current/user for the
// human-readable nickname (caller-identity sometimes only returns ids).
func lookupIdentityCA(t credTokens) (uid, name, domain string) {
	get := func(fullURL string) map[string]any {
		req, err := http.NewRequest("GET", fullURL, nil)
		if err != nil {
			return nil
		}
		hdrs := map[string]string{"Content-Type": "application/json", "X-Language": "zh-cn"}
		signed, serr := signRequest("GET", fullURL, hdrs, nil, t.AccessKeyID, t.SecretAccessKey, t.SecurityToken)
		if serr != nil {
			return nil
		}
		for k, v := range signed {
			req.Header.Set(k, v)
		}
		resp, derr := caOAuthClient.Do(req)
		if derr != nil {
			return nil
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 400 {
			return nil
		}
		var m map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&m)
		return m
	}
	var firstUID, firstName, firstDomain string
	if data := get(stsHost + "/v5/caller-identity"); data != nil {
		firstUID = firstNonEmpty(str(data["principal_id"]), str(data["account_id"]))
		// Official client: name = principal_urn substring after the last ':' (or '/').
		if urn := str(data["principal_urn"]); urn != "" {
			if i := strings.LastIndex(urn, ":"); i >= 0 && i < len(urn)-1 {
				firstName = urn[i+1:]
			} else if i := strings.LastIndex(urn, "/"); i >= 0 && i < len(urn)-1 {
				firstName = urn[i+1:]
			}
		}
		firstDomain = str(data["account_id"])
		if firstUID != "" && firstName != "" && firstName != firstUID {
			return firstUID, firstName, firstDomain
		}
	}
	if data := get(snapManagerBase() + "/v1/current/user"); data != nil {
		u := str(data["user_id"])
		n := str(data["user_name"])
		d := str(data["domain_id"])
		if u != "" || firstUID != "" {
			return firstNonEmpty(firstUID, u), firstNonEmpty(n, firstName), firstNonEmpty(d, firstDomain)
		}
	}
	return firstUID, firstName, firstDomain
}

// refreshTokenExpiry extracts the exp (unix seconds) claim from a JWT refresh
// token, or 0 if not a JWT.
func refreshTokenExpiry(tok string) int64 {
	parts := strings.Split(strings.TrimSpace(tok), ".")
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
