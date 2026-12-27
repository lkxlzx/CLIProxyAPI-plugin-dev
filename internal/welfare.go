package internal

// welfare.go: local credit ledger + welfare-granted accumulator, ported from V2
// credit_history.go. WorkBuddy exposes package balances but no transaction
// history endpoint, so we record observed balance changes and welfare claims
// locally in a sidecar *.dat file (keyed by uid), and surface:
//   - 已获取福利积分 (welfare_granted): accrues only at claim actions;
//   - credit_history: the balance-change ledger the UI renders;
//   - today_consumed: today's consumption computed server-side.

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/infoengine"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

const (
	creditHistoryFileName = "workbuddy-credit-history.dat"
	creditLastGoodName    = "workbuddy-credit-last-good.dat"
	creditHistoryLimit    = 100
)

type CreditHistoryEntry struct {
	Time    string  `json:"time"`
	Type    string  `json:"type"`
	Amount  float64 `json:"amount"`
	Balance float64 `json:"balance"`
	Used    float64 `json:"used"`
	Note    string  `json:"note,omitempty"`
}

type CreditHistoryAccount struct {
	AuthIndex          string               `json:"auth_index,omitempty"`
	AuthID             string               `json:"auth_id,omitempty"`
	UID                string               `json:"uid,omitempty"`
	Label              string               `json:"label,omitempty"`
	LastRemain         float64              `json:"last_remain"`
	LastUsed           float64              `json:"last_used"`
	LastSize           float64              `json:"last_size"`
	WelfareGranted     float64              `json:"welfare_granted,omitempty"`
	PendingGrantCredit float64              `json:"pending_grant_credit,omitempty"`
	WelfareDedupedKeys []string             `json:"welfare_deduped_keys,omitempty"`
	Packages           []map[string]any     `json:"packages,omitempty"`
	Entries            []CreditHistoryEntry `json:"entries,omitempty"`
	// The list is bounded. Keep the coverage of discarded transactions and
	// their latest CST day's subtotals separate from the display rows.
	HistoryTracked  bool    `json:"history_tracked,omitempty"`
	UnknownThrough  string  `json:"unknown_through,omitempty"`
	DroppedFrom     string  `json:"dropped_from,omitempty"`
	DroppedThrough  string  `json:"dropped_through,omitempty"`
	DroppedConsumed float64 `json:"dropped_consumed,omitempty"`
	DroppedGranted  float64 `json:"dropped_granted,omitempty"`
	LastUpdate      string  `json:"last_update,omitempty"`
}

type CreditHistoryFile struct {
	Version  int                             `json:"version"`
	Accounts map[string]CreditHistoryAccount `json:"accounts"`
}

var welfareMu sync.Mutex

func CreditHistoryPath() string {
	return shared.ResolveStorePath(hostauth.AuthDir(), creditHistoryFileName)
}

func LoadCreditHistory() *CreditHistoryFile {
	st := &CreditHistoryFile{Version: 1, Accounts: map[string]CreditHistoryAccount{}}
	shared.LoadJSONFile(CreditHistoryPath(), st)
	if st.Accounts == nil {
		st.Accounts = map[string]CreditHistoryAccount{}
	}
	// Old sidecars did not record evictions. A full list with no initial
	// baseline might already be missing earlier transactions.
	for key, a := range st.Accounts {
		if !a.HistoryTracked {
			if len(a.Entries) >= creditHistoryLimit && a.Entries[0].Type != "snapshot" {
				a.UnknownThrough = a.Entries[0].Time
			}
			a.HistoryTracked = true
			st.Accounts[key] = a
		}
	}
	return st
}

func SaveCreditHistory(st *CreditHistoryFile) { _ = shared.SaveJSONFile(CreditHistoryPath(), st) }

// CreditKey namespaces by provider so the SAME uid on different realms (a user's
// WorkBuddy intl + cn accounts share a uid) never collide in the ledger.
func CreditKey(provider string, uid string) string {
	if s := strings.TrimSpace(uid); s != "" {
		return strings.TrimSpace(provider) + "|uid:" + s
	}
	return ""
}

