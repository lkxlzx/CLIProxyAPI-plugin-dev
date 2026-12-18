package wb_intl

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
)

func intlTestAccount() *core.Account {
	return &core.Account{Provider: core.ProviderWBIntl, UID: "u-9", Domain: "www.workbuddy.ai",
		Opaque: map[string]any{"accessToken": "eyJ.intl.tok", "deviceToken": "imported-device-token"}}
}

func TestIntlChatHeaderFingerprint(t *testing.T) {
	acc := intlTestAccount()
	tk, _ := tokensOf(acc)
	h := chatHeaders(acc, tk, core.Identity{}, "auto", "")
	for k, want := range map[string]string{
		"User-Agent":    "WorkBuddy/5.12.3 WorkBuddy/5.12.3 CLI/2.181.0",
		"X-IDE-Version": "5.12.3", "X-Private-Data": "true",
		"X-Client-Product": "workbuddy-ai", "X-Client-Platform": "windows",
		"X-Client-Version": "5.12.3", "X-Auth-Method": "bearer",
		"X-Device-Token":              "imported-device-token",
		"X-Stainless-Lang":            "js",
		"X-Stainless-Package-Version": "7.39.0",
		"X-Stainless-OS":              "Windows",
		"X-Stainless-Arch":            "x64",
		"X-Stainless-Runtime":         "node",
		"X-Stainless-Runtime-Version": "v22.21.1",
		"X-Stainless-Retry-Count":     "0",
	} {
		if h.Get(k) != want {
			t.Errorf("%s = %q, want %q", k, h.Get(k), want)
		}
	}
	if realmUA != "workbuddy-ai/5.12.3 workbuddy-ai/5.12.3 CLI/2.181.0" {
		t.Errorf("intl realm UA wrong: %q", realmUA)
	}
	for _, k := range []string{"caller_method", "Accept-Encoding", "X-Requested-With", "X-CodeBuddy-Request", "acp-connection-id"} {
		if len(h.Values(k)) != 0 {
			t.Errorf("unexpected desktop header %s", k)
		}
	}
	b, err := base64.StdEncoding.DecodeString(h.Get("X-Userinfo"))
	if err != nil {
		t.Fatal(err)
	}
	var userinfo map[string]string
	if err := json.Unmarshal(b, &userinfo); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(userinfo, map[string]string{"uin": "u-9", "token_source": "bearer"}) {
		t.Fatalf("userinfo = %v", userinfo)
	}
}

// assertIntlHeaderSet pins the model route's application headers to the
// 2026-12-10 INTL capture. Wire count is 45 (44 for a title request): the
// capture also carries host/content-length, which net/http derives from the
// URL and body, so they are asserted at the wire layer, not here.
// A normal turn: 43 app headers; a topic: 42 (no X-Root-Request-ID).
func assertIntlHeaderSet(t *testing.T, h http.Header, topic bool) {
	t.Helper()
	keys := []string{"Accept", "Authorization", "B3", "Baggage", "Connection", "Content-Encoding", "Content-Type",
		"Traceparent", "User-Agent", "X-Agent-Intent", "X-Agent-Purpose", "X-Agent-Runtime", "X-Agent-Type",
		"X-Auth-Method", "X-B3-ParentSpanId", "X-B3-Sampled", "X-B3-SpanId", "X-B3-TraceId",
		"X-Client-Platform", "X-Client-Product", "X-Client-Version", "X-Conversation-ID", "X-Conversation-Message-ID",
		"X-Conversation-Request-ID", "X-Device-Token", "X-Domain", "X-IDE-Name", "X-IDE-Type", "X-IDE-Version",
		"X-Private-Data", "X-Product", "X-Request-ID", "X-Stainless-Arch", "X-Stainless-Lang", "X-Stainless-OS",
		"X-Stainless-Package-Version", "X-Stainless-Retry-Count", "X-Stainless-Runtime", "X-Stainless-Runtime-Version",
		"X-Trace-ID", "X-User-Id", "X-Userinfo"}
	if !topic {
		keys = append(keys, "X-Root-Request-ID")
	}
	for i := range keys {
		keys[i] = http.CanonicalHeaderKey(keys[i])
	}
	sort.Strings(keys)
	got := make([]string, 0, len(h))
	for k := range h {
		got = append(got, k)
	}
	sort.Strings(got)
	if !reflect.DeepEqual(got, keys) {
		t.Errorf("header set\ngot: %v\nwant: %v", got, keys)
	}
}

