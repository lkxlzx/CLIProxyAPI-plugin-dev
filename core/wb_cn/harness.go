package wb_cn

// harness.go: the client's harness self-description, carried inside the model
// request body as extra_vars.
//
// WorkBuddy desktop — cap/wb/http-20261210.jsonl (171 chat requests, 170
// parseable bodies):
//
//	harnessMetadata  170/170  every model request
//	growthEvent        8/170  only the first request of a new user turn
//
// CodeBuddy IDE — cap/codebuddy.jsonl + cap/live/http-2026120[89].jsonl
// (181 chat requests, all parseable):
//
//	harnessMetadata  181/181  every model request, harnessVersion 2.188.1
//	growthEvent        0/181  never
//
// Both fields are stored as JSON *strings* inside the extra_vars object, not as
// nested objects. Both products carry previousWindowId; the INTL desktop client
// does not.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// cnHarnessVersion is the WorkBuddy desktop build the capture reports (matches
// the CLI/2.181.0 segment of its User-Agent). The IDE reports the harness build
// already declared as ideHarnessVersion in products.go (2.188.1, from the UA).
const cnHarnessVersion = "2.181.0"

// harnessVersionFor picks the reported harness build per product.
func harnessVersionFor(product string) string {
	if normalizeProduct(product) == prodIDE {
		return ideHarnessVersion
	}
	return cnHarnessVersion
}

// cnHarness is a request snapshot. Desktop state lives in desktop_interaction.go;
// IDE state lives in cnIDESessions below.
type cnHarness struct {
	contextWindowID string
	prevWindowID    string
	prevMessageID   string
	stepIndex       int
	updated         time.Time
}

// IDE state separates the host session/window from each user interaction. Topic
// calls borrow only their parent's trace/parent; they never advance its step.
// No general IDE window rotation rule has been recovered: only explicit controls
// or official harness metadata replace the session's current window.
type cnIDETurn struct {
	interaction, trace, parent, previous, query string
	step                                        int
}

type cnIDESession struct {
	conversation, window, previousWindow string
	turns, pending                       map[string]*cnIDETurn
	latest                               *cnIDETurn
	updated                              time.Time
}

type cnIDERequest struct {
	conversation, interaction, message, trace, parent, purpose string
	harness                                                    cnHarness
}

var cnIDESessions = struct {
	sync.Mutex
	entries map[string]*cnIDESession
}{entries: map[string]*cnIDESession{}}

// metadata.codebuddy is the IDE control envelope. Accept the existing local
// metadata.workbuddy spelling too; neither envelope is sent upstream.
func cnIDEControls(body map[string]any) map[string]any {
	metadata, _ := body["metadata"].(map[string]any)
	controls, _ := metadata["codebuddy"].(map[string]any)
	if controls == nil {
		controls, _ = metadata["workbuddy"].(map[string]any)
	}
	return controls
}

func cnIDEText(message map[string]any) string {
	if text, ok := message["content"].(string); ok {
		return text
	}
	parts, _ := message["content"].([]any)
	var text strings.Builder
	for _, raw := range parts {
		part, _ := raw.(map[string]any)
		if shared.Str(part["type"]) == "text" {
			text.WriteString(shared.Str(part["text"]))
		}
	}
	return text.String()
}

func cnIDEQuery(text string) string {
	text = strings.TrimSpace(text)
	if strings.HasPrefix(text, "<session>") && strings.HasSuffix(text, "</session>") {
		text = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(text, "<session>"), "</session>"))
	}
	if start := strings.LastIndex(text, "<user_query>"); start >= 0 {
		query := text[start+len("<user_query>"):]
		if end := strings.Index(query, "</user_query>"); end >= 0 {
			return strings.TrimSpace(query[:end])
		}
	}
	return text
}

func cnIDENewTurn(query, interaction string) *cnIDETurn {
	if interaction == "" {
		interaction = wbMessageID()
	}
	return &cnIDETurn{interaction: interaction, trace: wbRandomHex(16), parent: wbRandomHex(8), query: query}
}

