package schedule

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// RequestInterceptResponse is the empty (pass-through) ABI response.
type RequestInterceptResponse struct{}

// The interception RequestID is not an executor or usage ID. In particular a
// single lifecycle may select more than one credential. Only the executor can
// own a reservation and reliably release it on every exit.
func HandleInterceptAfter(_ []byte) ([]byte, error) { return shared.OK(struct{}{}) }

// Never journal the full ABI record: it can contain API keys, headers, session
// identifiers, and upstream error bodies.
type usageRecord struct {
	RequestID, SelectionID, AuthID, AuthIndex, Provider, Model, Alias, RequestedAt string
	Detail                                                                         struct {
		InputTokens, OutputTokens, CachedTokens, CacheReadTokens, CacheCreationTokens, TotalTokens int64
	}
}

type usageEvent struct {
	ID, Index, AuthID, Provider, Owner, Model string
	At                                        time.Time
	Total, Input, Output, Cached              int64
}

func usageDigest(parts ...string) string {
	sum := sha256.Sum256(shared.MustJSON(parts))
	return hex.EncodeToString(sum[:])
}

func HandleUsageRecord(raw []byte) ([]byte, error) {
	var rec usageRecord
	if json.Unmarshal(raw, &rec) != nil {
		return nil, errors.New("invalid usage record")
	}
	provider := strings.ToLower(strings.TrimSpace(rec.Provider))
	// CPA broadcasts usage for other plugins and native providers as well.
	switch provider {
	case "", "workbuddy", "workbuddy-cn", "codearts":
	default:
		return shared.OK(struct{}{})
	}
	d := rec.Detail
	if d.TotalTokens <= 0 {
		d.TotalTokens = d.InputTokens + d.OutputTokens
	}
	if d.TotalTokens <= 0 {
		return shared.OK(struct{}{})
	}
	if d.CachedTokens == 0 {
		d.CachedTokens = d.CacheReadTokens + d.CacheCreationTokens
	}
	e := usageEvent{Index: strings.TrimSpace(rec.AuthIndex), AuthID: strings.TrimSpace(rec.AuthID), Provider: provider,
		Model: quotaModelName(shared.FirstNonEmpty(rec.Model, rec.Alias)), Total: d.TotalTokens, Input: d.InputTokens, Output: d.OutputTokens, Cached: d.CachedTokens}
	if e.Index == "" && e.AuthID == "" {
		return nil, errors.New("usage account missing")
	}
	at, dated := parseQuotaTimestamp(rec.RequestedAt)
	if !dated {
		at = time.Now()
	}
	e.At = at.UTC()
	// CPA UsageRecord.RequestID is per execution, including retries. Do not
	// deduplicate by trace, model or token counts alone. Legacy records without
	// any stable identity must remain distinct, including across local retries.
	switch {
	case strings.TrimSpace(rec.RequestID) != "":
		e.ID = usageDigest("request", strings.TrimSpace(rec.RequestID))
	case dated:
		e.ID = usageDigest("legacy", strings.TrimSpace(rec.SelectionID), e.At.Format(time.RFC3339Nano), strings.ToLower(e.Model), fmt.Sprint(d))
	default:
		e.ID = usageDigest("delivery", rand.Text())
	}
	if err := settleUsage(e, ""); err != nil {
		return nil, err
	}
	return shared.OK(struct{}{})
}

var errUsageIdentity = errors.New("usage account identity mismatch")

// Bind both identifiers to one managed CPA entry. Never redirect an already
// bound event by filename after deletion or index reassignment.
func (e *usageEvent) resolve() error {
	files, err := hostauth.ManagedAuthFiles()
	if err != nil {
		return errors.New("usage account lookup failed")
	}
	var match *hostauth.HostAuthEntry
	var referenceFound bool
	for i := range files {
		f := &files[i]
		matches := func(ref string) bool { return ref != "" && (ref == f.AuthIndex || ref == f.ID || ref == f.Name) }
		indexMatches, idMatches := matches(e.Index), matches(e.AuthID)
		referenceFound = referenceFound || indexMatches || idMatches
		if f.AuthIndex == "" || (e.Index != "" && !indexMatches) || (e.AuthID != "" && !idMatches) {
			continue
		}
		if match != nil {
			return errUsageIdentity
		}
		match = f
	}
	if match == nil {
		if referenceFound {
			return errUsageIdentity
		}
		return errors.New("usage account not listed")
	}
	if e.Owner != "" && match.AuthIndex != e.Index {
		return errUsageIdentity
	}
	e.Index = match.AuthIndex
	if match.Name != "" {
		e.AuthID = match.Name
	}
	return nil
}

