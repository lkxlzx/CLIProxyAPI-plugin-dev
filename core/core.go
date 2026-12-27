// Package core defines the provider Core contract and shared domain types.
//
// Three fully-independent cores implement Core: wb_cn, wb_intl, codearts.
// A Core is a PURE PARAMETER LOADER + PARSER: it produces engine.RequestSpec
// (identity/sign/decode) and parses raw responses into domain structs. It does
// NOT do networking (engine) or caching orchestration (infoengine).
package core

import (
	"math"
	"sync"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
)

// Provider identifies the credential family. Must match CPA provider keys.
type Provider string

const (
	ProviderWBIntl   Provider = "workbuddy"
	ProviderWBCN     Provider = "workbuddy-cn"
	ProviderCodeArts Provider = "codearts"
)

// Account is the single source of truth passed between layers. Every per-account
// field (credential/uid/device profile/proxy/priority) lives here so downstream
// modules never re-parse credentials.
type Account struct {
	Provider Provider
	UID      string // stable account id (fingerprint key = provider|uid)
	Nickname string
	Domain   string
	ProxyURL string
	Priority int64
	Weight   int64
	Disabled bool

	// Plan version read from the credential (tier.package). Empty if unknown.
	PackageName string
	PlanPaid    bool
	PlanTrial   bool

	// Models is the discovered model catalogue, attached by the executor/feature
	// layer from the infoengine cache before a chat request. It is NOT persisted
	// with the credential; it lets the core clamp max_tokens to the model's real
	// advertised output limit. Nil when unknown.
	Models []ModelInfo
	// Raw is the full credential document (StorageJSON) as persisted.
	Raw []byte
	// Opaque carries provider-specific credential material (tokens/ak/sk/etc).
	Opaque map[string]any
	// Fields exposes every account-level attribute the credential carries
	// (tier, credits meta, product, realm, expiresAt, source, tasksEnabled,
	// enterpriseId, ...) to the feature/UI-contract layer. The UI decides which
	// of these to render; the core's job is to surface them all (never omit, so
	// new UI needs don't require a core change). Secret material (raw tokens /
	// ak / sk) is NOT placed here.
	Fields map[string]any
}

// Identity is the per-account request identity. Stable fields are deterministic
// per (provider|uid); per-request values are produced by the core when loading
// a spec. See Stage-1 design: same account → identical stable fields; different
// account (or provider) → different.
type Identity struct {
	UserAgent   string
	MachineID   string
	SessionID   string
	DeviceToken string
	// Headers are stable identity headers (X-* family). Per-request headers
	// (trace id, timestamps, signatures) are added by the core's spec loader.
	Headers map[string]string
}

// CreditSnapshot is the unified credit model (WB & CA normalized).
// JSON tags MUST be lowercase to match the UI contract (a.credits.remain /
// .updated / .packages / .percent / ...); HandleAccountDetail serializes this
// struct directly, so missing tags would emit "Remain"/"Updated" and the detail
// modal (which reads lowercase) would show blanks.
type CreditSnapshot struct {
	Remain float64 `json:"remain"`
	Used   float64 `json:"used"`
	Size   float64 `json:"size"`
	// Percent is the REMAIN percentage, floor(remain/size*100) — the number the
	// official client prints as "剩余{percent}%".
	Percent float64 `json:"percent"`
	// UsedPercent is round(used/size*100) — what the official progress bar fills.
	UsedPercent float64         `json:"usedPercent"`
	Expiring    float64         `json:"expiring"`
	Unit        string          `json:"unit"`
	Packages    []CreditPackage `json:"packages"`
	Updated     string          `json:"updated"`

	// Grouped breakdown as the official panel renders it (WorkBuddy CN
	// get-user-resource-summary -> CreditGroups). Optional: cores without a
	// grouping concept leave these empty.
	Groups []CreditGroup `json:"groups,omitempty"`
	// PlanName / PlanPaid mirror the subscription identity the summary returns
	// (SubscriptionPackageName / IsPaidUser).
	PlanName string `json:"planName,omitempty"`
	PlanPaid bool   `json:"planPaid,omitempty"`
	// ServerTotal is data.TotalCredits exactly as the server reported it. It
	// should equal Remain; when it does not, the local sum is missing a package.
	ServerTotal float64 `json:"serverTotal,omitempty"`
	// Frozen is credits held by in-flight requests (not spendable, not used).
	Frozen float64 `json:"frozen,omitempty"`
	// ConfirmedZero distinguishes an explicit zero balance on a new account
	// from an empty result when no billing source reported a balance.
	ConfirmedZero bool `json:"confirmedZero,omitempty"`
}

