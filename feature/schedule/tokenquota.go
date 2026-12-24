package schedule

// tokenquota.go: public per-account token quota (applies to ALL providers,
// including CodeArts). Config + running usage are persisted inside each auth
// storage doc under the "token_quota" key so they travel with the credential.
//
//   token_quota: {
//     "enabled": bool,
//     "limit_tokens": int,          // 0 => unlimited
//     "period": "monthly"|"daily"|"weekly"|"total",
//     "model_limits": {"model": limit},
//     // lifetime cumulative (never reset by period boundaries)
//     "used_tokens": int, "input_tokens": int, "output_tokens": int, "cached_tokens": int,
//     "models": {"model": {"used_tokens": int, "input_tokens": int, "output_tokens": int, "cached_tokens": int}},
//     // period-window buckets: period -> window key -> counters. The UI/gate
//     // selects the current window instead of rolling the cumulative ledger to 0.
//     "periods": {"daily": {"2026-12-18": {...}}, "monthly": {"2026-12": {...}}, ...},
//     "period_start": unix,          // when the current configuration period began
//   }

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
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
	// Periods stores per-window usage buckets keyed by period ("daily",
	// "monthly", "weekly") and then by window key (CST date/month/week start).
	// The lifetime counters above are never reset; views and gates select the
	// bucket for the configured period instead of rolling the ledger to zero.
	Periods     map[string]map[string]*periodBucket `json:"periods,omitempty"`
	PeriodStart int64                               `json:"period_start,omitempty"`
}

type tokenCounters struct {
	UsedTokens   int64 `json:"used_tokens"`
	InputTokens  int64 `json:"input_tokens"`
	OutputTokens int64 `json:"output_tokens"`
	CachedTokens int64 `json:"cached_tokens"`
	Requests     int64 `json:"requests,omitempty"` // per-model request count (from usage.handle)
}

// periodBucket is one concrete period window's usage. Account totals are
// recomputed from Models (plus Requests) so there is a single source of truth
// inside the bucket and a model row can never diverge from the account total.
type periodBucket struct {
	Requests int64                     `json:"requests,omitempty"`
	Models   map[string]*tokenCounters `json:"models,omitempty"`
}

// periodBucketCounters is a read-only view over a period window: account totals
// plus per-model usage booked inside that window only.
type periodBucketCounters struct {
	UsedTokens   int64
	InputTokens  int64
	OutputTokens int64
	CachedTokens int64
	Requests     int64
	Models       map[string]*tokenCounters
}

func (q *tokenQuotaConfig) ensureMaps() {
	if q.Models == nil {
		q.Models = map[string]*tokenCounters{}
	}
	if q.Periods == nil {
		q.Periods = map[string]map[string]*periodBucket{}
	}
}

// periodBucketKey returns the window key for a period at time t (CST calendar):
// daily -> YYYY-MM-DD, monthly -> YYYY-MM, weekly -> Monday's YYYY-MM-DD (ISO
// week starting Monday), total -> "total". Unknown values default to monthly,
// matching view()/periodElapsed().
func periodBucketKey(period string, t time.Time) string {
	cst := t.In(shared.CSTLoc)
	switch strings.ToLower(strings.TrimSpace(period)) {
	case "total":
		return "total"
	case "daily":
		return cst.Format("2006-01-02")
	case "weekly":
		// Normalize to the Monday of the CST week so the key is stable across
		// the 7-day window regardless of time of day.
		wd := int(cst.Weekday())
		if wd == 0 {
			wd = 7
		}
		monday := cst.AddDate(0, 0, -(wd - 1))
		return monday.Format("2006-01-02")
	default:
		return cst.Format("2006-01")
	}
}

