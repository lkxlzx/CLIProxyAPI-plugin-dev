package model

// feature/model: plugin management surface for the model catalogue.
//   - HandleModelsGet: GET /plugins/models — merged catalogue grouped by realm.
//   - HandleModelStatic: model.static ABI — baseline registrations for all providers.
//   - HandleModelForAuth: model.for_auth ABI — live catalogue for one auth.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// HandleModelsGet returns {realms:{cn:{models},intl:{...},codearts:{...}}}.
// Account-first (mirrors V2): each account's catalogue is fetched WITH its token
// and filtered by its plan (free accounts drop PRO-only models). The PUBLIC
// anonymous /v3/config is only a FALLBACK for realms with no usable account or
// whose account fetch failed (it shows the full catalogue, unfiltered). CodeArts
// has no public config and stays account-based.
//
// UI-focus hand-off: the front end reports the focused account via
// /plugins/growth/ui-focus. When that account is a CN/intl/codearts account we
// trigger a background refresh of ITS catalogue so the next poll returns live
// data (stale-while-revalidate), instead of every realm re-fetching on each poll.
func HandleModelsGet() internal.ManagementResponse {
	ctx, cancel := internal.ReqCtx()
	defer cancel()
	realms := map[string]map[string]any{"cn": {"models": []any{}}, "intl": {"models": []any{}}, "codearts": {"models": []any{}}}
	seen := map[string]map[string]bool{"cn": {}, "intl": {}, "codearts": {}}
	// collected holds the raw ModelInfo per realm so we can render after the full
	// id set is known (needed for free↔paid variant pairing).
	collected := map[string][]core.ModelInfo{"cn": {}, "intl": {}, "codearts": {}}

	addModels := func(region string, models []core.ModelInfo) {
		for _, m := range models {
			if seen[region][m.ID] {
				continue
			}
			seen[region][m.ID] = true
			collected[region] = append(collected[region], m)
		}
	}

	// 1. Anonymous PUBLIC catalogue FIRST: it carries the FULL model list for the
	//    realm (including ProOnly) regardless of any one account's plan — the
	//    model centre must SHOW everything so the operator can see and choose.
	//    (What actually gets advertised to the host is gated separately in
	//    HandleModelForAuth by the include-ProOnly switch.)
	if models, err := internal.AnonModels(core.ProviderWBCN); err == nil {
		addModels("cn", models)
	}
	if models, err := internal.AnonModels(core.ProviderWBIntl); err == nil {
		addModels("intl", models)
	}

	// 2. Account-based fallback for realms the anonymous fetch couldn't cover
	//    (anon failed) and for CodeArts (which has no public config). Unfiltered.
	focus := internal.UIFocusAccount()
	files, _ := hostauth.ListAuthFiles()
	for _, e := range files {
		acc, err := internal.AccountFromEntry(e)
		if err != nil || acc == nil {
			continue
		}
		region := internal.ProviderRegion(acc.Provider)
		// Skip CN/intl once the public catalogue already populated them.
		if region != "codearts" && len(seen[region]) > 0 {
			// Still trigger the focused account's background refresh for liveness.
			if focus != "" && focus != internal.UIFocusAll && e.AuthIndex == focus {
				internal.RefreshModelsAsync(acc)
			}
			continue
		}
		models, merr := internal.Info.GetModels(ctx, acc)
		if merr != nil {
			continue
		}
		addModels(region, models)
	}
	for _, region := range []string{"cn", "intl", "codearts"} {
		known := seen[region]
		realms[region]["models"] = renderRegion([]any{}, known, collected[region])
	}
	return internal.JSONResp(http.StatusOK, map[string]any{"object": "list", "realms": realms})
}

