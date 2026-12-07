package core

// promo.go: parse the live /v3/config `modelPromotions` array (shared by the
// wb_cn and wb_intl catalogue builders) into ModelPromotion entries and
// resolve them onto each model by its modelIds list.

import "github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"

// PromotionsFor returns the enabled promotions from the raw modelPromotions
// array that target the given model id, in priority order (higher first).
func PromotionsFor(modelID string, promos []map[string]any) []ModelPromotion {
	if modelID == "" || len(promos) == 0 {
		return nil
	}
	matched := make([]map[string]any, 0, 2)
	for _, p := range promos {
		if !shared.Truthy(p["enabled"]) {
			continue
		}
		ids, _ := p["modelIds"].([]any)
		hit := false
		for _, idv := range ids {
			if shared.Str(idv) == modelID {
				hit = true
				break
			}
		}
		if hit {
			matched = append(matched, p)
		}
	}
	if len(matched) == 0 {
		return nil
	}
	// Stable order by priority desc (badge-only entries without a discount still
	// surface their label; the discounted "real" entry wins for the credit calc).
	for i := 1; i < len(matched); i++ {
		for j := i; j > 0 && shared.ToInt(matched[j-1]["priority"]) < shared.ToInt(matched[j]["priority"]); j-- {
			matched[j-1], matched[j] = matched[j], matched[j-1]
		}
	}
	out := make([]ModelPromotion, 0, len(matched))
	for _, p := range matched {
		mp := ModelPromotion{ID: shared.Str(p["id"])}
		if badge, ok := p["badge"].(map[string]any); ok {
			mp.Label = shared.Str(badge["label"])
			if mp.Label == "" {
				mp.Label = shared.Str(badge["labelZh"])
			}
		}
		if disc, ok := p["discount"].(map[string]any); ok {
			if _, present := disc["factor"]; present {
				f := shared.ToFloat(disc["factor"])
				mp.Factor = &f
			}
			mp.DiscountedCredits = shared.Str(disc["discountedCredits"])
			mp.DisplayMode = shared.Str(disc["displayMode"])
		}
		if hover, ok := p["hover"].(map[string]any); ok {
			mp.HoverText = shared.Str(hover["textZh"])
		}
		if sched, ok := p["schedule"].(map[string]any); ok {
			mp.Schedule = sched
		}
		out = append(out, mp)
	}
	return out
}
