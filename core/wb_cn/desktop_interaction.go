package wb_cn

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// Desktop state is anchored to an account/product and the host session, never
// to a generated request ID. Calls without a host session are isolated unless
// the caller explicitly supplies a conversation identity.
//
// Optional metadata.workbuddy inputs are local controls, removed before sending:
// conversation_id, interaction_id (wire convReq), prompt_id (baggage convReq),
// trace_id, parent_span_id, client_send_time, context_window_id,
// previous_window_id, previous_message_id, step_index, new_context_window,
// growth_input_length and purpose. Official extra_vars are preserved verbatim.
// A new window defaults to the first request, a compact boundary, or a new turn
// following tools. That default matches the capture, but is not a reconstruction
// of arbitrary clients' unobservable internal context-window decisions.
type cnDesktopTurn struct {
	wireID, promptID, trace, parent, sendTime string
	step                                      int
	previous                                  string
	query                                     string
}

type cnDesktopSession struct {
	conversation, window, previousWindow string
	turns                                map[string]*cnDesktopTurn
	pending                              map[string]*cnDesktopTurn
	latest                               *cnDesktopTurn
	updated                              time.Time
}

type cnDesktopRequest struct {
	conversation, session, wireID, promptID string
	trace, parent, sendTime, messageID      string
	purpose                                 string
	harness                                 cnHarness
	growthLength                            int
	first                                   bool
}

var cnDesktopSessions = struct {
	sync.Mutex
	entries map[string]*cnDesktopSession
}{entries: make(map[string]*cnDesktopSession)}

var cnDesktopQueryRE = regexp.MustCompile(`(?s)<user_query>\s*(.*?)\s*</user_query>`)

func cnDesktopControls(body map[string]any) map[string]any {
	metadata, _ := body["metadata"].(map[string]any)
	controls, _ := metadata["workbuddy"].(map[string]any)
	return controls
}

func cnDesktopText(m map[string]any) string {
	if s, ok := m["content"].(string); ok {
		return s
	}
	parts, _ := m["content"].([]any)
	var b strings.Builder
	for _, raw := range parts {
		p, _ := raw.(map[string]any)
		if shared.Str(p["type"]) == "text" {
			b.WriteString(shared.Str(p["text"]))
		}
	}
	return b.String()
}

func cnDesktopQuery(text string) string {
	if matches := cnDesktopQueryRE.FindAllStringSubmatch(text, -1); len(matches) > 0 {
		return strings.TrimSpace(matches[len(matches)-1][1])
	}
	text = strings.TrimSpace(text)
	if strings.HasPrefix(text, "<session>") && strings.HasSuffix(text, "</session>") {
		text = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(text, "<session>"), "</session>"))
	}
	return text
}

func cnDesktopUUIDv4() string {
	b, _ := hex.DecodeString(wbRandomHex(16))
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	s := hex.EncodeToString(b)
	return s[:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:]
}

func cnDesktopNewTurn(query string) *cnDesktopTurn {
	promptID := wbMessageID()
	return &cnDesktopTurn{
		wireID: promptID, promptID: promptID,
		trace: strings.ReplaceAll(cnDesktopUUIDv4(), "-", ""), parent: wbRandomHex(8),
		sendTime: strconv.FormatInt(time.Now().UnixMilli(), 10), query: query,
	}
}

func cnDesktopMeta(body map[string]any) map[string]any {
	extra, _ := body["extra_vars"].(map[string]any)
	var meta map[string]any
	_ = json.Unmarshal([]byte(shared.Str(extra["harnessMetadata"])), &meta)
	return meta
}

// cnDesktopPurpose detects the active compact boundary, not a historical
// isCompactInternal message left in all later requests (L156 versus L163).
func cnDesktopPurpose(body map[string]any, controls map[string]any, model string) string {
	if purpose := shared.Str(controls["purpose"]); purpose != "" {
		return purpose
	}
	if wbDesktopPurpose(model) == "conversation_topic" {
		return "conversation_topic"
	}
	messages, _ := body["messages"].([]any)
	for i := len(messages) - 1; i >= 0; i-- {
		m, _ := messages[i].(map[string]any)
		if shared.Str(m["role"]) == "assistant" {
			break
		}
		if m["isCompactInternal"] == true {
			return "conversation:compact"
		}
	}
	return "conversation"
}

