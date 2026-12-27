package activity

// feature/growth: WB CN growth-center handlers (tasks/accept/claim, travel,
// streak+lottery, buddy box, auto-claim, auto-travel).
//
// Business logic ported from V2 growth.go / management_growth.go / travel_auto.go
// / autoclaim.go. Endpoints + protocol are production-verified (CN realm only).
// V3 split: core/wb_cn builds RequestSpec + parses; this file orchestrates via
// the global engine `eng` and resolves accounts via hostAuth.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/maphash"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_cn"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// --- task view + summary ---------------------------------------------------

func growthTaskView(t wb_cn.GrowthTask) map[string]any {
	return map[string]any{
		"task_code": t.TaskCode, "name": internal.FirstNonEmptyLocal(t.Title, t.TaskCode),
		"description": internal.FirstNonEmptyLocal(t.Description, t.TaskDesc),
		"task_type":   t.TaskType, "status": internal.FirstNonEmptyLocal(t.AcceptStatus, t.Status, "not_accepted"),
		"current": t.Current, "target": t.Target,
		"reward_credit": t.RewardCredit, "reward_energy": t.RewardEnergy,
		"jump_url": t.JumpURL, "locked": t.Locked, "claimable": t.Claimable, "claimed": t.Claimed,
	}
}

// HandleGrowth implements GET/POST /plugins/growth/tasks (perf account summary).
// growthSummaryCache memoizes the assembled growth summary per auth for a short
// TTL so the UI's ~2.5s poll can refresh growth state alongside credits WITHOUT
// hammering upstream (each uncached call fires ~6 upstream requests: list +
// streak + lottery + travel + energy + buddy-quota).
var (
	growthCacheMu  sync.Mutex
	growthCache    = map[string]growthCacheEntry{}
	growthCacheGen = map[string]uint64{}
	growthInflight = map[string]*growthInflightCall{}
)

type growthInflightCall struct {
	done chan struct{}
	resp internal.ManagementResponse
}

const (
	growthCacheTTL     = 5 * time.Second  // active accounts
	growthIdleCacheTTL = 10 * time.Minute // idle accounts (no recent requests)
)

type growthCacheEntry struct {
	body     []byte
	provider core.Provider
	uid      string
	at       time.Time
}

func HandleGrowth(req internal.ManagementRequest) internal.ManagementResponse {
	authIndex := ""
	if req.Query != nil {
		authIndex = internal.FirstQuery(req.Query, "auth_index")
	}
	// Short-TTL cache keyed by the requested auth. Idle accounts (no recent model
	// requests → activity can't change) are cached for much longer to avoid
	// hammering upstream.
	if authIndex != "" {
		growthCacheMu.Lock()
		if ce, ok := growthCache[authIndex]; ok {
			ttl := growthCacheTTL
			if !internal.AccountIsActive(ce.provider, ce.uid) {
				ttl = growthIdleCacheTTL
			}
			if time.Since(ce.at) < ttl {
				body := ce.body
				growthCacheMu.Unlock()
				return internal.ManagementResponse{StatusCode: http.StatusOK, Headers: http.Header{"Content-Type": []string{"application/json; charset=utf-8"}}, Body: body}
			}
		}
		growthCacheMu.Unlock()
	}
	// Single-flight: concurrent polls for the same account share one build.
	var inflight *growthInflightCall
	if authIndex != "" {
		growthCacheMu.Lock()
		if call, ok := growthInflight[authIndex]; ok {
			growthCacheMu.Unlock()
			<-call.done
			return call.resp
		}
		inflight = &growthInflightCall{done: make(chan struct{})}
		growthInflight[authIndex] = inflight
		growthCacheMu.Unlock()
	}
	finishInflight := func(resp internal.ManagementResponse) {
		if inflight == nil {
			return
		}
		growthCacheMu.Lock()
		inflight.resp = resp
		delete(growthInflight, authIndex)
		growthCacheMu.Unlock()
		close(inflight.done)
	}
	// Generation barrier: capture before the upstream build; if an
	// invalidation (check-in/action) lands while we are in flight, do NOT write
	// the stale response back into the cache.
	gen := uint64(0)
	if authIndex != "" {
		growthCacheMu.Lock()
		gen = growthCacheGen[authIndex]
		growthCacheMu.Unlock()
	}
	resp := func() (out internal.ManagementResponse) {
		defer func() {
			if r := recover(); r != nil {
				out = internal.JSONResp(http.StatusInternalServerError, map[string]any{"error": fmt.Sprintf("growth summary panic: %v", r)})
			}
		}()
		return buildGrowthResponse(authIndex)
	}()
	if authIndex != "" && resp.StatusCode == http.StatusOK && len(resp.Body) > 0 {
		// Resolve provider+uid for future activity checks (best effort).
		uid := ""
		var prov core.Provider
		if e, acc, err := internal.FindAccountEntry(authIndex); err == nil && acc != nil {
			uid = acc.UID
			prov = acc.Provider
			_ = e
		}
		growthCacheMu.Lock()
		if growthCacheGen[authIndex] != gen {
			growthCacheMu.Unlock()
			finishInflight(resp)
			return resp
		}
		// Lazily sweep entries past the idle TTL so the map stays bounded across
		// many accounts (V3 #23). The active TTL (5s) entries age out quickly on
		// their own; we sweep at the longer idle horizon to bound the map.
		now := time.Now()
		for k, ce := range growthCache {
			if now.Sub(ce.at) > growthIdleCacheTTL {
				delete(growthCache, k)
			}
		}
		growthCache[authIndex] = growthCacheEntry{body: resp.Body, provider: prov, uid: uid, at: now}
		growthCacheMu.Unlock()
	}
	finishInflight(resp)
	return resp
}

// growthSpecTimeout bounds one growth-center request made by the summary poll.
// The engine default is 30s; seven sequential calls with that budget could
// keep /growth/tasks blocked for minutes, past the browser's fetch timeout
// (the host then logs "management handler ... context canceled").
const growthSpecTimeout = 8 * time.Second

// growthActionTimeout bounds one request inside a manual action handler
// (claim/travel/streak/buddy) so a slow upstream cannot hold the HTTP request
// past the browser's fetch timeout.
const growthActionTimeout = 20 * time.Second

var errActivityTransport = errors.New("activity transport failure")
var doActivityRequest = internal.Eng.Do

// Activity workers own a cancellable parent; internal.GrowthDo instead
// creates a background context. Keep the same envelope and timeout semantics.
func growthRaw(ctx context.Context, spec *engine.RequestSpec) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if spec == nil {
		return nil, errors.New("missing activity request")
	}
	d := spec.Timeout
	if d <= 0 {
		d = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	out, status, err := doActivityRequest(ctx, *spec)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errActivityTransport, err)
	}
	if status < 200 || status >= 300 {
		var env wb_cn.GrowthAPIEnvelope
		if json.Unmarshal(out, &env) == nil && env.Code != 0 && env.Msg != "" {
			return nil, fmt.Errorf("http %d: %s", status, shared.Truncate(shared.RedactSecrets(env.Msg), 120))
		}
		return nil, fmt.Errorf("http %d: %s", status, shared.Truncate(shared.RedactSecrets(string(out)), 120))
	}
	return out, nil
}

func growthDo(ctx context.Context, spec *engine.RequestSpec) (json.RawMessage, error) {
	out, err := growthRaw(ctx, spec)
	if err != nil {
		return nil, err
	}
	return wb_cn.UnwrapGrowthData(out)
}

// growthDoBounded runs GrowthDo with spec.Timeout clamped to max.
func growthDoBounded(ctx context.Context, spec *engine.RequestSpec, max time.Duration) (json.RawMessage, error) {
	if spec == nil {
		return nil, fmt.Errorf("nil spec")
	}
	if spec.Timeout <= 0 || spec.Timeout > max {
		spec.Timeout = max
	}
	return growthDo(ctx, spec)
}

