package main

// executor.execute / executor.execute_stream / count_tokens.
// Classify provider → core.ParseCredential → core.SpecChat → engine.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/feature/floor"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/feature/schedule"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

type executorRequest struct {
	AuthID          string         `json:"AuthID"`
	AuthProvider    string         `json:"AuthProvider"`
	Model           string         `json:"Model"`
	StreamID        string         `json:"stream_id"` // host sends rpcExecutorRequest.StreamID as json:"stream_id"; mismatch here silently disabled real streaming (fell back to buffered chunks).
	StorageJSON     []byte         `json:"StorageJSON"`
	AuthMetadata    map[string]any `json:"AuthMetadata"`
	Payload         []byte         `json:"Payload"`
	OriginalRequest []byte         `json:"OriginalRequest"`
	// Headers is the client's request header set, passed through unchanged by
	// CLIProxyAPI (pluginapi.ExecutorRequest.Headers; no json tag, so the wire
	// key is "Headers" with a map[string][]string value). It carries the Agent's
	// session identity as X-Session-ID — the field the model-request trace/span
	// pair must be keyed on so every turn of one Agent session shares one trace
	// id, exactly like the official desktop client.
	Headers map[string][]string `json:"Headers"`
}

// sessionIDFromHeaders extracts the Agent session identity the host forwards.
//
// CLIProxyAPI writes it into X-Session-ID (internal/api/server_routes.go:
// selectionHeaders.Set("X-Session-ID", routing.ID)) and documents it as the
// generic session header alongside the vendor-specific ones. Without it the
// plugin has to invent a session per request, which makes every turn look like
// an unrelated root span.
func sessionIDFromHeaders(h map[string][]string) string {
	for k, vs := range h {
		if !strings.EqualFold(k, "X-Session-ID") {
			continue
		}
		for _, v := range vs {
			if s := strings.TrimSpace(v); s != "" {
				return s
			}
		}
	}
	return ""
}

