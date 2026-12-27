package model

// feature/model: plugin management surface for the model catalogue.
//   - HandleModelsGet: GET /plugins/models — merged catalogue grouped by realm.
//   - HandleModelStatic: model.static ABI — baseline registrations for all providers.
//   - HandleModelForAuth: model.for_auth ABI — live catalogue for one auth.

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// modelWarmBudget bounds how long HandleModelsGet waits for the background
// warm of a cold account catalogue (CodeArts has no anonymous catalogue) before
// answering with whatever is cached. Shared across all pending accounts so the
// handler stays bounded regardless of how many accounts are cold.
const modelWarmBudget = 4 * time.Second

// modelRefreshBudget bounds how long HandleModelsGet waits for an expiring
// credential's rotation before answering with the catalogue it already has.
// The rotation keeps running in the background, so a slow token endpoint can
// no longer hold /plugins/models open past the browser's abort timeout while
// a fast rotation still completes inline for the warm that follows.
const modelRefreshBudget = 1500 * time.Millisecond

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
	//
	// NON-BLOCKING: a cached catalogue is served immediately; a cold/expired
	// entry is warmed in the background and waited on for at most a short
	// window. A synchronous public fetch (30s engine timeout, no negative
	// cache) held /models past the browser timeout and made the host log
	// "management handler ... context canceled".
	for _, prov := range []core.Provider{core.ProviderWBCN, core.ProviderWBIntl} {
		region := "cn"
		if prov == core.ProviderWBIntl {
			region = "intl"
		}
		models, err := internal.AnonModelsCached(prov)
		if err == nil && len(models) == 0 {
			models = internal.AnonModelsWait(prov, 4*time.Second)
		}
		if err == nil && len(models) > 0 {
			addModels(region, models)
		}
	}

	// 2. Account-based fallback for realms the anonymous fetch couldn't cover
	//    (anon failed) and for CodeArts (which has no public config). Unfiltered.
	focus := internal.UIFocusAccount()
	files, _ := hostauth.ListAuthFiles()
	realmPlan := map[string]string{}
	realmPaid := map[string]bool{}
	type pendingWarm struct {
		region string
		acc    *core.Account
	}
	var pending []pendingWarm
	for _, e := range files {
		acc := activeModelAccount(e)
		if acc == nil {
			continue
		}
		region := internal.ProviderRegion(acc.Provider)
		if _, ok := realmPlan[region]; !ok {
			realmPlan[region] = acc.PackageName
			realmPaid[region] = acc.PlanPaid
		}
		// Skip CN/intl once the public catalogue already populated them.
		if region != "codearts" && len(seen[region]) > 0 {
			// Still trigger the focused account's background refresh for liveness.
			if focus != "" && focus != internal.UIFocusAll && e.AuthIndex == focus {
				internal.RefreshModelsAsync(acc)
			}
			continue
		}
		// Refresh an expiring short-lived credential BEFORE warming/reading the
		// catalogue. CodeArts signs model reads with its ~2h STS, so a stale
		// token made every warm return 401 and the model centre stayed at 0.
		// BOUNDED wait: a fast rotation completes inline (so the warm below is
		// signed with the rotated token), while a slow/dead token endpoint
		// returns control after modelRefreshBudget and the rotation finishes in
		// the background — the handler never blocks long enough for the
		// browser to abort ("management handler ... context canceled"). A
		// credential parked by a failed rotation returns nil immediately.
		if fresh := internal.RefreshCredentialWithin(core.Dispatch(acc.Provider), e.AuthIndex, acc, modelRefreshBudget); fresh != nil {
			acc = fresh
		}
		// Cached catalogue first; a cold/empty entry kicks a background warm and
		// is waited on (bounded, shared deadline across accounts) so the FIRST
		// request already carries the catalogue instead of rendering 0 models
		// until the next manual refresh. Still never a cold 30s upstream fetch
		// on the handler goroutine.
		models := internal.Info.GetCachedModels(acc)
		if len(models) == 0 {
			// Only warm + wait when the credential can actually sign the fetch.
			// A CodeArts account still expiring after the refresh attempt
			// (refresh_token dead / failure backoff active) cannot fetch a
			// catalogue anyway; waiting the full modelWarmBudget on every
			// /models request kept the management handler open for seconds and
			// the host logged "management handler ... context canceled" when the
			// browser moved on. Answer with the cached (empty) list immediately.
			if credentialUsable(core.Dispatch(acc.Provider), acc) {
				internal.RefreshModelsAsync(acc)
				pending = append(pending, pendingWarm{region: region, acc: acc})
			}
		} else {
			addModels(region, models)
		}
	}
	if len(pending) > 0 {
		deadline := time.Now().Add(modelWarmBudget)
		for _, p := range pending {
			if m := internal.WaitModels(p.acc, time.Until(deadline)); len(m) > 0 {
				addModels(p.region, m)
			}
		}
	}
	for _, region := range []string{"cn", "intl", "codearts"} {
		known := seen[region]
		planName := realmPlan[region]
		if planName == "" {
			if region == "cn" {
				planName = "体验版"
			} else {
				planName = "Free 套餐"
			}
		}
		paid := realmPaid[region]
		rendered := renderRegionWithPlan([]any{}, known, collected[region], planName, paid)
		realms[region]["models"] = rendered
		realms[region]["counts"] = realmCounts(rendered)
		realms[region]["plan"] = planName
		realms[region]["paid"] = paid
	}
	return internal.JSONResp(http.StatusOK, map[string]any{"object": "list", "realms": realms})
}

