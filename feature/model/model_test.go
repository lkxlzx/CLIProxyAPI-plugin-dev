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
