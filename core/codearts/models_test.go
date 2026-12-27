package codearts

import (
	"errors"
	"strings"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
)

func testAccount() *core.Account {
	return &core.Account{Provider: core.ProviderCodeArts, UID: "u1", Opaque: map[string]any{
		"access_key_id": "ak", "secret_access_key": "sk", "cloud_dragon_token": "st",
	}}
}

func TestCatalogueDiscoveryOnlyReadsBenefits(t *testing.T) {
	reads := 0
	do := func(spec *engine.RequestSpec) ([]byte, error) {
		if spec.Method != "GET" || strings.Contains(spec.URL, epBenefitClaim) {
			t.Fatalf("unexpected catalogue operation %s %s", spec.Method, spec.URL)
		}
		switch {
		case strings.Contains(spec.URL, epBenefitConfig):
			reads++
			return []byte(`{"result":{"models":[{"model_id":"gift"}]}}`), nil
		case strings.Contains(spec.URL, epModelBuiltin):
			return []byte(`{"builtinModels":[{"model_id":"unknown"},{"model_id":"zero","credit":[{"ratio_display":"0x"}]}]}`), nil
		default:
			return []byte(`{}`), nil
		}
	}
	for i := 0; i < 2; i++ {
		models, err := (Core{}).FetchModels(testAccount(), do)
		if err != nil || len(models) != 3 || models[0].Credits != "" || models[0].Benefit || models[1].Credits != "x0" || !models[2].Benefit {
			t.Fatalf("catalogue = %+v, err = %v", models, err)
		}
	}
	if reads != 2 {
		t.Fatalf("benefit config reads = %d, want 2", reads)
	}
}

// Every source failing must surface the real cause instead of returning
// (empty, nil) — the nil used to be rendered as "无法获取模型列表: nil" and let
// the caller cache an empty catalogue.
func TestFetchModelsReportsErrorWhenAllSourcesFail(t *testing.T) {
	do := func(*engine.RequestSpec) ([]byte, error) {
		return nil, errors.New("upstream HTTP 401")
	}
	models, err := (Core{}).FetchModels(testAccount(), do)
	if err == nil {
		t.Fatalf("want error when every source fails, got nil (models=%d)", len(models))
	}
	if !strings.Contains(err.Error(), "upstream HTTP 401") {
		t.Fatalf("error lost upstream cause: %v", err)
	}
	if len(models) != 0 {
		t.Fatalf("want no models, got %d", len(models))
	}
}

// One working source (builtin) must still produce a catalogue even when the
// agent-center and benefit sources fail — the merge stays best-effort.
func TestFetchModelsKeepsWorkingSource(t *testing.T) {
	do := func(spec *engine.RequestSpec) ([]byte, error) {
		if strings.Contains(spec.URL, epModelBuiltin) {
			return []byte(`{"builtinModels":[{"model_id":"m1","model_name":"M1","model_desc":"d","context_window":1000,"max_tokens":100}]}`), nil
		}
		return nil, errors.New("boom")
	}
	models, err := (Core{}).FetchModels(testAccount(), do)
	if err != nil {
		t.Fatalf("partial success must not error: %v", err)
	}
	if len(models) != 1 || models[0].ID != "m1" {
		t.Fatalf("want builtin model m1, got %+v", models)
	}
}
