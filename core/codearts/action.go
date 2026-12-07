package codearts

import (
	"net/http"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
)

// ActionSpec builds a signed RequestSpec for an arbitrary CodeArts snap path
// (used by feature/activity for check-in: /v1/ops/delivery|claim|confirm).
// Exported so the activity feature can call signed CodeArts ops without a
// bespoke Core method per op.
func ActionSpec(acc *core.Account, method, path string, body []byte) (*engine.RequestSpec, error) {
	t, err := tokensOf(acc)
	if err != nil {
		return nil, err
	}
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	h.Set("Agent-Type", "PromptCenter")
	h.Set("X-Language", "zh-cn")
	return &engine.RequestSpec{
		Method:    method,
		URL:       snapHost + path,
		Headers:   h,
		Body:      body,
		ProxyURL:  acc.ProxyURL,
		BucketKey: "codearts|" + acc.UID,
		Signer:    signer(t),
	}, nil
}