// quotaBucket returns the counters for the period window at now. It never
// mutates or zeroes the lifetime counters. For "total" it is the cumulative
// ledger; otherwise the current window bucket is selected and converted.
func quotaBucket(q *tokenQuotaConfig, now time.Time) *periodBucketCounters {
	if q == nil {
		return &periodBucketCounters{}
	}
	period := strings.ToLower(strings.TrimSpace(q.Period))
	if period == "total" {
		b := &periodBucketCounters{
			UsedTokens: q.UsedTokens, InputTokens: q.InputTokens,
			OutputTokens: q.OutputTokens, CachedTokens: q.CachedTokens,
			Models: map[string]*tokenCounters{},
		}
		for name, c := range q.Models {
			if c == nil {
				continue
			}
			cp := *c
			b.Models[name] = &cp
			b.Requests += c.Requests
		}
		return b
	}
	key := periodBucketKey(period, now)
	b := &periodBucketCounters{Models: map[string]*tokenCounters{}}
	raw := q.Periods[period][key]
	if raw == nil {
		return b
	}
	b.Requests = raw.Requests
	for name, mc := range raw.Models {
		if mc == nil {
			continue
		}
		cp := *mc
		b.Models[name] = &cp
		b.UsedTokens += cp.UsedTokens
		b.InputTokens += cp.InputTokens
		b.OutputTokens += cp.OutputTokens
		b.CachedTokens += cp.CachedTokens
	}
	if b.Requests == 0 {
		for _, mc := range b.Models {
			b.Requests += mc.Requests
		}
	}
	return b
}

// quotaBucketModel returns the per-model counters in the selected period window.
func quotaBucketModel(b *periodBucketCounters, model string) *tokenCounters {
	if b == nil || b.Models == nil {
		return nil
	}
	if c := b.Models[model]; c != nil {
		return c
	}
	for key, c := range b.Models {
		if strings.EqualFold(strings.TrimSpace(key), model) {
			return c
		}
	}
	return nil
}

// quotaAddToBuckets records usage into every period's window bucket for the
// request time t. The lifetime counters are updated by the caller separately.
func quotaAddToBuckets(q *tokenQuotaConfig, t time.Time, total, input, output, cached int64, model string) {
	if q == nil {
		return
	}
	q.ensureMaps()
	name := strings.TrimSpace(model)
	if name == "" {
		name = "unknown"
	}
	for _, period := range []string{"daily", "weekly", "monthly"} {
		key := periodBucketKey(period, t)
		if q.Periods[period] == nil {
			q.Periods[period] = map[string]*periodBucket{}
		}
		b := q.Periods[period][key]
		if b == nil {
			b = &periodBucket{}
			q.Periods[period][key] = b
		}
		b.Requests++
		if b.Models == nil {
			b.Models = map[string]*tokenCounters{}
		}
		row := b.Models[name]
		if row == nil {
			row = &tokenCounters{}
			b.Models[name] = row
		}
		row.UsedTokens += total
		row.InputTokens += input
		row.OutputTokens += output
		row.CachedTokens += cached
		row.Requests++
	}
}

// quotaModelName normalizes an incoming model string to the catalogue/base id
// used as the key in model_limits/models. The host/upstream can carry a
// thinking suffix like "deepseek-v4.1-flash(high)"; configured limits are keyed
// by the base id, so strip the trailing parenthesised suffix before lookup.
func quotaModelName(model string) string {
	m := strings.TrimSpace(model)
	if i := strings.LastIndex(m, "("); i > 0 && strings.HasSuffix(m, ")") {
		m = strings.TrimSpace(m[:i])
	}
	if m == "" {
		return "unknown"
	}
	return m
}

// modelLimitFor resolves a configured per-model limit, matching case-insensitively
// so a limit saved with a different case still applies. It returns the limit and
// the canonical key that owns it (so usage can be booked against the same key).
func modelLimitFor(q *tokenQuotaConfig, model string) (int64, string) {
	if q == nil || len(q.ModelLimits) == 0 {
		return 0, model
	}
	if limit, ok := q.ModelLimits[model]; ok {
		return limit, model
	}
	for key, limit := range q.ModelLimits {
		if strings.EqualFold(strings.TrimSpace(key), model) {
			return limit, strings.TrimSpace(key)
		}
	}
	return 0, model
}

