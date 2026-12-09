package wb_cn

// fp_v3compare_test.go: side-by-side structural comparison against a captured
// real token. Set WB_REAL_DEVICE_TOKEN to a token from the live client to enable.
// Without it the test is skipped (no hard-coded secrets in repo).

import (
	"encoding/base64"
	"os"
	"strings"
	"testing"
)

func tokenShape(t *testing.T, tok string) (seg0Len, seg2Len int, seg1 string, zeroPrefix bool, ts int64) {
	t.Helper()
	parts := strings.Split(strings.TrimPrefix(tok, "v3:"), "#")
	if len(parts) != 3 {
		t.Fatalf("bad segment count %d", len(parts))
	}
	s0, err := base64.StdEncoding.DecodeString(parts[0])
	if err != nil {
		t.Fatalf("seg0 b64: %v", err)
	}
	s2, err := base64.StdEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatalf("seg2 b64: %v", err)
	}
	for i := 0; i < 6; i++ {
		ts = ts<<8 | int64(s0[3+i])
	}
	return len(s0), len(s2), parts[1], s0[0] == 0 && s0[1] == 0 && s0[2] == 0, ts
}

func TestCompareWithRealToken(t *testing.T) {
	real := strings.TrimSpace(os.Getenv("WB_REAL_DEVICE_TOKEN"))
	if real == "" {
		t.Skip("set WB_REAL_DEVICE_TOKEN to compare against a live capture")
	}

	r0, r2, r1, rzero, rts := tokenShape(t, real)
	syn := wbSyntheticDeviceToken("workbuddy-cn|compare")
	s0, s2, s1, szero, sts := tokenShape(t, syn)

	t.Logf("real  seg0=%d seg2=%d seg1=%q zero=%v ts=%d", r0, r2, r1, rzero, rts)
	t.Logf("synth seg0=%d seg2=%d seg1=%q zero=%v ts=%d", s0, s2, s1, szero, sts)

	if r1 != "0" || s1 != "0" {
		t.Errorf("seg1 mismatch: real=%q synth=%q", r1, s1)
	}
	if rzero != szero {
		t.Errorf("zero-prefix mismatch: real=%v synth=%v", rzero, szero)
	}
	// Length families must overlap.
	realSeg0OK := r0 == wbSeg0Base || r0 == wbSeg0Short || r0 == wbSeg0Long
	synSeg0OK := s0 == wbSeg0Base || s0 == wbSeg0Short || s0 == wbSeg0Long
	if !realSeg0OK || !synSeg0OK {
		t.Errorf("seg0 outside observed family: real=%d synth=%d", r0, s0)
	}
	realSeg2OK := r2 == wbSeg2Len
	synSeg2OK := s2 == wbSeg2Len
	if !realSeg2OK || !synSeg2OK {
		t.Errorf("seg2 outside observed family: real=%d synth=%d", r2, s2)
	}
	// Timestamps both plausible (ms since epoch, ~2025+).
	const minMS = 1_700_000_000_000
	if rts < minMS || sts < minMS {
		t.Errorf("implausible timestamp: real=%d synth=%d", rts, sts)
	}
}
