package wb_intl

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// buildChatBody normalizes an OpenAI chat body for WorkBuddy. Returns body+convID.
func buildChatBody(payload []byte, model string) (map[string]any, string, error) {
	return buildChatBodyProduct(payload, model, prodWorkBuddy)
}

func buildChatBodyProduct(payload []byte, model, product string) (map[string]any, string, error) {
	return buildChatBodyWithModels(payload, model, product, nil)
}

// buildChatBodyWithModels is buildChatBodyProduct plus the discovered model
// catalogue, which drives per-model max_tokens / reasoning_effort validation.
func buildChatBodyWithModels(payload []byte, model, product string, models []core.ModelInfo) (map[string]any, string, error) {
	var in map[string]any
	if len(payload) > 0 {
		if err := json.Unmarshal(payload, &in); err != nil {
			return nil, "", fmt.Errorf("body must be JSON object: %w", err)
		}
	} else {
		in = map[string]any{}
	}
	msgs, _ := in["messages"].([]any)
	if len(msgs) == 0 {
		return nil, "", fmt.Errorf("messages empty")
	}
	// Anti-fingerprint pipeline (order matters): normalize roles, drop client
	// system prompts for WorkBuddy's neutral one, neutralize embedded
	// fingerprints, and coerce tool_choice to the accepted string form.
	normalizeChatRoles(in)
	applyDefaultWorkBuddySystemPrompt(in)
	sanitizeChatBodyObject(in)
	normalizeToolChoice(in)
	if strings.TrimSpace(model) == "" {
		model = shared.Str(in["model"])
	}
	if model == "" {
		model = "auto"
	}
	in["model"] = model
	in["stream"] = true
	if _, ok := in["stream_options"]; !ok {
		in["stream_options"] = map[string]any{"include_usage": true}
	}
	if mc, ok := in["max_completion_tokens"]; ok && mc != nil {
		if _, has := in["max_tokens"]; !has {
			in["max_tokens"] = mc
		}
		delete(in, "max_completion_tokens")
	}
	// case prodCLI is disabled (see identity.go); its body rule is kept for
	// reference and intentionally not applied.
	// if normalizeProduct(product) == prodCLI {
	// 	delete(in, "metadata")
	// 	delete(in, "conversation_id")
	// 	delete(in, "previous_response_id")
	// 	in["cache_retention"] = "long"
	// }
	// WorkBuddy desktop harness knobs. The 2026-12-10 INTL capture shows every
	// main-conversation request carrying these fixed values (87/87):
	//   cache_retention "long", reasoning_summary "auto",
	//   verbosity "high", temperature 1
	// Only fill when absent so a caller that already set them wins.
	if normalizeProduct(product) == prodWorkBuddy {
		if _, ok := in["cache_retention"]; !ok {
			in["cache_retention"] = "long"
		}
		if _, ok := in["reasoning_summary"]; !ok {
			in["reasoning_summary"] = "auto"
		}
		if _, ok := in["verbosity"]; !ok {
			in["verbosity"] = "high"
		}
		if _, ok := in["temperature"]; !ok {
			in["temperature"] = 1
		}
	}
	// Per-model parameter pass (IDE only; see modelparams.go).
	applyModelParams(in, models, product)
	convID := "conv-" + shared.RandomHex(12)
	return in, convID, nil
}

