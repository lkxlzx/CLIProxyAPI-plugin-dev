package engine

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// Defaults for the engine.
const (
	defaultTimeout     = 30 * time.Second
	defaultIdleTimeout = 60 * time.Second // streaming: no event within this → abort
	defaultGlobalConc  = 256
	defaultPerAcctConc = 16
)

// Engine is the single network I/O layer: per-account concurrency buckets +
// connection reuse + timeouts + streaming pipeline + singleflight.
// It is provider-agnostic; provider specifics come via RequestSpec callbacks.
type Engine struct {
	globalSem   chan struct{}
	perAcct     sync.Map // bucketKey -> *acctBucket
	perAcctConc int

	idleTimeout time.Duration
	sf          singleflightGroup
}

type acctBucket struct {
	sem chan struct{}

	mu        sync.Mutex
	proxyURL  string
	transport *http.Transport
}

// getTransport returns the bucket's transport, rebuilding it if the configured
// proxy has changed since the bucket was created (so editing an account's
// proxy_url takes effect WITHOUT a plugin restart). The semaphore is preserved.
func (b *acctBucket) getTransport(proxyURL string) *http.Transport {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.transport == nil || b.proxyURL != proxyURL {
		if b.transport != nil {
			b.transport.CloseIdleConnections()
		}
		b.transport = newTransport(proxyURL)
		b.proxyURL = proxyURL
	}
	return b.transport
}

// Option configures the engine.
type Option func(*Engine)

func WithGlobalConcurrency(n int) Option {
	return func(e *Engine) { e.globalSem = make(chan struct{}, n) }
}
func WithPerAccountConcurrency(n int) Option {
	return func(e *Engine) { e.perAcctConc = n }
}
func WithIdleTimeout(d time.Duration) Option { return func(e *Engine) { e.idleTimeout = d } }

// New builds an Engine with sane defaults.
func New(opts ...Option) *Engine {
	e := &Engine{
		globalSem:   make(chan struct{}, defaultGlobalConc),
		perAcctConc: defaultPerAcctConc,
		idleTimeout: defaultIdleTimeout,
	}
	for _, o := range opts {
		o(e)
	}
	if e.globalSem == nil {
		e.globalSem = make(chan struct{}, defaultGlobalConc)
	}
	return e
}

// codeartsPerAcctConc caps concurrency for one CodeArts account. The upstream
// rejects a 4th simultaneous session on the same account (concurrent-session
// limit TM.00001041 = 3). The global default of 16 would therefore trip the
// upstream limit and cause needless failover storms; 2 leaves headroom under the
// cap while still allowing a little parallelism.
const codeartsPerAcctConc = 2

// bucket returns the per-account bucket for key, creating it lazily.
func (e *Engine) bucket(key string, proxyURL string) *acctBucket {
	if v, ok := e.perAcct.Load(key); ok {
		return v.(*acctBucket)
	}
	conc := e.perAcctConc
	if strings.HasPrefix(key, "codearts|") && conc > codeartsPerAcctConc {
		conc = codeartsPerAcctConc
	}
	b := &acctBucket{
		sem:      make(chan struct{}, conc),
		proxyURL: proxyURL,
	}
	actual, _ := e.perAcct.LoadOrStore(key, b)
	return actual.(*acctBucket)
}

const maxResponseBytes = 4 << 20

// ErrResponseTooLarge indicates the decoded response exceeded the buffering limit.
var ErrResponseTooLarge = errors.New("engine: decoded response exceeds 4 MiB size limit")