func cnDesktopNext(acc *core.Account, product, hostSession, model string, body map[string]any) cnDesktopRequest {
	controls := cnDesktopControls(body)
	purpose := cnDesktopPurpose(body, controls, model)
	topic := purpose == "conversation_topic"
	messages, _ := body["messages"].([]any)
	lastUser, previousUser := -1, -1
	for i, raw := range messages {
		m, _ := raw.(map[string]any)
		if cnUserInput(m) && m["isCompactInternal"] != true {
			previousUser, lastUser = lastUser, i
		}
	}
	var user map[string]any
	if lastUser >= 0 {
		user, _ = messages[lastUser].(map[string]any)
	}
	query := cnDesktopQuery(cnDesktopText(user))
	promptID := shared.Str(user["conversationRequestId"])
	key := promptID
	if key == "" {
		// Ignore system prompt rewrites and model changes; retain the entire
		// user/history prefix so repeated identical questions are separate turns.
		prefix := make([]any, 0, lastUser+1)
		for i := 0; i <= lastUser; i++ {
			m, _ := messages[i].(map[string]any)
			if shared.Str(m["role"]) != "system" && shared.Str(m["role"]) != "developer" {
				prefix = append(prefix, m)
			}
		}
		raw, _ := json.Marshal(prefix)
		sum := sha256.Sum256(raw)
		key = hex.EncodeToString(sum[:])
	}
	if explicit := shared.Str(controls["interaction_id"]); explicit != "" {
		key = explicit
	}
	conversation := firstNonEmpty(shared.Str(controls["conversation_id"]), shared.Str(body["conversation_id"]))
	// An official growth event can carry the otherwise missing main session ID.
	if event := cnDesktopOfficialGrowth(body); event != nil && conversation == "" {
		conversation = shared.Str(event["id"])
	}
	anchor := strings.TrimSpace(hostSession)
	if anchor == "" {
		anchor = conversation
	}
	if anchor == "" {
		anchor = cnDesktopUUIDv4()
	}
	namespace := strings.Join([]string{string(acc.Provider), acc.UID, acc.Domain, normalizeProduct(product), anchor}, "\x00")
	cnDesktopSessions.Lock()
	defer cnDesktopSessions.Unlock()
	now := time.Now()
	for k, s := range cnDesktopSessions.entries {
		if now.Sub(s.updated) >= time.Hour {
			delete(cnDesktopSessions.entries, k)
		}
	}
	s := cnDesktopSessions.entries[namespace]
	if s == nil {
		if len(cnDesktopSessions.entries) >= 512 {
			var oldest string
			var oldestTime time.Time
			for k, v := range cnDesktopSessions.entries {
				if oldest == "" || v.updated.Before(oldestTime) {
					oldest, oldestTime = k, v.updated
				}
			}
			delete(cnDesktopSessions.entries, oldest)
		}
		if conversation == "" {
			// The desktop client's main conversation is a UUIDv4 whether or not
			// the host forwarded a session (capture: 169 main requests, all v4).
			conversation = cnDesktopUUIDv4()
		}

		s = &cnDesktopSession{conversation: conversation, turns: map[string]*cnDesktopTurn{}, pending: map[string]*cnDesktopTurn{}}
		cnDesktopSessions.entries[namespace] = s
	}
	s.updated = now
	turn := s.turns[key]
	if topic {
		if s.latest != nil && s.latest.query == query {
			turn = s.latest
		}
		if turn == nil {
			turn = s.pending[query]
		}
		if turn == nil {
			turn = cnDesktopNewTurn(query)
			s.pending[query] = turn
		}
	} else if turn == nil {
		turn = s.pending[query]
		if turn == nil && len(s.pending) == 1 {
			for pendingKey, candidate := range s.pending {
				turn = candidate
				delete(s.pending, pendingKey)
			}
		}
		if turn == nil {
			turn = cnDesktopNewTurn(query)
		}
		delete(s.pending, query)
		s.turns[key] = turn
		s.latest = turn
		if len(s.turns) > 512 {
			// Keep the active turn when bounding a long-lived host session.
			s.turns = map[string]*cnDesktopTurn{key: turn}
		}
	}
	first := turn.step == 0
	for k, target := range map[string]*string{
		"prompt_id": &turn.promptID, "trace_id": &turn.trace,
		"parent_span_id": &turn.parent, "client_send_time": &turn.sendTime,
	} {
		if value := shared.Str(controls[k]); value != "" {
			*target = value
		}
	}
	if value := shared.Str(controls["interaction_id"]); value != "" && !topic {
		turn.wireID = value
	}
	rotate := s.window == ""
	if first && !topic {
		rotate = rotate || purpose == "conversation:compact"
		// The observed window replacement follows turns with tool history.
		// Upstream metadata can explicitly override this inferred boundary.
		for i := previousUser + 1; i < lastUser; i++ {
			m, _ := messages[i].(map[string]any)
			calls, _ := m["tool_calls"].([]any)
			if shared.Str(m["role"]) == "tool" || len(calls) != 0 {
				rotate = true
			}
		}
		if value, ok := controls["new_context_window"].(bool); ok {
			rotate = value || s.window == ""
		}
		if rotate {
			if s.window != "" && purpose != "conversation:compact" && shared.Str(controls["interaction_id"]) == "" {
				turn.wireID = wbMessageID()
			}
			s.previousWindow, s.window = s.window, wbUUIDv7()
		}
	}
	meta := cnDesktopMeta(body)
	if !topic {
		if v := firstNonEmpty(shared.Str(controls["context_window_id"]), shared.Str(meta["contextWindowId"])); v != "" {
			rotate = v != s.window
			s.window = v
		}
		if v, exists := meta["previousWindowId"]; exists {
			s.previousWindow = shared.Str(v)
		}
		if v, exists := controls["previous_window_id"]; exists {
			s.previousWindow = shared.Str(v)
		}
	}
	messageID := wbMessageID()
	r := cnDesktopRequest{
		conversation: s.conversation, session: s.conversation, wireID: turn.wireID, promptID: turn.promptID,
		trace: turn.trace, parent: turn.parent, sendTime: turn.sendTime, messageID: messageID,
		purpose: purpose, first: first,
		harness: cnHarness{contextWindowID: s.window, prevWindowID: s.previousWindow, prevMessageID: turn.previous, stepIndex: turn.step},
	}
	if topic {
		r.conversation, r.wireID = wbUUIDv7(), wbMessageID()
		r.harness = cnHarness{contextWindowID: wbUUIDv7()}
		return r
	}
	if v, ok := meta["stepIndex"]; ok {
		r.harness.stepIndex = shared.ToInt(v)
	}
	if v, ok := controls["step_index"]; ok {
		r.harness.stepIndex = shared.ToInt(v)
	}
	if v, ok := controls["previous_message_id"]; ok {
		r.harness.prevMessageID = shared.Str(v)
	}
	r.first = r.harness.stepIndex == 0
	// JS string length, excluding reasoning, function arguments and tool output.
	// A replaced window resubmits textual history (capture 8/8 growth events);
	// an unchanged window submits only the new user input (L163 and L626).
	if r.first {
		for i, raw := range messages {
			m, _ := raw.(map[string]any)
			role := shared.Str(m["role"])
			if (rotate && (role == "user" || role == "assistant")) || (!rotate && i == lastUser) {
				r.growthLength += len(utf16.Encode([]rune(cnDesktopText(m))))
			}
		}
	}
	if value, ok := controls["growth_input_length"]; ok {
		r.growthLength = shared.ToInt(value)
	}
	turn.step, turn.previous = r.harness.stepIndex+1, messageID
	return r
}

