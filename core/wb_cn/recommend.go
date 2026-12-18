package wb_cn

// recommend.go: homepage recommendation surface the desktop client fetches for
// the "for you" panel (verified live 2026-12-08, personal account).
//
//	GET /api/v1/artifact-recommend/v1/home/scenes    scenario templates
//	GET /api/v1/artifact-recommend/v1/home/queries   suggested prompts
//
// Unlike the rest of the client API these answer with {code, data} (no `msg`)
// and `code` may be absent on some builds, so the parser accepts both.

import (
	"encoding/json"
	"fmt"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
)

const (
	recommendScenesPath  = "/api/v1/artifact-recommend/v1/home/scenes"
	recommendQueriesPath = "/api/v1/artifact-recommend/v1/home/queries"
)

// RecommendScene is one homepage scenario template.
type RecommendScene struct {
	ID      int           `json:"id"`
	Name    string        `json:"name"`
	Mode    string        `json:"mode,omitempty"`
	IsTop   bool          `json:"isTop,omitempty"`
	Plugins []ScenePlugin `json:"plugins,omitempty"`
	Prompts []string      `json:"prompts,omitempty"`
}

// ScenePlugin is a plugin binding inside a scene.
type ScenePlugin struct {
	ID              int    `json:"id"`
	Name            string `json:"name"`
	MarketplaceName string `json:"marketplaceName,omitempty"`
}

// RecommendQuery is one suggested prompt (bilingual).
type RecommendQuery struct {
	ID     string   `json:"id"`
	Source string   `json:"source,omitempty"`
	Zh     TextPair `json:"zh"`
	En     TextPair `json:"en"`
}

// TextPair is a {title,prompt} pair.
type TextPair struct {
	Title  string `json:"title"`
	Prompt string `json:"prompt"`
}

// RecommendQueries is the queries payload with its provenance.
type RecommendQueries struct {
	Source string           `json:"source,omitempty"`
	Model  string           `json:"model,omitempty"`
	Items  []RecommendQuery `json:"items"`
}

// RecommendScenesSpec fetches the homepage scenario templates.
func (Core) RecommendScenesSpec(acc *core.Account) (*engine.RequestSpec, error) {
	return recommendSpec(acc, recommendScenesPath)
}

// RecommendQueriesSpec fetches the suggested prompts.
func (Core) RecommendQueriesSpec(acc *core.Account) (*engine.RequestSpec, error) {
	return recommendSpec(acc, recommendQueriesPath)
}

func recommendSpec(acc *core.Account, path string) (*engine.RequestSpec, error) {
	t, err := tokensOf(acc)
	if err != nil {
		return nil, err
	}
	h := billingHeaders(acc, t)
	h.Set("X-IDE-Type", "WorkBuddy")
	h.Set("X-IDE-Name", "WorkBuddy")
	h.Set("X-IDE-Version", desktopVersionCN())
	if dept := departmentInfo(acc); dept != "" && normalizeProduct(t.Product) != prodWorkBuddy {
		h.Set("X-Department-Info", dept)
	}
	if normalizeProduct(t.Product) == prodWorkBuddy {
		h = wbDesktopRecommendHeaders(acc, t)
		if path == recommendQueriesPath {
			path += "?mode=working&lang=zh"
		} else if path == recommendScenesPath {
			path += "?target=local&locale=zh-CN&client=desktop&version=" + desktopVersionCN()
		}
	}
	return &engine.RequestSpec{
		Method: "GET", URL: chatBaseURL + path, Headers: h,
		ProxyURL: acc.ProxyURL, BucketKey: growthBucketKey(acc),
	}, nil
}

// ParseRecommendScenes decodes the scenes payload.
func ParseRecommendScenes(raw []byte) ([]RecommendScene, error) {
	var root struct {
		Code *int `json:"code"`
		Data struct {
			Scenes []RecommendScene `json:"scenes"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, fmt.Errorf("recommend scenes not JSON: %w", err)
	}
	if root.Code != nil && *root.Code != 0 {
		return nil, fmt.Errorf("recommend scenes code=%d", *root.Code)
	}
	return root.Data.Scenes, nil
}

// ParseRecommendQueries decodes the suggested-prompt payload.
func ParseRecommendQueries(raw []byte) (*RecommendQueries, error) {
	var root struct {
		Code *int             `json:"code"`
		Data RecommendQueries `json:"data"`
	}
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, fmt.Errorf("recommend queries not JSON: %w", err)
	}
	if root.Code != nil && *root.Code != 0 {
		return nil, fmt.Errorf("recommend queries code=%d", *root.Code)
	}
	return &root.Data, nil
}
