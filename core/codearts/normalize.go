package codearts

// normalize.go: CodeArts request normalization ported from V2. Different client
// entry protocols (OpenAI Chat, OpenAI Responses, Anthropic Messages) all reach
// the plugin as chat-completions via the host's translators, but the resulting
// bodies deviate in ways CodeArts rejects with "The request param is invalid":
//   - content as an array of {type:text} parts instead of a plain string
//   - developer role
//   - reasoning_effort values the model does not accept
//   - malformed / flat tool declarations and orphan tool calls
// These helpers flatten/normalize the body into what CodeArts expects, exactly
// like V2 (which worked for all three protocols).

import (
	"encoding/json"
	"regexp"
	"strings"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// toolNameRe is the only function-name shape the CodeArts Go validator accepts.
var toolNameRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// modelOutputLimit returns the model's advertised output-token cap from the
// account's model catalogue (the discovered max_tokens, stored in ModelInfo.MaxOut
// by FetchModels). The upstream rejects a max_tokens above this with "The request
// param is invalid" instead of clamping, so we clamp to it. Returns 0 when the
// catalogue does not know the model (caller then leaves the request untouched).
func modelOutputLimit(models []core.ModelInfo, model string) int {
	key := strings.ToLower(strings.TrimSpace(model))
	for _, m := range models {
		if strings.ToLower(strings.TrimSpace(m.ID)) == key && m.MaxOut > 0 {
			return m.MaxOut
		}
	}
	return 0
}

// clampOutputTokens caps an explicit max_tokens / max_completion_tokens to the
// model's advertised output limit so the upstream never rejects the request. A
// limit of 0 (model unknown to the catalogue) leaves the request unchanged.
func clampOutputTokens(body map[string]any, models []core.ModelInfo) {
	key := ""
	if body["max_tokens"] != nil {
		key = "max_tokens"
	} else if body["max_completion_tokens"] != nil {
		key = "max_completion_tokens"
	}
	if key == "" {
		return
	}
	requested := shared.ToInt(body[key])
	if requested <= 0 {
		delete(body, key)
		return
	}
	if limit := modelOutputLimit(models, shared.Str(body["model"])); limit > 0 && requested > limit {
		body[key] = limit
	}
}

// normalizeStop coerces a string stop into a one-element array (CodeArts
// requires an array).
func normalizeStop(body map[string]any) {
	if s, ok := body["stop"].(string); ok {
		body["stop"] = []any{s}
	}
}

func emptyContent(v any) bool {
	switch c := v.(type) {
	case nil:
		return true
	case string:
		return c == ""
	case []any:
		return len(c) == 0
	}
	return false
}

func mergeReasoningContent(dst, src map[string]any) {
	rc, ok := src["reasoning_content"].(string)
	if !ok || rc == "" {
		return
	}
	if prev, ok := dst["reasoning_content"].(string); ok && prev != "" {
		dst["reasoning_content"] = prev + "\n" + rc
	} else {
		dst["reasoning_content"] = rc
	}
}

func mergeAssistantContent(prev, next any) any {
	if emptyContent(next) {
		return nil
	}
	if emptyContent(prev) {
		return next
	}
	ps, pok := prev.(string)
	ns, nok := next.(string)
	if pok && nok {
		return ps + "\n" + ns
	}
	pl, pok := prev.([]any)
	nl, nok := next.([]any)
	if pok && nok {
		return append(append([]any{}, pl...), nl...)
	}
	if pok {
		return append([]any{map[string]any{"type": "text", "text": ps}}, nl...)
	}
	if nok {
		return append(append([]any{}, pl...), map[string]any{"type": "text", "text": ns})
	}
	return nil
}

func toAnySlice(v any) []any {
	if l, ok := v.([]any); ok {
		return l
	}
	return nil
}

// mergeAdjacentToolCalls folds adjacent assistant messages that each carry part
// of one parallel tool_calls batch into a single assistant message.
func mergeAdjacentToolCalls(msgs []map[string]any) []map[string]any {
	if len(msgs) < 2 {
		return msgs
	}
	out := make([]map[string]any, 0, len(msgs))
	for _, m := range msgs {
		if shared.Str(m["role"]) == "assistant" && len(out) > 0 {
			prev := out[len(out)-1]
			if shared.Str(prev["role"]) == "assistant" {
				tcs := toAnySlice(m["tool_calls"])
				prevCalls := toAnySlice(prev["tool_calls"])
				if len(tcs) > 0 && len(prevCalls) > 0 {
					prev["tool_calls"] = append(append([]any{}, prevCalls...), tcs...)
					if mc := mergeAssistantContent(prev["content"], m["content"]); mc != nil {
						prev["content"] = mc
					}
					mergeReasoningContent(prev, m)
					continue
				}
				if m["tool_calls"] == nil {
					if cs, ok := m["content"].(string); ok && cs != "" && len(prevCalls) > 0 && emptyContent(prev["content"]) {
						prev["content"] = cs
						mergeReasoningContent(prev, m)
						continue
					}
				}
			}
		}
		out = append(out, m)
	}
	return out
}

// reorderEarlyToolResults moves a tool result that precedes its declaration
// behind the assistant batch that declared it.
func reorderEarlyToolResults(msgs []map[string]any) []map[string]any {
	if len(msgs) < 2 {
		return msgs
	}
	callPos := map[string]int{}
	for idx, m := range msgs {
		if shared.Str(m["role"]) != "assistant" {
			continue
		}
		for _, tc := range toAnySlice(m["tool_calls"]) {
			if tcm, ok := tc.(map[string]any); ok {
				if id := shared.Str(tcm["id"]); id != "" {
					if _, has := callPos[id]; !has {
						callPos[id] = idx
					}
				}
			}
		}
	}
	moving := map[int]bool{}
	var early []map[string]any
	for idx, m := range msgs {
		if shared.Str(m["role"]) != "tool" {
			continue
		}
		id := shared.Str(m["tool_call_id"])
		if id == "" {
			continue
		}
		if declared, ok := callPos[id]; ok && declared > idx {
			early = append(early, m)
			moving[idx] = true
		}
	}
	if len(early) == 0 {
		return msgs
	}
	out := make([]map[string]any, 0, len(msgs))
	for idx, m := range msgs {
		if !moving[idx] {
			out = append(out, m)
		}
	}
	for _, em := range early {
		id := shared.Str(em["tool_call_id"])
		placed := false
		for at, cand := range out {
			if shared.Str(cand["role"]) != "assistant" {
				continue
			}
			has := false
			for _, tc := range toAnySlice(cand["tool_calls"]) {
				if tcm, ok := tc.(map[string]any); ok && shared.Str(tcm["id"]) == id {
					has = true
					break
				}
			}
			if !has {
				continue
			}
			end := at + 1
			for end < len(out) && shared.Str(out[end]["role"]) == "tool" {
				end++
			}
			out = append(out[:end], append([]map[string]any{em}, out[end:]...)...)
			placed = true
			break
		}
		if !placed {
			return msgs
		}
	}
	return out
}

// repackToolResultBlocks keeps a tool_calls batch and its matching results
// adjacent, moving intruder messages behind the batch.
func repackToolResultBlocks(msgs []map[string]any) []map[string]any {
	if len(msgs) < 3 {
		return msgs
	}
	out := make([]map[string]any, 0, len(msgs))
	i := 0
	for i < len(msgs) {
		m := msgs[i]
		if shared.Str(m["role"]) != "assistant" {
			out = append(out, m)
			i++
			continue
		}
		calls := toAnySlice(m["tool_calls"])
		if len(calls) == 0 {
			out = append(out, m)
			i++
			continue
		}
		want := map[string]bool{}
		for _, tc := range calls {
			if tcm, ok := tc.(map[string]any); ok {
				if id := shared.Str(tcm["id"]); id != "" {
					want[id] = true
				}
			}
		}
		out = append(out, m)
		i++
		var results, between []map[string]any
		for i < len(msgs) {
			mm := msgs[i]
			role := shared.Str(mm["role"])
			if role == "tool" {
				if id := shared.Str(mm["tool_call_id"]); want[id] {
					results = append(results, mm)
				} else {
					between = append(between, mm)
				}
				i++
				continue
			}
			if role == "assistant" {
				break
			}
			between = append(between, mm)
			i++
		}
		out = append(out, results...)
		out = append(out, between...)
	}
	return out
}

// reasoningEfforts maps model id -> accepted reasoning_effort levels (V2 parity).
var reasoningEfforts = map[string][]string{
	"deepseek-v4.1-flash":      {"none", "low", "medium", "high", "xhigh", "max"},
	"deepseek-v4.1-flash-1017": {"none", "low", "medium", "high", "xhigh", "max"},
	"glm-5.2":                  {"none", "minimal", "low", "medium", "high", "xhigh", "max"},
	"glm-5.2-sft-harmony":      {"none", "minimal", "low", "medium", "high", "xhigh", "max"},
	"glm-5.3":                  {"none", "minimal", "low", "medium", "high", "xhigh", "max"},
	"glm-5.3-flash":            {"low", "high", "max"},
}

// normalizeMessages flattens each message's content to what CodeArts accepts and
// drops orphan tool results. It also remaps developer→system (Responses/Claude
// translators emit developer) so CodeArts, which only knows the classic roles,
// accepts the turn.
func normalizeMessages(raw any) []any {
	list, _ := raw.([]any)
	out := make([]map[string]any, 0, len(list))
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		cp := make(map[string]any, len(m))
		for k, v := range m {
			cp[k] = v
		}
		if r := strings.ToLower(shared.Str(cp["role"])); r == "developer" {
			cp["role"] = "system"
		}
		if content, ok := cp["content"]; ok {
			cp["content"] = flattenContent(content)
		}
		out = append(out, cp)
	}
	// Tool-sequence repairs (hub parity): merge split parallel batches, keep
	// results adjacent to their call, move early results behind their
	// declaration, then drop half-pairings and orphans.
	out = mergeAdjacentToolCalls(out)
	out = reorderEarlyToolResults(out)
	out = repackToolResultBlocks(out)
	out = cleanupOrphanToolCalls(out)
	result := make([]any, len(out))
	for i, m := range out {
		result[i] = m
	}
	return result
}