func cnIDENext(acc *core.Account, product, hostSession, purpose string, body map[string]any) cnIDERequest {
	controls := cnIDEControls(body)
	extra, _ := body["extra_vars"].(map[string]any)
	meta := map[string]any{}
	_ = json.Unmarshal([]byte(shared.Str(extra["harnessMetadata"])), &meta)
	messages, _ := body["messages"].([]any)
	lastUser := -1
	for i, raw := range messages {
		m, _ := raw.(map[string]any)
		if cnUserInput(m) {
			lastUser = i
		}
	}
	var user map[string]any
	if lastUser >= 0 {
		user, _ = messages[lastUser].(map[string]any)
	}
	query := cnIDEQuery(cnIDEText(user))
	explicitInteraction := strings.TrimSpace(firstNonEmpty(shared.Str(controls["interaction_id"]), shared.Str(body["conversation_request_id"]), shared.Str(user["conversationRequestId"])))
	key := explicitInteraction
	if key == "" {
		// Tool results and system-prompt/model rewrites are not new user turns.
		// The full non-system history prefix distinguishes repeated questions.
		prefix := make([]any, 0, lastUser+1)
		for i := 0; i <= lastUser; i++ {
			m, _ := messages[i].(map[string]any)
			role := strings.ToLower(shared.Str(m["role"]))
			if role != "system" && role != "developer" {
				prefix = append(prefix, m)
			}
		}
		raw, _ := json.Marshal(prefix)
		sum := sha256.Sum256(raw)
		key = hex.EncodeToString(sum[:])
	}
	conversation := strings.TrimSpace(firstNonEmpty(shared.Str(controls["conversation_id"]), shared.Str(body["conversation_id"]), shared.Str(controls["session_id"]), shared.Str(body["session_id"])))
	anchor := firstNonEmpty(conversation, strings.TrimSpace(hostSession))
	if anchor == "" {
		anchor = wbUUIDv4()
	}
	// A host UUID is already a usable IDE conversation identity. Opaque host
	// session labels remain local namespace keys and get a generated wire UUID.
	if conversation == "" && len(anchor) == 36 && anchor[8] == '-' && anchor[13] == '-' && anchor[18] == '-' && anchor[23] == '-' {
		if decoded, err := hex.DecodeString(strings.ReplaceAll(anchor, "-", "")); err == nil && len(decoded) == 16 {
			conversation = anchor
		}
	}
	namespace := strings.Join([]string{string(acc.Provider), acc.UID, strings.ToLower(hostFromURL(acc.Domain)), normalizeProduct(product), anchor, strings.TrimSpace(hostSession)}, "\x00")
	now := time.Now()
	cnIDESessions.Lock()
	defer cnIDESessions.Unlock()
	for k, s := range cnIDESessions.entries {
		if now.Sub(s.updated) >= time.Hour {
			delete(cnIDESessions.entries, k)
		}
	}
	s := cnIDESessions.entries[namespace]
	if s == nil {
		if len(cnIDESessions.entries) >= 512 {
			var oldest string
			for k, candidate := range cnIDESessions.entries {
				if oldest == "" || candidate.updated.Before(cnIDESessions.entries[oldest].updated) {
					oldest = k
				}
			}
			delete(cnIDESessions.entries, oldest)
		}
		if conversation == "" {
			conversation = wbUUIDv4()
		}
		s = &cnIDESession{conversation: conversation, turns: map[string]*cnIDETurn{}, pending: map[string]*cnIDETurn{}}
		cnIDESessions.entries[namespace] = s
	}
	s.updated = now
	topic := purpose == "conversation_topic"
	pendingKey := query
	if explicitInteraction != "" {
		pendingKey = explicitInteraction
	}
	turn := s.turns[key]
	if topic {
		if turn == nil && explicitInteraction == "" {
			if s.latest != nil && s.latest.query == query {
				turn = s.latest
			} else {
				for _, candidate := range s.turns {
					if candidate.query == query {
						turn = candidate
						break
					}
				}
			}
		}
		if turn == nil {
			turn = s.pending[pendingKey]
		}
		if turn == nil {
			turn = cnIDENewTurn(query, explicitInteraction)
			if len(s.pending) >= 512 {
				s.pending = map[string]*cnIDETurn{}
			}
			s.pending[pendingKey] = turn
		}
	} else if turn == nil {
		turn = s.pending[pendingKey]
		if turn == nil && explicitInteraction == "" && len(s.pending) == 1 {
			for k, candidate := range s.pending {
				turn = candidate
				delete(s.pending, k)
			}
		}
		if turn == nil {
			turn = cnIDENewTurn(query, explicitInteraction)
		}
		turn.query = query
		delete(s.pending, pendingKey)
		if len(s.turns) >= 512 {
			s.turns = map[string]*cnIDETurn{}
		}
		s.turns[key] = turn
	}
	r := cnIDERequest{conversation: s.conversation, interaction: turn.interaction, message: wbMessageID(), trace: turn.trace, parent: turn.parent, purpose: purpose}
	window := firstNonEmpty(shared.Str(controls["context_window_id"]), shared.Str(meta["contextWindowId"]))
	if topic {
		r.conversation, r.interaction = wbUUIDv7(), wbMessageID()
		if window == "" {
			window = wbUUIDv7()
		}
		r.harness = cnHarness{contextWindowID: window}
		return r
	}
	s.latest = turn
	if window != "" {
		if window != s.window {
			s.previousWindow, s.window = s.window, window
		}
	} else if s.window == "" || controls["new_context_window"] == true {
		s.previousWindow, s.window = s.window, wbUUIDv7()
	}
	if previous, ok := meta["previousWindowId"]; ok {
		s.previousWindow = shared.Str(previous)
	}
	if previous, ok := controls["previous_window_id"]; ok {
		s.previousWindow = shared.Str(previous)
	}
	r.harness = cnHarness{contextWindowID: s.window, prevWindowID: s.previousWindow, prevMessageID: turn.previous, stepIndex: turn.step}
	if step, ok := meta["stepIndex"]; ok {
		r.harness.stepIndex = shared.ToInt(step)
	}
	if step, ok := controls["step_index"]; ok {
		r.harness.stepIndex = shared.ToInt(step)
	}
	// previous is owned by this interaction, including when another interaction
	// or topic ran in between. Never borrow a session-wide latest message.
	turn.step, turn.previous = r.harness.stepIndex+1, r.message
	return r
}

