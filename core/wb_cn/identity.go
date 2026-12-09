package wb_cn

// identity.go: outbound header envelopes, byte-aligned with the official
// WorkBuddy CN desktop client (V2 request_headers.go / client_identity.go /
// fingerprint.go). Three purposes:
//   - chat     POST /v2/chat/completions  (model traffic, "workbuddy" desktop product)
//   - billing  /v2/billing/*, report      (usage/credit/check-in/growth)
//   - config   /v3/config                 (model catalogue)
//
// Fingerprint fidelity is load-bearing: WorkBuddy rejects mismatched clients
// (code 11-128 "unapproved channel"). Every header, its name casing, and the
// per-account device token must match the official client exactly.

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// --- id generation (V2 newMessageID/newUUIDv7/newRequestTraceID/randomHex) ---

func wbRandomHex(n int) string { return shared.RandomHex(n) }

// wbClientPlatform is what the desktop client reports in X-Client-Platform.
// The real value is "windows" (not "win") — captured 2026-12-07.
const wbClientPlatform = "windows"

// wbMessageID builds a 32-char lowercase hex request id from a UUIDv7, matching
// the official client (32-hex with a millisecond timestamp prefix, e.g.
// 01a24fbaf09b7fefab28f1b89c42eff9). A purely random hex id is a fingerprint
// mismatch: every captured official id starts with a plausible unix-ms prefix.
func wbMessageID() string {
	return strings.ReplaceAll(wbUUIDv7(), "-", "")
}

func formatUUID(b [16]byte) string {
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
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

// wbUUIDv4 returns a plain random UUID v4.
//
// The session id (X-Conversation-ID) uses v4, NOT v7: of 160 live main
// requests only two conversation ids appear (one per session), both with
// version nibble 4 and no time-ordered prefix (e.g. b96d4e3a-4a11-4...).
// The v7 form is reserved for one-shot auxiliary requests. Request ids stay
// on UUIDv7 — that time ordering is visible in the capture.
func wbUUIDv4() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return formatUUID(b)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return formatUUID(b)
}

// deviceTokenOwner tracks the first uid seen using an imported real device
// token. If the SAME imported token shows up under a DIFFERENT account, the two
// logins would share one hardware device fingerprint (关联封号) — so we drop the
// shared real token for the second account and synthesize a per-account one.
var (
	deviceTokenOwnerMu sync.Mutex
	deviceTokenOwner   = map[string]string{}
)

// wbDeviceToken returns a stable per-account X-Device-Token. Uses the imported
// real token only if it is not already bound to a different account; else
// synthesizes a deterministic "v3:...#0#..." shaped value keyed by the account.
func wbDeviceToken(acc *core.Account, t credTokens) string {
	uid := strings.TrimSpace(acc.UID)
	if tok := strings.TrimSpace(t.DeviceToken); tok != "" && uid != "" {
		deviceTokenOwnerMu.Lock()
		owner, seen := deviceTokenOwner[tok]
		if !seen {
			deviceTokenOwner[tok] = uid
			deviceTokenOwnerMu.Unlock()
			return tok // first account to claim this real token keeps it
		}
		deviceTokenOwnerMu.Unlock()
		if owner == uid {
			return tok // same account, real token stable
		}
		// Shared across accounts → fall through to synthesize an isolated token.
	}
	seed := uid
	if seed == "" {
		seed = strings.TrimSpace(t.AccessToken)
	}
	if seed == "" {
		return ""
	}
	// Prefix with the provider key so the same uid on different realms never
	// yields the same synthetic device token (no cross-provider correlation).
	return wbSyntheticDeviceToken("workbuddy-cn|" + seed)
}

// Synthetic v3 device token — byte-layout aligned with the official TuringShield
// output. Structure measured from 85 live SDK samples (2026-12-07):
//
//	token  = "v3:" + b64(seg0) + "#0#" + b64(seg2)
//	seg0   = [00 00 00][6B BE unix_ms from byte 3][filler]
//	         total 489B (83%) / 485B (13%) / 493B (3%)
//	seg1   = "0"                                    (always the literal "0")
//	seg2   = [random ciphertext]                    368B (68%) / 352B (32%)
//
// Note the header overlaps: reading seg0[0:4] as BE uint32 yields 1 (the version),
// while reading seg0[3:9] as 6-byte BE yields the server-side unix-ms timestamp.
// Byte 3 therefore carries both the low version byte (0x01) and the high
// timestamp byte. Both segments use standard padded base64 (not URL-safe).
const (
	wbSeg0HeaderLen = 9 // bytes 0..8: [00 00 00] + ts[0..5]
	// seg0 length distribution re-measured 2026-12-09 over 436 live tokens:
	//   533 x286   537 x147   541 x143   (steps of 4, base 533)
	wbSeg0Base  = 533
	wbSeg0Short = 529
	wbSeg0Long  = 541
	// seg2 is a constant 352 B in every captured sample (436/436).
	wbSeg2Len = 352
)