func routeExecutor(raw []byte, stream bool) ([]byte, error) {
	var req executorRequest
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
	}
	prov := internal.ProviderForParse(req.AuthProvider, req.StorageJSON)
	if prov == "" {
		return shared.UpstreamErr(500, 0, "executor: unknown credential provider"), nil
	}
	c := core.Dispatch(prov)
	acc, err := c.ParseCredential(req.StorageJSON)
	if err != nil {
		return shared.UpstreamErr(500, 0, "executor parse: "+err.Error()), nil
	}
	// core.ParseCredential does NOT populate ProxyURL; read the credential's
	// proxy_url/proxy here so the MODEL request actually egresses through the
	// account's configured proxy (otherwise proxy config was silently ignored on
	// the executor path — only management/info calls honored it).
	acc.ProxyURL = shared.FirstNonEmpty(
		internal.StringFromAuthRaw(req.StorageJSON, "proxy_url"),
		internal.StringFromAuthRaw(req.StorageJSON, "proxy"),
		acc.ProxyURL,
	)
	applyAccountMeta(acc, req.AuthMetadata)
	// Resolve the auth reference to a real auth_index ONCE. req.AuthID may be
	// either the auth_index or the auth record/file id; quota pending keys,
	// request-status keys and refresh locks must all use the SAME resolved value,
	// otherwise reservations release against a different key than they were made
	// under and the "可用状态" column writes under a key the panel never reads.
	authIndex := internal.ResolveAuthIndex(req.AuthID)
	if authIndex == "" {
		authIndex = req.AuthID
	}
	// Any executor call marks the account "active" for the idle back-off: recent
	// traffic means credits can actually change, so keep polling real-time.
	internal.MarkAccountActive(acc.Provider, acc.UID)
	// Proactive credential refresh for short-lived tokens (CodeArts STS ~2h).
	// refresh_token is single-use: concurrent refreshes would consume it and
	// break the account, so serialize per auth id and re-check under the lock.
	// After refreshing, re-parse the persisted credential so the request uses the
	// freshly rotated tokens.
	if rc, ok := c.(core.RefreshableCredential); ok && rc.ExpiresSoon(acc) {
		if fresh := internal.RefreshCredentialLocked(c, authIndex, acc); fresh != nil {
			acc = fresh
		}
	}
	model := strings.TrimSpace(req.Model)
	body := req.Payload
	if len(body) == 0 {
		body = req.OriginalRequest
	}
	// Token-quota admission FIRST: if this credential is already over quota,
	// return 429 so the host cools it down and fails over — before paying the
	// cost of building the signed spec.
	if exceeded, retryAfter, msg := schedule.PrecheckTokenQuota(authIndex, "", model, body); exceeded {
		return shared.UpstreamErr(429, retryAfter, msg), nil
	}
	// Credits-floor admission: when the account's remaining credits have fallen
	// to its configured floor, reject with 429 so CPA fails over instead of
	// draining the account to zero. Checked AFTER quota: an over-quota account is
	// the more specific diagnosis. Non-blocking (cached balance); an unknown
	// balance passes through so one upstream hiccup can't park every account.
	if exceeded, retryAfter, msg := floor.PrecheckCreditsFloor(authIndex, acc); exceeded {
		internal.RecordRequestStatus(authIndex, "", internal.ClassifyStatus(429), 429, msg)
		return shared.UpstreamErr(429, retryAfter, msg), nil
	}
	// Attach the discovered model catalogue (if cached) so the core can clamp
	// max_tokens to the model's real advertised output limit. Non-blocking: a
	// cold cache leaves it nil and the request is sent unclamped.
	if acc.Models == nil {
		acc.Models = internal.Info.GetCachedModels(acc)
	}
	// Forward the Agent session identity into the Spec so providers that mint
	// per-session trace/span ids can key them on it. CLIProxyAPI passes the
	// client's headers through verbatim; the session id arrives as X-Session-ID.
	sessionID := sessionIDFromHeaders(req.Headers)
	var spec *engine.RequestSpec
	if sac, ok := c.(core.SessionAwareCore); ok {
		spec, err = sac.SpecChatWithSession(acc, body, model, stream, sessionID)
	} else {
		spec, err = c.SpecChat(acc, body, model, stream)
	}
	if err != nil {
		return shared.UpstreamErr(500, 0, "executor spec: "+err.Error()), nil
	}

	if !stream {
		ctx, cancel := internal.ReqCtxFor(spec.Timeout)
		out, status, err := internal.Eng.Do(ctx, *spec)
		cancel()
		if err != nil {
			internal.RecordRequestStatus(authIndex, "", "error", 502, err.Error())
			return shared.UpstreamErr(502, 0, err.Error()), nil
		}
		if status >= 400 {
			st2, ra, msg := mapQuotaStatus(status, out)
			internal.RecordRequestStatus(authIndex, "", internal.ClassifyStatus(st2), st2, string(out))
			return shared.UpstreamErr(st2, ra, msg), nil
		}
		// The upstream cores force stream:true, so a non-stream client request
		// comes back as an SSE stream here. Collapse it into a single
		// chat.completion JSON, otherwise a non-stream client receives raw
		// "data: ..." frames (host passthrough is same-format, no translation).
		if looksLikeSSE(out) {
			out = collapseSSEToChatCompletion(out, model)
		}
		// An HTTP-200 body can still be a business error: CodeArts reports
		// TM.00001041/TM.00001050 inside a 200 frame, and some gateways answer a
		// plain {"error":...} object with 200. Surfacing that as a 200 would let
		// the host treat it as success (no failover, silent empty reply). Reject it
		// through the SAME status mapper the HTTP-error path uses.
		if code, msg := embeddedError(out); code != "" {
			st2, ra, m := mapQuotaStatus(200, out)
			internal.RecordRequestStatus(authIndex, "", internal.ClassifyStatus(st2), st2, code+": "+msg)
			return shared.UpstreamErr(st2, ra, m), nil
		}
		internal.RecordRequestStatus(authIndex, "", "ok", status, "")
		// Token accounting is owned by the host's usage plugin framework, which
		// calls usage.handle (HandleUsageRecord) after every request with the
		// authoritative record. Recording here too would double-count quota.
		return shared.OK(executorResponse{Payload: out})
	}
	return runStream(req.StreamID, spec, authIndex, model)
}

