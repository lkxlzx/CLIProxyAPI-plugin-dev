package wb_intl

// growth.go: WorkBuddy 国际版每日活跃（与国内版连续登录同一逻辑）。
//
// 国际版没有签到，官方"每日活跃"= 每天用低倍率模型跑一次轻量对话，再向
// billing 域 /v2/report 上报一条 chat_request_send 事件点亮 growth 连登。
// 端点跟着身分走：国际版 base = www.workbuddy.ai（国内版是 codebuddy.cn）。
// 事件字段与国内版同一套上游校验（userId 必填，否则 200 静默丢弃）。

import (
	"encoding/json"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
)

// billingReportPath is the chat-activity telemetry sink (shared path; the host
// differs per realm).
const billingReportPath = "/v2/report"

// intlChatEvent mirrors the client chat_request_send telemetry event. Field set
// matches the 2026-12-10/11 INTL capture; userId is mandatory. Keep the capture's
// model id/name pair (deepseek-v4.1-flash / Deepseek-V4.1-Flash) — a fabricated
// model name is a risk-control signal.
type intlChatEvent struct {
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
	IsMaxMode             bool   `json:"isMaxMode"`
	MentionContexts       []any  `json:"mentionContexts"`
	KnowledgeID           []any  `json:"knowledgeId"`
	KnowledgeName         []any  `json:"knowledgeName"`
	CodebaseID            string `json:"codebaseId"`
	MentionContextCount   int    `json:"mentionContextCount"`
	Command               string `json:"command"`
	RecommendID           string `json:"recommendId"`
	SkillID               string `json:"skillId"`
	PresentAt             int64  `json:"presentAt"`
	TraceID               string `json:"traceId"`
	RootRequestID         string `json:"rootRequestId"`
	ParentConversationID  string `json:"parentConversationId"`
	AgentName             string `json:"agentName"`
	AgentType             string `json:"agentType"`
	VcsType               string `json:"vcsType"`
	VcsRepo               string `json:"vcsRepo"`
	VcsBranchName         string `json:"vcsBranchName"`
	VcsRevID              string `json:"vcsRevId"`
	BuddyID               string `json:"buddyId"`
	BuddyName             string `json:"buddyName"`
	UserID                string `json:"userId"`
}

func intlBucketKey(acc *core.Account) string { return "workbuddy|" + acc.UID }

// ReportActivitySpec posts one chat_request_send event to the intl billing
// domain (/v2/report on www.workbuddy.ai). Verifies the day's activity, which
// lights the growth streak — identical logic to the CN report, different host.
func (Core) ReportActivitySpec(acc *core.Account) (*engine.RequestSpec, error) {
	t, err := tokensOf(acc)
	if err != nil {
		return nil, err
	}
	now := time.Now().UnixMilli()
	convID := "wb-" + wbMessageID()
	traceID := wbMessageID()
	ev := intlChatEvent{
		EventCode: "chat_request_send", Timestamp: now, Mode: "craft",
		ConversationID: convID, RequestID: convID, InputLength: 12,
		RequestModelID: "deepseek-v4.1-flash", RequestModelName: "Deepseek-V4.1-Flash",
		IsMaxMode:       true,
		MentionContexts: []any{}, KnowledgeID: []any{}, KnowledgeName: []any{},
		PresentAt: now, TraceID: traceID, RootRequestID: convID, ParentConversationID: convID,
		AgentName: "cli", AgentType: "main", VcsType: "unknown", UserID: acc.UID,
	}
	payload, _ := json.Marshal([]intlChatEvent{ev})
	// chat_request_send is the client's chat telemetry event; the capture shows
	// this family going out on the anonymous /v2/report profile (no
	// Authorization / X-User-Id / X-Domain / device token).
	h := reportHeaders(acc, t, false)
	return &engine.RequestSpec{
		Method: "POST", URL: billingBase + billingReportPath, Headers: h, Body: payload,
		ProxyURL: acc.ProxyURL, BucketKey: intlBucketKey(acc),
	}, nil
}