func RoundCredit(v float64) float64 { return float64(int64(v*100+0.5)) / 100 }

// --- persistent last-good credit snapshot --------------------------------
//
// The infoengine cache is in-memory and drops a stale value after repeated
// failures; a process restart starts empty. Both used to make the panel show
// 0 for an enabled account whenever the upstream billing call failed. A small
// sidecar file (keyed by provider|uid) keeps the last VALID snapshot so the
// balance survives restart/outage and is restored immediately on the next read.

type creditLastGoodFile struct {
	Version int                        `json:"version"`
	Items   map[string]json.RawMessage `json:"items,omitempty"`
}

var (
	creditLastGoodMu sync.Mutex
	creditLastGood   *creditLastGoodFile
)

func creditLastGoodPath() string {
	return shared.ResolveStorePath(hostauth.AuthDir(), creditLastGoodName)
}

func lastGoodKey(provider, uid string) string {
	if strings.TrimSpace(uid) == "" {
		return ""
	}
	return strings.TrimSpace(provider) + "|uid:" + strings.TrimSpace(uid)
}

func loadCreditLastGood() *creditLastGoodFile {
	if creditLastGood != nil {
		return creditLastGood
	}
	creditLastGood = &creditLastGoodFile{Version: 1, Items: map[string]json.RawMessage{}}
	shared.LoadJSONFile(creditLastGoodPath(), creditLastGood)
	if creditLastGood.Items == nil {
		creditLastGood.Items = map[string]json.RawMessage{}
	}
	return creditLastGood
}

// CreditLastGoodLoad returns the persisted last-valid credit snapshot for an
// account, or nil when none is stored.
func CreditLastGoodLoad(provider, uid string) *core.CreditSnapshot {
	key := lastGoodKey(provider, uid)
	if key == "" {
		return nil
	}
	creditLastGoodMu.Lock()
	defer creditLastGoodMu.Unlock()
	st := loadCreditLastGood()
	raw, ok := st.Items[key]
	if !ok || len(raw) == 0 {
		return nil
	}
	snap := &core.CreditSnapshot{}
	if json.Unmarshal(raw, snap) != nil {
		return nil
	}
	if !snap.HasBalance() {
		return nil
	}
	return snap
}

// CreditLastGoodSave persists only snapshots with a known balance.
func CreditLastGoodSave(provider, uid string, snap *core.CreditSnapshot) {
	if !snap.HasBalance() {
		return
	}
	key := lastGoodKey(provider, uid)
	if key == "" {
		return
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		return
	}
	creditLastGoodMu.Lock()
	defer creditLastGoodMu.Unlock()
	st := loadCreditLastGood()
	st.Items[key] = json.RawMessage(raw)
	_ = shared.SaveJSONFile(creditLastGoodPath(), st)
}

// init wires infoengine's last-good credit hook. Done here (not in infoengine)
// to avoid an import cycle: internal imports infoengine.
func init() {
	infoengine.SetCreditLastGoodHooks(CreditLastGoodLoad, CreditLastGoodSave)
}

// creditReversalWindow bounds how stale the consume row may be for a matching
// balance rise to be treated as an upstream flap (provisional charge rollback).
const creditReversalWindow = 2 * time.Minute