// embeddedError reports a business error carried inside an HTTP-200 body. It
// covers both the bare-JSON shape ({"error":{...}} / {"code":"TM.xxx"}) and the
// collapsed chat.completion that carries no choices. Returns ("", "") when the
// body is a normal reply.
func embeddedError(body []byte) (code, message string) {
	t := bytes.TrimSpace(body)
	if len(t) == 0 || t[0] != '{' {
		return "", ""
	}
	var obj struct {
		Error     json.RawMessage `json:"error"`
		ErrorCode string          `json:"error_code"`
		Code      json.RawMessage `json:"code"`
		Message   string          `json:"message"`
		ErrorMsg  string          `json:"error_msg"`
		Choices   []any           `json:"choices"`
		Output    []any           `json:"output"`
	}
	if json.Unmarshal(t, &obj) != nil {
		return "", ""
	}
	// A real completion has choices (or Responses-style output) — never treat it
	// as an error just because it also echoes a "code" field.
	if len(obj.Choices) > 0 || len(obj.Output) > 0 {
		return "", ""
	}
	msg := shared.FirstNonEmpty(obj.ErrorMsg, obj.Message)
	if len(obj.Error) > 0 && string(obj.Error) != "null" {
		var e struct {
			Message string `json:"message"`
			Code    any    `json:"code"`
		}
		if json.Unmarshal(obj.Error, &e) == nil {
			msg = shared.FirstNonEmpty(e.Message, msg)
			if c := shared.Str(e.Code); c != "" && c != "0" {
				return c, msg
			}
		}
		if msg != "" {
			return "upstream_error", msg
		}
	}
	if c := shared.Str(obj.ErrorCode); c != "" && c != "0" {
		return c, msg
	}
	// Bare {"code":"TM.00001041", "message":...}: a non-zero/non-OK code with no
	// choices is an error, not an empty reply.
	if len(obj.Code) > 0 {
		var codeStr string
		if json.Unmarshal(obj.Code, &codeStr) == nil && codeStr != "" && codeStr != "0" && !strings.EqualFold(codeStr, "ok") {
			return codeStr, msg
		}
		var codeNum float64
		if json.Unmarshal(obj.Code, &codeNum) == nil && codeNum != 0 {
			return fmt.Sprintf("%.0f", codeNum), msg
		}
	}
	// A 200 with neither choices nor output and an explicit message is an error;
	// an entirely empty object/body is not (leave it to the caller).
	if msg != "" {
		return "upstream_error", msg
	}
	return "", ""
}

