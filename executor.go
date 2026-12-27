package main

// executor.execute / executor.execute_stream / count_tokens.
// Classify provider → core.ParseCredential → core.SpecChat → engine.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/feature/cooldown"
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
	// Refresh account data in the background without evicting the model limits
	// used by this request while the new catalogue is in flight.
	internal.OnAccountRequestHit(authIndex, acc, false)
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
	// Only the executor owns an attempt. Release on every synchronous exit;
	// the stream pump takes ownership only after successful preflight.
	lease, retryAfter, quotaMsg := schedule.AdmitTokenQuota(authIndex, model, body)
	if quotaMsg != "" {
		return shared.UpstreamErr(429, retryAfter, quotaMsg), nil
	}
	defer func() { lease.Release() }()
	// Credits-floor admission: when the account's remaining credits have fallen
	// to its configured floor, reject with 429 so CPA fails over instead of
	// draining the account to zero. Checked AFTER quota: an over-quota account is
	// the more specific diagnosis. Non-blocking (cached balance); an unknown
	// balance passes through so one upstream hiccup can't park every account.
	if exceeded, retryAfter, msg := floor.PrecheckCreditsFloor(authIndex, acc); exceeded {
		internal.RecordAccountRequestStatus(acc, authIndex, "", internal.ClassifyStatus(429), 429, msg)
		return shared.UpstreamErr(429, retryAfter, msg), nil
	}
	// Cooldown admission: if this (account, model) is cooling down from an
	// upstream-supplied hint (retry_after / resetAt), return 429 with the exact
	// remaining seconds so the host fails over to another account instead of
	// sending the request upstream or making the client wait.
	if active, remaining, entry := cooldown.Check(authIndex, model, time.Now()); active {
		ra := cooldown.SecondsUntil(remaining)
		reason := "model cooling down until " + entry.Until.In(shared.CSTLoc).Format("2006-01-02 15:04:05") +
			" UTC+8 (" + entry.Category
		if entry.Code != "" {
			reason += " code=" + entry.Code
		}
		reason += ")"
		internal.RecordAccountRequestStatus(acc, authIndex, "", internal.ClassifyStatus(429), 429, reason)
		return shared.UpstreamErr(429, ra, reason), nil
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

	owner := &core.Account{Provider: acc.Provider, UID: acc.UID}
	if !stream {
		return runNonStream(owner, spec, authIndex, model)
	}
	return runStreamWithLease(owner, req.StreamID, spec, authIndex, model, func() *schedule.QuotaLease {
		owned := lease
		lease = nil
		return owned
	})
}

func runNonStream(owner *core.Account, spec *engine.RequestSpec, authIndex, model string) ([]byte, error) {
	ctx, cancel := internal.ReqCtxFor(spec.Timeout)
	defer cancel()
	out, status, err := internal.Eng.Do(ctx, *spec)
	if err == nil {
		switch {
		case status >= 400:
			err = &engine.UpstreamError{Status: status, Body: out}
		case looksLikeSSE(out):
			// Providers force stream:true even for buffered requests. Reuse the
			// very same stateful decoder as OpenStream, including its errors.
			out, err = decodeChatCompletion(out, model, spec.Decoder)
		default:
			if code, _ := embeddedError(out); code != "" {
				err = &engine.UpstreamError{Status: status, Body: out}
			} else if !json.Valid(out) {
				err = errors.New("invalid or empty chat response")
			}
		}
	}
	if err != nil {
		st, ra, msg := recordStreamError(owner, authIndex, model, err)
		return shared.UpstreamErr(st, ra, msg), nil
	}
	internal.RecordAccountRequestStatus(owner, authIndex, "", "ok", status, "")
	return shared.OK(executorResponse{Payload: out})
}

