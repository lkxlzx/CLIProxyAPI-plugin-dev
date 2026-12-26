package schedule

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
)

// An attempt owns a unique lease even without a host request ID. No TTL: a
// stream can remain active arbitrarily long. Usage callbacks never own leases.
type QuotaLease struct {
	owner, model string
	tokens       int64
}

var leases = struct {
	sync.Mutex
	active map[*QuotaLease]struct{}
}{active: make(map[*QuotaLease]struct{})}

func (l *QuotaLease) Release() {
	if l == nil {
		return
	}
	leases.Lock()
	delete(leases.active, l)
	leases.Unlock()
}

// AdmitTokenQuota takes an already resolved auth index. A non-empty message
// means no admission; a nil lease is valid for unrestricted accounts.
func AdmitTokenQuota(index, model string, body []byte) (*QuotaLease, int, string) {
	return checkTokenQuota(strings.TrimSpace(index), model, body, true)
}

// PrecheckTokenQuota remains a read-only preview for callers with a file ID.
func PrecheckTokenQuota(index, authID, model string, body []byte) (bool, int, string) {
	idx := internal.ResolveAuthIndex(internal.FirstNonEmptyLocal(index, authID))
	_, retry, msg := checkTokenQuota(idx, model, body, false)
	return msg != "", retry, msg
}

func checkTokenQuota(index, model string, body []byte, reserve bool) (*QuotaLease, int, string) {
	if index == "" {
		return nil, 0, ""
	}
	// Serialize the ledger snapshot with usage and management writes, not with
	// other accounts' upstream requests. The leases mutex only covers memory.
	lock := hostauth.AuthDocLock(index)
	lock.Lock()
	defer lock.Unlock()
	raw, resp, err := hostauth.GetAuth(index)
	var doc struct {
		Quota tokenQuotaConfig `json:"token_quota"`
	}
	if err != nil || (resp.AuthIndex != "" && resp.AuthIndex != index) || json.Unmarshal(raw, &doc) != nil {
		return nil, 0, "WorkBuddy token quota unavailable"
	}
	q := &doc.Quota
	if !q.Enabled || (q.LimitTokens <= 0 && len(q.ModelLimits) == 0) {
		return nil, 0, ""
	}
	owner, _ := usageOwner(index, resp.Name, raw)
	if owner == "" {
		return nil, 0, "WorkBuddy token quota identity unavailable"
	}
	// Include failed writes before the next worker pass. If CPA committed but
	// lost the reply, the in-document receipt already covers that amount.
	if err := visitPendingUsage(nil, func(e usageEvent, path string) error {
		if e.Index != index || e.Owner != owner || (e.AuthID != "" && e.AuthID != resp.Name && e.AuthID != index) {
			return nil
		}
		recorded, err := q.usageRecorded(filepath.Dir(path), owner, e.ID)
		if err != nil || recorded {
			return err
		}
		q.addUsage(e)
		if q.UsageEvents == nil {
			q.UsageEvents = map[string]bool{}
		}
		q.UsageEvents[e.ID] = true
		return nil
	}); err != nil {
		return nil, 0, "WorkBuddy pending usage unavailable"
	}
	m := quotaModelName(model)
	_, key := modelLimitFor(q, m)
	remaining := quotaEffectiveRemaining(q, quotaBucket(q, time.Now()), key)
	estimate := estimateTokenQuotaRequest(body)
	leases.Lock()
	defer leases.Unlock()
	for l := range leases.active {
		if l.owner != owner {
			continue
		}
		if !remaining.AccountUnlimited {
			remaining.AccountRemaining -= l.tokens
		}
		if !remaining.ModelUnlimited && strings.EqualFold(l.model, key) {
			remaining.ModelRemaining -= l.tokens
		}
	}
	accountExceeded := !remaining.AccountUnlimited && estimate > remaining.AccountRemaining
	modelExceeded := !remaining.ModelUnlimited && estimate > remaining.ModelRemaining
	switch {
	case accountExceeded && modelExceeded:
		return nil, 60, "WorkBuddy account and model token quota exceeded for " + m
	case accountExceeded:
		return nil, 60, "WorkBuddy account token quota exceeded for " + m
	case modelExceeded:
		return nil, 60, "WorkBuddy model token quota exceeded for " + m
	}
	if !reserve || remaining.Unlimited {
		return nil, 0, ""
	}
	l := &QuotaLease{owner: owner, model: key, tokens: estimate}
	leases.active[l] = struct{}{}
	return l, 0, ""
}