// TestIntlControlPlaneHeaderFingerprints pins the non-model routes. The capture
// shows a different envelope per endpoint family: only the model route carries
// the stainless/trace/agent block, and the credit route alone uses axios/zh.
func TestIntlControlPlaneHeaderFingerprints(t *testing.T) {
	acc := intlTestAccount()
	tk, _ := tokensOf(acc)

	bill := billingHeaders(acc, tk)
	for k, want := range map[string]string{
		"Accept": "application/json", "Content-Type": "application/json",
		"User-Agent": "axios/1.16.1", "Accept-Language": "zh",
		"Accept-Encoding": "gzip, compress, deflate, br", "Connection": "keep-alive",
		"X-Client-Platform": "windows", "X-Client-Product": "workbuddy-ai", "X-Client-Version": "5.12.3",
		"X-Domain": "www.workbuddy.ai", "X-Device-Token": "imported-device-token",
		"X-User-Id": "u-9",
	} {
		if bill.Get(k) != want {
			t.Errorf("billing %s = %q, want %q", k, bill.Get(k), want)
		}
	}
	for _, k := range []string{"X-Product", "X-Userinfo", "Origin", "Referer"} {
		if len(bill.Values(k)) != 0 {
			t.Errorf("billing must not send %s", k)
		}
	}
	if len(bill.Get("X-Request-ID")) != 32 {
		t.Error("billing request id should be 32 hex")
	}

	cfg := configHeaders(acc, tk)
	for k, want := range map[string]string{
		"Accept": "application/json, text/plain, */*", "User-Agent": realmUA,
		"X-Product": "SaaS", "X-Requested-With": "XMLHttpRequest", "Connection": "close",
		"X-Client-Product": "workbuddy-ai", "X-Device-Token": "imported-device-token",
	} {
		if cfg.Get(k) != want {
			t.Errorf("config %s = %q, want %q", k, cfg.Get(k), want)
		}
	}
	for _, k := range []string{"Origin", "Referer", "X-Userinfo"} {
		if len(cfg.Values(k)) != 0 {
			t.Errorf("config must not send %s", k)
		}
	}

	ref := refreshHeaders(acc, tk)
	for k, want := range map[string]string{
		"Accept": "application/json, text/plain, */*", "Content-Type": "application/json",
		"User-Agent": realmUA, "X-Product": "SaaS", "X-Auth-Refresh-Source": "plugin",
		"X-Client-Product": "workbuddy-ai", "Connection": "keep-alive",
		"X-Device-Token": "imported-device-token",
	} {
		if ref.Get(k) != want {
			t.Errorf("refresh %s = %q, want %q", k, ref.Get(k), want)
		}
	}
	if ref.Get("X-Refresh-Token") != tk.RefreshToken {
		t.Error("refresh must carry the refresh token")
	}
	if ref.Get("X-Userinfo") != "" || ref.Get("X-Stainless-Lang") != "" || ref.Get("Baggage") != "" {
		t.Error("refresh must not inherit the model-route block")
	}

	// Report has two captured profiles; chat telemetry goes out anonymous.
	anon := reportHeaders(acc, tk, false)
	if anon.Get("Content-Type") != "application/json;charset=UTF-8" || anon.Get("X-Product") != "SaaS" ||
		anon.Get("User-Agent") != desktopUA || anon.Get("Connection") != "keep-alive" {
		t.Error("anonymous report profile wrong")
	}
	for _, k := range []string{"Authorization", "X-User-Id", "X-Domain", "X-Device-Token"} {
		if len(anon.Values(k)) != 0 {
			t.Errorf("anonymous report must not send %s", k)
		}
	}
	auth := reportHeaders(acc, tk, true)
	if auth.Get("User-Agent") != realmUA || auth.Get("Authorization") != "Bearer eyJ.intl.tok" ||
		auth.Get("X-Device-Token") != "imported-device-token" || auth.Get("X-Domain") != "www.workbuddy.ai" {
		t.Error("authenticated report profile wrong")
	}
}