// collapseTransientReversal recognizes the upstream flap pattern: a consume
// row is immediately followed by a balance rise of the same amount while used
// returns to its pre-consume value. CodeArts sometimes reports a provisional
// deduction then refunds it seconds later; without collapsing, the ledger
// shows a consume and an offsetting grant that cancel out on balance but
// inflate today_consumed. Returns true when a pair was collapsed.
func collapseTransientReversal(account *CreditHistoryAccount, now string, remain, used, rise float64) bool {
	if account == nil || len(account.Entries) == 0 {
		return false
	}
	last := account.Entries[len(account.Entries)-1]
	if last.Type != "consume" || last.Amount >= 0 {
		return false
	}
	// Must be recent (a rollback reported seconds later, not a real top-up
	// hours after spending).
	nt, err1 := time.ParseInLocation("2006-01-02 15:04:05", now, shared.CSTLoc)
	lt, err2 := time.ParseInLocation("2006-01-02 15:04:05", last.Time, shared.CSTLoc)
	if err1 != nil || err2 != nil || nt.Sub(lt) > creditReversalWindow || nt.Before(lt) {
		return false
	}
	consumed := -last.Amount
	// The rise must match the just-recorded consume and the balance must return
	// to the pre-consume value (last.Balance + consumed). An unrelated top-up
	// has a different magnitude or does not restore the prior balance, so it
	// stays a real grant row.
	if rise < consumed-0.01 || rise > consumed+0.01 {
		return false
	}
	preConsume := last.Balance + consumed
	if remain < preConsume-0.01 || remain > preConsume+0.01 {
		return false
	}
	if used > last.Used+0.01 {
		return false
	}
	account.Entries = account.Entries[:len(account.Entries)-1]
	return true
}

// packageIdentityKey identifies a package instance across snapshots using
// fields present in BOTH the legacy map shape (name/size/cycle_end) and the
// current one, so newly-granted packages can be detected without treating the
// pre-existing history as new after an upgrade.
func packageIdentityKey(p map[string]any) string {
	if p == nil {
		return ""
	}
	return shared.Str(p["name"]) + "|" + shared.Str(p["cycle_end"]) + "|" + strconv.FormatFloat(shared.ToFloat(p["size"]), 'f', -1, 64)
}

func (a *CreditHistoryAccount) trimEntries() {
	a.HistoryTracked = true
	n := len(a.Entries) - creditHistoryLimit
	if n <= 0 {
		return
	}
	for _, row := range a.Entries[:n] {
		if row.Type == "snapshot" {
			continue // Initial balance, not a transaction.
		}
		if a.DroppedFrom == "" {
			a.DroppedFrom = row.Time
		}
		if len(row.Time) >= 10 && !strings.HasPrefix(a.DroppedThrough, row.Time[:10]) {
			a.DroppedConsumed, a.DroppedGranted = 0, 0
		}
		a.DroppedThrough = row.Time
		switch row.Type {
		case "consume":
			a.DroppedConsumed = RoundCredit(a.DroppedConsumed + math.Abs(row.Amount))
		case "checkin", "daily", "growth", "travel", "lottery":
			a.DroppedGranted = RoundCredit(a.DroppedGranted + math.Max(row.Amount, 0))
		}
	}
	a.Entries = a.Entries[n:]
}

func (a CreditHistoryAccount) truncated(start, end string) bool {
	return (a.UnknownThrough != "" && start <= a.UnknownThrough) ||
		(a.DroppedThrough != "" && start <= a.DroppedThrough && (end == "" || end >= a.DroppedFrom))
}

// appendTypedGrantLocked writes a typed grant row + welfare accrual under the
// already-held welfareMu. Returns false when the dedupe key was already used.
// pending controls whether the amount is remembered in PendingGrantCredit to
// suppress a duplicate generic 积分增加 row on the next balance rise; callers
// that handle the same rise explicitly pass false.
func appendTypedGrantLocked(account *CreditHistoryAccount, amount float64, kind, note, dedupeKey string, pending bool) bool {
	if account == nil || amount <= 0 {
		return false
	}
	dedupeKey = strings.TrimSpace(dedupeKey)
	if dedupeKey != "" {
		for _, k := range account.WelfareDedupedKeys {
			if k == dedupeKey {
				return false
			}
		}
	}
	amount = RoundCredit(amount)
	account.WelfareGranted = RoundCredit(account.WelfareGranted + amount)
	if dedupeKey != "" {
		account.WelfareDedupedKeys = append(account.WelfareDedupedKeys, dedupeKey)
		if len(account.WelfareDedupedKeys) > 30 {
			account.WelfareDedupedKeys = account.WelfareDedupedKeys[len(account.WelfareDedupedKeys)-30:]
		}
	}
	account.Entries = append(account.Entries, CreditHistoryEntry{
		Time: shared.NowCSTString(), Type: kind, Amount: amount,
		Balance: account.LastRemain, Used: account.LastUsed, Note: note,
	})
	account.trimEntries()
	if pending {
		account.PendingGrantCredit = RoundCredit(account.PendingGrantCredit + amount)
	}
	return true
}

