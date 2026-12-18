package main

import "testing"

func TestMapQuotaStatusConcurrent(t *testing.T) {
	// TM.00001041 concurrent-session → 429 with a SHORT cooldown (transient).
	body := []byte(`{"error_code":"TM.00001041","error_msg":"并发会话数已达上限(3个)，请关闭部分会话后重试。"}`)
	st, ra, _ := mapQuotaStatus(400, body)
	if st != 429 {
		t.Fatalf("concurrent-limit 400 should map to 429, got %d", st)
	}
	if ra != 0 {
		t.Fatalf("concurrent-limit has no upstream time hint; want no invented cooldown, got ra=%d", ra)
	}
	// TM.00001050 credits-exhausted → 429 with a LONG cooldown (account out of quota).
	empty := []byte(`{"error_code":"TM.00001050","error_msg":"您的积分已耗尽，请关注活动积分领取活动或者升级套餐"}`)
	st2, ra2, _ := mapQuotaStatus(400, empty)
	if st2 != 429 {
		t.Fatalf("credits-exhausted 400 should map to 429, got %d", st2)
	}
	if ra2 != 0 {
		t.Fatalf("credits-exhausted has no upstream time hint; want no invented cooldown, got ra=%d", ra2)
	}
	// plain 400 stays
	if g, _, _ := mapQuotaStatus(400, []byte(`{"error":"bad"}`)); g != 400 {
		t.Fatalf("plain 400 should stay 400, got %d", g)
	}
	// 401 stays
	if g, _, _ := mapQuotaStatus(401, []byte(`unauthorized`)); g != 401 {
		t.Fatalf("401 stays, got %d", g)
	}
	// generic 429 with no time hint carries no cooldown (never invented)
	if _, ra3, _ := mapQuotaStatus(429, []byte(`{"error":"rate limited"}`)); ra3 != 0 {
		t.Fatalf("generic 429 with no time hint should have ra=0, got %d", ra3)
	}
}
