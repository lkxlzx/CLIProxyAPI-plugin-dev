package wb_cn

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
	// Backwards-compatible default (workbuddy desktop).
	return buildChatBodyProduct(payload, model, prodWorkBuddy)
}

func buildChatBodyProduct(payload []byte, model, product string) (map[string]any, string, error) {
	return buildChatBodyWithModels(payload, model, product, nil)
}

// buildChatBodyWithModels is buildChatBodyProduct plus the discovered model
// catalogue, which drives per-model max_tokens / reasoning_effort validation.
func buildChatBodyWithModels(payload []byte, model, product string, models []core.ModelInfo) (map[string]any, string, error) {
	body, convID, _, err := buildChatBodyWithPurpose(payload, model, product, models)
	return body, convID, err
}

// buildChatBodyWithPurpose decides IDE purpose once, before parameter injection,
// and returns that decision to the header and harness lifecycle.
func buildChatBodyWithPurpose(payload []byte, model, product string, models []core.ModelInfo) (map[string]any, string, string, error) {
	var in map[string]any
	if len(payload) > 0 {
		if err := json.Unmarshal(payload, &in); err != nil {
			return nil, "", "", fmt.Errorf("body must be JSON object: %w", err)
		}
	} else {
		in = map[string]any{}
	}
	msgs, _ := in["messages"].([]any)
	if len(msgs) == 0 {
		return nil, "", "", fmt.Errorf("messages empty")
	}
	// Anti-fingerprint pipeline (order matters): normalize roles, drop client
	// system prompts for WorkBuddy's neutral one, neutralize embedded
	// fingerprints, and coerce tool_choice to the accepted string form.
	normalizeChatRoles(in)
	applyDefaultWorkBuddySystemPrompt(in)
	sanitizeChatBodyObject(in)
	normalizeToolChoice(in)
	purpose := ""
	if normalizeProduct(product) == prodIDE {
		purpose = idePurpose(in)
	}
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
	// CLI product drops OpenAI-response fields and opts into long cache retention
	// (matches the official CLI request contract).
	if normalizeProduct(product) == prodCLI {
		delete(in, "metadata")
		delete(in, "conversation_id")
		delete(in, "previous_response_id")
		in["cache_retention"] = "long"
	}
	// IDE product: the harness always sends these knobs on model traffic.
	// Live capture 2026-12-08 shows cache_retention / reasoning_summary /
	// verbosity present on every main-conversation request.
	if normalizeProduct(product) == prodIDE {
		if _, ok := in["cache_retention"]; !ok {
			in["cache_retention"] = "long"
		}
		if _, ok := in["reasoning_summary"]; !ok {
			in["reasoning_summary"] = "auto"
		}
		options, _ := in["stream_options"].(map[string]any)
		if options == nil {
			options = map[string]any{}
		}
		options["include_usage"] = true
		in["stream_options"] = options
		if purpose != "conversation_topic" {
			if _, ok := in["verbosity"]; !ok {
				in["verbosity"] = "high"
			}
			applyCNTemperature(in, model)
		}
	}
	// WorkBuddy desktop: the same three knobs are on every main-conversation
	// request in the 2026-12-10 capture (cache_retention 170/170,
	// reasoning_summary 170/170, verbosity 168/170 — the two misses are the
	// wb-lite title calls, which are handled by the purpose check below).
	if normalizeProduct(product) == prodWorkBuddy {
		topic := strings.EqualFold(wbDesktopPurpose(model), "conversation_topic")
		if _, ok := in["cache_retention"]; !ok {
			in["cache_retention"] = "long"
		}
		if _, ok := in["reasoning_summary"]; !ok {
			in["reasoning_summary"] = "auto"
		}
		// The title call omits verbosity and temperature entirely.
		if !topic {
			if _, ok := in["verbosity"]; !ok {
				in["verbosity"] = "high"
			}
			applyCNTemperature(in, model)
		}
	}
	// Per-model parameter pass: clamp max_tokens and validate reasoning_effort
	// against the resolved catalogue (see modelparams.go).
	applyModelParamsForPurpose(in, models, product, purpose)
	// Official client uses a dashed UUIDv7 for X-Conversation-ID; reuse the
	// caller-provided conversation_id when present so a session stays stable.
	convID := ""
	if s, ok := in["conversation_id"].(string); ok {
		convID = strings.TrimSpace(s)
	}
	if convID == "" {
		// A NEW conversation gets a UUIDv7: the captured client stamps the
		// creation time into it (01a25937-6259-7ad9-… decoded to 13:12:11.609,
		// the same second as the request). Older sessions keep whatever v4 id
		// they were created with, but anything this plugin starts is fresh.
		convID = wbUUIDv7()
	}
	return in, convID, purpose, nil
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
	// Updated = the moment THIS data was fetched from upstream (the UI shows it
	// as "最近刷新 / 额度更新于"). It is NOT a package expiry date (which lives
	// per-package in CreditPackage.CycleEnd). Using cycleEnd here left the field
	// blank whenever the expiry couldn't be parsed, and mislabelled it otherwise.
	snap := &core.CreditSnapshot{Unit: "credit", Updated: shared.NowCSTString()}
	for _, a := range root.Data.Response.Data.Accounts {
		remain, used, size := packageCreditValues(a)
		snap.Remain += remain
		snap.Used += used
		snap.Size += size
		// Official WB display name lives in AccountAttributes[].grantReason
		// ("成长计划奖励" / "Buddy 加油站签到" / ...); PackageName is a generic
		// technical name. Prefer the official reason, fall back to PackageName.
		name := firstNonEmpty(grantReason(a), shared.Str(a["PackageName"]), shared.Str(a["PackageCode"]), "积分包")
		// CycleEndTime is already a "YYYY-MM-DD HH:mm:ss" string; prefer it over the
		// raw ms timestamps (DeductionEndTime/ExpiredTime).
		cycleEnd := firstNonEmpty(shared.Str(a["CycleEndTime"]), shared.Str(a["DeductionEndTime"]), shared.Str(a["ExpiredTime"]))
		days := 0
		expired := false
		if exp, ok := parseCreditExpiry(cycleEnd); ok {
			// `expired` is the precise instant (already past); `days` is the CALENDAR
			// day distance so 12-05 shows "1 天后" whether it expires at 07:21 or
			// 19:40 today — a raw hours/24 split made same-date packages disagree.
			expired = time.Until(exp) < 0
			days = shared.CalendarDaysUntil(exp)
			// Normalize a raw unix timestamp into a readable date for the UI
			// (otherwise the panel shows "1.7962e+12").
			cycleEnd = shared.FormatCST(exp, "2006-01-02 15:04:05")
		}
		snap.Packages = append(snap.Packages, core.CreditPackage{
			Name: name, Remain: remain, Used: used, Size: size, Days: days, CycleEnd: cycleEnd, Expired: expired,
			CycleStart: pkgCycleStart(a, cycleEnd), TotalDays: pkgTotalDays(a, cycleEnd),
			GrantSource: grantSourceOf(a),
		})
	}
	snap.Finalize()
	return snap, nil
}

