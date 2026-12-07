package main

// overload_retry_test.go: pins the upstream-capacity mapping. WorkBuddy's
// gateway returns code 10000 / extError.code 502001 / type overloaded_error
// when the model service is saturated; that must surface to CPA as a 429 with
// the server's own retry_after so failover backs off instead of hammering every
// credential in a tight loop.

import (
	"testing"
)

// liveOverloadBody is the exact envelope captured from the gateway.
const liveOverloadBody = `{"code":10000,"msg":"invoke model error","requestId":"01a2505db4407960a69ec9d4270ebf8c","retry_policy":{"retry":true,"retry_after":10},"extError":{"code":"502001","message":"Upstream service temporarily unavailable","param":"","type":"overloaded_error","StatusCode":0,"Request":null,"Response":null}}`

func TestMapQuotaStatus_UpstreamOverload(t *testing.T) {
	cases := []struct {
		name        string
		status      int
		body        string
		wantStatus  int
		wantRetry   int
		mustContain string
	}{
		{
			name:       "live 502001 overloaded_error with retry_after",
			status:     502,
			body:       liveOverloadBody,
			wantStatus: 429,
			wantRetry:  10,
		},
		{
			name:       "503 overload no hint falls back to default",
			status:     503,
			body:       `{"msg":"service unavailable"}`,
			wantStatus: 429,
			wantRetry:  upstreamOverloadDefaultRetryAfter,
		},
		{
			name:       "504 gateway timeout no hint",
			status:     504,
			body:       `{}`,
			wantStatus: 429,
			wantRetry:  upstreamOverloadDefaultRetryAfter,
		},
		{
			name:       "HTTP 200 carrying overloaded_error in body",
			status:     200,
			body:       liveOverloadBody,
			wantStatus: 429,
			wantRetry:  10,
		},
		{
			name:       "flat retry_after field",
			status:     502,
			body:       `{"retry_after":25,"type":"overloaded_error"}`,
			wantStatus: 429,
			wantRetry:  25,
		},
		{
			name:       "camelCase retryAfter",
			status:     503,
			body:       `{"retryAfter":7,"message":"Upstream service temporarily unavailable"}`,
			wantStatus: 429,
			wantRetry:  7,
		},
		{
			name:       "nested under error",
			status:     502,
			body:       `{"error":{"type":"overloaded_error","retry_after":3}}`,
			wantStatus: 429,
			wantRetry:  3,
		},
		{
			name:       "string retry_after",
			status:     502,
			body:       `{"retry_policy":{"retry_after":"12"}}`,
			wantStatus: 429,
			wantRetry:  12,
		},
		{
			name:       "plain text Retry-After",
			status:     503,
			body:       "upstream busy\nRetry-After: 15\n",
			wantStatus: 429,
			wantRetry:  15,
		},
		{
			name:       "absurd retry_after rejected, default used",
			status:     502,
			body:       `{"retry_policy":{"retry_after":999999}}`,
			wantStatus: 429,
			wantRetry:  upstreamOverloadDefaultRetryAfter,
		},
		{
			name:       "fractional retry_after rejected",
			status:     502,
			body:       `{"retry_policy":{"retry_after":2.5}}`,
			wantStatus: 429,
			wantRetry:  upstreamOverloadDefaultRetryAfter,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			gotStatus, gotRetry, _ := mapQuotaStatus(c.status, []byte(c.body))
			if gotStatus != c.wantStatus {
				t.Errorf("status = %d, want %d", gotStatus, c.wantStatus)
			}
			if gotRetry != c.wantRetry {
				t.Errorf("retryAfter = %d, want %d", gotRetry, c.wantRetry)
			}
		})
	}
}

func TestMapQuotaStatus_OverloadDoesNotMaskOtherErrors(t *testing.T) {
	// A genuine 400 must still surface as 400 — the overload branch must not
	// swallow request-shape errors.
	st, ra, _ := mapQuotaStatus(400, []byte(`{"msg":"request param is invalid"}`))
	if st != 400 || ra != 0 {
		t.Fatalf("400 param error = (%d,%d), want (400,0)", st, ra)
	}
	// 401/403 keep their status.
	for _, s := range []int{401, 403} {
		if got, _, _ := mapQuotaStatus(s, []byte(`{"msg":"unauthorized"}`)); got != s {
			t.Errorf("status %d remapped to %d", s, got)
		}
	}
	// CodeArts session-limit keeps its 5s cooldown, unaffected by the new branch.
	if st, ra, _ := mapQuotaStatus(400, []byte("TM.00001041 并发会话数已达上限")); st != 429 || ra != 5 {
		t.Errorf("codearts concurrent = (%d,%d), want (429,5)", st, ra)
	}
}

func TestParseRetryAfterBody_RejectsGarbage(t *testing.T) {
	for _, b := range []string{
		``,
		`not json`,
		`{"retry_policy":{"retry_after":0}}`,
		`{"retry_policy":{"retry_after":-5}}`,
		`{"retry_policy":{"retry_after":"soon"}}`,
	} {
		if n, ok := parseRetryAfterBody([]byte(b)); ok {
			t.Errorf("parseRetryAfterBody(%q) = %d,true; want ok=false", b, n)
		}
	}
}