func buildGrowthResponse(authIndex string) internal.ManagementResponse {
	acc, e, err := resolveGrowthAccountForPoll(authIndex)
	if err != nil {
		return internal.JSONResp(http.StatusBadRequest, map[string]any{"error": err.Error()})
	}
	c := wb_cn.Core{}

	// The summary poll fetches independent upstream blocks concurrently with a
	// bounded timeout instead of serially (list → streak → lottery → travel →
	// checkin → energy → buddy quota used to add up to ~7×30s).
	doGrowth := func(spec *engine.RequestSpec, e error) (json.RawMessage, error) {
		if e != nil {
			return nil, e
		}
		if spec == nil {
			return nil, fmt.Errorf("nil spec")
		}
		if spec.Timeout <= 0 || spec.Timeout > growthSpecTimeout {
			spec.Timeout = growthSpecTimeout
		}
		return internal.GrowthDo(spec)
	}
	type growthResult struct {
		listData json.RawMessage
		listErr  error
		streak   json.RawMessage
		streakE  error
		lottery  int
		lotteryK bool
		energy   int64
		energyK  bool
		buddyAff int
		buddyCst int
		buddyMax int
		buddyErr error
	}
	res := growthResult{}
	var wg sync.WaitGroup
	wg.Add(5)
	go func() {
		defer wg.Done()
		spec, e1 := c.GrowthListTasksSpec(acc)
		res.listData, res.listErr = doGrowth(spec, e1)
	}()
	go func() {
		defer wg.Done()
		spec, e1 := c.GrowthStreakSpec(acc)
		res.streak, res.streakE = doGrowth(spec, e1)
	}()
	go func() {
		defer wg.Done()
		res.lottery, res.lotteryK = fetchLotteryChances(context.Background(), acc)
	}()
	go func() {
		defer wg.Done()
		spec, e1 := c.GrowthEnergySpec(acc)
		if data, e2 := doGrowth(spec, e1); e2 == nil {
			var en wb_cn.GrowthEnergy
			if json.Unmarshal(data, &en) == nil {
				res.energy, res.energyK = en.Balance, true
			}
		}
	}()
	go func() {
		defer wg.Done()
		res.buddyAff, res.buddyCst, res.buddyMax, res.buddyErr = fetchBuddyQuota(context.Background(), acc)
	}()
	wg.Wait()

	if res.listErr != nil {
		return internal.JSONResp(http.StatusBadGateway, map[string]any{"error": shared.Truncate(res.listErr.Error(), 200)})
	}
	tasks := wb_cn.ParseGrowthTasks(res.listData)

	summary := map[string]any{}
	if res.streakE == nil {
		var s wb_cn.GrowthStreakFull
		if json.Unmarshal(res.streak, &s) == nil {
			summary["streak_days"] = s.Streak.Days
			summary["makeup_cards"] = s.MakeupCards.Balance
			// Reward detail per tier, keyed by tier name so the panel can
			// show "28d: 150 积分" without a second request.
			rewards := map[string]wb_cn.GrowthTier{}
			for _, t := range s.RedemptionStatus.Tiers {
				if t.Tier != "" {
					rewards[t.Tier] = t
				}
			}
			tierRow := func(name, status string) map[string]any {
				row := map[string]any{"tier": name, "status": internal.FirstNonEmptyLocal(status, "locked")}
				if r, ok := rewards[name]; ok {
					row["days"] = r.Days
					row["credit"] = r.Credit
					row["energy"] = r.Energy
					row["cards"] = r.Cards
					row["chances"] = r.Chances
				}
				return row
			}
			summary["tiers"] = []map[string]any{
				tierRow("7d", s.RedemptionStatus.Tier7dStatus),
				tierRow("14d", s.RedemptionStatus.Tier14dStatus),
				tierRow("28d", s.RedemptionStatus.Tier28dStatus),
			}
		}
	}
	if res.lotteryK {
		summary["lottery_chances"] = res.lottery
	}
	// Travel state: read the backend cache first (kept warm by the 15s ticker,
	// independent of auto-travel and of any open browser). On a cold cache the
	// refresh runs in the BACKGROUND and this poll returns the previous/stale
	// view (if any) instead of blocking on a live fetch. record_id is not part
	// of TravelView, so carry it on the cached summary too — the claim path
	// needs it.
	if tv, ok := travelSummaryCached(acc, authIndex); ok {
		summary["travel"] = tv
	}
	// Check-in state rides in the same response so the growth panel's
	// "今日已签到" card and the Buddy 加油站签到 button share one poll. Cached,
	// non-blocking: a stale/missing entry refreshes in the background.
	if ckv := internal.CheckinViewCached(acc, authIndex); ckv != nil {
		summary["checkin"] = ckv
	}
	if res.energyK {
		summary["energy"] = res.energy
	}
	if res.buddyErr == nil {
		summary["buddy_quota"] = map[string]any{"affordable": res.buddyAff, "cost_per_open": res.buddyCst, "max_open_count": res.buddyMax}
	}
	// 今日已获取福利积分: sum only packages granted TODAY (CycleStart date ==
	// today CST) by grantSource — the server's own breakdown. The local
	// accumulator is only a fallback for accounts whose packages failed to load.
	// total_granted stays available as the all-time figure.
	pkgs, hasPkgs, pkgSource, pkgAsOf := welfarePackagesWithSnapshot(acc)
	today := shared.TodayCST()
	if hasPkgs {
		summary["today_granted"] = int64(sumWelfarePackages(pkgs, today) + 0.5)
		summary["total_granted"] = int64(sumWelfarePackages(pkgs, "") + 0.5)
		// Packages without a grant time cannot be attributed to today; report
		// the count so the UI does not present a guessed today total as certain.
		missingStart := 0
		for _, p := range pkgs {
			if wb_cn.IsWelfareGrantSource(p.GrantSource) && strings.TrimSpace(p.CycleStart) == "" {
				missingStart++
			}
		}
		summary["welfare_unknown_packages"] = missingStart
		summary["welfare_source"] = pkgSource
		// A last-good snapshot carries its own capture time; never present a
		// stale snapshot as if it were collected now.
		if pkgSource == "last_good" && strings.TrimSpace(pkgAsOf) != "" {
			summary["welfare_as_of"] = pkgAsOf
		} else {
			summary["welfare_as_of"] = shared.NowCSTString()
		}
		summary["welfare_available"] = true
		summary["welfare_stale"] = pkgSource == "last_good"
	} else {
		summary["today_granted"] = int64(internal.RoundCredit(internal.TodayWelfareGrantedFor(acc)) + 0.5)
		summary["total_granted"] = int64(internal.RoundCredit(internal.WelfareGrantedFor(acc)) + 0.5)
		summary["welfare_source"] = "local"
		summary["welfare_as_of"] = shared.NowCSTString()
		summary["welfare_available"] = false
		summary["welfare_stale"] = false
	}

	views := make([]map[string]any, 0, len(tasks))
	for _, t := range tasks {
		view := growthTaskView(t)
		state, reason := growthTaskState(t)
		view["state"] = state
		view["state_reason"] = reason
		views = append(views, view)
	}
	avail := growthTaskAvail(tasks)
	summary["task_avail"] = avail
	return internal.JSONResp(http.StatusOK, map[string]any{
		"account": map[string]any{
			"auth_index": e.AuthIndex, "auth_id": e.ID, "name": e.Name,
			"nickname": acc.Nickname, "uid_masked": shared.MaskUID(acc.UID),
		},
		"summary": summary, "tasks": views, "fetched_at": time.Now().Format(time.RFC3339),
	})
}

// welfarePackages reads the cached credit-package snapshot (falling back to the
// persisted last-good snapshot when the cache is cold). It never triggers a
// foreground upstream fetch: the credit poll keeps the cache warm.
func welfarePackages(acc *core.Account) ([]core.CreditPackage, bool) {
	pkgs, ok, _ := welfarePackagesWithSource(acc)
	return pkgs, ok
}

func welfarePackagesWithSource(acc *core.Account) ([]core.CreditPackage, bool, string) {
	pkgs, ok, src, _ := welfarePackagesWithSnapshot(acc)
	return pkgs, ok, src
}

// welfarePackagesWithSnapshot also returns the snapshot's own timestamp so the
// UI can show when a last-good snapshot was captured instead of claiming "now".
func welfarePackagesWithSnapshot(acc *core.Account) ([]core.CreditPackage, bool, string, string) {
	if acc == nil {
		return nil, false, "", ""
	}
	if cr, err := internal.Info.GetCachedCredits(acc); err == nil && cr != nil && len(cr.Packages) > 0 {
		return cr.Packages, true, "official", cr.Updated
	}
	if lg := internal.CreditLastGoodLoad(string(acc.Provider), acc.UID); lg != nil && len(lg.Packages) > 0 {
		return lg.Packages, true, "last_good", lg.Updated
	}
	return nil, false, "", ""
}

// sumWelfarePackages totals packages whose grantSource is a welfare origin
// (check-in / daily active / growth task / travel / lottery) using the
// package's full Size (granted amount, not what is left). forDate != "" limits
// the sum to packages whose CycleStart falls on that CST date (today's grants).
func sumWelfarePackages(pkgs []core.CreditPackage, forDate string) float64 {
	total := 0.0
	for _, p := range pkgs {
		if !wb_cn.IsWelfareGrantSource(p.GrantSource) {
			continue
		}
		if forDate != "" && !strings.HasPrefix(p.CycleStart, forDate) {
			continue
		}
		total += p.Size
	}
	return internal.RoundCredit(total)
}

func fetchLotteryChances(ctx context.Context, acc *core.Account) (int, bool) {
	c := wb_cn.Core{}
	// An explicit zero is meaningful. Missing or malformed fields require a
	// fallback lookup and must never mark this action complete for the day.
	for i, build := range []func(*core.Account) (*engine.RequestSpec, error){c.GrowthLotterySummarySpec, c.GrowthLotteryChancesSpec} {
		spec, err := build(acc)
		if err != nil {
			continue
		}
		data, err := growthDoBounded(ctx, spec, growthSpecTimeout)
		if err != nil {
			continue
		}
		var r struct {
			Chances *int `json:"chances"`
			Balance *int `json:"balance"`
		}
		if json.Unmarshal(data, &r) != nil {
			continue
		}
		// The fallback /chances endpoint may use balance; /summary's
		// authoritative field is chances.
		if i == 1 && r.Balance != nil && *r.Balance > 0 {
			return *r.Balance, true
		}
		if r.Chances != nil && *r.Chances >= 0 {
			return *r.Chances, true
		}
		if i == 1 && r.Balance != nil && *r.Balance == 0 {
			return 0, true
		}
	}
	return 0, false
}

func fetchBuddyQuota(ctx context.Context, acc *core.Account) (affordable, cost, maxOpen int, err error) {
	spec, err := (wb_cn.Core{}).GrowthBuddyQuotaSpec(acc)
	if err != nil {
		return 0, 0, 0, err
	}
	if spec.Timeout <= 0 || spec.Timeout > growthSpecTimeout {
		spec.Timeout = growthSpecTimeout
	}
	data, err := growthDo(ctx, spec)
	if err != nil {
		return 0, 0, 0, err
	}
	var q wb_cn.GrowthBuddyQuota
	if err := json.Unmarshal(data, &q); err != nil {
		return 0, 0, 0, err
	}
	if q.MaxOpenCount <= 0 {
		q.MaxOpenCount = 1
	}
	return q.Affordable, q.CostPerOpen, q.MaxOpenCount, nil
}

// --- task automation: accept → light → claim ------------------------------

