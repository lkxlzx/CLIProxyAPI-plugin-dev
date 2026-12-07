package schedule

// tokenquota.go: public per-account token quota (applies to ALL providers,
// including CodeArts). Config + running usage are persisted inside each auth
// storage doc under the "token_quota" key so they travel with the credential.
//
//   token_quota: {
//     "enabled": bool,
//     "limit_tokens": int,          // 0 => unlimited
//     "period": "monthly"|"daily"|"weekly",
//     "model_limits": {"model": limit},
//     "used_tokens": int, "input_tokens": int, "output_tokens": int, "cached_tokens": int,
//     "models": {"model": {"used_tokens": int, "input_tokens": int, "output_tokens": int, "cached_tokens": int}},
//     "period_start": unix,          // when current period began
//   }

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
)

const tokenQuotaKey = "token_quota"

var quotaMu sync.Mutex

// ledgerMu serialises usage ledger read-modify-write so concurrent usage.handle
// for the same account cannot lose increments. (Distinct from quotaMu which
// guards the persist/write step.)
var ledgerMu sync.Mutex

// tokenQuotaConfig is the persisted per-account quota record.
type tokenQuotaConfig struct {
	Enabled      bool                      `json:"enabled"`
	LimitTokens  int64                     `json:"limit_tokens"`
	Period       string                    `json:"period"`
	ModelLimits  map[string]int64          `json:"model_limits,omitempty"`
	UsedTokens   int64                     `json:"used_tokens"`
	InputTokens  int64                     `json:"input_tokens"`
	OutputTokens int64                     `json:"output_tokens"`
	CachedTokens int64                     `json:"cached_tokens"`
	Models       map[string]*tokenCounters `json:"models,omitempty"`
	PeriodStart  int64                     `json:"period_start,omitempty"`
}

type tokenCounters struct {
	UsedTokens   int64 `json:"used_tokens"`
	InputTokens  int64 `json:"input_tokens"`
	OutputTokens int64 `json:"output_tokens"`
	CachedTokens int64 `json:"cached_tokens"`
	Requests     int64 `json:"requests,omitempty"` // per-model request count (from usage.handle)
}

// quotaView is the UI-facing shape (returned under `account`/`items`).
func (q *tokenQuotaConfig) view() map[string]any {
	if q == nil {
		q = &tokenQuotaConfig{Period: "monthly"}
	}
	models := map[string]any{}
	for name, c := range q.Models {
		models[name] = map[string]any{
			"used_tokens":   c.UsedTokens,
			"input_tokens":  c.InputTokens,
			"output_tokens": c.OutputTokens,
			"cached_tokens": c.CachedTokens,
			"requests":      c.Requests,
			"limit":         q.ModelLimits[name],
		}
	}
	modelUsage := make([]any, 0, len(q.Models))
	for name, c := range q.Models {
		modelUsage = append(modelUsage, map[string]any{"model": name, "used_tokens": c.UsedTokens, "requests": c.Requests})
	}
	limit := q.LimitTokens
	unlimited := limit <= 0
	remaining := int64(-1)
	if !unlimited {
		remaining = limit - q.UsedTokens
		if remaining < 0 {
			remaining = 0
		}
	}
	return map[string]any{
		"enabled":       q.Enabled,
		"limit_tokens":  limit,
		"unlimited":     unlimited,
		"period":        internal.FirstNonEmptyLocal(q.Period, "monthly"),
		"used_tokens":   q.UsedTokens,
		"input_tokens":  q.InputTokens,
		"output_tokens": q.OutputTokens,
		"cached_tokens": q.CachedTokens,
		"remaining":     remaining,
		"model_limits":  q.ModelLimits,
		"models":        models,
		"model_usage":   modelUsage,
		"period_start":  q.PeriodStart,
	}
}

// loadQuota reads the token_quota block from an auth storage doc.
func loadQuota(doc map[string]json.RawMessage) *tokenQuotaConfig {
	q := &tokenQuotaConfig{}
	if raw, ok := doc[tokenQuotaKey]; ok {
		_ = json.Unmarshal(raw, q)
	}
	return q
}

