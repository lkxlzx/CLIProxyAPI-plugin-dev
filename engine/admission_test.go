package engine

import (
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestDoDecodedSizeBoundary(t *testing.T) {
	const limit = 4 << 20
	body := strings.Repeat("x", limit+1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var dst io.Writer = w
		if r.URL.Query().Has("gzip") {
			w.Header().Set("Content-Encoding", "gzip")
			zw := gzip.NewWriter(w)
			defer zw.Close()
			dst = zw
		}
		if r.URL.Path == "/exact" {
			_, _ = io.WriteString(dst, body[:limit])
		} else {
			_, _ = io.WriteString(dst, body)
		}
	}))
	defer srv.Close()
	e := New()
	for _, suffix := range []string{"", "?gzip"} {
		for _, path := range []string{"/exact", "/over"} {
			b, status, err := e.Do(context.Background(), RequestSpec{Method: http.MethodGet, URL: srv.URL + path + suffix})
			if status != 200 || (path == "/exact" && (err != nil || len(b) != limit)) || (path == "/over" && (err == nil || b != nil)) {
				t.Errorf("%s%s: status=%d, bytes=%d, err=%v", path, suffix, status, len(b), err)
			}
		}
	}
}

func TestAdmissionAccountFirstCancellation(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, globalBusy := range []bool{false, true} {
			synctest.Test(t, func(t *testing.T) {
				e := New(WithGlobalConcurrency(1), WithPerAccountConcurrency(1))
				account := e.bucket("busy", "").sem
				busy := account
				if globalBusy {
					busy = e.globalSem
				}
				busy <- struct{}{}
				ctx, cancel := context.WithCancel(context.Background())
				done := make(chan error, 1)
				go func() {
					spec := RequestSpec{URL: "://invalid", BucketKey: "busy", Stream: stream, Decoder: sseDecoder}
					if stream {
						_, err := e.OpenStream(ctx, spec)
						done <- err
					} else {
						_, _, err := e.Do(ctx, spec)
						done <- err
					}
				}()
				synctest.Wait()
				if !globalBusy && len(e.globalSem) != 0 {
					t.Error("a request queued for an account consumed global capacity")
				}
				cancel()
				synctest.Wait()
				select {
				case err := <-done:
					if !errors.Is(err, context.Canceled) {
						t.Errorf("unexpected admission error: %v", err)
					}
				default:
					t.Errorf("stream=%v globalBusy=%v: admission ignored cancellation", stream, globalBusy)
				}
				<-busy
				synctest.Wait()
				if len(account)+len(e.globalSem) != 0 {
					t.Error("admission leaked a slot")
				}
			})
		}
	}
}

func TestStreamBackpressureReleasesSlots(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, strings.Repeat("data: x\n\n", 32))
	}))
	defer srv.Close()
	for _, mode := range []string{"cancel", "idle", "close"} {
		t.Run(mode, func(t *testing.T) {
			idle := time.Duration(0)
			if mode == "idle" {
				idle = 100 * time.Millisecond
			}
			e := New(WithGlobalConcurrency(1), WithPerAccountConcurrency(1), WithIdleTimeout(idle))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			st, err := e.OpenStream(ctx, RequestSpec{URL: srv.URL, Stream: true, Decoder: sseDecoder, BucketKey: "a"})
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			q := st.(*stream).out
			until := time.Now().Add(time.Second)
			for len(q) < cap(q) && time.Now().Before(until) {
				time.Sleep(time.Millisecond)
			}
			if len(q) != cap(q) {
				t.Fatal("stream did not fill its queue")
			}
			switch mode {
			case "cancel":
				cancel()
			case "close":
				_ = st.Close()
				_ = st.Close()
			}
			account := e.bucket("a", "").sem
			until = time.Now().Add(time.Second)
			for len(account)+len(e.globalSem) > 0 && time.Now().Before(until) {
				time.Sleep(time.Millisecond)
			}
			if len(account)+len(e.globalSem) != 0 {
				t.Fatal("blocked pump retained admission slots")
			}
			for range cap(q) {
				_, _ = st.NextEvent()
			}
			_, err = st.NextEvent()
			if (mode == "cancel" && !errors.Is(err, context.Canceled)) || (mode == "idle" && (err == nil || err == io.EOF)) {
				t.Fatalf("wrong terminal error: %v", err)
			}
		})
	}
}