func usageOwner(index, name string, raw []byte) (string, string) {
	var doc struct {
		Account struct{ UID string }
		UserID  string `json:"user_id"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return "", ""
	}
	provider := internal.ProviderKeyFromStorage(raw)
	uid := strings.TrimSpace(doc.Account.UID)
	if provider == "codearts" && uid == "" {
		uid = strings.TrimSpace(doc.UserID)
	}
	if uid == "" || provider == "" || name == "" || index == "" {
		return "", provider
	}
	return usageDigest(index, name, provider, uid), provider
}

// settleUsage owns the same document lock as config/reset/credential updates.
// Read the host response directly so the name and index can be verified inside
// the lock before saving. A cold read failure still leaves a durable event.
func settleUsage(e usageEvent, path string) error {
	if err := e.resolve(); err != nil {
		if path == "" && !errors.Is(err, errUsageIdentity) {
			return queueUsageFailure(e, err)
		}
		return err
	}
	lock := hostauth.AuthDocLock(e.Index)
	lock.Lock()
	changed, err := applyUsageLocked(e, path)
	lock.Unlock()
	if changed {
		internal.WarmAccountFromAuthIndex(e.Index)
	}
	return err
}

func applyUsageLocked(e usageEvent, path string) (bool, error) {
	replay := path != ""
	if !replay {
		path = usagePath(e)
	}
	previous, exists, err := readPendingUsage(path)
	if err != nil {
		return false, err
	}
	if replay && !exists {
		return false, nil
	} // already finished by another delivery
	if exists {
		// A later read cannot establish who owned this index when the usage
		// arrived. Keep the unbound event on disk for reconciliation.
		if previous.Owner == "" {
			return false, errors.New("usage journal owner unverified; reconciliation required")
		}
		if previous.ID != e.ID || previous.Index != e.Index {
			return false, errors.New("usage journal identity mismatch")
		}
		e.At, e.Owner = previous.At, previous.Owner
		if previous.Model != e.Model || previous.Total != e.Total || previous.Input != e.Input || previous.Output != e.Output || previous.Cached != e.Cached {
			return false, errors.New("conflicting usage delivery")
		}
	}
	fail := func(err error) (bool, error) {
		if !exists {
			return false, errors.Join(err, writeUsageFile(path, e))
		}
		return false, err
	}
	resp, err := hostauth.GetAuthByIndexOnly(e.Index)
	if err != nil || len(resp.JSON) == 0 {
		// A transient RPC failure need not make a later replay blind to a
		// replacement. Use the trusted file for identity only, never for RMW.
		if !exists && e.AuthID != "" {
			receipt := hostauth.SaveReceipt{Name: e.AuthID, Path: filepath.Join(hostauth.CachedAuthDir(), e.AuthID)}
			if raw, readErr := hostauth.ReadSavedAuth(receipt); readErr == nil && json.Valid(raw) {
				e.Owner, _ = usageOwner(e.Index, e.AuthID, raw)
			}
		}
		return fail(errors.New("usage account read failed"))
	}
	owner, provider := usageOwner(e.Index, resp.Name, resp.JSON)
	if (resp.AuthIndex != "" && resp.AuthIndex != e.Index) || resp.Name == "" || (e.AuthID != "" && e.AuthID != resp.Name) ||
		(e.Owner != "" && e.Owner != owner) || provider == "" || (e.Provider != "" && e.Provider != provider && !(e.Provider == "workbuddy" && provider == "workbuddy-cn")) {
		return false, errors.New("usage credential identity mismatch")
	}
	if owner == "" {
		return fail(errors.New("usage credential owner unavailable"))
	}
	e.Owner = owner
	var doc map[string]json.RawMessage
	var q tokenQuotaConfig
	if json.Unmarshal(resp.JSON, &doc) != nil || doc == nil || (doc[tokenQuotaKey] != nil && json.Unmarshal(doc[tokenQuotaKey], &q) != nil) {
		return fail(errors.New("invalid usage ledger"))
	}
	dir := filepath.Dir(path)
	recorded, err := q.usageRecorded(dir, owner, e.ID)
	if err != nil {
		return fail(err)
	}
	if recorded {
		return false, removePendingUsage(path)
	}
	// Persist before host.auth.save. The receipt is in the SAME document write
	// as all counters, so a lost reply or a crash before unlink is replay-safe.
	if !exists {
		if err := writeUsageFile(path, e); err != nil {
			return false, err
		}
	}
	if err := q.addReceipt(dir, owner, e.ID); err != nil {
		return false, err
	}
	q.addUsage(e)
	doc[tokenQuotaKey] = shared.MustJSON(q)
	if err := hostauth.SaveAuth(resp.Name, shared.MustJSON(doc)); err != nil {
		return false, errors.New("usage save unconfirmed; queued for replay")
	}
	return true, removePendingUsage(path)
}

func (q *tokenQuotaConfig) addUsage(e usageEvent) {
	q.ensureMaps()
	q.UsedTokens += e.Total
	q.InputTokens += e.Input
	q.OutputTokens += e.Output
	q.CachedTokens += e.Cached
	_, key := modelLimitFor(q, e.Model)
	c := q.Models[key]
	if c == nil {
		c = &tokenCounters{}
		q.Models[key] = c
	}
	c.UsedTokens += e.Total
	c.InputTokens += e.Input
	c.OutputTokens += e.Output
	c.CachedTokens += e.Cached
	c.Requests++
	quotaAddToBuckets(q, e.At, e.Total, e.Input, e.Output, e.Cached, key)
}
