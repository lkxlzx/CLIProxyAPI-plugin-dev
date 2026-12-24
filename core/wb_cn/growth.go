package wb_cn

// growth.go: CN growth-center upstream surface.
//
// Evidence (2026-12-08 capture) shows the whole growth-center surface —
// task list/accept/claim, streak, redeem, lottery, buddy quota/open, energy,
// heatmap, travel — is served by https://www.workbuddy.cn. The old comment
// split growth across copilot.tencent.com / codebuddy.cn / workbuddy.cn; using
// copilot.tencent.com for growth calls sent them to the wrong host and made
// auto-claim silently fail. Billing calls (resource summary / report) live on
// the chat/billing base selected by product (see growth.go ReportActivitySpec
// and credits.go).
//
// Realm gating: growth center only exists for CN accounts.

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
)

// GrowthClientToken mints the client_token idempotency token the streak redeem /
// lottery draw / buddy open endpoints expect (front-end randomUUID semantics).
func GrowthClientToken() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return fmt.Sprintf("%s-%s-%s-%s-%s",
		hex.EncodeToString(b[0:4]), hex.EncodeToString(b[4:6]), hex.EncodeToString(b[6:8]),
		hex.EncodeToString(b[8:10]), hex.EncodeToString(b[10:16]))
}

// legacy growth-center endpoint paths. The official 5.12.3 client no longer
// calls these (activity.go holds the current surface); they are fallbacks only.
// Do NOT "normalize" the /v2 prefix away — tasks carry it, travel/streak do not.
const (
	growthTasksListPath   = "/v2/activity/growth/tasks"
	growthTasksAcceptPath = "/v2/activity/growth/tasks/accept"

	growthTravelStatusPath = "/activity/growth/buddy/travel/status"
	growthTravelDepartPath = "/activity/growth/buddy/travel/depart"
	growthTravelClaimPath  = "/activity/growth/buddy/travel/claim"

	growthStreakPath         = "/activity/growth/streak"
	growthRedeemPath         = "/activity/growth/redeem"
	growthLotterySummary     = "/activity/growth/lottery/summary"
	growthLotteryChancesPath = "/activity/growth/lottery/chances"
	growthLotteryDrawPath    = "/activity/growth/lottery/draw"
	growthBuddyQuotaPath     = "/activity/growth/buddy/quota"
	growthBuddyOpenPath      = "/activity/growth/buddy/open"
	growthEnergyPath         = "/activity/growth/energy"
	growthHeatmapPath        = "/activity/growth/heatmap"

	billingReportPath       = "/v2/report"
	billingClaimGiftPath    = "/billing/meter/claim-gift"
	billingClaimCompensPath = "/billing/meter/claim-compensation"
)

// growthWebBaseCN hosts the growth-center surface (all routes).
const growthWebBaseCN = "https://www.workbuddy.cn"

// growthBucketKey scopes per-account concurrency.
func growthBucketKey(acc *core.Account) string { return "workbuddy-cn|" + acc.UID }

// growthSpec builds a spec for the LEGACY growth-center surface. The official
// 5.12.3 desktop client no longer calls most of these paths (activity.go holds
// the ones it does), so they are a fallback only and must be requested WITHOUT
// browser markers (Origin/Referer) so the gateway sees the same desktop identity
// as every other call.
func growthSpec(acc *core.Account, base, method, path string, body any) (*engine.RequestSpec, error) {
	t, err := tokensOf(acc)
	if err != nil {
		return nil, err
	}
	var payload []byte
	if body != nil {
		payload, _ = json.Marshal(body)
	}
	// Growth paths are driven by the web growth center, so they use the browser
	// identity the page sends (see activity.go browserHeaders).
	h := browserHeaders(acc, t)
	if method == "POST" && body != nil {
		h.Set("Content-Type", "application/json")
	}
	if dept := departmentInfo(acc); dept != "" {
		h.Set("X-Department-Info", dept)
	}
	return &engine.RequestSpec{
		Method: method, URL: base + path, Headers: h, Body: payload,
		ProxyURL: acc.ProxyURL, BucketKey: growthBucketKey(acc),
	}, nil
}

