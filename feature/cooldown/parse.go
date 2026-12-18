// Package cooldown: upstream-driven per-(account,model) cooldown ledger.
//
// When an upstream response carries an explicit cooldown hint — retry_policy.retry_after
// (seconds) or resetAt (unix seconds, or an equivalent UTC+8 text timestamp in the
// message) — the plugin records that model as cooling down until that exact
// instant and refuses to send further requests for it during the window. The
// executor entry returns the remaining seconds to the host so CPA fails over to
// another credential instead of waiting.
//
// The cooldown duration is NEVER invented: if the upstream gave no time hint,
// nothing is recorded. The only permitted adjustment is a hard ceiling
// (maxCooldown) so a pathological resetAt cannot lock a model forever.
package cooldown

import (
	"encoding/json"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// Categories of upstream failures that carry a cooldown hint.
const (
	CategoryServerError    = "server_error"     // code 10000 / invoke model error
	CategoryRateLimitBusy  = "rate_limit_busy"  // code 14003 / too many requests / model busy
	CategoryRateLimitReset = "rate_limit_reset" // code 6004 / usage frequency limit with resetAt
)

// MaxCooldown caps any single cooldown window. Deliberately generous: only
// guards against a malformed/absurd resetAt (e.g. year 2099) parking a model
// permanently. It never lengthens a shorter upstream hint.
const MaxCooldown = 24 * time.Hour

// Parsed is the result of classifying one upstream error response.
type Parsed struct {
	Category string
	Code     string
	Model    string
	// Until is the absolute instant the cooldown ends. Valid only when UntilSet.
	Until time.Time
	// UntilSet reports whether the upstream actually supplied a usable time hint.
	// When false the caller must NOT record a cooldown (never invent a duration).
	UntilSet bool
	Capped   bool
	RawMsg   string
}

// NormalizeModel is the shared canonical model key: trims whitespace and strips a
// trailing parenthesised thinking suffix, e.g. "deepseek-v4.1-flash(high)" ->
// "deepseek-v4.1-flash". Matches feature/schedule.quotaModelName so the cooldown
// key lines up with the other per-model ledgers.
func NormalizeModel(model string) string {
	m := strings.TrimSpace(model)
	if i := strings.LastIndex(m, "("); i > 0 && strings.HasSuffix(m, ")") {
		m = strings.TrimSpace(m[:i])
	}
	if m == "" {
		return "unknown"
	}
	return m
}

// utc8TimestampRe matches the "YYYY-MM-DD HH:MM:SS UTC+8" timestamp embedded in
// the 6004 message text, used only when resetAt is absent.
var utc8TimestampRe = regexp.MustCompile(`(\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2})\s*UTC\+8`)

// Parse classifies an upstream error body and resolves its cooldown deadline.
//
//	status   – upstream HTTP status (or 200 for an embedded business error frame)
//	body     – raw upstream response body
//	model    – requested model (normalized into Parsed.Model)
//	now      – reference clock (injected for tests)
//
// Returns UntilSet=false when no usable upstream time hint is present — the
// caller must then leave the cooldown ledger untouched.
func Parse(status int, body []byte, model string, now time.Time) Parsed {
	p := Parsed{Model: NormalizeModel(model)}

	var root map[string]any
	_ = json.Unmarshal(body, &root)

	code := codeString(root["code"])
	msg := stringField(root, "msg")
	if msg == "" {
		msg = stringField(root, "message")
	}
	// extError.message as a secondary message source (only for display).
	if ext, ok := root["extError"].(map[string]any); ok {
		if m := stringField(ext, "message"); m != "" && msg == "" {
			msg = m
		}
		if ec := codeString(ext["code"]); ec != "" && code == "" {
			code = ec
		}
	}
	p.RawMsg = shared.Truncate(shared.RedactSecrets(firstNonEmpty(msg, string(body))), 300)

	lowerMsg := strings.ToLower(msg)

	// 1) Frequency-limit with reset (code 6004): the resetAt (or the UTC+8 text
	//    timestamp) is an ABSOLUTE deadline.
	if code == "6004" || strings.Contains(lowerMsg, "usage exceeds frequency limit") ||
		strings.Contains(msg, "超出频率限制") {
		p.Category = CategoryRateLimitReset
		p.Code = firstNonEmpty(code, "6004")
		if t, ok := resolveResetAt(root, msg, now); ok {
			until, capped := capCooldown(t, now)
			p.Until, p.UntilSet, p.Capped = until, true, capped
		}
		return p
	}

	// 2) Rate-limit busy (code 14003 / too many requests / model busy): retry_after.
	if code == "14003" || strings.Contains(lowerMsg, "too many requests") ||
		strings.Contains(msg, "模型繁忙") || strings.Contains(lowerMsg, "model busy") {
		p.Category = CategoryRateLimitBusy
		p.Code = firstNonEmpty(code, "14003")
		if d, ok := resolveRetryAfter(root, body); ok {
			until, capped := capCooldown(now.Add(d), now)
			p.Until, p.UntilSet, p.Capped = until, true, capped
		}
		return p
	}

	// 3) Internal/model error (code 10000 / invoke model error): retry_after.
	if code == "10000" || strings.Contains(lowerMsg, "invoke model error") ||
		strings.Contains(msg, "invoke model error") {
		p.Category = CategoryServerError
		p.Code = firstNonEmpty(code, "10000")
		if d, ok := resolveRetryAfter(root, body); ok {
			until, capped := capCooldown(now.Add(d), now)
			p.Until, p.UntilSet, p.Capped = until, true, capped
		}
		return p
	}

	// 4) Generic: any remaining body that still carries an explicit retry_after
	//    hint (e.g. 502/503/504 overload envelopes with retry_after but no known
	//    code) still yields a cooldown from that upstream-supplied time. Plain
	//    429s without a time hint produce nothing.
	if d, ok := resolveRetryAfter(root, body); ok {
		p.Category = "retry_after"
		p.Code = code
		until, capped := capCooldown(now.Add(d), now)
		p.Until, p.UntilSet, p.Capped = until, true, capped
		return p
	}
	return p
}

// resolveResetAt pulls the absolute deadline from resetAt / extra.resetAt, else
// from the UTC+8 timestamp text. Requires the deadline to be strictly in the
// future; an already-elapsed resetAt is treated as "no hint" (never replaced with
// an invented duration).
func resolveResetAt(root map[string]any, msg string, now time.Time) (time.Time, bool) {
	for _, v := range []any{
		root["resetAt"],
		nestedField(root, "extra", "resetAt"),
		nestedField(root, "extra", "reset_at"),
		root["reset_at"],
	} {
		if ts, ok := unixSeconds(v); ok && ts > 0 {
			t := time.Unix(ts, 0).In(shared.CSTLoc)
			if t.After(now) {
				return t, true
			}
			return time.Time{}, false // explicit but already past
		}
	}
	if m := utc8TimestampRe.FindStringSubmatch(msg); len(m) == 2 {
		if t, err := time.ParseInLocation("2006-01-02 15:04:05", m[1], shared.CSTLoc); err == nil && t.After(now) {
			return t, true
		}
	}
	return time.Time{}, false
}

// resolveRetryAfter extracts the relative cooldown hint (retry_policy.retry_after
// / retry_after / retryAfter / Retry-After text). Must be > 0.
func resolveRetryAfter(root map[string]any, body []byte) (time.Duration, bool) {
	if root != nil {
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
				if d, ok := secondsValue(c[k]); ok {
					return d, true
				}
			}
		}
	}
	low := strings.ToLower(string(body))
	if i := strings.Index(low, "retry-after:"); i >= 0 {
		rest := strings.TrimSpace(string(body)[i+len("retry-after:"):])
		if j := strings.IndexAny(rest, "\r\n,}"); j >= 0 {
			rest = rest[:j]
		}
		if d, ok := secondsValue(strings.TrimSpace(rest)); ok {
			return d, true
		}
	}
	return 0, false
}