func cnDesktopOfficialGrowth(body map[string]any) map[string]any {
	extra, _ := body["extra_vars"].(map[string]any)
	var events []map[string]any
	if json.Unmarshal([]byte(shared.Str(extra["growthEvent"])), &events) == nil {
		for _, event := range events {
			if shared.Str(event["eventCode"]) == "chat_request_send" {
				return event
			}
		}
	}
	return nil
}

func (r cnDesktopRequest) applyHeaders(h http.Header) {
	h.Set("X-Agent-Purpose", r.purpose)
	h.Set("X-Conversation-ID", r.conversation)
	h.Set("X-Conversation-Request-ID", r.wireID)
	h.Set("X-Conversation-Message-ID", r.messageID)
	h.Set("X-Request-ID", r.messageID)
	if r.purpose == "conversation_topic" {
		h.Del("X-Root-Request-ID")
		h.Set("X-Agent-Type", "auxiliary")
	} else {
		h.Set("X-Root-Request-ID", r.wireID)
		h.Set("X-Agent-Type", "main")
	}
	h.Del("X-Context-Compacted")
	if r.purpose == "conversation:compact" {
		h.Set("X-Context-Compacted", "auto")
	}
	span := wbRandomHex(8)
	h.Set("X-Trace-ID", r.trace)
	h.Set("X-B3-TraceId", r.trace)
	h.Set("X-B3-ParentSpanId", r.parent)
	h.Set("X-B3-SpanId", span)
	h.Set("X-B3-Sampled", "1")
	h.Set("traceparent", "00-"+r.trace+"-"+span+"-01")
	h.Set("b3", r.trace+"-"+span+"-1-"+r.parent)
	h.Set("baggage", "buddyId=,buddyName=,workbuddy.prompt_request_id="+r.trace+
		",workbuddy.client_send_time="+r.sendTime+",codebuddy.session_id="+r.session+
		",codebuddy.conversation_request_id="+r.promptID+",x-agent-intent=craft")
}

func (r cnDesktopRequest) applyBody(body map[string]any, model string, models []core.ModelInfo) {
	topic := r.purpose == "conversation_topic"
	applyCNDesktopHarnessExtraVars(body, r.harness, topic)
	if r.first && !topic {
		applyCNGrowthEventLength(body, r.growthLength, r.conversation, model, models)
	}
	// These host controls are not part of the official model body contract.
	delete(body, "conversation_id")
	if metadata, ok := body["metadata"].(map[string]any); ok {
		delete(metadata, "workbuddy")
		if len(metadata) == 0 {
			delete(body, "metadata")
		}
	}
}