// mapQuotaStatus rewrites an upstream error into the status CPA should act on,
// plus a per-error cooldown hint. Returns (status, retryAfterSeconds, message).
//
// CodeArts 400s are reclassified to 429 so CPA's built-in failover moves the
// request to another credential instead of surfacing the 400 to the client:
//   - TM.00001041 并发会话数已达上限(3): TRANSIENT — brief cooldown (5s), CPA
//     quickly retries on a different account. chat_id reuse (prompt-cache hits)
//     is left untouched.
//   - TM.00001050 积分已耗尽 (credits exhausted): the account is out of quota —
//     a longer cooldown (300s) so CPA does not keep hammering a credential that
//     cannot succeed until its credits refresh, but still fails over fast.
func mapQuotaStatus(status int, body []byte) (int, int, string) {
	s := string(body)
	low := strings.ToLower(s)
	if strings.Contains(s, "TM.00001041") ||
		strings.Contains(s, "并发会话数已达上限") ||
		strings.Contains(low, "concurrent session") {
		return 429, 5, "codearts concurrent session limit — failing over"
	}
	if strings.Contains(s, "TM.00001050") ||
		strings.Contains(s, "积分已耗尽") ||
		strings.Contains(s, "积分不足") ||
		strings.Contains(low, "credits exhausted") ||
		strings.Contains(low, "credit exhausted") ||
		strings.Contains(low, "insufficient credit") ||
		strings.Contains(low, "out of quota") ||
		strings.Contains(low, "quota exhausted") {
		// Credits exhausted is account-level and NOT transient: the account cannot
		// succeed until credits are topped up. A long cooldown keeps CPA from
		// hammering it while it still fails over to another account. NOTE: match
		// only credit-specific phrases — a bare "insufficient" would also match
		// "insufficient permission"/"insufficient quota" and wrongly park a healthy
		// account for 300s (hub CREDIT_COOLDOWN=600s semantics).
		return 429, 300, "codearts credits exhausted — failing over (long cooldown)"
	}
	// Client-request-shape errors (bad params, wrong max_tokens, bad tool schema,
	// non-multimodal model, ...) are deterministic: every account rejects the SAME
	// body. Fail over is useless and, worse, burning through all accounts turns a
	// per-request 400 into a 502 with every credential marked failed. Surface the
	// real 400 to the client instead (hub #794). This mapping also applies to the
	// preflight path, which passes the embedded message as the body with status
	// 200 — so status 200 is a valid input here, not just 4xx.
	if containsAny(low,
		"request param is invalid",
		"request model is not multimodal",
		"tool function cannot empty",
		"is invalid",
		"invalid parameter",
		"invalid request",
	) || containsAny(s,
		"参数错误",
		"参数无效",
		"请求参数",
	) {
		msg := shared.Truncate(shared.RedactSecrets(s), 300)
		return 400, 0, msg
	}
	// Upstream capacity errors. WorkBuddy's gateway emits these when the model
	// service is saturated:
	//   {"code":10000,"msg":"invoke model error",
	//    "retry_policy":{"retry":true,"retry_after":10},
	//    "extError":{"code":"502001",
	//                "message":"Upstream service temporarily unavailable",
	//                "type":"overloaded_error"}}
	// The official client classifies 502/503/504 plus overload/capacity wording
	// as "server_overloaded" and treats it as TRANSIENT. Reclassify to 429 so
	// CPA's failover engages, and carry the server's own retry_after: passing 0
	// would let the host retry immediately and burn through every credential
	// while the backend is still saturated.
	if status == 502 || status == 503 || status == 504 ||
		strings.Contains(low, "overloaded_error") ||
		strings.Contains(low, "upstream service temporarily unavailable") ||
		strings.Contains(low, "502001") {
		if ra, ok := parseRetryAfterBody(body); ok {
			return 429, ra, "upstream overloaded — backing off"
		}
		return 429, upstreamOverloadDefaultRetryAfter, "upstream overloaded — backing off"
	}
	switch status {
	case 429:
		return 429, 1, shared.Truncate(shared.RedactSecrets(s), 300)
	case 401, 403:
		return status, 0, shared.Truncate(shared.RedactSecrets(s), 300)
	}
	// An embedded business error surfaced from an HTTP-200 SSE frame reaches here
	// with status 200. Returning 200 would let UpstreamErr look like a success
	// (the host would not fail over and the client would get a silent empty
	// stream). Clamp any other non-error status to 502 so it is always treated as
	// a failure that can fail over.
	if status < 400 {
		status = 502
	}
	return status, 0, shared.Truncate(shared.RedactSecrets(s), 300)
}

// upstreamOverloadDefaultRetryAfter is the fallback cooldown when the upstream
// signals overload but omits a concrete hint. 10s matches the value the
// WorkBuddy gateway ships in retry_policy.retry_after for 502001.
const upstreamOverloadDefaultRetryAfter = 10

// parseRetryAfterBody extracts a retry hint from an error body. It looks, in
// order, at:
//
//	{"retry_policy":{"retry_after":N}}        WorkBuddy gateway envelope
//	{"retry_after":N} / {"retryAfter":N}      flat variants
//	{"data":{...same keys...}}                nested data envelope
//	{"error":{...same keys...}}               OpenAI-style error object
//	Retry-After: N                            plain-text header echo in body
//
// Only integer seconds are accepted; fractional or absurd values are rejected so
// a malformed body can never park an account for an unbounded time.
func parseRetryAfterBody(body []byte) (int, bool) {
	const (
		minSeconds = 1
		maxSeconds = 600 // 10 min ceiling: longer parks the credential outright
	)
	accept := func(v float64) (int, bool) {
		n := int(v)
		if n < minSeconds || n > maxSeconds || float64(n) != v {
			return 0, false
		}
		return n, true
	}

	var root map[string]any
	if json.Unmarshal(body, &root) == nil {
		// Containers tried in priority order; first hit wins.
		containers := []map[string]any{root}
		for _, k := range []string{"retry_policy", "data", "error", "extError"} {
			if m, ok := root[k].(map[string]any); ok {
				containers = append(containers, m)
				if inner, ok := m["data"].(map[string]any); ok {
					containers = append(containers, inner)
				}
			}
		}
		keys := []string{"retry_after", "retryAfter", "retry-after", "Retry-After"}
		for _, c := range containers {
			for _, k := range keys {
				switch v := c[k].(type) {
				case float64:
					if n, ok := accept(v); ok {
						return n, true
					}
				case string:
					if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
						if n, ok := accept(f); ok {
							return n, true
						}
					}
				}
			}
		}
	}

	// Plain-text fallback: "Retry-After: 10".
	if i := strings.Index(strings.ToLower(string(body)), "retry-after:"); i >= 0 {
		rest := strings.TrimSpace(string(body)[i+len("retry-after:"):])
		if j := strings.IndexAny(rest, "\r\n,}"); j >= 0 {
			rest = rest[:j]
		}
		if f, err := strconv.ParseFloat(strings.TrimSpace(rest), 64); err == nil {
			if n, ok := accept(f); ok {
				return n, true
			}
		}
	}
	return 0, false
}

