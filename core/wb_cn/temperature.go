package wb_cn

// temperature.go: CN's per-model sampling temperature, parsed from the live
// /v3/config catalogue.
//
// The WorkBuddy desktop client does not hardcode a temperature: it echoes the
// value the catalogue declares for the selected model. The 2026-12-10 CN
// capture (cap/wb/http-20261210.jsonl, 170 parseable bodies) shows:
//
//	deepseek-v4.1-flash -> temperature 1     (113/113)
//	hy4flash-free       -> temperature 0.9   (55/55)
//	wb-lite (topic)     -> no temperature at all (2/2)
//
// and the config entries agree:
//
//	{"id":"hy4flash-free","name":"Hy4 flash","temperature":0.9}
//	{"id":"deepseek-v4.1-flash","name":"DeepSeek-V4.1-Flash","temperature":1}
//
// This is CN-only state. INTL has a separate catalogue and its own rule, so the
// two outlets must not share a table or a ModelInfo field.

import (
	"strings"
	"sync"
)

// cnTemperature is one catalogue entry's declared temperature. Set is false when
// the model entry carries no temperature, in which case the client omits the
// field entirely rather than guessing a default.
type cnTemperature struct {
	Value              float64
	Set                bool
	CanDisableThinking *bool
}

var (
	cnTemperatureMu sync.RWMutex
	// cnModelTemperatures is filled by parseRemoteConfig and read when building
	// a chat body. Keyed by model id.
	cnModelTemperatures = map[string]cnTemperature{}
)

// cnTemperatureFor returns the catalogue temperature for a model id. ok=false
// means the catalogue has no value for it (unknown model, or an entry that
// declares none) and the caller must leave the body untouched.
func cnTemperatureFor(model string) (float64, bool) {
	cnTemperatureMu.RLock()
	defer cnTemperatureMu.RUnlock()
	t, ok := cnModelTemperatures[strings.TrimSpace(model)]
	if !ok || !t.Set {
		return 0, false
	}
	return t.Value, true
}

func cnCanDisableThinking(model string) (bool, bool) {
	cnTemperatureMu.RLock()
	defer cnTemperatureMu.RUnlock()
	t, ok := cnModelTemperatures[strings.TrimSpace(model)]
	if !ok || t.CanDisableThinking == nil {
		return false, false
	}
	return *t.CanDisableThinking, true
}

// applyCNTemperature fills body.temperature from the catalogue. A caller that
// already set the field keeps its value; a model with no declared temperature
// gets none (matching the captured wb-lite behaviour).
func applyCNTemperature(body map[string]any, model string) {
	if _, exists := body["temperature"]; exists {
		return
	}
	if v, ok := cnTemperatureFor(model); ok {
		body["temperature"] = v
	}
}