// newlyGrantedActivePackages returns daily_active_reward packages that were
// not present in the previous snapshot. Their arrival is the server-side grant
// of the intl daily-activity reward (the plugin's report only lights the day;
// the credit package lands the next day), so the ledger records it as a typed
// 每日活跃奖励 row with the real package size (30 historically, 25 after the
// upstream change — never hardcoded).
func newlyGrantedActivePackages(prev, cur []map[string]any) []map[string]any {
	seen := make(map[string]bool, len(prev))
	for _, p := range prev {
		seen[packageIdentityKey(p)] = true
	}
	out := make([]map[string]any, 0)
	for _, p := range cur {
		src := strings.ToLower(strings.TrimSpace(shared.Str(p["grant_source"])))
		if src == "" {
			src = strings.ToLower(strings.TrimSpace(shared.Str(p["grantSource"])))
		}
		if src != "daily_active_reward" {
			continue
		}
		k := packageIdentityKey(p)
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, p)
	}
	return out
}

// RecordCreditSnapshot diffs the latest balance against the last observed one
// and appends consume/grant ledger entries. Returns true when the persisted
// ledger changed (new entry or changed baseline), so callers can know whether
// credit_history moved on this poll.
func RecordCreditSnapshot(acc *core.Account, authIndex, authID string, remain, used, size float64, packages []map[string]any) bool {
	if acc == nil {
		return false
	}
	key := CreditKey(string(acc.Provider), acc.UID)
	if key == "" {
		return false
	}
	// Sentinel guard: enterprise / unlimited plans report -1/-1 (negative
	// remain/size) as "unlimited", not a numeric balance. Recording it as a real
	// value would turn the baseline into -1 and fabricate a huge consume/grant
	// row in the ledger (e.g. from +500 to -1 = -501 consume). Skip those
	// snapshots so the last real balance and its ledger rows stay intact.
	if remain < 0 || size < 0 || used < 0 {
		return false
	}
	welfareMu.Lock()
	defer welfareMu.Unlock()
	st := LoadCreditHistory()
	account, exists := st.Accounts[key]
	if !exists {
		st.Accounts[key] = CreditHistoryAccount{
			AuthIndex: authIndex, AuthID: authID, UID: acc.UID, Label: acc.Nickname,
			LastRemain: remain, LastUsed: used, LastSize: size, Packages: packages,
			HistoryTracked: true,
			LastUpdate:     shared.NowCSTString(),
			Entries:        []CreditHistoryEntry{{Time: shared.NowCSTString(), Type: "snapshot", Balance: remain, Used: used, Note: "初始余额"}},
		}
		SaveCreditHistory(st)
		return true
	}
	changed := false
	// The balance can move in the same direction across polls (e.g. a request
	// settled after the previous snapshot). Compare against the persisted
	// baseline with a 0.0001 guard; a sub-cent drift still updates the baseline
	// so the next real change isn't lost in accumulated rounding noise.
	now := shared.NowCSTString()
	deltaUsed := used - account.LastUsed
	deltaRemain := remain - account.LastRemain
	consumed := deltaUsed
	if consumed <= 0.0001 && deltaRemain < -0.0001 {
		consumed = -deltaRemain
	}
	if consumed > 0.0001 {
		account.Entries = append(account.Entries, CreditHistoryEntry{Time: now, Type: "consume", Amount: -RoundCredit(consumed), Balance: remain, Used: used, Note: "积分消耗"})
		changed = true
	}
	// The intl daily-activity reward lands as a daily_active_reward package (the
	// plugin's report only lights the day; the package is granted the next day).
	// Record each newly-appeared package as a typed 每日活跃奖励 row using its
	// real size (30 historically, 25 after the upstream change — never
	// hardcoded). This runs independently of the balance-rise branch so a
	// simultaneous consume cannot hide the grant.
	activePkgs := newlyGrantedActivePackages(account.Packages, packages)
	if len(activePkgs) > 0 {
		for _, p := range activePkgs {
			amt := RoundCredit(shared.ToFloat(p["size"]))
			if amt <= 0 {
				continue
			}
			key := "daily_active:" + packageIdentityKey(p)
			if appendTypedGrantLocked(&account, amt, "daily", "每日活跃奖励", key, false) {
				changed = true
			}
		}
	}
	if deltaRemain > 0.0001 && deltaUsed <= 0.0001 {
		grant := RoundCredit(deltaRemain)
		flapped := collapseTransientReversal(&account, now, remain, used, grant)
		if flapped {
			// Upstream flapped: the balance returned to its pre-consume value, so
			// the consume row recorded moments ago was a provisional/rolled-back
			// charge. Drop that row instead of keeping a consume + grant pair
			// that double-counts today's consumption.
			changed = true
		} else if len(activePkgs) > 0 {
			// The rise is the daily_active_reward package already recorded above;
			// do not emit a second generic 积分增加 row.
			changed = true
		} else if account.PendingGrantCredit > 0.0001 {
			// A typed grant (checkin/growth/travel) was already written for this
			// balance rise; consume the pending amount instead of emitting a
			// duplicate generic 积分增加 row.
			if account.PendingGrantCredit >= grant-0.0001 {
				account.PendingGrantCredit = RoundCredit(account.PendingGrantCredit - grant)
				if account.PendingGrantCredit < 0.0001 {
					account.PendingGrantCredit = 0
				}
			} else {
				grant -= RoundCredit(account.PendingGrantCredit)
				account.PendingGrantCredit = 0
				if grant > 0.0001 {
					account.Entries = append(account.Entries, CreditHistoryEntry{Time: now, Type: "grant", Amount: grant, Balance: remain, Used: used, Note: "积分增加"})
					changed = true
				}
			}
		} else {
			account.Entries = append(account.Entries, CreditHistoryEntry{Time: now, Type: "grant", Amount: grant, Balance: remain, Used: used, Note: "积分增加"})
			changed = true
		}
	}
	account.Packages = packages
	// Persist the latest baseline on every call (even when no entry crossed the
	// threshold) so a slow multi-step balance drift (each poll < 0.0001) cannot
	// accumulate forever without producing a ledger row.
	if deltaUsed != 0 || deltaRemain != 0 || size != account.LastSize {
		account.LastRemain = remain
		account.LastUsed = used
		account.LastSize = size
		account.LastUpdate = now
		changed = true
	}
	account.trimEntries()
	st.Accounts[key] = account
	// Only touch disk when something actually changed. The credits poll runs
	// every 2.5s per account; rewriting the whole ledger file on every unchanged
	// poll was pure I/O on the request path.
	if changed {
		SaveCreditHistory(st)
	}
	return changed
}