// flattenContent normalises text/image content parts for CodeArts. Text-only
// content becomes a plain string (CodeArts rejects content arrays for plain
// text); content with an image keeps the parts array.
func flattenContent(content any) any {
	switch c := content.(type) {
	case nil:
		return ""
	case string:
		return c
	case []any:
		var parts []any
		for _, piece := range c {
			switch p := piece.(type) {
			case string:
				parts = append(parts, map[string]any{"type": "text", "text": p})
			case map[string]any:
				ptype := shared.Str(p["type"])
				if ptype == "text" || ptype == "input_text" || ptype == "output_text" || ptype == "summary_text" {
					if text, ok := p["text"]; ok {
						parts = append(parts, map[string]any{"type": "text", "text": shared.Str(text)})
					}
					continue
				}
				if url := imageURL(p); url != "" {
					parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]any{"url": url}})
				}
			}
		}
		hasImage := false
		for _, part := range parts {
			if mm, ok := part.(map[string]any); ok && shared.Str(mm["type"]) == "image_url" {
				hasImage = true
				break
			}
		}
		if hasImage {
			return parts
		}
		var sb strings.Builder
		for _, part := range parts {
			if mm, ok := part.(map[string]any); ok {
				sb.WriteString(shared.Str(mm["text"]))
			}
		}
		return sb.String()
	default:
		raw, _ := json.Marshal(c)
		return string(raw)
	}
}