// Check both the host list and the saved document. They may briefly disagree
// immediately after disabling an account. Neither case should start a warm.
func activeModelAccount(e hostauth.HostAuthEntry) *core.Account {
	if e.Disabled || strings.EqualFold(e.Status, "disabled") {
		return nil
	}
	acc, err := internal.AccountFromEntry(e)
	if err != nil || acc == nil || acc.Fields["disabled"] == true {
		return nil
	}
	return acc
}

// credentialUsable reports whether acc can sign an upstream model fetch right
// now. Only providers with a short-lived credential (CodeArts STS) can be
// unusable; a credential that still reads as expiring after the refresh
// attempt means the rotation failed (or is in failure backoff) and a warm
// would 401 — so callers must not block waiting for it.
func credentialUsable(c core.Core, acc *core.Account) bool {
	if acc == nil {
		return false
	}
	if rc, ok := c.(core.RefreshableCredential); ok {
		return !rc.ExpiresSoon(acc)
	}
	return true
}

// realmCounts precomputes the model-centre summary card numbers so the panel
// does not filter/count models client-side.
func realmCounts(models []any) map[string]any {
	total, free, paid, pro, promo := 0, 0, 0, 0, 0
	for _, raw := range models {
		m, _ := raw.(map[string]any)
		if m == nil {
			continue
		}
		total++
		cv, freeTier, freePromo := modelPrice(m)
		proOnly, _ := m["proOnly"].(bool)
		if freeTier || freePromo {
			free++
		}
		creditPos := cv != nil && *cv > 0
		if creditPos && !proOnly {
			paid++
		}
		if proOnly {
			pro++
		}
		if promos, ok := m["promotions"].([]map[string]any); ok && len(promos) > 0 {
			promo++
		}
	}
	nonPro := total - pro
	return map[string]any{
		"total": total, "free": free, "paid": paid, "pro": pro, "promo": promo,
		"available_paid": total, "available_free": nonPro,
	}
}

// Keep an unknown multiplier distinct from an explicit zero in both JSON and
// the precomputed labels. The panel filters on this same nullable number.
func modelCreditsValue(raw string) *float64 {
	s := strings.TrimSpace(strings.Trim(strings.ToLower(trimCreditSuffix(raw)), "x×"))
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	return &v
}