// growthTaskState derives the single canonical task state from upstream fields.
// It keeps explicit claimable/claimed flags authoritative and explains why a
// task is not actionable instead of guessing. States: claimed, claimable,
// accept, accepted, locked, unknown.
func growthTaskState(t wb_cn.GrowthTask) (string, string) {
	status := strings.TrimSpace(t.AcceptStatus)
	if t.Claimed || status == "claimed" {
		if t.ClaimedExplicit && !t.Claimed {
			return "unknown", "explicit_claimed_false_with_claimed_status"
		}
		return "claimed", ""
	}
	if t.Locked {
		return "locked", "task_locked"
	}
	if t.Claimable {
		if t.Target > 0 && t.Current < t.Target && status != "completed" {
			return "claimable", "upstream_claimable_overrides_progress"
		}
		return "claimable", ""
	}
	// Explicit upstream claimable=false is authoritative: do not re-derive a
	// claimable state from progress/status (the server may still be finalizing
	// or reject the claim).
	if t.ClaimableExplicit {
		if status == "" || status == "not_accepted" {
			return "accept", "not_accepted"
		}
		if status == "accepted" || status == "in_progress" || status == "doing" {
			return "accepted", "explicit_claimable_false"
		}
		return "unknown", "explicit_claimable_false:" + status
	}
	if status == "completed" {
		return "claimable", "status_completed"
	}
	if t.Target > 0 && t.Current >= t.Target {
		return "claimable", "target_reached"
	}
	if status == "" || status == "not_accepted" {
		return "accept", "not_accepted"
	}
	if status == "accepted" || status == "in_progress" || status == "doing" {
		return "accepted", "in_progress"
	}
	return "unknown", "unrecognized_status:" + status
}

func growthTaskAvail(tasks []wb_cn.GrowthTask) map[string]any {
	acceptN, claimN, doneN := 0, 0, 0
	for _, t := range tasks {
		state, _ := growthTaskState(t)
		switch state {
		case "claimed":
			doneN++
		case "claimable":
			claimN++
		case "accept":
			acceptN++
		}
	}
	reasons := map[string]int{}
	for _, t := range tasks {
		if _, reason := growthTaskState(t); reason != "" {
			reasons[reason]++
		}
	}
	return map[string]any{
		"total":      len(tasks),
		"accept":     acceptN,
		"claim":      claimN,
		"claimed":    doneN,
		"actionable": acceptN + claimN,
		"reasons":    reasons,
	}
}

func growthAcceptCandidateCodes(tasks []wb_cn.GrowthTask) []string {
	codes := make([]string, 0)
	for _, t := range tasks {
		if strings.TrimSpace(t.TaskCode) == "" {
			continue
		}
		if state, _ := growthTaskState(t); state == "accept" {
			codes = append(codes, t.TaskCode)
		}
	}
	return codes
}

// growthTaskRunResult is the per-item outcome of one accept/claim run. It keeps
// successes even when a later item fails so callers can report partial success
// and the earned credit is never lost.
type growthTaskRunResult struct {
	Earned   int64
	Logs     []string
	Accepted int
	Claimed  int
	Failed   int
	Partial  bool
	Results  []map[string]any
}

func (r *growthTaskRunResult) addLog(msg string) { r.Logs = append(r.Logs, msg) }

// Keep task locks separate from refresh stripes: a credential refresh inside
// the task chain must never reacquire the stripe the task is holding.
var taskSeed = maphash.MakeSeed()
var taskLocks = func() [256]chan struct{} {
	var locks [256]chan struct{}
	for i := range locks {
		locks[i] = make(chan struct{}, 1)
	}
	return locks
}()

func lockTask(ctx context.Context, uid string) (func(), error) {
	lock := taskLocks[maphash.String(taskSeed, uid)%uint64(len(taskLocks))]
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case lock <- struct{}{}:
		return func() { <-lock }, nil
	}
}

// runGrowthTaskAutomation: accept pending, claim completed rewards.
func runGrowthTaskAutomation(ctx context.Context, acc *core.Account, claim bool) (int64, []string, error) {
	res := runGrowthTaskAutomationDetailed(ctx, acc, claim)
	if res.Failed > 0 {
		return res.Earned, res.Logs, fmt.Errorf("%d growth task step(s) failed", res.Failed)
	}
	return res.Earned, res.Logs, nil
}

func runGrowthTaskAutomationDetailed(ctx context.Context, acc *core.Account, claim bool) *growthTaskRunResult {
	res := &growthTaskRunResult{Logs: []string{}, Results: []map[string]any{}}
	// Per-account serialisation: the front-end manual run and the background
	// auto-claim ticker can both drive the same account's accept/claim chain.
	// Serialise per account so they don't race (double accept / claim calls).
	if acc != nil && acc.UID != "" {
		release, err := lockTask(ctx, acc.UID)
		if err != nil {
			res.Failed++
			res.addLog(err.Error())
			return res
		}
		defer release()
	}
	c := wb_cn.Core{}
	listSpec, err := c.GrowthListTasksSpec(acc)
	if err != nil {
		res.Failed++
		res.addLog("任务列表失败: " + shared.Truncate(err.Error(), 160))
		return res
	}
	data, err := growthDo(ctx, listSpec)
	if err != nil {
		res.Failed++
		res.addLog("任务列表失败: " + shared.Truncate(err.Error(), 160))
		return res
	}
	tasks := wb_cn.ParseGrowthTasks(data)

	codes := growthAcceptCandidateCodes(tasks)
	if len(codes) > 0 {
		aspec, _ := c.GrowthAcceptTasksSpec(acc, codes)
		if adata, aerr := growthDo(ctx, aspec); aerr != nil {
			res.Failed++
			res.addLog("接取失败: " + shared.Truncate(aerr.Error(), 160))
		} else {
			results, _ := wb_cn.ParseGrowthAccept(adata, codes)
			count := 0
			for _, r := range results {
				ok := r.Status != "error"
				if ok {
					count++
				} else {
					res.Failed++
				}
				res.Results = append(res.Results, map[string]any{
					"action": "accept", "task_code": r.TaskCode, "ok": ok, "status": r.Status, "message": r.Message,
				})
			}
			res.Accepted = count
			res.addLog(fmt.Sprintf("已接取任务: %d", count))
		}
		if reData, rerr := growthDo(ctx, listSpec); rerr == nil {
			tasks = wb_cn.ParseGrowthTasks(reData)
		}
	}

	// Report an empty run honestly. On a mature account every task is already
	// claimed, so there is nothing to accept or claim; returning a bare nil made
	// the panel print "完成 +0 积分" as if work had been done.
	if len(codes) == 0 {
		claimable := 0
		for _, t := range tasks {
			if t.Claimable && !t.Claimed {
				claimable++
			}
		}
		if claimable == 0 {
			res.addLog("当前账号没有可接取或可领取的任务（成长任务已全部完成或未下发）")
			return res
		}
	}

	if claim {
		for _, t := range tasks {
			if !t.Claimable || t.Claimed {
				continue
			}
			cspec, _ := c.GrowthClaimSpec(acc, t.TaskCode)
			cdata, cerr := growthDo(ctx, cspec)
			if cerr != nil {
				res.Failed++
				res.addLog("领取 " + t.TaskCode + " 失败: " + shared.Truncate(cerr.Error(), 120))
				res.Results = append(res.Results, map[string]any{
					"action": "claim", "task_code": t.TaskCode, "ok": false, "error": shared.Truncate(cerr.Error(), 120),
				})
				continue
			}
			var r wb_cn.GrowthClaimResult
			_ = json.Unmarshal(cdata, &r)
			if !r.AlreadyClaimed && r.Credit > 0 {
				res.Earned += r.Credit
				res.Claimed++
				internal.AddWelfareGrantTypedDeduped(acc, float64(r.Credit), "growth", "成长任务："+t.TaskCode, "growth:"+t.TaskCode+":"+shared.TodayCST(), true)
				res.addLog(fmt.Sprintf("领取 %s +%d", t.TaskCode, r.Credit))
				res.Results = append(res.Results, map[string]any{
					"action": "claim", "task_code": t.TaskCode, "ok": true, "status": "claimed", "credit": r.Credit, "energy": r.Energy,
				})
			} else if r.AlreadyClaimed {
				res.Claimed++
				res.addLog(fmt.Sprintf("领取 %s 已领取", t.TaskCode))
				res.Results = append(res.Results, map[string]any{
					"action": "claim", "task_code": t.TaskCode, "ok": true, "status": "already", "credit": 0,
				})
			} else {
				res.Claimed++
				res.addLog(fmt.Sprintf("领取 %s +0", t.TaskCode))
				res.Results = append(res.Results, map[string]any{
					"action": "claim", "task_code": t.TaskCode, "ok": true, "status": "zero", "credit": r.Credit,
				})
			}
		}
	}
	res.Partial = res.Failed > 0 && (res.Earned > 0 || res.Accepted > 0 || res.Claimed > 0)
	return res
}

// --- growth run job (async) ------------------------------------------------

type growthRunJob struct {
	mu         sync.Mutex
	runID      string
	running    bool
	startedAt  time.Time
	finishedAt time.Time
	earned     int64
	logs       []string
	results    []map[string]any
	partial    bool
	failed     int
	err        string
}

func (j *growthRunJob) finish(res *growthTaskRunResult, errRun error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.running = false
	j.finishedAt = time.Now()
	j.earned = res.Earned
	j.logs = append([]string(nil), res.Logs...)
	j.results = append([]map[string]any(nil), res.Results...)
	j.partial = res.Partial
	j.failed = res.Failed
	if errRun != nil {
		j.err = shared.Truncate(errRun.Error(), 200)
	}
}

