package wb_cn

// activity.go: the activity surfaces the official 5.12.3 desktop client calls.
// These are the ONLY activity endpoints in the client (main/account.js,
// main/server.js, main/connector-harness-marketplace.js):
//
//	GET  /v2/activity/workbuddy/banner                 activity banner (desktop)
//	GET  /v2/activity/banner                           generic banner
//	GET  /activity/workbuddy/invitation/v2/my-code     my invite code
//	GET  /activity/workbuddy/invitation/v2/invite-records
//	GET  /v2/activity/ambassador/status                ambassador flag
//	GET  /v2/activity/growth/buddy/info                growth buddy state
//	POST /activity/growth/buddy/travel/claim           travel reward (no /v2)
//
// Note the mixed prefixes: the client really does omit /v2 on the invitation
// and travel-claim paths and include it on banner/ambassador/buddy-info. Do not
// "normalise" them.
//
// The desktop client sends NO Origin / Referer — those are browser-only headers
// and their presence tells the gateway the caller is a web page, not the app.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

const (
	activityBannerPath      = "/v2/activity/workbuddy/banner"
	activityBannerGeneric   = "/v2/activity/banner"
	inviteCodePath          = "/activity/workbuddy/invitation/v2/my-code"
	inviteRecordsPath       = "/activity/workbuddy/invitation/v2/invite-records"
	ambassadorStatusPath    = "/v2/activity/ambassador/status"
	growthBuddyInfoPath     = "/v2/activity/growth/buddy/info"
	growthTravelClaimPathDN = "/activity/growth/buddy/travel/claim"
)

// Browser identity used by the web growth center (/profile/growth-center).
// Measured 2026-12-08: the growth endpoints are called from the renderer page,
// not the desktop main process, so they carry a Chrome UA, x-client-platform
// "workbuddy", a growth-center Referer and NO x-device-token.
const (
	growthBrowserUA       = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	growthBrowserPlatform = "workbuddy"
	growthCenterReferer   = "/profile/growth-center"
)

// browserHeaders builds the web-growth-center identity. Auth still uses Bearer:
// the server accepts it for these routes (verified), even though the page uses
// cookies.
func browserHeaders(acc *core.Account, t credTokens) http.Header {
	h := http.Header{}
	h.Set("Accept", "application/json, text/plain, */*")
	h.Set("User-Agent", growthBrowserUA)
	h.Set("X-Client-Platform", growthBrowserPlatform)
	h.Set("Referer", chatBaseURL+growthCenterReferer)
	tok := strings.TrimSpace(t.AccessToken)
	if tok != "" {
		h.Set("Authorization", "Bearer "+tok)
	}
	if uid := strings.TrimSpace(acc.UID); uid != "" {
		h.Set("X-User-Id", uid)
	}
	domain := hostFromURL(acc.Domain)
	if domain == "" {
		domain = chatXDomain
	}
	h.Set("X-Domain", domain)
	return h
}

// activitySpec builds a GET/POST spec on the product endpoint with billing
// identity headers and, when supplied, the extra activity X-* headers the
// official desktop client adds for banner-style calls.
func activitySpec(acc *core.Account, t credTokens, method, path string, extra map[string]string, body []byte) *engine.RequestSpec {
	// Activity calls run in the web growth center, so they use the browser
	// identity (Chrome UA + x-client-platform "workbuddy" + Referer) rather than
	// the desktop X-IDE-* triplet.
	h := browserHeaders(acc, t)
	for k, v := range extra {
		if strings.TrimSpace(v) != "" {
			h.Set(k, v)
		}
	}
	// Department full name is sent when the credential carries it; the client
	// includes it on growth calls so the server can scope enterprise activities.
	if dept := departmentInfo(acc); dept != "" && !(normalizeProduct(t.Product) == prodWorkBuddy && (path == growthBuddyInfoPath || path == ambassadorStatusPath)) {
		h.Set("X-Department-Info", dept)
	}
	// Only these two activity paths have desktop transport evidence in the
	// captures. Other activity and legacy growth routes keep the web profile.
	if normalizeProduct(t.Product) == prodWorkBuddy {
		switch path {
		case growthBuddyInfoPath:
			h = wbDesktopNodeHeaders(acc, t)
		case ambassadorStatusPath:
			h = wbDesktopAxiosHeaders(acc, t)
		}
	}
	return &engine.RequestSpec{
		Method: method, URL: chatBaseURL + path, Headers: h, Body: body,
		ProxyURL: acc.ProxyURL, BucketKey: growthBucketKey(acc),
	}
}

