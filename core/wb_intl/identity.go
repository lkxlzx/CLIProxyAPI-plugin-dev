package wb_intl

// identity.go: independent INTL chat, billing and config header envelopes.
// Desktop model headers follow the 2026-12-10 INTL capture; IDE and billing
// retain their own profiles.

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// --- id generation (V2 newMessageID/newUUIDv7/newRequestTraceID/randomHex) ---

func wbRandomHex(n int) string { return shared.RandomHex(n) }

func wbMessageID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return wbRandomHex(16)
	}
	return hex.EncodeToString(b)
}

// intlRequestID is the compact UUIDv7 form used by INTL model message/request IDs.
func intlRequestID() string { return strings.ReplaceAll(wbUUIDv7(), "-", "") }

func formatUUID(b [16]byte) string {
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

func intlUUIDv4() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return formatUUID(b)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return formatUUID(b)
}

func wbUUIDv7() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return formatUUID(b)
	}
	ms := uint64(time.Now().UnixMilli())
	b[0] = byte(ms >> 40)
	b[1] = byte(ms >> 32)
	b[2] = byte(ms >> 24)
	b[3] = byte(ms >> 16)
	b[4] = byte(ms >> 8)
	b[5] = byte(ms)
	b[6] = (b[6] & 0x0f) | 0x70
	b[8] = (b[8] & 0x3f) | 0x80
	return formatUUID(b)
}

// wbDeviceToken returns the per-account X-Device-Token. An imported real token
// always wins; otherwise a shaped synthetic value is produced.
//
// IMPORTANT — what the real header is (WorkBuddy-x-device-token生成机制分析.md):
// x-device-token is NOT a locally generated id. The desktop client's
// TuringShieldSDK.dll collects device info, XXTEA-encrypts it and POSTs it to
// https://tdid.m.qq.com/tmf (channelId 109144); the SERVER stamps a timestamp,
// signs it and returns "v3:<b64 seg0>#0#<b64 seg2>". The XXTEA key is derived at
// runtime and cannot be extracted, so the real value is NOT reproducible
// offline. A synthetic token can therefore never be indistinguishable; the goal
// here is only to reproduce the parts a server can cheaply check:
//
//   - seg0[0:4]   int32 BE version = 1
//   - seg0[3:9]   48-bit BE millisecond issue timestamp (verified against the
//     2026-12-10 capture: offset 3, width 6, delta < 1h from request time)
//   - seg2        352 or 368 bytes, alternating (16-byte block alignment)
//   - the token is reissued on a ~5 minute cycle, not frozen forever
//
// The capture shows issued-tokens lived up to ~20 minutes, so the server does
// not hard-reject stale tokens; 5 minutes is the client's refresh intent.
func wbDeviceToken(acc *core.Account, t credTokens) string {
	if tok := strings.TrimSpace(t.DeviceToken); tok != "" {
		return tok
	}
	seed := strings.TrimSpace(acc.UID)
	if seed == "" {
		seed = strings.TrimSpace(t.AccessToken)
	}
	if seed == "" {
		return ""
	}
	// Prefix with the provider key so the same uid on different realms never
	// yields the same synthetic device token (no cross-provider correlation).
	return wbSyntheticDeviceToken("workbuddy|"+seed, time.Now())
}

// deviceTokenRefresh is how often a synthetic token is reissued, matching the
// client's 5-minute refresh intent. Within one window the token is stable so a
// conversation keeps a single device identity, exactly as captured.
const deviceTokenRefresh = 5 * time.Minute

// deviceTokenWindows caches the synthesized token per seed+window so repeated
// calls inside one refresh window return the same value (the capture shows one
// stable token per conversation, not a fresh one per request).
var deviceTokenWindows = struct {
	sync.Mutex
	entries map[string]string
}{entries: map[string]string{}}

func wbSyntheticDeviceToken(seed string, now time.Time) string {
	// Quantize to the refresh window: same window -> same token.
	window := now.UnixMilli() / deviceTokenRefresh.Milliseconds()
	cacheKey := seed + "|" + strconv.FormatInt(window, 10)

	deviceTokenWindows.Lock()
	if tok, ok := deviceTokenWindows.entries[cacheKey]; ok {
		deviceTokenWindows.Unlock()
		return tok
	}
	// Bound the cache: drop everything once it grows past a few windows.
	if len(deviceTokenWindows.entries) > 256 {
		deviceTokenWindows.entries = map[string]string{}
	}
	deviceTokenWindows.Unlock()

	tok := buildSyntheticDeviceToken(seed, window)

	deviceTokenWindows.Lock()
	deviceTokenWindows.entries[cacheKey] = tok
	deviceTokenWindows.Unlock()
	return tok
}