func (r cnIDERequest) applyBody(body map[string]any) {
	extra, _ := body["extra_vars"].(map[string]any)
	if extra == nil {
		extra = map[string]any{}
	}
	meta := map[string]any{}
	_ = json.Unmarshal([]byte(shared.Str(extra["harnessMetadata"])), &meta)
	if meta == nil {
		meta = map[string]any{}
	}
	meta["schemaVersion"], meta["harnessVersion"] = 1, ideHarnessVersion
	meta["contextWindowId"] = r.harness.contextWindowID
	if _, ok := meta["agent"]; !ok {
		meta["agent"] = map[string]any{"depth": 0}
	}
	delete(meta, "previous")
	delete(meta, "previousWindowId")
	delete(meta, "stepIndex")
	if r.purpose != "conversation_topic" {
		meta["stepIndex"] = r.harness.stepIndex
		if r.harness.prevMessageID != "" {
			meta["previous"] = map[string]any{"conversationMessageId": r.harness.prevMessageID}
		}
		if r.harness.prevWindowID != "" {
			meta["previousWindowId"] = r.harness.prevWindowID
		}
	}
	raw, _ := json.Marshal(meta)
	extra["harnessMetadata"] = string(raw)
	delete(extra, "growthEvent")
	body["extra_vars"] = extra
	for _, key := range []string{"conversation_id", "conversation_request_id", "session_id"} {
		delete(body, key)
	}
	if metadata, ok := body["metadata"].(map[string]any); ok {
		delete(metadata, "codebuddy")
		delete(metadata, "workbuddy")
		if len(metadata) == 0 {
			delete(body, "metadata")
		}
	}
}

// cnHarnessStates is retained for non-IDE legacy products only.
var cnHarnessStates = struct {
	sync.Mutex
	entries map[string]*cnHarness
	latest  map[string]*cnHarness
}{entries: map[string]*cnHarness{}, latest: map[string]*cnHarness{}}

