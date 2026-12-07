package shared

import (
	"bufio"
	"bytes"
	"io"
	"strings"
	"testing"
)

func TestSSEDecoderBasic(t *testing.T) {
	in := "event: message\ndata: hello\n\ndata: world\n\ndata: [DONE]\n\n"
	r := bufio.NewReaderSize(strings.NewReader(in), 64<<10)
	var got []string
	for {
		p, err := SSEDecoder(r)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		got = append(got, string(p))
	}
	want := []string{"hello", "world", "[DONE]"}
	if len(got) != len(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("frame %d: got %q want %q", i, got[i], want[i])
		}
	}
}

func TestSSEDecoderMultiLineData(t *testing.T) {
	in := "data: a\ndata: b\ndata: c\n\n"
	r := bufio.NewReaderSize(strings.NewReader(in), 64<<10)
	p, err := SSEDecoder(r)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if string(p) != "a\nb\nc" {
		t.Fatalf("got %q", string(p))
	}
}

// A single line far larger than the buffer AND the cap must fail fast without
// unbounded allocation (the OOM-DoS guard).
func TestSSEDecoderRejectsOversizeLine(t *testing.T) {
	huge := bytes.Repeat([]byte("x"), maxSSELine+1024)
	in := append([]byte("data: "), huge...)
	in = append(in, '\n', '\n')
	r := bufio.NewReaderSize(bytes.NewReader(in), 64<<10)
	_, err := SSEDecoder(r)
	if err != errSSETooLarge {
		t.Fatalf("expected errSSETooLarge, got %v", err)
	}
}

func TestReadBoundedLineAcrossFragments(t *testing.T) {
	// Line longer than the bufio buffer but under the cap must assemble fully.
	long := strings.Repeat("y", 200<<10)
	in := long + "\n"
	r := bufio.NewReaderSize(strings.NewReader(in), 64<<10)
	line, err := readBoundedLine(r, maxSSELine)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if string(line) != in {
		t.Fatalf("assembled line mismatch: len %d want %d", len(line), len(in))
	}
}