// quotaEffectiveRemaining derives the usable remaining tokens for a model from
// the shared account quota and the model-specific quota. Multiple finite limits
// take the minimum (clamped at 0); when neither limit is finite the result is
// unlimited; an unknown (not-yet-computable) state is reported separately so the
// UI never renders unknown as 0.
type quotaEffective struct {
	Remaining        int64
	Unlimited        bool
	Known            bool
	AccountRemaining int64
	AccountUnlimited bool
	ModelRemaining   int64
	ModelLimit       int64
	ModelUnlimited   bool
	LimitSource      string
}

func quotaEffectiveRemaining(q *tokenQuotaConfig, bucket *periodBucketCounters, model string) quotaEffective {
	out := quotaEffective{Known: true, LimitSource: "unlimited"}
	if q == nil {
		out.Known = false
		return out
	}
	if q.LimitTokens > 0 {
		accRem := q.LimitTokens - bucket.UsedTokens
		if accRem < 0 {
			accRem = 0
		}
		out.AccountRemaining = accRem
	} else {
		out.AccountRemaining = -1
		out.AccountUnlimited = true
	}
	limit, key := modelLimitFor(q, model)
	if limit > 0 {
		used := int64(0)
		if c := quotaBucketModel(bucket, key); c != nil {
			used = c.UsedTokens
		}
		rem := limit - used
		if rem < 0 {
			rem = 0
		}
		out.ModelRemaining = rem
		out.ModelLimit = limit
	} else {
		out.ModelRemaining = -1
		out.ModelUnlimited = true
	}
	switch {
	case out.AccountUnlimited && out.ModelUnlimited:
		out.Unlimited = true
		out.Remaining = -1
		out.LimitSource = "unlimited"
	case out.AccountUnlimited:
		out.Remaining = out.ModelRemaining
		out.LimitSource = "model"
	case out.ModelUnlimited:
		out.Remaining = out.AccountRemaining
		out.LimitSource = "account"
	default:
		out.Remaining = out.AccountRemaining
		if out.ModelRemaining < out.Remaining {
			out.Remaining = out.ModelRemaining
		}
		out.LimitSource = "both"
	}
	return out
}

