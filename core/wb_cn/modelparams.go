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
// Only the CodeBuddy CN IDE identity gets this treatment. Live capture of
// WorkBuddy 5.12.3 (24 headers, 2026-12-07) shows its body carries NEITHER
// max_tokens-from-catalogue NOR an injected reasoning_effort: WorkBuddy instead
// removes unsupported fields downstream (SdkFieldCleanupRule deletes verbosity /
// reasoning_summary, ReasoningEffortSupportRule deletes reasoning_effort when the
// model cannot honour it). Injecting catalogue defaults for the wb identity
// would be a fingerprint divergence, so wb is left exactly as the caller sent it.
func applyModelParams(body map[string]any, models []core.ModelInfo, product string) {
	if normalizeProduct(product) != prodIDE {
		return
	}
	mi := findModel(models, shared.Str(body["model"]))
	if mi == nil {
		// Model not in the catalogue (ids drift between releases): pass through.
		return
	}
	clampOutputTokens(body, mi)
	applyReasoningEffort(body, mi)
}
