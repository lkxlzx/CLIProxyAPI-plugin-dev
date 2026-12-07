package engine

import (
	"bufio"
	"context"
	"io"
	"sync"
	"time"
)

// chunk is one decoded event OR a terminal error from the reader goroutine.
type chunk struct {
	event []byte
	err   error
}

// stream implements Stream with a SINGLE channel consumed only by NextEvent,
// avoiding multi-reader races. pump decodes events SYNCHRONOUSLY (no per-event
// goroutine). Close() closes the body, which makes the blocking decoder return
// an error so pump exits — no leaked goroutine (V3 #25). A single long-lived
// idle watchdog (one per stream, not per event) closes the body when no event
// arrives within idleTimeout.
type stream struct {
	raw     *bufio.Reader
	body    io.ReadCloser
	decoder StreamDecoder
	idle    time.Duration
	ctx     context.Context

	out chan chunk

	releaseOnce sync.Once
	release     func()

	closeOnce sync.Once
	closed    chan struct{}

	// activity is written by pump on every decoded event; the watchdog reads it.
	activityMu sync.Mutex
	lastEvent  time.Time

	mu       sync.Mutex
	terminal error
}

func (s *stream) pump() {
	var term error
	defer func() {
		s.mu.Lock()
		s.terminal = term
		s.mu.Unlock()
		close(s.out)
		_ = s.body.Close()
		s.releaseOnce.Do(s.release)
	}()

	for {
		select {
		case <-s.closed:
			return
		default:
		}

		// Decode synchronously in pump (single goroutine). If Close() or the idle
		// watchdog closed the body, decoder returns an error immediately.
		ev, err := s.decoder(s.raw)
		c := chunk{ev, err}

		// Record activity for the watchdog even on empty keep-alive events.
		s.activityMu.Lock()
		s.lastEvent = time.Now()
		s.activityMu.Unlock()

		select {
		case s.out <- c:
		case <-s.closed:
			return
		}
		if c.err != nil {
			term = c.err
			return
		}
	}
}

// watchdog is a single goroutine for the whole stream lifetime: if no decoded
// event arrives within s.idle, it closes the body to abort the stalled stream
// (the blocking decoder then returns an error and pump exits). It also exits on
// Close. Replaces the previous per-event helper goroutine (V3 #25 leak).
func (s *stream) watchdog() {
	if s.idle <= 0 {
		return
	}
	t := time.NewTicker(s.idle / 2)
	defer t.Stop()
	for {
		select {
		case <-s.closed:
			return
		case <-t.C:
			s.activityMu.Lock()
			stalled := time.Since(s.lastEvent) > s.idle
			s.activityMu.Unlock()
			if stalled {
				// Abort: closing the body unblocks the decoder → pump surfaces
				// io.ErrUnexpectedEOF and exits.
				_ = s.body.Close()
				return
			}
		}
	}
}

// NextEvent returns the next decoded event, io.EOF at clean end, or error.
func (s *stream) NextEvent() ([]byte, error) {
	for {
		c, ok := <-s.out
		if !ok {
			s.mu.Lock()
			term := s.terminal
			s.mu.Unlock()
			if term != nil {
				return nil, term
			}
			return nil, io.EOF
		}
		if c.err != nil {
			return nil, c.err
		}
		if len(c.event) == 0 {
			continue // empty event (e.g. keep-alive) — skip to next
		}
		return c.event, nil
	}
}

// Close cancels the stream and releases resources. Closing the body first makes
// any in-flight blocking decoder return an error, so pump and the watchdog exit
// instead of leaking (V3 #25).
func (s *stream) Close() error {
	s.closeOnce.Do(func() {
		_ = s.body.Close()
		close(s.closed)
	})
	return nil
}
