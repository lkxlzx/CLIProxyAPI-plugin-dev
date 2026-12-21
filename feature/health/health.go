package health

// feature/health: account health surfaces — the account status board, the
// credential test button (real chat round-trip), and token renewal. Request
// outcomes are recorded via internal.RecordRequestStatus so the "可用状态"
// column reflects the latest executor result.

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

// HandleAccountsStatus implements GET /plugins/accounts/status: a cheap,
// cached account list with the last request outcome per credential.
func HandleAccountsStatus() internal.ManagementResponse {
	files, err := hostauth.ListAuthFiles()
	if err != nil {
		return internal.JSONResp(http.StatusInternalServerError, map[string]any{"error": err.Error(), "items": []any{}})
	}
	items := make([]map[string]any, 0, len(files))
	for _, e := range files {
		acc, _ := internal.AccountFromEntry(e)
		prov := core.Provider("")
		if acc != nil {
			prov = acc.Provider
		} else if p := hostauth.ProviderOfEntry(e); p != "" {
			prov = p
		}
		// CodeArts IS included: this endpoint is the UI's fast first paint, and
		// excluding CA made its tab show 0 until the (slow, upstream-backed)
		// full account list arrived. Everything below is local credential
		// metadata: no upstream call, so CA renders as fast as WB.
		if prov == "" {
			continue
		}
		region := internal.ProviderRegion(prov)
		it := map[string]any{
			"auth_index": e.AuthIndex, "auth_id": e.ID, "name": e.Name,
			"label": shared.FirstNonEmpty(e.Label, e.Name), "provider": string(prov),
			"region": region, "disabled": e.Disabled, "status": internal.AcctStatus(e),
			"success": e.Success, "failed": e.Failed, "note": e.Note,
		}
		if acc != nil {
			it["nickname"] = shared.FirstNonEmpty(acc.Nickname, acc.UID)
			it["uid_masked"] = shared.MaskUID(acc.UID)
			it["domain"] = acc.Domain
			it["proxy_url"] = acc.ProxyURL
			// Surface the persisted schedule priority/weight so the 2.5s status
			// poll can reflect smart-scheduler writes within seconds instead of
			// waiting for a full /accounts reload (which only happens on explicit
			// refresh / tab switch — the ~1 minute the panel used to lag). These
			// live at the auth-doc top level and are already lifted into acc.Fields
			// by accountFields; emit them only when present so accounts without a
			// schedule value keep their existing 0/default semantics.
			if v, ok := acc.Fields["priority"]; ok && v != nil {
				it["priority"] = v
			}
			if v, ok := acc.Fields["weight"]; ok && v != nil {
				it["weight"] = v
			}
			// Local credential metadata only (no upstream call): the fast
			// first paint/status poll must carry the credential-validity value,
			// otherwise hydrateAccountListFast resets tokenExpiresAt to 0.
			if exp := internal.TokenExpiresAt(acc); exp > 0 {
				it["token_expires_at"] = exp
			}
		}
		if rs, ok := internal.LookupRequestStatus(e.AuthIndex, e.ID); ok {
			it["last_status"] = rs.Status
			it["last_http_status"] = rs.HTTPStatus
			it["last_message"] = rs.Message
			it["last_request_at"] = rs.Time.Format("2006-01-02T15:04:05Z07:00")
		} else if lastAt, hasAny := internal.LastRequestFromEntry(e); hasAny && lastAt != "" {
			// Process restart: in-memory exact status is gone. Fall back to the
			// host recent_requests bucket end (a single point in time), never the
			// raw "HH:MM-HH:MM" bucket label.
			it["last_request_at"] = lastAt
		}
		it["ui"] = internal.StatusUI(it)
		items = append(items, it)
	}
	return internal.JSONResp(http.StatusOK, map[string]any{"items": items})
}

