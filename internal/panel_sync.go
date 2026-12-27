package internal

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

var panelRuntime struct {
	sync.Mutex
	index  atomic.Pointer[accountIndex]
	cancel context.CancelFunc
	done   chan struct{}
}

func currentPanel() *accountIndex {
	if x := panelRuntime.index.Load(); x != nil {
		return x
	}
	panelRuntime.index.CompareAndSwap(nil, newAccountIndex())
	return panelRuntime.index.Load()
}

func StartAccountSync() {
	panelRuntime.Lock()
	defer panelRuntime.Unlock()
	if panelRuntime.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	x := newAccountIndex()
	panelRuntime.index.Store(x)
	done := make(chan struct{})
	panelRuntime.cancel, panelRuntime.done = cancel, done
	go func() { defer close(done); x.run(ctx) }()
}

func StopAccountSync() {
	panelRuntime.Lock()
	defer panelRuntime.Unlock()
	if panelRuntime.cancel == nil {
		return
	}
	panelRuntime.cancel()
	<-panelRuntime.done
	panelRuntime.cancel = nil
	panelRuntime.index.Store(newAccountIndex())
	hostauth.ResetAuthDir()
}

func (x *accountIndex) signal() {
	select {
	case x.wake <- struct{}{}:
	default:
	}
}

func (x *accountIndex) reconcile() {
	x.rescan.Store(true)
	x.signal()
}

func (x *accountIndex) run(ctx context.Context) {
	var watching string
	var stop context.CancelFunc
	var wg sync.WaitGroup
	defer func() {
		if stop != nil {
			stop()
		}
		wg.Wait()
	}()
	periodic := time.NewTicker(time.Minute)
	defer periodic.Stop()
	retry := time.NewTicker(3 * time.Second)
	defer retry.Stop()
	scanDir := true
	for {
		if ctx.Err() != nil {
			return
		}
		_ = x.refresh(x.rescan.Swap(false) || scanDir)
		scanDir = false
		dir := hostauth.CachedAuthDir()
		if dir != "" && dir != watching && filepath.IsAbs(dir) {
			if stop != nil {
				stop()
				wg.Wait()
			}
			watching = dir
			watchCtx, cancel := context.WithCancel(ctx)
			stop = cancel
			wg.Add(1)
			go func() { defer wg.Done(); hostauth.WatchAuthDir(watchCtx, dir, x.fileChanged, x.reconcile) }()
		}
	wait:
		for {
			select {
			case <-ctx.Done():
				return
			case <-periodic.C:
				scanDir = true
				break wait
			case <-retry.C:
				if watching == "" || x.pending() {
					scanDir = watching == ""
					break wait
				}
			case <-x.wake:
				// Merge bursts of uploads and allow CPA to attach the official IDs.
				select {
				case <-ctx.Done():
					return
				case <-time.After(150 * time.Millisecond):
				}
				break wait
			}
		}
	}
}

func (x *accountIndex) pending() bool {
	x.mu.RLock()
	defer x.mu.RUnlock()
	for _, r := range x.rows {
		if r.Base.State != "ready" {
			return true
		}
	}
	return !x.ready
}

// InvalidatePanelMetadata forces the next status scan to reload just this
// credential. Virtual rows cannot rely on filesystem change notifications.
// Read the saved document instead of publishing a possibly superseded edit.
func InvalidatePanelMetadata(index string) {
	x := currentPanel()
	x.mu.Lock()
	defer x.mu.Unlock()
	for k, r := range x.rows {
		if r.Base.Index == index {
			r.reload = true
			x.rows[k] = r
			x.generation++
			x.signal()
		}
	}
}

// PanelAccounts serves a consistent membership snapshot. The status poll also
// refreshes CPA runtime flags and counters, without rereading unchanged files.
func PanelAccounts(status bool) (PanelSnapshot, error) {
	x := currentPanel()
	x.mu.RLock()
	ready := x.ready
	x.mu.RUnlock()
	if ready && !status {
		return x.snapshot(), nil
	}
	s, err := x.refreshedSnapshot(!ready)
	if !status && len(s.Rows) > 0 {
		// Ordinary reads can display pending receipts while the host is down.
		return s, nil
	}
	return s, err
}