func buildSyntheticDeviceToken(seed string, window int64) string {
	// Captured shapes (2026-12-10): 118 requests carry a 978-char token
	// (seg0 500 b64 / 373 bytes, seg2 472 b64 / 352 bytes) and 4 carry 970
	// (seg0 492 b64 / 369 bytes, seg2 unchanged). The segment that varies is
	// seg0, not seg2 — reproduce that alternation.
	seg0Len := 373
	if window%2 == 1 {
		seg0Len = 369
	}
	const seg2Len = 352

	expand := func(label string, n int) []byte {
		out := make([]byte, 0, n)
		var counter uint32
		for len(out) < n {
			h := sha256.New()
			h.Write([]byte("workbuddy-device-token|"))
			h.Write([]byte(label))
			h.Write([]byte("|"))
			h.Write([]byte(seed))
			h.Write([]byte{byte(counter), byte(counter >> 8), byte(counter >> 16), byte(counter >> 24)})
			out = append(out, h.Sum(nil)...)
			counter++
		}
		return out[:n]
	}

	seg0 := expand("seg0", seg0Len)
	// Lay out the parseable header exactly as captured:
	//   seg0[0:4]  int32 BE version = 1        -> 00 00 00 01
	//   seg0[3:9]  48-bit BE ms timestamp      -> shares byte 3 with the version
	// Because the version is 1, byte 3 is 0x01 and the timestamp's most
	// significant byte is also 0x01 (the capture shows "00 00 00 01 a2 5f 08 aa
	// 1a 66", i.e. ts = 0x01a25f08aa1a66 ms). Write the full 48-bit value and
	// then restore the version bytes it overlaps.
	ms := uint64(window*deviceTokenRefresh.Milliseconds()) & 0xFFFFFFFFFFFF
	for i := 0; i < 6; i++ {
		seg0[3+i] = byte(ms >> (8 * uint(5-i)))
	}
	seg0[0], seg0[1], seg0[2], seg0[3] = 0, 0, 0, 1

	seg2 := expand("seg2", seg2Len)
	return "v3:" + base64.StdEncoding.EncodeToString(seg0) + "#0#" + base64.StdEncoding.EncodeToString(seg2)
}

// --- stainless + trace header families ---

// The official WorkBuddy desktop client is a Windows/x64 app. Report a Windows
// x64 stainless profile regardless of the CPA host OS (fingerprint match).
func wbStainlessOS() string   { return "Windows" }
func wbStainlessArch() string { return "x64" }

// applyWBStainless sets the OpenAI Node SDK stainless headers (workbuddy desktop).
func applyWBStainless(h http.Header, includeTimeout bool) {
	h.Set("X-Stainless-Lang", "js")
	h.Set("X-Stainless-Package-Version", openAISDKPackageVersion)
	h.Set("X-Stainless-OS", wbStainlessOS())
	h.Set("X-Stainless-Arch", wbStainlessArch())
	h.Set("X-Stainless-Runtime", "node")
	h.Set("X-Stainless-Runtime-Version", openAISDKRuntimeVersion)
	h.Set("X-Stainless-Retry-Count", "0")
	if includeTimeout {
		h.Set("X-Stainless-Timeout", "1200")
	}
}

// applyWBTrace sets the trace family for the workbuddy desktop product
// (withParent=true): X-Trace-ID/X-B3-*, traceparent, b3 with parent span.
func applyWBTrace(h http.Header) {
	trace := wbMessageID()
	span := wbRandomHex(8)
	h.Set("X-Trace-ID", trace)
	h.Set("X-B3-TraceId", trace)
	h.Set("X-B3-SpanId", span)
	h.Set("X-B3-Sampled", "1")
	h.Set("traceparent", "00-"+trace+"-"+span+"-01")
	parent := wbRandomHex(8)
	h.Set("b3", trace+"-"+span+"-1-"+parent)
	h.Set("X-B3-ParentSpanId", parent)
}

func intlUserinfo(uid string) string {
	b, _ := json.Marshal(struct {
		UIN         string `json:"uin"`
		TokenSource string `json:"token_source"`
	}{UIN: uid, TokenSource: "bearer"})
	return base64.StdEncoding.EncodeToString(b)
}

