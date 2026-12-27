package main

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/feature/schedule"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

func TestStreamQuotaLeaseHandoff(t *testing.T) {
	for _, mode := range []string{"complete", "disconnect", "preflight-error"} {
		t.Run(mode, func(t *testing.T) {
			const index = "stream-quota"
			doc := []byte(`{"provider":"workbuddy","account":{"uid":"fixture"},"token_quota":{"enabled":true,"period":"total","limit_tokens":8192}}`)
			entered, resume, closed := make(chan struct{}), make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(resume) })
			defer unblock()
			var first sync.Once
			prev := shared.StoreDirOverride()
			shared.SetStoreDirOverride(t.TempDir())
			t.Cleanup(func() { shared.InjectHost(nil); shared.SetStoreDirOverride(prev) })
			shared.InjectHost(func(method string, _ []byte) ([]byte, error) {
				switch method {
				case "host.auth.get":
					return shared.OK(hostauth.HostAuthGetResp{AuthIndex: index, Name: "stream.json", JSON: doc})
				case "host.auth.list":
					return shared.OK(map[string]any{"files": []hostauth.HostAuthEntry{}})
				case "host.stream.emit":
					first.Do(func() { close(entered); <-resume })
					if mode == "disconnect" {
						return nil, errors.New("client disconnected")
					}
				case "host.stream.close":
					close(closed)
				default:
					return nil, errors.New("unexpected host method")
				}
				return shared.OK(true)
			})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if mode == "preflight-error" {
					w.WriteHeader(http.StatusBadGateway)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
			}))
			defer srv.Close()
			spec := &engine.RequestSpec{Method: http.MethodGet, URL: srv.URL, Stream: true, Decoder: shared.SSEDecoder}
			admit := func() (*schedule.QuotaLease, int, string) { return schedule.AdmitTokenQuota(index, "m", nil) }
			lease, _, msg := admit()
			if lease == nil || msg != "" {
				t.Fatalf("initial admission: %s", msg)
			}
			defer lease.Release()
			taken := false
			_, err := runStreamWithLease(nil, "stream", spec, index, "m", func() *schedule.QuotaLease {
				taken = true
				return lease
			})
			if err != nil || taken != (mode != "preflight-error") {
				t.Fatalf("handoff: taken=%v err=%v", taken, err)
			}
			if !taken {
				return // caller retains responsibility on preflight failure
			}
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("stream did not reach host")
			}
			other, retry, msg := admit()
			if other != nil || retry == 0 || msg == "" {
				other.Release()
				t.Error("stream released the only reservation before pump completion")
			}
			unblock()
			select {
			case <-closed:
			case <-time.After(3 * time.Second):
				t.Fatal("host stream not closed")
			}
			// The pump releases its lease just after host.stream.close returns.
			deadline := time.Now().Add(3 * time.Second)
			for {
				next, _, msg := admit()
				if next != nil {
					next.Release()
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("stream leaked reservation: %s", msg)
				}
				time.Sleep(time.Millisecond)
			}
		})
	}
}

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