// PanelAccountsFresh reconciles the directory and reloads virtual identities.
// Unlike an ordinary cached read, a failed refresh retains rows but returns an
// error so callers never present them as a successful manual refresh.
func PanelAccountsFresh() (PanelSnapshot, error) {
	return currentPanel().refreshedSnapshot(true)
}

func (x *accountIndex) refreshedSnapshot(scanDir bool) (PanelSnapshot, error) {
	err := x.scan(scanDir)
	if err == errPanelScanSuperseded {
		// A concurrent receipt won the commit. Retry once against that version.
		err = x.scan(scanDir)
	}
	s := x.snapshot()
	if err != nil {
		s.Stale = true
	}
	return s, err
}

// A watcher callback is never allowed to invent a CPA index. The file first
// becomes visible as a display-only row; the next host pass attaches its ID.
func (x *accountIndex) fileChanged(path string, data []byte) {
	key := fileKey(filepath.Base(path))
	x.mu.RLock()
	old, exists := x.rows[key]
	version := x.generation
	if data != nil && !exists {
		// A multi-identity file has only qualified keys, never a basename row.
		for _, r := range x.rows {
			if r.multi && fileKey(r.Entry.Path) == fileKey(path) {
				x.mu.RUnlock()
				x.reconcile()
				return
			}
		}
	}
	x.mu.RUnlock()
	if data == nil {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			return
		}
		x.mu.Lock()
		if version != x.generation {
			x.mu.Unlock()
			x.reconcile()
			return
		}
		for k, r := range x.rows {
			if fileKey(r.Entry.Path) == fileKey(path) {
				x.remove(k)
			}
		}
		x.mu.Unlock()
		return
	}
	if old.multi {
		x.reconcile()
		return
	}
	e := old.Entry
	if !exists {
		e = hostauth.HostAuthEntry{Name: filepath.Base(path), ID: filepath.Base(path)}
	}
	e.Path = path
	acc, err := accountFromDocument(e, data)
	if err != nil || acc == nil {
		return
	}
	if !exists || e.AuthIndex == "" {
		e.Provider = string(acc.Provider)
		e.Disabled = shared.Truthy(acc.Fields["disabled"])
	}
	r := rowFor(e, key, acc)
	x.mu.Lock()
	if version != x.generation {
		x.mu.Unlock()
		x.reconcile()
		return
	}
	x.put(r)
	x.mu.Unlock()
	if !exists || e.AuthIndex == "" {
		x.signal()
	}
}

var errPanelScanSuperseded = errors.New("panel refresh superseded by account change")

func (x *accountIndex) refresh(scanDir bool) error {
	err := x.scan(scanDir)
	if err == errPanelScanSuperseded {
		return nil // Background reconciliation is already queued.
	}
	return err
}

