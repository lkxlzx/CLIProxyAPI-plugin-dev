package wb_cn

// id_lifecycle_test.go: pins the dynamic-ID algorithms reversed from the
// 2026-12-08 / 2026-12-09 captures. See WorkBuddy-动态ID算法逆向报告.md.

import (
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
)

// TestConvReqIDIsPerConversation covers the 45-request conversation: the real
// client carries exactly ONE x-conversation-request-id for the whole session.
func TestConvReqIDIsPerConversation(t *testing.T) {
	const conv = "conv-lifecycle-1111-4222-8333-444444444444"
	acc := caAcc()

	var first string
	for i := 0; i < 5; i++ {
		h := chatHdrFor(t, acc, conv)
		got := h.Get("X-Conversation-Request-Id")
		if first == "" {
			first = got
			continue
		}
		if got != first {
			t.Fatalf("turn %d: conv-request-id = %q, want the session value %q", i, got, first)
		}
	}
	// It must still be a UUIDv7-shaped 32-hex id.
	if len(first) != 32 || first[12] != '7' {
		t.Errorf("conv-request-id = %q, want a 32-hex UUIDv7", first)
	}
}

// TestRequestIDChangesEveryTurn is the counterpart: request/message ids are
// per-request even inside one conversation.
func TestRequestIDChangesEveryTurn(t *testing.T) {
	const conv = "conv-lifecycle-2222-4222-8333-555555555555"
	acc := caAcc()
	seen := map[string]bool{}
	for i := 0; i < 5; i++ {
		h := chatHdrFor(t, acc, conv)
		rid := h.Get("X-Request-Id")
		if seen[rid] {
			t.Fatalf("turn %d repeated request id %q", i, rid)
		}
		seen[rid] = true
		if h.Get("X-Conversation-Message-Id") != rid {
			t.Error("message id must equal request id")
		}
	}
}

// TestNewConversationIsUUIDv4 pins the desktop main conversation shape: 169
// captured main requests reuse UUIDv4 conversation ids, while only the one-shot
// title calls use a v7 id. A body-level conversation_id is a host control, not a
// wire conversation.
func TestNewConversationIsUUIDv4(t *testing.T) {
	acc := caAcc()
	body := []byte(`{"model":"deepseek-v4.1-flash","messages":[{"role":"user","content":"hi"}]}`)
	spec, err := (Core{}).SpecChat(acc, body, "deepseek-v4.1-flash", true)
	if err != nil {
		t.Fatalf("SpecChat: %v", err)
	}
	id := spec.Headers.Get("X-Conversation-Id")
	plain := strings.ReplaceAll(id, "-", "")
	if len(plain) != 32 {
		t.Fatalf("conversation id = %q, want a dashed uuid", id)
	}
	if plain[12] != '4' {
		t.Errorf("conversation id version = %c, want 4 (desktop main conversations)", plain[12])
	}
	if v := spec.Headers.Get("X-Conversation-Request-Id"); len(v) != 32 || v[12] != '7' {
		t.Errorf("conversation-request-id = %q, want a 32-hex UUIDv7", v)
	}
}

// TestDeviceTokenStableWithinWindow proves the 5-minute rotation model: two
// calls inside one window produce a byte-identical token, which is what the
// capture shows (192 requests sharing one token).
func TestDeviceTokenStableWithinWindow(t *testing.T) {
	a := wbSyntheticDeviceToken("workbuddy-cn|rotation")
	b := wbSyntheticDeviceToken("workbuddy-cn|rotation")
	if a != b {
		t.Error("token must be stable within a rotation window")
	}
}

// TestDeviceTokenSegmentLengths pins the re-measured distribution.
func TestDeviceTokenSegmentLengths(t *testing.T) {
	tok := wbSyntheticDeviceToken("workbuddy-cn|lengths")
	parts := strings.Split(strings.TrimPrefix(tok, "v3:"), "#")
	if len(parts) != 3 {
		t.Fatalf("segments = %d, want 3", len(parts))
	}
	if parts[1] != "0" {
		t.Errorf("seg1 = %q, want the literal \"0\"", parts[1])
	}
	seg0, err := base64.StdEncoding.DecodeString(parts[0])
	if err != nil {
		t.Fatalf("seg0 base64: %v", err)
	}
	switch len(seg0) {
	case 533, 537, 541:
	default:
		t.Errorf("seg0 len = %d, want 533/537/541", len(seg0))
	}
	seg2, err := base64.StdEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatalf("seg2 base64: %v", err)
	}
	if len(seg2) != 352 {
		t.Errorf("seg2 len = %d, want 352", len(seg2))
	}
}

// TestSessionIDsDistinct checks trace/parent are two different values drawn once
// per INTERACTION (conversation-request-id), not once per conversation.
func TestSessionIDsDistinct(t *testing.T) {
	const interaction = "01a25d442cd77fa5a460eebe95447f0f"
	trace, parent := wbSessionIDs(interaction)
	if trace == "" || parent == "" {
		t.Fatal("interaction ids must all be set")
	}
	if trace == parent {
		t.Error("trace / parent must be two distinct values")
	}
	if len(trace) != 32 || len(parent) != 16 {
		t.Errorf("lengths: trace=%d parent=%d", len(trace), len(parent))
	}
	// Second call returns the same pair.
	t2, p2 := wbSessionIDs(interaction)
	if t2 != trace || p2 != parent {
		t.Error("ids must be stable within one interaction")
	}
	// A different interaction gets a different pair.
	t3, p3 := wbSessionIDs("01a25d4e060772408048182a1c9b2c03")
	if t3 == trace || p3 == parent {
		t.Error("a new interaction must not reuse the previous trace/parent")
	}
}

// The token's embedded timestamp sits 100–120 s past its window start, and the
// offset is stable for a whole window (a cached token reports one instant).
func TestDeviceTokenDriftWindow(t *testing.T) {
	const seed = "workbuddy-cn|drift-test"
	tok := wbSyntheticDeviceToken(seed)
	seg0, _, _ := decodeV3(t, tok)

	ms := int64(0)
	for i := 0; i < 6; i++ {
		ms = ms<<8 | int64(seg0[3+i])
	}
	// The stamped instant is windowStart + drift, so the window it belongs to is
	// the one whose start is 100..120 s earlier — derive it from the stamp minus
	// the drift, not from ms itself (ms can sit past a boundary).
	stampSec := ms / 1000
	windowStart := (stampSec - int64(wbTokenDriftMinSeconds)) / int64(wbTokenWindowSeconds) *
		int64(wbTokenWindowSeconds)
	offset := stampSec - windowStart

	if offset < wbTokenDriftMinSeconds || offset > wbTokenDriftMaxSeconds {
		t.Errorf("drift = %ds, want %d..%d", offset, wbTokenDriftMinSeconds, wbTokenDriftMaxSeconds)
	}

	// Same window → identical token (cached).
	if again := wbSyntheticDeviceToken(seed); again != tok {
		t.Error("token must be byte-identical within one window")
	}

	// Drift is deterministic per window, so different windows spread out.
	seen := map[int64]bool{}
	for w := 0; w < 64; w++ {
		seen[wbTokenDriftSeconds(fmt.Sprintf("%s|w%d", seed, w))] = true
	}
	if len(seen) < 5 {
		t.Errorf("drift barely varies across windows: %d distinct values in 64", len(seen))
	}
	for v := range seen {
		if v < wbTokenDriftMinSeconds || v > wbTokenDriftMaxSeconds {
			t.Errorf("drift out of range: %d", v)
		}
	}
}
