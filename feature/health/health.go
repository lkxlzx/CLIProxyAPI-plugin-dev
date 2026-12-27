package health

// feature/health: account health surfaces — the account status board, the
// credential test button (real chat round-trip), and token renewal. Request
// outcomes are recorded via internal.RecordAccountInspection so the "可用状态"
// column reflects the latest executor result.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// HandleAccountsStatus implements GET /plugins/accounts/status: a cheap,
// cached account list with the last request outcome per credential.
func HandleAccountsStatus() internal.ManagementResponse {
	snapshot, err := internal.PanelAccounts(true)
	if err != nil {
		return internal.PanelRefreshFailure(snapshot)
	}
	items := make([]map[string]any, 0, len(snapshot.Rows))
	for _, row := range snapshot.Rows {
		e := row.Entry
		it := map[string]any{
			"label": shared.FirstNonEmpty(e.Label, e.Name), "note": e.Note,
			"success": e.Success, "failed": e.Failed,
			"unavailable": e.Unavailable, "status_message": e.StatusMessage,
			"domain": row.Domain, "proxy_url": row.Proxy,
			"priority": row.Priority, "weight": row.Weight,
		}
		row.ApplyBase(it)
		if rs, ok := internal.LookupRequestStatus(e.AuthIndex, e.ID); ok {
			it["last_status"] = rs.Status
			it["last_http_status"] = rs.HTTPStatus
			it["last_message"] = rs.Message
			it["last_request_at"] = rs.Time.Format("2006-01-02T15:04:05Z07:00")
			it["last_error"] = rs.Message
		} else if lastAt, hasAny := internal.LastRequestFromEntry(e); hasAny && lastAt != "" {
			// Process restart: in-memory exact status is gone. Fall back to the
			// host recent_requests bucket end (a single point in time), never the
			// raw "HH:MM-HH:MM" bucket label.
			it["last_request_at"] = lastAt
		}
		// last_check_at is ONLY an explicit credential check (model test) time;
		// never derive it from a normal request so the health board cannot
		// present a routed request as a fresh inspection.
		if checkedAt, ok := internal.LastAccountCheck(e.AuthIndex); ok {
			it["last_check_at"] = checkedAt.Format("2006-01-02T15:04:05Z07:00")
		}
		it["ui"] = internal.StatusUI(it)
		items = append(items, it)
	}
	return internal.JSONResp(http.StatusOK, map[string]any{
		"items": items, "instance_id": snapshot.InstanceID, "revision": snapshot.Revision,
	})
}

