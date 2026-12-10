package wb_cn

// fp_v3format_test.go: pins the synthetic X-Device-Token to the byte layout
// measured from the real TuringShield SDK (85 samples, 2026-12-07). If the
// official format shifts, these assertions are the tripwire.

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"
)

// splitV3Raw splits a v3 token into raw bytes. It returns nil segments when the
// token is not a well-formed v3 string, so callers can compare without a
// *testing.T.
func splitV3Raw(tok string) (seg0 []byte, seg1 string, seg2 []byte) {
	if !strings.HasPrefix(tok, "v3:") {
		return nil, "", nil
	}
	parts := strings.Split(tok[3:], "#")
	if len(parts) != 3 {
		return nil, "", nil
	}
	s0, err0 := base64.StdEncoding.DecodeString(parts[0])
	s2, err2 := base64.StdEncoding.DecodeString(parts[2])
	if err0 != nil || err2 != nil {
		return nil, "", nil
	}
	return s0, parts[1], s2
}

// decodeV3 splits a v3 token into its raw segments.
func decodeV3(t *testing.T, tok string) (seg0 []byte, seg1 string, seg2 []byte) {
	t.Helper()
	if !strings.HasPrefix(tok, "v3:") {
		t.Fatalf("token missing v3: prefix: %q", tok)
	}
	parts := strings.Split(tok[3:], "#")
	if len(parts) != 3 {
		t.Fatalf("expected 3 #-separated segments, got %d", len(parts))
	}
	var err error
	if seg0, err = base64.StdEncoding.DecodeString(parts[0]); err != nil {
		t.Fatalf("seg0 not standard base64: %v", err)
	}
	if seg2, err = base64.StdEncoding.DecodeString(parts[2]); err != nil {
		t.Fatalf("seg2 not standard base64: %v", err)
	}
	return seg0, parts[1], seg2
}

func TestSyntheticDeviceTokenShape(t *testing.T) {
	tok := wbSyntheticDeviceToken("workbuddy-cn|unit-test-uid")
	seg0, seg1, seg2 := decodeV3(t, tok)

	// seg1 is always the literal "0" in the real SDK.
	if seg1 != "0" {
		t.Errorf("seg1 = %q, want \"0\"", seg1)
	}

	// seg0 length must be one of the three observed values.
	// Live envelope 2026-12-10 (171 tokens): 533 and 537 only.
	if len(seg0) != wbSeg0Base && len(seg0) != wbSeg0Long {
		t.Errorf("seg0 len = %d, want %d or %d", len(seg0), wbSeg0Base, wbSeg0Long)
	}

	// seg2 is a constant 352 B in every captured sample (436/436, 2026-12-09).
	if len(seg2) != wbSeg2Len {
		t.Errorf("seg2 len = %d, want %d", len(seg2), wbSeg2Len)
	}

	// Header bytes 0..2 are zero; the 6-byte timestamp starts at byte 3.
	if seg0[0] != 0 || seg0[1] != 0 || seg0[2] != 0 {
		t.Errorf("seg0[0:3] = % x, want 00 00 00", seg0[:3])
	}
}

func TestSyntheticDeviceTokenTimestamp(t *testing.T) {
	before := time.Now().UnixMilli()
	tok := wbSyntheticDeviceToken("workbuddy-cn|ts-check")
	after := time.Now().UnixMilli()

	seg0, _, _ := decodeV3(t, tok)
	var ms int64
	for i := 0; i < 6; i++ {
		ms = ms<<8 | int64(seg0[3+i])
	}

	// The stamp is pinned to the CURRENT 5-minute window start, because the real
	// client mints one token per window and reuses it. The capture shows the
	// embedded time running 0–19 s behind the requests that carry it, so assert
	// the stamp sits inside the window that contains "now".
	_ = after
	windowStart := before / int64(wbTokenWindowSeconds) / 1000 * int64(wbTokenWindowSeconds) * 1000
	windowEnd := windowStart + int64(wbTokenWindowSeconds)*1000
	if ms < windowStart || ms >= windowEnd {
		t.Errorf("embedded timestamp %d outside window [%d, %d)", ms, windowStart, windowEnd)
	}
}

func TestSyntheticDeviceTokenVersionRead(t *testing.T) {
	tok := wbSyntheticDeviceToken("workbuddy-cn|ver-check")
	seg0, _, _ := decodeV3(t, tok)

	// Reading the first 4 bytes big-endian must yield the version 1, exactly
	// as the server would parse the real payload.
	v := uint32(seg0[0])<<24 | uint32(seg0[1])<<16 | uint32(seg0[2])<<8 | uint32(seg0[3])
	if v != 1 {
		t.Errorf("BE uint32 @0 = %d, want 1", v)
	}
}

func TestSyntheticDeviceTokenStableBody(t *testing.T) {
	// Same seed -> same body bytes (only the timestamp differs).
	a := wbSyntheticDeviceToken("workbuddy-cn|stable")
	time.Sleep(2 * time.Millisecond)
	b := wbSyntheticDeviceToken("workbuddy-cn|stable")

	sa, _, za := decodeV3(t, a)
	sb, _, zb := decodeV3(t, b)

	if len(sa) != len(sb) {
		t.Fatalf("seg0 len differs for same seed: %d vs %d", len(sa), len(sb))
	}
	// Bytes 0..2 zero, 3..8 timestamp; compare from 9 onward.
	if string(sa[9:]) != string(sb[9:]) {
		t.Error("seg0 filler not stable for the same seed")
	}
	if string(za) != string(zb) {
		t.Error("seg2 not stable for the same seed")
	}
}

func TestSyntheticDeviceTokenDistinctPerAccount(t *testing.T) {
	a := wbSyntheticDeviceToken("workbuddy-cn|account-A")
	b := wbSyntheticDeviceToken("workbuddy-cn|account-B")

	sa, _, za := decodeV3(t, a)
	sb, _, zb := decodeV3(t, b)

	if string(za) == string(zb) {
		t.Error("seg2 identical across different accounts")
	}
	// Filler (post-header) must differ.
	if len(sa) > 9 && len(sb) > 9 && string(sa[9:]) == string(sb[9:]) {
		t.Error("seg0 filler identical across different accounts")
	}
}

func TestSyntheticDeviceTokenStandardBase64(t *testing.T) {
	tok := wbSyntheticDeviceToken("workbuddy-cn|b64")
	body := tok[3:]
	parts := strings.Split(body, "#")

	// Standard base64 uses '+' and '/' and '=' padding — not URL-safe.
	for i, p := range []string{parts[0], parts[2]} {
		if strings.ContainsAny(p, "-_") {
			t.Errorf("seg%d contains URL-safe chars", i)
		}
		re := base64.StdEncoding.EncodeToString(mustB64(t, p))
		if re != p {
			t.Errorf("seg%d is not canonical standard base64", i)
		}
	}
}

func mustB64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	return b
}