// AddWelfareGrantDeduped accrues a claim reward into the welfare total, once
// per dedupeKey (dated), preventing double counting across manual+auto runs.
// It does not write a credit-history entry (use AddWelfareGrantTypedDeduped for
// that); kept for callers that only track the welfare total.
func AddWelfareGrantDeduped(acc *core.Account, amount float64, dedupeKey string) bool {
	return AddWelfareGrantTypedDeduped(acc, amount, "grant", "积分增加", dedupeKey, false)
}

// AddWelfareGrantTypedDeduped accrues a claim reward into the welfare total
// AND appends a typed credit-history entry ("checkin" / "growth" / "travel" /
// "lottery" ...), once per dedupeKey. Both the total and the ledger row are
// gated by the same key so repeated manual/auto runs cannot double count.
// recordEntry=false is the legacy total-only behaviour.
func AddWelfareGrantTypedDeduped(acc *core.Account, amount float64, kind, note, dedupeKey string, recordEntry bool) bool {
	if acc == nil || amount <= 0 {
		return false
	}
	key := CreditKey(string(acc.Provider), acc.UID)
	if key == "" {
		return false
	}
	dedupeKey = strings.TrimSpace(dedupeKey)
	welfareMu.Lock()
	defer welfareMu.Unlock()
	st := LoadCreditHistory()
	account, exists := st.Accounts[key]
	if !exists {
		account = CreditHistoryAccount{UID: acc.UID, Label: acc.Nickname}
	}
	if recordEntry {
		if !appendTypedGrantLocked(&account, amount, kind, note, dedupeKey, true) {
			return false
		}
	} else {
		if dedupeKey != "" {
			for _, k := range account.WelfareDedupedKeys {
				if k == dedupeKey {
					return false
				}
			}
		}
		amount = RoundCredit(amount)
		account.WelfareGranted = RoundCredit(account.WelfareGranted + amount)
		if dedupeKey != "" {
			account.WelfareDedupedKeys = append(account.WelfareDedupedKeys, dedupeKey)
			if len(account.WelfareDedupedKeys) > 30 {
				account.WelfareDedupedKeys = account.WelfareDedupedKeys[len(account.WelfareDedupedKeys)-30:]
			}
		}
	}
	st.Accounts[key] = account
	SaveCreditHistory(st)
	return true
}