func imageURL(p map[string]any) string {
	if raw, ok := p["image_url"]; ok {
		switch r := raw.(type) {
		case map[string]any:
			if u := shared.Str(r["url"]); u != "" {
				return u
			}
		case string:
			if r != "" {
				return r
			}
		}
	}
	if u := shared.Str(p["url"]); u != "" {
		return u
	}
	if source, ok := p["source"].(map[string]any); ok {
		switch shared.Str(source["type"]) {
		case "base64":
			media := shared.FirstNonEmpty(shared.Str(source["media_type"]), "image/png")
			if data := shared.Str(source["data"]); data != "" {
				return "data:" + media + ";base64," + data
			}
		case "url":
			return shared.Str(source["url"])
		}
	}
	if data := shared.Str(p["data"]); data != "" {
		mime := shared.FirstNonEmpty(shared.Str(p["mimeType"]), shared.Str(p["mime_type"]), "image/png")
		return "data:" + mime + ";base64," + data
	}
	return ""
}

// cleanupOrphanToolCalls trims tool calls that have no result AND results that
// have no call, against the same id set (hub parity). A half-pairing left by a
// failed tool call otherwise retires the conversation with a 400.
func cleanupOrphanToolCalls(messages []map[string]any) []map[string]any {
	callIDs := map[string]bool{}
	resultIDs := map[string]bool{}
	for _, m := range messages {
		switch shared.Str(m["role"]) {
		case "tool":
			if id := shared.Str(m["tool_call_id"]); id != "" {
				resultIDs[id] = true
			}
		case "assistant":
			for _, tc := range toAnySlice(m["tool_calls"]) {
				if tcm, ok := tc.(map[string]any); ok {
					if id := shared.Str(tcm["id"]); id != "" {
						callIDs[id] = true
					}
				}
			}
		}
	}
	if len(callIDs) == 0 && len(resultIDs) == 0 {
		return messages
	}
	keep := map[string]bool{}
	for id := range callIDs {
		if resultIDs[id] {
			keep[id] = true
		}
	}
	seenResults := map[string]bool{}
	out := make([]map[string]any, 0, len(messages))
	for _, m := range messages {
		role := shared.Str(m["role"])
		if role == "assistant" {
			calls := toAnySlice(m["tool_calls"])
			if len(calls) > 0 {
				var kept []any
				for _, tc := range calls {
					if tcm, ok := tc.(map[string]any); ok {
						if id := shared.Str(tcm["id"]); id != "" && keep[id] {
							kept = append(kept, tc)
						}
					}
				}
				if len(kept) != len(calls) {
					if len(kept) > 0 {
						m["tool_calls"] = kept
					} else {
						delete(m, "tool_calls")
					}
				}
			}
		}
		if role == "tool" {
			id := shared.Str(m["tool_call_id"])
			if !keep[id] || seenResults[id] {
				continue
			}
			seenResults[id] = true
		}
		out = append(out, m)
	}
	return out
}

