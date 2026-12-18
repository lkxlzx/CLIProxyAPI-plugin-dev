package wb_intl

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

// A host session spans several user inputs. Cache by the input's message prefix,
// not by the session alone, so tool continuations share a trace and new inputs do not.
type intlInteraction struct {
	conversationID, requestID, trace, parent string
	baggageConversationID, baggageRequestID  string
	// contextWindowID is the harnessMetadata.contextWindowId: an interaction-level
	// UUIDv7 that stays fixed for every request of one interaction (capture:
	// identical across a whole tool loop, new on the next user input).
	contextWindowID string
	// stepIndex is harnessMetadata.stepIndex: 0 on the interaction's first
	// request, +1 for each continuation inside the same tool loop (capture shows
	// it climbing to 60 across one long run).
	stepIndex int
	// prevMessageID is the X-Conversation-Message-ID of the previous request in
	// this interaction, echoed as harnessMetadata.previous.conversationMessageId.
	prevMessageID string
	updated       time.Time
}

var intlInteractions = struct {
	sync.Mutex
	entries       map[string]intlInteraction
	conversations map[string]string
	latest        map[string]intlInteraction
}{entries: map[string]intlInteraction{}, conversations: map[string]string{}, latest: map[string]intlInteraction{}}

func intlDesktopPurpose(body map[string]any) string {
	if purpose := strings.TrimSpace(shared.Str(body["agent_purpose"])); purpose == "conversation_topic" {
		return purpose
	}
	msgs, _ := body["messages"].([]any)
	if len(msgs) == 2 {
		system, _ := msgs[0].(map[string]any)
		user, _ := msgs[1].(map[string]any)
		if shared.Str(system["role"]) == "system" && shared.Str(user["role"]) == "user" &&
			strings.HasPrefix(strings.TrimSpace(intlMessageText(system["content"])), "Generate a concise, sentence-case title") &&
			strings.HasPrefix(strings.TrimSpace(intlMessageText(user["content"])), "<session>") {
			return "conversation_topic"
		}
	}
	return "conversation"
}

func intlMessageText(content any) string {
	if s, ok := content.(string); ok {
		return s
	}
	parts, _ := content.([]any)
	var text strings.Builder
	for _, raw := range parts {
		p, _ := raw.(map[string]any)
		if shared.Str(p["type"]) == "text" {
			text.WriteString(shared.Str(p["text"]))
		}
	}
	return text.String()
}