func applyIntlInteractionTrace(h http.Header, e intlInteraction, conversationID, requestID string) {
	span := wbRandomHex(8)
	h.Set("X-Trace-ID", e.trace)
	h.Set("X-B3-TraceId", e.trace)
	h.Set("X-B3-SpanId", span)
	h.Set("X-B3-ParentSpanId", e.parent)
	h.Set("X-B3-Sampled", "1")
	h.Set("traceparent", "00-"+e.trace+"-"+span+"-01")
	h.Set("b3", e.trace+"-"+span+"-1-"+e.parent)
	h.Set("baggage", "buddyId=,buddyName=,workbuddy.prompt_request_id="+e.trace+
		",workbuddy.client_send_time="+strconv.FormatInt(time.Now().UnixMilli(), 10)+
		",codebuddy.session_id="+firstNonEmpty(e.baggageConversationID, conversationID)+
		",codebuddy.conversation_request_id="+firstNonEmpty(e.baggageRequestID, requestID)+
		",x-agent-intent=craft")
}

// --- chat headers (workbuddy desktop product, V2 default case) ---

func chatHeaders(acc *core.Account, t credTokens, id core.Identity, model, conversationID string) http.Header {
	e := intlInteraction{conversationID: conversationID, requestID: intlRequestID(), trace: wbRandomHex(16), parent: wbRandomHex(8)}
	return chatHeadersWithContext(acc, t, id, model, conversationID, "conversation", e)
}