// GrowthListTasksSpec returns the task-list request.
func (Core) GrowthListTasksSpec(acc *core.Account) (*engine.RequestSpec, error) {
	return growthSpec(acc, growthWebBaseCN, "GET", growthTasksListPath, nil)
}

// GrowthAcceptTasksSpec enrolls tasks: body {"task_codes":[...]}.
func (Core) GrowthAcceptTasksSpec(acc *core.Account, codes []string) (*engine.RequestSpec, error) {
	return growthSpec(acc, growthWebBaseCN, "POST", growthTasksAcceptPath, map[string]any{"task_codes": codes})
}

// GrowthClaimSpec claims ONE task reward. Evidence: POST
// /v2/activity/growth/tasks/<code>/claim with an empty JSON body, browser
// identity on www.workbuddy.cn.
func (Core) GrowthClaimSpec(acc *core.Account, taskCode string) (*engine.RequestSpec, error) {
	t, err := tokensOf(acc)
	if err != nil {
		return nil, err
	}
	h := browserHeaders(acc, t)
	h.Set("Content-Type", "application/json")
	if dept := departmentInfo(acc); dept != "" {
		h.Set("X-Department-Info", dept)
	}
	return &engine.RequestSpec{
		Method: "POST", URL: growthWebBaseCN + "/v2/activity/growth/tasks/" + pathEscape(taskCode) + "/claim",
		Headers: h, Body: []byte("{}"), ProxyURL: acc.ProxyURL, BucketKey: growthBucketKey(acc),
	}, nil
}

// GrowthStreakSpec returns the streak/tier payload request.
func (Core) GrowthStreakSpec(acc *core.Account) (*engine.RequestSpec, error) {
	return growthSpec(acc, growthWebBaseCN, "GET", growthStreakPath, nil)
}

// GrowthLotteryChancesSpec returns the primary chances endpoint.
func (Core) GrowthLotteryChancesSpec(acc *core.Account) (*engine.RequestSpec, error) {
	return growthSpec(acc, growthWebBaseCN, "GET", growthLotteryChancesPath, nil)
}

// GrowthLotterySummarySpec returns the legacy chances fallback endpoint.
func (Core) GrowthLotterySummarySpec(acc *core.Account) (*engine.RequestSpec, error) {
	return growthSpec(acc, growthWebBaseCN, "GET", growthLotterySummary, nil)
}

// GrowthTravelStatusSpec returns cat-travel status.
func (Core) GrowthTravelStatusSpec(acc *core.Account) (*engine.RequestSpec, error) {
	return growthSpec(acc, growthWebBaseCN, "GET", growthTravelStatusPath, nil)
}

// GrowthTravelDepartSpec departs the cat to a location.
func (Core) GrowthTravelDepartSpec(acc *core.Account, locationID int) (*engine.RequestSpec, error) {
	return growthSpec(acc, growthWebBaseCN, "POST", growthTravelDepartPath, map[string]any{"location_id": locationID})
}

// GrowthTravelClaimSpec claims an arrived trip. Evidence: POST
// /activity/growth/buddy/travel/claim with an empty JSON body (the trip is
// identified server-side by the active arrived record, not by a body field).
func (Core) GrowthTravelClaimSpec(acc *core.Account, recordID int64) (*engine.RequestSpec, error) {
	_ = recordID
	return growthSpec(acc, growthWebBaseCN, "POST", growthTravelClaimPath, map[string]any{})
}

// GrowthBuddyQuotaSpec returns the buddy box quota (energy sink).
//
// LEGACY: the official client replaces this with GET /v2/activity/growth/buddy/info
// (see GrowthBuddyInfoSpec in activity.go). Kept as a fallback for servers that
// still serve the old path.
func (Core) GrowthBuddyQuotaSpec(acc *core.Account) (*engine.RequestSpec, error) {
	return growthSpec(acc, growthWebBaseCN, "GET", growthBuddyQuotaPath, nil)
}

// GrowthBuddyOpenSpec spends energy to open buddy boxes.
func (Core) GrowthBuddyOpenSpec(acc *core.Account, count int) (*engine.RequestSpec, error) {
	return growthSpec(acc, growthWebBaseCN, "POST", growthBuddyOpenPath, map[string]any{"count": count, "client_token": GrowthClientToken()})
}