// HandleAccountTest issues ONE real chat request against the cheapest model to
// validate the credential end-to-end.
func HandleAccountTest(body []byte) internal.ManagementResponse {
	var req struct {
		AuthIndex string `json:"auth_index"`
	}
	_ = json.Unmarshal(body, &req)
	e, sa, err := internal.FindAccountEntry(req.AuthIndex)
	if err != nil || sa == nil {
		return internal.JSONResp(http.StatusNotFound, map[string]any{"ok": false, "error": "account not found"})
	}
	ctx, cancel := internal.ReqCtx()
	defer cancel()

	models, merr := internal.Info.GetModels(ctx, sa)
	if merr != nil || len(models) == 0 {
		return internal.JSONResp(http.StatusOK, map[string]any{"ok": false, "auth_index": e.AuthIndex,
			"message": "无法获取模型列表: " + shared.Truncate(errStr(merr), 200)})
	}
	model := pickCheapestModel(models)

	c := core.Dispatch(sa.Provider)
	if rc, ok := c.(core.RefreshableCredential); ok && rc.ExpiresSoon(sa) {
		if fresh := internal.RefreshCredentialLocked(c, e.AuthIndex, sa); fresh != nil {
			sa = fresh
		}
	}

	question := internal.RandomTestMessage()
	chatBody := []byte(`{"messages":[{"role":"user","content":"` + question + `"}],"max_tokens":256}`)
	sa.Models = models
	spec, serr := c.SpecChat(sa, chatBody, model, false)
	if serr != nil {
		return internal.JSONResp(http.StatusOK, map[string]any{"ok": false, "auth_index": e.AuthIndex, "model": model,
			"message": "构造请求失败: " + shared.Truncate(serr.Error(), 200)})
	}
	// Reasoning models can spend well over the default 30s budget thinking before
	// emitting content; give the one-shot credential test a longer bound. The ctx
	// is created HERE (not before) so the bound actually applies — an earlier
	// ReqCtx() was fixed at 30s and cancelled the request long before this 90s
	// budget, making every reasoning-model test fail as "canceled".
	if spec.Timeout <= 0 || spec.Timeout < 90*time.Second {
		spec.Timeout = 90 * time.Second
	}
	testCtx, testCancel := internal.ReqCtxFor(spec.Timeout)
	defer testCancel()
	out, status, derr := internal.Eng.Do(testCtx, *spec)
	if derr != nil {
		internal.RecordRequestStatus(e.AuthIndex, e.ID, "error", 502, derr.Error())
		return internal.JSONResp(http.StatusOK, map[string]any{"ok": false, "auth_index": e.AuthIndex, "model": model,
			"message": "请求失败: " + shared.Truncate(derr.Error(), 200)})
	}
	if status >= 400 {
		internal.RecordRequestStatus(e.AuthIndex, e.ID, internal.ClassifyStatus(status), status, string(out))
		return internal.JSONResp(http.StatusOK, map[string]any{"ok": false, "auth_index": e.AuthIndex, "model": model,
			"status": status, "message": "上游返回 " + itoaInt(status) + ": " + shared.Truncate(shared.RedactSecrets(string(out)), 200)})
	}
	reply := extractChatReply(out)
	if reply == "" && !chatReplyNonEmpty(out) {
		return internal.JSONResp(http.StatusOK, map[string]any{"ok": false, "auth_index": e.AuthIndex, "model": model,
			"question": question, "message": "上游返回 200 但无有效回复"})
	}
	internal.RecordRequestStatus(e.AuthIndex, e.ID, "ok", status, "")
	return internal.JSONResp(http.StatusOK, map[string]any{"ok": true, "uid": sa.UID, "auth_index": e.AuthIndex,
		"model": model, "question": question, "reply": reply,
		"message": "测试成功（模型 " + model + " 已返回：" + shared.Truncate(reply, 120) + "）"})
}

// extractChatReply pulls the assistant text out of either a single chat.completion
// JSON body or an SSE "data:" stream (some providers force stream:true). Returns
// "" if it cannot find any content.
func extractChatReply(out []byte) string {
	t := strings.TrimSpace(string(out))
	if t == "" {
		return ""
	}
	// Single JSON object.
	if t[0] == '{' {
		return chatContentFromJSON([]byte(t))
	}
	// SSE stream: concatenate every chunk's choices[0].delta.content.
	var b strings.Builder
	for _, line := range strings.Split(t, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(line[len("data:"):])
		if payload == "" || payload == "[DONE]" {
			continue
		}
		b.WriteString(chatDeltaFromJSON([]byte(payload)))
	}
	return strings.TrimSpace(b.String())
}