// HasBalance also accepts spent packages and the negative unlimited sentinel.
func (c *CreditSnapshot) HasBalance() bool {
	return c != nil && (c.ConfirmedZero || c.Remain != 0 || c.Size != 0 || c.Used > 0 || len(c.Packages) > 0)
}

// CreditGroup is one bucket of credits ("套餐基础积分", "平台奖励积分", ...).
type CreditGroup struct {
	Kind   string  `json:"kind"`
	Name   string  `json:"name"`
	Remain float64 `json:"remain"`
	Used   float64 `json:"used"`
	Size   float64 `json:"size"`
}

type CreditPackage struct {
	// JSON tags match the UI contract (p.name/p.remain/p.size/p.used/p.days/
	// p.cycleEnd/p.expired). Without these, Go serialises the field names
	// (Name/Remain/...) and the panel shows NaN/undefined for every package.
	Name     string  `json:"name"`
	Remain   float64 `json:"remain"`
	Used     float64 `json:"used"`
	Size     float64 `json:"size"`
	Days     int     `json:"days"`
	CycleEnd string  `json:"cycleEnd"`
	Expired  bool    `json:"expired"`
	// CycleStart is the package's own period start ("2026-12-02 14:41:38").
	// Upstream sends CycleStartTime alongside CycleEndTime; carrying it lets the
	// panel show "3 / 7 天" instead of only "4 天后到期".
	CycleStart string `json:"cycleStart,omitempty"`
	// TotalDays is the full period length in days (start→end). 0 when the
	// upstream did not send a start time.
	TotalDays int `json:"totalDays,omitempty"`
	// GrantSource is the structured origin enum from AccountAttributes
	// (grantSource): daily_checkin / growth_travel / growth_task_* /
	// lottery_draw / ... This is the reliable way to tell welfare grants from
	// paid packages — matching on the Chinese display name is not.
	GrantSource string `json:"grantSource,omitempty"`
}

// AccountInfo is the account-detail snapshot.
type AccountInfo struct {
	UID       string
	Nickname  string
	Domain    string
	Platform  string
	ChatURL   string
	Package   string
	PlanPaid  bool
	PlanTrial bool
	EndDate   string
	Credits   *CreditSnapshot
	Models    []ModelInfo
}

// ModelInfo is one catalogue entry.
type ModelInfo struct {
	ID          string
	Name        string
	Description string
	DescZh      string
	ContextLen  int
	MaxOut      int
	SupportsImg bool
	Reasoning   bool
	ToolCall    bool
	OnlyReason  bool
	Credits     string
	Benefit     bool
	ProOnly     bool
	FreeTier    bool
	Vendor      string
	// ReasoningEfforts are the selectable effort levels (e.g. low/medium/high/max).
	// Empty means the model exposes no effort menu.
	ReasoningEfforts []string
	// DefaultEffort is the initial level shown in the picker. It is only
	// meaningful together with ReasoningEfforts; callers may still choose another
	// supported level, so this is a default, not a fixed value.
	DefaultEffort string
	// FixedEffort is the model's single, non-selectable effort ("reasoning.effort"
	// with no supportedEfforts). When set, the upstream expects exactly this value
	// and the picker shows no menu.
	FixedEffort string
	// CanDisableThinking mirrors the catalogue's reasoning.canDisableThinking:
	// true means effort "none" (thinking off) is accepted, false means the model
	// always thinks. nil when the catalogue did not say.
	CanDisableThinking *bool
	// RelatedModels maps a variant role (free/paid/lite/...) to another model id.
	RelatedModels map[string]string
	// Promotions are the active marketing campaigns (night discount, limited-time
	// free, etc.) attached to this model by the live /v3/config modelPromotions.
	Promotions []ModelPromotion
}

