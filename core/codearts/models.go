package codearts

// models.go: multi-source model catalogue for CodeArts.
//
// The CodeArts catalogue is assembled from THREE upstream sources (mirrors the
// reference hub wb_codearts.py fetch_models), each added independently:
//  1. builtin     GET snapHost/v1/model/builtin            (base models)
//  2. agent-center GET snapHost/v1/agent-center/...        (the primary agent's models)
//  3. benefit     GET benefitHost/api/v1/gateway/config    (limited-time free models;
//                 claim the benefit first so they appear)
// A single source failing must not drop the others.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// benefitHost serves the benefit (limited-time free) model config.
var benefitHost = envOr("WB_CODEARTS_BENEFIT_HOST", "https://opengw.developer.huaweicloud.com")

// getSpec builds a signed GET spec for an arbitrary snap/benefit URL.
func getSpec(acc *core.Account, t credTokens, fullURL, agentType string) *engine.RequestSpec {
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	h.Set("X-Language", "zh-cn")
	if agentType != "" {
		h.Set("Agent-Type", agentType)
	}
	return &engine.RequestSpec{
		Method: "GET", URL: fullURL, Headers: h,
		ProxyURL: acc.ProxyURL, BucketKey: "codearts|" + acc.UID, Signer: signer(t),
	}
}

// FetchModels implements core.MultiModelFetcher: it merges builtin + agent +
// benefit catalogues. Each source is best-effort; failures are skipped.
func (Core) FetchModels(acc *core.Account, do core.ModelDo) ([]core.ModelInfo, error) {
	t, err := tokensOf(acc)
	if err != nil {
		return nil, err
	}
	byID := map[string]*core.ModelInfo{}
	order := []string{}
	// Every source is best-effort (one failing source must not drop the others),
	// but the FIRST failure is remembered: when all sources fail the caller must
	// get the real reason (e.g. upstream HTTP 401 on an expired STS) instead of a
	// silent empty catalogue with a nil error — that nil is what surfaced as
	// "无法获取模型列表: nil" and cached an empty model centre for 5–10 minutes.
	var firstErr error
	note := func(e error) {
		if e != nil && firstErr == nil {
			firstErr = e
		}
	}
	add := func(id, name, desc string, ctx, maxOut int, credits string, supportsImg, imgKnown, benefit bool) {
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		key := strings.ToLower(id)
		if m, ok := byID[key]; ok {
			if m.Description == "" {
				m.Description = desc
			}
			if m.ContextLen == 0 {
				m.ContextLen = ctx
			}
			if m.MaxOut == 0 {
				m.MaxOut = maxOut
			}
			if m.Credits == "" {
				m.Credits = credits
			}
			if supportsImg || imgKnown {
				m.SupportsImg = true
			}
			if benefit {
				m.Benefit = true
			}
			return
		}
		mi := &core.ModelInfo{ID: id, Name: firstNonEmpty(name, id), Description: desc,
			ContextLen: ctx, MaxOut: maxOut, Credits: credits,
			// CodeArts models all accept tool calls and are reasoning-capable;
			// the upstream rarely sends these flags, so default them true and let
			// explicit upstream values override.
			ToolCall: true, Reasoning: true, Benefit: benefit}
		mi.SupportsImg = supportsImg || imgKnown || knownCodeArtsVision(id)
		byID[key] = mi
		order = append(order, id)
	}

	// 1) builtin
	if body, e := do(getSpec(acc, t, snapHost+epModelBuiltin, "PromptCenter")); e != nil {
		note(e)
	} else {
		var data map[string]any
		if json.Unmarshal(body, &data) == nil {
			for _, it := range asSlice(data["builtinModels"]) {
				m := asMap(it)
				img, imgOk := m["supports_images"].(bool)
				add(firstNonEmpty(shared.Str(m["model_id"]), shared.Str(m["model_name"])),
					shared.Str(m["model_name"]), shared.Str(m["model_desc"]),
					shared.ToInt(m["context_window"]), shared.ToInt(m["max_tokens"]), creditLabel(m["credit"]),
					imgOk && img, false, false)
			}
		}
	}

	// 2) agent-center: list agents → pick primary → detail → models
	agentID, aerr := pickAgentID(acc, t, do)
	note(aerr)
	if agentID != "" {
		detailURL := snapHost + epAgentDetail + "?" + url.Values{"agent_id": {agentID}}.Encode()
		if body, e := do(getSpec(acc, t, detailURL, "AgentCenter")); e != nil {
			note(e)
		} else {
			var detail map[string]any
			if json.Unmarshal(body, &detail) == nil {
				gpts := asMap(detail["gpts"])
				for _, it := range asSlice(gpts["models"]) {
					m := asMap(it)
					params := asMap(m["model_parameters"])
					id := firstNonEmpty(shared.Str(m["model_name"]), shared.Str(m["model_id"]),
						shared.Str(m["model_alias"]), shared.Str(params["model_id"]))
					img, imgOk := params["supports_images"].(bool)
					add(id, id, shared.Str(params["model_desc"]),
						shared.ToInt(params["context_window"]), shared.ToInt(params["max_tokens"]),
						creditLabel(m["credit"]), imgOk && img, false, false)
					// Enrich from the agent's model_parameters (official client fields):
					//  default_thinking_strength -> reasoning effort
					//  is_tool_call_priority     -> tool calls
					if mi := byID[strings.ToLower(id)]; mi != nil {
						if ts := shared.Str(params["default_thinking_strength"]); ts != "" {
							mi.DefaultEffort = ts
							mi.ReasoningEfforts = thinkingStrengths(ts)
							mi.Reasoning = true
						}
						if tcp, ok := params["is_tool_call_priority"].(bool); ok {
							mi.ToolCall = tcp
						}
						if en := shared.Str(params["model_desc_en"]); en != "" && mi.Description == "" {
							mi.Description = en
						}
					}
				}
			}
		}
	}

	// 3) benefit: claim then read config models (limited-time free)
	claimBenefit(acc, t, do)
	if body, e := do(getSpec(acc, t, benefitHost+epBenefitConfig, "")); e != nil {
		note(e)
	} else {
		var data map[string]any
		if json.Unmarshal(body, &data) == nil {
			result := asMap(data["result"])
			for _, it := range asSlice(result["models"]) {
				m := asMap(it)
				img, imgOk := m["supports_images"].(bool)
				add(firstNonEmpty(shared.Str(m["model_id"]), shared.Str(m["model_name"])),
					shared.Str(m["model_name"]), shared.Str(m["model_desc"]),
					shared.ToInt(m["context_window"]), shared.ToInt(m["max_tokens"]), "",
					imgOk && img, false, true) // benefit = limited-time free
			}
		}
	}

	out := make([]core.ModelInfo, 0, len(order))
	for _, id := range order {
		out = append(out, *byID[strings.ToLower(id)])
	}
	// No fabricated seed fallback: if every upstream source failed, return the
	// real error rather than inventing model ids (which would create routes
	// that 404 upstream) OR returning (empty, nil) — the latter let the caller
	// cache an empty catalogue and report "无法获取模型列表: nil".
	if len(out) == 0 && firstErr != nil {
		return nil, fmt.Errorf("codearts models: %w", firstErr)
	}
	return out, nil
}