// pkgCycleStart returns the package's period start, normalized for display.
// Empty when upstream did not send CycleStartTime.
func pkgCycleStart(a map[string]any, _ string) string {
	start := shared.Str(a["CycleStartTime"])
	if exp, ok := parseCreditExpiry(start); ok {
		return shared.FormatCST(exp, "2006-01-02 15:04:05")
	}
	return ""
}

// pkgTotalDays is the full period length (start→end). 0 when either bound is
// missing, so the panel can fall back to showing only the expiry date.
func pkgTotalDays(a map[string]any, cycleEnd string) int {
	startExp, ok := parseCreditExpiry(shared.Str(a["CycleStartTime"]))
	if !ok {
		return 0
	}
	endExp, ok := parseCreditExpiry(cycleEnd)
	if !ok {
		return 0
	}
	n := int(endExp.Sub(startExp).Hours()/24 + 0.5)
	if n <= 0 {
		return 0
	}
	return n
}

func packageCreditValues(a map[string]any) (remain, used, size float64) {
	// CapacityType==4 ("slice") resources carry their numbers in a different
	// place. The official client (resolveResourceCapacity) reads
	// SlicePeriodUsageDetails[0] first, then falls back to the same Cycle* /
	// Capacity* series as everything else. Slice packages are REAL spendable
	// credits — dropping them made accounts whose only package is a slice show
	// an empty detail list.
	if shared.ToInt(a["CapacityType"]) == creditCapacitySlice {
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
		// No slice detail: fall through to the generic series below.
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

// firstSliceDetail returns SlicePeriodUsageDetails[0] when present.
func firstSliceDetail(a map[string]any) map[string]any {
	raw, ok := a["SlicePeriodUsageDetails"].([]any)
	if !ok || len(raw) == 0 {
		return nil
	}
	m, _ := raw[0].(map[string]any)
	return m
}

// preciseOr reads a *Precise string field, falling back to the numeric one.
func preciseOr(m map[string]any, preciseKey, plainKey string) float64 {
	if p := shared.Str(m[preciseKey]); p != "" {
		return shared.ToFloat(p)
	}
	return shared.ToFloat(m[plainKey])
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
	// Upstream DeductionEndTime/ExpiredTime are unix timestamps (often ms) that
	// shared.Str rendered as a JSON number, e.g. "1.796216435e+12". Parse as float
	// (handles both "1796216435" and "1.7962e+12"), split at 1e12 for ms vs s.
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
	if root.Code != 0 {
		return nil, fmt.Errorf("config code=%d", root.Code)
	}
	ids := cliModelIDs(root.Data.Agents)
	byID := map[string]map[string]any{}
	temperatures := map[string]cnTemperature{}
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
		// CN keeps its own per-model temperature map: the catalogue declares the
		// sampling temperature the desktop client echoes on model traffic
		// (capture: hy4flash-free 0.9, deepseek-v4.1-flash 1, wb-lite none).
		// This is CN-only state — INTL has its own catalogue and its own rule.
		if raw, ok := m["temperature"]; ok && raw != nil {
			temperatures[id] = cnTemperature{Value: shared.ToFloat(raw), Set: true}
		}
		// reasoning has two shapes:
		//   a) selectable menu  {supportedEfforts:[...], defaultEffort:"high"}
		//      -> DefaultEffort is only the initial pick; the user may choose any
		//         supported level, so a caller value must NOT be overwritten.
		//   b) fixed effort     {effort:"medium"}
		//      -> no menu; the upstream expects exactly this value.
		if rm, ok := m["reasoning"].(map[string]any); ok {
			if canDisable, ok := rm["canDisableThinking"].(bool); ok {
				entry := temperatures[id]
				entry.CanDisableThinking = &canDisable
				temperatures[id] = entry
				mi.CanDisableThinking = &canDisable
			}
			effs := strSlice(rm["supportedEfforts"])
			if len(effs) > 0 {
				mi.ReasoningEfforts = effs
				mi.DefaultEffort = firstNonEmpty(shared.Str(rm["defaultEffort"]), effs[0])
			} else if fixed := shared.Str(rm["effort"]); fixed != "" {
				mi.FixedEffort = fixed
				mi.DefaultEffort = fixed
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
	cnTemperatureMu.Lock()
	cnModelTemperatures = temperatures
	cnTemperatureMu.Unlock()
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

// grantReason reads the official display reason from AccountAttributes
// (WB labels credit packages by grantReason, e.g. "成长计划奖励").
func grantReason(a map[string]any) string {
	return accountAttr(a, "grantReason")
}

// grantSourceOf returns the structured grant origin (AccountAttributes key
// "grantSource"). Observed values: daily_checkin, growth_travel,
// growth_task_Sequential_Tasks_2, lottery_draw.
func grantSourceOf(a map[string]any) string {
	return accountAttr(a, "grantSource")
}

// accountAttr reads one AccountAttributes entry by key (case-insensitive).
func accountAttr(a map[string]any, key string) string {
	attrs, ok := a["AccountAttributes"].([]any)
	if !ok {
		return ""
	}
	for _, it := range attrs {
		m, ok := it.(map[string]any)
		if !ok {
			continue
		}
		if strings.EqualFold(shared.Str(m["Key"]), key) {
			return shared.Str(m["Value"])
		}
	}
	return ""
}

// IsWelfareGrantSource reports whether a grantSource denotes a welfare reward
// (check-in / growth task / travel / lottery) rather than a purchased or
// plan-included package. Used to total "已获取福利积分" from the package list —
// the authoritative breakdown — instead of the plugin's local accumulator,
// which resets on a new machine.
func IsWelfareGrantSource(src string) bool {
	s := strings.ToLower(strings.TrimSpace(src))
	if s == "" {
		return false
	}
	switch {
	case s == "daily_checkin",
		s == "daily_active_reward",
		s == "growth_travel",
		s == "lottery_draw",
		strings.HasPrefix(s, "growth_task"):
		return true
	}
	return false
}
