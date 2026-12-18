package cooldown

import (
	"strings"
	"testing"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

func cstNow() time.Time { return shared.NowCST() }

func TestParseCode10000RetryAfter(t *testing.T) {
	body := []byte(`{"code":10000,"msg":"invoke model error","requestId":"r","retry_policy":{"retry":true,"retry_after":10},"extError":{"code":"internal_server_error","message":"internal server error","param":"","type":"server_error","StatusCode":0,"Request":null,"Response":null},"displayMsg":{"zh":"模型繁忙"}}`)
	now := cstNow()
	p := Parse(500, body, "deepseek-v4.1-flash", now)
	if p.Category != CategoryServerError {
		t.Fatalf("category = %q", p.Category)
	}
	if !p.UntilSet {
		t.Fatal("expected UntilSet")
	}
	if got := p.Until.Sub(now); got != 10*time.Second {
		t.Fatalf("until-now = %v, want 10s", got)
	}
	if p.Model != "deepseek-v4.1-flash" || p.Code != "10000" {
		t.Errorf("model/code = %q/%q", p.Model, p.Code)
	}
}

func TestParseCode14003RetryAfter(t *testing.T) {
	body := []byte(`{"code":14003,"msg":"too many requests","requestId":"r","retry_policy":{"retry":true,"retry_after":30},"displayMsg":{"en":"Model busy. Please switch models or retry later","zh":"模型繁忙，请换模型或稍后重试"}}`)
	now := cstNow()
	p := Parse(429, body, "glm-5.3", now)
	if p.Category != CategoryRateLimitBusy {
		t.Fatalf("category = %q", p.Category)
	}
	if !p.UntilSet || p.Until.Sub(now) != 30*time.Second {
		t.Fatalf("until = %v (set=%v)", p.Until, p.UntilSet)
	}
}

func TestParseCode6004ResetAtChinese(t *testing.T) {
	// resetAt 1797642606 == 2026-12-19 09:10:06 UTC+8
	body := []byte(`{"code":6004,"msg":"您的使用量已超出频率限制，将在 2026-12-19 09:10:06 UTC+8 重置，您也可以切换其他模型继续使用。","requestId":"r","resetAt":1797642606,"extra":{"resetAt":1797642606}}`)
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, shared.CSTLoc)
	p := Parse(429, body, "m", now)
	if p.Category != CategoryRateLimitReset {
		t.Fatalf("category = %q", p.Category)
	}
	if !p.UntilSet {
		t.Fatal("expected UntilSet from resetAt")
	}
	want := time.Unix(1797642606, 0).In(shared.CSTLoc)
	if !p.Until.Equal(want) {
		t.Fatalf("until = %v, want %v", p.Until, want)
	}
	if p.Capped {
		t.Error("not expected to cap")
	}
}

func TestParseCode6004ResetAtEnglish(t *testing.T) {
	body := []byte(`{"code":6004,"msg":"usage exceeds frequency limit, but don't worry, your usage will reset at 2026-12-16 08:52:40 UTC+8, alternatively, you can switch to the other models to continue using it.","requestId":"r","resetAt":1797382360,"extra":{"resetAt":1797382360}}`)
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, shared.CSTLoc)
	p := Parse(429, body, "m", now)
	if !p.UntilSet {
		t.Fatal("expected UntilSet")
	}
	want := time.Unix(1797382360, 0).In(shared.CSTLoc)
	if !p.Until.Equal(want) {
		t.Fatalf("until = %v, want %v", p.Until, want)
	}
}

func TestParse6004TextFallbackWithoutResetAt(t *testing.T) {
	// resetAt missing: resolve from the message's UTC+8 text.
	body := []byte(`{"code":6004,"msg":"您的使用量已超出频率限制，将在 2026-12-19 09:10:06 UTC+8 重置"}`)
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, shared.CSTLoc)
	p := Parse(429, body, "m", now)
	if !p.UntilSet {
		t.Fatal("expected UntilSet from UTC+8 text")
	}
	want := time.Date(2026, 12, 19, 9, 10, 6, 0, shared.CSTLoc)
	if !p.Until.Equal(want) {
		t.Fatalf("until = %v, want %v", p.Until.In(shared.CSTLoc), want)
	}
}

func TestParseNoTimeHintNoCooldown(t *testing.T) {
	cases := []struct {
		status int
		body   string
	}{
		{429, `{"error":"rate limited"}`},
		{500, `{"msg":"something broke"}`},
		{502, `{"msg":"service unavailable"}`},
		{400, `{"msg":"request param is invalid"}`},
		{401, `unauthorized`},
		{200, `{"error_code":"TM.00001041","error_msg":"并发会话数已达上限(3个)"}`},
		{400, `{"error_code":"TM.00001050","error_msg":"您的积分已耗尽"}`},
		{429, `{"code":6004,"msg":"您的使用量已超出频率限制","resetAt":1}`}, // expired resetAt
	}
	now := cstNow()
	for _, c := range cases {
		p := Parse(c.status, []byte(c.body), "m", now)
		if p.UntilSet {
			t.Errorf("status=%d body=%q unexpectedly UntilSet=%v (category=%q)", c.status, c.body, p.UntilSet, p.Category)
		}
	}
}

