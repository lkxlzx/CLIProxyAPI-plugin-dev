package wb_intl

// modelparams.go: per-model request parameter validation (Intl realm).
//
// Mirrors core/wb_cn/modelparams.go. Only the CodeBuddy IDE identity has its
// parameters resolved from the model catalogue; WorkBuddy leaves the body as the
// caller sent it (its captured body carries no catalogue-derived max_tokens and
// no injected reasoning_effort).
//
// reasoning_effort is tunable, and the catalogue declares it in two shapes:
//
//	a) selectable menu: {supportedEfforts:[...], defaultEffort:"..."}
//	   defaultEffort is only the initial pick; a supported caller value is kept.
//	b) fixed effort:    {effort:"medium"}
//	   no menu; the upstream expects exactly this value.

import (
	"strings"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// effortNone disables thinking. It is not a supportedEfforts level; the
// catalogue gates it with reasoning.canDisableThinking instead.
const effortNone = "none"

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

// clampOutputTokens caps max_tokens / max_completion_tokens to maxOutputTokens.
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
func resolveEffort(mi *core.ModelInfo, caller string, has bool) (string, bool) {
	if mi == nil {
		return caller, has && caller != ""
	}
	// "none" disables thinking. It is NOT a level in supportedEfforts — the
	// catalogue expresses it separately (reasoning.canDisableThinking) — so the
	// menu check below would reject it and silently promote the caller to the
	// default level. The 2026-12-10 INTL capture shows every title-generation
	// call sending "none" while every real turn sends high/max, so honour it.
	if has && caller == effortNone {
		return effortNone, true
	}
	// Fixed effort: no menu, upstream expects exactly this value.
	if mi.FixedEffort != "" && len(mi.ReasoningEfforts) == 0 {
		if has && caller == "" {
			return "", false
		}
		return mi.FixedEffort, true
	}
	// No effort metadata: the field is meaningless upstream.
	if len(mi.ReasoningEfforts) == 0 {
		return "", false
	}
	// Selectable menu: honour a supported caller value as-is (effort is tunable).
	if has && caller != "" && containsEffort(mi.ReasoningEfforts, caller) {
		return caller, true
	}
	fallback := mi.DefaultEffort
	if fallback == "" || !containsEffort(mi.ReasoningEfforts, fallback) {
		fallback = mi.ReasoningEfforts[0]
	}
	return fallback, true
}

// applyReasoningEffort validates or seeds reasoning_effort against the model.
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

// applyModelParams runs the per-model parameter pass. Only the IDE identity is
// touched; WorkBuddy keeps the caller's body verbatim.
func applyModelParams(body map[string]any, models []core.ModelInfo, product string) {
	if normalizeProduct(product) != prodIDE {
		return
	}
	mi := findModel(models, shared.Str(body["model"]))
	if mi == nil {
		return
	}
	clampOutputTokens(body, mi)
	applyReasoningEffort(body, mi)
}