// departmentInfo reads the department full name from the credential, tolerating
// the spellings the login payloads use.
func departmentInfo(acc *core.Account) string {
	if acc == nil || acc.Opaque == nil {
		return ""
	}
	for _, k := range []string{"departmentFullName", "department_full_name", "departmentName", "X-Department-Info"} {
		if v := strings.TrimSpace(shared.Str(acc.Opaque[k])); v != "" {
			return v
		}
	}
	return ""
}

// --- specs ---

// ActivityBannerSpec fetches the desktop activity banner.
func (Core) ActivityBannerSpec(acc *core.Account) (*engine.RequestSpec, error) {
	t, err := tokensOf(acc)
	if err != nil {
		return nil, err
	}
	return activitySpec(acc, t, "GET", activityBannerPath, nil, nil), nil
}

// ActivityBannerGenericSpec fetches the generic banner (client fallback).
func (Core) ActivityBannerGenericSpec(acc *core.Account) (*engine.RequestSpec, error) {
	t, err := tokensOf(acc)
	if err != nil {
		return nil, err
	}
	return activitySpec(acc, t, "GET", activityBannerGeneric, nil, nil), nil
}

// InviteCodeSpec fetches the account's invite code.
func (Core) InviteCodeSpec(acc *core.Account) (*engine.RequestSpec, error) {
	t, err := tokensOf(acc)
	if err != nil {
		return nil, err
	}
	return activitySpec(acc, t, "GET", inviteCodePath, nil, nil), nil
}

// InviteRecordsSpec fetches the invitee list and totals.
func (Core) InviteRecordsSpec(acc *core.Account) (*engine.RequestSpec, error) {
	t, err := tokensOf(acc)
	if err != nil {
		return nil, err
	}
	return activitySpec(acc, t, "GET", inviteRecordsPath, nil, nil), nil
}

// AmbassadorStatusSpec fetches the ambassador flag.
func (Core) AmbassadorStatusSpec(acc *core.Account) (*engine.RequestSpec, error) {
	t, err := tokensOf(acc)
	if err != nil {
		return nil, err
	}
	return activitySpec(acc, t, "GET", ambassadorStatusPath, nil, nil), nil
}

// GrowthBuddyInfoSpec fetches growth-buddy state (official path; replaces the
// plugin's old POST /activity/growth/buddy/quota).
func (Core) GrowthBuddyInfoSpec(acc *core.Account) (*engine.RequestSpec, error) {
	t, err := tokensOf(acc)
	if err != nil {
		return nil, err
	}
	return activitySpec(acc, t, "GET", growthBuddyInfoPath, nil, nil), nil
}

// GrowthTravelClaimSpecDN claims the travel reward on the desktop path. The
// client posts an empty JSON body.
func (Core) GrowthTravelClaimSpecDN(acc *core.Account) (*engine.RequestSpec, error) {
	t, err := tokensOf(acc)
	if err != nil {
		return nil, err
	}
	spec := activitySpec(acc, t, "POST", growthTravelClaimPathDN, nil, []byte("{}"))
	spec.Headers.Set("Content-Type", "application/json")
	return spec, nil
}

// --- parsers ---