func modelPrice(view map[string]any) (value *float64, free, promoFree bool) {
	value, _ = view["creditsValue"].(*float64)
	free = view["freeTier"] == true || (value != nil && *value == 0)
	promos, _ := view["promotions"].([]map[string]any)
	for _, p := range promos {
		if f, ok := p["factor"].(float64); ok && f == 0 {
			promoFree = true
			break
		}
	}
	return
}

// modelView renders a ModelInfo into the panel's model-card shape.
func modelView(m core.ModelInfo) map[string]any {
	v := map[string]any{
		"id": m.ID, "name": m.Name, "description": m.Description,
		"descriptionZh": m.DescZh, "credits": m.Credits, "creditsValue": modelCreditsValue(m.Credits),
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
	if ui := modelUI(v); ui != nil {
		v["ui"] = ui
	}
	return v
}

// modelUI precomputes every presentation field the model centre / drawer used
// to derive in JS: access pill, credit/plan/promo/reasoning/tag texts, token
// formatting and capability badges. The frontend renders these verbatim.
func modelUI(v map[string]any) map[string]any {
	str := func(k string) string { s, _ := v[k].(string); return s }
	boolv := func(k string) bool { b, _ := v[k].(bool); return b }
	creditsValue, free, freePromo := modelPrice(v)
	promos, _ := v["promotions"].([]map[string]any)

	accessLabel, accessCls := "价格未知", "access-unknown"
	if boolv("proOnly") {
		accessLabel, accessCls = "Pro 专属", "access-pro"
	} else if freePromo {
		accessLabel, accessCls = "限时免费", "access-promo"
	} else if free {
		accessLabel, accessCls = "免费", "access-free"
	} else if creditsValue != nil {
		accessLabel, accessCls = "付费", "access-paid"
	}

	// credit text
	creditText := "按任务浮动"
	if freePromo {
		creditText = "限时免费"
	} else if free {
		creditText = "免费"
	} else if creditsValue != nil {
		base := trimCreditSuffix(str("credits"))
		creditText = base
		for _, p := range promos {
			if f, ok := p["factor"].(float64); ok && f > 0 && f < 1 {
				creditText = base + " → x" + formatTwo(*creditsValue*f)
				break
			}
		}
	}

	// promo labels (deduped)
	seen := map[string]bool{}
	promoLabels := make([]string, 0)
	for _, p := range promos {
		rawLabel, _ := p["label"].(string)
		label := promoLabelText(rawLabel)
		if label != "" && !seen[label] {
			seen[label] = true
			promoLabels = append(promoLabels, label)
		}
	}
	promoText := "—"
	if len(promoLabels) > 0 {
		promoText = strings.Join(promoLabels, " · ")
	}

	// reasoning text
	effortLabel := func(e string) string { return effortName(e) }
	efforts, _ := v["reasoningEfforts"].([]string)
	var reasoningText string
	if len(efforts) > 0 {
		parts := make([]string, 0, len(efforts))
		for _, e := range efforts {
			parts = append(parts, effortLabel(e))
		}
		reasoningText = strings.Join(parts, " / ")
		if de := str("defaultReasoningEffort"); de != "" {
			reasoningText += " · 默认" + effortLabel(de)
		}
	} else if boolv("supportsReasoning") {
		reasoningText = "默认"
	} else {
		reasoningText = "—"
	}

	// capability labels
	caps := make([]string, 0, 4)
	if boolv("supportsImages") {
		caps = append(caps, "图片")
	}
	if boolv("supportsToolCall") {
		caps = append(caps, "工具")
	}
	if boolv("supportsReasoning") {
		caps = append(caps, "推理")
	}
	if boolv("isDefault") {
		caps = append(caps, "默认")
	}

	maxInput := int64(0)
	if n, ok := v["maxInput"].(int); ok {
		maxInput = int64(n)
	}
	maxOutput := int64(0)
	if n, ok := v["maxOutput"].(int); ok {
		maxOutput = int64(n)
	}

	return map[string]any{
		"access_label":    accessLabel,
		"access_cls":      accessCls,
		"credit_text":     creditText,
		"promo_text":      promoText,
		"promo_labels":    promoLabels,
		"reasoning_text":  reasoningText,
		"capacity_text":   formatTokenCount(maxInput) + " / " + formatTokenCount(maxOutput),
		"max_input_text":  formatTokenCount(maxInput),
		"max_output_text": formatTokenCount(maxOutput),
		"capabilities":    caps,
	}
}

// trimCreditSuffix removes a trailing " credits?" (case-insensitive), mirroring
// the panel's original String(credits).replace(/\s*credits?$/i, "").
func trimCreditSuffix(s string) string {
	t := strings.TrimSpace(s)
	low := strings.ToLower(t)
	for _, suf := range []string{"credits", "credit"} {
		if strings.HasSuffix(low, suf) {
			t = strings.TrimSpace(t[:len(t)-len(suf)])
			low = strings.ToLower(t)
			break
		}
	}
	return t
}

func formatTwo(v float64) string {
	// two decimal places
	scaled := int64(v*100 + 0.5)
	if v < 0 {
		scaled = int64(v*100 - 0.5)
	}
	whole := scaled / 100
	frac := scaled % 100
	if frac < 0 {
		frac = -frac
	}
	return itoa64(whole) + "." + string([]byte{byte('0' + frac/10), byte('0' + frac%10)})
}

func itoa64(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func formatTokenCount(n int64) string {
	if n <= 0 {
		return "—"
	}
	if n >= 1000000 {
		if n%1000000 == 0 {
			return itoa64(n/1000000) + "M"
		}
		// one decimal
		v := float64(n) / 1000000
		return formatTwo1(v) + "M"
	}
	if n >= 1000 {
		return itoa64((n+500)/1000) + "K"
	}
	return itoa64(n)
}

func formatTwo1(v float64) string {
	scaled := int64(v*10 + 0.5)
	return itoa64(scaled/10) + "." + string([]byte{byte('0' + scaled%10)})
}

func promoLabelText(label string) string {
	switch label {
	case "Free now", "Limited-time free":
		return "限时免费"
	case "Night discount":
		return "夜间折扣"
	default:
		return strings.TrimSpace(label)
	}
}

func effortName(e string) string {
	switch e {
	case "low":
		return "低"
	case "medium":
		return "中"
	case "high":
		return "高"
	case "xhigh":
		return "超高"
	case "max":
		return "最高"
	default:
		return e
	}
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
	return renderRegionWithPlan(list, known, models, "", false)
}

func renderRegionWithPlan(list []any, known map[string]bool, models []core.ModelInfo, planName string, paid bool) []any {
	for _, m := range models {
		view := modelView(m)
		if vp := variantPair(m.ID, known); vp != nil {
			view["variant"] = vp
		}
		attachModelDisplayUI(view, planName, paid)
		list = append(list, view)
	}
	return list
}

// attachModelDisplayUI adds the realm-contextual display fields to a rendered
// model view's ui block: plan/权益 text, promo detail lines and tag labels.
func attachModelDisplayUI(view map[string]any, planName string, paid bool) {
	ui, _ := view["ui"].(map[string]any)
	if ui == nil {
		return
	}
	// plan / 权益 text (realm-contextual)
	basePlan := planName
	if basePlan == "" {
		basePlan = ""
	}
	if proOnly, _ := view["proOnly"].(bool); proOnly {
		if paid {
			ui["plan_text"] = basePlan + " · 可用"
		} else {
			ui["plan_text"] = basePlan + " · 需 Pro 套餐"
		}
	} else if vp, ok := view["variant"].(map[string]any); ok {
		if role, _ := vp["role"].(string); role == "paid" {
			ui["plan_text"] = basePlan + " · 付费版本"
		} else if role == "free" {
			ui["plan_text"] = basePlan + " · 免费版本"
		} else {
			ui["plan_text"] = basePlan + " · 可用"
		}
	} else {
		ui["plan_text"] = basePlan + " · 可用"
	}
	// variant text
	if vp, ok := view["variant"].(map[string]any); ok {
		role, _ := vp["role"].(string)
		other, _ := vp["other"].(string)
		id, _ := view["id"].(string)
		if role == "free" {
			ui["variant_text"] = id + "↔" + other
		} else {
			ui["variant_text"] = other + "↔" + id
		}
	} else {
		ui["variant_text"] = "—"
	}
	// promo details
	promos, _ := view["promotions"].([]map[string]any)
	details := make([]string, 0, len(promos))
	for _, promo := range promos {
		label, _ := promo["label"].(string)
		label = promoLabelText(label)
		if label == "" {
			label = "活动"
		}
		rate := ""
		if f, ok := promo["factor"].(float64); ok {
			if f == 0 {
				if !strings.Contains(label, "免费") {
					rate = "免费"
				}
			} else {
				rate = formatTwo1(f) + " 倍积分"
			}
		}
		period := ""
		if sched, ok := promo["schedule"].(map[string]any); ok {
			if vf, _ := sched["validFrom"].(string); vf != "" {
				vu, _ := sched["validUntil"].(string)
				period = "有效期 " + sliceDate(vf) + " 至 " + sliceDate(vu)
			} else if daily, ok := sched["daily"].([]any); ok && len(daily) > 0 {
				parts := make([]string, 0, len(daily))
				for _, raw := range daily {
					if slot, ok := raw.(map[string]any); ok {
						st, _ := slot["start"].(string)
						en, _ := slot["end"].(string)
						parts = append(parts, st+"–"+en)
					}
				}
				period = "每日 " + strings.Join(parts, "，")
			}
		}
		parts := make([]string, 0, 3)
		for _, part := range []string{label, rate, period} {
			if part != "" {
				parts = append(parts, part)
			}
		}
		details = append(details, strings.Join(parts, " · "))
	}
	if len(details) > 0 {
		ui["promo_details"] = details
	}
	// tag labels (from tags/labels arrays)
	tagMap := map[string]string{
		"craft":                  "创作",
		"enterprise:selfhost":    "企业自部署",
		"badge:Free now:#FF0000": "限时免费",
	}
	seen := map[string]bool{}
	tags := make([]string, 0)
	addTag := func(raw any) {
		s := ""
		switch t := raw.(type) {
		case string:
			s = t
		}
		if s == "" || seen[s] {
			return
		}
		seen[s] = true
		tags = append(tags, s)
	}
	if arr, ok := view["tags"].([]any); ok {
		for _, raw := range arr {
			if s, ok := raw.(string); ok {
				if lbl, ok := tagMap[s]; ok {
					addTag(lbl)
				}
			}
		}
	}
	if arr, ok := view["labels"].([]any); ok {
		for _, raw := range arr {
			if s, ok := raw.(string); ok {
				if lbl, ok := tagMap[s]; ok {
					addTag(lbl)
				}
			}
		}
	}
	ui["tag_labels"] = tags
}

func sliceDate(s string) string {
	if len(s) > 10 {
		return s[:10]
	}
	return s
}

// ---- model.static / model.for_auth ABI ----

// thinkingSupport mirrors pluginapi.ThinkingSupport (no json tags on the host
// side, so the default Go field names are the wire keys). Declaring it tells
// the CPA host the model supports thinking so its thinking pass (see
// internal/thinking in CLIProxyAPI) validates the caller's reasoning_effort /
// model-suffix level against this model instead of stripping it as
// "model does not support thinking".
type thinkingSupport struct {
	Min            int
	Max            int
	ZeroAllowed    bool
	DynamicAllowed bool
	DisableType    string
	Levels         []string
}

type modelInfo struct {
	ID                         string           `json:"ID"`
	Object                     string           `json:"Object"`
	Created                    int64            `json:"Created"`
	OwnedBy                    string           `json:"OwnedBy"`
	Type                       string           `json:"Type"`
	DisplayName                string           `json:"DisplayName"`
	Name                       string           `json:"Name"`
	Version                    string           `json:"Version"`
	Description                string           `json:"Description"`
	InputTokenLimit            int64            `json:"InputTokenLimit"`
	OutputTokenLimit           int64            `json:"OutputTokenLimit"`
	SupportedGenerationMethods []string         `json:"SupportedGenerationMethods"`
	ContextLength              int64            `json:"ContextLength"`
	MaxCompletionTokens        int64            `json:"MaxCompletionTokens"`
	SupportedParameters        []string         `json:"SupportedParameters"`
	Thinking                   *thinkingSupport `json:"Thinking,omitempty"`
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
			Thinking:                   thinkingSupportFor(m),
		})
	}
	return out
}

