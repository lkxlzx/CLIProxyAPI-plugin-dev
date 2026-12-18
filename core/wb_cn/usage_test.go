package wb_cn

// usage_test.go: fixtures are the real usage blocks captured 2026-12-08.

import (
	"bytes"
	"encoding/json"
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

func TestUsageOptionalWireFields(t *testing.T) {
	for _, tc := range []struct {
		name, fields string
		present      bool
		thinking     int
		credit       float64
	}{
		{"missing", ``, false, 0, 0},
		{"explicit zero", `,"completion_thinking_tokens":0,"original_credit":0`, true, 0, 0},
		{"independent nonzero", `,"completion_thinking_tokens":7,"original_credit":1.23456789`, true, 7, 1.23456789},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wire := `{"prompt_tokens":20,"completion_tokens":8,"credit":0.25,"completion_tokens_details":{"reasoning_tokens":3}` + tc.fields + `}`
			for _, input := range []string{wire, `{"usage":` + wire + `}`} {
				u, err := ParseUsage([]byte(input))
				if err != nil {
					t.Fatal(err)
				}
				if (u.CompletionThinkingTokens != nil) != tc.present || (u.OriginalCredit != nil) != tc.present {
					t.Fatalf("presence lost: %+v", u)
				}
				if tc.present && (*u.CompletionThinkingTokens != tc.thinking || *u.OriginalCredit != tc.credit) {
					t.Fatalf("values lost: %+v", u)
				}
				if u.ReasoningTokens != 3 || u.Credit != 0.25 {
					t.Fatalf("flat fields changed: %+v", u)
				}
				encoded, err := json.Marshal(u)
				if err != nil {
					t.Fatal(err)
				}
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(encoded, &fields); err != nil {
					t.Fatal(err)
				}
				for _, key := range []string{"completion_thinking_tokens", "original_credit"} {
					if _, ok := fields[key]; ok != tc.present {
						t.Fatalf("%s marshal presence=%v want %v", key, ok, tc.present)
					}
				}
			}
		})
	}
}

func TestUsageNestedDetailsRawFidelity(t *testing.T) {
	prompt := `{ "cached_tokens": 11, "accepted_prediction_tokens": 2, "rejected_prediction_tokens": 4, "audio_tokens": 5, "reasoning_tokens": 6, "future": {"precise":9007199254740993,"nil":null} }`
	completion := `{ "reasoning_tokens": 3, "cached_tokens": 7, "accepted_prediction_tokens": 8, "rejected_prediction_tokens": 9, "audio_tokens": 10, "future": [true, "kept"] }`
	wire := `{"prompt_cache_hit_tokens":12,"prompt_cache_miss_tokens":13,"cache_read_input_tokens":14,"cache_creation_input_tokens":15,"prompt_cache_write_tokens":16,"prompt_tokens_details":` + prompt + `,"completion_tokens_details":` + completion + `}`
	u, err := ParseUsage([]byte(wire))
	if err != nil {
		t.Fatal(err)
	}
	if string(u.PromptTokensDetails) != prompt || string(u.CompletionTokensDetails) != completion {
		t.Fatal("raw nested JSON changed")
	}
	if u.PromptCachedTokens != 11 || u.ReasoningTokens != 3 || u.PromptCacheHitTokens != 12 || u.PromptCacheMissTokens != 13 || u.CacheReadInputTokens != 14 || u.CacheCreationTokens != 15 || u.PromptCacheWriteTokens != 16 {
		t.Fatalf("flat compatibility lost: %+v", u)
	}
	out, err := json.Marshal(u)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(out, &fields); err != nil {
		t.Fatal(err)
	}
	for key, expected := range map[string]string{"prompt_tokens_details": prompt, "completion_tokens_details": completion} {
		var compact bytes.Buffer
		if err := json.Compact(&compact, []byte(expected)); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(fields[key], compact.Bytes()) {
			t.Fatalf("%s round trip lost fields: %s", key, fields[key])
		}
	}
}

func TestUsageDetailPresence(t *testing.T) {
	for _, value := range []string{"", "null", "{}"} {
		wire := `{}`
		if value != "" {
			wire = `{"prompt_tokens_details":` + value + `,"completion_tokens_details":` + value + `}`
		}
		u, err := ParseUsage([]byte(wire))
		if err != nil {
			t.Fatal(err)
		}
		if string(u.PromptTokensDetails) != value || string(u.CompletionTokensDetails) != value {
			t.Fatalf("details presence lost for %q", value)
		}
	}
}

func TestExtractUsageMultilineLast(t *testing.T) {
	body := ": ping\r\nevent: message\r\ndata: {\"usage\":{\"credit\":9}}\r\n\r\n" +
		"data: {\"choices\":[],\r\ndata: \"usage\":{\"credit\":0,\"original_credit\":0,\r\ndata: \"completion_thinking_tokens\":0,\"prompt_tokens_details\":{\"cached_tokens\":17,\"future\":true}}}\r\n\r\n" +
		"data: {\"usage\":null}\n\ndata: [DONE]\n\n"
	u, err := ExtractUsageFromSSE([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if u.Credit != 0 || u.OriginalCredit == nil || *u.OriginalCredit != 0 || u.CompletionThinkingTokens == nil || *u.CompletionThinkingTokens != 0 || u.PromptCachedTokens != 17 || !bytes.Contains(u.PromptTokensDetails, []byte(`"future":true`)) {
		t.Fatalf("last multiline usage lost: %+v", u)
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
