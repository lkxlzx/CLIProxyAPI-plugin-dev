package wb_cn

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
)

// catalogue mirrors the two models exercised by the 2026-12-09 live capture.
func testCatalogue() []core.ModelInfo {
	return []core.ModelInfo{
		{
			ID: "deepseek-v4.1-flash", MaxOut: 393216,
			ReasoningEfforts: []string{"low", "high", "max"}, DefaultEffort: "high",
		},
		{
			// Shape (b): fixed effort, no menu. The upstream expects exactly this.
			ID: "kimi-k3-2", MaxOut: 32000, FixedEffort: "medium", DefaultEffort: "medium",
		},
		{
			ID: "no-effort-model", MaxOut: 8192,
			// no ReasoningEfforts: model exposes no effort menu
		},
	}
}

// The observable upstream values per model must track the catalogue.
func TestModelParamsTrackCatalogue(t *testing.T) {
	cases := []struct {
		model   string
		wantMax int
		wantEff string
	}{
		{"deepseek-v4.1-flash", 128000, "high"},
		{"kimi-k3-2", 32000, "medium"},
	}
	for _, c := range cases {
		// Caller asks for a large budget and a high effort.
		body := map[string]any{
			"model":            c.model,
			"messages":         []any{map[string]any{"role": "user", "content": "hi"}},
			"max_tokens":       128000,
			"reasoning_effort": "high",
		}
		applyModelParams(body, testCatalogue(), "ide")

		if got := body["max_tokens"]; got != c.wantMax {
			t.Errorf("[%s] max_tokens=%v want %d", c.model, got, c.wantMax)
		}
		if got := body["reasoning_effort"]; got != c.wantEff {
			t.Errorf("[%s] reasoning_effort=%v want %s", c.model, got, c.wantEff)
		}
	}
}

// A caller value the model accepts must survive unchanged: effort is tunable.
func TestReasoningEffortKeptWhenAccepted(t *testing.T) {
	for _, lvl := range []string{"low", "high", "max"} {
		body := map[string]any{"model": "deepseek-v4.1-flash", "reasoning_effort": lvl}
		applyReasoningEffort(body, findModel(testCatalogue(), "deepseek-v4.1-flash"))
		if body["reasoning_effort"] != lvl {
			t.Errorf("caller chose %q, got %v (must not be overwritten by the default)", lvl, body["reasoning_effort"])
		}
	}
}

// "none" disables thinking and is gated by reasoning.canDisableThinking, not by
// supportedEfforts, so it must survive verbatim instead of snapping to the
// default level. The CN capture sends "none" on every title-generation call.
func TestReasoningEffortNonePassesThrough(t *testing.T) {
	body := map[string]any{"model": "deepseek-v4.1-flash", "reasoning_effort": "none"}
	applyReasoningEffort(body, findModel(testCatalogue(), "deepseek-v4.1-flash"))
	if body["reasoning_effort"] != "none" {
		t.Errorf("reasoning_effort = %v, want none (must not be promoted to the default)", body["reasoning_effort"])
	}
}

// Fixed-effort models ignore the caller level and send their fixed value.
func TestFixedEffortModelIgnoresCaller(t *testing.T) {
	body := map[string]any{"model": "kimi-k3-2", "reasoning_effort": "high"}
	applyReasoningEffort(body, findModel(testCatalogue(), "kimi-k3-2"))
	if body["reasoning_effort"] != "medium" {
		t.Errorf("fixed-effort model -> %v, want medium", body["reasoning_effort"])
	}
}

// An unsupported level on a menu model snaps to the default, never reaches upstream.
func TestReasoningEffortSnapsUnsupported(t *testing.T) {
	cat := []core.ModelInfo{{
		ID: "menu-model", MaxOut: 4096,
		ReasoningEfforts: []string{"low", "high"}, DefaultEffort: "high",
	}}
	body := map[string]any{"model": "menu-model", "reasoning_effort": "extreme"}
	applyReasoningEffort(body, findModel(cat, "menu-model"))
	if body["reasoning_effort"] != "high" {
		t.Errorf("unsupported effort -> %v, want high", body["reasoning_effort"])
	}
}

// Models without an effort menu must not receive the header at all.
func TestReasoningEffortDroppedForModelWithoutMenu(t *testing.T) {
	body := map[string]any{"model": "no-effort-model", "reasoning_effort": "high"}
	applyReasoningEffort(body, findModel(testCatalogue(), "no-effort-model"))
	if _, has := body["reasoning_effort"]; has {
		t.Errorf("reasoning_effort should be dropped, got %v", body["reasoning_effort"])
	}
}

