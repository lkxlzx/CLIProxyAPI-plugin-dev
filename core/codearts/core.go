package codearts

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// ParseISO parses an ISO-8601 timestamp (with or without fractional seconds/Z).
// It also accepts bare unix seconds/milliseconds and date-only values, because
// hub-exported credentials carry every one of those shapes. Exported so the
// auth layer can derive NextRefreshAfter from the same parser.
//
// TIMEZONE FIDELITY: layouts that carry no zone suffix (the "2006-01-02 15:04:05"
// and date-only forms, which Huawei's gateway returns as CST wall-clock time)
// MUST be parsed in CST, not UTC. time.Parse defaults to UTC, which made every
// such expiration resolve 8h LATE — ExpiresSoon stayed false while the token was
// already dead, so the automatic STS renewal never fired and only the manual
// renew button (which skips the gate) worked.
func ParseISO(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, fmt.Errorf("empty time")
	}
	// Zone-less layouts: interpret as CST (the zone the upstream reports in).
	for _, layout := range []string{
		"2006-01-02 15:04:05", "2006-01-02T15:04:05", "2006-01-02",
	} {
		if t, err := time.ParseInLocation(layout, s, shared.CSTLoc); err == nil {
			return t, nil
		}
	}
	// Zone-bearing layouts: the suffix decides the instant.
	for _, layout := range []string{
		time.RFC3339Nano, time.RFC3339,
		"2006-01-02T15:04:05.000Z", "2006-01-02T15:04:05Z",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, nil
		}
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil && f > 0 {
		if int64(f) > 1_000_000_000_000 {
			return time.UnixMilli(int64(f)), nil
		}
		return time.Unix(int64(f), 0), nil
	}
	return time.Time{}, fmt.Errorf("bad time %q", s)
}

// parseISO is the package-internal alias kept for existing callers.
func parseISO(s string) (time.Time, error) { return ParseISO(s) }

// Core implements core.Core for Huawei Cloud CodeArts.
type Core struct{}

func init() { core.Register(core.ProviderCodeArts, Core{}) }

func (Core) Provider() core.Provider { return core.ProviderCodeArts }

func (Core) ChatEndpoint(*core.Account) string { return snapHost + epChat }