// quotaForIndex loads the quota config for an auth_index.
func quotaForIndex(authIndex string) (*tokenQuotaConfig, error) {
	raw, _, err := hostauth.GetAuth(authIndex)
	if err != nil {
		return nil, err
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	return loadQuota(doc), nil
}

// HandleTokenQuotaGet implements GET /plugins/token-quota: {items:[...]}.
func HandleTokenQuotaGet() internal.ManagementResponse {
	files, err := hostauth.ListAuthFiles()
	if err != nil {
		return internal.JSONResp(http.StatusInternalServerError, map[string]any{"error": err.Error(), "items": []any{}})
	}
	items := make([]map[string]any, 0, len(files))
	for _, e := range files {
		if e.Disabled {
			continue // a disabled account is not routed; don't offer quota controls for it
		}
		q, err := quotaForIndex(e.AuthIndex)
		if err != nil {
			continue
		}
		v := q.view()
		v["auth_index"] = e.AuthIndex
		v["auth_id"] = e.ID
		items = append(items, v)
	}
	return internal.JSONResp(http.StatusOK, map[string]any{"items": items})
}

// HandleTokenQuotaSet implements POST /plugins/token-quota: save config, return {account}.
func HandleTokenQuotaSet(body []byte) internal.ManagementResponse {
	var req struct {
		AuthIndex   string           `json:"auth_index"`
		Enabled     bool             `json:"enabled"`
		LimitTokens int64            `json:"limit_tokens"`
		Period      string           `json:"period"`
		ModelLimits map[string]int64 `json:"model_limits"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return internal.JSONResp(http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
	}
	quotaMu.Lock()
	defer quotaMu.Unlock()
	var qView map[string]any
	err := hostauth.UpdateAuth(req.AuthIndex, func(doc map[string]json.RawMessage) (bool, error) {
		q := loadQuota(doc)
		q.Enabled = req.Enabled
		q.LimitTokens = req.LimitTokens
		q.Period = internal.FirstNonEmptyLocal(req.Period, "monthly")
		q.ModelLimits = req.ModelLimits
		if q.Models == nil {
			q.Models = map[string]*tokenCounters{}
		}
		if q.PeriodStart == 0 {
			q.PeriodStart = time.Now().Unix()
		}
		rawQ, _ := json.Marshal(q)
		doc[tokenQuotaKey] = rawQ
		qView = q.view()
		return true, nil
	})
	if err != nil {
		return internal.JSONResp(http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
	}
	return internal.JSONResp(http.StatusOK, map[string]any{"ok": true, "account": qView})
}

// HandleTokenQuotaReset implements POST /plugins/token-quota/reset: zero usage.
func HandleTokenQuotaReset(body []byte) internal.ManagementResponse {
	var req struct {
		AuthIndex string `json:"auth_index"`
	}
	_ = json.Unmarshal(body, &req)
	quotaMu.Lock()
	defer quotaMu.Unlock()
	err := hostauth.UpdateAuth(req.AuthIndex, func(doc map[string]json.RawMessage) (bool, error) {
		q := loadQuota(doc)
		q.UsedTokens, q.InputTokens, q.OutputTokens, q.CachedTokens = 0, 0, 0, 0
		for _, c := range q.Models {
			c.UsedTokens, c.InputTokens, c.OutputTokens, c.CachedTokens = 0, 0, 0, 0
		}
		q.PeriodStart = time.Now().Unix()
		rawQ, _ := json.Marshal(q)
		doc[tokenQuotaKey] = rawQ
		return true, nil
	})
	if err != nil {
		return internal.JSONResp(http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
	}
	return internal.JSONResp(http.StatusOK, map[string]any{"ok": true, "auth_index": req.AuthIndex})
}

// (RecordUsage / ParsedUsage / UsageFromBody removed: executor no longer
// self-records usage. The host's usage plugin framework calls usage.handle
// (HandleUsageRecord) after every request with the authoritative record — a
// second self-record here double-counted quota.)

// periodElapsed reports whether the quota period has rolled past start.
func periodElapsed(period string, startUnix int64) bool {
	start := time.Unix(startUnix, 0)
	now := time.Now()
	switch strings.ToLower(strings.TrimSpace(period)) {
	case "daily":
		return now.Sub(start) >= 24*time.Hour || now.YearDay() != start.YearDay()
	case "weekly":
		return now.Sub(start) >= 7*24*time.Hour
	default: // monthly
		return now.Month() != start.Month() || now.Year() != start.Year()
	}
}

// quotaLimitExceeded reports whether an account is already over its limit.
func quotaLimitExceeded(authIndex string) bool {
	q, err := quotaForIndex(authIndex)
	if err != nil || q == nil || !q.Enabled || q.LimitTokens <= 0 {
		return false
	}
	return q.UsedTokens >= q.LimitTokens
}

// --- request interception (token quota admission gate) ---------------------
//
// Two entry points, mirroring V2 quota_runtime.go:
//   - request.intercept_after: pre-admission gate. Estimates the request's token
//     cost, adds any in-flight reservations, and terminates with 429 when it would
//     exceed the account/model quota. Reserves the estimate so concurrent
//     in-flight requests can't jointly overrun.
//   - usage.handle: the host reports the ACTUAL token usage after the request;
//     we release the reservation and fold the real numbers into the ledger.

type tokenQuotaReservation struct {
	RequestID string // the id usage.handle will report (also the map key)
	Key       string // account bucket: "uid:<auth_index>"
	Model     string
	Tokens    int64
	ExpiresAt time.Time
}

var (
	quotaResMu        sync.Mutex
	quotaReservations = map[string]tokenQuotaReservation{}
)

// stringFromMetadata reads a trimmed string field from a metadata map.
func stringFromMetadata(md map[string]any, key string) string {
	if md == nil {
		return ""
	}
	s, _ := md[key].(string)
	return strings.TrimSpace(s)
}

// estimateTokenQuotaRequest estimates prompt+max_output tokens for a request.
func estimateTokenQuotaRequest(body []byte) int64 {
	if len(body) == 0 {
		return 8192
	}
	var obj struct {
		MaxTokens           *int64 `json:"max_tokens"`
		MaxCompletionTokens *int64 `json:"max_completion_tokens"`
	}
	_ = json.Unmarshal(body, &obj)
	output := int64(8192)
	if obj.MaxTokens != nil && *obj.MaxTokens > 0 {
		output = *obj.MaxTokens
	} else if obj.MaxCompletionTokens != nil && *obj.MaxCompletionTokens > 0 {
		output = *obj.MaxCompletionTokens
	}
	return EstimateInputTokens(body) + output
}

// EstimateInputTokens estimates the prompt (input) token count for a chat body.
// Language-aware: English ≈ 4 bytes/token, CJK ≈ 3 bytes/token (1 token/char).
// The old flat inputBytes/3 under-counted Chinese badly (V3 #8). Exported for
// executor.count_tokens (V3 #18) so it returns a real estimate, not a stub.
func EstimateInputTokens(body []byte) int64 {
	var obj struct {
		Messages []struct {
			Content any `json:"content"`
		} `json:"messages"`
	}
	_ = json.Unmarshal(body, &obj)
	asciiBytes, nonASCIIBytes := 0, 0
	addText := func(s string) {
		for i := 0; i < len(s); i++ {
			if s[i] < 0x80 {
				asciiBytes++
			} else {
				nonASCIIBytes++
			}
		}
	}
	for _, m := range obj.Messages {
		switch v := m.Content.(type) {
		case string:
			addText(v)
		case []any:
			for _, p := range v {
				if item, ok := p.(map[string]any); ok {
					if text, okT := item["text"].(string); okT {
						addText(text)
					}
				}
			}
		}
		asciiBytes += 16
	}
	return int64(asciiBytes/4 + nonASCIIBytes/3 + 64)
}

// sweepExpiredReservationsLocked deletes every reservation past its expiry. The
// caller must hold quotaResMu. Keeps the map bounded even for reservations that
// are never released by usage.handle (failed/aborted requests, missing ids).
func sweepExpiredReservationsLocked(now time.Time) {
	for id, r := range quotaReservations {
		if r.ExpiresAt.Before(now) {
			delete(quotaReservations, id)
		}
	}
}

func quotaPendingTokens(key, model string, now time.Time) int64 {
	var total int64
	quotaResMu.Lock()
	defer quotaResMu.Unlock()
	sweepExpiredReservationsLocked(now)
	for _, r := range quotaReservations {
		if r.Key != key {
			continue
		}
		if model == "" || r.Model == model {
			total += r.Tokens
		}
	}
	return total
}

func tokenQuotaErrorBody(message string) []byte {
	raw, _ := json.Marshal(map[string]any{
		"error": map[string]any{
			"message": message, "type": "insufficient_quota",
			"code": "workbuddy_token_quota_exceeded", "param": nil,
		},
	})
	return raw
}

// findQuotaKey resolves the quota store key (and loaded config) for an auth from
// auth_index or auth_id. V3 stores quota in the auth doc, so we load it via getAuth.
func findQuotaByAuth(authIndex, authID string) (name string, q *tokenQuotaConfig, ok bool) {
	idx := strings.TrimSpace(authIndex)
	if idx == "" {
		// Fall back to matching authID against the auth list.
		if files, err := hostauth.ListAuthFiles(); err == nil {
			for _, f := range files {
				if authID != "" && f.ID == authID {
					idx = f.AuthIndex
					break
				}
			}
		}
	}
	if idx == "" {
		return "", nil, false
	}
	raw, resp, err := hostauth.GetAuth(idx)
	if err != nil {
		return "", nil, false
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		return "", nil, false
	}
	return resp.Name, loadQuota(doc), true
}

// precheckTokenQuota runs before the upstream call from the executor: returns
// exceeded=true (with a cool-down hint) when the account/model is already over.
func PrecheckTokenQuota(authIndex, authID, model string, body []byte) (bool, int, string) {
	// Normalise the ref to a real auth_index so quota lookup AND the pending-key
	// match the reservations created by intercept_after (keyed on auth_index).
	// The executor passes its auth record ID; the host metadata path passes an
	// auth_index — accept either.
	authIndex = internal.ResolveAuthIndex(internal.FirstNonEmptyLocal(authIndex, authID))
	_, q, ok := findQuotaByAuth(authIndex, "")
	if !ok || q == nil || !q.Enabled {
		return false, 0, ""
	}
	now := time.Now()
	rollQuotaPeriod(q, now)
	m := strings.TrimSpace(model)
	if m == "" {
		m = "unknown"
	}
	estimate := estimateTokenQuotaRequest(body)
	pending := quotaPendingTokens("uid:"+authIndex, m, now)
	if q.LimitTokens > 0 && q.UsedTokens+pending+estimate > q.LimitTokens {
		return true, 60, "WorkBuddy account token quota exceeded for " + m
	}
	if limit := q.ModelLimits[m]; limit > 0 {
		used := int64(0)
		if c := q.Models[m]; c != nil {
			used = c.UsedTokens
		}
		if used+pending+estimate > limit {
			return true, 60, "WorkBuddy model token quota exceeded for " + m
		}
	}
	return false, 0, ""
}

func rollQuotaPeriod(q *tokenQuotaConfig, now time.Time) {
	if q.PeriodStart > 0 && periodElapsed(q.Period, q.PeriodStart) {
		q.UsedTokens, q.InputTokens, q.OutputTokens, q.CachedTokens = 0, 0, 0, 0
		for _, c := range q.Models {
			c.UsedTokens, c.InputTokens, c.OutputTokens, c.CachedTokens = 0, 0, 0, 0
		}
		q.PeriodStart = now.Unix()
	}
	if q.Models == nil {
		q.Models = map[string]*tokenCounters{}
	}
}