// capCooldown applies only the hard ceiling; never lengthens.
func capCooldown(until, now time.Time) (time.Time, bool) {
	maxUntil := now.Add(MaxCooldown)
	if until.After(maxUntil) {
		return maxUntil, true
	}
	return until, false
}

// secondsValue converts a positive numeric (or numeric string) seconds hint.
func secondsValue(v any) (time.Duration, bool) {
	switch t := v.(type) {
	case float64:
		if t > 0 && !math.IsNaN(t) && !math.IsInf(t, 0) {
			return time.Duration(int64(math.Ceil(t))) * time.Second, true
		}
	case int:
		if t > 0 {
			return time.Duration(t) * time.Second, true
		}
	case int64:
		if t > 0 {
			return time.Duration(t) * time.Second, true
		}
	case json.Number:
		if f, err := t.Float64(); err == nil && f > 0 {
			return time.Duration(int64(math.Ceil(f))) * time.Second, true
		}
	case string:
		if f, err := strconv.ParseFloat(strings.TrimSpace(t), 64); err == nil && f > 0 && !math.IsNaN(f) && !math.IsInf(f, 0) {
			return time.Duration(int64(math.Ceil(f))) * time.Second, true
		}
	}
	return 0, false
}

// unixSeconds reads a positive unix-seconds deadline from a numeric value.
func unixSeconds(v any) (int64, bool) {
	switch t := v.(type) {
	case float64:
		if t > 0 && !math.IsNaN(t) && !math.IsInf(t, 0) {
			return int64(t), true
		}
	case int64:
		if t > 0 {
			return t, true
		}
	case json.Number:
		if n, err := t.Int64(); err == nil && n > 0 {
			return n, true
		}
	case string:
		if n, err := strconv.ParseInt(strings.TrimSpace(t), 10, 64); err == nil && n > 0 {
			return n, true
		}
	}
	return 0, false
}

func nestedField(root map[string]any, key, sub string) any {
	if m, ok := root[key].(map[string]any); ok {
		return m[sub]
	}
	return nil
}

func stringField(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	if s, ok := m[key].(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

// codeString normalizes a JSON code (number or string) to its text form.
func codeString(v any) string {
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	case float64:
		if t == math.Trunc(t) {
			return strconv.FormatInt(int64(t), 10)
		}
		return strconv.FormatFloat(t, 'f', -1, 64)
	case json.Number:
		return t.String()
	case int:
		return strconv.Itoa(t)
	case int64:
		return strconv.FormatInt(t, 10)
	}
	return ""
}

func firstNonEmpty(vs ...string) string {
	for _, v := range vs {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