// quotaView is the UI-facing shape (returned under `account`/`items`). Usage
// fields are filtered to the configured period window (daily = CST day,
// weekly = CST Mon-Sun week, monthly = CST month, total = lifetime cumulative);
// the underlying lifetime ledger in q is never cleared.
func (q *tokenQuotaConfig) view() map[string]any {
	if q == nil {
		q = &tokenQuotaConfig{Period: "monthly"}
	}
	now := shared.NowCST()
	bucket := quotaBucket(q, now)
	// Include every configured per-model limit even before any usage exists, so
	// the panel can show the saved cap immediately instead of falling back to 0.
	models := map[string]any{}
	seen := map[string]bool{}
	addModelRow := func(name string, c *tokenCounters, limit int64) {
		seen[name] = true
		eff := quotaEffectiveRemaining(q, bucket, name)
		models[name] = map[string]any{
			"used_tokens":   c.UsedTokens,
			"input_tokens":  c.InputTokens,
			"output_tokens": c.OutputTokens,
			"cached_tokens": c.CachedTokens,
			"requests":      c.Requests,
			"limit":         limit,
			"limit_tokens":  limit,
			"used_percent":  quotaUsedPercent(c.UsedTokens, limit),
			"status_text":   quotaStatusText(c.UsedTokens, limit),
			"status_key":    quotaStatusKey(c.UsedTokens, limit),
			// Unified availability: the model can use at most the smaller of
			// the shared account remainder and its own remaining quota.
			"effective_remaining": eff.Remaining,
			"effective_unlimited": eff.Unlimited,
			"effective_known":     eff.Known,
			"limit_source":        eff.LimitSource,
			"account_remaining":   eff.AccountRemaining,
			"model_remaining":     eff.ModelRemaining,
		}
	}
	for name, limit := range q.ModelLimits {
		c := quotaBucketModel(bucket, name)
		if c == nil {
			c = &tokenCounters{}
		}
		addModelRow(name, c, limit)
	}
	for name, c := range bucket.Models {
		if seen[name] {
			continue
		}
		addModelRow(name, c, q.ModelLimits[name])
	}
	modelNames := make([]string, 0, len(models))
	for name := range models {
		modelNames = append(modelNames, name)
	}
	sort.Strings(modelNames)
	modelUsage := make([]any, 0, len(modelNames))
	for _, name := range modelNames {
		c := quotaBucketModel(bucket, name)
		if c == nil {
			c = &tokenCounters{}
		}
		limit := q.ModelLimits[name]
		eff := quotaEffectiveRemaining(q, bucket, name)
		modelUsage = append(modelUsage, map[string]any{
			"model":               name,
			"used_tokens":         c.UsedTokens,
			"total_tokens":        c.UsedTokens,
			"input_tokens":        c.InputTokens,
			"output_tokens":       c.OutputTokens,
			"cached_tokens":       c.CachedTokens,
			"requests":            c.Requests,
			"limit":               limit,
			"limit_tokens":        limit,
			"used_percent":        quotaUsedPercent(c.UsedTokens, limit),
			"status_text":         quotaStatusText(c.UsedTokens, limit),
			"status_key":          quotaStatusKey(c.UsedTokens, limit),
			"effective_remaining": eff.Remaining,
			"effective_unlimited": eff.Unlimited,
			"effective_known":     eff.Known,
			"limit_source":        eff.LimitSource,
			"account_remaining":   eff.AccountRemaining,
			"model_remaining":     eff.ModelRemaining,
		})
	}
	limit := q.LimitTokens
	unlimited := limit <= 0
	remaining := int64(-1)
	if !unlimited {
		remaining = limit - bucket.UsedTokens
		if remaining < 0 {
			remaining = 0
		}
	}
	return map[string]any{
		"enabled":             q.Enabled,
		"limit_tokens":        limit,
		"unlimited":           unlimited,
		"period":              internal.FirstNonEmptyLocal(q.Period, "monthly"),
		"period_key":          quotaPeriodKey(q.Period, q.PeriodStart),
		"used_tokens":         bucket.UsedTokens,
		"input_tokens":        bucket.InputTokens,
		"output_tokens":       bucket.OutputTokens,
		"cached_tokens":       bucket.CachedTokens,
		"remaining":           remaining,
		"effective_remaining": remaining,
		"effective_unlimited": unlimited,
		"effective_known":     q.Enabled,
		"used_percent":        quotaUsedPercent(bucket.UsedTokens, limit),
		"remaining_percent":   quotaRemainPercent(bucket.UsedTokens, limit),
		"status_text":         quotaViewStatusText(q.Enabled, limit),
		"model_limits":        q.ModelLimits,
		"models":              models,
		"model_usage":         modelUsage,
		"period_start":        q.PeriodStart,
		// Lifetime cumulative counters are retained for reference/backward
		// compatibility; period-scoped fields above drive limits and display.
		"cumulative_tokens": q.UsedTokens,
		"cumulative_models": q.Models,
	}
}

// parseQuotaTimestamp parses the host UsageRecord.RequestedAt (Go time.Time
// JSON, RFC3339 with nanoseconds/timezone) into a time.Time. Accepts a few
// common serializations as fallbacks; zero/invalid returns ok=false.
func parseQuotaTimestamp(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil && !t.IsZero() {
			return t, true
		}
	}
	return time.Time{}, false
}