// Unknown models are passed through untouched: we cannot validate them.
func TestUnknownModelUntouched(t *testing.T) {
	body := map[string]any{"model": "custom-xyz", "max_tokens": 999999, "reasoning_effort": "extreme"}
	applyModelParams(body, testCatalogue(), "ide")
	if body["max_tokens"] != 999999 {
		t.Errorf("unknown model max_tokens changed to %v", body["max_tokens"])
	}
	if body["reasoning_effort"] != "extreme" {
		t.Errorf("unknown model effort changed to %v", body["reasoning_effort"])
	}
}

// Missing effort is seeded from the catalogue default.
func TestReasoningEffortSeededFromDefault(t *testing.T) {
	body := map[string]any{"model": "kimi-k3-2"}
	applyModelParams(body, testCatalogue(), "ide")
	if body["reasoning_effort"] != "medium" {
		t.Errorf("seeded effort=%v want medium", body["reasoning_effort"])
	}
}

// A nil catalogue must leave the body alone (plugin used without discovery).
func TestNilCatalogueNoop(t *testing.T) {
	body := map[string]any{"model": "kimi-k3-2", "max_tokens": 128000, "reasoning_effort": "high"}
	applyModelParams(body, nil, "ide")
	if body["max_tokens"] != 128000 || body["reasoning_effort"] != "high" {
		t.Errorf("nil catalogue modified body: %v", body)
	}
}

// max_completion_tokens is clamped through the same path.
func TestClampMaxCompletionTokens(t *testing.T) {
	body := map[string]any{"model": "kimi-k3-2", "max_completion_tokens": 128000}
	applyModelParams(body, testCatalogue(), "ide")
	if body["max_completion_tokens"] != 32000 {
		t.Errorf("max_completion_tokens=%v want 32000", body["max_completion_tokens"])
	}
}

// The full chat body builder applies the pass end to end.
func TestBuildChatBodyAppliesModelParams(t *testing.T) {
	payload := []byte(`{"model":"kimi-k3-2","messages":[{"role":"user","content":"hi"}],"max_tokens":128000,"reasoning_effort":"high"}`)
	m, _, err := buildChatBodyWithModels(payload, "kimi-k3-2", "ide", testCatalogue())
	if err != nil {
		t.Fatal(err)
	}
	if m["max_tokens"] != 32000 {
		t.Errorf("max_tokens=%v want 32000", m["max_tokens"])
	}
	if m["reasoning_effort"] != "medium" {
		t.Errorf("reasoning_effort=%v want medium", m["reasoning_effort"])
	}
}

// WorkBuddy (wb) must never have catalogue values injected: its captured body
// gets the same catalogue pass as the IDE (2026-12-10 capture supersedes the
// earlier 24-header sample).
func TestWBIdentityGetsCataloguePass(t *testing.T) {
	body := map[string]any{
		"model":      "deepseek-v4.1-flash",
		"max_tokens": 128000,
		"messages":   []any{map[string]any{"role": "user", "content": "hi"}},
	}
	applyModelParams(body, testCatalogue(), "workbuddy")
	if _, has := body["reasoning_effort"]; !has {
		t.Error("wb must receive a catalogue reasoning_effort")
	}
	if body["max_tokens"] != 128000 {
		t.Errorf("wb max_tokens must stay at the catalogue cap, got %v", body["max_tokens"])
	}

	// An effort the model does not support snaps to the catalogue default.
	body2 := map[string]any{"model": "kimi-k3-2", "reasoning_effort": "max"}
	applyModelParams(body2, testCatalogue(), "workbuddy")
	if body2["reasoning_effort"] != "medium" {
		t.Errorf("wb unsupported effort must snap to the catalogue, got %v", body2["reasoning_effort"])
	}
}

// The ide identity does get the catalogue pass.
func TestIDEIdentityGetsCataloguePass(t *testing.T) {
	body := map[string]any{"model": "kimi-k3-2", "max_tokens": 128000}
	applyModelParams(body, testCatalogue(), "ide")
	if body["max_tokens"] != 32000 {
		t.Errorf("ide max_tokens=%v want 32000", body["max_tokens"])
	}
}

