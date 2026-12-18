package wb_cn

// modelparams.go: per-model request parameter validation.
//
// The official client does not hard-code max_tokens or reasoning_effort — it
// resolves them from the model catalogue (/v3/config) for the selected model.
// Live capture 2026-12-09:
//   deepseek-v4.1-flash -> max_tokens=128000, reasoning_effort=high
//   kimi-k3-2           -> max_tokens=32000,  reasoning_effort=medium
//
// reasoning_effort is a TUNABLE parameter, not a constant. The catalogue
// declares it in two shapes:
//
//	a) selectable menu: {supportedEfforts:[low,high,max], defaultEffort:high}
//	   defaultEffort is only the initial pick. A caller that asks for "low" must
//	   keep "low" — overwriting it with the default would silently discard the
//	   user's choice.
//	b) fixed effort:    {effort: medium}
//	   no menu; the upstream expects exactly this value.
//
// The plugin sits between the caller (Agent/CPA) and the upstream API, so it
// validates against the catalogue instead of inventing values:
//   - max_tokens      : clamp down to maxOutputTokens
//   - reasoning_effort: keep when the model supports it; snap to the fixed value
//     for shape (b); snap to default when the level is unsupported; seed from the
//     catalogue only when the caller omitted it
//   - unknown model   : leave the request untouched

import (
	"strings"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// cnEffortNone disables thinking. It is not a supportedEfforts level; the
// catalogue gates it with reasoning.canDisableThinking instead.
const cnEffortNone = "none"

// findModel returns the catalogue entry for a model id, case-insensitively.
func findModel(models []core.ModelInfo, model string) *core.ModelInfo {
	key := strings.ToLower(strings.TrimSpace(model))
	if key == "" {
		return nil
	}
	for i := range models {
		if strings.ToLower(strings.TrimSpace(models[i].ID)) == key {
			return &models[i]
		}
	}
	return nil
}

// clampOutputTokens caps an explicit max_tokens / max_completion_tokens to the
// model's advertised maxOutputTokens. The upstream rejects (or silently
// truncates) a larger value, so clamping keeps the request valid.
//
// Returns true when the body was modified.
func clampOutputTokens(body map[string]any, mi *core.ModelInfo) bool {
	if mi == nil || mi.MaxOut <= 0 {
		return false
	}
	key := ""
	if body["max_tokens"] != nil {
		key = "max_tokens"
	} else if body["max_completion_tokens"] != nil {
		key = "max_completion_tokens"
	}
	if key == "" {
		return false
	}
	requested := shared.ToInt(body[key])
	if requested <= 0 {
		delete(body, key)
		return true
	}
	if requested > mi.MaxOut {
		body[key] = mi.MaxOut
		return true
	}
	return false
}

// resolveEffort decides the reasoning_effort value for a model.
//
//	caller, ok    -> what the caller asked for ("" when absent)
//	value, keep   -> value to send; keep=false means drop the field entirely
func resolveEffort(mi *core.ModelInfo, caller string, has bool) (string, bool) {
	if mi == nil {
		// Unknown model: pass through whatever the caller sent.
		return caller, has && caller != ""
	}
	// "none" disables thinking. It is not a supportedEfforts level — the
	// catalogue gates it with reasoning.canDisableThinking — so the menu check
	// below would reject it and promote the caller to the default level. The CN
	// capture sends "none" on every title-generation call (2/2) and never on a
	// real turn, so honour it verbatim.
	if has && caller == cnEffortNone {
		return cnEffortNone, true
	}

	// Shape (b): fixed effort, no menu. The upstream expects exactly this value.
	if mi.FixedEffort != "" && len(mi.ReasoningEfforts) == 0 {
		if has && caller == "" {
			return "", false
		}
		return mi.FixedEffort, true
	}

	// No effort metadata at all: the field is meaningless upstream.
	if len(mi.ReasoningEfforts) == 0 {
		return "", false
	}

	// Shape (a): selectable menu. Honour a supported caller value as-is.
	if has && caller != "" && containsEffort(mi.ReasoningEfforts, caller) {
		return caller, true
	}

	// Caller omitted it, or asked for an unsupported level: fall back to the
	// declared default, else the first supported level.
	fallback := mi.DefaultEffort
	if fallback == "" || !containsEffort(mi.ReasoningEfforts, fallback) {
		fallback = mi.ReasoningEfforts[0]
	}
	return fallback, true
}

// applyReasoningEffort validates or seeds reasoning_effort against the model.
// Returns true when the body was modified.
func applyReasoningEffort(body map[string]any, mi *core.ModelInfo) bool {
	raw, has := body["reasoning_effort"]
	caller := ""
	if has {
		caller = strings.ToLower(strings.TrimSpace(shared.Str(raw)))
	}
	value, keep := resolveEffort(mi, caller, has)

	if !keep {
		if !has {
			return false
		}
		delete(body, "reasoning_effort")
		return true
	}
	if has && shared.Str(body["reasoning_effort"]) == value {
		return false
	}
	body["reasoning_effort"] = value
	return true
}

func containsEffort(list []string, want string) bool {
	for _, v := range list {
		if strings.EqualFold(strings.TrimSpace(v), want) {
			return true
		}
	}
	return false
}

// applyModelParams runs the per-model parameter pass for a chat body.
//
// Both CN outlets resolve these from the catalogue. The 2026-12-10 WorkBuddy
// desktop capture supersedes the earlier 2026-12-07 note (which was based on a
// 24-header sample): it shows reasoning_effort on 170/170 requests and
// max_tokens on 168/170 (deepseek-v4.1-flash sends 128000, exactly the
// catalogue's maxOutputTokens). The CodeBuddy IDE capture agrees (181/181).
// Leaving the desktop body untouched would therefore be the divergence, not
// injecting the catalogue values.
func applyModelParams(body map[string]any, models []core.ModelInfo, product string) {
	purpose := ""
	if normalizeProduct(product) == prodIDE {
		purpose = idePurpose(body)
	}
	applyModelParamsForPurpose(body, models, product, purpose)
}

func applyModelParamsForPurpose(body map[string]any, models []core.ModelInfo, product, purpose string) {
	if normalizeProduct(product) == prodIDE && purpose == "conversation_topic" {
		// Auxiliary title calls use the same model as main, but no generation
		// budget, verbosity, sampling or tool envelope from main/catalogue.
		for _, key := range []string{"verbosity", "temperature", "max_tokens", "max_completion_tokens", "tools", "tool_choice", "parallel_tool_calls"} {
			delete(body, key)
		}
		body["reasoning_effort"] = cnEffortNone
		return
	}
	if normalizeProduct(product) != prodIDE && normalizeProduct(product) != prodWorkBuddy {
		return
	}
	mi := findModel(models, shared.Str(body["model"]))
	if mi == nil {
		// Model not in the catalogue (ids drift between releases): pass through.
		return
	}
	clampOutputTokens(body, mi)
	if normalizeProduct(product) == prodWorkBuddy &&
		strings.EqualFold(shared.Str(body["reasoning_effort"]), cnEffortNone) &&
		!strings.EqualFold(wbDesktopPurpose(shared.Str(body["model"])), "conversation_topic") {
		if canDisable, known := cnCanDisableThinking(mi.ID); known && !canDisable {
			delete(body, "reasoning_effort")
		}
	}
	applyReasoningEffort(body, mi)
}