// WelfareGrantedFor returns the accumulated welfare credits for an account.
func WelfareGrantedFor(acc *core.Account) float64 {
	key := CreditKey(string(acc.Provider), acc.UID)
	if key == "" {
		return 0
	}
	welfareMu.Lock()
	defer welfareMu.Unlock()
	st := LoadCreditHistory()
	if a, ok := st.Accounts[key]; ok {
		return a.WelfareGranted
	}
	return 0
}

// TodayWelfareGrantedFor sums today's (CST) typed welfare grant entries for an
// account (checkin/daily/growth/travel/lottery rows in the local ledger). Used
// only as a fallback when the official package snapshot is unavailable.
func TodayWelfareGrantedFor(acc *core.Account) float64 {
	key := CreditKey(string(acc.Provider), acc.UID)
	if key == "" {
		return 0
	}
	today := shared.TodayCST()
	welfareMu.Lock()
	defer welfareMu.Unlock()
	st := LoadCreditHistory()
	a, ok := st.Accounts[key]
	if !ok {
		return 0
	}
	total := 0.0
	if strings.HasPrefix(a.DroppedThrough, today) {
		total = a.DroppedGranted
	}
	for _, e := range a.Entries {
		if len(e.Time) < 10 || e.Time[:10] != today {
			continue
		}
		switch e.Type {
		case "checkin", "daily", "growth", "travel", "lottery":
			if e.Amount > 0 {
				total += e.Amount
			}
		}
	}
	return RoundCredit(total)
}

func localCreditHistory(acc *core.Account) CreditHistoryAccount {
	if acc == nil {
		return CreditHistoryAccount{}
	}
	key := CreditKey(string(acc.Provider), acc.UID)
	if key == "" {
		return CreditHistoryAccount{}
	}
	welfareMu.Lock()
	defer welfareMu.Unlock()
	return LoadCreditHistory().Accounts[key]
}

// CreditHistoryFor returns the ledger entries for an account (UI credit_history).
func CreditHistoryFor(acc *core.Account) []map[string]any {
	a := localCreditHistory(acc)
	out := make([]map[string]any, 0, len(a.Entries))
	for _, e := range a.Entries {
		out = append(out, map[string]any{"time": e.Time, "type": e.Type, "amount": e.Amount, "balance": e.Balance, "used": e.Used, "note": e.Note})
	}
	return out
}

// TodayConsumedFromLedger sums retained and evicted consumption for today (CST).
func TodayConsumedFromLedger(acc *core.Account) float64 {
	total, _ := localCreditHistory(acc).consumedOn(shared.TodayCST())
	return total
}

func (a CreditHistoryAccount) consumedOn(day string) (float64, bool) {
	total := 0.0
	if strings.HasPrefix(a.DroppedThrough, day) {
		total = a.DroppedConsumed
	}
	for _, e := range a.Entries {
		if e.Type == "consume" && strings.HasPrefix(e.Time, day) {
			total += math.Abs(e.Amount)
		}
	}
	return RoundCredit(total), a.UnknownThrough < day
}