// ActivityAction is the CTA attached to a banner. The client only ever emits
// open_url or switch_model.
type ActivityAction struct {
	Type        string `json:"type"`
	Label       string `json:"label,omitempty"`
	URL         string `json:"url,omitempty"`
	ModelID     string `json:"modelId,omitempty"`
	FallbackURL string `json:"fallbackUrl,omitempty"`
}

// ActivityBanner mirrors the client's mapBanner output.
type ActivityBanner struct {
	ID            string          `json:"id"`
	Active        bool            `json:"active"`
	BannerContent string          `json:"bannerContent"`
	Link          string          `json:"link,omitempty"`
	Level         int             `json:"level,omitempty"`
	StartTime     string          `json:"startTime,omitempty"`
	EndTime       string          `json:"endTime,omitempty"`
	Action        *ActivityAction `json:"action,omitempty"`
}

// ParseActivityBanner decodes {code,msg,data}. A non-zero code or missing data
// yields (nil, nil): the client treats that as "no banner", not an error.
func ParseActivityBanner(raw []byte) (*ActivityBanner, error) {
	var root struct {
		Code int             `json:"code"`
		Msg  string          `json:"msg"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, fmt.Errorf("activity banner not JSON: %w", err)
	}
	if root.Code != 0 || len(root.Data) == 0 || string(root.Data) == "null" {
		return nil, nil
	}
	var d struct {
		ActivityID     string `json:"activity_id"`
		Status         string `json:"status"`
		ActivityOnline bool   `json:"activity_online_status"`
		BannerContent  string `json:"banner_content"`
		DetailLink     string `json:"detail_link"`
		ActivityLevel  int    `json:"activity_level"`
		StartTime      string `json:"start_time"`
		EndTime        string `json:"end_time"`
		Action         *struct {
			Type        string `json:"type"`
			Label       string `json:"label"`
			URL         string `json:"url"`
			ModelID     string `json:"model_id"`
			FallbackURL string `json:"fallback_url"`
		} `json:"action"`
	}
	if err := json.Unmarshal(root.Data, &d); err != nil {
		return nil, fmt.Errorf("activity banner data: %w", err)
	}
	out := &ActivityBanner{
		ID:            d.ActivityID,
		Active:        d.ActivityOnline && d.Status == "None",
		BannerContent: d.BannerContent,
		Link:          d.DetailLink,
		Level:         d.ActivityLevel,
		StartTime:     d.StartTime,
		EndTime:       d.EndTime,
	}
	if a := d.Action; a != nil && (a.Type == "open_url" || a.Type == "switch_model") {
		out.Action = &ActivityAction{
			Type: a.Type, Label: a.Label, URL: a.URL,
			ModelID: a.ModelID, FallbackURL: a.FallbackURL,
		}
	}
	return out, nil
}

// InviteCode is the account's shareable code.
type InviteCode struct {
	InviteCode string `json:"inviteCode"`
	ExpiresAt  string `json:"expiresAt,omitempty"`
}

// ParseInviteCode decodes {code,data:{invite_code,expires_at}}.
func ParseInviteCode(raw []byte) (*InviteCode, error) {
	var root struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			InviteCode string `json:"invite_code"`
			ExpiresAt  string `json:"expires_at"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, fmt.Errorf("invite code not JSON: %w", err)
	}
	if root.Code != 0 {
		return nil, fmt.Errorf("invite code code=%d msg=%s", root.Code, root.Msg)
	}
	code := strings.TrimSpace(root.Data.InviteCode)
	if code == "" {
		return nil, nil
	}
	return &InviteCode{InviteCode: code, ExpiresAt: root.Data.ExpiresAt}, nil
}

// InviteFriend is one invitee.
type InviteFriend struct {
	UserID       string `json:"userId"`
	UserName     string `json:"userName,omitempty"`
	Email        string `json:"email,omitempty"`
	RegisteredAt string `json:"registeredAt,omitempty"`
	Activated    bool   `json:"activated"`
	CreditsTags  []int  `json:"creditsTags,omitempty"`
}

