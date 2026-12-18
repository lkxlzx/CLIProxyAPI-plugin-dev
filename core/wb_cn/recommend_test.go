package wb_cn

// recommend_test.go: pins the homepage recommendation endpoints and parsers to
// the live shapes captured 2026-12-08.

import (
	"strings"
	"testing"
)

func TestRecommendSpecs(t *testing.T) {
	acc := caAcc()
	for _, tc := range []struct {
		name   string
		suffix string
		mk     func() (string, string, error)
	}{
		{"scenes", "/api/v1/artifact-recommend/v1/home/scenes", func() (string, string, error) {
			s, err := (Core{}).RecommendScenesSpec(acc)
			if err != nil {
				return "", "", err
			}
			return s.Method, s.URL, nil
		}},
		{"queries", "/api/v1/artifact-recommend/v1/home/queries?mode=working&lang=zh", func() (string, string, error) {
			s, err := (Core{}).RecommendQueriesSpec(acc)
			if err != nil {
				return "", "", err
			}
			return s.Method, s.URL, nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, u, err := tc.mk()
			if err != nil {
				t.Fatalf("spec: %v", err)
			}
			if m != "GET" {
				t.Errorf("method = %s, want GET", m)
			}
			if !strings.HasPrefix(u, "https://www.workbuddy.cn"+tc.suffix) {
				t.Errorf("url = %s, want prefix %s", u, tc.suffix)
			}
		})
	}
}

func TestParseRecommendScenes(t *testing.T) {
	raw := `{"code":0,"data":{"scenes":[
		{"id":47,"name":"创作文档","mode":"working","isTop":false,
		 "plugins":[{"id":0,"name":"workbuddy-docx","marketplaceName":"workbuddy-builtin"}],
		 "prompts":["写一封邮件","写一份周报"]}]}}`
	scenes, err := ParseRecommendScenes([]byte(raw))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(scenes) != 1 {
		t.Fatalf("scenes = %d, want 1", len(scenes))
	}
	s := scenes[0]
	if s.ID != 47 || s.Name != "创作文档" || s.Mode != "working" {
		t.Errorf("scene = %+v", s)
	}
	if len(s.Plugins) != 1 || s.Plugins[0].Name != "workbuddy-docx" {
		t.Errorf("plugins = %+v", s.Plugins)
	}
	if len(s.Prompts) != 2 {
		t.Errorf("prompts = %d, want 2", len(s.Prompts))
	}
}

func TestParseRecommendQueries(t *testing.T) {
	raw := `{"code":0,"data":{"source":"recall","model":"beh_2026-12-04-r3",
		"items":[{"id":"q877","source":"generated-rank",
		          "zh":{"title":"梳理热点","prompt":"请检索..."},
		          "en":{"title":"Trace coverage","prompt":"Search..."}}]}}`
	q, err := ParseRecommendQueries([]byte(raw))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if q.Source != "recall" || !strings.HasPrefix(q.Model, "beh_") {
		t.Errorf("provenance = %+v", q)
	}
	if len(q.Items) != 1 {
		t.Fatalf("items = %d, want 1", len(q.Items))
	}
	if q.Items[0].ID != "q877" || q.Items[0].Zh.Title != "梳理热点" {
		t.Errorf("item = %+v", q.Items[0])
	}
	if q.Items[0].En.Prompt == "" {
		t.Error("english prompt missing")
	}
}

// TestParseRecommendToleratesMissingCode covers builds that omit `code`.
func TestParseRecommendToleratesMissingCode(t *testing.T) {
	if _, err := ParseRecommendScenes([]byte(`{"data":{"scenes":[]}}`)); err != nil {
		t.Errorf("missing code should be tolerated: %v", err)
	}
	if _, err := ParseRecommendQueries([]byte(`{"data":{"items":[]}}`)); err != nil {
		t.Errorf("missing code should be tolerated: %v", err)
	}
	// Non-zero code must error.
	if _, err := ParseRecommendScenes([]byte(`{"code":100001}`)); err == nil {
		t.Error("non-zero code must error")
	}
}
