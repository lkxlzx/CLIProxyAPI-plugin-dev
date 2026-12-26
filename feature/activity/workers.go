package activity

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// Serialize lifecycle transitions separately from admission: a worker finishing
// during shutdown must be able to observe rejection without blocking Wait.
type activityWorkers struct {
	lifecycle        sync.Mutex
	mu               sync.Mutex
	ctx              context.Context
	cancel           context.CancelFunc
	wg               sync.WaitGroup
	started, stopped bool
}

var workers activityWorkers

func (w *activityWorkers) start(register func()) {
	w.lifecycle.Lock()
	defer w.lifecycle.Unlock()
	w.mu.Lock()
	if w.started {
		w.mu.Unlock()
		return
	}
	w.started, w.stopped = true, false
	w.mu.Unlock()
	if register != nil {
		register()
	}
}

func (w *activityWorkers) launch(fn func(context.Context)) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped {
		return false
	}
	// Manual jobs may be submitted before the host enables periodic work.
	if w.ctx == nil {
		w.ctx, w.cancel = context.WithCancel(context.Background())
	}
	w.wg.Add(1)
	go func(ctx context.Context) { defer w.wg.Done(); fn(ctx) }(w.ctx)
	return true
}

func (w *activityWorkers) stop() {
	w.lifecycle.Lock()
	defer w.lifecycle.Unlock()
	w.mu.Lock()
	w.started, w.stopped = false, true
	if w.cancel != nil {
		w.cancel()
		w.ctx, w.cancel = nil, nil
	}
	w.mu.Unlock()
	w.wg.Wait()
}

func waitActivity(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return ctx.Err() == nil
	}
}

func startLane(name string, delay, interval time.Duration, tick func(context.Context, time.Time)) {
	workers.launch(func(ctx context.Context) {
		if !waitActivity(ctx, delay) {
			return
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for ctx.Err() == nil {
			func() {
				defer func() {
					if r := recover(); r != nil {
						shared.Log("error", "activity ticker panic", map[string]any{"lane": name, "panic": fmt.Sprint(r)})
					}
				}()
				tick(ctx, time.Now())
			}()
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	})
}

func StartSchedulers() {
	workers.start(func() {
		// Preserve the original first-fire delays and independent cadences.
		startLane("sts", 5*time.Second, 30*time.Second, runSTSRefreshTick)
		startLane("auto-claim", 35*time.Second, 30*time.Second, runAutoClaimTick)
		startLane("travel", 19*time.Second, 15*time.Second, runTravelAutoTick)
		startLane("credit", 5500*time.Millisecond, 2500*time.Millisecond, func(context.Context, time.Time) { internal.RunGlobalCreditTick() })
	})
}

// StopSchedulers closes admission, cancels and joins all activity workers.
// Only a subsequent StartSchedulers may open a fresh generation.
func StopSchedulers() { workers.stop() }
