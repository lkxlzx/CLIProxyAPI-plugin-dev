package wb_cn

// usage.go: the per-response accounting block the chat SSE carries. WorkBuddy
// extends the OpenAI usage object with `credit` (the credits this turn cost) and
// `quota` (remaining allowance; null on personal plans). Measured 2026-12-08:
//
//	conversation_topic (wb-lite)   credit 0      title generation is free
//	conversation (deepseek-v4.1-flash) credit 0.27
//
// The plugin already forwards `usage` verbatim to the host, so nothing is lost;
// this file adds a typed view so the panel can show cost per turn.

import (
	"encoding/json"
	"fmt"
)

// TokenUsage is the token half of the usage block.
type TokenUsage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// CacheUsage is the prompt-cache breakdown (present on every response).
type CacheUsage struct {
	PromptCacheHitTokens   int `json:"prompt_cache_hit_tokens"`
	PromptCacheMissTokens  int `json:"prompt_cache_miss_tokens"`
	CacheReadInputTokens   int `json:"cache_read_input_tokens"`
	CacheCreationTokens    int `json:"cache_creation_input_tokens"`
	PromptCacheWriteTokens int `json:"prompt_cache_write_tokens"`
	// PromptCachedTokens is usage.prompt_tokens_details.cached_tokens.
	PromptCachedTokens int `json:"prompt_cached_tokens"`
	// ReasoningTokens is completion_tokens_details.reasoning_tokens.
	ReasoningTokens int `json:"reasoning_tokens"`
}

// Usage is the full per-response accounting block.
type Usage struct {
	TokenUsage
	CacheUsage

	// Credit is what this turn cost, in credits. 0 for free calls (title
	// generation on wb-lite, and any zero-cost model).
	Credit float64 `json:"credit"`
	// Quota is the remaining allowance when the server reports it; nil on
	// personal plans (the panel falls back to /billing/meter/*).
	Quota *float64 `json:"quota"`
}

// IsFree reports whether this turn was not charged.
func (u Usage) IsFree() bool { return u.Credit == 0 }

// Describe renders a one-line summary for logs.
func (u Usage) Describe() string {
	cache := ""
	if u.PromptCacheHitTokens > 0 {
		cache = fmt.Sprintf(" (cache %d/%d)", u.PromptCacheHitTokens, u.PromptTokens)
	}
	return fmt.Sprintf("prompt=%d completion=%d%s credit=%.2f",
		u.PromptTokens, u.CompletionTokens, cache, u.Credit)
}

// rawUsage mirrors the wire shape, including the nested details objects the
// flat struct above flattens.
type rawUsage struct {
	PromptTokens     int      `json:"prompt_tokens"`
	CompletionTokens int      `json:"completion_tokens"`
	TotalTokens      int      `json:"total_tokens"`
	Credit           float64  `json:"credit"`
	Quota            *float64 `json:"quota"`

	PromptCacheHitTokens   int `json:"prompt_cache_hit_tokens"`
	PromptCacheMissTokens  int `json:"prompt_cache_miss_tokens"`
	CacheReadInputTokens   int `json:"cache_read_input_tokens"`
	CacheCreationTokens    int `json:"cache_creation_input_tokens"`
	PromptCacheWriteTokens int `json:"prompt_cache_write_tokens"`

	PromptTokensDetails struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
	CompletionTokensDetails struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
}

// ParseUsage decodes a usage object (either a bare usage block or a full chunk
// that embeds one under "usage").
func ParseUsage(raw []byte) (*Usage, error) {
	var probe struct {
		Usage json.RawMessage `json:"usage"`
	}
	if err := json.Unmarshal(raw, &probe); err == nil && len(probe.Usage) > 0 &&
		string(probe.Usage) != "null" {
		raw = probe.Usage
	}
	var r rawUsage
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("usage not JSON: %w", err)
	}
	return &Usage{
		TokenUsage: TokenUsage{
			PromptTokens: r.PromptTokens, CompletionTokens: r.CompletionTokens,
			TotalTokens: r.TotalTokens,
		},
		CacheUsage: CacheUsage{
			PromptCacheHitTokens:   r.PromptCacheHitTokens,
			PromptCacheMissTokens:  r.PromptCacheMissTokens,
			CacheReadInputTokens:   r.CacheReadInputTokens,
			CacheCreationTokens:    r.CacheCreationTokens,
			PromptCacheWriteTokens: r.PromptCacheWriteTokens,
			PromptCachedTokens:     r.PromptTokensDetails.CachedTokens,
			ReasoningTokens:        r.CompletionTokensDetails.ReasoningTokens,
		},
		Credit: r.Credit,
		Quota:  r.Quota,
	}, nil
}

// ExtractUsageFromSSE pulls the LAST non-null usage block out of an SSE body.
// WorkBuddy emits usage only on the terminal chunk (stream_options.include_usage
// is set by buildChatBody), so scanning for the last occurrence is correct.
func ExtractUsageFromSSE(body []byte) (*Usage, error) {
	var last []byte
	for _, line := range splitLines(body) {
		line = trimPrefixData(line)
		if len(line) == 0 {
			continue
		}
		var probe struct {
			Usage json.RawMessage `json:"usage"`
		}
		if json.Unmarshal(line, &probe) != nil {
			continue
		}
		if len(probe.Usage) > 0 && string(probe.Usage) != "null" {
			last = probe.Usage
		}
	}
	if last == nil {
		return nil, fmt.Errorf("no usage block in SSE body")
	}
	return ParseUsage(last)
}

// --- small helpers (avoid pulling in bufio/bytes just for this) ---

func splitLines(b []byte) [][]byte {
	var out [][]byte
	start := 0
	for i := 0; i < len(b); i++ {
		if b[i] == '\n' {
			out = append(out, b[start:i])
			start = i + 1
		}
	}
	if start < len(b) {
		out = append(out, b[start:])
	}
	return out
}

func trimPrefixData(b []byte) []byte {
	// strip trailing \r
	for len(b) > 0 && (b[len(b)-1] == '\r' || b[len(b)-1] == ' ') {
		b = b[:len(b)-1]
	}
	// strip leading spaces
	for len(b) > 0 && b[0] == ' ' {
		b = b[1:]
	}
	if len(b) >= 5 && string(b[:5]) == "data:" {
		b = b[5:]
		for len(b) > 0 && b[0] == ' ' {
			b = b[1:]
		}
	}
	return b
}
