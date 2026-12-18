package cooldown

import (
	"math"
	"sync"
	"time"
)

// Entry is one active cooldown record for an (account, model) pair.
type Entry struct {
	Until    time.Time
	Category string
	Code     string
	Model    string
	RawMsg   string
	Capped   bool
	Updated  time.Time
}

const maxEntries = 512

type store struct {
	mu    sync.RWMutex
	items map[string]Entry // key: authIndex + "|" + normalizedModel
}

var defaultStore = &store{items: map[string]Entry{}}

func key(authIndex, model string) string {
	return authIndex + "|" + NormalizeModel(model)
}

// Mark records a cooldown from a Parsed result. No-op when parsed.UntilSet is
// false (the upstream supplied no time hint — never invent a duration).
// For the same key an existing deadline is only ever extended, never shortened.
func Mark(authIndex, model string, parsed Parsed, now time.Time) {
	if authIndex == "" || !parsed.UntilSet || !parsed.Until.After(now) {
		return
	}
	m := NormalizeModel(model)
	if m == "unknown" && parsed.Model != "" {
		m = parsed.Model
	}
	k := authIndex + "|" + m
	ent := Entry{
		Until: parsed.Until, Category: parsed.Category, Code: parsed.Code,
		Model: m, RawMsg: parsed.RawMsg, Capped: parsed.Capped, Updated: now,
	}
	defaultStore.mu.Lock()
	defer defaultStore.mu.Unlock()
	pruneLocked(now)
	if old, ok := defaultStore.items[k]; ok && old.Until.After(ent.Until) {
		// keep the later deadline, refresh reason metadata from the new event
		ent.Until = old.Until
	}
	defaultStore.items[k] = ent
	if len(defaultStore.items) > maxEntries {
		evictOldestLocked()
	}
}

// Check reports whether (authIndex, model) is currently cooling down, the
// remaining duration and the entry. Expired entries are removed lazily.
func Check(authIndex, model string, now time.Time) (bool, time.Duration, Entry) {
	if authIndex == "" {
		return false, 0, Entry{}
	}
	k := key(authIndex, model)
	defaultStore.mu.Lock()
	defer defaultStore.mu.Unlock()
	pruneLocked(now)
	ent, ok := defaultStore.items[k]
	if !ok || !ent.Until.After(now) {
		return false, 0, Entry{}
	}
	return true, ent.Until.Sub(now), ent
}

// Clear removes a single (authIndex, model) cooldown (manual/admin use).
func Clear(authIndex, model string) {
	defaultStore.mu.Lock()
	defer defaultStore.mu.Unlock()
	delete(defaultStore.items, key(authIndex, model))
}

// ClearAll removes every cooldown record.
func ClearAll() {
	defaultStore.mu.Lock()
	defer defaultStore.mu.Unlock()
	defaultStore.items = map[string]Entry{}
}

// List returns all active (non-expired) cooldowns.
func List(now time.Time) []Entry {
	defaultStore.mu.Lock()
	defer defaultStore.mu.Unlock()
	pruneLocked(now)
	out := make([]Entry, 0, len(defaultStore.items))
	for _, e := range defaultStore.items {
		out = append(out, e)
	}
	return out
}

// SecondsUntil converts a remaining duration into the whole seconds reported to
// the host (ceil, at least 1). A zero/expired duration returns 0.
func SecondsUntil(d time.Duration) int {
	if d <= 0 {
		return 0
	}
	return int(math.Ceil(d.Seconds()))
}

func pruneLocked(now time.Time) {
	for k, e := range defaultStore.items {
		if !e.Until.After(now) {
			delete(defaultStore.items, k)
		}
	}
}

func evictOldestLocked() {
	var oldestKey string
	var oldest time.Time
	for k, e := range defaultStore.items {
		if oldestKey == "" || e.Until.Before(oldest) {
			oldestKey, oldest = k, e.Until
		}
	}
	if oldestKey != "" {
		delete(defaultStore.items, oldestKey)
	}
}
