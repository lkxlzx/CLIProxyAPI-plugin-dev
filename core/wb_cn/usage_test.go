package wb_cn

// usage_test.go: fixtures are the real usage blocks captured 2026-12-08.

import (
	"testing"
)

// Free title-generation call (wb-lite): credit 0, cache-heavy prompt.
const usageFreeTitle = `{"prompt_tokens":558,"completion_tokens":14,"total_tokens":572,"completion_tokens_details":{"accepted_prediction_tokens":0,"audio_tokens":0,"reasoning_tokens":0,"rejected_prediction_tokens":0,"cached_tokens":0},"prompt_tokens_details":{"accepted_prediction_tokens":0,"audio_tokens":0,"reasoning_tokens":0,"rejected_prediction_tokens":0,"cached_tokens":551},"prompt_cache_hit_tokens":551,"prompt_cache_miss_tokens":7,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"prompt_cache_write_tokens":0,"completion_thinking_tokens":0,"credit":0,"cached_tokens":0,"quota":null}`

// Billed conversation call (deepseek-v4.1-flash): credit 0.27.
const usageBilled = `{"prompt_tokens":139467,"completion_tokens":108,"total_tokens":139575,"completion_tokens_details":{"reasoning_tokens":1,"cached_tokens":0},"prompt_tokens_details":{"reasoning_tokens":0,"cached_tokens":134656},"prompt_cache_hit_tokens":134656,"prompt_cache_miss_tokens":4811,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"prompt_cache_write_tokens":0,"completion_thinking_tokens":1,"credit":0.27,"cached_tokens":0,"quota":null}`

func TestParseUsageBilled(t *testing.T) {
	u, err := ParseUsage([]byte(usageBilled))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if u.Credit != 0.27 {
		t.Errorf("credit = %v, want 0.27", u.Credit)
	}
	if u.IsFree() {
		t.Error("billed turn must not report free")
	}
	if u.PromptTokens != 139467 || u.CompletionTokens != 108 || u.TotalTokens != 139575 {
		t.Errorf("tokens = %+v", u.TokenUsage)
	}
	if u.PromptCacheHitTokens != 134656 || u.PromptCacheMissTokens != 4811 {
		t.Errorf("cache = %+v", u.CacheUsage)
	}
	if u.PromptCachedTokens != 134656 {
		t.Errorf("prompt_tokens_details.cached_tokens = %d, want 134656", u.PromptCachedTokens)
	}
	if u.ReasoningTokens != 1 {
		t.Errorf("reasoning_tokens = %d, want 1", u.ReasoningTokens)
	}
	if u.Quota != nil {
		t.Errorf("quota = %v, want nil on personal plan", *u.Quota)
	}
}

func TestParseUsageFreeTitle(t *testing.T) {
	u, err := ParseUsage([]byte(usageFreeTitle))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if !u.IsFree() {
		t.Error("wb-lite title generation must be free")
	}
	if u.PromptTokens != 558 || u.PromptCacheHitTokens != 551 {
		t.Errorf("tokens = %+v", u)
	}
}

// TestParseUsageFromChunk covers a full SSE chunk that embeds usage.
func TestParseUsageFromChunk(t *testing.T) {
	chunk := `{"id":"x","model":"deepseek-v4.1-flash","choices":[],"usage":` + usageBilled + `}`
	u, err := ParseUsage([]byte(chunk))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if u.Credit != 0.27 {
		t.Errorf("credit from chunk = %v", u.Credit)
	}
}

// TestExtractUsageFromSSE picks the terminal usage out of a stream body.
func TestExtractUsageFromSSE(t *testing.T) {
	body := "data: {\"id\":\"a\",\"choices\":[{\"delta\":{\"content\":\"你\"}}],\"usage\":null}\n\n" +
		"data: {\"id\":\"a\",\"choices\":[{\"delta\":{\"content\":\"好\"}}],\"usage\":null}\n\n" +
		"data: {\"id\":\"a\",\"choices\":[],\"usage\":" + usageBilled + "}\n\n" +
		"data: [DONE]\n\n"
	u, err := ExtractUsageFromSSE([]byte(body))
	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	if u.Credit != 0.27 || u.PromptTokens != 139467 {
		t.Errorf("usage = %+v", u)
	}
}

func TestExtractUsageFromSSENone(t *testing.T) {
	body := "data: {\"id\":\"a\",\"choices\":[],\"usage\":null}\n\ndata: [DONE]\n\n"
	if _, err := ExtractUsageFromSSE([]byte(body)); err == nil {
		t.Error("expected an error when no usage block exists")
	}
}

func TestUsageDescribe(t *testing.T) {
	u, _ := ParseUsage([]byte(usageBilled))
	d := u.Describe()
	if d == "" {
		t.Fatal("describe empty")
	}
	// Must mention credit and the cache ratio.
	if !contains(d, "credit=0.27") || !contains(d, "cache 134656/139467") {
		t.Errorf("describe = %q", d)
	}
}