// Serialize scans, not readers or save receipts. A scan racing an event is
// discarded rather than labelling old data with the latest revision.
func (x *accountIndex) scan(scanDir bool) error {
	x.refreshMu.Lock()
	defer x.refreshMu.Unlock()
	x.mu.RLock()
	start := x.generation
	old := make(map[string]PanelRow, len(x.rows))
	for key, r := range x.rows {
		old[key] = r
	}
	x.mu.RUnlock()
	files, err := hostauth.ManagedAuthFiles()
	if err != nil {
		x.mu.Lock()
		x.stale = true
		x.mu.Unlock()
		return err
	}
	dir := hostauth.CachedAuthDir()
	counts := make(map[string]int)
	for i := range files {
		e := &files[i]
		if e.Path != "" {
			e.Name = filepath.Base(e.Path)
		} else {
			e.Name = filepath.Base(shared.FirstNonEmpty(e.Name, e.ID))
		}
		counts[fileKey(e.Name)]++
	}
	// Include external files before registration, but never treat a failed
	// directory read as evidence that every local account has been removed.
	diskOK := false
	if scanDir && filepath.IsAbs(dir) {
		if entries, readErr := os.ReadDir(dir); readErr == nil {
			diskOK = true
			for _, de := range entries {
				name := de.Name()
				if counts[fileKey(name)] > 0 || !de.Type().IsRegular() || !strings.HasSuffix(strings.ToLower(name), ".json") {
					continue
				}
				files = append(files, hostauth.HostAuthEntry{Name: name, ID: name, Path: filepath.Join(dir, name)})
			}
		}
	}
	// A confirmed receipt can precede both directory visibility and CPA
	// registration. Retry only its target even on a host-only refresh.
	if !diskOK && dir != "" {
		for key, r := range old {
			if !r.verifyUntil.IsZero() && counts[key] == 0 && r.Entry.Path != "" {
				files = append(files, r.Entry)
			}
		}
	}
	next := make(map[string]PanelRow, len(files))
	for _, e := range files {
		key := fileKey(e.Name)
		multi := counts[key] > 1
		if multi {
			key += "/" + shared.FirstNonEmpty(e.AuthIndex, filepath.Base(e.ID))
		}
		prev, known := old[key]
		if e.Path != "" && fileKey(filepath.Dir(e.Path)) == fileKey(dir) {
			info, statErr := os.Lstat(e.Path)
			if statErr != nil {
				if known && (!os.IsNotExist(statErr) || time.Now().Before(prev.verifyUntil)) {
					next[key] = prev
				}
				continue
			}
			if !info.Mode().IsRegular() {
				continue
			}
			if !scanDir && known && !prev.reload && prev.Entry.Path == e.Path && prev.modified.Equal(info.ModTime()) && prev.size == info.Size() && prev.Base.State != "pending_verify" && !multi {
				next[key] = prev.withHost(e)
				continue
			}
			if !multi {
				data, readErr := hostauth.ReadSavedAuth(hostauth.SaveReceipt{Name: e.Name, Path: e.Path})
				if readErr == nil {
					if acc, parseErr := accountFromDocument(e, data); parseErr == nil && acc != nil {
						if e.AuthIndex == "" {
							e.Provider = string(acc.Provider)
							e.Disabled = shared.Truthy(acc.Fields["disabled"])
						}
						r := rowFor(e, key, acc)
						r.modified, r.size = info.ModTime(), info.Size()
						next[key] = r
						continue
					}
				}
				if known {
					next[key] = prev
					continue
				}
			}
		}
		if e.AuthIndex == "" {
			continue
		}
		// Runtime-only and virtual accounts have no unique readable file.
		if known && !scanDir && !prev.reload && prev.Base.State == "ready" && prev.Base.Index == e.AuthIndex {
			next[key] = prev.withHost(e)
			continue
		}
		acc, _ := loadManagedAccount(e)
		if acc == nil && known && prev.Base.Index == e.AuthIndex {
			next[key] = prev.withHost(e)
			continue
		}
		if acc == nil && hostauth.ProviderOfEntry(e) == "" {
			continue
		}
		r := rowFor(e, key, acc)
		r.multi = multi
		next[key] = r
	}
	for key, r := range old {
		if _, found := next[key]; found || counts[fileKey(r.Base.Name)] > 0 {
			continue
		}
		if (r.Entry.Path != "" && !diskOK && r.verifyUntil.IsZero()) || time.Now().Before(r.verifyUntil) {
			next[key] = r
		}
	}
	carryPanelVersions(old, next)
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.generation != start {
		x.reconcile()
		return errPanelScanSuperseded
	}
	for k := range x.rows {
		if _, ok := next[k]; !ok {
			x.remove(k)
		}
	}
	for _, r := range next {
		x.put(r)
	}
	x.ready, x.stale = true, false
	x.lastSuccess = time.Now()
	return nil
}

func (r PanelRow) withHost(e hostauth.HostAuthEntry) PanelRow {
	if e.AuthIndex == "" {
		return r
	}
	r.Entry = e
	r.Base.Status, r.Base.Disabled = AcctStatus(e), e.Disabled
	r.Base.Index = e.AuthIndex
	if e.ID != "" && !filepath.IsAbs(e.ID) {
		r.Base.ID = e.ID
	}
	if r.Base.State == "pending_index" {
		r.Base.State = "ready"
	}
	return r
}