// modelView renders a ModelInfo into the panel's model-card shape.
func modelView(m core.ModelInfo) map[string]any {
	var creditsValue *float64
	if m.Credits != "" {
		v := internal.ParseCreditsValue(m.Credits)
		creditsValue = &v
	}
	v := map[string]any{
		"id": m.ID, "name": m.Name, "description": m.Description,
		"descriptionZh": m.DescZh, "credits": m.Credits, "creditsValue": creditsValue,
		"maxInput": m.ContextLen, "maxOutput": m.MaxOut, "context_length": m.ContextLen, "max_tokens": m.MaxOut,
		"supportsImages": m.SupportsImg, "supportsToolCall": m.ToolCall,
		"supportsReasoning": m.Reasoning, "onlyReasoning": m.OnlyReason,
		"supports_images": m.SupportsImg, "supports_reasoning": m.Reasoning,
		"proOnly": m.ProOnly, "freeTier": m.FreeTier || m.Benefit, "benefit": m.Benefit, "vendor": m.Vendor,
	}
	if len(m.ReasoningEfforts) > 0 {
		v["reasoningEfforts"] = m.ReasoningEfforts
	}
	if m.DefaultEffort != "" {
		v["defaultReasoningEffort"] = m.DefaultEffort
	}
	if promos := promotionsView(m.Promotions); len(promos) > 0 {
		v["promotions"] = promos
	}
	return v
}

// promotionsView maps the live campaign data into the panel's promotions shape
// (label / factor / discountedCredits / displayMode / hoverText / schedule),
// consumed directly by modelPromoText/modelPromoDetail/modelAccess.
func promotionsView(in []core.ModelPromotion) []map[string]any {
	if len(in) == 0 {
		return nil
	}
	out := make([]map[string]any, 0, len(in))
	for _, p := range in {
		item := map[string]any{"label": p.Label}
		if p.Factor != nil {
			item["factor"] = *p.Factor
		}
		if p.DiscountedCredits != "" {
			item["discountedCredits"] = p.DiscountedCredits
		}
		if p.DisplayMode != "" {
			item["displayMode"] = p.DisplayMode
		}
		if p.HoverText != "" {
			item["hoverText"] = p.HoverText
		}
		if len(p.Schedule) > 0 {
			item["schedule"] = p.Schedule
		}
		out = append(out, item)
	}
	return out
}

// variantPair resolves a free↔paid sibling pairing for a model id against the
// full known-id set of its realm (e.g. hy4flash-free ↔ hy4flash). Returns
// {role, other} where role is this model's side and other is the sibling id,
// or nil when there is no sibling. This is the panel's "免费 / 付费版本" column.
func variantPair(id string, known map[string]bool) map[string]any {
	const suffix = "-free"
	if strings.HasSuffix(id, suffix) {
		base := strings.TrimSuffix(id, suffix)
		if base != "" && known[base] {
			return map[string]any{"role": "free", "other": base}
		}
		return nil
	}
	if known[id+suffix] {
		return map[string]any{"role": "paid", "other": id + suffix}
	}
	return nil
}

// renderRegion appends rendered model views for one realm, attaching the
// free↔paid variant pairing computed from the region's full id set.
func renderRegion(list []any, known map[string]bool, models []core.ModelInfo) []any {
	for _, m := range models {
		view := modelView(m)
		if vp := variantPair(m.ID, known); vp != nil {
			view["variant"] = vp
		}
		list = append(list, view)
	}
	return list
}

// ---- model.static / model.for_auth ABI ----

type modelInfo struct {
	ID                         string   `json:"ID"`
	Object                     string   `json:"Object"`
	Created                    int64    `json:"Created"`
	OwnedBy                    string   `json:"OwnedBy"`
	Type                       string   `json:"Type"`
	DisplayName                string   `json:"DisplayName"`
	Name                       string   `json:"Name"`
	Version                    string   `json:"Version"`
	Description                string   `json:"Description"`
	InputTokenLimit            int64    `json:"InputTokenLimit"`
	OutputTokenLimit           int64    `json:"OutputTokenLimit"`
	SupportedGenerationMethods []string `json:"SupportedGenerationMethods"`
	ContextLength              int64    `json:"ContextLength"`
	MaxCompletionTokens        int64    `json:"MaxCompletionTokens"`
	SupportedParameters        []string `json:"SupportedParameters"`
}

type providerModels struct {
	Provider string      `json:"provider"`
	Models   []modelInfo `json:"models"`
}

type modelResponse struct {
	Provider      string           `json:"Provider,omitempty"`
	Models        []modelInfo      `json:"Models,omitempty"`
	Registrations []providerModels `json:"registrations,omitempty"`
}