// GrowthEnergySpec returns the energy balance.
func (Core) GrowthEnergySpec(acc *core.Account) (*engine.RequestSpec, error) {
	return growthSpec(acc, growthWebBaseCN, "GET", growthEnergyPath, nil)
}

// GrowthRedeemSpec exchanges one streak tier.
func (Core) GrowthRedeemSpec(acc *core.Account, tier any) (*engine.RequestSpec, error) {
	return growthSpec(acc, growthWebBaseCN, "POST", growthRedeemPath, map[string]any{"tier": tier, "client_token": GrowthClientToken()})
}

// GrowthLotteryDrawSpec spends one lottery chance.
func (Core) GrowthLotteryDrawSpec(acc *core.Account) (*engine.RequestSpec, error) {
	return growthSpec(acc, growthWebBaseCN, "POST", growthLotteryDrawPath, map[string]any{"client_token": GrowthClientToken()})
}

// --- parsers ---------------------------------------------------------------

// GrowthAPIEnvelope is the raw {code,msg,data} envelope used by growth endpoints.
type GrowthAPIEnvelope struct {
	Code int             `json:"code"`
	Msg  string          `json:"msg"`
	Data json.RawMessage `json:"data"`
}

// UnwrapGrowthData validates the envelope and returns data (or an error).
func UnwrapGrowthData(raw []byte) (json.RawMessage, error) {
	var env GrowthAPIEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("parse envelope: %w", err)
	}
	if env.Code != 0 {
		return nil, &GrowthBizError{Code: env.Code, Msg: env.Msg}
	}
	return env.Data, nil
}

// GrowthBizError is a business-level (code != 0) upstream rejection.
type GrowthBizError struct {
	Code int
	Msg  string
}

func (e *GrowthBizError) Error() string { return fmt.Sprintf("code=%d msg=%s", e.Code, e.Msg) }

// GrowthTask is one entry of the growth task list.
type GrowthTask struct {
	TaskCode     string `json:"task_code"`
	Title        string `json:"title,omitempty"`
	Description  string `json:"description,omitempty"`
	TaskDesc     string `json:"task_desc,omitempty"`
	RewardCredit int64  `json:"reward_credit,omitempty"`
	RewardEnergy int64  `json:"reward_energy,omitempty"`
	TaskType     string `json:"task_type,omitempty"`
	JumpURL      string `json:"jump_url,omitempty"`
	Locked       bool   `json:"locked,omitempty"`
	AcceptStatus string `json:"accept_status,omitempty"`
	Status       string `json:"status,omitempty"`
	Target       int64  `json:"target"`
	Current      int64  `json:"current"`
	Claimable    bool   `json:"claimable,omitempty"`
	Claimed      bool   `json:"claimed,omitempty"`
	// ClaimableExplicit / ClaimedExplicit record that upstream sent the field
	// explicitly, so the parser can keep explicit false/true authoritative
	// instead of overwriting it with a progress-derived guess.
	ClaimableExplicit bool `json:"-"`
	ClaimedExplicit   bool `json:"-"`
}