// ModelPromotion is one live marketing campaign from /v3/config modelPromotions,
// resolved onto the model(s) it targets.
type ModelPromotion struct {
	ID                string         `json:"id"`
	Label             string         `json:"label"`             // badge.label, e.g. 夜间折扣 / 限时免费
	Factor            *float64       `json:"factor"`            // discount.factor (0 = free, 0.5 = half), nil if badge-only
	DiscountedCredits string         `json:"discountedCredits"` // e.g. "0.50x" / "0x"
	DisplayMode       string         `json:"displayMode"`       // strikethrough / replace
	HoverText         string         `json:"hoverText"`         // hover.textZh
	Schedule          map[string]any `json:"schedule"`          // daily/validFrom/validUntil
}

// Stream is re-exported for cores to return (alias of engine.Stream).
type Stream = engine.Stream

// Core is the provider contract. Implementations are stateless w.r.t. account
// data; all per-account inputs come via *Account. Networking goes through the
// returned RequestSpec → engine. No caching here (infoengine does that).
type Core interface {
	Provider() Provider

	// Credentials
	ParseCredential(raw []byte) (*Account, error)
	RefreshToken(acc *Account) error

	// Identity
	BuildIdentity(acc *Account) (Identity, error)

	// Spec loaders (produce a provider-signed RequestSpec for engine)
	SpecChat(acc *Account, body []byte, model string, stream bool) (*engine.RequestSpec, error)
	SpecCredits(acc *Account) (*engine.RequestSpec, error)
	SpecAccountInfo(acc *Account) (*engine.RequestSpec, error)
	SpecModels(acc *Account) (*engine.RequestSpec, error)

	// Parsers (raw response bytes → domain)
	ParseCredits(raw []byte) (*CreditSnapshot, error)
	ParseAccountInfo(raw []byte) (*AccountInfo, error)
	ParseModels(raw []byte) ([]ModelInfo, error)
}

// SessionAwareCore is an OPTIONAL capability: the provider wants the Agent's
// session identity when building a chat Spec, because its upstream SDK mints
// per-session trace/span ids that must stay stable across turns.
//
// CLIProxyAPI forwards the client's header set on every executor call, and the
// Agent session id arrives there as X-Session-ID (see
// internal/api/server_routes.go). Providers that don't implement this keep using
// the plain SpecChat signature.
type SessionAwareCore interface {
	SpecChatWithSession(acc *Account, body []byte, model string, stream bool, sessionID string) (*engine.RequestSpec, error)
}

// Dispatch returns the Core for a provider (switch, not registry — only 3).
func Dispatch(p Provider) Core {
	coreRegistryMu.RLock()
	defer coreRegistryMu.RUnlock()
	switch p {
	case ProviderCodeArts:
		return codeArtsCore
	case ProviderWBCN:
		return wbCNCore
	case ProviderWBIntl:
		return wbIntlCore
	default:
		return nil
	}
}

// coreImpls are wired by each core package's init (set via Register). Guarded
// by coreRegistryMu because background refresh goroutines call Dispatch while
// tests (and plugin reload) may Register a different implementation.
var (
	coreRegistryMu sync.RWMutex
	wbIntlCore     Core
	wbCNCore       Core
	codeArtsCore   Core
)

// Register is called by each core implementation's init().
func Register(p Provider, c Core) {
	coreRegistryMu.Lock()
	defer coreRegistryMu.Unlock()
	switch p {
	case ProviderWBIntl:
		wbIntlCore = c
	case ProviderWBCN:
		wbCNCore = c
	case ProviderCodeArts:
		codeArtsCore = c
	}
}