// ParseCredential parses a CodeArts credential document into an Account.
func (Core) ParseCredential(raw []byte) (*core.Account, error) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil, fmt.Errorf("empty credential")
	}
	var doc struct {
		Type     string     `json:"type"`
		Provider string     `json:"provider"`
		Auth     credTokens `json:"auth"`
		Account  struct {
			UID      string `json:"uid"`
			DomainID string `json:"domain_id"`
			Nickname string `json:"nickname"`
		} `json:"account"`
		Label string `json:"label"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("credential parse: %w", err)
	}
	// Flat shape fallback (hub export): token/ak/sk at top level.
	if doc.Auth.SecurityToken == "" && doc.Auth.RefreshToken == "" {
		var flat struct {
			UserID          string `json:"user_id"`
			UserName        string `json:"user_name"`
			DomainID        string `json:"domain_id"`
			CloudDragon     string `json:"cloud_dragon_token"`
			AccessKeyID     string `json:"access_key_id"`
			SecretAccessKey string `json:"secret_access_key"`
			Expiration      string `json:"expiration"`
			RefreshToken    string `json:"refresh_token"`
			CodeVerifier    string `json:"code_verifier"`
			ClientID        string `json:"client_id"`
			DPoPPrivateKey  *ecJWK `json:"dpop_private_key"`
		}
		if json.Unmarshal(raw, &flat) == nil && (flat.CloudDragon != "" || flat.RefreshToken != "") {
			doc.Auth = credTokens{AccessKeyID: flat.AccessKeyID, SecretAccessKey: flat.SecretAccessKey,
				SecurityToken: flat.CloudDragon, Expiration: flat.Expiration, RefreshToken: flat.RefreshToken,
				CodeVerifier: flat.CodeVerifier, ClientID: flat.ClientID, DPoPPrivateKey: flat.DPoPPrivateKey}
			doc.Account.UID, doc.Account.DomainID, doc.Account.Nickname = flat.UserID, flat.DomainID, flat.UserName
		}
	}
	if doc.Auth.SecurityToken == "" && doc.Auth.RefreshToken == "" {
		return nil, fmt.Errorf("missing cloud_dragon_token or refresh_token")
	}
	opaque := map[string]any{}
	ab, _ := json.Marshal(doc.Auth)
	_ = json.Unmarshal(ab, &opaque)
	return &core.Account{
		Provider: core.ProviderCodeArts,
		UID:      doc.Account.UID,
		Nickname: firstNonEmpty(doc.Account.Nickname, doc.Account.UID),
		Domain:   doc.Account.DomainID,
		Raw:      raw,
		Opaque:   opaque,
		Fields:   accountFieldsCA(raw),
	}, nil
}

// accountFieldsCA exposes account-level attributes (note, expiration, product,
// source, label, ...) minus secret material to the feature/UI-contract layer.
func accountFieldsCA(raw []byte) map[string]any {
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		return map[string]any{}
	}
	out := map[string]any{}
	for k, v := range doc {
		if shared.IsSecretField(k) {
			continue
		}
		out[k] = v
	}
	if auth, ok := doc["auth"].(map[string]any); ok {
		meta := map[string]any{}
		for _, k := range []string{"expiration", "client_id", "refresh_expires_at"} {
			if v, ok := auth[k]; ok {
				meta[k] = v
			}
		}
		if len(meta) > 0 {
			out["auth_meta"] = meta
		}
		// Surface refresh_token expiry (the credential's real validity) at top level.
		if v, ok := auth["refresh_expires_at"]; ok {
			out["refresh_expires_at"] = v
		}
	}
	return out
}

// STS refresh timing. The lead is derived from the token's OWN lifetime
// (expiration - updated_at), not from "time remaining" — recomputing from the
// remaining time would converge and never fire. 50% leaves room for the whole
// retry ladder inside the window; the clamps bound pathological shapes.
const (
	assumedLifetime = 2 * time.Hour
	stsLeadRatio    = 0.5
	stsLeadMin      = 15 * time.Minute
	stsLeadMax      = 60 * time.Minute
	stsMinRotateGap = 20 * time.Minute
	stsLeadJitter   = 3 * time.Minute
)

func expiresAt(acc *core.Account) (time.Time, bool) {
	t, err := tokensOf(acc)
	if err != nil || strings.TrimSpace(t.Expiration) == "" {
		return time.Time{}, false
	}
	dt, err := ParseISO(t.Expiration)
	if err != nil {
		return time.Time{}, false
	}
	return dt, true
}

func issuedAt(acc *core.Account) (time.Time, bool) {
	t, err := tokensOf(acc)
	if err != nil || t.UpdatedAt <= 0 {
		return time.Time{}, false
	}
	return time.Unix(t.UpdatedAt, 0), true
}

// LeadFor returns how long before expiry this token should be renewed.
func LeadFor(acc *core.Account) time.Duration {
	exp, ok := expiresAt(acc)
	if !ok {
		return stsLeadMin
	}
	life := assumedLifetime
	if issued, has := issuedAt(acc); has && exp.After(issued) {
		life = exp.Sub(issued)
	}
	lead := time.Duration(float64(life) * stsLeadRatio)
	if lead < stsLeadMin {
		lead = stsLeadMin
	}
	if lead > stsLeadMax {
		lead = stsLeadMax
	}
	if gap := life - lead; gap < stsMinRotateGap {
		lead = life - stsMinRotateGap
		if lead <= 0 {
			lead = life / 2
		}
	}
	return lead + stsJitter(acc.UID, stsLeadJitter)
}

// stsJitter spreads same-batch accounts so they don't rotate in the same second.
func stsJitter(uid string, max time.Duration) time.Duration {
	if max <= 0 || uid == "" {
		return 0
	}
	h := shared.Sha256Hex([]byte("sts-jitter:" + uid))
	if len(h) < 8 {
		return 0
	}
	v, err := strconv.ParseUint(h[:8], 16, 32)
	if err != nil {
		return 0
	}
	span := uint64(max/time.Second + 1)
	return time.Duration(v%span) * time.Second
}

// ExpiresSoon reports whether the STS token is expired or within its lead
// window. An unparseable/unknown expiration counts as "needs refresh": a silent
// false is what left accounts riding an expired token until a manual renew.
//
// BELT AND BRACES: an STS token also counts as needing refresh once it is older
// than its own lifetime plus a grace period, independent of what the `expiration`
// string claims. This keeps renewal alive even when the field is missing, in a
// shape ParseISO mis-reads, or drifts from reality.
func (Core) ExpiresSoon(acc *core.Account) bool {
	exp, ok := expiresAt(acc)
	if !ok {
		shared.Log("warn", "unparseable expiration; forcing refresh", map[string]any{"uid": acc.UID})
		return true
	}
	if time.Until(exp) < LeadFor(acc) {
		return true
	}
	// Age check: a token issued longer ago than its lifetime (+grace) is dead
	// regardless of the advertised expiration.
	if issued, has := issuedAt(acc); has {
		if life := assumedLifetime; life > 0 {
			if time.Since(issued) > life+stsLeadMax {
				return true
			}
		}
	}
	return false
}

// NextRefreshAfter gives the host a scheduling hint (exp - lead).
func (Core) NextRefreshAfter(acc *core.Account) time.Time {
	if exp, ok := expiresAt(acc); ok {
		return exp.Add(-LeadFor(acc))
	}
	return time.Now().Add(stsMinRotateGap)
}

func tokensOf(acc *core.Account) (credTokens, error) {
	var t credTokens
	b, _ := json.Marshal(acc.Opaque)
	if err := json.Unmarshal(b, &t); err != nil {
		return t, err
	}
	if t.SecurityToken == "" && t.AccessKeyID == "" {
		return t, fmt.Errorf("codearts tokens missing")
	}
	return t, nil
}

// BuildIdentity returns the per-account CodeArts identity. CodeArts uses AK/SK
// signing (no browser UA family); the session identifiers are derived stably
// per account so cross-account isolation holds.
func (Core) BuildIdentity(acc *core.Account) (core.Identity, error) {
	return core.Identity{
		SessionID: shared.StableUUID("codearts", "session", acc.UID),
		Headers: map[string]string{
			"app-id": "CodeAgent3.0",
		},
	}, nil
}

// signer returns an engine.Signer that applies Huawei SDK-HMAC-SHA256.
func signer(t credTokens) engine.Signer {
	return func(req *http.Request, body []byte) error {
		hdrs := map[string]string{}
		for k := range req.Header {
			hdrs[k] = req.Header.Get(k)
		}
		signed, err := signRequest(req.Method, req.URL.String(), hdrs, body, t.AccessKeyID, t.SecretAccessKey, t.SecurityToken)
		if err != nil {
			return err
		}
		for k, v := range signed {
			req.Header.Set(k, v)
		}
		return nil
	}
}

// SpecChat builds a streaming/non-streaming chat RequestSpec.
func (Core) SpecChat(acc *core.Account, body []byte, model string, stream bool) (*engine.RequestSpec, error) {
	t, err := tokensOf(acc)
	if err != nil {
		return nil, err
	}
	chatBody, chatID, err := buildChatBody(body, model, acc.UID, acc.Models)
	if err != nil {
		return nil, err
	}
	raw, _ := json.Marshal(chatBody)
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	h.Set("Accept", "text/event-stream")
	h.Set("x-auth-token", t.SecurityToken)
	h.Set("x-snap-traceid", shared.RandomHex(16))
	h.Set("X-Language", "zh-cn")
	h.Set("app-id", "CodeAgent3.0")
	h.Set("is_confidential", "false")
	if isBenefitModel(model) {
		h.Set("maas_type", "benefit")
	}
	// Session identity headers (V2 parity). Chat-Id/Session-Id keep the upstream
	// session keyed to this conversation; the ot-session pair is the account-level
	// session used for delivery/claim attribution. Appended AFTER signing so they
	// are not part of SignedHeaders.
	sessionID := shared.Sha256Hex([]byte("codearts-session:" + chatID))[:32]
	otSession := shared.Sha256Hex([]byte("codearts-ot-session:" + acc.UID))[:32]
	h.Set("Chat-Id", chatID)
	h.Set("Session-Id", sessionID)
	h.Set("x-ot-session-id", otSession)
	h.Set("user-session-id", otSession)
	h.Set("x-ot-trace-id", shared.RandomHex(16))
	return &engine.RequestSpec{
		Method:    "POST",
		URL:       snapHost + epChat,
		Headers:   h,
		Body:      raw,
		ProxyURL:  acc.ProxyURL,
		Stream:    stream,
		BucketKey: "codearts|" + acc.UID,
		Signer:    signer(t),
		Decoder:   (&caStreamDecoder{}).decode,
	}, nil
}

// benefitModels are limited-time free models that require the maas_type:benefit
// header on the chat request (V2 seedBenefitModels).
var benefitModels = map[string]bool{
	"deepseek-v4-flash-0731": true,
	"deepseek-v4-pro-0813":   true,
	"glm-5.3-flash":          true,
}

func isBenefitModel(model string) bool {
	return benefitModels[strings.ToLower(strings.TrimSpace(model))]
}

func (Core) SpecCredits(acc *core.Account) (*engine.RequestSpec, error) {
	t, err := tokensOf(acc)
	if err != nil {
		return nil, err
	}
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	h.Set("Agent-Type", "PromptCenter")
	h.Set("X-Language", "zh-cn")
	return &engine.RequestSpec{
		Method: "GET", URL: snapManagerBase() + epPackageInfo, Headers: h,
		ProxyURL: acc.ProxyURL, BucketKey: "codearts|" + acc.UID, Signer: signer(t),
	}, nil
}

func (Core) SpecAccountInfo(acc *core.Account) (*engine.RequestSpec, error) {
	return (Core{}).SpecCredits(acc) // /statistics/plugin carries package+credits+models
}

func (Core) SpecModels(acc *core.Account) (*engine.RequestSpec, error) {
	t, err := tokensOf(acc)
	if err != nil {
		return nil, err
	}
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	h.Set("Agent-Type", "PromptCenter")
	h.Set("X-Language", "zh-cn")
	return &engine.RequestSpec{
		Method: "GET", URL: snapHost + epModelBuiltin, Headers: h,
		ProxyURL: acc.ProxyURL, BucketKey: "codearts|" + acc.UID, Signer: signer(t),
	}, nil
}

// ParseCredits parses /statistics/plugin into a unified CreditSnapshot.
func (Core) ParseCredits(raw []byte) (*core.CreditSnapshot, error) {
	info, err := parsePackageInfo(raw)
	if err != nil {
		return nil, err
	}
	snap := &core.CreditSnapshot{Unit: "credit", Updated: shared.NowCSTString()}
	if total := info.Credits["total"]; total != nil {
		snap.Remain, snap.Used, snap.Size, snap.Expiring = total.Remain, total.Used, total.Amount, total.Expiring
		snap.ConfirmedZero = total.ConfirmedZero
	}
	for _, key := range []struct{ k, label string }{{"basic", "基础积分包"}, {"bonus", "赠送积分包"}, {"on_demand", "按需积分包"}} {
		cm := info.Credits[key.k]
		if cm == nil || (cm.Amount <= 0 && cm.Remain <= 0) {
			continue
		}
		// The statistics payload has a top-level end_date (often null) AND a
		// per-metric end_date. Prefer the bucket's own expiry; falling back to
		// the top-level one only when the row omits it. Reading only top-level
		// made every bucket show "今日到期" whenever end_date was null.
		endDate := strings.TrimSpace(cm.EndDate)
		if endDate == "" {
			endDate = info.EndDate
		}
		days := daysUntil(endDate)
		// `expired` uses the precise instant, not the calendar-day count: a package
		// that ended earlier today has days==0 yet is already expired.
		expired := false
		if d, ok := parseEndDate(endDate); ok {
			expired = time.Now().After(d)
		}
		snap.Packages = append(snap.Packages, core.CreditPackage{
			Name: key.label, Remain: cm.Remain, Used: cm.Used, Size: cm.Amount,
			Days: days, CycleEnd: endDate, Expired: expired,
		})
	}
	snap.Finalize()
	return snap, nil
}

// ParseAccountInfo parses package info into AccountInfo.
func (Core) ParseAccountInfo(raw []byte) (*core.AccountInfo, error) {
	info, err := parsePackageInfo(raw)
	if err != nil {
		return nil, err
	}
	ai := &core.AccountInfo{Package: info.PackageName, EndDate: info.EndDate, PlanPaid: true, Models: info.modelInfos()}
	if cr, _ := (Core{}).ParseCredits(raw); cr != nil {
		ai.Credits = cr
	}
	return ai, nil
}

// ParseModels parses builtin model list.
func (Core) ParseModels(raw []byte) ([]core.ModelInfo, error) {
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, err
	}
	builtin, _ := data["builtinModels"].([]any)
	var out []core.ModelInfo
	for _, it := range builtin {
		m, _ := it.(map[string]any)
		id := firstNonEmpty(shared.Str(m["model_id"]), shared.Str(m["model_name"]))
		if id == "" {
			continue
		}
		out = append(out, core.ModelInfo{
			ID: id, Name: firstNonEmpty(shared.Str(m["model_name"]), id),
			Description: shared.Str(m["model_desc"]),
			Credits:     creditLabel(m["credit"]),
			ContextLen:  shared.ToInt(m["context_window"]), MaxOut: shared.ToInt(m["max_tokens"]),
		})
	}
	return out, nil
}

func firstNonEmpty(vs ...string) string { return shared.FirstNonEmpty(vs...) }

var _ = url.Values{}
