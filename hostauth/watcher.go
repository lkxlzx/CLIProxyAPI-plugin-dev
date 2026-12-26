package hostauth

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/fsnotify/fsnotify"
)

const (
	authDebounce = 100 * time.Millisecond
	authSample   = 50 * time.Millisecond
	authRemove   = 300 * time.Millisecond
)

// WatchAuthDir watches one directory until ctx is canceled. Callbacks run in
// order on the calling goroutine and should return promptly. A nil payload
// means the path stayed absent. The caller owns snapshots and reconciliation.
func WatchAuthDir(ctx context.Context, dir string, onFile func(path string, data []byte), reconcile func()) {
	if reconcile == nil {
		reconcile = func() {}
	}
	abs, err := filepath.Abs(dir)
	if err != nil || strings.TrimSpace(dir) == "" || onFile == nil {
		if ctx.Err() == nil {
			reconcile()
		}
		<-ctx.Done()
		return
	}

	backoff := time.Second
	for ctx.Err() == nil {
		if watchAuthDirOnce(ctx, abs, onFile, reconcile) {
			backoff = time.Second
		}
		if ctx.Err() != nil {
			return
		}
		// A failed Add, lost watch or overflow leaves a gap in the stream.
		reconcile()
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
			backoff = min(2*backoff, 30*time.Second)
		}
	}
}

// The result distinguishes a lost watch from a failed setup attempt.
func watchAuthDirOnce(ctx context.Context, dir string, onFile func(string, []byte), reconcile func()) bool {
	identity, err := os.Lstat(dir)
	if err != nil || !identity.IsDir() {
		return false
	}
	// Lstat checks the last component; reject linked ancestors as well.
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil || (resolved != dir && !(runtime.GOOS == "windows" && strings.EqualFold(resolved, dir))) {
		return false
	}
	w, err := fsnotify.NewBufferedWatcher(256)
	if err != nil {
		return false
	}
	defer w.Close()
	if w.Add(dir) != nil || !sameAuthDir(dir, identity) || ctx.Err() != nil {
		return false
	}
	reconcile()
	watchAuthEvents(ctx, w, dir, identity, onFile, reconcile)
	return true
}

func sameAuthDir(dir string, identity os.FileInfo) bool {
	current, err := os.Lstat(dir)
	return err == nil && current.IsDir() && os.SameFile(identity, current)
}

type authFileChange struct {
	due     time.Time
	missing bool
	retries int
	sample  *[sha256.Size]byte
}

func watchAuthEvents(ctx context.Context, w *fsnotify.Watcher, dir string, identity os.FileInfo, onFile func(string, []byte), reconcile func()) {
	// Windows can retain a watch on the old directory after a rename. Check
	// only the directory identity here; never scan its contents on a timer.
	health := time.NewTicker(time.Second)
	defer health.Stop()
	poll := time.NewTicker(authSample / 2)
	poll.Stop()
	defer poll.Stop()
	pending := make(map[string]*authFileChange)
	ignored := make(map[string]bool)
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case <-w.Errors: // Includes ErrEventOverflow and closed channels.
			return
		case <-health.C:
			if !sameAuthDir(dir, identity) {
				return
			}
		case event, ok := <-w.Events:
			if !ok || (event.Name == dir && event.Has(fsnotify.Remove|fsnotify.Rename)) {
				return
			}
			if filepath.Dir(event.Name) != dir || !strings.EqualFold(filepath.Ext(event.Name), ".json") ||
				!event.Has(fsnotify.Create|fsnotify.Write|fsnotify.Remove|fsnotify.Rename|fsnotify.Chmod) {
				continue
			}
			if len(pending) == 0 {
				poll.Reset(authSample / 2)
			}
			pending[event.Name] = &authFileChange{due: time.Now().Add(authDebounce)}
		case now := <-poll.C:
			if !sameAuthDir(dir, identity) {
				return
			}
			failed := false
			for path, change := range pending {
				if ctx.Err() != nil {
					return
				}
				if now.Before(change.due) {
					continue
				}
				data, err := readWatchedJSON(path)
				if ctx.Err() != nil || !sameAuthDir(dir, identity) {
					return
				}
				if change.retry(data, err) {
					continue
				}
				delete(pending, path)
				switch {
				case errors.Is(err, os.ErrNotExist):
					if !ignored[path] {
						onFile(path, nil)
					}
					delete(ignored, path)
				case err != nil:
					failed = true
				case data == nil: // Directory, symlink or other non-regular entry.
					ignored[path] = true
				default:
					delete(ignored, path)
					onFile(path, data)
				}
			}
			if len(pending) == 0 {
				poll.Stop()
			}
			if failed && ctx.Err() == nil {
				reconcile()
			}
		}
	}
}

// Two matching samples avoid publishing an intermediate but valid document.
// Keep only its digest between probes. A fresh event resets the entire state.
func (c *authFileChange) retry(data []byte, err error) bool {
	missing := errors.Is(err, os.ErrNotExist)
	if missing && c.missing {
		return false
	}
	c.missing = missing
	if missing {
		c.sample = nil
		c.due = time.Now().Add(authRemove - authDebounce)
		return true
	}
	if err != nil {
		c.sample = nil
		if c.retries == 4 {
			return false
		}
		c.due = time.Now().Add(authSample << c.retries)
		c.retries++
		return true
	}
	if data == nil {
		return false
	}
	sum := sha256.Sum256(data)
	if c.sample != nil && *c.sample == sum {
		return false
	}
	c.sample = &sum
	c.due = time.Now().Add(authSample)
	return true
}

// Reject links before opening, confine the open to the directory and verify
// the descriptor against the directory entry before reading and on completion.
func readWatchedJSON(path string) ([]byte, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	name := filepath.Base(path)
	before, err := root.Lstat(name)
	if err != nil || !before.Mode().IsRegular() {
		return nil, err
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(before, opened) {
		return nil, errors.New("auth file changed before read")
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	after, err := root.Lstat(name)
	if err != nil || !after.Mode().IsRegular() || !os.SameFile(opened, after) || opened.Size() != int64(len(data)) ||
		after.Size() != opened.Size() || !after.ModTime().Equal(opened.ModTime()) || !utf8.Valid(data) || !json.Valid(data) {
		return nil, errors.New("unstable or incomplete auth JSON")
	}
	return data, nil
}