func TestParseCapsAbsurdResetAt(t *testing.T) {
	// Year-2100 resetAt must be capped to MaxCooldown.
	far := time.Now().AddDate(100, 0, 0).Unix()
	body := []byte(`{"code":6004,"msg":"limit","resetAt":` + itoa(far) + `}`)
	now := cstNow()
	p := Parse(429, body, "m", now)
	if !p.UntilSet || !p.Capped {
		t.Fatalf("expected capped UntilSet, got set=%v capped=%v", p.UntilSet, p.Capped)
	}
	if d := p.Until.Sub(now); d > MaxCooldown+time.Second {
		t.Fatalf("cooldown %v exceeds MaxCooldown %v", d, MaxCooldown)
	}
}

func TestParseModelNormalization(t *testing.T) {
	p := Parse(429, []byte(`{"code":14003,"msg":"too many requests","retry_policy":{"retry_after":30}}`), "  deepseek-v4.1-flash(high) ", cstNow())
	if p.Model != "deepseek-v4.1-flash" {
		t.Errorf("model = %q, want normalized base id", p.Model)
	}
}

func TestStorePerModelIsolation(t *testing.T) {
	ClearAll()
	defer ClearAll()
	now := cstNow()
	p := Parse(429, []byte(`{"code":14003,"msg":"too many requests","retry_policy":{"retry_after":30}}`), "modelA", now)
	Mark("auth1", "modelA", p, now)

	if active, rem, _ := Check("auth1", "modelA", now); !active || rem <= 0 {
		t.Fatalf("auth1/modelA should be cooling, active=%v rem=%v", active, rem)
	}
	if active, _, _ := Check("auth1", "modelB", now); active {
		t.Fatal("modelB must not be affected by modelA cooldown")
	}
	if active, _, _ := Check("auth2", "modelA", now); active {
		t.Fatal("auth2/modelA must not be affected")
	}
	// after expiry
	if active, _, _ := Check("auth1", "modelA", now.Add(31*time.Second)); active {
		t.Fatal("cooldown should expire")
	}
}

func TestStoreExtendsNeverShortens(t *testing.T) {
	ClearAll()
	defer ClearAll()
	now := cstNow()
	long := Parse(429, []byte(`{"code":6004,"msg":"limit","resetAt":`+itoa(now.Add(120*time.Second).Unix())+`}`), "m", now)
	short := Parse(429, []byte(`{"code":14003,"msg":"too many requests","retry_policy":{"retry_after":10}}`), "m", now)
	Mark("a", "m", long, now)
	Mark("a", "m", short, now)
	_, rem, _ := Check("a", "m", now)
	if rem < 110*time.Second {
		t.Fatalf("shorter mark shortened existing cooldown: rem=%v", rem)
	}
}

func TestStoreIgnoresUntilUnset(t *testing.T) {
	ClearAll()
	defer ClearAll()
	now := cstNow()
	p := Parse(429, []byte(`{"error":"rate limited"}`), "m", now)
	if p.UntilSet {
		t.Fatal("fixture should be UntilSet=false")
	}
	Mark("a", "m", p, now)
	if active, _, _ := Check("a", "m", now); active {
		t.Fatal("Mark must be a no-op when until unset")
	}
}

func TestStoreConcurrentAccess(t *testing.T) {
	ClearAll()
	defer ClearAll()
	now := cstNow()
	done := make(chan struct{})
	for i := 0; i < 20; i++ {
		go func(i int) {
			p := Parse(429, []byte(`{"code":14003,"msg":"too many requests","retry_policy":{"retry_after":30}}`), "m", now)
			Mark("a"+itoa(int64(i%3)), "m", p, now)
			Check("a0", "m", now)
			List(now)
			done <- struct{}{}
		}(i)
	}
	for i := 0; i < 20; i++ {
		<-done
	}
}

func TestStoreEvictionBounded(t *testing.T) {
	ClearAll()
	defer ClearAll()
	now := cstNow()
	p := Parse(429, []byte(`{"code":14003,"msg":"too many requests","retry_policy":{"retry_after":30}}`), "m", now)
	for i := 0; i < maxEntries+50; i++ {
		Mark("a"+itoa(int64(i)), "m", p, now)
	}
	if got := len(List(now)); got > maxEntries {
		t.Fatalf("store size %d exceeds maxEntries %d", got, maxEntries)
	}
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [24]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return strings.TrimSpace(string(buf[i:]))
}