// embeddedError reports a business error carried inside an HTTP-200 body.
// Keep the body itself intact: callers need the full envelope for status mapping,
// including WorkBuddy's msg, extError and retry_policy fields.
func embeddedError(body []byte) (code, message string) {
	var obj struct {
		Error     json.RawMessage `json:"error"`
		ExtError  json.RawMessage `json:"extError"`
		ErrorCode json.RawMessage `json:"error_code"`
		Code      json.RawMessage `json:"code"`
		Message   string          `json:"message"`
		Msg       string          `json:"msg"`
		ErrorMsg  string          `json:"error_msg"`
		Choices   []any           `json:"choices"`
		Output    []any           `json:"output"`
	}
	if json.Unmarshal(body, &obj) != nil {
		return "", ""
	}
	msg := shared.FirstNonEmpty(obj.ErrorMsg, obj.Message, obj.Msg)
	// Explicit errors take precedence even if a gateway includes partial choices.
	for _, raw := range []json.RawMessage{obj.Error, obj.ExtError} {
		t := bytes.TrimSpace(raw)
		if len(t) == 0 || bytes.Equal(t, []byte("null")) || bytes.Equal(t, []byte("false")) {
			continue
		}
		var detail struct {
			Code    json.RawMessage `json:"code"`
			Message string          `json:"message"`
			Msg     string          `json:"msg"`
			Type    string          `json:"type"`
		}
		if json.Unmarshal(t, &detail) == nil {
			message = shared.FirstNonEmpty(detail.Message, detail.Msg, msg)
			code = shared.FirstNonEmpty(nonzeroErrorCode(detail.Code), nonzeroErrorCode(obj.ErrorCode), nonzeroErrorCode(obj.Code), detail.Type, "upstream_error")
			return code, message
		}
		var text string
		if json.Unmarshal(t, &text) == nil && text != "" {
			return "upstream_error", shared.FirstNonEmpty(text, msg)
		}
	}
	// Normal chunks may echo a benign code/message; do not change their handling.
	if len(obj.Choices) > 0 || len(obj.Output) > 0 {
		return "", ""
	}
	if c := shared.FirstNonEmpty(nonzeroErrorCode(obj.ErrorCode), nonzeroErrorCode(obj.Code)); c != "" {
		return c, msg
	}
	if msg != "" {
		return "upstream_error", msg
	}
	return "", ""
}

func nonzeroErrorCode(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		if text != "" && text != "0" && !strings.EqualFold(text, "ok") {
			return text
		}
		return ""
	}
	var number json.Number
	if json.Unmarshal(raw, &number) == nil {
		if n, err := number.Float64(); err == nil && n != 0 {
			return number.String()
		}
	}
	return ""
}