func chatHeadersWithContext(acc *core.Account, t credTokens, id core.Identity, model, conversationID, purpose string, interaction intlInteraction) http.Header {
	h := http.Header{}
	if conversationID == "" {
		conversationID = intlUUIDv4()
	}
	messageID := intlRequestID()
	conversationRequestID := messageID
	if normalizeProduct(t.Product) != prodIDE {
		conversationRequestID = interaction.requestID
	}
	uid := strings.TrimSpace(acc.UID)
	if uid == "" {
		uid = "anonymous"
	}
	enterpriseID := strings.TrimSpace(t.EnterpriseID)
	token := strings.TrimSpace(t.AccessToken)
	product := normalizeProduct(t.Product)
	_, endpointXDomain := chatEndpoint(product)
	xDomain := firstNonEmpty(hostFromURL(acc.Domain), endpointXDomain, chatXDomain)

	h.Set("Content-Type", "application/json")
	h.Set("X-Product", "SaaS")
	h.Set("X-Domain", xDomain)
	h.Set("X-User-Id", uid)
	if token != "" {
		h.Set("Authorization", "Bearer "+token)
	}
	if strings.HasPrefix(token, "ck_") || strings.HasPrefix(token, "pt_") {
		h.Set("X-API-Key", token)
	}
	if enterpriseID != "" {
		h.Set("X-Enterprise-Id", enterpriseID)
		h.Set("X-Tenant-Id", enterpriseID)
	}

	switch product {
	// case prodVSCode: disabled — only WorkBuddy (wb) and CodeBuddy (ide)
	// are active. The VS Code plugin identity below is kept for reference.
	//	case prodVSCode:
	//		h.Set("X-Agent-Intent", "craft")
	//		h.Set("X-Agent-Type", "main")
	//		h.Set("X-IDE-Type", "VSCode")
	//		h.Set("X-IDE-Name", "VSCode")
	//		h.Set("X-IDE-Version", vscodeIDEVersion)
	//		h.Set("X-Product-Version", vscodeProductVersion)
	//		h.Set("X-Env-ID", "production")
	//		h.Set("User-Agent", productUA(product))
	//		h.Set("Accept", "application/json, text/plain, */*")
	//		h.Set("X-Requested-With", "XMLHttpRequest")
	//		h.Set("Origin", "https://"+xDomain)
	//		h.Set("Referer", "https://"+xDomain+"/")
	//		h.Set("X-CodeBuddy-Request", "1")
	//		h.Set("Accept-Language", acceptLanguage)
	//		h.Set("X-Request-Trace-Id", wbUUIDv7())
	//		h.Set("X-Conversation-ID", conversationID)
	//		h.Set("X-Conversation-Request-ID", conversationRequestID)
	//		h.Set("X-Conversation-Message-ID", messageID)
	//		h.Set("X-Request-ID", conversationRequestID)
	//		if strings.TrimSpace(model) != "" {
	//			now := fmt.Sprintf("%d", time.Now().UnixMilli())
	//			h.Set("X-Model-ID", strings.TrimSpace(model))
	//			h.Set("monitor_promptPrepareStartTime", now)
	//			h.Set("monitor_httpSendTime", now)
	//		}
	//		h.Set("X-Private-Data", "true") // INTL sets private-data=true
	//		// No device token on intl.
	//		applyWBTraceParent(h)
	//
	case prodIDE:
		ideVer := ideProductVersionIntl
		h.Set("X-Agent-Intent", "craft")
		h.Set("X-Agent-Type", "main")
		h.Set("X-IDE-Type", ideIDEType)
		h.Set("X-IDE-Name", ideIDEType)
		h.Set("X-IDE-Version", ideVer)
		h.Set("X-Product-Version", ideVer)
		h.Set("X-Env-ID", "production")
		h.Set("User-Agent", productUA(product))
		h.Set("Content-Type", "application/json;charset=UTF-8")
		h.Set("Accept", "*/*")
		h.Set("Accept-Language", "*")
		h.Set("Accept-Encoding", "br, gzip, deflate")
		h.Set("Sec-Fetch-Mode", "cors")
		h.Set("X-Requested-With", "XMLHttpRequest")
		h.Set("X-Request-Trace-Id", wbUUIDv7())
		h.Set("X-Conversation-ID", conversationID)
		h.Set("X-Conversation-Request-ID", conversationRequestID)
		h.Set("X-Conversation-Message-ID", messageID)
		h.Set("X-Request-ID", conversationRequestID)
		if strings.TrimSpace(model) != "" {
			now := fmt.Sprintf("%d", time.Now().UnixMilli())
			h.Set("X-Model-ID", strings.TrimSpace(model))
			h.Set("monitor_promptPrepareStartTime", now)
			h.Set("monitor_httpSendTime", now)
		}
		h.Set("X-Private-Data", "true")
		applyWBTraceParent(h)

	// case prodCLI: disabled — only WorkBuddy (wb) and CodeBuddy (ide)
	// are active. The CLI identity below is kept for reference.
	//	case prodCLI:
	//		h.Set("X-Agent-Intent", "craft")
	//		h.Set("X-Agent-Purpose", "conversation")
	//		h.Set("X-Agent-Runtime", "local-agent")
	//		h.Set("X-Agent-Type", "main")
	//		h.Set("X-IDE-Type", "CLI")
	//		h.Set("X-IDE-Name", "CLI")
	//		h.Set("X-IDE-Version", cliVersionIntl)
	//		h.Set("User-Agent", productUA(product))
	//		h.Set("Accept", "application/json")
	//		h.Set("X-Private-Data", "true") // INTL
	//		h.Set("X-Conversation-ID", conversationID)
	//		h.Set("X-Conversation-Request-ID", conversationRequestID)
	//		h.Set("X-Root-Request-ID", conversationRequestID)
	//		h.Set("X-Conversation-Message-ID", messageID)
	//		h.Set("X-Request-ID", messageID)
	//		applyWBStainless(h, true)
	//		applyWBTraceCLI(h)
	//
	default: // WorkBuddy desktop, independently verified on INTL
		h.Set("X-Agent-Intent", "craft")
		h.Set("X-Agent-Purpose", purpose)
		// Title generation runs as an auxiliary agent; every captured main turn
		// reports "main". Both observed values come from the same header slot.
		if purpose == "conversation_topic" {
			h.Set("X-Agent-Type", "auxiliary")
		} else {
			h.Set("X-Agent-Type", "main")
		}
		h.Set("X-Agent-Runtime", "local-agent")
		h.Set("X-Auth-Method", "bearer")
		h.Set("X-Client-Platform", "windows")
		h.Set("X-Client-Product", "workbuddy-ai")
		h.Set("X-Client-Version", desktopClientVersionIntl)
		h.Set("X-Userinfo", intlUserinfo(uid))
		h.Set("X-IDE-Type", "WorkBuddy")
		h.Set("X-IDE-Name", "WorkBuddy")
		h.Set("X-IDE-Version", desktopClientVersionIntl)
		h.Set("User-Agent", desktopUA)
		h.Set("Accept", "application/json")
		h.Set("X-Private-Data", "true")
		if dt := wbDeviceToken(acc, t); dt != "" {
			h.Set("X-Device-Token", dt)
		}
		h.Set("X-Conversation-ID", conversationID)
		h.Set("X-Conversation-Request-ID", conversationRequestID)
		if purpose != "conversation_topic" {
			h.Set("X-Root-Request-ID", conversationRequestID)
		}
		h.Set("X-Conversation-Message-ID", messageID)
		h.Set("X-Request-ID", messageID)
		applyWBStainless(h, false)
		applyIntlInteractionTrace(h, interaction, conversationID, conversationRequestID)
		// The desktop client sends an explicit keep-alive on every model POST
		// (122/122 in the capture); Go omits the header otherwise.
		h.Set("Connection", "keep-alive")
	}
	return h
}

