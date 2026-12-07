package shared

import (
	"bufio"
	"bytes"
	"errors"
	"io"
)

// maxSSELine bounds a single SSE line, and maxSSEEvent bounds the accumulated
// data of one event. Without these, a malicious/broken upstream that streams a
// huge response with no newline (or binary garbage — e.g. undecoded brotli)
// would make ReadBytes grow the buffer unbounded → OOM DoS. 8MB is far above any
// real SSE frame yet small enough to fail fast.
const (
	maxSSELine  = 8 << 20
	maxSSEEvent = 8 << 20
)

// errSSETooLarge signals an over-limit SSE line/event.
var errSSETooLarge = errors.New("sse: frame exceeds size limit")

// SSEDecoder is a generic Server-Sent-Events frame splitter: it reads lines
// until a "data:" line's payload and returns that payload (trimmed). Multi-line
// data fields are concatenated per SSE spec. Returns io.EOF at end.
// Providers reuse this as their engine.StreamDecoder, then parse the payload.
//
// Lines are read via ReadSlice (bounded to the bufio buffer) and accumulated
// with explicit size caps, so a huge no-newline / binary upstream cannot grow
// memory without bound (OOM DoS).
func SSEDecoder(r *bufio.Reader) ([]byte, error) {
	var data bytes.Buffer
	sawData := false
	for {
		line, err := readBoundedLine(r, maxSSELine)
		if len(line) > 0 {
			trimmed := bytes.TrimRight(line, "\r\n")
			if len(trimmed) == 0 {
				// blank line = end of one event
				if sawData {
					return bytes.TrimSpace(data.Bytes()), nil
				}
				continue
			}
			if bytes.HasPrefix(trimmed, []byte("data:")) {
				payload := bytes.TrimSpace(trimmed[len("data:"):])
				if data.Len() > 0 {
					data.WriteByte('\n')
				}
				data.Write(payload)
				sawData = true
				if data.Len() > maxSSEEvent {
					return nil, errSSETooLarge
				}
			}
			// other fields (event:/id:/retry:) ignored; providers parse payload
		}
		if err != nil {
			if err == errSSETooLarge {
				return nil, err
			}
			if sawData {
				return bytes.TrimSpace(data.Bytes()), nil
			}
			if err == io.EOF {
				return nil, io.EOF
			}
			return nil, err
		}
	}
}

// readBoundedLine reads one '\n'-terminated line using ReadSlice (which never
// allocates beyond the bufio buffer) and concatenates fragments, failing with
// errSSETooLarge once the line exceeds limit bytes.
func readBoundedLine(r *bufio.Reader, limit int) ([]byte, error) {
	var buf []byte
	for {
		frag, err := r.ReadSlice('\n')
		if len(frag) > 0 {
			if len(buf)+len(frag) > limit {
				return nil, errSSETooLarge
			}
			buf = append(buf, frag...)
		}
		switch err {
		case nil:
			return buf, nil
		case bufio.ErrBufferFull:
			continue // line spans multiple buffer fills; keep accumulating (capped)
		default:
			return buf, err // io.EOF or real error; caller handles
		}
	}
}

// IsDonePayload reports whether an SSE payload signals stream end.
func IsDonePayload(p []byte) bool {
	t := bytes.TrimSpace(p)
	return bytes.Equal(t, []byte("[DONE]")) || bytes.Equal(bytes.ToLower(t), []byte("done"))
}
