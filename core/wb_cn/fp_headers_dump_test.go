package wb_cn

// fp_headers_dump_test.go: dumps the exact on-wire header set so it can be
// eyeballed against a live capture. Run with -v to see the table.

import (
	"sort"
	"strings"
	"testing"

	"github.com/lkxlzx/workbuddy-plugin/v3/core"
)

func TestDumpChatHeaders(t *testing.T) {
	acc := &core.Account{
		Provider: core.ProviderWBCN,
		UID:      "u-1",
		Domain:   "www.workbuddy.cn",
		Opaque:   map[string]any{"accessToken": "eyJhbGciOi.test"},
	}
	tk, _ := tokensOf(acc)
	h := chatHeaders(acc, tk, core.Identity{}, "deepseek-v4.1-flash", "")

	keys := make([]string, 0, len(h))
	for k := range h {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	t.Logf("=== 实际发出 %d 个头 ===", len(keys))
	for _, k := range keys {
		v := h.Get(k)
		if k == "X-Device-Token" && len(v) > 40 {
			v = v[:32] + "…(" + itoa(len(v)) + ")"
		}
		t.Logf("  %-28s %s", strings.ToLower(k), v)
	}

	// Reference set captured 2026-12-07 from WorkBuddy 5.12.3 (lowercased).
	reference := []string{
		"accept", "authorization", "b3", "content-type", "traceparent",
		"user-agent", "x-agent-intent", "x-agent-purpose", "x-agent-runtime",
		"x-b3-parentspanid", "x-b3-sampled", "x-b3-spanid", "x-b3-traceid",
		"x-client-platform", "x-client-product", "x-client-version",
		"x-conversation-id", "x-conversation-message-id",
		"x-conversation-request-id", "x-device-token", "x-domain",
		"x-ide-name", "x-ide-type", "x-ide-version", "x-private-data",
		"x-product", "x-request-id", "x-trace-id", "x-user-id",
	}
	got := map[string]bool{}
	for k := range h {
		got[strings.ToLower(k)] = true
	}

	var missing, extra []string
	for _, r := range reference {
		if !got[r] {
			missing = append(missing, r)
		}
	}
	refSet := map[string]bool{}
	for _, r := range reference {
		refSet[r] = true
	}
	for k := range got {
		if !refSet[k] {
			extra = append(extra, k)
		}
	}

	if len(missing) > 0 {
		t.Errorf("缺少官方头: %v", missing)
	}
	if len(extra) > 0 {
		t.Errorf("多出官方不发的头: %v", extra)
	}
	t.Logf("参考集 %d 个，实发 %d 个", len(reference), len(keys))
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