func (j *growthRunJob) snapshot() map[string]any {
	j.mu.Lock()
	defer j.mu.Unlock()
	out := map[string]any{
		"run_id": j.runID, "running": j.running, "started_at": j.startedAt.Format(time.RFC3339),
		"earned": j.earned, "logs": append([]string{}, j.logs...), "finished_at": "",
		"results": append([]map[string]any{}, j.results...), "partial": j.partial, "failed": j.failed,
	}
	if !j.finishedAt.IsZero() {
		out["finished_at"] = j.finishedAt.Format(time.RFC3339)
	}
	if j.err != "" {
		out["error"] = j.err
	}
	return out
}

var growthRunJobs sync.Map

// Running jobs have no eviction deadline. Bound only retained terminal
// snapshots, and never delete a replacement installed under the same auth key.
const growthJobTTL = time.Hour
const growthJobCap = 256

func pruneGrowthJobs(jobs *sync.Map, now time.Time, ttl time.Duration, limit int) {
	type terminal struct {
		key string
		job any
		at  time.Time
	}
	var finished []terminal
	jobs.Range(func(key, value any) bool {
		var at time.Time
		var running bool
		switch j := value.(type) {
		case *growthRunJob:
			j.mu.Lock()
			running, at = j.running, j.finishedAt
			j.mu.Unlock()
		case *growthBatchJob:
			j.mu.Lock()
			running, at = j.running, j.finishedAt
			j.mu.Unlock()
		}
		if running || at.IsZero() {
			return true
		}
		if now.Sub(at) >= ttl {
			jobs.CompareAndDelete(key, value)
		} else {
			finished = append(finished, terminal{key.(string), value, at})
		}
		return true
	})
	if len(finished) <= limit {
		return
	}
	sort.Slice(finished, func(i, j int) bool {
		if finished[i].at.Equal(finished[j].at) {
			return finished[i].key < finished[j].key
		}
		return finished[i].at.Before(finished[j].at)
	})
	for _, v := range finished[:len(finished)-limit] {
		jobs.CompareAndDelete(v.key, v.job)
	}
}

// --- batch jobs (async, queryable) -----------------------------------------

// growthBatchJob tracks a multi-account manual batch (growth tasks / travel /
// streak) so a request timeout never looks like an execution failure and the
// caller can query the per-account results by batch_id.
type growthBatchJob struct {
	mu         sync.Mutex
	batchID    string
	kind       string
	running    bool
	startedAt  time.Time
	finishedAt time.Time
	results    []map[string]any
	logs       []string
	okCount    int
	failCount  int
	skipped    int
	total      int
	partial    bool
	err        string
}

func (j *growthBatchJob) addResult(row map[string]any, ok bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.results = append(j.results, row)
	if row["skipped"] == true || row["status"] == "skipped" {
		j.skipped++
	} else if ok {
		j.okCount++
	} else {
		j.failCount++
	}
	j.partial = j.partial || row["partial"] == true || (j.failCount > 0 && j.okCount > 0)
	label := shared.Str(row["nickname"])
	if label == "" {
		label = shared.Str(row["auth_index"])
	}
	detail := shared.Str(row["msg"])
	if detail == "" {
		detail = shared.Str(row["error"])
	}
	if detail == "" {
		if logs, ok := row["logs"].([]string); ok && len(logs) > 0 {
			detail = logs[len(logs)-1]
		}
	}
	prefix := "✓"
	if row["skipped"] == true || row["status"] == "skipped" {
		prefix = "-"
	} else if !ok {
		prefix = "✗"
	}
	j.logs = append(j.logs, prefix+" "+label+"："+detail)
}

func (j *growthBatchJob) finish(errMsg string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.running = false
	j.finishedAt = time.Now()
	j.err = errMsg
	if errMsg != "" && j.okCount > 0 {
		j.partial = true
	}
	if errMsg == "" && len(j.results) == 0 {
		j.err = "no accounts selected"
	}
}

func (j *growthBatchJob) snapshot() map[string]any {
	j.mu.Lock()
	defer j.mu.Unlock()
	out := map[string]any{
		"batch_id": j.batchID, "kind": j.kind, "running": j.running,
		"started_at": j.startedAt.Format(time.RFC3339), "finished_at": "",
		"results": append([]map[string]any{}, j.results...),
		"logs":    append([]string{}, j.logs...),
		"total":   j.total, "skipped": j.skipped, "ok_count": j.okCount, "failed": j.failCount, "partial": j.partial,
	}
	if !j.finishedAt.IsZero() {
		out["finished_at"] = j.finishedAt.Format(time.RFC3339)
	}
	if j.err != "" {
		out["error"] = j.err
	}
	return out
}

var growthBatchJobs sync.Map

// Determine the target count before returning the asynchronous job. The
// credential body takes precedence over generic WorkBuddy family labels.
// Re-read each target in the worker so a later removal or region change is
// reported against the same batch rather than acting on a stale credential.
func cnBatchEntries(entries []hostauth.HostAuthEntry) []hostauth.HostAuthEntry {
	out := make([]hostauth.HostAuthEntry, 0, len(entries))
	for _, e := range entries {
		if strings.TrimSpace(e.AuthIndex) == "" {
			continue
		}
		raw, _, _ := hostauth.GetAuth(e.AuthIndex)
		if internal.ProvForAccountEntry(e, raw) == core.ProviderWBCN {
			out = append(out, e)
		}
	}
	return out
}

// startGrowthBatchJob launches a multi-account manual batch in the background.
// work runs for each entry and returns the per-account result row + success.
func startGrowthBatchJob(kind string, entries []hostauth.HostAuthEntry, work func(context.Context, hostauth.HostAuthEntry, *core.Account) (map[string]any, bool)) *growthBatchJob {
	job := &growthBatchJob{batchID: "growth-batch-" + kind + "-" + wb_cn.GrowthClientToken(), kind: kind, running: true, startedAt: time.Now(), total: len(entries)}
	growthBatchJobs.Store(job.batchID, job)
	if !workers.launch(func(ctx context.Context) {
		var failure string
		defer func() {
			if r := recover(); r != nil {
				failure = fmt.Sprintf("panic: %v", r)
			}
			job.finish(failure)
			pruneGrowthJobs(&growthBatchJobs, time.Now(), growthJobTTL, growthJobCap)
		}()
		for _, e := range entries {
			if ctx.Err() != nil {
				failure = ctx.Err().Error()
				return
			}
			acc, err := internal.AccountFromEntry(e)
			if errors.Is(err, internal.ErrNoProvider) || (err == nil && acc != nil && acc.Provider != core.ProviderWBCN) {
				job.addResult(map[string]any{"auth_index": e.AuthIndex, "ok": false, "status": "skipped", "skipped": true, "msg": "非国区账号，已跳过"}, false)
				continue
			}
			if err != nil || acc == nil {
				job.addResult(map[string]any{"auth_index": e.AuthIndex, "ok": false, "error": "account unavailable"}, false)
				continue
			}
			acc = internal.EnsureFreshCredential(core.Dispatch(acc.Provider), acc, e.AuthIndex)
			if ctx.Err() != nil {
				failure = ctx.Err().Error()
				return
			}
			row, ok := work(ctx, e, acc)
			if row == nil {
				row = map[string]any{"auth_index": e.AuthIndex, "ok": false, "error": "no result"}
				ok = false
			}
			job.addResult(row, ok)
		}
	}) {
		growthBatchJobs.CompareAndDelete(job.batchID, job)
		return nil
	}
	return job
}

func batchStarted(job *growthBatchJob) internal.ManagementResponse {
	if job == nil {
		return internal.JSONResp(http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "activity workers stopped"})
	}
	return internal.JSONResp(http.StatusOK, map[string]any{"ok": true, "async": true, "batch_id": job.batchID, "run_state": "running", "total": job.total, "results": []map[string]any{}})
}

// HandleGrowthBatchStatus implements GET /plugins/growth/batch/status.
func HandleGrowthBatchStatus(batchID string) internal.ManagementResponse {
	batchID = strings.TrimSpace(batchID)
	if batchID == "" {
		return internal.JSONResp(http.StatusBadRequest, map[string]any{"error": "batch_id is required"})
	}
	pruneGrowthJobs(&growthBatchJobs, time.Now(), growthJobTTL, growthJobCap)
	value, ok := growthBatchJobs.Load(batchID)
	if !ok {
		return internal.JSONResp(http.StatusOK, map[string]any{"ok": true, "running": false, "found": false, "run_state": "unknown"})
	}
	snap := value.(*growthBatchJob).snapshot()
	snap["ok"] = true
	snap["found"] = true
	if snap["running"] == true {
		snap["run_state"] = "running"
	} else if snap["partial"] == true {
		snap["run_state"] = "partial"
	} else if snap["error"] != nil || snap["failed"].(int) > 0 {
		snap["run_state"] = "failed"
	} else if snap["ok_count"] == 0 && snap["skipped"].(int) > 0 {
		snap["run_state"] = "skipped"
	} else if snap["ok_count"] == 0 {
		snap["run_state"] = "failed"
	} else {
		snap["run_state"] = "succeeded"
	}
	return internal.JSONResp(http.StatusOK, snap)
}

