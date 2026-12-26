package engine

import (
	"bufio"
	"context"
	"io"
	"sync"
	"time"
)

// Only pump decodes, publishes events and releases admission. Cancellation
// interrupts both a blocking HTTP read and a send to a backpressured consumer.
type stream struct {
	raw     *bufio.Reader
	body    io.ReadCloser
	decoder StreamDecoder
	idle    time.Duration
	ctx     context.Context
	cancel  context.CancelCauseFunc

	out       chan []byte
	terminal  error // published by closing out; never queues behind a full buffer
	release   func()
	closeOnce sync.Once

	activityMu sync.Mutex
	lastEvent  time.Time
}

func (s *stream) pump() {
	defer func() {
		if cause := context.Cause(s.ctx); cause != nil {
			s.terminal = cause
		}
		_ = s.Close() // also stops the watchdog on normal EOF
		s.release()
		close(s.out)
	}()
	for s.ctx.Err() == nil {
		ev, err := s.decoder(s.raw)
		if err != nil {
			s.terminal = err
			return
		}
		s.activityMu.Lock()
		s.lastEvent = time.Now()
		s.activityMu.Unlock()
		if len(ev) == 0 {
			continue
		}
		select {
		case s.out <- ev:
		case <-s.ctx.Done():
			return
		}
	}
}

func (s *stream) watchdog() {
	if s.idle <= 0 {
		return
	}
	t := time.NewTicker(max(s.idle/2, time.Nanosecond))
	defer t.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-t.C:
			s.activityMu.Lock()
			stalled := time.Since(s.lastEvent) > s.idle
			s.activityMu.Unlock()
			if stalled {
				s.stop(context.DeadlineExceeded)
				return
			}
		}
	}
}

func (s *stream) NextEvent() ([]byte, error) {
	if ev, ok := <-s.out; ok {
		return ev, nil
	}
	return nil, s.terminal
}

func (s *stream) stop(cause error) {
	s.closeOnce.Do(func() {
		s.cancel(cause)
		_ = s.body.Close()
	})
}

func (s *stream) Close() error {
	s.stop(io.EOF)
	return nil
}