// InviteRecords is the invitee list plus totals.
type InviteRecords struct {
	Friends      []InviteFriend `json:"friends"`
	TotalInvited int            `json:"totalInvited"`
	TotalUsed    int            `json:"totalUsed"`
	TotalCredits int            `json:"totalCredits"`
}

// ParseInviteRecords decodes the invitee payload.
func ParseInviteRecords(raw []byte) (*InviteRecords, error) {
	var root struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			Friends []struct {
				UserID       string        `json:"user_id"`
				UserName     string        `json:"user_name"`
				Email        string        `json:"email"`
				RegisteredAt string        `json:"registered_at"`
				Activated    bool          `json:"activated"`
				CreditsTags  []json.Number `json:"credits_tags"`
			} `json:"friends"`
			TotalInvited int `json:"total_invited"`
			TotalUsed    int `json:"total_used"`
			TotalCredits int `json:"total_credits"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, fmt.Errorf("invite records not JSON: %w", err)
	}
	if root.Code != 0 {
		return nil, fmt.Errorf("invite records code=%d msg=%s", root.Code, root.Msg)
	}
	out := &InviteRecords{
		Friends:      make([]InviteFriend, 0, len(root.Data.Friends)),
		TotalInvited: root.Data.TotalInvited,
		TotalUsed:    root.Data.TotalUsed,
		TotalCredits: root.Data.TotalCredits,
	}
	for _, f := range root.Data.Friends {
		tags := make([]int, 0, len(f.CreditsTags))
		for _, n := range f.CreditsTags {
			if v, err := n.Int64(); err == nil {
				tags = append(tags, int(v))
			}
		}
		out.Friends = append(out.Friends, InviteFriend{
			UserID: f.UserID, UserName: f.UserName, Email: f.Email,
			RegisteredAt: f.RegisteredAt, Activated: f.Activated, CreditsTags: tags,
		})
	}
	return out, nil
}

// ParseAmbassadorStatus decodes {code,data:{is_ambassador}} or the desktop
// camelCase variant {code,data:{isAmbassador}}.
func ParseAmbassadorStatus(raw []byte) (bool, error) {
	var root struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			IsAmbassador  bool `json:"is_ambassador"`
			IsAmbassadorC bool `json:"isAmbassador"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &root); err != nil {
		return false, fmt.Errorf("ambassador status not JSON: %w", err)
	}
	if root.Code != 0 {
		return false, fmt.Errorf("ambassador status code=%d msg=%s", root.Code, root.Msg)
	}
	return root.Data.IsAmbassador || root.Data.IsAmbassadorC, nil
}

// ParseGrowthBuddyInfo decodes the growth-buddy payload. The exact shape is not
// pinned upstream, so the whole data object is surfaced as a map for the UI.
func ParseGrowthBuddyInfo(raw []byte) (map[string]any, error) {
	var root struct {
		Code int            `json:"code"`
		Msg  string         `json:"msg"`
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, fmt.Errorf("growth buddy not JSON: %w", err)
	}
	if root.Code != 0 {
		return nil, fmt.Errorf("growth buddy code=%d msg=%s", root.Code, root.Msg)
	}
	return root.Data, nil
}

// ParseTravelClaimOK reports whether the desktop travel-claim call succeeded.
func ParseTravelClaimOK(raw []byte) (bool, error) {
	var root struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}
	if err := json.Unmarshal(raw, &root); err != nil {
		// Some builds answer 204/empty — treat that as success.
		if len(strings.TrimSpace(string(raw))) == 0 {
			return true, nil
		}
		return false, fmt.Errorf("travel claim not JSON: %w", err)
	}
	if root.Code != 0 {
		return false, fmt.Errorf("travel claim code=%d msg=%s", root.Code, root.Msg)
	}
	return true, nil
}