// ParseGrowthTasks decodes the task list, folding progress object over flat fields.
// Explicit upstream claimable/claimed flags win over progress-derived guesses;
// absent flags fall back to the legacy AcceptStatus/progress rules.
func ParseGrowthTasks(data json.RawMessage) []GrowthTask {
	var resp struct {
		Tasks []json.RawMessage `json:"tasks"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil
	}
	out := make([]GrowthTask, 0, len(resp.Tasks))
	for _, rawTask := range resp.Tasks {
		var t struct {
			GrowthTask
			Progress json.RawMessage `json:"progress"`
		}
		if json.Unmarshal(rawTask, &t) != nil {
			continue
		}
		task := t.GrowthTask
		if len(t.Progress) > 0 && string(t.Progress) != "null" {
			var pr struct {
				Current int64 `json:"current"`
				Target  int64 `json:"target"`
			}
			if json.Unmarshal(t.Progress, &pr) == nil && (pr.Target > 0 || pr.Current > 0) {
				task.Current, task.Target = pr.Current, pr.Target
			}
		}
		var fields map[string]json.RawMessage
		_ = json.Unmarshal(rawTask, &fields)
		if v, ok := fields["claimed"]; ok {
			var b bool
			if json.Unmarshal(v, &b) == nil {
				task.ClaimedExplicit = true
				task.Claimed = b
			}
		} else {
			task.Claimed = task.AcceptStatus == "claimed"
		}
		if v, ok := fields["claimable"]; ok {
			var b bool
			if json.Unmarshal(v, &b) == nil {
				task.ClaimableExplicit = true
				task.Claimable = b && !task.Claimed && !task.Locked
			}
		} else {
			task.Claimable = !task.Claimed && !task.Locked &&
				(task.AcceptStatus == "completed" || (task.Target > 0 && task.Current >= task.Target))
		}
		out = append(out, task)
	}
	return out
}

// GrowthAcceptResult is one per-task outcome of a batch accept call.
type GrowthAcceptResult struct {
	TaskCode string `json:"task_code"`
	Status   string `json:"status"`
	Message  string `json:"message"`
}

// ParseGrowthAccept decodes accept results (falls back to "ok" per code).
func ParseGrowthAccept(data json.RawMessage, codes []string) ([]GrowthAcceptResult, error) {
	var resp struct {
		Results []GrowthAcceptResult `json:"results"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, fmt.Errorf("growth accept: decode response: %w", err)
	}
	if len(resp.Results) > 0 {
		return resp.Results, nil
	}
	out := make([]GrowthAcceptResult, 0, len(codes))
	for _, code := range codes {
		out = append(out, GrowthAcceptResult{TaskCode: code, Status: "ok"})
	}
	return out, nil
}

// GrowthClaimResult is the credit/energy granted by a task claim.
type GrowthClaimResult struct {
	AlreadyClaimed bool  `json:"already_claimed"`
	Credit         int64 `json:"credit"`
	Energy         int64 `json:"energy"`
}

// GrowthStreakFull is the streak + tiers payload.
type GrowthStreakFull struct {
	Streak struct {
		Days              int    `json:"days"`
		MonthTotalDays    int    `json:"month_total_days"`
		NextTier          string `json:"next_tier"`
		NextTierRemaining int    `json:"next_tier_remaining"`
	} `json:"streak"`
	MakeupCards struct {
		Balance int `json:"balance"`
		Max     int `json:"max"`
	} `json:"makeup_cards"`
	RedemptionStatus struct {
		Tier7dStatus  string `json:"tier_7d_status"`
		Tier14dStatus string `json:"tier_14d_status"`
		Tier28dStatus string `json:"tier_28d_status"`
		// Tiers carries the reward each tier pays out (verified live 2026-12-08):
		// {"tier":"7d","days":7,"credit":0,"energy":2,"cards":1,"chances":1}.
		// The panel shows these so a user knows what a 28-day run is worth.
		Tiers []GrowthTier `json:"tiers"`
	} `json:"redemption_status"`
}

// GrowthTier is one streak-redemption tier from /activity/growth/streak.
type GrowthTier struct {
	Tier    string `json:"tier"`
	Days    int    `json:"days"`
	Credit  int    `json:"credit"`
	Energy  int    `json:"energy"`
	Cards   int    `json:"cards"`
	Chances int    `json:"chances"`
}

// GrowthLotteryChances holds both endpoint shapes (balance|chances).
type GrowthLotteryChances struct {
	Balance int `json:"balance"`
	Chances int `json:"chances"`
}

// GrowthTravel is the travel status payload.
//
// Deprecated: kept for the automation paths that only need the state flags.
// It carries a strict SUBSET of travel/status, so anything time-related
// (depart_at / arrive_at / server_now / location) is lost on unmarshal. Use
// TravelStatus + DeriveTravelView for anything that renders a countdown.
type GrowthTravel struct {
	State             string `json:"state"`
	DailyLimitReached bool   `json:"daily_limit_reached"`
	RecordID          int64  `json:"record_id"`
	RewardCredit      int64  `json:"reward_credit"`
}

// GrowthTravelReward is the claim response.
type GrowthTravelReward struct {
	Credit       int64 `json:"credit"`
	RewardCredit int64 `json:"reward_credit"`
}