// wbExpand deterministically expands a seed into n pseudo-random bytes.
// Deterministic so a given account always yields the same token body; the
// timestamp prefix is the only per-call varying part, exactly like the real SDK.
func wbExpand(seed, label string, n int) []byte {
	out := make([]byte, 0, n+32)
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

// wbTokenWindowSeconds is the TuringShield refresh period measured on the live
// desktop client: 293 token instances across 40 minutes formed exactly 8 windows
// spaced 300.0–300.2 s apart. Every request inside a window carries a
// byte-identical token; the next window re-encrypts the whole body.
const wbTokenWindowSeconds = 300

// wbSyntheticDeviceToken builds a structurally valid v3 token for an account.
//
// Rotation model (matches the capture):
//   - the window index is floor(unix_ms / 300000)
//   - inside one window every call yields the SAME token (real client caches it)
//   - the next window produces an entirely different body, not just a new stamp
//
// The seed therefore mixes the account with the window index, so the filler and
// the segment length both change across windows while staying stable within one.
func wbSyntheticDeviceToken(seed string) string {
	window := time.Now().Unix() / wbTokenWindowSeconds
	windowSeed := fmt.Sprintf("%s|w%d", seed, window)

	// Length jitter mirrors the real distribution (436 samples, 2026-12-09):
	// seg0 533:65% 537:34% 541:33% ... base 533 in steps of 4.
	var pick byte
	if h := sha256.Sum256([]byte(windowSeed)); len(h) > 0 {
		pick = h[0] % 100
	}
	seg0Len := wbSeg0Base
	switch {
	case pick >= 66:
		seg0Len = wbSeg0Long
	case pick >= 33:
		seg0Len = wbSeg0Base + 4
	}

	seg0 := make([]byte, seg0Len)
	// Bytes 0..2 stay zero; byte 3 is the low byte of version(=1) and the high
	// byte of the 48-bit millisecond timestamp. Writing the 6-byte timestamp at
	// offset 3 reproduces both fields at once, exactly like the real payload.
	// The stamp is pinned to the WINDOW START, matching a token that is minted
	// once and reused — the capture shows the embedded time running 0–19 s
	// behind the request that carries it.
	ms := uint64(time.Now().Unix() / wbTokenWindowSeconds * wbTokenWindowSeconds * 1000)
	for i := 0; i < 6; i++ {
		seg0[3+i] = byte(ms >> (8 * (5 - i)))
	}
	// Filler keyed on the window, so it changes every rotation.
	copy(seg0[wbSeg0HeaderLen:], wbExpand(windowSeed, "seg0", seg0Len-wbSeg0HeaderLen))

	seg2 := wbExpand(windowSeed, "seg2", wbSeg2Len)

	return "v3:" + base64.StdEncoding.EncodeToString(seg0) +
		"#0#" + base64.StdEncoding.EncodeToString(seg2)
}

// --- stainless + trace header families ---

// The official WorkBuddy desktop client is a Windows/x64 app. Report a Windows
// x64 stainless profile regardless of the CPA host OS — otherwise a Linux server
// deployment would advertise X-Stainless-OS=Linux, a fingerprint mismatch.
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

// agentPurpose picks X-Agent-Purpose from the model.
//
// The desktop client sends "conversation" for every real turn but
// "conversation_topic" for the session-title generation call, which is a
// separate lightweight request (model wb-lite, first system message is the
// "Generate a concise, sentence-case title…" prompt). Captured 2/24 on
// 2026-12-08 and 2/4 on 2026-12-09.
func agentPurpose(model string) string {
	if strings.EqualFold(strings.TrimSpace(model), "wb-lite") {
		return "conversation_topic"
	}
	return "conversation"
}

// (see wbSessionIDs below)
//
// Captured on the 2026-12-08 and 2026-12-09 sessions: within ONE conversation
// every request repeats the same X-B3-TraceId AND the same X-B3-ParentSpanId,
// while X-B3-SpanId changes per request. A new conversation gets a fresh pair.
// Regenerating both per request (the old behaviour) made every turn look like
// its own root span — a server-side correlation break.
//
// wbSessionIDs returns the per-conversation identifiers: trace, parent and
// x-conversation-request-id.
//
// Captured on 2026-12-09 across a 45-request conversation:
//
//	trace          1 distinct value   ← per conversation
//	parent         1 distinct value   ← per conversation
//	conv-request-id 1 distinct value  ← per conversation
//	span / req-id  45 distinct values ← per request
//
// The trace id is NOT a UUIDv7: every captured value is flat random hex with no
// time-ordered prefix (7578c069708e4484a7d19d6a721da246), unlike x-request-id
// which does carry the millisecond prefix. Deriving it from wbMessageID() leaked
// a timestamp into a field the real client keeps random.
//
// conv-request-id, by contrast, IS a UUIDv7 (32hex) — it is just drawn once when
// the conversation starts rather than once per turn.
func wbSessionIDs(conversationID string) (trace, parent, convReqID string) {
	traceMu.Lock()
	defer traceMu.Unlock()
	if e, ok := traceCache[conversationID]; ok {
		return e.trace, e.parent, e.convReqID
	}
	// Bound the map: drop everything once it grows past a conversation's worth
	// of history (a long-running process serving many chats).
	if len(traceCache) > 256 {
		for k := range traceCache {
			delete(traceCache, k)
		}
	}
	e := wbTracePair{
		trace:     wbRandomHex(16),
		parent:    wbRandomHex(8),
		convReqID: wbMessageID(),
	}
	traceCache[conversationID] = e
	return e.trace, e.parent, e.convReqID
}

type wbTracePair struct{ trace, parent, convReqID string }

var (
	traceMu    sync.Mutex
	traceCache = map[string]wbTracePair{}
)

// --- IDE (CodeBuddy CN) interaction-scoped trace ---
//
// The IDE scopes trace/parent to ONE USER INTERACTION, not to the whole
// conversation. Verified on 157 main-conversation requests covering 45 user
// inputs (2026-12-08..09):
//
//	conv-request-id -> trace            1:1  (45 groups, exactly one trace each)
//	trace           -> conv-request-id  1:1
//	x-root-request-id == conv-request-id     158/158
//	per-group request counts: 1..18 (one prompt can drive 18 tool-loop calls)
//
// The harness agrees: AgentRunInterceptor.intercept bails out when
// session.traceId already exists, and it starts a span named
// SPAN_NAME_INTERACTION. Every model call inside one prompt therefore shares
// the trace/parent pair, and the next prompt gets a fresh one.
//
// Keying on conversationRequestID (not conversationID) reproduces that: one
// conversation holds many interactions, each with its own trace.
type ideTracePair struct{ trace, parent string }

var (
	ideTraceMu    sync.Mutex
	ideTraceCache = map[string]ideTracePair{}
)

// ideInteractionTrace returns the trace/parent pair for one user interaction,
// minting and caching it on first use. Bounded like the wb cache: dropping the
// whole map once it grows past a long session's worth of prompts keeps memory
// flat, and only costs a new trace for interactions already finished.
func ideInteractionTrace(conversationRequestID string) ideTracePair {
	ideTraceMu.Lock()
	defer ideTraceMu.Unlock()
	if e, ok := ideTraceCache[conversationRequestID]; ok {
		return e
	}
	if len(ideTraceCache) > 512 {
		for k := range ideTraceCache {
			delete(ideTraceCache, k)
		}
	}
	e := ideTracePair{
		trace:  wbRandomHex(16),
		parent: wbRandomHex(8),
	}
	ideTraceCache[conversationRequestID] = e
	return e
}

// applyWBTrace sets the trace family for the workbuddy desktop product.
// trace+parent are per-conversation, span is per-request.
func applyWBTrace(h http.Header, conversationID string) {
	trace, parent, _ := wbSessionIDs(conversationID)
	span := wbRandomHex(8)
	h.Set("X-Trace-ID", trace)
	h.Set("X-B3-TraceId", trace)
	h.Set("X-B3-SpanId", span)
	h.Set("X-B3-Sampled", "1")
	h.Set("traceparent", "00-"+trace+"-"+span+"-01")
	h.Set("b3", trace+"-"+span+"-1-"+parent)
	h.Set("X-B3-ParentSpanId", parent)
}

// --- chat headers (workbuddy desktop product, V2 default case) ---

// chatHeaders builds the model-request header set.
//
// conversationID goes on the wire as X-Conversation-Id. traceKey keys the
// per-session trace/parent/conv-request-id trio — it is the Agent session id
// (X-Session-ID from the host) when one was forwarded, otherwise the
// conversation id.
func chatHeaders(acc *core.Account, t credTokens, id core.Identity, model, conversationID, traceKey string) http.Header {
	h := http.Header{}
	if conversationID == "" {
		// A new conversation gets a UUIDv7 (see buildChatBodyWithModels).
		conversationID = wbUUIDv7()
	}
	if traceKey == "" {
		traceKey = conversationID
	}
	messageID := wbMessageID()
	// x-conversation-request-id is per-CONVERSATION, not per-request: a captured
	// 45-request conversation carried exactly one value for it.
	_, _, conversationRequestID := wbSessionIDs(traceKey)
	uid := strings.TrimSpace(acc.UID)
	if uid == "" {
		uid = "anonymous"
	}
	enterpriseID := strings.TrimSpace(t.EnterpriseID)
	token := strings.TrimSpace(t.AccessToken)
	product := normalizeProduct(t.Product)
	_, endpointXDomain := chatEndpoint(product)
	// X-Domain must be the CHAT host, not the login host. acc.Domain holds the
	// realm/login domain (www.codebuddy.cn) because that is where the OAuth
	// token came from, but the live desktop client sends the model host:
	//   POST https://www.workbuddy.cn/v2/chat/completions
	//   X-Domain: www.workbuddy.cn
	// (verified on the 2026-12-08 and 2026-12-09 captures). Prefer the
	// endpoint's own domain and only fall back to the credential's.
	xDomain := firstNonEmpty(endpointXDomain, hostFromURL(acc.Domain), chatXDomain)

	// Shared identity layer (all products).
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
	// case prodVSCode: disabled — only WorkBuddy CN (wb) and CodeBuddy CN (ide)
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
	//		// CN VSCode: X-Private-Data only for intl; enterprise skips device token.
	//		if enterpriseID == "" {
	//			if dt := wbDeviceToken(acc, t); dt != "" {
	//				h.Set("X-Device-Token", dt)
	//			} else {
	//				h.Set("X-Device-Token-Error", "sdk_not_initialized")
	//			}
	//		}
	//		applyWBTraceParent(h) // vscode uses b3 with parent
	//
	case prodIDE:
		// CodeBuddyIDE 5.0.0 model traffic — the harness (agent-harness 2.188.1)
		// posts directly to copilot.tencent.com/v2/chat/completions through its
		// axios->fetch adapter. Header set and values are pinned to the live
		// capture of 19/19 identical main-conversation requests (2026-12-08).
		h.Set("Content-Type", "application/json")
		h.Set("Accept", "application/json")
		h.Set("User-Agent", ideUAComplete)
		h.Set("X-Agent-Core", "agent-cli")
		h.Set("X-Agent-Intent", "craft")
		h.Set("X-Agent-Purpose", "conversation")
		h.Set("X-Agent-Runtime", "other")
		h.Set("X-Agent-Type", "main")
		h.Set("X-Auth-Method", "bearer")
		h.Set("X-Private-Data", "true")
		h.Set("X-IDE-Type", ideIDEType)
		h.Set("X-IDE-Name", ideIDEType)
		h.Set("X-IDE-Version", ideProductVersionCN)
		// The harness always emits the feature-module header, even empty.
		h.Set("X-Feature-Module", "")
		h.Set("X-Requested-With", "XMLHttpRequest")
		h.Set("X-Userinfo", wbUserinfo(uid))
		// request-id mirrors the conversation message id on this path, and
		// root-request-id mirrors the conversation request id.
		h.Set("X-Conversation-ID", conversationID)
		h.Set("X-Conversation-Request-ID", conversationRequestID)
		h.Set("X-Conversation-Message-ID", messageID)
		h.Set("X-Request-ID", messageID)
		h.Set("X-Root-Request-ID", conversationRequestID)
		if enterpriseID == "" {
			if dt := wbDeviceToken(acc, t); dt != "" {
				h.Set("X-Device-Token", dt)
				// The live capture carries a token AND a non-fatal error code.
				h.Set("X-Device-Token-Error", deviceTokenErrorCode)
			} else {
				h.Set("X-Device-Token-Error", "sdk_not_initialized")
			}
		}
		applyIDETrace(h, conversationID, conversationRequestID)
		applyIDEStainless(h)
		_ = model // model travels in the body only on this path

	// case prodCLI: disabled — only WorkBuddy CN (wb) and CodeBuddy CN (ide)
	// are active. The CLI identity below is kept for reference.
	//	case prodCLI:
	//		h.Set("X-Agent-Intent", "craft")
	//		h.Set("X-Agent-Purpose", "conversation")
	//		h.Set("X-Agent-Runtime", "local-agent")
	//		h.Set("X-Agent-Type", "main")
	//		h.Set("X-IDE-Type", "CLI")
	//		h.Set("X-IDE-Name", "CLI")
	//		h.Set("X-IDE-Version", cliVersionCN)
	//		h.Set("User-Agent", productUA(product))
	//		h.Set("Accept", "application/json")
	//		if enterpriseID != "" {
	//			h.Set("X-Private-Data", "true")
	//		} else {
	//			h.Set("X-Private-Data", "false")
	//		}
	//		h.Set("X-Conversation-ID", conversationID)
	//		h.Set("X-Conversation-Request-ID", conversationRequestID)
	//		h.Set("X-Root-Request-ID", conversationRequestID)
	//		h.Set("X-Conversation-Message-ID", messageID)
	//		h.Set("X-Request-ID", messageID)
	//		applyWBStainless(h, true) // CLI includes X-Stainless-Timeout
	//		applyWBTraceCLI(h)        // CLI: traceparent + b3 + parent
	//
	default: // prodWorkBuddy desktop — header set pinned to the live captures
		// Exactly 30 headers on the wire; named/valued as the official 5.12.3 build.
		h.Set("Accept", "application/json")
		h.Set("X-Agent-Intent", "craft")
		h.Set("X-Agent-Purpose", agentPurpose(model))
		h.Set("X-Agent-Runtime", "local-agent")
		h.Set("X-Client-Version", desktopVersionCN())
		h.Set("X-Client-Platform", wbClientPlatform)
		h.Set("X-Client-Product", "WorkBuddy")
		h.Set("X-Private-Data", "false")
		h.Set("X-IDE-Name", "WorkBuddy")
		h.Set("X-IDE-Type", "WorkBuddy")
		h.Set("X-IDE-Version", desktopVersionCN())
		h.Set("User-Agent", desktopUA)
		if enterpriseID == "" {
			if dt := wbDeviceToken(acc, t); dt != "" {
				h.Set("X-Device-Token", dt)
			}
		}
		h.Set("X-Conversation-ID", conversationID)
		h.Set("X-Conversation-Request-ID", conversationRequestID)
		h.Set("X-Conversation-Message-ID", messageID)
		h.Set("X-Request-ID", messageID)
		// No X-Stainless-*: the real desktop client strips the OpenAI SDK's own
		// headers in its transport interceptor. No baggage / caller_method /
		// acp-connection-id on model traffic. Content-Encoding: gzip IS sent, but
		// SpecChat sets it (it owns the body); chat is the only endpoint the
		// client compresses — growth/billing/cloudagent bodies stay plaintext.
		applyWBTrace(h, traceKey)
	}
	return h
}

