package wb_intl

// modelparams_test.go: reasoning_effort handling on the INTL outlet.
//
// The 2026-12-10 INTL capture shows the client always sends an effort level and
// that "none" is reserved for title generation:
//
//	conversation       -> high (22) / max (65)
//	conversation_topic -> none (3)
//
// "none" is not listed in the catalogue's supportedEfforts; it is gated by
// reasoning.canDisableThinking instead, so it must never be rewritten.

import (
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
)

func intlTestCatalogue() []core.ModelInfo {
	return []core.ModelInfo{
		{ID: "deepseek-v4.1-flash", ReasoningEfforts: []string{"low", "high", "max"}, DefaultEffort: "high"},
		{ID: "fixed-model", FixedEffort: "medium"},
	}
}

func TestIntlEffortNonePassesThrough(t *testing.T) {
	body := map[string]any{"reasoning_effort": "none"}
	applyReasoningEffort(body, findModel(intlTestCatalogue(), "deepseek-v4.1-flash"))
	if body["reasoning_effort"] != "none" {
		t.Errorf("reasoning_effort = %v, want none (must not be promoted to the default)", body["reasoning_effort"])
	}
}

func TestIntlEffortSupportedLevelsKept(t *testing.T) {
	for _, lvl := range []string{"low", "high", "max"} {
		body := map[string]any{"reasoning_effort": lvl}
		applyReasoningEffort(body, findModel(intlTestCatalogue(), "deepseek-v4.1-flash"))
		if body["reasoning_effort"] != lvl {
			t.Errorf("caller chose %q, got %v", lvl, body["reasoning_effort"])
		}
	}
}

// An unsupported level snaps to the catalogue default rather than reaching the
// upstream unchanged.
func TestIntlEffortUnsupportedSnapsToDefault(t *testing.T) {
	body := map[string]any{"reasoning_effort": "bogus"}
	applyReasoningEffort(body, findModel(intlTestCatalogue(), "deepseek-v4.1-flash"))
	if body["reasoning_effort"] != "high" {
		t.Errorf("unsupported effort -> %v, want the default high", body["reasoning_effort"])
	}
}
