package main

import "testing"

func TestCreditsExhaustedClassification(t *testing.T) {
	cases := []struct {
		body       string
		wantStatus int
		wantRA     int // expected retryAfter seconds (0 = none)
	}{
		{`{"error_code":"TM.00001050","error_msg":"您的积分已耗尽"}`, 429, 0},
		{`{"error_msg":"积分不足，请充值"}`, 429, 0},
		{`{"error":"credits exhausted"}`, 429, 0},
		{`{"error":"insufficient credits for this model"}`, 429, 0},
		{`{"error":"out of quota"}`, 429, 0},
	}
	for _, c := range cases {
		st, ra, _ := mapQuotaStatus(200, []byte(c.body))
		if st != c.wantStatus || ra != c.wantRA {
			t.Fatalf("body=%q -> (%d,%d), want (%d,%d)", c.body, st, ra, c.wantStatus, c.wantRA)
		}
	}
}

// A bare "insufficient" must NOT be parked as credits-exhausted (300s): it is
// often a permission/quota wording and would take a healthy account offline.
func TestBareInsufficientNotCreditExhausted(t *testing.T) {
	for _, body := range []string{
		`{"error":"insufficient permission to access model"}`,
		`{"error":"insufficient quota for this request"}`,
	} {
		st, ra, msg := mapQuotaStatus(200, []byte(body))
		if ra == 300 || containsAny(msg, "credits exhausted") {
			t.Fatalf("body=%q wrongly classified as credits-exhausted: st=%d ra=%d msg=%q", body, st, ra, msg)
		}
	}
}