// applyIDETrace sets the CodeBuddyIDE 5.0.0 trace family. The live capture shows
// b3, traceparent and X-B3-* all derived from ONE trace/span pair:
//
//	b3:          <trace>-<span>-1-<parent>
//	traceparent: 00-<trace>-<span>-01
//	x-b3-traceid = x-trace-id
//
// baggage carries intent + session + conversation-request ids.
//
// The trace id is NOT a UUIDv7: live capture of 146 main requests shows a flat
// 32-hex random value with no time-ordered prefix (e.g. 4daa42886aa8eb02...),
// unlike x-request-id which does carry the UUIDv7 prefix. Deriving the trace
// from wbMessageID() would leak a timestamp into this field.
func applyIDETrace(h http.Header, conversationID, conversationRequestID string) {
	// trace+parent are per USER INTERACTION (keyed on conversationRequestID),
	// span is per request. See ideInteractionTrace for the capture evidence.
	e := ideInteractionTrace(conversationRequestID)
	span := wbRandomHex(8)
	h.Set("X-Trace-ID", e.trace)
	h.Set("X-B3-TraceId", e.trace)
	h.Set("X-B3-SpanId", span)
	h.Set("X-B3-ParentSpanId", e.parent)
	h.Set("X-B3-Sampled", "1")
	h.Set("traceparent", "00-"+e.trace+"-"+span+"-01")
	h.Set("b3", e.trace+"-"+span+"-1-"+e.parent)
	h.Set("baggage", "x-agent-intent=craft,codebuddy.session_id="+conversationID+
		",codebuddy.conversation_request_id="+conversationRequestID)
}

