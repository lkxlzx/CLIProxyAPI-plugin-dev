package schedule

import (
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

const usageDirName = "workbuddy-usage"

// Never replay a shared user-config fallback into whichever host next starts.
// Without a trusted location report failure instead of guessing a destination.
func usageDir() string {
	dir := hostauth.AuthDir()
	if dir == "" && shared.StoreDirOverride() == "" {
		return ""
	}
	return shared.ResolveStorePath(dir, usageDirName)
}

func usagePath(e usageEvent) string {
	dir := usageDir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, usageDigest(shared.FirstNonEmpty(e.Index, e.AuthID), e.ID)+".pending")
}

func readPendingUsage(path string) (usageEvent, bool, error) {
	var e usageEvent
	if path == "" {
		return e, false, errors.New("usage journal directory unavailable")
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return e, false, nil
	}
	if err != nil || json.Unmarshal(data, &e) != nil || e.ID == "" || e.Total <= 0 || e.At.IsZero() || (e.Index == "" && e.AuthID == "") {
		return e, false, errors.New("usage journal unreadable")
	}
	return e, true, nil
}

// One file per outstanding event. Never overwrite a previously bound owner
// with a later delivery whose lookup failed. The file name contains no user data.
func queueUsageFailure(e usageEvent, cause error) error {
	path := usagePath(e)
	lock := hostauth.AuthDocLock(shared.FirstNonEmpty(e.Index, e.AuthID))
	lock.Lock()
	defer lock.Unlock()
	if _, exists, err := readPendingUsage(path); err != nil || exists {
		return errors.Join(cause, err)
	}
	return errors.Join(cause, writeUsageFile(path, e))
}

func writeUsageFile(path string, value any) error {
	failed := errors.New("usage journal write failed")
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return failed
	}
	f, err := os.CreateTemp(dir, ".usage-*")
	if err != nil {
		return failed
	}
	defer os.Remove(f.Name())
	if err = json.NewEncoder(f).Encode(value); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err != nil || closeErr != nil {
		return failed
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return failed
	}
	return nil
}

func removePendingUsage(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.New("usage journal cleanup failed")
	}
	return nil
}

func visitPendingUsage(stop <-chan struct{}, visit func(usageEvent, string) error) error {
	dir := usageDir()
	if dir == "" {
		return nil
	} // the worker tries again once CPA has listed credentials
	var first error
	files, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.New("usage journal directory unreadable")
	}
	for _, f := range files {
		select {
		case <-stop:
			return first
		default:
		}
		if !strings.HasSuffix(f.Name(), ".pending") {
			continue
		}
		path := filepath.Join(dir, f.Name())
		e, exists, err := readPendingUsage(path)
		if err == nil && exists {
			err = visit(e, path)
		}
		if err != nil && first == nil {
			first = err
		}
	}
	return first
}

func replayPendingUsage(stop <-chan struct{}) error { return visitPendingUsage(stop, settleUsage) }

var usageWorker struct {
	sync.Mutex
	stop, done chan struct{}
}

// CPA logs failed callbacks but does not ordinarily retry them. Only pending
// ledger commits are retried here, never the upstream model execution.
func StartUsageReplay() {
	usageWorker.Lock()
	defer usageWorker.Unlock()
	if usageWorker.stop != nil {
		return
	}
	stop, done := make(chan struct{}), make(chan struct{})
	usageWorker.stop, usageWorker.done = stop, done
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			if err := replayPendingUsage(stop); err != nil {
				log.Printf("schedule: pending usage replay: %v", err)
			}
			select {
			case <-stop:
				return
			case <-ticker.C:
			}
		}
	}()
}

func StopUsageReplay() {
	usageWorker.Lock()
	defer usageWorker.Unlock()
	if usageWorker.stop != nil {
		close(usageWorker.stop)
		<-usageWorker.done
		usageWorker.stop = nil
	}
}