// thinkingSupportFor derives the host-facing thinking capability declaration
// from the upstream catalogue entry.
//
// The CPA host strips reasoning_effort / the model-suffix level from a request
// when the resolved model has no Thinking declaration ("model does not support
// thinking, stripping config" in internal/thinking/apply.go), so without this
// the caller's chosen effort never reaches the plugin.
//
// We deliberately advertise capability only (ZeroAllowed / DynamicAllowed) and
// leave Levels EMPTY. The host validates a caller's level strictly against
// Levels and fails the request when it is not listed (ValidateConfig:
// "level not supported") — but CPA clients send levels the upstream catalogue
// does not name (e.g. "xhigh" on a model with [low, high, max]). Each outlet's
// own effort pass (core/wb_cn, core/wb_intl, core/codearts modelparams) already
// implements the catalogue-aware snap/passthrough policy, so the host must not
// reject the request before it reaches the plugin.
//
//   - reasoning-capable (Reasoning true, or an effort menu/fixed effort):
//     declare Thinking{Levels: nil, ZeroAllowed, DynamicAllowed}
//   - otherwise: no declaration (host passthrough, as before)
func thinkingSupportFor(m core.ModelInfo) *thinkingSupport {
	zeroAllowed, dynamicAllowed := false, false
	for _, lvl := range m.ReasoningEfforts {
		switch strings.ToLower(strings.TrimSpace(lvl)) {
		case "none":
			zeroAllowed = true
		case "auto":
			dynamicAllowed = true
		}
	}
	if m.CanDisableThinking != nil && *m.CanDisableThinking {
		zeroAllowed = true
	}
	reasoningCapable := m.Reasoning || len(m.ReasoningEfforts) > 0 || m.FixedEffort != ""
	if !reasoningCapable {
		return nil
	}
	return &thinkingSupport{
		ZeroAllowed:    zeroAllowed,
		DynamicAllowed: dynamicAllowed,
	}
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
		Disabled     bool   `json:"Disabled"`
	}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &req)
	}
	prov := internal.ProviderForParse(firstNonEmptyLocal(req.Provider, req.AuthProvider), req.StorageJSON)
	if prov == "" {
		return shared.OK(modelResponse{})
	}
	if req.Disabled {
		return shared.OK(modelResponse{Provider: string(prov)})
	}
	acc, err := core.Dispatch(prov).ParseCredential(req.StorageJSON)
	if err != nil || acc == nil || acc.Fields["disabled"] == true {
		return shared.OK(modelResponse{Provider: string(prov)})
	}
	// Refresh an expiring short-lived credential before the catalogue read:
	// CodeArts signs /v1/model/builtin with its STS token, so a stale token
	// returned HTTP 401 and this endpoint answered with an empty model list.
	acc = internal.EnsureFreshCredentialByAccount(acc)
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