// The IDE main path keeps the catalogue pass while topic calls omit the main
// parameter/tool envelope even when the caller supplied one.
func TestCNIDEParameterPurposeGate(t *testing.T) {
	for _, topic := range []bool{false, true} {
		t.Run(fmt.Sprintf("topic=%t", topic), func(t *testing.T) {
			messages := []any{cnMsg("system", "title or main"), cnMsg("user", "hello")}
			if topic {
				messages[1] = cnMsg("user", "<session>hello</session>")
			}
			payload := map[string]any{
				"messages": messages, "model": "kimi-k3-2",
				"verbosity": "high", "temperature": 0.75,
				"max_completion_tokens": 128000, "reasoning_effort": "none",
				"tools":       []any{map[string]any{"type": "function", "function": map[string]any{"name": "read"}}},
				"tool_choice": "auto", "parallel_tool_calls": true,
				"stream_options": map[string]any{"include_usage": false, "extension": true},
			}
			raw, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			body, _, purpose, err := buildChatBodyWithPurpose(raw, "kimi-k3-2", "ide", testCatalogue())
			if err != nil {
				t.Fatal(err)
			}
			wantPurpose := "conversation"
			if topic {
				wantPurpose = "conversation_topic"
			}
			if purpose != wantPurpose {
				t.Fatalf("purpose=%s want %s", purpose, wantPurpose)
			}
			if body["cache_retention"] != "long" || body["reasoning_summary"] != "auto" || body["stream"] != true {
				t.Error("IDE common cache/reasoning/stream parameters changed")
			}
			options, _ := body["stream_options"].(map[string]any)
			if options["include_usage"] != true || options["extension"] != true {
				t.Error("IDE must include usage and retain other stream options")
			}
			if topic {
				for _, key := range []string{"verbosity", "temperature", "max_tokens", "max_completion_tokens", "tools", "tool_choice", "parallel_tool_calls"} {
					if _, exists := body[key]; exists {
						t.Errorf("topic retained %s", key)
					}
				}
				if body["reasoning_effort"] != "none" {
					t.Error("topic reasoning effort was overwritten by catalogue")
				}
			} else {
				if body["max_tokens"] != 32000 || body["verbosity"] != "high" || body["temperature"] != 0.75 || body["tools"] == nil {
					t.Error("main lost its catalogue budget or caller parameter/tools")
				}
			}
		})
	}
}

func TestCNIDEPurposeControlsReachBodyHeadersAndHarness(t *testing.T) {
	acc := cnIDEAccount()
	p := cnIDEPayload(cnMsg("user", "title without session wrapper"))
	p["verbosity"], p["max_tokens"] = "high", 128000
	p["metadata"] = map[string]any{"codebuddy": map[string]any{"purpose": "conversation_topic"}}
	h, body := cnIDEChat(t, acc, t.Name(), p)
	if h.Get("X-Agent-Purpose") != "conversation_topic" || h.Get("X-Agent-Type") != "auxiliary" || h.Get("X-Root-Request-ID") != "" {
		t.Fatal("explicit purpose did not reach headers")
	}
	if _, exists := body["verbosity"]; exists {
		t.Error("explicit topic retained verbosity")
	}
	if _, exists := body["max_tokens"]; exists {
		t.Error("explicit topic retained max_tokens")
	}
	if _, exists := cnHarnessMeta(t, body)["stepIndex"]; exists {
		t.Error("explicit topic advanced main harness")
	}
	if _, exists := body["metadata"]; exists {
		t.Error("purpose control leaked upstream")
	}
}

// Session ids are UUIDv4 (version nibble 4, no time prefix); request ids are
// UUIDv7 (version nibble 7). Live capture: 158/160 conversation ids are v4.
func TestSessionIDIsV4(t *testing.T) {
	for i := 0; i < 20; i++ {
		id := wbUUIDv4()
		if len(id) != 36 || id[14] != '4' {
			t.Fatalf("conversation id %q is not UUIDv4 (want version nibble 4 at index 14)", id)
		}
		switch id[19] {
		case '8', '9', 'a', 'b':
		default:
			t.Fatalf("conversation id %q has bad variant nibble %q", id, id[19])
		}
	}
}

func TestMessageIDIsV7(t *testing.T) {
	for i := 0; i < 20; i++ {
		id := wbMessageID()
		if len(id) != 32 || id[12] != '7' {
			t.Fatalf("message id %q is not UUIDv7-derived (want '7' at index 12)", id)
		}
	}
}

// The trace id must be flat random hex, not a UUIDv7 derivative, and it is
// scoped per interaction: one interaction reuses its trace, consecutive
// interactions differ.
func TestTraceIDNotTimestamped(t *testing.T) {
	const conv = "00000000-0000-4000-8000-000000000000"
	prev := ""
	for i := 0; i < 20; i++ {
		reqID := fmt.Sprintf("req-%d", i)
		h := http.Header{}
		applyIDETrace(h, conv, reqID)
		tr := h.Get("X-Trace-ID")
		if len(tr) != 32 {
			t.Fatalf("trace id %q wrong length", tr)
		}

		// Same interaction must reuse the trace (per-interaction scope).
		h2 := http.Header{}
		applyIDETrace(h2, conv, reqID)
		if h2.Get("X-Trace-ID") != tr {
			t.Fatalf("trace not stable within interaction %s", reqID)
		}

		// A fresh interaction must get a different trace.
		if prev != "" && prev == tr {
			t.Fatalf("consecutive interactions share a trace: %s", tr)
		}
		prev = tr
	}
}
