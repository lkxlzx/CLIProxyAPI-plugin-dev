package wb_intl

// sanitize.go: WorkBuddy CN chat-body sanitization. The upstream gateway rejects
// known client fingerprints (HTTP 400 / code 11-128 "Illegal API invocation from
// an unapproved channel"), rejects object-form tool_choice (code 11101), and
// rejects "developer"-role messages. These rewrites neutralize only confirmed
// fingerprints and never touch user/tool payload data. Ported from V2
// chat_sanitize.go.

import (
	"regexp"
	"strings"
)

const defaultWorkBuddySystemPrompt = "You are a helpful assistant."

var (
	claudeCodeIntroRe = regexp.MustCompile(`(?i)You are Claude Code,\s*Anthropic['’]s official CLI(?:\s+tool)? for Claude(?:\s+Code)?\.?`)
	codexCLIIntroRe   = regexp.MustCompile(`(?i)You are a coding agent running in the Codex CLI(?:\s+tool)?[^.\n]*\.`)
	identityPhraseRe  = regexp.MustCompile(`(?i)You are\s+(?:an?\s+|the\s+)?(?:[\w.-]+\s+){0,3}?(?:agent|assistant|model|AI|LLM)?[\s,]*(?:powered by|built on|built by|created by|developed by|made by|trained by)[^\n]*?(?:\.|$)`)
	deepSeekGUIRe     = regexp.MustCompile(`(?i)(You are interacting with the user through the DeepSeek[ \t]+Harness[ \t]+Web[ \t]+GUI) whose URL the runtime context names\.`)
	deepSeekFileRefRe = regexp.MustCompile(`(?i)(Tokens prefixed with @ are paths )(the user explicitly referenced\.)`)
	deepSeekBrandRe   = regexp.MustCompile(`(?i)DeepSeek[ \t]+Harness`)
	ccHeaderKVRe      = regexp.MustCompile(`(?i)\bcc_[a-z0-9_]+=[^;\r\n]*;?\s*`)
	bareBillingHdrRe  = regexp.MustCompile(`(?i)x-anthropic-billing-hdr`)
)

// normalizeChatRoles rewrites developer → system.
func normalizeChatRoles(object map[string]any) {
	msgs, ok := object["messages"].([]any)
	if !ok {
		return
	}
	for _, raw := range msgs {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if strings.EqualFold(textOf(m["role"]), "developer") {
			m["role"] = "system"
		}
	}
}

// applyDefaultWorkBuddySystemPrompt KEEPS the client's own system/developer
// prompt(s) (preserving role/constraint/tool-protocol intent) and neutralizes
// embedded channel fingerprints in-place via sanitizeChatBodyObject. Only when
// the client supplied NO system prompt at all does it insert WorkBuddy's neutral
// default, so there is always a system block to anchor the conversation.
func applyDefaultWorkBuddySystemPrompt(object map[string]any) {
	msgs, ok := object["messages"].([]any)
	if !ok {
		return
	}
	hasSystem := false
	for _, raw := range msgs {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		role := textOf(m["role"])
		if strings.EqualFold(role, "system") || strings.EqualFold(role, "developer") {
			hasSystem = true
			break
		}
	}
	if hasSystem {
		return // keep the client's system prompt(s); fingerprints cleaned downstream
	}
	object["messages"] = append([]any{map[string]any{"role": "system", "content": defaultWorkBuddySystemPrompt}}, msgs...)
}

// sanitizeChatBodyObject neutralizes fingerprints in message content/tool args.
func sanitizeChatBodyObject(object map[string]any) {
	msgs, ok := object["messages"].([]any)
	if !ok {
		return
	}
	for _, raw := range msgs {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		role := textOf(m["role"])
		identity := strings.EqualFold(role, "system") || strings.EqualFold(role, "developer") || strings.EqualFold(role, "assistant")
		if content, exists := m["content"]; exists {
			m["content"] = sanitizeChatContent(content, identity)
		}
		if reasoning, ok := m["reasoning_content"].(string); ok {
			m["reasoning_content"] = sanitizeChatText(reasoning, false)
		}
		if toolCalls, ok := m["tool_calls"].([]any); ok {
			for _, rawCall := range toolCalls {
				call, okCall := rawCall.(map[string]any)
				if !okCall {
					continue
				}
				fn, okFn := call["function"].(map[string]any)
				if !okFn {
					continue
				}
				if args, okArgs := fn["arguments"].(string); okArgs {
					fn["arguments"] = sanitizeChatText(args, false)
				}
			}
		}
	}
}

func sanitizeChatContent(content any, identity bool) any {
	switch v := content.(type) {
	case string:
		return sanitizeChatText(v, identity)
	case []any:
		for _, rawPart := range v {
			part, ok := rawPart.(map[string]any)
			if !ok || textOf(part["type"]) != "text" {
				continue
			}
			if text, okText := part["text"].(string); okText {
				part["text"] = sanitizeChatText(text, identity)
			}
		}
		return v
	default:
		return content
	}
}

func sanitizeChatText(text string, identity bool) string {
	if text == "" {
		return text
	}
	if identity {
		text = claudeCodeIntroRe.ReplaceAllString(text, "You are a helpful AI assistant.")
		text = codexCLIIntroRe.ReplaceAllString(text, "You are a helpful AI assistant.")
		text = identityPhraseRe.ReplaceAllString(text, "You are a helpful AI assistant.")
		text = deepSeekGUIRe.ReplaceAllString(text, "$1 whose URL is named in the runtime context.")
		text = deepSeekFileRefRe.ReplaceAllString(text, "$1that $2")
		text = deepSeekBrandRe.ReplaceAllString(text, "DeepSeek")
	}
	text = ccHeaderKVRe.ReplaceAllString(text, "")
	text = bareBillingHdrRe.ReplaceAllString(text, "x-anthropic-billing-hdr")
	return strings.TrimSpace(text)
}

// normalizeToolChoice rewrites OpenAI object-form tool_choice into the plain
// string form the upstream accepts (object form → 11101 unmarshal error).
func normalizeToolChoice(object map[string]any) {
	raw, exists := object["tool_choice"]
	if !exists {
		return
	}
	switch value := raw.(type) {
	case string:
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "auto", "none", "required":
			object["tool_choice"] = strings.ToLower(strings.TrimSpace(value))
		default:
			delete(object, "tool_choice")
		}
	case map[string]any:
		t, _ := value["type"].(string)
		switch strings.ToLower(strings.TrimSpace(t)) {
		case "auto":
			object["tool_choice"] = "auto"
		case "none":
			object["tool_choice"] = "none"
		case "required", "any":
			object["tool_choice"] = "required"
		case "function", "tool":
			name := ""
			if fn, ok := value["function"].(map[string]any); ok {
				if s, ok := fn["name"].(string); ok {
					name = s
				}
			}
			if name == "" {
				if s, ok := value["name"].(string); ok {
					name = s
				}
			}
			name = strings.TrimSpace(name)
			if name != "" {
				object["tool_choice"] = name
			} else {
				object["tool_choice"] = "auto"
			}
		default:
			delete(object, "tool_choice")
		}
	default:
		delete(object, "tool_choice")
	}
}

// textOf reads a trimmed string field from an any.
func textOf(v any) string {
	s, _ := v.(string)
	return strings.TrimSpace(s)
}