// containsAny reports whether s contains any of the lowercase substrings.
func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if sub != "" && strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// looksLikeSSE reports whether a response body is an SSE stream (data: frames)
// rather than a single JSON object.
func looksLikeSSE(b []byte) bool {
	t := bytes.TrimSpace(b)
	if len(t) == 0 {
		return false
	}
	if t[0] == '{' || t[0] == '[' {
		return false // already a JSON object/array
	}
	return bytes.Contains(t, []byte("data:"))
}

// collapseSSEToChatCompletion merges an SSE chat.completion.chunk stream into
// one non-stream chat.completion object (concatenate delta.content /
// reasoning_content and tool_call arguments, keep the last non-null usage).
func collapseSSEToChatCompletion(body []byte, model string) []byte {
	id := ""
	created := int64(0)
	usedModel := model
	var content, reasoning strings.Builder
	role := "assistant"
	finish := ""
	var usage json.RawMessage
	var toolCalls []map[string]any
	tcIndex := map[int]map[string]any{} // accumulate per index
	var tcOrder []int

	for _, line := range splitLinesBytes(body) {
		line = bytes.TrimSpace(line)
		if len(line) < 5 || !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		data := bytes.TrimSpace(line[5:])
		if len(data) == 0 || string(data) == "[DONE]" {
			continue
		}
		var chunk struct {
			ID      string `json:"id"`
			Model   string `json:"model"`
			Created int64  `json:"created"`
			Choices []struct {
				Delta struct {
					Role             string `json:"role"`
					Content          string `json:"content"`
					ReasoningContent string `json:"reasoning_content"`
					ToolCalls        []struct {
						Index    int    `json:"index"`
						ID       string `json:"id"`
						Type     string `json:"type"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
				FinishReason string `json:"finish_reason"`
			} `json:"choices"`
			Usage json.RawMessage `json:"usage"`
		}
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			continue
		}
		if id == "" {
			id = chunk.ID
		}
		if chunk.Created != 0 {
			created = chunk.Created
		}
		if chunk.Model != "" {
			usedModel = chunk.Model
		}
		if len(chunk.Usage) > 0 && string(chunk.Usage) != "null" {
			usage = chunk.Usage
		}
		for _, ch := range chunk.Choices {
			if ch.Delta.Role != "" {
				role = ch.Delta.Role
			}
			content.WriteString(ch.Delta.Content)
			reasoning.WriteString(ch.Delta.ReasoningContent)
			if ch.FinishReason != "" {
				finish = ch.FinishReason
			}
			for _, tc := range ch.Delta.ToolCalls {
				acc, ok := tcIndex[tc.Index]
				if !ok {
					acc = map[string]any{"index": tc.Index, "type": "function", "function": map[string]any{"name": "", "arguments": ""}}
					tcIndex[tc.Index] = acc
					tcOrder = append(tcOrder, tc.Index)
				}
				if tc.ID != "" {
					acc["id"] = tc.ID
				}
				if tc.Type != "" {
					acc["type"] = tc.Type
				}
				fn := acc["function"].(map[string]any)
				if tc.Function.Name != "" {
					fn["name"] = tc.Function.Name
				}
				fn["arguments"] = fn["arguments"].(string) + tc.Function.Arguments
			}
		}
	}
	if finish == "" {
		finish = "stop"
	}
	for _, idx := range tcOrder {
		toolCalls = append(toolCalls, tcIndex[idx])
	}

	message := map[string]any{"role": role, "content": content.String()}
	if reasoning.Len() > 0 {
		message["reasoning_content"] = reasoning.String()
	}
	if len(toolCalls) > 0 {
		message["tool_calls"] = toolCalls
	}
	choice := map[string]any{"index": 0, "message": message, "finish_reason": finish}
	resp := map[string]any{
		"id": id, "object": "chat.completion", "created": created, "model": usedModel,
		"choices": []any{choice},
	}
	if len(usage) > 0 {
		resp["usage"] = usage
	}
	b, err := json.Marshal(resp)
	if err != nil {
		return body // fall back to original on any marshal issue
	}
	return b
}

func runStream(streamID string, spec *engine.RequestSpec, authID, model string) ([]byte, error) {
	// Streams are long-lived, so a fixed WithTimeout would kill them prematurely.
	// Use WithCancel bound to the stream's lifetime: cancel on Close/EOF so a
	// disconnected client/host actually cancels the upstream request (V3 #10).
	// The engine's idle watchdog still bounds a stalled stream independently.
	ctx, cancel := context.WithCancel(context.Background())
	st, err := internal.Eng.OpenStream(ctx, *spec)
	if err != nil {
		cancel()
		var ue *engine.UpstreamError
		if errors.As(err, &ue) {
			st2, ra, msg := mapQuotaStatus(ue.Status, ue.Body)
			internal.RecordRequestStatus(authID, "", internal.ClassifyStatus(st2), st2, string(ue.Body))
			return shared.UpstreamErr(st2, ra, msg), nil
		}
		internal.RecordRequestStatus(authID, "", "error", 502, err.Error())
		return shared.UpstreamErr(502, 0, err.Error()), nil
	}
	// Probe the first event BEFORE announcing the stream to the host. This
	// reproduces V2's preflight: if the upstream reports a business error in its
	// first SSE frame (CodeArts TM.00001041/TM.00001050 on HTTP 200) or closes
	// with no payload at all, we surface a failover-worthy error instead of
	// opening a host stream that immediately ends as an opaque empty_stream.
	var first []byte
	var firstErr error
	for {
		first, firstErr = st.NextEvent()
		if firstErr != nil || len(first) > 0 {
			break
		}
		// empty keep-alive frame; keep reading
	}
	if firstErr != nil {
		st.Close()
		cancel()
		var ue *engine.UpstreamError
		if errors.As(firstErr, &ue) {
			st2, ra, msg := mapQuotaStatus(ue.Status, ue.Body)
			internal.RecordRequestStatus(authID, "", internal.ClassifyStatus(st2), st2, string(ue.Body))
			return shared.UpstreamErr(st2, ra, msg), nil
		}
		internal.RecordRequestStatus(authID, "", "error", 502, firstErr.Error())
		return shared.UpstreamErr(502, 0, firstErr.Error()), nil
	}
	internal.RecordRequestStatus(authID, "", "ok", 200, "")

	if strings.TrimSpace(streamID) == "" {
		// No host stream bridge: buffer chunks and return them.
		chunks := []executorStreamChunk{{Payload: frameSSE(first)}}
		for {
			ev, err := st.NextEvent()
			if len(ev) > 0 {
				chunks = append(chunks, executorStreamChunk{Payload: frameSSE(ev)})
			}
			if err != nil {
				st.Close()
				cancel()
				if err != io.EOF {
					return shared.UpstreamErr(502, 0, err.Error()), nil
				}
				break
			}
		}
		return shared.OK(executorStreamResponse{Chunks: chunks})
	}
	go pumpStream(streamID, st, cancel, first)
	return shared.OK(executorStreamResponse{})
}

// pumpStream forwards the already-probed first event, then the rest of the
// stream. On a mid-stream upstream error it closes the host stream with a
// structured 429 (so CPA can fail over / cool down) instead of a bare message.
func pumpStream(streamID string, st engine.Stream, cancel context.CancelFunc, first []byte) {
	var errMsg string
	var errDetail map[string]any
	defer func() {
		_ = st.Close()
		cancel() // bound ctx to the stream lifetime (V3 #10)
		closeHostStream(streamID, errMsg, errDetail)
	}()
	if len(first) > 0 {
		if e := emitHostStream(streamID, frameSSE(first)); e != nil {
			errMsg = e.Error()
			return
		}
	}
	for {
		ev, err := st.NextEvent()
		if len(ev) > 0 {
			if e := emitHostStream(streamID, frameSSE(ev)); e != nil {
				errMsg = e.Error()
				return
			}
		}
		if err != nil {
			if err != io.EOF {
				var ue *engine.UpstreamError
				if errors.As(err, &ue) {
					st2, ra, msg := mapQuotaStatus(ue.Status, ue.Body)
					errMsg = msg
					errDetail = map[string]any{
						"code": "upstream_http_error", "message": msg,
						"http_status": st2, "retry_after_seconds": ra,
					}
				} else {
					errMsg = err.Error()
				}
			}
			return
		}
	}
}

// frameSSE wraps a provider payload into an OpenAI-style SSE "data: ...\n\n",
// normalizing non-standard chunk fields first. Provider upstreams (WorkBuddy,
// CodeArts) emit "finish_reason":"" on every non-terminal chunk; strict clients
// (MangoDisk's Rust parser) treat any non-null/non-stop/non-length value as an
// invalid stream and abort after the first token. OpenAI uses null for
// in-progress chunks, so "" -> null here (V2 MangoDisk fix, restored for all
// cores since WB also hits it).
func frameSSE(payload []byte) []byte {
	return []byte("data: " + string(normalizeChunk(payload)) + "\n\n")
}

// normalizeChunk rewrites finish_reason:"" to null on streamed chunks. "stop"/
// "length"/non-empty values are preserved; non-JSON payloads pass through
// unchanged. Covers both `choices[].finish_reason` and the flat Responses-style
// `finish_reason` some upstream frames use.
func normalizeChunk(payload []byte) []byte {
	t := bytes.TrimSpace(payload)
	if len(t) == 0 || t[0] != '{' {
		return payload
	}
	var obj map[string]any
	if json.Unmarshal(t, &obj) != nil {
		return payload
	}
	changed := false
	if fr, ok := obj["finish_reason"].(string); ok && fr == "" {
		obj["finish_reason"] = nil
		changed = true
	}
	if choices, ok := obj["choices"].([]any); ok {
		for _, rc := range choices {
			if choice, ok := rc.(map[string]any); ok {
				if fr, ok := choice["finish_reason"].(string); ok && fr == "" {
					choice["finish_reason"] = nil
					changed = true
				}
			}
		}
	}
	if !changed {
		return payload
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return payload
	}
	return out
}

func emitHostStream(streamID string, payload []byte) error {
	out, err := shared.HostCallStream("host.stream.emit", shared.MustJSON(map[string]any{"stream_id": streamID, "payload": payload}))
	if err != nil {
		return err
	}
	var v any
	return shared.DecodeResult(out, &v)
}

func closeHostStream(streamID, errMsg string, errDetail map[string]any) {
	body := map[string]any{"stream_id": streamID}
	if errDetail != nil {
		body["error_detail"] = errDetail
	} else if errMsg != "" {
		body["error"] = errMsg
	}
	out, err := shared.HostCallStream("host.stream.close", shared.MustJSON(body))
	if err == nil {
		var v any
		_ = shared.DecodeResult(out, &v)
	}
}

func applyAccountMeta(acc *core.Account, meta map[string]any) {
	if meta == nil {
		return
	}
	if p, ok := meta["proxy_url"].(string); ok {
		// Only override when metadata actually carries a non-empty proxy; an
		// empty/absent value must not clobber the proxy already read from the
		// credential's StorageJSON.
		if p = strings.TrimSpace(p); p != "" {
			acc.ProxyURL = p
		}
	}
}

type executorResponse struct {
	Payload []byte `json:"Payload"`
}

type executorStreamChunk struct {
	Payload []byte `json:"Payload"`
}

type executorStreamResponse struct {
	Chunks []executorStreamChunk `json:"Chunks,omitempty"`
}

// splitLinesBytes splits b on '\n', returning each line (without the newline).
func splitLinesBytes(b []byte) [][]byte {
	var out [][]byte
	start := 0
	for i := 0; i < len(b); i++ {
		if b[i] == '\n' {
			out = append(out, b[start:i])
			start = i + 1
		}
	}
	if start < len(b) {
		out = append(out, b[start:])
	}
	return out
}
