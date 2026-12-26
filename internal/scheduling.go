package internal

// scheduling.go: smart scheduler that writes auto priority (expiry-first) and
// weight (near-expiry-balance-first) into each auth doc's priority/weight keys,
// which CPA's native WeightedRoundRobinSelector consumes. Ported from V2
// scheduling.go (compute core). The global on/off toggle lives in feature_schedule.go.

import (
	"encoding/json"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

const (
	// Per-auth min interval between priority/weight recomputes. Must be strictly
	// SHORTER than the background ticker interval (5s) or the "< throttle" check
	// would reject every tick. Safe to keep short because a write only happens
	// when the computed value actually CHANGES.
	schedThrottle = 3 * time.Second
)

type SchedPrefs struct {
	ExpiryEnabled bool
	WeightEnabled bool
	WeightScale   int64 // credits per 1 weight
	WeightMin     int64
	WeightMax     int64
}

func DefaultSchedPrefs() SchedPrefs {
	return SchedPrefs{ExpiryEnabled: true, WeightEnabled: true, WeightScale: 300, WeightMin: 1, WeightMax: 64}
}

var (
	schedWriteMu    sync.Mutex
	schedGeneration uint64
	schedLastWrite  = map[string]time.Time{}
)

// maxSchedLastWrite bounds the throttle map (V3 #23). Entries past the throttle
// window are meaningless (they no longer suppress anything), so prune them once
// the map grows large.
const maxSchedLastWrite = 1024

func pruneSchedLastWriteLocked(now time.Time) {
	if len(schedLastWrite) < maxSchedLastWrite {
		return
	}
	for k, t := range schedLastWrite {
		if now.Sub(t) >= schedThrottle {
			delete(schedLastWrite, k)
		}
	}
}

// MinExpiringDays returns the smallest non-negative package expiry (days) among
// packages that still have credits and are NOT already expired. Expired packages
// (Days<0) are excluded — otherwise a lingering expired package would pin an
// account to "expires today" (priority 100) even when the real nearest valid
// package expires in 30 days, contradicting the panel's 临期 column. If EVERY
// remaining package is already expired, the account is maximally urgent → (0,true).
func MinExpiringDays(snap *core.CreditSnapshot) (int, bool) {
	if snap == nil {
		return 0, false
	}
	best := -1
	hasExpiredWithRemain := false
	for _, p := range snap.Packages {
		if p.Remain <= 0 {
			continue
		}
		if p.Days < 0 {
			// Already expired but still carries credits → force urgent, but don't
			// let it define a "days" value for near-expiry math.
			hasExpiredWithRemain = true
			continue
		}
		if best < 0 || p.Days < best {
			best = p.Days
		}
	}
	if best >= 0 {
		return best, true
	}
	if hasExpiredWithRemain {
		return 0, true // all valid packages expired → top priority
	}
	return 0, false
}

// scheduling tiers: priority is bucketed into 10 discrete tiers so accounts that
// expire in the same window share ONE priority bucket — within a bucket CPA's
// WeightedRoundRobinSelector then distributes traffic by weight (a continuous
// 0..100 priority would give almost every account its own tier, making weight a
// no-op). Nearer expiry → higher tier → drained first.
const (
	schedTiers    = 10 // number of discrete priority tiers (1..10)
	schedTierStep = 3  // days per tier: [0,3)=tier10, [3,6)=9, ... [27,30)=1, >=30=tier0
)

// ComputeAutoPriority maps the most-imminent package expiry to one of 10 tiers,
// returned as tier*10 (0,10,20,...,100). days<=0 -> 100 (top), days>=30 -> 0.
func ComputeAutoPriority(snap *core.CreditSnapshot, p SchedPrefs) int64 {
	days, ok := MinExpiringDays(snap)
	if !ok {
		return 0
	}
	if days <= 0 {
		return schedTiers * 10 // 100, most urgent
	}
	if days >= schedTierStep*schedTiers { // >=30
		return 0
	}
	// Nearer days → higher tier. tier in [1,9] for days in (0,30).
	tier := schedTiers - (days / schedTierStep) // days/3: 0..9 -> tier 10..1
	if tier < 1 {
		tier = 1
	}
	if tier > schedTiers {
		tier = schedTiers
	}
	return int64(tier) * 10
}

// TotalExpiringCredits sums remaining credits expiring within 15 days.
func TotalExpiringCredits(snap *core.CreditSnapshot) float64 {
	if snap == nil {
		return 0
	}
	total := 0.0
	for _, p := range snap.Packages {
		if p.Remain <= 0 {
			continue
		}
		if p.Days < 0 {
			continue
		}
		if p.Days <= 15 {
			total += p.Remain
		}
	}
	return total
}

// ComputeAutoWeight: weight scales with near-expiry credit amount.
func ComputeAutoWeight(snap *core.CreditSnapshot, p SchedPrefs) int64 {
	if snap == nil {
		return p.WeightMin
	}
	scale := p.WeightScale
	if scale <= 0 {
		scale = 300
	}
	w := int64(TotalExpiringCredits(snap)) / scale
	if w < p.WeightMin {
		w = p.WeightMin
	}
	if p.WeightMax > 0 && w > p.WeightMax {
		w = p.WeightMax
	}
	return w
}

// ApplySmartSchedulingFor writes computed priority/weight into the account's auth
// doc. No-op when scheduling is off. Throttled per auth_index.
var schedEnabledHook = func() bool { return SchedEnabledDefault }

// SchedEnabledDefault 由根通过 SetSchedEnabledHook 注入实际开关。
var SchedEnabledDefault = true

func SetSchedEnabledHook(fn func() bool) { schedEnabledHook = fn }

// SchedActive reports whether the injected toggle currently enables auto-
// rebalance (diagnostics/tests). Reports the hook value, not the raw default.
func SchedActive() bool { return schedEnabledHook() }

// InvalidateScheduling retires both queued work and the previous generation's
// throttle. The toggle owner calls this while disabled, before restoring docs.
func InvalidateScheduling() {
	schedWriteMu.Lock()
	schedGeneration++
	clear(schedLastWrite)
	schedWriteMu.Unlock()
}

func schedCurrent(generation uint64, index string) bool {
	if !schedEnabledHook() {
		return false
	}
	schedWriteMu.Lock()
	defer schedWriteMu.Unlock()
	return generation == schedGeneration && time.Since(schedLastWrite[index]) >= schedThrottle
}

func ApplySmartSchedulingFor(acc *core.Account, authIndex string, snap *core.CreditSnapshot) {
	authIndex = strings.TrimSpace(authIndex)
	if acc == nil || snap == nil || authIndex == "" {
		return
	}
	// Sample before the enabled check: an off/on cycle during that check must
	// not make an old credit snapshot eligible for the new generation.
	schedWriteMu.Lock()
	generation := schedGeneration
	last := schedLastWrite[authIndex]
	schedWriteMu.Unlock()
	if time.Since(last) < schedThrottle || !schedEnabledHook() {
		return
	}

	p := DefaultSchedPrefs()
	// Hold the shared per-document lock across the whole read-modify-write so
	// this scheduling write does not clobber a concurrent proxy/checkin/quota
	// edit on the same credential.
	lock := hostauth.AuthDocLock(authIndex)
	lock.Lock()
	defer lock.Unlock()
	if !schedCurrent(generation, authIndex) {
		return
	}
	raw, resp, err := hostauth.GetAuth(authIndex)
	if err != nil {
		return
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil || doc == nil {
		return
	}
	if _, isExport := doc["accounts"]; isExport {
		return
	}
	// Back up the ORIGINAL priority/weight exactly once (the first time we take
	// over), so disabling smart scheduling can restore the pre-write values.
	// We mark taken-over state with "sched_auto_priority"; presence == already
	// managed, so we never overwrite the backup.
	if _, managed := doc["sched_auto_priority"]; !managed {
		BackupInt(doc, "priority", "sched_prev_priority")
		BackupInt(doc, "weight", "sched_prev_weight")
	}
	changed := false
	if p.ExpiryEnabled {
		auto := ComputeAutoPriority(snap, p)
		if SetJSONInt(doc, "priority", auto) {
			changed = true
		}
		if SetJSONInt(doc, "sched_auto_priority", auto) {
			changed = true
		}
	}
	if p.WeightEnabled {
		auto := ComputeAutoWeight(snap, p)
		if SetJSONInt(doc, "weight", auto) {
			changed = true
		}
		if SetJSONInt(doc, "sched_auto_weight", auto) {
			changed = true
		}
	}
	if changed {
		out, err := json.Marshal(doc)
		if err != nil || !schedCurrent(generation, authIndex) || hostauth.SaveAuth(resp.Name, out) != nil {
			return
		}
	}
	// Still under the document lock, so a waiter sees either this successful
	// processing time or no throttle at all if reading/saving failed.
	schedWriteMu.Lock()
	if generation == schedGeneration {
		now := time.Now()
		pruneSchedLastWriteLocked(now)
		schedLastWrite[authIndex] = now
	}
	schedWriteMu.Unlock()
}

// SetJSONInt sets doc[key]=n and reports whether it changed.
func SetJSONInt(doc map[string]json.RawMessage, key string, n int64) bool {
	if cur, ok := doc[key]; ok {
		var existing int64
		if json.Unmarshal(cur, &existing) == nil && existing == n {
			return false
		}
	}
	b, _ := json.Marshal(n)
	doc[key] = b
	return true
}

// BackupInt records doc[key]'s current value under backupKey (only if the source
// key exists and the backup isn't already present), so scheduled writes can be
// reverted later.
func BackupInt(doc map[string]json.RawMessage, key, backupKey string) {
	if _, exists := doc[backupKey]; exists {
		return
	}
	if v, ok := doc[key]; ok {
		doc[backupKey] = v
	}
}

// ---- scheduling toggle persistence ----
// The on/off switch lives in an atomic flag (process memory). Without persisting
// it, every plugin reload resets it to OFF and the background tick silently stops
// rebalancing. Persist to a sidecar and restore on init.
type schedStateFile struct {
	Enabled bool `json:"enabled"`
}

func schedStatePath() string {
	return shared.ResolveStorePath(hostauth.AuthDir(), "workbuddy-sched.dat")
}

// LoadSchedEnabled returns the persisted toggle (default false). The second
// return reports whether a valid persisted value was actually read; callers can
// distinguish "missing/disabled" from "read failed/corrupt".
func LoadSchedEnabled() (bool, bool) {
	st := &schedStateFile{}
	raw, err := os.ReadFile(schedStatePath())
	if err != nil {
		if os.IsNotExist(err) {
			return false, true
		}
		return false, false
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return false, true
	}
	if err := json.Unmarshal(raw, st); err != nil {
		return false, false
	}
	return st.Enabled, true
}

// PersistSchedEnabled saves the toggle to the sidecar and returns the write
// result so the API can refuse to publish an unpersisted state.
func PersistSchedEnabled(enabled bool) error {
	if err := shared.SaveJSONFile(schedStatePath(), &schedStateFile{Enabled: enabled}); err != nil {
		shared.Log("error", "persist sched toggle failed", map[string]any{"err": err.Error()})
		return err
	}
	return nil
}
