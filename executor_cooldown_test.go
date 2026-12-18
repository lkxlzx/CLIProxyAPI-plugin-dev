package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/feature/cooldown"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// A stream error frame carrying an upstream cooldown hint must record the
// per-(auth, model) cooldown so the executor precheck blocks subsequent
// requests for that same model on that account (and fails over to another
// account) without contacting upstream.
func TestStreamErrorRecordsPerModelCooldown(t *testing.T) {
	cooldown.ClearAll()
	defer cooldown.ClearAll()

	resetAt := time.Now().Add(45 * time.Second).Unix()
	body := `{"code":6004,"msg":"您的使用量已超出频率限制，将在 2026-12-19 09:10:06 UTC+8 重置","resetAt":` + itoaInt(resetAt) + `,"extra":{"resetAt":` + itoaInt(resetAt) + `}}`

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: "+body+"\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()

	out, err := runStream("", &engine.RequestSpec{Method: http.MethodGet, URL: server.URL, Stream: true, Decoder: shared.SSEDecoder}, "auth-cool", "deepseek-v4.1-flash")
	if err != nil {
		t.Fatal(err)
	}
	var env shared.Envelope
	if err := json.Unmarshal(out, &env); err != nil || env.OK || env.Error == nil {
		t.Fatalf("want error envelope, got %s", out)
	}

	now := shared.NowCST()
	active, rem, entry := cooldown.Check("auth-cool", "deepseek-v4.1-flash", now)
	if !active || rem <= 0 {
		t.Fatalf("cooldown not recorded for (auth-cool, deepseek-v4.1-flash): active=%v rem=%v", active, rem)
	}
	if entry.Category != cooldown.CategoryRateLimitReset {
		t.Errorf("category = %q", entry.Category)
	}
	// Per-model: the same account's other model is unaffected.
	if active, _, _ := cooldown.Check("auth-cool", "glm-5.3", now); active {
		t.Fatal("other model on same account must not be cooled")
	}
	// Another account using the same model is unaffected.
	if active, _, _ := cooldown.Check("auth-other", "deepseek-v4.1-flash", now); active {
		t.Fatal("other account must not be cooled")
	}
}

// A 14003 retry_after body must yield now+retry_after (not an invented value).
func TestMapQuotaStatusUsesUpstreamRetryAfter(t *testing.T) {
	start := time.Now()
	body := []byte(`{"code":14003,"msg":"too many requests","retry_policy":{"retry":true,"retry_after":30}}`)
	st, ra, _ := mapQuotaStatus(429, body)
	if st != 429 {
		t.Fatalf("status = %d", st)
	}
	if ra < 29 || ra > 31 {
		t.Fatalf("retryAfter = %d, want ~30 (now elapsed %v)", ra, time.Since(start))
	}
	// 6004 with resetAt 45s in the future.
	resetAt := time.Now().Add(45 * time.Second).Unix()
	body2 := []byte(`{"code":6004,"msg":"usage exceeds frequency limit","resetAt":` + itoaInt(resetAt) + `}`)
	st2, ra2, _ := mapQuotaStatus(429, body2)
	if st2 != 429 || ra2 < 43 || ra2 > 46 {
		t.Fatalf("6004 mapped=(%d,%d), want 429/~45", st2, ra2)
	}
	// No time hint -> no retryAfter (never invented).
	if _, ra3, _ := mapQuotaStatus(429, []byte(`{"error":"rate limited"}`)); ra3 != 0 {
		t.Fatalf("retryAfter without hint = %d, want 0", ra3)
	}
}

func itoaInt(n int64) string {
	if n == 0 {
		return "0"
	}
	var buf [24]byte
	i := len(buf)
	neg := n < 0
	if neg {
		n = -n
	}
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// recordUpstreamCooldown must mark only when the upstream supplied an explicit
// time hint; a client-shape 400 or plain 429 must not cool the model.
func TestRecordUpstreamCooldownOnlyWithTimeHint(t *testing.T) {
	cooldown.ClearAll()
	defer cooldown.ClearAll()

	recordUpstreamCooldown("a1", "m1", 400, []byte(`{"msg":"request param is invalid"}`))
	if active, _, _ := cooldown.Check("a1", "m1", shared.NowCST()); active {
		t.Fatal("client-shape 400 must not cooldown")
	}
	recordUpstreamCooldown("a1", "m1", 429, []byte(`{"error":"rate limited"}`))
	if active, _, _ := cooldown.Check("a1", "m1", shared.NowCST()); active {
		t.Fatal("plain 429 without time hint must not cooldown")
	}
	recordUpstreamCooldown("a1", "m1", 500, []byte(`{"code":10000,"msg":"invoke model error","retry_policy":{"retry":true,"retry_after":12}}`))
	active, rem, entry := cooldown.Check("a1", "m1", shared.NowCST())
	if !active || rem <= 0 || entry.Category != cooldown.CategoryServerError {
		t.Fatalf("10000 with retry_after should cooldown: %v %v %+v", active, rem, entry)
	}
}