func intlHash(v any) string {
	b, _ := json.Marshal(v)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func intlUserInput(m map[string]any) bool {
	if !strings.EqualFold(shared.Str(m["role"]), "user") {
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

// intlInteractionKey derives the cache key identifying one interaction. Both the
// main lookup and the message-id write-back must compute it identically, so it
// lives here rather than being inlined.
func intlInteractionKey(acc *core.Account, product string, raw []byte, sessionID, purpose string) (key, namespace, conv string) {
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	msgs, _ := body["messages"].([]any)
	lastUser := -1
	for i, raw := range msgs {
		m, _ := raw.(map[string]any)
		if intlUserInput(m) {
			lastUser = i
		}
	}
	conv = strings.TrimSpace(shared.Str(body["conversation_id"]))
	scope := firstNonEmpty(strings.TrimSpace(sessionID), conv)
	// Without a session/conversation anchor identical prompts can belong to
	// unrelated callers. Do not join those callers by their text alone.
	if scope == "" {
		scope = wbUUIDv7()
	}
	namespace = intlHash([]string{string(acc.Provider), acc.UID, acc.Domain, normalizeProduct(product), scope})
	metadata, _ := body["metadata"].(map[string]any)
	explicit := firstNonEmpty(shared.Str(body["interaction_id"]), shared.Str(body["conversation_request_id"]), shared.Str(metadata["interaction_id"]))
	key = explicit
	if key == "" && lastUser >= 0 {
		key = intlHash(msgs[:lastUser+1])
	}
	if key == "" {
		key = wbUUIDv7()
	}
	key = namespace + "|" + conv + "|" + purpose + "|" + key
	return key, namespace, conv
}

// intlRecordMessage stores the request's message id on its interaction so the
// next continuation can echo it as harnessMetadata.previous.conversationMessageId.
func intlRecordMessage(acc *core.Account, product string, raw []byte, sessionID, purpose, messageID string) {
	if messageID == "" || purpose == "conversation_topic" {
		return
	}
	key, _, _ := intlInteractionKey(acc, product, raw, sessionID, purpose)
	intlInteractions.Lock()
	defer intlInteractions.Unlock()
	if e, ok := intlInteractions.entries[key]; ok {
		e.prevMessageID = messageID
		intlInteractions.entries[key] = e
	}
}

func intlChatInteraction(acc *core.Account, product string, raw []byte, sessionID, purpose string) intlInteraction {
	key, namespace, conv := intlInteractionKey(acc, product, raw, sessionID, purpose)
	now := time.Now()
	intlInteractions.Lock()
	defer intlInteractions.Unlock()
	if e, ok := intlInteractions.entries[key]; ok && now.Sub(e.updated) < time.Hour {
		// Continuation inside the same interaction: advance stepIndex and remember
		// this request's message id for the next turn's "previous" pointer.
		e.stepIndex++
		e.updated = now
		intlInteractions.entries[key] = e
		if purpose != "conversation_topic" {
			intlInteractions.latest[namespace] = e
		}
		return e
	}
	if len(intlInteractions.entries) >= 512 {
		intlInteractions.entries = map[string]intlInteraction{}
		intlInteractions.conversations = map[string]string{}
		intlInteractions.latest = map[string]intlInteraction{}
	}
	if conv == "" && purpose != "conversation_topic" {
		conv = intlInteractions.conversations[namespace]
		if conv == "" {
			conv = intlUUIDv4()
			intlInteractions.conversations[namespace] = conv
		}
	}
	e := intlInteraction{conversationID: conv, requestID: intlRequestID(), trace: wbRandomHex(16), parent: wbRandomHex(8),
		contextWindowID: wbUUIDv7(), updated: now}
	e.baggageConversationID, e.baggageRequestID = conv, e.requestID
	if purpose == "conversation_topic" {
		// Captured topics inherit the main interaction's trace and baggage but
		// have their own request/conversation ids. Parent inheritance varied.
		// Topic conversations are always UUIDv7, even without a cached main turn.
		e.conversationID = wbUUIDv7()
		e.baggageConversationID, e.baggageRequestID = e.conversationID, e.requestID
		if main, ok := intlInteractions.latest[namespace]; ok && now.Sub(main.updated) < time.Hour {
			e.trace = main.trace
			e.baggageConversationID, e.baggageRequestID = main.conversationID, main.requestID
			// Topic harnessMetadata carries no stepIndex but does reuse the main
			// interaction's context window.
			e.contextWindowID = main.contextWindowID
		}
	} else {
		intlInteractions.latest[namespace] = e
	}
	intlInteractions.entries[key] = e
	return e
}

// intlHarnessVersion is the client build the capture reports in
// extra_vars.harnessMetadata (matches the CLI/2.181.0 segment of the UA).
const intlHarnessVersion = "2.181.0"

// applyHarnessExtraVars attaches extra_vars.harnessMetadata, the harness
// self-description the captured desktop client sends on every model request.
// Shape (2026-12-10 capture, 90 bodies):
//
//	{"schemaVersion":1,"harnessVersion":"2.181.0","stepIndex":N,
//	 "previous":{"conversationMessageId":"<prev msg id>"},   // omitted on step 0
//	 "contextWindowId":"<uuidv7>","agent":{"depth":0}}
//
// It is stored as a JSON *string*, not an object. Topic requests omit stepIndex
// and reuse the main interaction's contextWindowId.
func applyHarnessExtraVars(body map[string]any, e intlInteraction, purpose string) {
	meta := map[string]any{
		"schemaVersion":   1,
		"harnessVersion":  intlHarnessVersion,
		"contextWindowId": e.contextWindowID,
		"agent":           map[string]any{"depth": 0},
	}
	if purpose != "conversation_topic" {
		meta["stepIndex"] = e.stepIndex
		if e.prevMessageID != "" {
			meta["previous"] = map[string]any{"conversationMessageId": e.prevMessageID}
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
	// Preserve any caller-supplied extra_vars keys (e.g. growthEvent) and only
	// fill the harness metadata slot.
	if _, exists := extra["harnessMetadata"]; !exists {
		extra["harnessMetadata"] = string(raw)
	}
	body["extra_vars"] = extra
}

// applyGrowthEvent attaches extra_vars.growthEvent for the FIRST request of a
// new user turn, matching the captured client. Behaviour observed in the
// 2026-12-10 INTL capture (7 occurrences over 3 conversations):
//
//   - it appears exactly on the request with harnessMetadata.stepIndex == 0,
//     i.e. the first request of a new user input; tool-loop continuations and
//     topic requests never carry it
//   - id is the conversation's X-Conversation-ID (dashed UUID), not a new id
//   - inputLength is the character count of the LAST user message only
//     (verified: 5915/175/170 matched the final user turn, not the total)
//   - requestModelName is the catalogue display name for the model id
//     ("deepseek-v4.1-flash" -> "Deepseek-V4.1-Flash")
//
// The captured "skill_info" variant is event-driven (fires only when a skill is
// invoked) and has no signal available here, so it is not synthesized.
func applyGrowthEvent(body map[string]any, e intlInteraction, purpose, model string, models []core.ModelInfo) {
	if purpose == "conversation_topic" || e.stepIndex != 0 {
		return
	}
	convID := e.conversationID
	if convID == "" {
		return
	}
	event := map[string]any{
		"eventCode": "chat_request_send",
		"id":        convID,
		"extra": map[string]any{
			"inputLength":      intlLastUserInputLength(body),
			"requestModelId":   model,
			"requestModelName": intlModelDisplayName(model, models),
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

// intlLastUserInputLength counts characters in the last user message's text,
// flattening structured content parts.
func intlLastUserInputLength(body map[string]any) int {
	msgs, _ := body["messages"].([]any)
	for i := len(msgs) - 1; i >= 0; i-- {
		m, _ := msgs[i].(map[string]any)
		if !strings.EqualFold(shared.Str(m["role"]), "user") {
			continue
		}
		return len(intlMessageText(m["content"]))
	}
	return 0
}

// intlModelDisplayName resolves the catalogue display name for a model id,
// falling back to the id itself when the catalogue is cold.
func intlModelDisplayName(model string, models []core.ModelInfo) string {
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