// mapQuotaStatus rewrites an upstream error into the status CPA should act on,
// plus a per-error cooldown hint. Returns (status, retryAfterSeconds, message).
//
// Cooldown hints come ONLY from the upstream response itself (retry_policy.retry_after
// or resetAt); when the upstream supplies no time hint the retryAfter is 0 and no
// cooldown is recorded. The mapping only reclassifies statuses so CPA fails over
// instead of surfacing the upstream error to the client:
//   - CodeArts 400 concurrent-session / credits-exhausted → 429 (failover).
//   - Caller-shape 400s (bad params, etc.) stay 400 — every account would reject
//     the same body, so failover is useless.
//   - Overloaded 502/503/504 → 429.
func mapQuotaStatus(status int, body []byte) (mappedStatus int, retryAfter int, message string) {
	// Classification may replace the human summary (e.g. overload -> 429), but
	// must retain the gateway's original msg/code/extError for diagnosis. Apply
	// the same redaction/size bound as the existing upstream-body error path.
	defer func() {
		if code, _ := embeddedError(body); code != "" {
			detail := shared.Truncate(shared.RedactSecrets(string(body)), 300)
			if !strings.Contains(message, detail) {
				message += ": " + detail
			}
		}
	}()
	now := time.Now()
	parsed := cooldown.Parse(status, body, "", now)
	retryFromUpstream := func() int {
		if parsed.UntilSet {
			return cooldown.SecondsUntil(parsed.Until.Sub(now))
		}
		return 0
	}
	s := string(body)
	low := strings.ToLower(s)
	if strings.Contains(s, "TM.00001041") ||
		strings.Contains(s, "并发会话数已达上限") ||
		strings.Contains(low, "concurrent session") {
		return 429, retryFromUpstream(), "codearts concurrent session limit — failing over"
	}
	if strings.Contains(s, "TM.00001050") ||
		strings.Contains(s, "积分已耗尽") ||
		strings.Contains(s, "积分不足") ||
		strings.Contains(low, "credits exhausted") ||
		strings.Contains(low, "credit exhausted") ||
		strings.Contains(low, "insufficient credit") ||
		strings.Contains(low, "out of quota") ||
		strings.Contains(low, "quota exhausted") {
		return 429, retryFromUpstream(), "codearts credits exhausted — failing over"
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
	// Reclassify to 429 so CPA fails over, carrying the server's own retry_after
	// (0 when absent — no invented cooldown).
	if status == 502 || status == 503 || status == 504 ||
		strings.Contains(low, "overloaded_error") ||
		strings.Contains(low, "upstream service temporarily unavailable") ||
		strings.Contains(low, "502001") {
		return 429, retryFromUpstream(), "upstream overloaded — backing off"
	}
	switch status {
	case 429:
		return 429, retryFromUpstream(), shared.Truncate(shared.RedactSecrets(s), 300)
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

// recordUpstreamCooldown parses the upstream error and, when it carries an
// explicit cooldown hint, records a per-(account,model) cooldown so subsequent
// requests for that same model on this account fail over without hitting
// upstream. Safe to call for any error body; a no-op when no hint is present.
func recordUpstreamCooldown(authIndex, model string, status int, body []byte) {
	now := time.Now()
	parsed := cooldown.Parse(status, body, model, now)
	if parsed.UntilSet {
		cooldown.Mark(authIndex, model, parsed, now)
	}
}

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
	now := time.Now()
	p := cooldown.Parse(0, body, "", now)
	if !p.UntilSet {
		return 0, false
	}
	sec := cooldown.SecondsUntil(p.Until.Sub(now))
	if sec <= 0 {
		return 0, false
	}
	return sec, true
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

// collapseSSEToChatCompletion preserves the generic caller's JSON-in/JSON-out
// contract. The executor uses decodeChatCompletion for typed provider errors.
func collapseSSEToChatCompletion(body []byte, model string) []byte {
	if !looksLikeSSE(body) {
		return body
	}
	out, err := decodeChatCompletion(body, model, shared.SSEDecoder)
	var upstream *engine.UpstreamError
	if errors.As(err, &upstream) {
		return upstream.Body
	}
	if err != nil {
		return shared.MustJSON(map[string]any{"error": map[string]any{
			"code": "sse_decode_error", "message": err.Error(),
		}})
	}
	return out
}

func decodeChatCompletion(body []byte, model string, decode engine.StreamDecoder) ([]byte, error) {
	if decode == nil {
		decode = shared.SSEDecoder
	}
	done := false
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

	r := bufio.NewReader(bytes.NewReader(body))
	for {
		data, err := decode(r)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if len(data) == 0 {
			continue
		}
		if shared.IsDonePayload(data) {
			done = true
			continue // still inspect trailing frames for errors
		}
		if code, _ := embeddedError(data); code != "" {
			return nil, &engine.UpstreamError{Status: 200, Body: data}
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
						Index    *int   `json:"index"`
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
		if err := json.Unmarshal(data, &chunk); err != nil {
			return nil, errors.New("invalid chat completion SSE event")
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
			for i, tc := range ch.Delta.ToolCalls {
				// Full message.tool_calls can omit the streaming index.
				if tc.Index != nil {
					i = *tc.Index
				}
				acc, ok := tcIndex[i]
				if !ok {
					acc = map[string]any{"index": i, "type": "function", "function": map[string]any{"name": "", "arguments": ""}}
					tcIndex[i] = acc
					tcOrder = append(tcOrder, i)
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
	if strings.TrimSpace(content.String()) == "" && strings.TrimSpace(reasoning.String()) == "" && len(tcOrder) == 0 {
		return nil, errors.New("SSE response has no assistant content or tool calls")
	}
	if finish == "" {
		if !done {
			return nil, errors.New("SSE response ended without a completion signal")
		}
		finish = "stop"
		if len(tcOrder) > 0 {
			finish = "tool_calls"
		}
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
	return json.Marshal(resp)
}

func runStream(streamID string, spec *engine.RequestSpec, authID, model string) ([]byte, error) {
	return runStreamWithLease(nil, streamID, spec, authID, model, func() *schedule.QuotaLease { return nil })
}

func runStreamWithLease(owner *core.Account, streamID string, spec *engine.RequestSpec, authID, model string, takeLease func() *schedule.QuotaLease) ([]byte, error) {
	// Streams are long-lived, so a fixed WithTimeout would kill them prematurely.
	// Use WithCancel bound to the stream's lifetime: cancel on Close/EOF so a
	// disconnected client/host actually cancels the upstream request (V3 #10).
	// The engine's idle watchdog still bounds a stalled stream independently.
	ctx, cancel := context.WithCancel(context.Background())
	st, err := internal.Eng.OpenStream(ctx, *spec)
	if err != nil {
		cancel()
		st2, ra, msg := recordStreamError(owner, authID, model, err)
		return shared.UpstreamErr(st2, ra, msg), nil
	}
	// Probe the first event BEFORE announcing the stream to the host. This
	// reproduces V2's preflight: if the upstream reports a business error in its
	// first SSE frame (CodeArts TM.00001041/TM.00001050 on HTTP 200) or closes
	// with no payload at all, we surface a failover-worthy error instead of
	// opening a host stream that immediately ends as an opaque empty_stream.
	var first []byte
	var firstErr error
	for {
		first, firstErr = nextStreamEvent(st)
		if firstErr != nil || len(first) > 0 {
			break
		}
		// empty keep-alive frame; keep reading
	}
	if firstErr != nil {
		st.Close()
		cancel()
		st2, ra, msg := recordStreamError(owner, authID, model, firstErr)
		return shared.UpstreamErr(st2, ra, msg), nil
	}
	internal.RecordAccountRequestStatus(owner, authID, "", "ok", 200, "")

	if strings.TrimSpace(streamID) == "" {
		// No host stream bridge: buffer chunks and return them.
		chunks := []executorStreamChunk{{Payload: frameSSE(first)}}
		for {
			ev, err := nextStreamEvent(st)
			if len(ev) > 0 {
				chunks = append(chunks, executorStreamChunk{Payload: frameSSE(ev)})
			}
			if err != nil {
				st.Close()
				cancel()
				if err != io.EOF {
					st2, ra, msg := recordStreamError(owner, authID, model, err)
					return shared.UpstreamErr(st2, ra, msg), nil
				}
				break
			}
		}
		return shared.OK(executorStreamResponse{Chunks: chunks})
	}
	lease := takeLease()
	go func() {
		defer lease.Release()
		pumpStream(owner, streamID, st, cancel, first, authID, model)
	}()
	return shared.OK(executorStreamResponse{})
}

// nextStreamEvent checks every decoded payload, including errors after a role
// or content frame. Decoder-provided errors retain their original status/body.
func nextStreamEvent(st engine.Stream) ([]byte, error) {
	ev, err := st.NextEvent()
	var ue *engine.UpstreamError
	if errors.As(err, &ue) {
		return nil, err
	}
	if code, _ := embeddedError(ev); code != "" {
		return nil, &engine.UpstreamError{Status: 200, Body: ev}
	}
	return ev, err
}

func recordStreamError(owner *core.Account, authID, model string, err error) (int, int, string) {
	var ue *engine.UpstreamError
	if errors.As(err, &ue) {
		st, ra, msg := mapQuotaStatus(ue.Status, ue.Body)
		recordUpstreamCooldown(authID, model, ue.Status, ue.Body)
		internal.RecordAccountRequestStatus(owner, authID, "", internal.ClassifyStatus(st), st, string(ue.Body))
		return st, ra, msg
	}
	internal.RecordAccountRequestStatus(owner, authID, "", "error", 502, err.Error())
	return 502, 0, err.Error()
}

// pumpStream forwards the preflighted event and closes the host stream with a
// structured failure if any later payload or decoder reports an error.
func pumpStream(owner *core.Account, streamID string, st engine.Stream, cancel context.CancelFunc, first []byte, authID, model string) {
	pumpStreamToModel(owner, st, cancel, first, authID, model,
		func(payload []byte) error { return emitHostStream(streamID, payload) },
		func(msg string, detail map[string]any) { closeHostStream(streamID, msg, detail) })
}

// Callbacks keep stream lifetime/error handling testable without host RPC.
func pumpStreamTo(st engine.Stream, cancel context.CancelFunc, first []byte, authID string,
	emit func([]byte) error, closeStream func(string, map[string]any)) {
	pumpStreamToModel(nil, st, cancel, first, authID, "", emit, closeStream)
}

func pumpStreamToModel(owner *core.Account, st engine.Stream, cancel context.CancelFunc, first []byte, authID, model string,
	emit func([]byte) error, closeStream func(string, map[string]any)) {
	var errMsg string
	var errDetail map[string]any
	defer func() {
		_ = st.Close()
		cancel()
		closeStream(errMsg, errDetail)
	}()
	fail := func(err error) {
		st2, ra, msg := recordStreamError(owner, authID, model, err)
		errMsg = msg
		errDetail = map[string]any{
			"code": "upstream_http_error", "message": msg,
			"http_status": st2, "retry_after_seconds": ra,
		}
	}
	if code, _ := embeddedError(first); code != "" {
		fail(&engine.UpstreamError{Status: 200, Body: first})
		return
	}
	if len(first) > 0 {
		if e := emit(frameSSE(first)); e != nil {
			errMsg = e.Error()
			return
		}
	}
	for {
		ev, err := nextStreamEvent(st)
		if len(ev) > 0 {
			if e := emit(frameSSE(ev)); e != nil {
				errMsg = e.Error()
				return
			}
		}
		if err != nil {
			if err != io.EOF {
				fail(err)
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
