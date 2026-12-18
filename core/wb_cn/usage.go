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
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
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

	// Optional wire values: pointers distinguish an absent field from explicit 0.
	// Thinking tokens are independent of completion_tokens_details.reasoning_tokens.
	CompletionThinkingTokens *int     `json:"completion_thinking_tokens,omitempty"`
	OriginalCredit           *float64 `json:"original_credit,omitempty"`
	// Preserve all detail fields (including unknown future fields) in their wire
	// shape, alongside the existing flat cached/reasoning convenience fields.
	PromptTokensDetails     json.RawMessage `json:"prompt_tokens_details,omitempty"`
	CompletionTokensDetails json.RawMessage `json:"completion_tokens_details,omitempty"`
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

	CompletionThinkingTokens *int            `json:"completion_thinking_tokens"`
	OriginalCredit           *float64        `json:"original_credit"`
	PromptTokensDetails      json.RawMessage `json:"prompt_tokens_details"`
	CompletionTokensDetails  json.RawMessage `json:"completion_tokens_details"`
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
	var promptDetails struct {
		CachedTokens int `json:"cached_tokens"`
	}
	var completionDetails struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	}
	if len(r.PromptTokensDetails) > 0 {
		if err := json.Unmarshal(r.PromptTokensDetails, &promptDetails); err != nil {
			return nil, fmt.Errorf("usage prompt details: %w", err)
		}
	}
	if len(r.CompletionTokensDetails) > 0 {
		if err := json.Unmarshal(r.CompletionTokensDetails, &completionDetails); err != nil {
			return nil, fmt.Errorf("usage completion details: %w", err)
		}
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
			PromptCachedTokens:     promptDetails.CachedTokens,
			ReasoningTokens:        completionDetails.ReasoningTokens,
		},
		Credit:                   r.Credit,
		Quota:                    r.Quota,
		CompletionThinkingTokens: r.CompletionThinkingTokens,
		OriginalCredit:           r.OriginalCredit,
		PromptTokensDetails:      r.PromptTokensDetails,
		CompletionTokensDetails:  r.CompletionTokensDetails,
	}, nil
}

// ExtractUsageFromSSE pulls the LAST non-null usage block out of an SSE body.
// WorkBuddy emits usage only on the terminal chunk (stream_options.include_usage
// is set by buildChatBody), so scanning for the last occurrence is correct.
func ExtractUsageFromSSE(body []byte) (*Usage, error) {
	var last []byte
	r := bufio.NewReader(bytes.NewReader(body))
	for {
		line, err := shared.SSEDecoder(r)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("usage SSE: %w", err)
		}
		if len(line) == 0 || shared.IsDonePayload(line) {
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
