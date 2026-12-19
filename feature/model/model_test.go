package model

import (
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
)

func TestModelUICreditTextTrimsSuffix(t *testing.T) {
	m := core.ModelInfo{ID: "m1", Name: "M1", Credits: "1.00 credits"}
	view := modelView(m)
	ui, _ := view["ui"].(map[string]any)
	if ui == nil {
		t.Fatal("missing ui block")
	}
	if ui["credit_text"] != "1.00" {
		t.Errorf("credit_text = %q want 1.00", ui["credit_text"])
	}
	// Promo discount case: 2 → x1.00
	half := 0.5
	m2 := core.ModelInfo{ID: "m2", Credits: "2x", Promotions: []core.ModelPromotion{{Label: "Night discount", Factor: &half}}}
	ui2, _ := modelView(m2)["ui"].(map[string]any)
	if ui2["credit_text"] != "2x → x1.00" {
		t.Errorf("discounted credit_text = %q want 2x → x1.00", ui2["credit_text"])
	}
}

func TestRealmCountsAvailable(t *testing.T) {
	half := 0.0
	v := []any{
		modelView(core.ModelInfo{ID: "a", Credits: "1x", ProOnly: true}),
		modelView(core.ModelInfo{ID: "b", Credits: "0x"}),
		modelView(core.ModelInfo{ID: "c", Credits: "2x", Promotions: []core.ModelPromotion{{Factor: &half}}}),
	}
	c := realmCounts(v)
	if c["total"] != 3 {
		t.Fatalf("total = %v", c["total"])
	}
	if c["pro"] != 1 {
		t.Errorf("pro = %v want 1", c["pro"])
	}
	if c["free"] != 2 {
		t.Errorf("free = %v want 2", c["free"])
	}
	if c["available_free"] != 2 {
		t.Errorf("available_free = %v want 2", c["available_free"])
	}
}

func TestThinkingSupportForCatalogue(t *testing.T) {
	// Reasoning-capable models get a capability-only Thinking declaration
	// (Levels intentionally empty: the host must not reject a caller level that
	// is absent from the upstream supportedEfforts list — the outlets'
	// modelparams pass owns that validation).
	menu := core.ModelInfo{Reasoning: true, ReasoningEfforts: []string{"low", "high", "max"}, DefaultEffort: "high"}
	ts := thinkingSupportFor(menu)
	if ts == nil {
		t.Fatal("menu model: want Thinking declaration")
	}
	if len(ts.Levels) != 0 {
		t.Errorf("levels must stay empty, got %v", ts.Levels)
	}
	if ts.ZeroAllowed || ts.DynamicAllowed {
		t.Errorf("flags = %+v, want both false", ts)
	}

	withNoneAuto := core.ModelInfo{Reasoning: true, ReasoningEfforts: []string{"none", "auto", "high"}}
	ts = thinkingSupportFor(withNoneAuto)
	if ts == nil || !ts.ZeroAllowed || !ts.DynamicAllowed {
		t.Fatalf("none/auto split = %+v", ts)
	}

	fixed := core.ModelInfo{Reasoning: true, FixedEffort: "medium"}
	ts = thinkingSupportFor(fixed)
	if ts == nil {
		t.Fatal("fixed effort model: want Thinking declaration")
	}

	plain := core.ModelInfo{Reasoning: true}
	if ts := thinkingSupportFor(plain); ts == nil {
		t.Fatal("reasoning model without menu: want Thinking declaration")
	}

	// Non-reasoning model: no declaration (host passthrough, as before).
	if ts := thinkingSupportFor(core.ModelInfo{}); ts != nil {
		t.Fatalf("non-reasoning got %+v, want nil", ts)
	}

	// canDisableThinking drives ZeroAllowed so the host accepts effort "none".
	no := false
	ts = thinkingSupportFor(core.ModelInfo{Reasoning: true, ReasoningEfforts: []string{"high"}, CanDisableThinking: &no})
	if ts == nil || ts.ZeroAllowed {
		t.Fatalf("canDisableThinking=false should not allow zero: %+v", ts)
	}
	yes := true
	ts = thinkingSupportFor(core.ModelInfo{Reasoning: true, ReasoningEfforts: []string{"high"}, CanDisableThinking: &yes})
	if ts == nil || !ts.ZeroAllowed {
		t.Fatalf("canDisableThinking=true should allow zero: %+v", ts)
	}
}

func TestToModelInfosCarriesThinking(t *testing.T) {
	ms := toModelInfos("workbuddy-cn", []core.ModelInfo{
		{ID: "deepseek-v4.1-flash", Name: "DS", Reasoning: true, ReasoningEfforts: []string{"low", "high", "max"}, DefaultEffort: "high"},
		{ID: "plain", Name: "Plain"},
	})
	if ms[0].Thinking == nil || len(ms[0].Thinking.Levels) != 0 {
		t.Fatalf("model.for_auth lost thinking support: %+v", ms[0].Thinking)
	}
	if ms[1].Thinking != nil {
		t.Errorf("non-reasoning model declared thinking: %+v", ms[1].Thinking)
	}
}