// parseBillingCredits parses /v2/billing/meter/get-user-resource.
func parseBillingCredits(raw []byte) (*core.CreditSnapshot, error) {
	var root struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			Response struct {
				Data struct {
					TotalCount  int              `json:"TotalCount"`
					TotalDosage float64          `json:"TotalDosage"`
					Accounts    []map[string]any `json:"Accounts"`
				} `json:"Data"`
			} `json:"Response"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, err
	}
	if root.Code != 0 {
		return nil, fmt.Errorf("billing code=%d msg=%s", root.Code, root.Msg)
	}
	// Updated = fetch time (UI "最近刷新/额度更新于"), NOT a package expiry.
	snap := &core.CreditSnapshot{Unit: "credit", Updated: shared.NowCSTString()}
	for _, a := range root.Data.Response.Data.Accounts {
		remain, used, size := packageCreditValues(a)
		snap.Remain += remain
		snap.Used += used
		snap.Size += size
		// Prefer the official display name (AccountAttributes.grantReason, e.g.
		// "成长计划奖励"), fall back to the technical PackageName. Prefer the
		// already-formatted CycleEndTime over raw ms timestamps. (mirrors wb_cn)
		name := firstNonEmpty(grantReason(a), shared.Str(a["PackageName"]), shared.Str(a["PackageCode"]), "积分包")
		cycleEnd := firstNonEmpty(shared.Str(a["CycleEndTime"]), shared.Str(a["DeductionEndTime"]), shared.Str(a["ExpiredTime"]))
		days := 0
		expired := false
		if exp, ok := parseCreditExpiry(cycleEnd); ok {
			// precise instant for `expired`; CALENDAR day distance for `days` (so a
			// same calendar date always shows the same "N 天后", regardless of hour).
			expired = time.Until(exp) < 0
			days = shared.CalendarDaysUntil(exp)
			cycleEnd = shared.FormatCST(exp, "2006-01-02 15:04:05")
		}
		snap.Packages = append(snap.Packages, core.CreditPackage{
			Name: name, Remain: remain, Used: used, Size: size, Days: days, CycleEnd: cycleEnd, Expired: expired,
		})
	}
	snap.Finalize()
	return snap, nil
}

func packageCreditValues(a map[string]any) (remain, used, size float64) {
	if shared.ToInt(a["CapacityType"]) == 4 {
		if det := firstSliceDetail(a); det != nil {
			size = preciseOr(det, "SlicePeriodCapacitySizePrecise", "SlicePeriodCapacitySize")
			remain = preciseOr(det, "SlicePeriodCapacityRemainPrecise", "SlicePeriodCapacityRemain")
			if size > remain {
				used = size - remain
			}
			if size > 0 || remain > 0 {
				return remain, used, size
			}
		}
	}
	// Prefer Cycle* series if any nonzero.
	cr := shared.ToFloat(a["CycleCapacityRemain"])
	cu := shared.ToFloat(a["CycleCapacityUsed"])
	cs := shared.ToFloat(a["CycleCapacitySize"])
	if p := shared.Str(a["CycleCapacityRemainPrecise"]); p != "" {
		cr = shared.ToFloat(p)
	}
	if p := shared.Str(a["CycleCapacityUsedPrecise"]); p != "" {
		cu = shared.ToFloat(p)
	}
	if p := shared.Str(a["CycleCapacitySizePrecise"]); p != "" {
		cs = shared.ToFloat(p)
	}
	if cr == 0 && cu == 0 && cs == 0 {
		cr = shared.ToFloat(a["CapacityRemain"])
		cu = shared.ToFloat(a["CapacityUsed"])
		cs = shared.ToFloat(a["CapacitySize"])
		if p := shared.Str(a["CapacityRemainPrecise"]); p != "" {
			cr = shared.ToFloat(p)
		}
		if p := shared.Str(a["CapacityUsedPrecise"]); p != "" {
			cu = shared.ToFloat(p)
		}
		if p := shared.Str(a["CapacitySizePrecise"]); p != "" {
			cs = shared.ToFloat(p)
		}
	}
	if cs <= 0 {
		cs = cr + cu
	}
	if cu == 0 && cs > cr {
		cu = cs - cr
	}
	return cr, cu, cs
}

func parseCreditExpiry(s string) (time.Time, bool) {
	t := strings.TrimSpace(s)
	if t == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02", "2006/01/02"} {
		if d, err := time.ParseInLocation(layout, t, shared.CSTLoc); err == nil {
			return d, true
		}
	}
	if d, err := time.Parse(time.RFC3339, t); err == nil {
		return d, true
	}
	// Bare timestamp: raw int ("1796216435") OR scientific-notation float that
	// shared.Str produced from a JSON number ("1.796216435e+12"). Parse as float
	// then split at 1e12 to decide ms vs s.
	if f, err := strconv.ParseFloat(t, 64); err == nil && f > 0 {
		n := int64(f)
		if n > 1_000_000_000_000 {
			return time.UnixMilli(n), true
		}
		return time.Unix(n, 0), true
	}
	return time.Time{}, false
}

// parseRemoteConfig parses /v3/config into a rich model list for the panel.
func parseRemoteConfig(raw []byte) ([]core.ModelInfo, error) {
	var root struct {
		Code int `json:"code"`
		Data struct {
			Agents []struct {
				Name   string   `json:"name"`
				Models []string `json:"models"`
			} `json:"agents"`
			Models     []map[string]any `json:"models"`
			ModelTiers []map[string]any `json:"modelTiers"`
			ModelPromo []map[string]any `json:"modelPromotions"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, err
	}
	ids := cliModelIDs(root.Data.Agents)
	byID := map[string]map[string]any{}
	for _, m := range root.Data.Models {
		if id := shared.Str(m["id"]); id != "" {
			byID[id] = m
		}
	}
	proOnly := proOnlyMap(root.Data.ModelTiers)
	var out []core.ModelInfo
	for _, id := range ids {
		m := byID[id]
		if m == nil {
			out = append(out, core.ModelInfo{ID: id, Name: id})
			continue
		}
		if shared.Truthy(m["disabled"]) {
			continue
		}
		mi := core.ModelInfo{
			ID:          id,
			Name:        firstNonEmpty(shared.Str(m["name"]), id),
			Description: firstNonEmpty(shared.Str(m["descriptionEn"]), shared.Str(m["descriptionZh"])),
			DescZh:      shared.Str(m["descriptionZh"]),
			ContextLen:  shared.ToInt(m["maxInputTokens"]),
			MaxOut:      shared.ToInt(m["maxOutputTokens"]),
			SupportsImg: shared.Truthy(m["supportsImages"]) && !shared.Truthy(m["disabledMultimodal"]),
			Reasoning:   shared.Truthy(m["supportsReasoning"]),
			ToolCall:    shared.Truthy(m["supportsToolCall"]),
			OnlyReason:  shared.Truthy(m["onlyReasoning"]),
			Credits:     shared.Str(m["credits"]),
			ProOnly:     proOnly[id],
			Vendor:      shared.Str(m["vendor"]),
		}
		// reasoning: real selectable levels come from supportedEfforts (e.g.
		// low/high/max). Older shapes only carry a single `effort` with no
		// supportedEfforts — those models expose no explicit level menu (the panel
		// shows a plain "默认"), so we leave ReasoningEfforts empty.
		if rm, ok := m["reasoning"].(map[string]any); ok {
			if effs := strSlice(rm["supportedEfforts"]); len(effs) > 0 {
				mi.ReasoningEfforts = effs
			}
			mi.DefaultEffort = firstNonEmpty(shared.Str(rm["defaultEffort"]), shared.Str(rm["effort"]))
			if canDisable, ok := rm["canDisableThinking"].(bool); ok {
				mi.CanDisableThinking = &canDisable
			}
		}
		// relatedModels → variant map.
		if rel, ok := m["relatedModels"].(map[string]any); ok && len(rel) > 0 {
			rm := map[string]string{}
			for k, v := range rel {
				rm[k] = shared.Str(v)
			}
			mi.RelatedModels = rm
		}
		mi.Promotions = core.PromotionsFor(id, root.Data.ModelPromo)
		out = append(out, mi)
	}
	return out, nil
}