// cnHarnessKey identifies one interaction. The trace key the CN core already
// uses (session id, falling back to conversation id) scopes the namespace, and
// the user-input prefix distinguishes turns inside it.
func cnHarnessKey(acc *core.Account, product, traceKey string, body map[string]any) string {
	msgs, _ := body["messages"].([]any)
	lastUser := -1
	for i, raw := range msgs {
		m, _ := raw.(map[string]any)
		if cnUserInput(m) {
			lastUser = i
		}
	}
	prefix := ""
	if lastUser >= 0 {
		b, _ := json.Marshal(msgs[:lastUser+1])
		prefix = string(b)
	}
	namespace := traceKey
	if namespace == "" {
		namespace = "anon"
	}
	return strings.Join([]string{string(acc.Provider), acc.UID, normalizeProduct(product), namespace, prefix}, "\x00")
}

// cnUserInput reports whether a message is a real user turn (a user message that
// is not purely a tool result).
func cnUserInput(m map[string]any) bool {
	if m == nil || !strings.EqualFold(shared.Str(m["role"]), "user") {
		return false
	}
	if parts, ok := m["content"].([]any); ok && len(parts) > 0 {
		for _, raw := range parts {
			p, _ := raw.(map[string]any)
			if shared.Str(p["type"]) != "tool_result" {
				return true
			}
		}
		return false
	}
	return true
}

// cnNextHarness resolves the harness state for this request. A cached key means a
// continuation inside the same interaction (stepIndex++), a new key starts a
// fresh context window and adopts the previous one as previousWindowId.
func cnNextHarness(acc *core.Account, product, traceKey string, body map[string]any) cnHarness {
	key := cnHarnessKey(acc, product, traceKey, body)
	namespace := traceKey
	if namespace == "" {
		namespace = "anon"
	}
	now := time.Now()
	cnHarnessStates.Lock()
	defer cnHarnessStates.Unlock()
	if h, ok := cnHarnessStates.entries[key]; ok && now.Sub(h.updated) < time.Hour {
		h.stepIndex++
		h.updated = now
		cnHarnessStates.latest[namespace] = h
		return *h
	}
	if len(cnHarnessStates.entries) > 512 {
		cnHarnessStates.entries = map[string]*cnHarness{}
		cnHarnessStates.latest = map[string]*cnHarness{}
	}
	h := &cnHarness{contextWindowID: wbUUIDv7(), updated: now}
	// A new user turn inside an existing conversation reports the window it
	// supersedes; the very first turn has none (capture: 2 requests without
	// previousWindowId are first turns).
	if prev, ok := cnHarnessStates.latest[namespace]; ok && now.Sub(prev.updated) < time.Hour {
		h.prevWindowID = prev.contextWindowID
	}
	cnHarnessStates.entries[key] = h
	cnHarnessStates.latest[namespace] = h
	return *h
}

// cnRecordMessage stores this request's message id so the next continuation can
// echo it as harnessMetadata.previous.conversationMessageId.
func cnRecordMessage(acc *core.Account, product, traceKey string, body map[string]any, messageID string) {
	if messageID == "" {
		return
	}
	key := cnHarnessKey(acc, product, traceKey, body)
	cnHarnessStates.Lock()
	defer cnHarnessStates.Unlock()
	if h, ok := cnHarnessStates.entries[key]; ok {
		h.prevMessageID = messageID
	}
}

// applyCNHarnessExtraVars attaches extra_vars.harnessMetadata.
//
// Shape (CN desktop and IDE captures alike):
//
//	{"schemaVersion":1,"harnessVersion":"<per-product build>","stepIndex":N,
//	 "previous":{"conversationMessageId":"<prev msg id>"},   // omitted on step 0
//	 "contextWindowId":"<uuidv7>",
//	 "previousWindowId":"<uuidv7>",                          // omitted on first turn
//	 "agent":{"depth":0}}
//
// Both CN products carry previousWindowId; the INTL client does not. Topic
// requests omit stepIndex and previousWindowId.
func applyCNHarnessExtraVars(body map[string]any, h cnHarness, product string, topic bool) {
	meta := map[string]any{
		"schemaVersion":   1,
		"harnessVersion":  harnessVersionFor(product),
		"contextWindowId": h.contextWindowID,
		"agent":           map[string]any{"depth": 0},
	}
	if !topic {
		meta["stepIndex"] = h.stepIndex
		if h.prevMessageID != "" {
			meta["previous"] = map[string]any{"conversationMessageId": h.prevMessageID}
		}
		if h.prevWindowID != "" {
			meta["previousWindowId"] = h.prevWindowID
		}
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		return
	}
	extra, _ := body["extra_vars"].(map[string]any)
	if extra == nil {
		extra = map[string]any{}
	}
	if _, exists := extra["harnessMetadata"]; !exists {
		extra["harnessMetadata"] = string(raw)
	}
	body["extra_vars"] = extra
}