var activeChecks sync.Map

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
	key := internal.CreditKey(string(sa.Provider), sa.UID)
	if key == "" {
		key = e.AuthIndex
	}
	if _, running := activeChecks.LoadOrStore(key, struct{}{}); running {
		return internal.JSONResp(http.StatusConflict, map[string]any{"ok": false, "auth_index": e.AuthIndex, "error": "该账号正在测试中"})
	}
	defer activeChecks.Delete(key)
	owner := sa
	version := internal.PanelIdentityVersion(e.AuthIndex, owner)
	record := func(status string, code int, message string) {
		internal.RecordAccountInspection(owner, e.AuthIndex, e.ID, version, status, code, message)
	}
	c := core.Dispatch(sa.Provider)
	// Refresh an expiring short-lived credential BEFORE fetching the catalogue:
	// CodeArts model reads are signed with the STS token, so a stale token made
	// GetModels return an empty list and the test reported "无法获取模型列表: nil"
	// while check-in (which refreshes first) kept working.
	if rc, ok := c.(core.RefreshableCredential); ok && rc.ExpiresSoon(sa) {
		fresh := internal.RefreshCredentialLocked(c, e.AuthIndex, sa)
		if fresh == nil {
			record("auth", http.StatusUnauthorized, "凭证已过期且刷新失败")
			// Rotation failed (spent single-use refresh_token) or is inside its
			// failure backoff. Don't fall through to GetModels with a dead STS:
			// that upstream call blocks for the full fetch budget and then fails
			// anyway, leaving the test button hanging until the browser aborts
			// ("management handler ... context canceled"). Report it up front.
			return internal.JSONResp(http.StatusOK, map[string]any{"ok": false, "auth_index": e.AuthIndex,
				"message": "凭证已过期且刷新失败（refresh_token 可能已失效或处于重试退避期），请重新登录该账号或稍后重试"})
		}
		sa = fresh
	}
	ctx, cancel := internal.ReqCtx()
	defer cancel()

	models, merr := internal.Info.GetModels(ctx, sa)
	if merr != nil || len(models) == 0 {
		record("error", http.StatusBadGateway, "无法获取模型列表: "+errStr(merr))
		return internal.JSONResp(http.StatusOK, map[string]any{"ok": false, "auth_index": e.AuthIndex,
			"message": "无法获取模型列表: " + shared.Truncate(errStr(merr), 200)})
	}
	model := pickCheapestModel(models)

	question := internal.RandomTestMessage()
	chatBody := []byte(`{"messages":[{"role":"user","content":"` + question + `"}],"max_tokens":256}`)
	sa.Models = models
	spec, serr := c.SpecChat(sa, chatBody, model, false)
	if serr != nil {
		record("error", http.StatusBadGateway, "构造请求失败: "+serr.Error())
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
		record("error", 502, derr.Error())
		return internal.JSONResp(http.StatusOK, map[string]any{"ok": false, "auth_index": e.AuthIndex, "model": model,
			"message": "请求失败: " + shared.Truncate(derr.Error(), 200)})
	}
	if status >= 400 {
		record(internal.ClassifyStatus(status), status, string(out))
		return internal.JSONResp(http.StatusOK, map[string]any{"ok": false, "auth_index": e.AuthIndex, "model": model,
			"status": status, "message": "上游返回 " + itoaInt(status) + ": " + shared.Truncate(shared.RedactSecrets(string(out)), 200)})
	}
	analysis := internal.AnalyzeChatResponse(out)
	if !analysis.OK() {
		record("error", status, "上游返回 200 但无有效回复")
		return internal.JSONResp(http.StatusOK, map[string]any{"ok": false, "auth_index": e.AuthIndex, "model": model,
			"question": question, "message": "上游返回 200 但无有效回复"})
	}
	reply := analysis.Content
	record("ok", status, "")
	return internal.JSONResp(http.StatusOK, map[string]any{"ok": true, "uid": sa.UID, "auth_index": e.AuthIndex,
		"model": model, "question": question, "reply": reply,
		"message": "测试成功（模型 " + model + " 已返回：" + shared.Truncate(reply, 120) + "）"})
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
	savedAcc, err := internal.RenewCredential(core.Dispatch(sa.Provider), e.AuthIndex, sa)
	if err != nil {
		return internal.JSONResp(http.StatusOK, map[string]any{"ok": false, "error": shared.RedactSecrets(err.Error())})
	}
	internal.Info.Invalidate(savedAcc)
	respBody := map[string]any{"ok": true, "message": "已续期", "auth_index": e.AuthIndex, "saved": true}
	if exp := internal.TokenExpiresAt(savedAcc); exp > 0 {
		respBody["token_expires_at"] = exp
	}
	return internal.JSONResp(http.StatusOK, respBody)
}

// pickCheapestModel returns the concrete model id with the smallest credit
// multiplier (a genuine 0-credit free model wins). Delegates to the shared
// internal.PickCheapestModel so the daily-activity path uses identical logic.
func pickCheapestModel(models []core.ModelInfo) string {
	return internal.PickCheapestModel(models)
}

func errStr(e error) string {
	if e == nil {
		return "nil"
	}
	return e.Error()
}

func itoaInt(n int) string { return fmt.Sprintf("%d", n) }
