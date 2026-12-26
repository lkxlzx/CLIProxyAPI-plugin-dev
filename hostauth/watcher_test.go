package hostauth

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
)

func watchTempDir(t *testing.T) string {
	t.Helper()
	// The OS temp directory itself can be a symlink (e.g. /var on macOS).
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

type watchUpdate struct {
	path string
	data []byte
}

type watchProbe struct {
	updates chan watchUpdate
	notices chan struct{}
}

func startWatchProbe(t *testing.T, dir string) *watchProbe {
	t.Helper()
	p := &watchProbe{make(chan watchUpdate, 32), make(chan struct{}, 32)}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		WatchAuthDir(ctx, dir, func(path string, data []byte) {
			p.updates <- watchUpdate{path, data}
		}, func() { p.notices <- struct{}{} })
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("watcher did not stop on cancellation")
		}
	})
	p.notice(t)
	return p
}

func (p *watchProbe) notice(t *testing.T) {
	t.Helper()
	select {
	case <-p.notices:
	case <-time.After(5 * time.Second):
		t.Fatal("missing reconciliation notification")
	}
}

func (p *watchProbe) expect(t *testing.T, path, data string) {
	t.Helper()
	select {
	case got := <-p.updates:
		if got.path != path || string(got.data) != data || (got.data == nil) != (data == "") {
			t.Fatalf("got %q: %q, want %q: %q", got.path, got.data, path, data)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("no update for %q", path)
	}
}

func (p *watchProbe) quiet(t *testing.T, d time.Duration) {
	t.Helper()
	select {
	case got := <-p.updates:
		t.Fatalf("unexpected update for %q: %q", got.path, got.data)
	case <-p.notices:
		t.Fatal("unexpected reconciliation notification")
	case <-time.After(d):
	}
}

func writeWatchFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestWatchAuthDirDebouncesDirectJSON(t *testing.T) {
	t.Parallel()
	dir := watchTempDir(t)
	writeWatchFile(t, filepath.Join(dir, "existing.json"), `{}`)
	p := startWatchProbe(t, dir)
	nested := filepath.Join(dir, "nested.json")
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatal(err)
	}
	writeWatchFile(t, filepath.Join(nested, "child.json"), `{}`)
	writeWatchFile(t, filepath.Join(dir, "file.json.tmp"), `{}`)
	path := filepath.Join(dir, "file.JSON")
	writeWatchFile(t, path, `{"n":`)
	p.quiet(t, 250*time.Millisecond)
	writeWatchFile(t, path, `{"n":1}`)
	writeWatchFile(t, path, `{"n":2}`)
	p.expect(t, path, `{"n":2}`)
	p.quiet(t, 250*time.Millisecond)
}

func TestWatchAuthDirReplacementAndRemoval(t *testing.T) {
	t.Parallel()
	dir := watchTempDir(t)
	path := filepath.Join(dir, "file.json")
	writeWatchFile(t, path, `{"n":1}`)
	p := startWatchProbe(t, dir)
	tmp := filepath.Join(dir, "swap.tmp")
	writeWatchFile(t, tmp, `{"n":2}`)
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
	p.expect(t, path, `{"n":2}`)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	p.quiet(t, 180*time.Millisecond)
	writeWatchFile(t, path, `{"n":3}`)
	p.expect(t, path, `{"n":3}`)
	if err := os.Rename(path, tmp); err != nil {
		t.Fatal(err)
	}
	p.quiet(t, 180*time.Millisecond)
	p.expect(t, path, "")
	p.quiet(t, 200*time.Millisecond)
}

func TestWatchAuthDirIgnoresLinks(t *testing.T) {
	t.Parallel()
	dir := watchTempDir(t)
	p := startWatchProbe(t, dir)
	target := filepath.Join(watchTempDir(t), "target.json")
	writeWatchFile(t, target, `{}`)
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	p.quiet(t, 300*time.Millisecond)
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	p.quiet(t, 450*time.Millisecond)
}

func TestWatchAuthDirRecoversAfterDirectoryReplacement(t *testing.T) {
	t.Parallel()
	parent := watchTempDir(t)
	dir := filepath.Join(parent, "watched")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	p := startWatchProbe(t, dir)
	if err := os.Rename(dir, filepath.Join(parent, "old")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	p.notice(t) // lost watch
	p.notice(t) // re-established
	path := filepath.Join(dir, "new.json")
	writeWatchFile(t, path, `{}`)
	p.expect(t, path, `{}`)
}

func TestWatchAuthDirInvalidJSONDoesNotDelete(t *testing.T) {
	t.Parallel()
	dir := watchTempDir(t)
	p := startWatchProbe(t, dir)
	path := filepath.Join(dir, "file.json")
	writeWatchFile(t, path, `{`)
	other := filepath.Join(dir, "other.json")
	writeWatchFile(t, other, `{}`)
	p.expect(t, other, `{}`)
	p.notice(t) // retries exhausted
	p.quiet(t, 150*time.Millisecond)
	writeWatchFile(t, path, `{"ready":true}`)
	p.expect(t, path, `{"ready":true}`)
}

func TestWatchAuthDirMissingAtStartup(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(watchTempDir(t), "missing")
	p := startWatchProbe(t, dir) // setup failure
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	p.notice(t)
	path := filepath.Join(dir, "file.json")
	writeWatchFile(t, path, `{}`)
	p.expect(t, path, `{}`)
}

func TestWatchAuthDirRetryWithoutNewEventAndOverflow(t *testing.T) {
	t.Parallel()
	dir := watchTempDir(t)
	identity, err := os.Lstat(dir)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "file.json")
	writeWatchFile(t, path, `{`)
	// Drive the event loop with one notification only. A real second write
	// notification would mask a broken retry path.
	w := &fsnotify.Watcher{Events: make(chan fsnotify.Event, 1), Errors: make(chan error, 1)}
	w.Events <- fsnotify.Event{Name: path, Op: fsnotify.Write}
	p := &watchProbe{make(chan watchUpdate, 4), make(chan struct{}, 4)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		watchAuthEvents(t.Context(), w, dir, identity, func(path string, data []byte) {
			p.updates <- watchUpdate{path, data}
		}, func() { p.notices <- struct{}{} })
	}()
	p.quiet(t, 250*time.Millisecond)
	writeWatchFile(t, path, `{"complete":true}`)
	p.expect(t, path, `{"complete":true}`)
	w.Errors <- fsnotify.ErrEventOverflow
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("overflow did not terminate the affected watch for recovery")
	}
}