// acquire always takes the account slot first: a saturated account must never
// consume global capacity while waiting for its own queue to drain.
func (e *Engine) acquire(ctx context.Context, spec RequestSpec) (*acctBucket, func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	key := spec.BucketKey
	if key == "" {
		key = "_global"
	}
	b := e.bucket(key, spec.ProxyURL)
	select {
	case b.sem <- struct{}{}:
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
	select {
	case e.globalSem <- struct{}{}:
		return b, func() { <-e.globalSem; <-b.sem }, nil
	case <-ctx.Done():
		<-b.sem
		return nil, nil, ctx.Err()
	}
}

// Do performs a non-streaming request. Returns raw body + status (status>=400
// is NOT an error here — caller/CPA classifies the returned body).
func (e *Engine) Do(ctx context.Context, spec RequestSpec) (body []byte, status int, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	b, release, err := e.acquire(ctx, spec)
	if err != nil {
		return nil, 0, err
	}
	defer release()

	req, err := e.buildRequest(ctx, spec)
	if err != nil {
		return nil, 0, err
	}
	client := &http.Client{Transport: b.getTransport(spec.ProxyURL), Timeout: pickTimeout(spec.Timeout)}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	decoded, err := decodeResponseBody(resp)
	if err != nil {
		return nil, resp.StatusCode, err
	}
	raw, err := io.ReadAll(io.LimitReader(decoded, maxResponseBytes+1))
	if len(raw) > maxResponseBytes {
		return nil, resp.StatusCode, ErrResponseTooLarge
	}
	if err != nil {
		return nil, resp.StatusCode, err
	}
	return raw, resp.StatusCode, nil
}

// decodeResponseBody transparently decompresses the response body according to
// Content-Encoding. Callers set Accept-Encoding explicitly (gzip/deflate/br), so
// Go's transport does NOT auto-decompress; this restores decoded bytes.
//
// Mapping mirrors the reference client: gzip→gzip, deflate→zlib, br→brotli.
// "compress"/identity/unknown encodings fall through to the raw body (we do not
// claim to decode them). A gzip/deflate init failure is a real error — returning
// the compressed bytes would hand the caller garbage.
func decodeResponseBody(resp *http.Response) (io.Reader, error) {
	switch strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Encoding"))) {
	case "gzip":
		zr, err := gzip.NewReader(resp.Body)
		if err != nil {
			return nil, fmt.Errorf("gzip decode init: %w", err)
		}
		return zr, nil
	case "deflate":
		zr, err := zlib.NewReader(resp.Body)
		if err != nil {
			return nil, fmt.Errorf("deflate decode init: %w", err)
		}
		return zr, nil
	case "br":
		return brotli.NewReader(resp.Body), nil
	default:
		return resp.Body, nil
	}
}

// DoCached is Do with singleflight merging keyed by key (e.g. credits/models).
// Concurrent calls with the same key share one upstream round-trip.
func (e *Engine) DoCached(ctx context.Context, key string, spec RequestSpec) (body []byte, status int, err error) {
	if key == "" {
		return e.Do(ctx, spec)
	}
	type res struct {
		body   []byte
		status int
		err    error
	}
	v, _ := e.sf.Do(key, func() (any, error) {
		b, s, err := e.Do(ctx, spec)
		return res{b, s, err}, nil
	})
	r := v.(res)
	return r.body, r.status, r.err
}

// OpenStream performs a streaming request and returns a Stream that yields
// decoded events. A reader goroutine reads→decodes→buffers so the first event
// surfaces fast; an idle timeout aborts a stalled stream.
func (e *Engine) OpenStream(ctx context.Context, spec RequestSpec) (Stream, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if !spec.Stream || spec.Decoder == nil {
		return nil, fmt.Errorf("OpenStream requires Stream=true and a Decoder")
	}
	b, release, err := e.acquire(ctx, spec)
	if err != nil {
		return nil, err
	}
	// Transfer ownership to the pump only once stream setup succeeds.
	defer func() {
		if release != nil {
			release()
		}
	}()
	req, err := e.buildRequest(ctx, spec)
	if err != nil {
		return nil, err
	}
	// Streaming: no overall client timeout; idle watchdog instead.
	client := &http.Client{Transport: b.getTransport(spec.ProxyURL)}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		body, derr := decodeResponseBody(resp)
		if derr != nil || body == nil {
			body = resp.Body // decode init failed: read raw for diagnostics, never nil
		}
		raw, _ := io.ReadAll(io.LimitReader(body, 1<<18))
		_ = resp.Body.Close()
		// Surface upstream body+status so caller can classify (429 → failover).
		return nil, &UpstreamError{Status: resp.StatusCode, Body: raw}
	}

	decBody, err := decodeResponseBody(resp)
	if err != nil {
		_ = resp.Body.Close()
		return nil, err
	}
	streamCtx, cancel := context.WithCancelCause(ctx)
	s := &stream{
		raw:     bufio.NewReaderSize(decBody, 64<<10),
		body:    resp.Body,
		decoder: spec.Decoder,
		idle:    e.idleTimeout,
		ctx:     streamCtx,
		cancel:  cancel,
		out:     make(chan []byte, 8),
		release: release,
	}
	release = nil
	s.lastEvent = time.Now()
	go s.pump()
	go s.watchdog()
	return s, nil
}