// HandleGrowthTaskRun implements POST /plugins/growth/tasks/run (夜猫子任务).
func HandleGrowthTaskRun(body []byte) internal.ManagementResponse {
	var req struct {
		AuthIndex string `json:"auth_index"`
		Claim     *bool  `json:"claim"`
		Async     bool   `json:"async"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return internal.JSONResp(http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid growth request"})
	}
	claim := true
	if req.Claim != nil {
		claim = *req.Claim
	}
	if req.Async && isSingleGrowthTarget(req.AuthIndex) {
		acc, e, err := resolveGrowthAccount(req.AuthIndex)
		if err != nil {
			return internal.JSONResp(http.StatusNotFound, map[string]any{"error": err.Error()})
		}
		job := &growthRunJob{running: true, startedAt: time.Now(), runID: "growth-" + wb_cn.GrowthClientToken()}
		for {
			existing, loaded := growthRunJobs.LoadOrStore(e.AuthIndex, job)
			if !loaded {
				break
			}
			prev := existing.(*growthRunJob)
			if prev.snapshot()["running"] == true {
				return internal.JSONResp(http.StatusConflict, map[string]any{"error": "growth task run already in progress"})
			}
			if growthRunJobs.CompareAndSwap(e.AuthIndex, existing, job) {
				break
			}
		}
		if !workers.launch(func(ctx context.Context) {
			res := &growthTaskRunResult{}
			var errRun error
			defer func() {
				if r := recover(); r != nil {
					errRun = fmt.Errorf("panic: %v", r)
				}
				job.finish(res, errRun)
				pruneGrowthJobs(&growthRunJobs, time.Now(), growthJobTTL, growthJobCap)
			}()
			res = runGrowthTaskAutomationDetailed(ctx, acc, claim)
			if res.Failed > 0 {
				errRun = fmt.Errorf("%d growth task step(s) failed", res.Failed)
			}
			internal.Info.Invalidate(acc)
			invalidateGrowthCache(e.AuthIndex)
		}) {
			growthRunJobs.CompareAndDelete(e.AuthIndex, job)
			return internal.JSONResp(http.StatusServiceUnavailable, map[string]any{"error": "activity workers stopped"})
		}
		return internal.JSONResp(http.StatusOK, map[string]any{
			"ok": true, "async": true, "run_id": job.runID, "run_state": "running",
			"results": []map[string]any{{"auth_index": e.AuthIndex, "ok": true, "logs": []string{"已触发，后台执行中"}}},
		})
	}
	if req.Async {
		files, lerr := hostauth.ListAuthFiles()
		if lerr != nil {
			return internal.JSONResp(http.StatusInternalServerError, map[string]any{"error": lerr.Error()})
		}
		entries := cnBatchEntries(manualGrowthEntries(files, req.AuthIndex))
		job := startGrowthBatchJob("tasks", entries, func(ctx context.Context, e hostauth.HostAuthEntry, acc *core.Account) (map[string]any, bool) {
			res := runGrowthTaskAutomationDetailed(ctx, acc, claim)
			ok := res.Failed == 0
			row := map[string]any{
				"auth_index": e.AuthIndex, "nickname": acc.Nickname, "ok": ok,
				"logs": res.Logs, "credit_added": res.Earned, "partial": res.Partial, "failed": res.Failed,
			}
			if res.Failed > 0 {
				row["error"] = fmt.Sprintf("%d growth task step(s) failed", res.Failed)
			}
			internal.Info.Invalidate(acc)
			invalidateGrowthCache(e.AuthIndex)
			return row, ok
		})
		return batchStarted(job)
	}
	files, err := hostauth.ListAuthFiles()
	if err != nil {
		return internal.JSONResp(http.StatusInternalServerError, map[string]any{"error": err.Error()})
	}
	results := make([]map[string]any, 0)
	var total int64
	for _, e := range manualGrowthEntries(files, req.AuthIndex) {
		acc, aerr := internal.AccountFromEntry(e)
		if aerr != nil || acc == nil || acc.Provider != core.ProviderWBCN {
			continue
		}
		if fresh := internal.EnsureFreshCredential(core.Dispatch(acc.Provider), acc, e.AuthIndex); fresh != nil {
			acc = fresh
		}
		res := runGrowthTaskAutomationDetailed(context.Background(), acc, claim)
		row := map[string]any{
			"auth_index": e.AuthIndex, "nickname": acc.Nickname, "ok": res.Failed == 0,
			"logs": res.Logs, "credit_added": res.Earned, "partial": res.Partial, "failed": res.Failed,
			"results": res.Results, "accepted": res.Accepted, "claimed": res.Claimed,
		}
		if res.Failed > 0 {
			row["logs"] = append(append([]string(nil), res.Logs...), fmt.Sprintf("任务部分失败: %d 项", res.Failed))
			row["ok"] = false
			row["error"] = fmt.Sprintf("%d growth task step(s) failed", res.Failed)
		}
		total += res.Earned
		internal.Info.Invalidate(acc)
		invalidateGrowthCache(e.AuthIndex)
		results = append(results, row)
	}
	if len(results) == 0 && isSingleGrowthTarget(req.AuthIndex) {
		return missingGrowthAccount()
	}
	return internal.JSONResp(http.StatusOK, map[string]any{"ok": true, "credit_added": total, "results": results})
}

// HandleGrowthTaskRunStatus implements GET /plugins/growth/tasks/run/status.
func HandleGrowthTaskRunStatus(authIndex string) internal.ManagementResponse {
	return HandleGrowthTaskRunStatusWithRunID(authIndex, "")
}

// HandleGrowthTaskRunStatusWithRunID is the run-id-aware status query. When
// wantRunID is non-empty and the stored job belongs to another run, the caller
// gets found:false so an old poll cannot report a newer run's terminal state.
func HandleGrowthTaskRunStatusWithRunID(authIndex, wantRunID string) internal.ManagementResponse {
	authIndex = strings.TrimSpace(authIndex)
	wantRunID = strings.TrimSpace(wantRunID)
	if authIndex == "" {
		return internal.JSONResp(http.StatusBadRequest, map[string]any{"error": "auth_index is required"})
	}
	pruneGrowthJobs(&growthRunJobs, time.Now(), growthJobTTL, growthJobCap)
	value, ok := growthRunJobs.Load(authIndex)
	if !ok {
		return internal.JSONResp(http.StatusOK, map[string]any{"ok": true, "running": false, "run_state": "unknown", "found": false})
	}
	snap := value.(*growthRunJob).snapshot()
	if wantRunID != "" && shared.Str(snap["run_id"]) != wantRunID {
		return internal.JSONResp(http.StatusOK, map[string]any{"ok": true, "running": false, "run_state": "unknown", "found": false})
	}
	snap["ok"] = true
	snap["found"] = true
	snap["auth_index"] = authIndex
	if snap["running"] == true {
		snap["run_state"] = "running"
	} else if snap["partial"] == true {
		snap["run_state"] = "partial"
	} else if snap["error"] != nil || snap["failed"].(int) > 0 {
		snap["run_state"] = "failed"
	} else {
		snap["run_state"] = "succeeded"
	}
	return internal.JSONResp(http.StatusOK, snap)
}

// HandleGrowthTaskClaim implements POST /plugins/growth/tasks/claim.
func HandleGrowthTaskClaim(body []byte) internal.ManagementResponse {
	var req struct {
		AuthIndex string `json:"auth_index"`
		TaskCode  string `json:"task_code"`
	}
	_ = json.Unmarshal(body, &req)
	if strings.TrimSpace(req.AuthIndex) == "" || strings.TrimSpace(req.TaskCode) == "" {
		return internal.JSONResp(http.StatusBadRequest, map[string]any{"error": "auth_index and task_code are required"})
	}
	acc, _, err := resolveGrowthAccount(req.AuthIndex)
	if err != nil {
		return internal.JSONResp(http.StatusBadRequest, map[string]any{"error": err.Error()})
	}
	release, _ := lockTask(context.Background(), acc.UID)
	defer release()
	taskCode := strings.TrimSpace(req.TaskCode)
	// Pre-check the current task state before spending a claim call. This is a
	// best-effort guard: if the list call fails we still attempt the claim so a
	// transient list error cannot block a valid reward.
	if listSpec, lerr := (wb_cn.Core{}).GrowthListTasksSpec(acc); lerr == nil {
		if listData, lerr2 := growthDoBounded(context.Background(), listSpec, growthActionTimeout); lerr2 == nil {
			for _, t := range wb_cn.ParseGrowthTasks(listData) {
				if t.TaskCode != taskCode {
					continue
				}
				state, reason := growthTaskState(t)
				if state == "claimed" {
					return internal.JSONResp(http.StatusOK, map[string]any{"ok": true, "status": "already", "already_claimed": true, "credit": 0, "energy": 0})
				}
				if state != "claimable" {
					return internal.JSONResp(http.StatusConflict, map[string]any{"ok": false, "error": "task not claimable: " + reason, "state": state})
				}
				break
			}
		}
	}
	spec, _ := (wb_cn.Core{}).GrowthClaimSpec(acc, taskCode)
	data, cerr := growthDoBounded(context.Background(), spec, growthActionTimeout)
	if cerr != nil {
		return internal.JSONResp(http.StatusBadGateway, map[string]any{"error": shared.Truncate(cerr.Error(), 200)})
	}
	var r wb_cn.GrowthClaimResult
	_ = json.Unmarshal(data, &r)
	status := "claimed"
	if r.AlreadyClaimed {
		status = "already"
	} else if r.Credit <= 0 {
		status = "zero"
	}
	if !r.AlreadyClaimed && r.Credit > 0 {
		internal.AddWelfareGrantTypedDeduped(acc, float64(r.Credit), "growth", "成长任务："+strings.TrimSpace(req.TaskCode), "growth:"+strings.TrimSpace(req.TaskCode)+":"+shared.TodayCST(), true)
	}
	internal.Info.Invalidate(acc)
	invalidateGrowthCache(req.AuthIndex)
	return internal.JSONResp(http.StatusOK, map[string]any{"ok": true, "status": status, "credit": r.Credit, "energy": r.Energy, "already_claimed": r.AlreadyClaimed})
}

// manualGrowthEntries selects the auth entries a manual growth trigger targets.
// Manual triggers (single account or batch "all") include disabled accounts —
// disabling only stops CPA routing and background tickers; the operator may
// still drive an account by hand. Background tickers keep their own Disabled
// skip.
func manualGrowthEntries(files []hostauth.HostAuthEntry, authIndex string) []hostauth.HostAuthEntry {
	authIndex = strings.TrimSpace(authIndex)
	out := make([]hostauth.HostAuthEntry, 0, len(files))
	for _, e := range files {
		if authIndex != "" && authIndex != "all" && e.AuthIndex != authIndex {
			continue
		}
		out = append(out, e)
	}
	return out
}

func isSingleGrowthTarget(idx string) bool {
	idx = strings.TrimSpace(idx)
	return idx != "" && idx != "all"
}

func missingGrowthAccount() internal.ManagementResponse {
	return internal.JSONResp(http.StatusNotFound, map[string]any{"ok": false, "error": "未找到对应的国内账号，请刷新账号列表"})
}

// Travel and streak actions use the same targeting and result contract for
// direct calls, legacy synchronous batches and asynchronous batches.
func handleGrowthAction(body []byte, kind string, run func(context.Context, *core.Account, string) (string, error)) internal.ManagementResponse {
	var req struct {
		AuthIndex string `json:"auth_index"`
		Async     bool   `json:"async"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return internal.JSONResp(http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid growth request"})
	}
	files, err := hostauth.ListAuthFiles()
	if err != nil {
		return internal.JSONResp(http.StatusInternalServerError, map[string]any{"error": err.Error()})
	}
	entries := manualGrowthEntries(files, req.AuthIndex)
	work := func(ctx context.Context, e hostauth.HostAuthEntry, acc *core.Account) (map[string]any, bool) {
		msg, errRun := run(ctx, acc, e.AuthIndex)
		row := map[string]any{"auth_index": e.AuthIndex, "nickname": acc.Nickname, "ok": errRun == nil, "msg": msg}
		if errRun != nil {
			row["error"] = shared.Truncate(errRun.Error(), 160)
		}
		return row, errRun == nil
	}
	if req.Async {
		entries = cnBatchEntries(entries)
		if isSingleGrowthTarget(req.AuthIndex) && len(entries) == 0 {
			return missingGrowthAccount()
		}
		return batchStarted(startGrowthBatchJob(kind, entries, work))
	}
	results := []map[string]any{}
	for _, e := range entries {
		acc, aerr := internal.AccountFromEntry(e)
		if aerr != nil || acc == nil || acc.Provider != core.ProviderWBCN {
			continue
		}
		if fresh := internal.EnsureFreshCredential(core.Dispatch(acc.Provider), acc, e.AuthIndex); fresh != nil {
			acc = fresh
		}
		row, _ := work(context.Background(), e, acc)
		results = append(results, row)
	}
	if len(results) == 0 && isSingleGrowthTarget(req.AuthIndex) {
		return missingGrowthAccount()
	}
	return internal.JSONResp(http.StatusOK, map[string]any{"ok": true, "results": results})
}

// --- travel ----------------------------------------------------------------

func HandleGrowthTravel(body []byte) internal.ManagementResponse {
	return handleGrowthAction(body, "travel", runAutoTravel)
}

// Serialize status → depart/claim across the manual, batch, scheduled and
// independent travel paths. Another trigger must not repeat the same action.
var travelActions sync.Map

func runAutoTravel(ctx context.Context, acc *core.Account, authIndex string) (string, error) {
	if _, busy := travelActions.LoadOrStore(acc.UID, struct{}{}); busy {
		return "", errors.New("该账号的旅行操作正在执行，请稍后重试")
	}
	defer travelActions.Delete(acc.UID)
	c := wb_cn.Core{}
	spec, _ := c.GrowthTravelStatusSpec(acc)
	data, err := growthDoBounded(ctx, spec, growthActionTimeout)
	if err != nil {
		return "", err
	}
	var st wb_cn.GrowthTravel
	if err := json.Unmarshal(data, &st); err != nil {
		return "", err
	}
	// Feed the same payload to the state cache so the panel's countdown reflects
	// this poll without a second request. Derive from the FULL type, not the
	// 4-field GrowthTravel above (which cannot see arrive_at). Parse errors are
	// tolerated: the action path below still works off the subset.
	storeTravelFromResponse(authIndex, data)
	switch {
	case st.State == "idle" && !st.DailyLimitReached:
		dspec, _ := c.GrowthTravelDepartSpec(acc, 4)
		ddata, derr := growthDoBounded(ctx, dspec, growthActionTimeout)
		if derr != nil {
			return "", derr
		}
		// The depart response carries the new traveling state (record_id,
		// depart_at, arrive_at, server_now, location). Store it immediately so
		// the next growth/tasks read does not serve the pre-depart idle view
		// from travelStateCache for up to travelCacheStaleAfter.
		if !storeTravelFromResponse(authIndex, ddata) {
			invalidateGrowthCache(authIndex)
		}
		return "猫猫可旅行，已自动出发", nil
	case st.State == "arrived" && st.RecordID != 0:
		cspec, _ := c.GrowthTravelClaimSpec(acc, st.RecordID)
		cdata, cerr := growthDoBounded(ctx, cspec, growthActionTimeout)
		if cerr != nil {
			return "", cerr
		}
		// The claim response flips state to idle (with the postcard). Refresh the
		// cached travel view from it so the panel leaves "待领奖" immediately.
		storeTravelFromResponse(authIndex, cdata)
		var r wb_cn.GrowthTravelReward
		_ = json.Unmarshal(cdata, &r)
		got := r.Credit
		if got == 0 {
			got = r.RewardCredit
		}
		if got > 0 {
			// Dedupe by trip record id, NOT by date: the cat can travel multiple
			// times a day (one trip per ~4h), so a date-only key would drop every
			// claim after the first into the welfare ledger.
			internal.AddWelfareGrantTypedDeduped(acc, float64(got), "travel", "猫猫旅行奖励", "travel:"+strconv.FormatInt(st.RecordID, 10), true)
		}
		internal.InvalidateAccountAll(acc, authIndex)
		return fmt.Sprintf("猫猫回来，已自动领奖 +%d", got), nil
	default:
		return "猫猫旅行无需操作", nil
	}
}

// storeTravelFromResponse parses a travel/status, travel/depart or travel/claim
// response (envelope or bare data) and stores the derived view in the backend
// travel cache. Returns true when the payload was a valid travel state.
func storeTravelFromResponse(authIndex string, raw json.RawMessage) bool {
	if authIndex == "" || len(raw) == 0 {
		return false
	}
	full, err := wb_cn.ParseTravelStatus(raw)
	if err != nil {
		return false
	}
	storeTravelState(authIndex, wb_cn.DeriveTravelView(full, shared.NowCST().Unix()), full.RecordID)
	return true
}

// --- travel state cache (backend-owned) -----------------------------------

// travelStateCache holds the last known TravelView per auth_index, refreshed by
// the 15s background tick INDEPENDENTLY of auto-travel and of any open browser.
//
// Why a cache instead of fetching inside buildGrowthResponse: the panel needs an
// authoritative countdown even when nobody is looking, and the countdown must
// keep advancing between (possibly slow) panel polls. The summary reads the
// latest state and only falls back to a live fetch when the
// entry is missing or older than travelCacheStaleAfter (e.g. freshly added
// account, or the ticker has not run its first pass yet).
const travelCacheStaleAfter = 45 * time.Second

type travelCacheEntry struct {
	view     wb_cn.TravelView
	recordID int64
	at       time.Time
}

var (
	travelStateMu    sync.RWMutex
	travelStateCache = map[string]travelCacheEntry{}
)

// storeTravelState records a freshly observed state and prunes dead entries.
func storeTravelState(authIndex string, v wb_cn.TravelView, recordID int64) {
	storeTravelObservation(authIndex, v, recordID, time.Time{})
}

func storeTravelObservation(authIndex string, v wb_cn.TravelView, recordID int64, started time.Time) {
	if authIndex == "" {
		return
	}
	travelStateMu.Lock()
	prev, exists := travelStateCache[authIndex]
	// An older passive lookup must not roll back a newer claim or departure.
	if !started.IsZero() && prev.at.After(started) {
		travelStateMu.Unlock()
		return
	}
	travelStateCache[authIndex] = travelCacheEntry{view: v, recordID: recordID, at: time.Now()}
	// Bound the map: drop entries nobody has refreshed in an hour (removed
	// accounts, rotated auth_index). Cheap; runs on every tick.
	if len(travelStateCache) > 64 {
		for k, e := range travelStateCache {
			if time.Since(e.at) > time.Hour {
				delete(travelStateCache, k)
			}
		}
	}
	travelStateMu.Unlock()
	// The growth response can outlive the entire trip. Invalidate it on a
	// first observation or transition, not on every countdown tick.
	if !exists || time.Since(prev.at) > travelCacheStaleAfter || prev.recordID != recordID || prev.view.State != v.State ||
		prev.view.DailyLimitReached != v.DailyLimitReached || prev.view.RewardCredit != v.RewardCredit {
		invalidateGrowthCache(authIndex)
	}
}

// loadTravelState returns the cached view when it is still fresh, with the
// remaining seconds adjusted for the elapsed cache age so a replayed snapshot
// never jumps the countdown back up.
func loadTravelState(authIndex string) (wb_cn.TravelView, int64, bool) {
	travelStateMu.RLock()
	defer travelStateMu.RUnlock()
	e, ok := travelStateCache[authIndex]
	if !ok || time.Since(e.at) > travelCacheStaleAfter {
		return wb_cn.TravelView{}, 0, false
	}
	v := e.view
	if v.State == wb_cn.TravelStateTraveling && v.RemainingSeconds > 0 {
		elapsed := int64(time.Since(e.at).Seconds())
		if elapsed > 0 {
			v.RemainingSeconds -= elapsed
			if v.RemainingSeconds < 0 {
				v.RemainingSeconds = 0
			}
		}
	}
	return v, e.recordID, true
}

// refreshTravelState fetches travel/status for one account and caches the view.
// Called by the background ticker when auto-travel is off and by cold polls.
//
// The clock offset is measured HERE, at response time, and banked into the
// cached view. Consumers therefore never re-measure it: local_now - server_now
// stays pinned to the moment the payload arrived.
func refreshTravelState(ctx context.Context, acc *core.Account, authIndex string) {
	started := time.Now()
	if _, busy := travelActions.Load(acc.UID); busy {
		return
	}
	c := wb_cn.Core{}
	spec, err := c.GrowthTravelStatusSpec(acc)
	if err != nil {
		return
	}
	if spec.Timeout <= 0 || spec.Timeout > growthSpecTimeout {
		spec.Timeout = growthSpecTimeout
	}
	data, err := growthDo(ctx, spec)
	if err != nil {
		return
	}
	if full, err := wb_cn.ParseTravelStatus(data); err == nil {
		storeTravelObservation(authIndex, wb_cn.DeriveTravelView(full, shared.NowCST().Unix()), full.RecordID, started)
	}
}

var (
	travelRefreshMu       sync.Mutex
	travelRefreshInflight = map[string]bool{}
)

// refreshTravelStateAsync runs refreshTravelState in the background, at most
// one refresh per auth index at a time, so the summary poll never blocks on a
// cold travel cache.
func refreshTravelStateAsync(acc *core.Account, authIndex string) {
	if authIndex == "" || acc == nil {
		return
	}
	travelRefreshMu.Lock()
	if travelRefreshInflight[authIndex] {
		travelRefreshMu.Unlock()
		return
	}
	travelRefreshInflight[authIndex] = true
	travelRefreshMu.Unlock()
	if !workers.launch(func(ctx context.Context) {
		defer func() {
			travelRefreshMu.Lock()
			delete(travelRefreshInflight, authIndex)
			travelRefreshMu.Unlock()
			if r := recover(); r != nil {
				shared.Log("error", "travel refresh panic", map[string]any{"auth": authIndex, "panic": fmt.Sprintf("%v", r)})
			}
		}()
		refreshTravelState(ctx, acc, authIndex)
	}) {
		travelRefreshMu.Lock()
		delete(travelRefreshInflight, authIndex)
		travelRefreshMu.Unlock()
	}
}

// travelStateCachedAt returns the capture time of the cached travel view.
func travelStateCachedAt(authIndex string) time.Time {
	travelStateMu.RLock()
	defer travelStateMu.RUnlock()
	if e, ok := travelStateCache[authIndex]; ok {
		return e.at
	}
	return time.Time{}
}

// loadTravelStateStale returns a cached view even if older than the stale
// threshold (remaining seconds clamped at 0), for display while a background
// refresh is in flight.
func loadTravelStateStale(authIndex string) (wb_cn.TravelView, int64, bool) {
	travelStateMu.RLock()
	defer travelStateMu.RUnlock()
	e, ok := travelStateCache[authIndex]
	if !ok || time.Since(e.at) > time.Hour {
		return wb_cn.TravelView{}, 0, false
	}
	v := e.view
	if v.State == wb_cn.TravelStateTraveling {
		v.RemainingSeconds = 0
	}
	return v, e.recordID, true
}

// travelSummaryFor builds the panel's travel block from the cache. When the
// cache is cold or stale it kicks a deduplicated BACKGROUND refresh and serves
// the stale view (if any) — it never blocks the poll on a live fetch.
func travelSummaryFor(acc *core.Account, authIndex string) (map[string]any, bool) {
	v, recordID, ok := loadTravelState(authIndex)
	if !ok || time.Since(travelStateCachedAt(authIndex)) > travelCacheStaleAfter/2 {
		refreshTravelStateAsync(acc, authIndex)
		if !ok {
			// Serve a stale-but-present view while the background refresh runs.
			v, recordID, ok = loadTravelStateStale(authIndex)
			if !ok {
				return nil, false
			}
		}
	}
	out := travelViewToSummary(v)
	out["record_id"] = recordID
	// loadTravelState already decayed RemainingSeconds by cache age, so this
	// timestamp is the effective observation instant for the remaining value.
	out["snapshot_at_unix"] = shared.NowCST().Unix()
	return out, true
}

// travelSummaryCached is the non-blocking alias used by the summary poll.
func travelSummaryCached(acc *core.Account, authIndex string) (map[string]any, bool) {
	return travelSummaryFor(acc, authIndex)
}

// travelViewToSummary flattens the view into the JSON the panel consumes.
func travelViewToSummary(v wb_cn.TravelView) map[string]any {
	out := map[string]any{
		"state":                 v.State,
		"daily_limit_reached":   v.DailyLimitReached,
		"reward_credit":         v.RewardCredit,
		"location_name":         v.LocationName,
		"remaining_seconds":     v.RemainingSeconds,
		"ready_at":              v.ReadyAt,
		"arrive_at_local":       v.ArriveAtLocal,
		"server_offset_seconds": v.ServerOffsetSeconds,
		"can_depart":            v.CanDepart,
		"can_claim":             v.CanClaim,
	}
	// Postcard prose, verbatim (it contains newlines and a sign-off).
	if v.Letter != nil {
		out["letter"] = map[string]any{
			"id":         v.Letter.ID,
			"text":       v.Letter.Text,
			"guide_text": v.Letter.GuideText,
		}
	}
	return out
}

// --- streak + lottery ------------------------------------------------------

func HandleGrowthStreak(body []byte) internal.ManagementResponse {
	return handleGrowthAction(body, "streak", func(ctx context.Context, acc *core.Account, authIndex string) (string, error) {
		msg, err := runAutoStreakLottery(ctx, acc)
		if err == nil || msg != "" {
			internal.InvalidateAccountAll(acc, authIndex)
		}
		return msg, err
	})
}

// runAutoStreakLottery: redeem unlocked tiers, then spend lottery chances.
func runAutoStreakLottery(ctx context.Context, acc *core.Account) (string, error) {
	c := wb_cn.Core{}
	parts := []string{}
	var firstErr error
	succeeded := 0
	sspec, _ := c.GrowthStreakSpec(acc)
	if data, err := growthDoBounded(ctx, sspec, growthActionTimeout); err == nil {
		var s wb_cn.GrowthStreakFull
		if json.Unmarshal(data, &s) == nil {
			tiers := []struct{ id, status string }{
				{"7d", s.RedemptionStatus.Tier7dStatus},
				{"14d", s.RedemptionStatus.Tier14dStatus},
				{"28d", s.RedemptionStatus.Tier28dStatus},
			}
			for _, t := range tiers {
				if strings.EqualFold(t.status, "redeemed") || t.status == "" || strings.EqualFold(t.status, "locked") {
					continue
				}
				rspec, _ := c.GrowthRedeemSpec(acc, t.id)
				if _, rerr := growthDoBounded(ctx, rspec, growthActionTimeout); rerr != nil {
					if strings.Contains(rerr.Error(), "不足") {
						continue // tier not unlocked — normal skip
					}
					if firstErr == nil {
						firstErr = rerr
					}
					parts = append(parts, "兑换"+t.id+"失败:"+shared.Truncate(rerr.Error(), 80))
					continue
				}
				succeeded++
				parts = append(parts, "兑换连登"+t.id+"成功")
			}
		}
	} else if err != nil {
		firstErr = err
	}
	// lottery draws — cap the loop so a bogus/oversized upstream "chances" value
	// can never spin an unbounded number of draw requests.
	chances, known := fetchLotteryChances(ctx, acc)
	if !known {
		if firstErr == nil {
			firstErr = errors.New("抽奖次数查询失败，请稍后重试")
		}
		parts = append(parts, "抽奖次数查询失败")
	}
	const maxLotteryDraws = 50
	if chances > maxLotteryDraws {
		chances = maxLotteryDraws
	}
	drawn := 0
	for i := 0; i < chances; i++ {
		dspec, _ := c.GrowthLotteryDrawSpec(acc)
		if _, derr := growthDoBounded(ctx, dspec, growthActionTimeout); derr != nil {
			if firstErr == nil {
				firstErr = derr
			}
			parts = append(parts, "抽奖失败:"+shared.Truncate(derr.Error(), 80))
			break
		}
		drawn++
	}
	if drawn > 0 {
		succeeded++
		parts = append(parts, fmt.Sprintf("抽奖 %d 次", drawn))
	}
	if len(parts) == 0 && firstErr != nil {
		return "", firstErr
	}
	if len(parts) == 0 {
		return "连登/抽奖无需操作", ctx.Err()
	}
	msg := strings.Join(parts, "；")
	if firstErr != nil && succeeded == 0 {
		return msg, firstErr
	}
	if firstErr != nil {
		// Partial success: keep the message but report the failure so callers
		// do not mark the whole action as fully succeeded.
		return msg, fmt.Errorf("partial streak/lottery failure: %w", firstErr)
	}
	return msg, nil
}

// --- buddy box -------------------------------------------------------------

func HandleGrowthBuddy(body []byte) internal.ManagementResponse {
	var req struct {
		AuthIndex string `json:"auth_index"`
	}
	_ = json.Unmarshal(body, &req)
	acc, _, err := resolveGrowthAccount(req.AuthIndex)
	if err != nil {
		return internal.JSONResp(http.StatusBadRequest, map[string]any{"error": err.Error()})
	}
	affordable, _, maxOpen, qerr := fetchBuddyQuota(context.Background(), acc)
	if qerr != nil {
		return internal.JSONResp(http.StatusBadGateway, map[string]any{"error": shared.Truncate(qerr.Error(), 200)})
	}
	if affordable <= 0 {
		return internal.JSONResp(http.StatusOK, map[string]any{"ok": true, "opened": 0, "message": "成长能量不足以开启 Buddy 盲盒"})
	}
	count := affordable
	if maxOpen > 0 && count > maxOpen {
		count = maxOpen
	}
	spec, _ := (wb_cn.Core{}).GrowthBuddyOpenSpec(acc, count)
	data, oerr := growthDoBounded(context.Background(), spec, growthActionTimeout)
	if oerr != nil {
		return internal.JSONResp(http.StatusBadGateway, map[string]any{"error": shared.Truncate(oerr.Error(), 200)})
	}
	internal.Info.Invalidate(acc)
	invalidateGrowthCache(req.AuthIndex)
	return internal.JSONResp(http.StatusOK, map[string]any{"ok": true, "opened": count, "data": json.RawMessage(data)})
}

// --- toggles ---------------------------------------------------------------

// HandleAutoTravelGet implements GET /plugins/growth/auto-travel.
func HandleAutoTravelGet() internal.ManagementResponse {
	st, err := pluginStateSnapshot()
	if err != nil {
		return internal.JSONResp(http.StatusInternalServerError, map[string]any{"ok": false, "error": "读取自动旅行配置失败"})
	}
	enabled := st.AutoTravel != nil && st.AutoTravel.Enabled
	return internal.JSONResp(http.StatusOK, map[string]any{"enabled": enabled})
}

// HandleAutoTravelSet implements POST /plugins/growth/auto-travel.
func HandleAutoTravelSet(body []byte) internal.ManagementResponse {
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	_ = json.Unmarshal(body, &req)
	if req.Enabled == nil {
		return internal.JSONResp(http.StatusBadRequest, map[string]any{"error": "enabled (bool) is required"})
	}
	if err := updatePluginState(func(st *pluginStateFile) error {
		if st.AutoTravel == nil {
			st.AutoTravel = &autoTravelState{}
		}
		st.AutoTravel.Enabled = *req.Enabled
		return nil
	}); err != nil {
		return internal.JSONResp(http.StatusBadGateway, map[string]any{"ok": false, "error": "persist auto-travel failed: " + err.Error()})
	}
	return internal.JSONResp(http.StatusOK, map[string]any{"ok": true, "enabled": *req.Enabled})
}

// HandleDailyBonus implements POST /plugins/dailybonus: chat-activity report to
// the billing domain (/v2/report). One report per account lights the growth
// streak + unlocks the first_buddy gate. Day-idempotent upstream (no retry).
func HandleDailyBonus(body []byte) internal.ManagementResponse {
	var req struct {
		AuthIndex string `json:"auth_index"`
		Region    string `json:"region"` // optional: "intl" to restrict the batch to intl only
	}
	_ = json.Unmarshal(body, &req)
	wantRegion := strings.ToLower(strings.TrimSpace(req.Region))
	files, err := hostauth.ListAuthFiles()
	if err != nil {
		return internal.JSONResp(http.StatusInternalServerError, map[string]any{"error": err.Error()})
	}
	results := []map[string]any{}
	reported, already, failed := 0, 0, 0
	for _, e := range manualGrowthEntries(files, req.AuthIndex) {
		acc, aerr := internal.AccountFromEntry(e)
		if aerr != nil || acc == nil {
			continue
		}
		if wantRegion != "" && internal.ProviderRegion(acc.Provider) != wantRegion {
			continue
		}
		// CN daily chat-activity report only; intl now uses the daily check-in.
		if acc.Provider != core.ProviderWBCN {
			continue
		}
		status, errRun := manualDailyActivity(acc, e.AuthIndex)
		row := map[string]any{"auth_index": e.AuthIndex, "nickname": acc.Nickname, "status": status}
		if errRun != nil {
			row["error"] = shared.Truncate(errRun.Error(), 160)
			failed++
		} else if status == "already" {
			already++
		} else {
			internal.Info.Invalidate(acc)
			invalidateGrowthCache(e.AuthIndex)
			reported++
		}
		results = append(results, row)
	}
	return internal.JSONResp(http.StatusOK, map[string]any{
		"ok": failed == 0, "reported": reported, "already": already, "failed": failed, "results": results,
	})
}

func cnDailyActivity(acc *core.Account, authIndex string) error {
	_, err := manualDailyActivity(acc, authIndex)
	return err
}

// cnDailyActivityChatOutcome reports whether the chat was definitely not sent
// or completed, versus sent-but-unknown (timeout, aborted stream, incomplete
// protocol). The caller must not auto-retry an unknown outcome.
func cnDailyActivityChatOutcome(ctx context.Context, acc *core.Account) (unknown bool, err error) {
	if acc == nil {
		return false, fmt.Errorf("nil account")
	}
	c := wb_cn.Core{}
	mctx, mcancel := context.WithTimeout(ctx, 30*time.Second)
	models, merr := internal.Info.GetModels(mctx, acc)
	mcancel()
	if merr != nil {
		return false, fmt.Errorf("models unavailable: %v", merr)
	}
	if len(models) == 0 {
		return false, fmt.Errorf("models unavailable: empty catalogue")
	}
	model := internal.PickCheapestModel(models)
	if model == "" {
		return false, fmt.Errorf("models unavailable: no concrete model")
	}
	chatBody := []byte(`{"messages":[{"role":"user","content":"Hi"}],"max_tokens":10,"reasoning_effort":"none"}`)
	acc.Models = models
	spec, serr := c.SpecChat(acc, chatBody, model, false)
	if serr != nil {
		return false, fmt.Errorf("daily chat: %w", serr)
	}
	if spec.Timeout <= 0 || spec.Timeout < 60*time.Second {
		spec.Timeout = 60 * time.Second
	}
	cctx, ccancel := context.WithTimeout(ctx, spec.Timeout)
	body, status, derr := internal.Eng.Do(cctx, *spec)
	ccancel()
	if derr != nil {
		return true, fmt.Errorf("daily chat: %w", derr)
	}
	return dailyChatResponse(body, status)
}

func dailyChatResponse(body []byte, status int) (bool, error) {
	if status < 200 || status >= 300 {
		return status < 400 || status >= 500 || status == 408, fmt.Errorf("daily chat http %d", status)
	}
	analysis := internal.AnalyzeChatResponse(body)
	if err := internal.ChatResponseError(analysis); err != nil {
		// A 2xx without a confirmed completion is not proof that the paid
		// request was rejected (including empty and truncated SSE streams).
		return true, fmt.Errorf("daily chat: %w", err)
	}
	return false, nil
}

// reportActivity posts one chat_request_send event to the billing domain.
func reportActivity(ctx context.Context, acc *core.Account) error {
	spec, err := (wb_cn.Core{}).ReportActivitySpec(acc)
	if err != nil {
		return err
	}
	data, err := growthRaw(ctx, spec)
	if err != nil {
		return err
	}
	// The report endpoint may return HTTP 204 or a business envelope.
	var env wb_cn.GrowthAPIEnvelope
	if json.Unmarshal(data, &env) == nil && env.Code != 0 {
		return &wb_cn.GrowthBizError{Code: env.Code, Msg: env.Msg}
	}
	return nil
}

// resolveGrowthAccount returns the CN account for authIndex ("all"/"" -> first CN).
func resolveGrowthAccount(authIndex string) (*core.Account, hostauth.HostAuthEntry, error) {
	acc, e, err := resolveGrowthAccountBase(authIndex)
	if err != nil {
		return nil, e, err
	}
	// Refresh an about-to-expire token before acting. The background STS
	// ticker skips disabled accounts, so a disabled account triggered
	// manually would otherwise sign with an expired access token and fail
	// upstream (the "猫猫旅行失败" report).
	if authIndex != "" && authIndex != "all" {
		if fresh := internal.EnsureFreshCredential(core.Dispatch(acc.Provider), acc, e.AuthIndex); fresh != nil {
			acc = fresh
		}
	}
	return acc, e, nil
}

// resolveGrowthAccountForPoll resolves the account for READ-ONLY summary polls
// without blocking on a token refresh (the refresh runs in the background).
func resolveGrowthAccountForPoll(authIndex string) (*core.Account, hostauth.HostAuthEntry, error) {
	acc, e, err := resolveGrowthAccountBase(authIndex)
	if err != nil {
		return nil, e, err
	}
	if authIndex != "" && authIndex != "all" {
		acc = internal.EnsureFreshCredentialAsync(core.Dispatch(acc.Provider), acc, e.AuthIndex)
	}
	return acc, e, nil
}

func resolveGrowthAccountBase(authIndex string) (*core.Account, hostauth.HostAuthEntry, error) {
	authIndex = strings.TrimSpace(authIndex)
	files, err := hostauth.ListAuthFiles()
	if err != nil {
		return nil, hostauth.HostAuthEntry{}, err
	}
	for _, e := range files {
		if authIndex != "" && authIndex != "all" && e.AuthIndex != authIndex {
			continue
		}
		acc, aerr := internal.AccountFromEntry(e)
		if aerr != nil || acc == nil {
			if authIndex != "" && authIndex != "all" {
				return nil, e, fmt.Errorf("account parse failed")
			}
			continue
		}
		if acc.Provider != core.ProviderWBCN {
			if authIndex != "" && authIndex != "all" {
				return nil, e, fmt.Errorf("not a CN account")
			}
			continue
		}
		return acc, e, nil
	}
	return nil, hostauth.HostAuthEntry{}, fmt.Errorf("account not found")
}

// HandleUIFocus retains the legacy panel API. Viewing an account no longer
// holds up the ticker. Travel actions coordinate directly in runAutoTravel.
func HandleUIFocus(body []byte) internal.ManagementResponse {
	var req struct {
		AuthIndex string `json:"auth_index"`
	}
	_ = json.Unmarshal(body, &req)
	idx := strings.TrimSpace(req.AuthIndex)
	if strings.EqualFold(idx, "all") {
		idx = internal.UIFocusAll
	}
	internal.SetUIFocusAccount(idx)
	return internal.JSONResp(http.StatusOK, map[string]any{"ok": true, "focus": idx})
}