// applyIDEStainless sets the OpenAI Node SDK stainless profile reported by the
// CodeBuddyIDE 5.0.0 harness runtime (SDK 7.39.0 on node v26.3.0).
func applyIDEStainless(h http.Header) {
	h.Set("X-Stainless-Lang", "js")
	h.Set("X-Stainless-Package-Version", ideOpenAISDKPackageVersion)
	h.Set("X-Stainless-OS", wbStainlessOS())
	h.Set("X-Stainless-Arch", wbStainlessArch())
	h.Set("X-Stainless-Runtime", "node")
	h.Set("X-Stainless-Runtime-Version", ideOpenAISDKRuntimeVersion)
	h.Set("X-Stainless-Retry-Count", "0")
}

// wbUserinfo builds the base64 JSON identity blob the IDE sends as X-Userinfo.
func wbUserinfo(uid string) string {
	raw := fmt.Sprintf(`{"uin":%q,"token_source":"bearer"}`, uid)
	return base64.StdEncoding.EncodeToString([]byte(raw))
}

// applyWBTraceParent sets the vscode/ide trace family (b3 with parent span).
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

// applyWBTraceCLI sets the CLI trace family (traceparent + b3 with parent).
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

// configHeaders builds headers for /v3/config (uses realm UA + json accept).
func configHeaders(t credTokens, uid string) http.Header {
	h := http.Header{}
	h.Set("Accept", "application/json, text/plain, */*")
	h.Set("User-Agent", realmUA)
	h.Set("Origin", realmBaseURL)
	h.Set("Referer", realmBaseURL+"/")
	if t.AccessToken != "" {
		h.Set("Authorization", "Bearer "+t.AccessToken)
	}
	h.Set("X-User-Id", firstNonEmpty(uid, "anonymous"))
	h.Set("X-Domain", realmDomain)
	return h
}