func (e *Engine) buildRequest(ctx context.Context, spec RequestSpec) (*http.Request, error) {
	var rd io.Reader
	if spec.Body != nil {
		rd = bytes.NewReader(spec.Body)
	}
	req, err := http.NewRequestWithContext(ctx, spec.Method, spec.URL, rd)
	if err != nil {
		return nil, err
	}
	for k, vs := range spec.Headers {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	if spec.Signer != nil {
		if err := spec.Signer(req, spec.Body); err != nil {
			return nil, fmt.Errorf("sign request: %w", err)
		}
	}
	return req, nil
}

func newTransport(proxyURL string) *http.Transport {
	t := &http.Transport{
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: time.Second,
		// We set Accept-Encoding per-product (gzip/br/deflate) ourselves and
		// decode gzip in decodeResponseBody; disable Go's transparent handling
		// so it does not silently strip our header or double-decompress.
		DisableCompression: true,
	}
	if p := proxyURL; p != "" {
		if u, err := url.Parse(p); err == nil {
			t.Proxy = http.ProxyURL(u)
		} else {
			// A malformed proxy URL would otherwise silently fall back to a DIRECT
			// connection (leaking the real IP / bypassing the expected egress).
			shared.Log("error", "invalid proxy URL, connection will be direct", map[string]any{"proxy": redactProxyCreds(p), "err": err.Error()})
		}
	}
	return t
}

// redactProxyCreds masks the userinfo (user:pass@) of a proxy URL so an
// invalid-proxy log line never leaks the credentials. Non-credentialed URLs
// pass through unchanged.
func redactProxyCreds(raw string) string {
	u, err := url.Parse(raw)
	if err == nil && u.User != nil {
		u.User = url.User("***")
		return u.String()
	}
	// Malformed URL: url.Parse failed, so scrub userinfo textually — everything
	// between "://" and the last "@" before the host is the credential.
	if i := strings.Index(raw, "://"); i >= 0 {
		rest := raw[i+3:]
		if at := strings.LastIndex(rest, "@"); at > 0 && !strings.Contains(rest[:at], "/") {
			return raw[:i+3] + "***@" + rest[at+1:]
		}
	}
	return raw
}

func pickTimeout(d time.Duration) time.Duration {
	if d <= 0 {
		return defaultTimeout
	}
	return d
}

// UpstreamError carries an upstream HTTP status + body so callers can map
// 429/402/etc to failover without re-reading the stream.
type UpstreamError struct {
	Status int
	Body   []byte
}

func (e *UpstreamError) Error() string {
	return fmt.Sprintf("upstream HTTP %d", e.Status)
}

// singleflightGroup is a minimal singleflight (avoids extra dependency).
type singleflightGroup struct {
	mu sync.Mutex
	m  map[string]*sfCall
}

type sfCall struct {
	wg  sync.WaitGroup
	val any
}

func (g *singleflightGroup) Do(key string, fn func() (any, error)) (any, error) {
	g.mu.Lock()
	if g.m == nil {
		g.m = make(map[string]*sfCall)
	}
	if c, ok := g.m[key]; ok {
		g.mu.Unlock()
		c.wg.Wait()
		return c.val, nil
	}
	c := &sfCall{}
	c.wg.Add(1)
	g.m[key] = c
	g.mu.Unlock()

	c.val, _ = fn()
	c.wg.Done()

	g.mu.Lock()
	delete(g.m, key)
	g.mu.Unlock()
	return c.val, nil
}