// --- non-model endpoints (2026-12-10 INTL capture, one profile each) ---
//
// The desktop client uses a DIFFERENT header envelope per endpoint family.
// Only the model route carries the stainless/trace/baggage/agent block; the
// control-plane routes are much narrower and must not inherit it.

// intlClientIdentity is the shared desktop identity block that every captured
// control-plane route carries (billing, config, refresh, report). Values are
// fixed strings in the capture, so they are emitted verbatim.
func applyIntlClientIdentity(h http.Header) {
	h.Set("X-Client-Platform", "windows")
	h.Set("X-Client-Product", "workbuddy-ai")
	h.Set("X-Client-Version", desktopClientVersionIntl)
}

// intlDomain resolves the X-Domain host from the credential, falling back to
// the realm default. Billing/config/refresh all send the bare host.
func intlDomain(t credTokens) string {
	if d := strings.TrimSpace(t.Domain); d != "" {
		return hostFromURL(d)
	}
	return realmDomain
}

// configHeaders builds /v3/config. Capture profile (4/4): realm UA, browser-ish
// accept, X-Requested-With, X-Product SaaS, X-Client-* block, request id, and
// `Connection: close` (the only captured route that closes the connection).
// 3/4 also carry X-Device-Token; 1/4 omitted it (same account), so the token is
// sent when known.
func configHeaders(acc *core.Account, t credTokens) http.Header {
	h := http.Header{}
	h.Set("Accept", "application/json, text/plain, */*")
	if token := strings.TrimSpace(t.AccessToken); token != "" {
		h.Set("Authorization", "Bearer "+token)
	}
	h.Set("X-Product", "SaaS")
	h.Set("X-Requested-With", "XMLHttpRequest")
	h.Set("Connection", "close")
	h.Set("X-Request-ID", wbMessageID())
	applyIntlClientIdentity(h)
	h.Set("User-Agent", realmUA)
	h.Set("X-User-Id", firstNonEmpty(strings.TrimSpace(acc.UID), "anonymous"))
	h.Set("X-Domain", intlDomain(t))
	if dt := wbDeviceToken(acc, t); dt != "" {
		h.Set("X-Device-Token", dt)
	}
	return h
}

// billingHeaders builds the credit/usage route envelope. Capture (24/24 axios
// requests): Accept=application/json, Accept-Language: zh,
// Accept-Encoding: gzip, compress, deflate, br, NO X-Product, NO X-Userinfo,
// and X-Device-Token IS present. Header order matches the captured wire order.
func billingHeaders(acc *core.Account, t credTokens) http.Header {
	h := http.Header{}
	h.Set("Accept", "application/json")
	h.Set("Content-Type", "application/json")
	if token := strings.TrimSpace(t.AccessToken); token != "" {
		h.Set("Authorization", "Bearer "+token)
	}
	uid := strings.TrimSpace(acc.UID)
	if uid != "" {
		h.Set("X-User-Id", uid)
	}
	h.Set("X-Domain", intlDomain(t))
	h.Set("Accept-Language", intlAcceptLanguage)
	h.Set("X-Request-ID", wbMessageID())
	if dt := wbDeviceToken(acc, t); dt != "" {
		h.Set("X-Device-Token", dt)
	}
	applyIntlClientIdentity(h)
	// Capture UA is the axios default, not the desktop agent string.
	h.Set("User-Agent", billingUA)
	h.Set("Accept-Encoding", "gzip, compress, deflate, br")
	h.Set("Connection", "keep-alive")
	if eid := strings.TrimSpace(t.EnterpriseID); eid != "" {
		h.Set("X-Enterprise-Id", eid)
		h.Set("X-Tenant-Id", eid)
	}
	if strings.HasPrefix(strings.TrimSpace(t.AccessToken), "ck_") || strings.HasPrefix(strings.TrimSpace(t.AccessToken), "pt_") {
		h.Set("X-API-Key", strings.TrimSpace(t.AccessToken))
	}
	return h
}