// strSlice converts a JSON array ([]any) of strings into []string.
func strSlice(v any) []string {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, e := range arr {
		if s := shared.Str(e); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func cliModelIDs(agents []struct {
	Name   string   `json:"name"`
	Models []string `json:"models"`
}) []string {
	for _, ag := range agents {
		if ag.Name == "cli" && len(ag.Models) > 0 {
			return ag.Models
		}
	}
	for _, ag := range agents {
		if len(ag.Models) > 0 {
			return ag.Models
		}
	}
	return nil
}

// proOnlyMap builds the set of models that require a paid tier (excludes
// priority-only tiers). Mirrors V2 buildProOnlyMap.
func proOnlyMap(tiers []map[string]any) map[string]bool {
	out := map[string]bool{}
	for _, tier := range tiers {
		if en, ok := tier["enabled"].(bool); ok && !en {
			continue
		}
		if accessMode := shared.Str(tier["accessMode"]); strings.EqualFold(accessMode, "exclusive") {
			// exclusive is not priority-only; fall through
		} else if tierPriorityOnly(tier) {
			continue
		}
		ut := strings.ToLower(firstNonEmpty(shared.Str(tier["requiredUserType"]), shared.Str(tier["tier"])))
		if ut == "" || ut == "free" || ut == "personal_free_user" || ut == "personal-free-user" {
			continue
		}
		ids, _ := tier["modelIds"].([]any)
		if ids == nil {
			ids, _ = tier["model_ids"].([]any)
		}
		for _, mid := range ids {
			if s := shared.Str(mid); s != "" {
				out[s] = true
			}
		}
	}
	return out
}

func tierPriorityOnly(tier map[string]any) bool {
	badge := tier["badge"]
	var labels []string
	switch b := badge.(type) {
	case map[string]any:
		labels = []string{shared.Str(b["label"]), shared.Str(b["labelEn"])}
	case string:
		labels = []string{b}
	}
	for _, label := range labels {
		if strings.Contains(label, "订阅优先") {
			return true
		}
		switch strings.ToLower(strings.TrimSpace(label)) {
		case "priority", "subscription priority":
			return true
		}
	}
	return false
}

// syntheticDeviceToken builds a deterministic "v3:<seg0>#0#<seg2>" token from a
// seed (format-matched placeholder for the Turing Shield token).
func syntheticDeviceToken(seed string) string {
	expand := func(label string, n int) []byte {
		out := make([]byte, 0, n)
		var counter uint32
		for len(out) < n {
			h := sha256.New()
			h.Write([]byte("workbuddy-device-token|"))
			h.Write([]byte(label))
			h.Write([]byte("|"))
			h.Write([]byte(seed))
			h.Write([]byte{byte(counter), byte(counter >> 8), byte(counter >> 16), byte(counter >> 24)})
			out = append(out, h.Sum(nil)...)
			counter++
		}
		return out[:n]
	}
	seg0 := base64.StdEncoding.EncodeToString(expand("seg0", 500))
	seg2 := base64.StdEncoding.EncodeToString(expand("seg2", 354))
	return "v3:" + seg0 + "#0#" + seg2
}

// grantReason reads the official display reason from AccountAttributes (WB labels
// credit packages by grantReason, e.g. "成长计划奖励").
func grantReason(a map[string]any) string {
	if attrs, ok := a["AccountAttributes"].([]any); ok {
		for _, it := range attrs {
			m, ok := it.(map[string]any)
			if !ok {
				continue
			}
			if strings.EqualFold(shared.Str(m["Key"]), "grantReason") {
				return shared.Str(m["Value"])
			}
		}
	}
	return ""
}
