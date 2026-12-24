package schedule

// intercept.go: token-quota request interception + usage accounting. Implements
// the ABI methods request.intercept_after and usage.handle so token quota is
// enforced (429 terminate) and exact host-reported usage is folded into each
// account ledger. Ported from quota_intercept.go.

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// RequestInterceptResponse mirrors pluginapi.RequestInterceptResponse.
type RequestInterceptResponse struct {
	Path            string      `json:"path,omitempty"`
	Headers         http.Header `json:"Headers,omitempty"`
	Body            []byte      `json:"Body,omitempty"`
	Terminate       bool        `json:"Terminate,omitempty"`
	StatusCode      int         `json:"StatusCode,omitempty"`
	ResponseHeaders http.Header `json:"ResponseHeaders,omitempty"`
	ResponseBody    []byte      `json:"ResponseBody,omitempty"`
}

// HandleInterceptAfter is the token-quota admission gate (request.intercept_after).
func HandleInterceptAfter(raw []byte) ([]byte, error) {
	var req struct {
		RequestID string         `json:"RequestID"`
		Model     string         `json:"Model"`
		Body      []byte         `json:"Body"`
		Metadata  map[string]any `json:"Metadata"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			return shared.OK(RequestInterceptResponse{})
		}
	}
	authIndex := stringFromMetadata(req.Metadata, "selected_auth_index")
	authID := stringFromMetadata(req.Metadata, "selected_auth_id")
	// Resolve to a real auth_index FIRST. The host may send only
	// selected_auth_id, or a file id in the index field; using the raw value as
	// the reservation key made every such request collapse onto "uid:" (empty
	// index) and diverge from PrecheckTokenQuota's resolved key, so pending
	// tokens were cross-counted across accounts or not counted at all.
	authIndex = internal.ResolveAuthIndex(internal.FirstNonEmptyLocal(authIndex, authID))
	if authIndex == "" {
		// Cannot attribute this request to an account: nothing to gate or reserve.
		return shared.OK(RequestInterceptResponse{})
	}
	_, q, ok := findQuotaByAuth(authIndex, "")
	if !ok || q == nil || !q.Enabled {
		return shared.OK(RequestInterceptResponse{})
	}
	now := time.Now()
	bucket := quotaBucket(q, now)
	model := quotaModelName(req.Model)
	key := "uid:" + authIndex
	estimate := estimateTokenQuotaRequest(req.Body)
	limit, limitKey := modelLimitFor(q, model)
	// Pending reservations are booked under the canonical model key. The account
	// gate must count ALL in-flight requests for the account (any model); the
	// per-model gate counts only the matching model's reservations.
	pending := quotaPendingTokens(key, "", now)
	modelPending := quotaPendingTokens(key, limitKey, now)
	accountExceeded := q.LimitTokens > 0 && bucket.UsedTokens+pending+estimate > q.LimitTokens
	modelExceeded := false
	if limit > 0 {
		used := int64(0)
		if c := quotaBucketModel(bucket, limitKey); c != nil {
			used = c.UsedTokens
		}
		modelExceeded = used+modelPending+estimate > limit
	}
	if accountExceeded && modelExceeded {
		return shared.OK(RequestInterceptResponse{
			Terminate: true, StatusCode: 429,
			ResponseHeaders: http.Header{"Content-Type": []string{"application/json; charset=utf-8"}},
			ResponseBody:    tokenQuotaErrorBody("WorkBuddy account and model token quota exceeded for " + model),
		})
	}
	if accountExceeded {
		return shared.OK(RequestInterceptResponse{
			Terminate: true, StatusCode: 429,
			ResponseHeaders: http.Header{"Content-Type": []string{"application/json; charset=utf-8"}},
			ResponseBody:    tokenQuotaErrorBody("WorkBuddy account token quota exceeded for " + model),
		})
	}
	if modelExceeded {
		return shared.OK(RequestInterceptResponse{
			Terminate: true, StatusCode: 429,
			ResponseHeaders: http.Header{"Content-Type": []string{"application/json; charset=utf-8"}},
			ResponseBody:    tokenQuotaErrorBody("WorkBuddy model token quota exceeded for " + limitKey),
		})
	}
	// Reserve the estimate against this account so concurrent in-flight requests
	// don't over-admit. usage.handle releases the reservation by RequestID, so the
	// map key MUST be that same RequestID — keying by account instead left every
	// real reservation unreachable and it only cleared after the TTL, inflating
	// pending and tripping false 429s.
	//
	// With no RequestID there is no future report to correlate with: we still want
	// concurrent-request protection within this request's lifetime, so record a
	// synthetic entry carrying the account Key (counted by quotaPendingTokens) and
	// a short TTL. It is swept on the next intercept after it expires.
	reqID := strings.TrimSpace(req.RequestID)
	ttl := 15 * time.Minute
	if reqID == "" {
		reqID = "nores|" + key + "|" + now.UTC().Format("20060102150405.000000000")
		ttl = 60 * time.Second
	}
	quotaResMu.Lock()
	sweepExpiredReservationsLocked(now)
	quotaReservations[reqID] = tokenQuotaReservation{RequestID: reqID, Key: key, Model: model, Tokens: estimate, ExpiresAt: now.Add(ttl)}
	quotaResMu.Unlock()
	return shared.OK(RequestInterceptResponse{})
}

// HandleUsageRecord folds host-reported actual usage into the ledger
// (usage.handle). Releases the reservation keyed by RequestID.
func HandleUsageRecord(raw []byte) ([]byte, error) {
	var rec struct {
		RequestID string `json:"RequestID"`
		AuthID    string `json:"AuthID"`
		AuthIndex string `json:"AuthIndex"`
		Model     string `json:"Model"`
		Alias     string `json:"Alias"`
		Failed    bool   `json:"Failed"`
		// RequestedAt is when the host received the request (time.Time JSON
		// RFC3339). Bucketing by this timestamp keeps usage in the correct CST
		// day/week/month bucket even when the usage callback is delayed past a
		// boundary. Older hosts omit it → fall back to receipt time.
		RequestedAt string `json:"RequestedAt"`
		Detail      struct {
			InputTokens         int64 `json:"InputTokens"`
			OutputTokens        int64 `json:"OutputTokens"`
			ReasoningTokens     int64 `json:"ReasoningTokens"`
			CachedTokens        int64 `json:"CachedTokens"`
			CacheReadTokens     int64 `json:"CacheReadTokens"`
			CacheCreationTokens int64 `json:"CacheCreationTokens"`
			TotalTokens         int64 `json:"TotalTokens"`
		} `json:"Detail"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &rec) != nil {
		return shared.OK(map[string]any{})
	}
	quotaResMu.Lock()
	delete(quotaReservations, strings.TrimSpace(rec.RequestID))
	sweepExpiredReservationsLocked(time.Now())
	quotaResMu.Unlock()

	total := rec.Detail.TotalTokens
	if total <= 0 {
		total = rec.Detail.InputTokens + rec.Detail.OutputTokens
	}
	if total <= 0 {
		return shared.OK(map[string]any{})
	}
	model := strings.TrimSpace(rec.Model)
	if model == "" {
		model = strings.TrimSpace(rec.Alias)
	}
	model = quotaModelName(model)
	cached := rec.Detail.CachedTokens
	if cached == 0 {
		cached = rec.Detail.CacheReadTokens + rec.Detail.CacheCreationTokens
	}
	// Serialise the whole read-modify-write ledger update: concurrent usage.handle
	// for the same account would otherwise each load the same baseline and the
	// later persist would drop the earlier increments (lost update).
	ledgerMu.Lock()
	defer ledgerMu.Unlock()
	// Resolve the credential to a real auth_index (host reports AuthID/AuthIndex;
	// either may be an index or a file id).
	idx := internal.ResolveAuthIndex(internal.FirstNonEmptyLocal(strings.TrimSpace(rec.AuthIndex), strings.TrimSpace(rec.AuthID)))
	if idx == "" {
		return shared.OK(map[string]any{})
	}
	now := time.Now()
	// Bucket the usage by the request's received time (CST day/week/month),
	// falling back to now when the host did not report RequestedAt.
	usedAt := now
	if t, ok := parseQuotaTimestamp(rec.RequestedAt); ok {
		usedAt = t
	}
	err := hostauth.UpdateAuth(idx, func(doc map[string]json.RawMessage) (bool, error) {
		q := loadQuota(doc)
		q.ensureMaps()
		// Lifetime cumulative ledger is always updated (never zeroed on period
		// boundaries).
		q.UsedTokens += total
		q.InputTokens += rec.Detail.InputTokens
		q.OutputTokens += rec.Detail.OutputTokens
		q.CachedTokens += cached
		// Book usage against the canonical configured model key when one exists
		// (case/whitespace differences in the reported model must not fragment
		// the ledger and hide usage from the configured limit).
		bookKey := model
		if _, key := modelLimitFor(q, model); key != "" {
			bookKey = key
		}
		c := q.Models[bookKey]
		if c == nil {
			c = &tokenCounters{}
			q.Models[bookKey] = c
		}
		c.UsedTokens += total
		c.InputTokens += rec.Detail.InputTokens
		c.OutputTokens += rec.Detail.OutputTokens
		c.CachedTokens += cached
		c.Requests++
		// Period-window buckets: daily / weekly / monthly filtered by usedAt.
		quotaAddToBuckets(q, usedAt, total, rec.Detail.InputTokens, rec.Detail.OutputTokens, cached, bookKey)
		rawQ, _ := json.Marshal(q)
		doc[tokenQuotaKey] = rawQ
		return true, nil
	})
	if err != nil {
		return shared.OK(map[string]any{})
	}
	// Request completed and consumed tokens: force a full event-driven refresh
	// of this account's cached data (credits, info, models, check-in, ledger,
	// growth) so the frontend sees the new balance on its next poll instead of
	// waiting for a TTL to expire.
	internal.WarmAccountFromAuthIndex(idx)
	return shared.OK(map[string]any{})
}