func toModelInfos(provider string, ms []core.ModelInfo) []modelInfo {
	out := make([]modelInfo, 0, len(ms))
	for _, m := range ms {
		params := []string{}
		if m.ToolCall {
			params = append(params, "tools")
		}
		if m.Reasoning {
			params = append(params, "reasoning")
		}
		out = append(out, modelInfo{
			ID: m.ID, Object: "model", OwnedBy: provider, Type: "chat",
			DisplayName: m.Name, Name: m.Name, Description: m.Description,
			InputTokenLimit: int64(m.ContextLen), OutputTokenLimit: int64(m.MaxOut),
			ContextLength: int64(m.ContextLen), MaxCompletionTokens: int64(m.MaxOut),
			SupportedGenerationMethods: []string{"chat"},
			SupportedParameters:        params,
		})
	}
	return out
}

// HandleModelStatic registers baseline models for all three providers.
//
// The baseline is EMPTY on purpose: the plugin cannot know the live catalogue
// before it has fetched each auth's /v3/config, and inventing placeholder ids
// (e.g. the old "deep-model" that never existed upstream) creates bad routes
// that 404 at the provider. All real models come from model.for_auth.
func HandleModelStatic(raw []byte) ([]byte, error) {
	regs := []providerModels{
		{Provider: string(core.ProviderWBIntl), Models: []modelInfo{}},
		{Provider: string(core.ProviderWBCN), Models: []modelInfo{}},
		{Provider: string(core.ProviderCodeArts), Models: []modelInfo{}},
	}
	return shared.OK(modelResponse{Registrations: regs})
}

// HandleModelForAuth discovers the live model catalogue for one auth.
func HandleModelForAuth(raw []byte) ([]byte, error) {
	var req struct {
		Provider     string `json:"Provider"`
		AuthProvider string `json:"AuthProvider"`
		StorageJSON  []byte `json:"StorageJSON"`
	}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &req)
	}
	prov := internal.ProviderForParse(firstNonEmptyLocal(req.Provider, req.AuthProvider), req.StorageJSON)
	if prov == "" {
		return shared.OK(modelResponse{})
	}
	acc, err := core.Dispatch(prov).ParseCredential(req.StorageJSON)
	if err != nil {
		return shared.OK(modelResponse{Provider: string(prov)})
	}
	models := fetchModelsViaEngine(core.Dispatch(prov), acc)
	// No fabricated fallback: if the live fetch fails, return only what we got
	// (possibly empty) rather than inventing placeholder ids. No ProOnly filtering:
	// the host catalogue mirrors exactly what the upstream config advertises, so
	// the model centre and /v1/models are always self-consistent.
	return shared.OK(modelResponse{Provider: string(prov), Models: toModelInfos(string(prov), models)})
}

func fetchModelsViaEngine(c core.Core, acc *core.Account) []core.ModelInfo {
	ctx, cancel := internal.ReqCtx()
	defer cancel()
	// Providers with a multi-source catalogue (CodeArts: builtin + agent-center +
	// benefit) assemble it themselves via the engine callback. Without this branch
	// model.for_auth would return only SpecModels/ParseModels (builtin), so the
	// host's route registry would miss every agent/benefit model the panel shows.
	if mmf, ok := c.(core.MultiModelFetcher); ok {
		do := func(spec *engine.RequestSpec) ([]byte, error) {
			body, status, err := internal.Eng.Do(ctx, *spec)
			if err != nil {
				return nil, err
			}
			if status >= 400 {
				return nil, fmt.Errorf("upstream HTTP %d", status)
			}
			return body, nil
		}
		models, err := mmf.FetchModels(acc, do)
		if err != nil {
			return nil
		}
		return models
	}
	spec, err := c.SpecModels(acc)
	if err != nil {
		return nil
	}
	body, status, err := internal.Eng.Do(ctx, *spec)
	if err != nil || status >= 400 {
		return nil
	}
	models, err := c.ParseModels(body)
	if err != nil {
		return nil
	}
	return models
}

// firstNonEmptyLocal returns the first non-empty trimmed string.
func firstNonEmptyLocal(vs ...string) string { return shared.FirstNonEmpty(vs...) }

// HandleExecutorIdentifier implements executor.identifier.
func HandleExecutorIdentifier() ([]byte, error) {
	return shared.OK(map[string]any{"Identifier": string(core.ProviderWBIntl)})
}
