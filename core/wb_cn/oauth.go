package wb_cn

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

type oauthSession struct {
	state     string
	expiresAt time.Time
}

var (
	oauthMu       sync.Mutex
	oauthSessions = map[string]*time.Time{}
	// completedLogins bridges the gap after a successful login: the session is
	// deleted on success, so a concurrent/next 2s poll would otherwise see
	// "unknown state" and surface a spurious error though the account was saved.
	completedLogins = map[string]completedLogin{}
)

type completedLogin struct {
	result *core.OAuthResult
	at     time.Time
}

func loginHeaders() map[string]string {
	return map[string]string{
		"Content-Type":     "application/json",
		"Accept":           "application/json, text/plain, */*",
		"X-Requested-With": "XMLHttpRequest",
		"User-Agent":       realmUA,
		"Origin":           realmBaseURL,
		"Referer":          realmBaseURL + "/",
	}
}

// StartOAuth posts /v2/plugin/auth/state and returns the authorize URL.
// platform=workbuddy matches the desktop login flow (CN capture, 2026-12-26:
// https://www.workbuddy.cn/login?platform=workbuddy&state=...); CLI would land
// on copilot.tencent.com/login instead.
func (Core) StartOAuth(metadata map[string]any) (*core.OAuthStart, error) {
	platform := "workbuddy"
	if metadata != nil {
		if p, ok := metadata["platform"].(string); ok && strings.TrimSpace(p) != "" {
			platform = p
		}
	}
	stateURL := realmBaseURL + pathAuthState + "?platform=" + url.QueryEscape(platform)
	req, _ := http.NewRequest("POST", stateURL, strings.NewReader("{}"))
	for k, v := range loginHeaders() {
		req.Header.Set(k, v)
	}
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("auth state HTTP %d", resp.StatusCode)
	}
	var env struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			State   string `json:"state"`
			AuthURL string `json:"authUrl"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil || env.Data.State == "" || env.Data.AuthURL == "" {
		return nil, fmt.Errorf("auth state: missing state/authUrl (code=%d msg=%s)", env.Code, env.Msg)
	}
	st := env.Data
	exp := time.Now().Add(5 * time.Minute)
	oauthMu.Lock()
	oauthSessions[st.State] = &exp
	oauthMu.Unlock()
	// Auto-expire so abandoned logins don't slowly grow oauthSessions forever.
	time.AfterFunc(5*time.Minute+5*time.Second, func() {
		oauthMu.Lock()
		if cur, ok := oauthSessions[st.State]; ok && cur == &exp {
			delete(oauthSessions, st.State)
		}
		oauthMu.Unlock()
	})
	return &core.OAuthStart{URL: st.AuthURL, State: st.State}, nil
}

// PollOAuth gets token + account for a state.
func (Core) PollOAuth(state string, metadata map[string]any) (*core.OAuthResult, error) {
	oauthMu.Lock()
	// Return the cached success for a poll arriving right after login finished —
	// otherwise the 2s poll that lands between the success write and the session
	// delete sees "unknown state" and shows a false failure.
	if c, ok := completedLogins[state]; ok && time.Since(c.at) < 5*time.Minute {
		result := c.result
		oauthMu.Unlock()
		return result, nil
	}
	exp := oauthSessions[state]
	oauthMu.Unlock()
	if exp == nil {
		return &core.OAuthResult{Status: "error", Message: "unknown state"}, nil
	}
	if time.Now().After(*exp) {
		return &core.OAuthResult{Status: "error", Message: "login expired"}, nil
	}
	client := &http.Client{Timeout: 30 * time.Second}
	tokenURL := realmBaseURL + pathAuthToken + "?state=" + url.QueryEscape(state)
	req, _ := http.NewRequest("GET", tokenURL, nil)
	for k, v := range loginHeaders() {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return &core.OAuthResult{Status: "pending", Message: "网络错误: " + err.Error()}, nil
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var tokEnv struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			AccessToken  string `json:"accessToken"`
			RefreshToken string `json:"refreshToken"`
			ExpiresAt    int64  `json:"expiresAt"`
			Domain       string `json:"domain"`
		} `json:"data"`
	}
	_ = json.Unmarshal(raw, &tokEnv)
	// 11217 = "login ing..." (still pending). Any other non-zero code is a real
	// error — surface it instead of masking it as "waiting".
	if tokEnv.Code != 0 && tokEnv.Code != 11217 {
		return &core.OAuthResult{Status: "error", Message: fmt.Sprintf("上游返回 code=%d msg=%s", tokEnv.Code, tokEnv.Msg)}, nil
	}
	tok := tokEnv.Data
	if strings.TrimSpace(tok.AccessToken) == "" {
		return &core.OAuthResult{Status: "pending", Message: "waiting"}, nil
	}
	// account
	var uid, nickname, enterpriseID string
	accURL := realmBaseURL + pathAuthAccount + "?state=" + url.QueryEscape(state)
	accReq, _ := http.NewRequest("GET", accURL, nil)
	for k, v := range loginHeaders() {
		accReq.Header.Set(k, v)
	}
	accReq.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	if accResp, errA := client.Do(accReq); errA == nil {
		accRaw, _ := io.ReadAll(accResp.Body)
		accResp.Body.Close()
		var accEnv struct {
			Data struct {
				UID          string `json:"uid"`
				EnterpriseID string `json:"enterpriseId"`
				Nickname     string `json:"nickname"`
			} `json:"data"`
		}
		_ = json.Unmarshal(accRaw, &accEnv)
		uid, nickname = accEnv.Data.UID, accEnv.Data.Nickname
		enterpriseID = strings.TrimSpace(accEnv.Data.EnterpriseID)
	}
	if uid == "" {
		// Derive a stable uid WITHOUT persisting the raw access token as the id
		// (V3 #27): the token rotates, so using it as uid both leaks the secret
		// into logs/filenames and makes the uid drift on rotation. Hash it instead.
		uid = "wb-" + shared.StableUUID("workbuddy-cn", strings.TrimSpace(tok.AccessToken))
		if len(uid) > 40 {
			uid = uid[:40]
		}
	}
	t := credTokens{AccessToken: tok.AccessToken, RefreshToken: tok.RefreshToken, ExpiresAt: tok.ExpiresAt,
		Domain: firstNonEmpty(tok.Domain, realmDomain), Platform: "workbuddy"}
	doc := map[string]any{"type": "workbuddy", "provider": "workbuddy-cn",
		"auth": t, "account": map[string]any{"uid": uid, "nickname": nickname, "enterpriseId": enterpriseID}}
	rawDoc, _ := json.Marshal(doc)
	acc, perr := (Core{}).ParseCredential(rawDoc)
	if perr != nil {
		return nil, perr
	}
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