// Finalize computes Size/UsedPercent from Remain/Used if not set.
//
// Percent mirrors the official client exactly (renderer/assets/
// SubscriptionUsagePanel-*.js):
//
//	calcRemainPercent(total, left) = Math.floor(left / total * 100)  // clamped 0..100
//	calcUsedPercent(total, used)   = Math.round(used / total * 100)  // clamped 0..100
//
// The desktop client shows "剩余{floor}%" as text and draws the progress bar
// with round(used). We expose both so the panel cannot drift from it: Percent
// is the REMAIN percentage (what the label says), UsedPercent drives the bar.
func (c *CreditSnapshot) Finalize() {
	if c.Size == 0 {
		c.Size = c.Remain + c.Used
	}
	if c.Size > 0 {
		remainPct := math.Floor(c.Remain / c.Size * 100)
		usedPct := math.Round(c.Used / c.Size * 100)
		c.Percent = clampPct(remainPct)
		c.UsedPercent = clampPct(usedPct)
	}
}

// clampPct keeps a percentage inside 0..100 — official calc*Percent both clamp.
func clampPct(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

// OAuthStart describes a login start result.
type OAuthStart struct {
	URL   string
	State string
}

// OAuthResult is the outcome of one poll.
type OAuthResult struct {
	Status  string // "pending" | "success" | "error"
	Message string
	Account *Account // set when Status=="success"
}

// OAuthCore is an OPTIONAL capability: providers that support interactive OAuth
// implement it. Feature/oauth discovers it via type-assertion.
type OAuthCore interface {
	// StartOAuth begins a login; returns an authorize URL + state token.
	StartOAuth(metadata map[string]any) (*OAuthStart, error)
	// PollOAuth checks one login; metadata carries state + any callback code.
	PollOAuth(state string, metadata map[string]any) (*OAuthResult, error)
}

// RefreshableCredential is an OPTIONAL capability: providers whose access
// credential expires (e.g. CodeArts STS tokens, ~2h) implement it so the
// executor can proactively refresh before issuing a request instead of hitting
// a 401 after expiry.
type RefreshableCredential interface {
	// ExpiresSoon reports whether the credential is expired or within the
	// refresh window (so it should be refreshed before use).
	ExpiresSoon(acc *Account) bool
}

// RefreshPlanner is an OPTIONAL capability: a core whose credentials have a
// predictable renewal time can tell the host when to refresh them.
type RefreshPlanner interface {
	// NextRefreshAfter returns the earliest time the host should refresh.
	NextRefreshAfter(acc *Account) time.Time
}

// ModelDo executes one RequestSpec through the host engine and returns the raw
// response body. Provided to MultiModelFetcher so a core can orchestrate several
// upstream model sources itself while still using the shared engine.
type ModelDo func(spec *engine.RequestSpec) ([]byte, error)

// MultiModelFetcher is an OPTIONAL capability for providers whose model
// catalogue is assembled from MULTIPLE upstream endpoints (e.g. CodeArts:
// builtin + agent-center + benefit). When implemented, InfoEngine uses it
// instead of the single SpecModels/ParseModels pair.
type MultiModelFetcher interface {
	FetchModels(acc *Account, do ModelDo) ([]ModelInfo, error)
}

// MultiCreditsFetcher is an OPTIONAL capability for providers whose credit
// snapshot is assembled from MULTIPLE upstream endpoints. WorkBuddy CN is the
// motivating case: the official desktop client queries a summary endpoint for
// cycle totals plus separate paid/free package endpoints for per-package detail
// (and a distinct enterprise endpoint keyed by X-Enterprise-Id). When a core
// implements this, InfoEngine uses it instead of SpecCredits/ParseCredits.
//
// Sources are best-effort: a failed call must not discard the others, so an
// implementation returns whatever it could read with a nil error. Only a total
// failure (every source errored) surfaces an error.
type MultiCreditsFetcher interface {
	FetchCredits(acc *Account, do ModelDo) (*CreditSnapshot, error)
}