func TestIntlIDEProfileUnchanged(t *testing.T) {
	acc := intlTestAccount()
	tk, _ := tokensOf(acc)
	tk.Product = prodIDE
	h := chatHeaders(acc, tk, core.Identity{}, "auto", "conv-ide")
	if h.Get("User-Agent") != "CodeBuddyIDE/4.12.2" || h.Get("X-IDE-Version") != "4.12.2" {
		t.Error("desktop profile leaked into IDE")
	}
	if h.Get("X-Client-Product") != "" || h.Get("X-Device-Token") != "" {
		t.Error("desktop fields leaked into IDE")
	}
}

// TestIntlSyntheticDeviceTokenShape pins the parts of the token a server can
// cheaply check, per WorkBuddy-x-device-token生成机制分析.md and the 2026-12-10
// capture: version 1 in seg0[0:4], a 48-bit BE millisecond timestamp at seg0[3:9]
// that matches the issue window, and the captured 978/970-char envelope shapes
// (seg0 500/492 b64, seg2 always 472). The XXTEA payload itself is NOT
// reproducible offline — the key is derived at runtime — so only the envelope is
// asserted here.
func TestIntlSyntheticDeviceTokenShape(t *testing.T) {
	acc := intlTestAccount()
	tk, _ := tokensOf(acc)
	tk.DeviceToken = ""

	// Two adjacent refresh windows must produce the two captured lengths.
	now := time.UnixMilli(1796890733082)
	seen := map[int]bool{}
	for _, d := range []time.Duration{0, 4 * time.Minute, 5 * time.Minute, 9 * time.Minute} {
		token := wbSyntheticDeviceToken("workbuddy|u-9", now.Add(d))
		parts := strings.Split(strings.TrimPrefix(token, "v3:"), "#")
		if len(parts) != 3 || parts[1] != "0" {
			t.Fatalf("token segments: %q", parts)
		}
		if len(parts[2]) != 472 {
			t.Errorf("seg2 b64 length = %d, want 472", len(parts[2]))
		}
		seen[len(token)] = true

		raw, err := base64.StdEncoding.DecodeString(parts[0])
		if err != nil {
			t.Fatal(err)
		}
		if ver := binary.BigEndian.Uint32(raw[:4]); ver != 1 {
			t.Errorf("seg0 version = %d, want 1", ver)
		}
		var ts uint64
		for i := 0; i < 6; i++ {
			ts = ts<<8 | uint64(raw[3+i])
		}
		// The timestamp must fall inside the window the token was minted for.
		want := now.Add(d).UnixMilli() / deviceTokenRefresh.Milliseconds() * deviceTokenRefresh.Milliseconds()
		if int64(ts) != want {
			t.Errorf("seg0 timestamp = %d, want %d (window start)", ts, want)
		}
	}
	if !seen[978] || !seen[970] {
		t.Errorf("envelope lengths seen = %v, want both 978 and 970", seen)
	}

	// Stable inside one window, rotates on the next.
	a := wbSyntheticDeviceToken("workbuddy|u-9", now)
	b := wbSyntheticDeviceToken("workbuddy|u-9", now.Add(time.Minute))
	c := wbSyntheticDeviceToken("workbuddy|u-9", now.Add(deviceTokenRefresh))
	if a != b {
		t.Error("token changed inside one refresh window")
	}
	if a == c {
		t.Error("token did not rotate across refresh windows")
	}
	// Distinct accounts must not share a device token.
	if wbSyntheticDeviceToken("workbuddy|other", now) == a {
		t.Error("different accounts share a synthetic device token")
	}
}