// knownCodeArtsVision: CodeArts models that read images even when a source
// omits supports_images (mirrors the reference hub _KNOWN_VISION_IDS).
func knownCodeArtsVision(id string) bool {
	switch strings.ToLower(strings.TrimSpace(id)) {
	case "qwen3-vl-235b", "qwen3.5-397b-a17b-vl", "qwen3.6-27b-vl", "kimi-k2.6-vl":
		return true
	}
	return false
}

// pickAgentID lists agents and returns the primary CodeAgent's id. A transport
// or HTTP failure is returned (not swallowed) so FetchModels can report why the
// agent-center source contributed nothing.
func pickAgentID(acc *core.Account, t credTokens, do core.ModelDo) (string, error) {
	listURL := snapHost + epAgentList + "?" + url.Values{
		"offset": {"0"}, "limit": {"100"},
	}.Encode()
	body, e := do(getSpec(acc, t, listURL, "AgentCenter"))
	if e != nil {
		return "", e
	}
	var data map[string]any
	if json.Unmarshal(body, &data) != nil {
		return "", fmt.Errorf("codearts agents: invalid response")
	}
	agents := asSlice(data["agents"])
	fallback := ""
	for _, it := range agents {
		m := asMap(it)
		if fallback == "" && shared.Truthy(m["is_primary_agent"]) {
			fallback = shared.Str(m["agent_id"])
		}
		alias := asMap(m["alias"])
		if shared.Str(m["agent_name"]) == "CodeAgent" && shared.Str(alias["alias_zh_cn"]) == "智能体" && shared.Truthy(m["show_in_ide"]) {
			return shared.Str(m["agent_id"]), nil
		}
	}
	return fallback, nil
}

// claimBenefit triggers the benefit claim (best-effort; already-claimed is fine).
func claimBenefit(acc *core.Account, t credTokens, do core.ModelDo) {
	spec := &engine.RequestSpec{
		Method: "POST", URL: benefitHost + epBenefitClaim,
		Headers: func() http.Header {
			h := http.Header{}
			h.Set("Content-Type", "application/json")
			h.Set("X-Language", "zh-cn")
			return h
		}(),
		Body: []byte("{}"), ProxyURL: acc.ProxyURL, BucketKey: "codearts|" + acc.UID, Signer: signer(t),
	}
	_, _ = do(spec)
}

// creditLabel picks the model's default multiplier from the credit rows
// (skipping off-peak/time-slot discounts) in the catalogue's "x0.18" form.
func creditLabel(v any) string {
	for _, row := range asSlice(v) {
		r := asMap(row)
		if ts := shared.Str(r["time_slot_id"]); ts != "" && ts != "default" {
			continue
		}
		text := strings.ToLower(shared.Str(r["ratio_display"]))
		if !strings.HasSuffix(text, "x") {
			continue
		}
		if _, err := parseFloatStr(strings.TrimSuffix(text, "x")); err != nil {
			continue
		}
		return "x" + strings.TrimSuffix(text, "x")
	}
	return ""
}

func asMap(v any) map[string]any { m, _ := v.(map[string]any); return m }
func asSlice(v any) []any        { s, _ := v.([]any); return s }
func parseFloatStr(s string) (float64, error) {
	return strconv.ParseFloat(strings.TrimSpace(s), 64)
}

// thinkingStrengths maps the agent's default_thinking_strength value (e.g. "高",
// or low/medium/high) to the reasoning-effort list the UI shows as a slider.
func thinkingStrengths(defaultVal string) []string {
	v := strings.ToLower(strings.TrimSpace(defaultVal))
	switch v {
	case "低", "low":
		return []string{"low", "medium", "high"}
	case "中", "medium":
		return []string{"low", "medium", "high"}
	case "高", "high":
		return []string{"low", "medium", "high"}
	case "极高", "xhigh", "max":
		return []string{"low", "medium", "high", "xhigh", "max"}
	default:
		return []string{"low", "medium", "high"}
	}
}
