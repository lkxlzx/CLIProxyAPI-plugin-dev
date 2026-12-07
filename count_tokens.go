package main

// count_tokens.go: executor.count_tokens — real prompt-token estimate (V3 #18),
// no longer a hardcoded 0 stub. Reuses the language-aware input estimator from
// feature/schedule so quota admission and count_tokens agree.

import (
	"encoding/json"
	"strconv"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/feature/schedule"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

func handleExecutorCountTokens(raw []byte) ([]byte, error) {
	var req executorRequest
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &req)
	}
	body := req.Payload
	if len(body) == 0 {
		body = req.OriginalRequest
	}
	input := schedule.EstimateInputTokens(body)
	return shared.OK(executorResponse{Payload: []byte(`{"input_tokens":` + strconv.FormatInt(input, 10) + `}`)})
}