// quotaPeriodKey returns the human-readable current period bucket used by the
// panel's "周期 …" label: the CST day (2006-01-02) for daily, the CST month
// (2006-01) for monthly, "week" for weekly, and "total" for the permanent mode.
func quotaPeriodKey(period string, startUnix int64) string {
	now := shared.NowCST()
	switch strings.ToLower(strings.TrimSpace(period)) {
	case "total":
		return "total"
	case "daily":
		return now.Format("2006-01-02")
	case "weekly":
		// Monday of the current CST week, matching periodBucketKey.
		wd := int(now.Weekday())
		if wd == 0 {
			wd = 7
		}
		return now.AddDate(0, 0, -(wd - 1)).Format("2006-01-02")
	default:
		return now.Format("2006-01")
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
	idx := internal.ResolveAuthIndex(req.AuthIndex)
	if idx == "" {
		return internal.JSONResp(http.StatusBadRequest, map[string]any{"ok": false, "error": "auth_index required"})
	}
	var qView map[string]any
	err := hostauth.UpdateAuth(idx, func(doc map[string]json.RawMessage) (bool, error) {
		q := loadQuota(doc)
		prevPeriod := strings.ToLower(strings.TrimSpace(q.Period))
		nextPeriod := strings.ToLower(strings.TrimSpace(req.Period))
		if nextPeriod == "" {
			nextPeriod = "monthly"
		}
		switch nextPeriod {
		case "daily", "weekly", "monthly", "total":
		default:
			return false, fmt.Errorf("unsupported quota period %q", req.Period)
		}
		q.Enabled = req.Enabled
		q.LimitTokens = req.LimitTokens
		q.Period = nextPeriod
		q.ModelLimits = req.ModelLimits
		q.ensureMaps()
		// Changing the period keeps the lifetime ledger and all existing window
		// buckets intact; only the selected window changes. period_start is
		// recorded for diagnostics / display.
		if !strings.EqualFold(strings.ToLower(strings.TrimSpace(nextPeriod)), prevPeriod) || q.PeriodStart == 0 {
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
// It clears both the lifetime counters and the current period window buckets
// (manual reset is explicit; automatic period rollover never clears anything).
func HandleTokenQuotaReset(body []byte) internal.ManagementResponse {
	var req struct {
		AuthIndex string `json:"auth_index"`
	}
	_ = json.Unmarshal(body, &req)
	quotaMu.Lock()
	defer quotaMu.Unlock()
	idx := internal.ResolveAuthIndex(req.AuthIndex)
	if idx == "" {
		return internal.JSONResp(http.StatusBadRequest, map[string]any{"ok": false, "error": "auth_index required"})
	}
	now := time.Now()
	err := hostauth.UpdateAuth(idx, func(doc map[string]json.RawMessage) (bool, error) {
		q := loadQuota(doc)
		q.UsedTokens, q.InputTokens, q.OutputTokens, q.CachedTokens = 0, 0, 0, 0
		for _, c := range q.Models {
			c.UsedTokens, c.InputTokens, c.OutputTokens, c.CachedTokens, c.Requests = 0, 0, 0, 0, 0
		}
		// Clear only the current window for each configured period so past
		// windows remain intact for historical selection.
		for _, period := range []string{"daily", "weekly", "monthly"} {
			if q.Periods[period] != nil {
				delete(q.Periods[period], periodBucketKey(period, now))
			}
		}
		q.PeriodStart = now.Unix()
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
//
// The calendar boundary is computed in CST (shared.CSTLoc), matching the rest
// of the plugin (credit slices, calendar-day math). time.Unix is zone-free,
// but a naive time.Now() comparison would flip the boundary at the host's
// local midnight instead of China midnight.
func periodElapsed(period string, startUnix int64) bool {
	start := time.Unix(startUnix, 0)
	now := time.Now()
	switch strings.ToLower(strings.TrimSpace(period)) {
	case "total":
		return false // permanent cumulative quota: never resets
	case "daily":
		nowCST := now.In(shared.CSTLoc)
		startCST := start.In(shared.CSTLoc)
		return nowCST.YearDay() != startCST.YearDay() || nowCST.Year() != startCST.Year() ||
			nowCST.Format("2006-01-02") != startCST.Format("2006-01-02")
	case "weekly":
		return now.Sub(start) >= 7*24*time.Hour
	default: // monthly
		nowCST := now.In(shared.CSTLoc)
		startCST := start.In(shared.CSTLoc)
		return nowCST.Month() != startCST.Month() || nowCST.Year() != startCST.Year()
	}
}

// quotaLimitExceeded reports whether an account is already over its limit in
// the currently configured period window.
func quotaLimitExceeded(authIndex string) bool {
	q, err := quotaForIndex(authIndex)
	if err != nil || q == nil || !q.Enabled || q.LimitTokens <= 0 {
		return false
	}
	bucket := quotaBucket(q, time.Now())
	return bucket.UsedTokens >= q.LimitTokens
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

// PrecheckTokenQuota runs before the upstream call from the executor: returns
// exceeded=true (with a cool-down hint) when the account/model is already over.
// The shared account remainder and the model-specific remainder are both
// checked; the effective remainder is the smaller of the two.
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
	// Select usage for the configured period window. The lifetime ledger is not
	// rolled/zeroed here.
	bucket := quotaBucket(q, now)
	m := quotaModelName(model)
	estimate := estimateTokenQuotaRequest(body)
	pending := quotaPendingTokens("uid:"+authIndex, "", now)
	accountExceeded := false
	if q.LimitTokens > 0 && bucket.UsedTokens+pending+estimate > q.LimitTokens {
		accountExceeded = true
	}
	modelExceeded := false
	if limit, key := modelLimitFor(q, m); limit > 0 {
		used := int64(0)
		if c := quotaBucketModel(bucket, key); c != nil {
			used = c.UsedTokens
		}
		modelPending := quotaPendingTokens("uid:"+authIndex, key, now)
		if used+modelPending+estimate > limit {
			modelExceeded = true
		}
	}
	if accountExceeded && modelExceeded {
		return true, 60, "WorkBuddy account and model token quota exceeded for " + m
	}
	if accountExceeded {
		return true, 60, "WorkBuddy account token quota exceeded for " + m
	}
	if modelExceeded {
		return true, 60, "WorkBuddy model token quota exceeded for " + m
	}
	return false, 0, ""
}

// quotaUsedPercent is the clamped used/limit percentage (0 when unlimited/0).
func quotaUsedPercent(used, limit int64) float64 {
	if limit <= 0 {
		return 0
	}
	pct := float64(used) / float64(limit) * 100
	if pct > 100 {
		pct = 100
	}
	if pct < 0 {
		pct = 0
	}
	return pct
}

// quotaRemainPercent is the clamped remaining/limit percentage.
func quotaRemainPercent(used, limit int64) float64 {
	if limit <= 0 {
		return 100
	}
	pct := float64(limit-used) / float64(limit) * 100
	if pct > 100 {
		pct = 100
	}
	if pct < 0 {
		pct = 0
	}
	return pct
}

func quotaStatusKey(used, limit int64) string {
	if limit > 0 && used >= limit {
		return "exhausted"
	}
	if limit > 0 && float64(used) >= float64(limit)*0.8 {
		return "warn"
	}
	return "ok"
}

func quotaStatusText(used, limit int64) string {
	if limit > 0 && used >= limit {
		return "已超限"
	}
	if limit > 0 && float64(used) >= float64(limit)*0.8 {
		return "接近限额"
	}
	return "正常"
}

func quotaViewStatusText(enabled bool, limit int64) string {
	if !enabled {
		return "未启用"
	}
	if limit > 0 {
		return "正常"
	}
	return "不限制"
}