// applyCNDesktopHarnessExtraVars updates lifecycle fields while preserving any
// caller-supplied harness metadata extensions and unrelated extra_vars entries.
func applyCNDesktopHarnessExtraVars(body map[string]any, h cnHarness, topic bool) {
	extra, _ := body["extra_vars"].(map[string]any)
	if extra == nil {
		extra = map[string]any{}
	}
	meta := map[string]any{}
	_ = json.Unmarshal([]byte(shared.Str(extra["harnessMetadata"])), &meta)
	meta["schemaVersion"] = 1
	meta["harnessVersion"] = cnHarnessVersion
	meta["contextWindowId"] = h.contextWindowID
	if _, ok := meta["agent"]; !ok {
		meta["agent"] = map[string]any{"depth": 0}
	}
	if topic {
		delete(meta, "stepIndex")
		delete(meta, "previous")
		delete(meta, "previousWindowId")
	} else {
		meta["stepIndex"] = h.stepIndex
		if h.prevMessageID == "" {
			delete(meta, "previous")
		} else {
			meta["previous"] = map[string]any{"conversationMessageId": h.prevMessageID}
		}
		if h.prevWindowID == "" {
			delete(meta, "previousWindowId")
		} else {
			meta["previousWindowId"] = h.prevWindowID
		}
	}
	raw, err := json.Marshal(meta)
	if err == nil {
		extra["harnessMetadata"] = string(raw)
	}
	body["extra_vars"] = extra
}

// applyCNGrowthEventLength adds the first-call event using the desktop
// lifecycle's explicit window/input decision. Existing official data wins.
func applyCNGrowthEventLength(body map[string]any, inputLength int, convID, model string, models []core.ModelInfo) {
	event := map[string]any{
		"eventCode": "chat_request_send",
		"id":        convID,
		"extra": map[string]any{
			"inputLength":      inputLength,
			"requestModelId":   model,
			"requestModelName": cnModelDisplayName(model, models),
			"mode":             "craft",
			"command":          "",
		},
	}
	raw, err := json.Marshal([]any{event})
	if err != nil {
		return
	}
	extra, _ := body["extra_vars"].(map[string]any)
	if extra == nil {
		extra = map[string]any{}
	}
	if _, exists := extra["growthEvent"]; !exists {
		extra["growthEvent"] = string(raw)
	}
	body["extra_vars"] = extra
}

// cnLastUserInputLength counts characters in the last user message, flattening
// structured content parts.
func cnLastUserInputLength(body map[string]any) int {
	msgs, _ := body["messages"].([]any)
	for i := len(msgs) - 1; i >= 0; i-- {
		m, _ := msgs[i].(map[string]any)
		if !strings.EqualFold(shared.Str(m["role"]), "user") {
			continue
		}
		switch c := m["content"].(type) {
		case string:
			return len(c)
		case []any:
			total := 0
			for _, raw := range c {
				p, _ := raw.(map[string]any)
				if shared.Str(p["type"]) == "text" {
					total += len(shared.Str(p["text"]))
				}
			}
			return total
		}
		return 0
	}
	return 0
}

// cnModelDisplayName resolves the catalogue display name for a model id,
// falling back to the id itself when the catalogue is cold. CN and INTL report
// different display names for the same id (CN: "DeepSeek-V4.1-Flash"), so this
// must come from the catalogue rather than a hardcoded map.
func cnModelDisplayName(model string, models []core.ModelInfo) string {
	for _, mi := range models {
		if mi.ID == model {
			if mi.Name != "" {
				return mi.Name
			}
			break
		}
	}
	return model
}
