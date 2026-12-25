package engine

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestDoBasic(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Test") != "1" {
			t.Errorf("header not forwarded")
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	e := New()
	h := http.Header{}
	h.Set("X-Test", "1")
	body, status, err := e.Do(context.Background(), RequestSpec{Method: "GET", URL: srv.URL, Headers: h})
	if err != nil || status != 200 || string(body) != `{"ok":true}` {
		t.Fatalf("Do: status=%d body=%s err=%v", status, body, err)
	}
}

func TestSignerApplied(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Sig") != "signed" {
			t.Errorf("signer not applied")
		}
	}))
	defer srv.Close()
	e := New()
	_, _, err := e.Do(context.Background(), RequestSpec{
		Method: "GET", URL: srv.URL,
		Signer: func(req *http.Request, body []byte) error { req.Header.Set("X-Sig", "signed"); return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A slow account (bucket A) must not starve a fast account (bucket B).
func TestBucketIsolation(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
	}))
	defer slow.Close()
	fast := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer fast.Close()

	e := New(WithPerAccountConcurrency(1), WithGlobalConcurrency(4))
	// occupy slow bucket
	go e.Do(context.Background(), RequestSpec{Method: "GET", URL: slow.URL, BucketKey: "slow"})
	time.Sleep(20 * time.Millisecond)

	start := time.Now()
	_, _, err := e.Do(context.Background(), RequestSpec{Method: "GET", URL: fast.URL, BucketKey: "fast"})
	took := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	if took > 150*time.Millisecond {
		t.Fatalf("fast bucket blocked by slow bucket: took %v", took)
	}
}

func TestDoCachedSingleflight(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		time.Sleep(50 * time.Millisecond)
		_, _ = w.Write([]byte("x"))
	}))
	defer srv.Close()
	e := New()
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, _ = e.DoCached(context.Background(), "k1", RequestSpec{Method: "GET", URL: srv.URL})
		}()
	}
	wg.Wait()
	if got := atomic.LoadInt32(&hits); got != 1 {
		t.Fatalf("singleflight: want 1 upstream hit, got %d", got)
	}
}

func sseDecoder(r *bufio.Reader) ([]byte, error) {
	for {
		line, err := r.ReadString('\n')
		if len(line) > 0 {
			line = strings.TrimRight(line, "\r\n")
			if strings.HasPrefix(line, "data:") {
				return []byte(strings.TrimSpace(line[5:])), nil
			}
			if line == "" {
				continue
			}
			continue
		}
		if err != nil {
			return nil, err
		}
	}
}

func TestOpenStreamFirstEventFast(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		_, _ = w.Write([]byte("data: ev1\n\n"))
		fl.Flush()
		time.Sleep(1 * time.Second) // slow tail
		_, _ = w.Write([]byte("data: ev2\n\n"))
		fl.Flush()
	}))
	defer srv.Close()
	e := New()
	start := time.Now()
	st, err := e.OpenStream(context.Background(), RequestSpec{Method: "GET", URL: srv.URL, Stream: true, Decoder: sseDecoder})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ev, err := st.NextEvent()
	if err != nil {
		t.Fatal(err)
	}
	if string(ev) != "ev1" {
		t.Fatalf("first event=%q", ev)
	}
	// The slow tail is 1s, so a streaming implementation returns the first
	// event in a few ms while a buffering one takes >=1s. 500ms leaves ample
	// room for -race/CI scheduling jitter (200ms was flaky at ~225ms).
	if took := time.Since(start); took > 500*time.Millisecond {
		t.Fatalf("first event not fast: %v", took)
	}
}

func TestStreamIdleTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: ev1\n\n"))
		w.(http.Flusher).Flush()
		time.Sleep(2 * time.Second) // stall past idle
	}))
	defer srv.Close()
	e := New(WithIdleTimeout(200 * time.Millisecond))
	st, err := e.OpenStream(context.Background(), RequestSpec{Method: "GET", URL: srv.URL, Stream: true, Decoder: sseDecoder})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.NextEvent(); err != nil {
		t.Fatalf("first event err: %v", err)
	}
	start := time.Now()
	_, err = st.NextEvent()
	if err == nil {
		t.Fatal("expected idle error")
	}
	if time.Since(start) > 800*time.Millisecond {
		t.Fatalf("idle timeout not honored: %v", time.Since(start))
	}
}

func TestOpenStreamUpstreamError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(429)
		_, _ = w.Write([]byte(`{"error":"rate"}`))
	}))
	defer srv.Close()
	e := New()
	_, err := e.OpenStream(context.Background(), RequestSpec{Method: "GET", URL: srv.URL, Stream: true, Decoder: sseDecoder})
	ue, ok := err.(*UpstreamError)
	if !ok || ue.Status != 429 {
		t.Fatalf("want UpstreamError 429, got %v", err)
	}
}

var _ = fmt.Sprintf
var _ = io.EOF
