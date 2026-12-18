package main

import "testing"

func TestMapQuotaStatusClampsOKTo502(t *testing.T) {
	// A NON-client-shape embedded error on HTTP-200 must become a real failure.
	st, _, msg := mapQuotaStatus(200, []byte(`{"error_code":"SOME.ERROR","error_msg":"unexpected upstream glitch"}`))
	if st < 400 {
		t.Fatalf("status = %d, want >=400 (clamped)", st)
	}
	if msg == "" {
		t.Fatal("empty message")
	}
	// Genuine concurrent-limit still maps to 429; without an upstream time hint
	// no cooldown is invented (ra==0).
	st2, ra2, _ := mapQuotaStatus(200, []byte(`{"error_code":"TM.00001041","error_msg":"并发会话数已达上限(3个)"}`))
	if st2 != 429 || ra2 != 0 {
		t.Fatalf("concurrent: status=%d ra=%d, want 429/0", st2, ra2)
	}
}

// Client-shape errors must surface 400 without failover (hub #794): every
// account rejects the same body, so burning accounts only turns 400 into 502.
func TestMapQuotaStatusClientShapeIs400(t *testing.T) {
	for _, body := range []string{
		`The request param is invalid, Please check it`,
		`{"error_code":"invalid_param","error_msg":"The request param is invalid, Please check it"}`,
		`{"error":"request model is not multimodal"}`,
		`{"error":"Tool function cannot empty"}`,
	} {
		st, ra, _ := mapQuotaStatus(200, []byte(body)) // preflight passes 200
		if st != 400 {
			t.Fatalf("body=%q -> status %d, want 400", body, st)
		}
		if ra != 0 {
			t.Fatalf("body=%q -> retryAfter %d, want 0", body, ra)
		}
	}
	// A real upstream HTTP 400 with a known client message stays 400.
	if st, _, _ := mapQuotaStatus(400, []byte(`{"error_msg":"The request param is invalid"}`)); st != 400 {
		t.Fatalf("http400 client-shape -> %d", st)
	}
}
