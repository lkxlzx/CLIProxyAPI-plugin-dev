package main

import (
	"bytes"
	"testing"
)

// MangoDisk regression: non-terminal chunks with finish_reason:"" must become
// null so strict clients don't abort the stream after the first token.
func TestNormalizeChunkFinishReason(t *testing.T) {
	in := []byte(`{"id":"x","choices":[{"index":0,"delta":{"role":"assistant"},"finish_reason":""}]}`)
	out := normalizeChunk(in)
	if bytes.Contains(out, []byte(`"finish_reason":""`)) {
		t.Fatalf("empty finish_reason not normalized: %s", out)
	}
	if !bytes.Contains(out, []byte(`"finish_reason":null`)) {
		t.Fatalf("want null finish_reason, got %s", out)
	}
	// terminal stop preserved
	stop := []byte(`{"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`)
	if o := normalizeChunk(stop); !bytes.Contains(o, []byte(`"finish_reason":"stop"`)) {
		t.Fatalf("stop dropped: %s", o)
	}
	// length preserved
	lenf := []byte(`{"choices":[{"finish_reason":"length"}]}`)
	if o := normalizeChunk(lenf); !bytes.Contains(o, []byte(`"finish_reason":"length"`)) {
		t.Fatalf("length dropped: %s", o)
	}
	// non-JSON passes through unchanged
	if o := normalizeChunk([]byte("not json")); string(o) != "not json" {
		t.Fatalf("passthrough changed: %s", o)
	}
}
