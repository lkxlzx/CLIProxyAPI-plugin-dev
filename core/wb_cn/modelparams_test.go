package wb_cn

import (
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
		model    string
		wantMax  int
		wantEff  string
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
// carries no reasoning_effort and no catalogue-derived max_tokens.
func TestWBIdentityNotRewritten(t *testing.T) {
	body := map[string]any{
		"model":      "deepseek-v4.1-flash",
		"max_tokens": 128000,
		"messages":   []any{map[string]any{"role": "user", "content": "hi"}},
	}
	applyModelParams(body, testCatalogue(), "workbuddy")
	if _, has := body["reasoning_effort"]; has {
		t.Errorf("wb must not receive reasoning_effort, got %v", body["reasoning_effort"])
	}
	if body["max_tokens"] != 128000 {
		t.Errorf("wb max_tokens must be untouched, got %v", body["max_tokens"])
	}

	// Caller-supplied effort also survives untouched for wb (no validation).
	body2 := map[string]any{"model": "kimi-k3-2", "reasoning_effort": "max"}
	applyModelParams(body2, testCatalogue(), "workbuddy")
	if body2["reasoning_effort"] != "max" {
		t.Errorf("wb caller effort must pass through, got %v", body2["reasoning_effort"])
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
