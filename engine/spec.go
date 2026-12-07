package engine

import (
	"bufio"
	"net/http"
	"time"
)

// Signer signs one outgoing request in place (adds headers). It is provider
// injected so the engine stays provider-agnostic. Must be called per-request
// (per-request nonces/timestamps cannot be cached).
type Signer func(req *http.Request, body []byte) error

// StreamDecoder splits a streaming response into discrete events (e.g. SSE
// "data: ..." frames). Provider injected; engine only "reads and splits".
type StreamDecoder func(r *bufio.Reader) (event []byte, err error)

// RequestSpec is the minimal, provider-neutral description of ONE request.
// The engine understands ONLY these fields — never provider/account internals.
type RequestSpec struct {
	Method   string
	URL      string
	Headers  http.Header // fully assembled by core (UA/X-*/Content-Type…)
	Body     []byte
	ProxyURL string // per-account egress proxy; "" = direct
	Stream   bool
	Timeout  time.Duration // 0 = default; streaming usually 0 (idle timeout governs)

	// BucketKey groups this request to a per-account concurrency bucket
	// (e.g. "workbuddy-cn|<uid>"). Empty = global bucket. Guarantees a slow
	// account cannot starve other accounts of workers/connections.
	BucketKey string

	Signer  Signer        // optional (nil = no signing)
	Decoder StreamDecoder // required when Stream=true
}

// Stream is a live streaming response consumed event-by-event.
type Stream interface {
	NextEvent() ([]byte, error) // returns io.EOF when the stream ends
	Close() error
}