// normalizeToolDeclarations repairs flat {"name":...} tool entries, defaults
// missing parameters, and narrows a named tool_choice to "required".
func normalizeToolDeclarations(body map[string]any) {
	tools, ok := body["tools"].([]any)
	if !ok {
		if body["tools"] != nil {
			delete(body, "tool_choice")
		}
		return
	}
	var clean []any
	for _, item := range tools {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		fn, ok := m["function"].(map[string]any)
		if !ok || fn == nil {
			if name := shared.Str(m["name"]); name != "" {
				fn = map[string]any{"name": name, "description": shared.Str(m["description"]), "parameters": m["parameters"]}
			} else {
				continue
			}
		}
		if shared.Str(fn["name"]) == "" {
			continue
		}
		if _, has := fn["parameters"]; !has {
			fn["parameters"] = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		clean = append(clean, map[string]any{"type": "function", "function": fn})
	}
	if len(clean) == 0 {
		delete(body, "tools")
		delete(body, "tool_choice")
		return
	}
	// Drop entries whose function name cannot satisfy the upstream validator
	// (^[A-Za-z0-9_-]{1,64}$); a bare {"type":"web_search"} or empty name makes
	// the upstream reject the whole request. Names are dropped, never rewritten.
	var valid []any
	seenName := map[string]bool{}
	for _, item := range clean {
		m, _ := item.(map[string]any)
		fn, _ := m["function"].(map[string]any)
		name := shared.Str(fn["name"])
		if !toolNameRe.MatchString(name) || seenName[name] {
			continue
		}
		seenName[name] = true
		valid = append(valid, item)
	}
	if len(valid) == 0 {
		delete(body, "tools")
		delete(body, "tool_choice")
		return
	}
	body["tools"] = valid
	if choice, ok := body["tool_choice"].(map[string]any); ok {
		fn, _ := choice["function"].(map[string]any)
		name := shared.Str(fn["name"])
		if name != "" {
			var filtered []any
			for _, item := range clean {
				m, _ := item.(map[string]any)
				f, _ := m["function"].(map[string]any)
				if shared.Str(f["name"]) == name {
					filtered = append(filtered, item)
				}
			}
			if len(filtered) > 0 {
				body["tools"] = filtered
				body["tool_choice"] = "required"
			} else {
				delete(body, "tool_choice")
			}
		} else {
			delete(body, "tool_choice")
		}
	}
	if _, ok := body["tools"]; !ok {
		delete(body, "tool_choice")
	}
}

// applyReasoningEffort validates reasoning_effort against the model's accepted
// levels and drops (or snaps) it so CodeArts never receives an invalid value.
func applyReasoningEffort(body, in map[string]any) {
	effort := requestedEffort(in)
	model := strings.ToLower(shared.Str(body["model"]))
	allowed := reasoningEfforts[model]
	if effort == "" {
		delete(body, "reasoning_effort")
		return
	}
	if len(allowed) > 0 && !containsStr(allowed, effort) {
		if effort == "none" && !containsStr(allowed, "none") {
			effort = allowed[0]
		} else {
			delete(body, "reasoning_effort")
			return
		}
	}
	body["reasoning_effort"] = effort
}

func requestedEffort(payload map[string]any) string {
	if v, ok := payload["reasoning_effort"]; ok {
		return strings.ToLower(strings.TrimSpace(shared.Str(v)))
	}
	if v, ok := payload["reasoningEffort"]; ok {
		return strings.ToLower(strings.TrimSpace(shared.Str(v)))
	}
	if thinking, ok := payload["thinking"].(map[string]any); ok {
		switch strings.ToLower(shared.Str(thinking["type"])) {
		case "disabled":
			return "none"
		case "enabled":
			return "high"
		}
	}
	if v, ok := payload["enable_thinking"]; ok {
		if b, isBool := v.(bool); isBool {
			if b {
				return "high"
			}
			return "none"
		}
	}
	return ""
}

func containsStr(list []string, item string) bool {
	for _, v := range list {
		if v == item {
			return true
		}
	}
	return false
}