// billingHeaders builds the header envelope for billing/usage/checkin/growth
// calls. Per V2 applyBillingShell + applyBillingIdentity + applyFinishing:
// NO Origin/Referer, Accept=application/json, growth desktop UA, X-Product SaaS
// for CN, X-Request-ID, and device token for CN non-enterprise.
func billingHeaders(acc *core.Account, t credTokens) http.Header {
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	h.Set("Accept", "application/json")
	h.Set("User-Agent", desktopUA)
	token := strings.TrimSpace(t.AccessToken)
	if token != "" {
		h.Set("Authorization", "Bearer "+token)
	}
	uid := strings.TrimSpace(acc.UID)
	if uid != "" {
		h.Set("X-User-Id", uid)
	}
	if d := strings.TrimSpace(t.Domain); d != "" {
		h.Set("X-Domain", hostFromURL(d))
	} else {
		h.Set("X-Domain", realmDomain)
	}
	h.Set("X-Product", "SaaS") // CN billing sets SaaS
	h.Set("X-Request-ID", wbMessageID())
	// finishing: enterprise id, api key, device token.
	if eid := strings.TrimSpace(t.EnterpriseID); eid != "" {
		h.Set("X-Enterprise-Id", eid)
		h.Set("X-Tenant-Id", eid)
	}
	if strings.HasPrefix(token, "ck_") || strings.HasPrefix(token, "pt_") {
		h.Set("X-API-Key", token)
	}
	if strings.TrimSpace(t.EnterpriseID) == "" {
		if dt := wbDeviceToken(acc, t); dt != "" {
			h.Set("X-Device-Token", dt)
		}
	}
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