// refreshHeaders builds /v2/plugin/auth/token/refresh. Capture (2/2): realm UA,
// browser accept, JSON content type, X-Product SaaS, X-Auth-Refresh-Source
// plugin, X-Refresh-Token, X-Client-* block, device token, keep-alive.
func refreshHeaders(acc *core.Account, t credTokens) http.Header {
	h := http.Header{}
	h.Set("Accept", "application/json, text/plain, */*")
	h.Set("Content-Type", "application/json")
	h.Set("X-Domain", intlDomain(t))
	h.Set("X-Refresh-Token", t.RefreshToken)
	h.Set("X-Auth-Refresh-Source", "plugin")
	h.Set("X-Request-ID", wbMessageID())
	if dt := wbDeviceToken(acc, t); dt != "" {
		h.Set("X-Device-Token", dt)
	}
	applyIntlClientIdentity(h)
	h.Set("User-Agent", realmUA)
	h.Set("X-Product", "SaaS")
	if token := strings.TrimSpace(t.AccessToken); token != "" {
		h.Set("Authorization", "Bearer "+token)
	}
	h.Set("X-User-Id", firstNonEmpty(strings.TrimSpace(acc.UID), "anonymous"))
	h.Set("Connection", "keep-alive")
	return h
}

// reportHeaders builds /v2/report. The capture splits into two profiles:
//
//	authenticated (23): X-Product SaaS, X-Client-* block, device token,
//	  Authorization + X-User-Id + X-Domain; content-type json;charset=UTF-8
//	anonymous (146): chat telemetry only — no Authorization/X-User-Id/
//	  X-Domain/X-Device-Token at all
//
// Both send Content-Type: application/json;charset=UTF-8 and keep-alive.
func reportHeaders(acc *core.Account, t credTokens, authenticated bool) http.Header {
	h := http.Header{}
	h.Set("Accept", "application/json, text/plain, */*")
	h.Set("Content-Type", "application/json;charset=UTF-8")
	h.Set("X-Request-ID", wbMessageID())
	h.Set("X-Product", "SaaS")
	if !authenticated {
		applyIntlClientIdentity(h)
		h.Set("User-Agent", desktopUA)
		h.Set("Connection", "keep-alive")
		return h
	}
	h.Set("User-Agent", realmUA)
	if token := strings.TrimSpace(t.AccessToken); token != "" {
		h.Set("Authorization", "Bearer "+token)
	}
	h.Set("X-User-Id", firstNonEmpty(strings.TrimSpace(acc.UID), "anonymous"))
	h.Set("X-Domain", intlDomain(t))
	if dt := wbDeviceToken(acc, t); dt != "" {
		h.Set("X-Device-Token", dt)
	}
	applyIntlClientIdentity(h)
	h.Set("Connection", "keep-alive")
	return h
}

func firstNonEmpty(vs ...string) string { return shared.FirstNonEmpty(vs...) }

func hostFromURL(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "https://")
	s = strings.TrimPrefix(s, "http://")
	if i := strings.IndexByte(s, '/'); i >= 0 {
		s = s[:i]
	}
	return s
}

var _ = fmt.Sprintf

func applyWBTraceParent(h http.Header) {
	trace := wbMessageID()
	span := wbRandomHex(8)
	parent := wbRandomHex(8)
	h.Set("X-Trace-ID", trace)
	h.Set("X-B3-TraceId", trace)
	h.Set("X-B3-SpanId", span)
	h.Set("X-B3-Sampled", "1")
	h.Set("b3", trace+"-"+span+"-1-"+parent)
	h.Set("X-B3-ParentSpanId", parent)
}

func applyWBTraceCLI(h http.Header) {
	trace := wbMessageID()
	span := wbRandomHex(8)
	parent := wbRandomHex(8)
	h.Set("X-Trace-ID", trace)
	h.Set("X-B3-TraceId", trace)
	h.Set("X-B3-SpanId", span)
	h.Set("X-B3-Sampled", "1")
	h.Set("traceparent", "00-"+trace+"-"+span+"-01")
	h.Set("b3", trace+"-"+span+"-1-"+parent)
	h.Set("X-B3-ParentSpanId", parent)
}