// GrowthBuddyQuota is the buddy box quota.
type GrowthBuddyQuota struct {
	Affordable   int `json:"affordable"`
	CostPerOpen  int `json:"cost_per_open"`
	MaxOpenCount int `json:"max_open_count"`
}

// GrowthEnergy is the energy balance.
type GrowthEnergy struct {
	Balance int64 `json:"balance"`
}

// pathEscape is url.PathEscape without importing net/url twice in callers.
func pathEscape(s string) string { return strings.ReplaceAll(strings.TrimSpace(s), "/", "%2F") }

// growthChatEvent mirrors the client chat_request_send telemetry event. UserID
// is REQUIRED — with it missing the server answers 200 but silently drops the
// event. The full field list is intentional (upstream tightened validation).
type growthChatEvent struct {
	EventCode             string `json:"eventCode"`
	Timestamp             int64  `json:"timestamp"`
	ReportDelay           int    `json:"reportDelay"`
	Mode                  string `json:"mode"`
	ConversationID        string `json:"conversationId"`
	RequestID             string `json:"requestId"`
	InputLength           int    `json:"inputLength"`
	RequestModelID        string `json:"requestModelId"`
	RequestModelName      string `json:"requestModelName"`
	IsPlan                bool   `json:"isPlan"`
	IsAutoExecuteTerminal bool   `json:"isAutoExecuteTerminal"`
	IsAutoModify          bool   `json:"isAutoModify"`
	CodebaseEnable        bool   `json:"codebaseEnable"`
	MaxToken              int    `json:"maxToken"`
	MaxSteps              int    `json:"maxSteps"`
	Temperature           int    `json:"temperature"`
	MaxRetries            int    `json:"maxRetries"`
	MentionContexts       []any  `json:"mentionContexts"`
	KnowledgeID           []any  `json:"knowledgeId"`
	KnowledgeName         []any  `json:"knowledgeName"`
	CodebaseID            string `json:"codebaseId"`
	MentionContextCount   int    `json:"mentionContextCount"`
	Command               string `json:"command"`
	ExpertID              string `json:"expertId"`
	RecommendID           string `json:"recommendId"`
	SkillID               string `json:"skillId"`
	SkillCount            int    `json:"skillCount"`
	TotalCount            int    `json:"totalCount"`
	FileURI               string `json:"fileUri"`
	PresentAt             int64  `json:"presentAt"`
	TraceID               string `json:"traceId"`
	RootRequestID         string `json:"rootRequestId"`
	ParentConversationID  string `json:"parentConversationId"`
	AgentName             string `json:"agentName"`
	AgentType             string `json:"agentType"`
	UserID                string `json:"userId"`
}

// ReportActivitySpec posts one chat_request_send event to the billing domain
// (/v2/report). Verifies the day's activity, which lights the growth streak.
func (Core) ReportActivitySpec(acc *core.Account) (*engine.RequestSpec, error) {
	tok, err := tokensOf(acc)
	if err != nil {
		return nil, err
	}
	now := time.Now().UnixMilli()
	convID := "wb-" + GrowthClientToken()
	ev := growthChatEvent{
		EventCode: "chat_request_send", Timestamp: now, Mode: "craft",
		ConversationID: convID, RequestID: convID, InputLength: 12,
		RequestModelID: "deepseek-v4.1-flash", RequestModelName: "DeepSeek-V4.1-Flash",
		MentionContexts: []any{}, KnowledgeID: []any{}, KnowledgeName: []any{},
		PresentAt: now, RootRequestID: convID, ParentConversationID: convID,
		AgentName: "default", AgentType: "conversation", UserID: acc.UID,
	}
	payload, _ := json.Marshal([]growthChatEvent{ev})
	h := billingHeaders(acc, tok)
	base := billingBase
	if normalizeProduct(tok.Product) == prodWorkBuddy {
		base = wbDesktopAPIBase(tok)
		h = wbDesktopReportHeaders(acc, tok, strings.TrimSpace(tok.AccessToken) != "")
	}
	return &engine.RequestSpec{
		Method: "POST", URL: base + billingReportPath, Headers: h, Body: payload,
		ProxyURL: acc.ProxyURL, BucketKey: growthBucketKey(acc),
	}, nil
}