func chatContentFromJSON(raw []byte) string {
	var v struct {
		Choices []struct {
			Message struct {
				Content   string `json:"content"`
				Reasoning string `json:"reasoning_content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if json.Unmarshal(raw, &v) == nil && len(v.Choices) > 0 {
		m := v.Choices[0].Message
		if c := strings.TrimSpace(m.Content); c != "" {
			return c
		}
		return strings.TrimSpace(m.Reasoning) // reasoning-only models
	}
	return ""
}

func chatDeltaFromJSON(raw []byte) string {
	var v struct {
		Choices []struct {
			Delta struct {
				Content   string `json:"content"`
				Reasoning string `json:"reasoning_content"`
			} `json:"delta"`
		} `json:"choices"`
	}
	if json.Unmarshal(raw, &v) == nil && len(v.Choices) > 0 {
		d := v.Choices[0].Delta
		if d.Content != "" {
			return d.Content
		}
		return d.Reasoning
	}
	return ""
}

// HandleAccountRenew force-refreshes a credential and persists the rotated tokens.
func HandleAccountRenew(body []byte) internal.ManagementResponse {
	var req struct {
		AuthIndex string `json:"auth_index"`
	}
	_ = json.Unmarshal(body, &req)
	e, sa, err := internal.FindAccountEntry(req.AuthIndex)
	if err != nil || sa == nil {
		return internal.JSONResp(http.StatusNotFound, map[string]any{"ok": false, "error": "account not found"})
	}
	// Manual renew is an explicit force-refresh, but it MUST serialize with the
	// request-triggered auto-refresh on the same per-auth lock — CA refresh_token
	// is single-use, so two concurrent refreshes would consume it twice and break
	// the account. Take the same lock RefreshCredentialLocked uses.
	renewLock := internal.AuthRefreshLock(e.AuthIndex)
	renewLock.Lock()
	// Under the lock: a concurrent request may have just auto-refreshed. Re-read
	// the persisted credential so we reuse the rotated one instead of spending
	// another single-use refresh_token.
	if raw, _, gerr := hostauth.GetAuth(e.AuthIndex); gerr == nil && len(raw) > 0 {
		if cur, perr := core.Dispatch(sa.Provider).ParseCredential(raw); perr == nil && cur.UID == sa.UID {
			sa = cur
		}
	}
	err = core.Dispatch(sa.Provider).RefreshToken(sa)
	renewLock.Unlock()
	if err != nil {
		return internal.JSONResp(http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
	}
	if len(sa.Raw) > 0 {
		// Persist under the shared per-document lock + merge side fields, so the
		// rotated credential doesn't clobber a concurrently-set proxy/quota.
		docLock := hostauth.AuthDocLock(e.AuthIndex)
		docLock.Lock()
		if curRaw, resp, gerr := hostauth.GetAuth(e.AuthIndex); gerr == nil {
			merged := internal.MergePreservingManagedFields(curRaw, sa.Raw)
			if serr := hostauth.SaveAuth(resp.Name, merged); serr != nil {
				docLock.Unlock()
				return internal.JSONResp(http.StatusOK, map[string]any{"ok": false, "error": "refreshed but save failed: " + serr.Error()})
			}
		}
		docLock.Unlock()
	}
	internal.Info.Invalidate(sa)
	return internal.JSONResp(http.StatusOK, map[string]any{"ok": true, "message": "已续期", "auth_index": e.AuthIndex})
}

// pickCheapestModel returns the concrete model id with the smallest credit
// multiplier (a genuine 0-credit free model wins). Delegates to the shared
// internal.PickCheapestModel so the daily-activity path uses identical logic.
func pickCheapestModel(models []core.ModelInfo) string {
	return internal.PickCheapestModel(models)
}

// chatReplyNonEmpty reports whether an upstream chat response carries a reply.
func chatReplyNonEmpty(out []byte) bool {
	s := string(out)
	return strings.Contains(s, `"content":`) || strings.Contains(s, `"choices"`) || strings.Contains(s, `"data":`)
}

func errStr(e error) string {
	if e == nil {
		return "nil"
	}
	return e.Error()
}

func itoaInt(n int) string { return fmt.Sprintf("%d", n) }
