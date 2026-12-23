package activity

// feature/growth: WB CN growth-center handlers (tasks/accept/claim, travel,
// streak+lottery, buddy box, auto-claim, auto-travel).
//
// Business logic ported from V2 growth.go / management_growth.go / travel_auto.go
// / autoclaim.go. Endpoints + protocol are production-verified (CN realm only).
// V3 split: core/wb_cn builds RequestSpec + parses; this file orchestrates via
// the global engine `eng` and resolves accounts via hostAuth.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_cn"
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
	growthCacheMu sync.Mutex
	growthCache   = map[string]growthCacheEntry{}
)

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
	resp := buildGrowthResponse(authIndex)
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
	return resp
}

func buildGrowthResponse(authIndex string) internal.ManagementResponse {
	acc, e, err := resolveGrowthAccount(authIndex)
	if err != nil {
		return internal.JSONResp(http.StatusBadRequest, map[string]any{"error": err.Error()})
	}
	c := wb_cn.Core{}

	listSpec, _ := c.GrowthListTasksSpec(acc)
	listData, err := internal.GrowthDo(listSpec)
	if err != nil {
		return internal.JSONResp(http.StatusBadGateway, map[string]any{"error": shared.Truncate(err.Error(), 200)})
	}
	tasks := wb_cn.ParseGrowthTasks(listData)

	summary := map[string]any{}
	if spec, e1 := c.GrowthStreakSpec(acc); e1 == nil {
		if data, e2 := internal.GrowthDo(spec); e2 == nil {
			var s wb_cn.GrowthStreakFull
			if json.Unmarshal(data, &s) == nil {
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
	}
	if ch, ok := fetchLotteryChances(acc); ok {
		summary["lottery_chances"] = ch
	}
	// Travel state: read the backend cache first (kept warm by the 15s ticker,
	// independent of auto-travel and of any open browser), falling back to a
	// live fetch only when it is cold. record_id is not part of TravelView, so
	// carry it on the cached summary too — the claim path needs it.
	if tv, ok := travelSummaryFor(acc, authIndex); ok {
		summary["travel"] = tv
	}
	// Check-in state rides in the same response so the growth panel's
	// "今日已签到" card and the Buddy 加油站签到 button share one poll (the
	// backend CheckinView is cached 8s, so no extra upstream load).
	if ckv := internal.CheckinView(acc, authIndex); ckv != nil {
		summary["checkin"] = ckv
	}
	if spec, e1 := c.GrowthEnergySpec(acc); e1 == nil {
		if data, e2 := internal.GrowthDo(spec); e2 == nil {
			var en wb_cn.GrowthEnergy
			if json.Unmarshal(data, &en) == nil {
				summary["energy"] = en.Balance
			}
		}
	}
	if affordable, cost, maxOpen, qerr := fetchBuddyQuota(acc); qerr == nil {
		summary["buddy_quota"] = map[string]any{"affordable": affordable, "cost_per_open": cost, "max_open_count": maxOpen}
	}
	// 今日已获取福利积分: sum only packages granted TODAY (CycleStart date ==
	// today CST) by grantSource — the server's own breakdown. The local
	// accumulator is only a fallback for accounts whose packages failed to load.
	// total_granted stays available as the all-time figure.
	pkgs, hasPkgs := welfarePackages(acc)
	today := shared.TodayCST()
	if hasPkgs {
		summary["today_granted"] = int64(sumWelfarePackages(pkgs, today) + 0.5)
		summary["total_granted"] = int64(sumWelfarePackages(pkgs, "") + 0.5)
	} else {
		summary["today_granted"] = int64(internal.RoundCredit(internal.TodayWelfareGrantedFor(acc)) + 0.5)
		summary["total_granted"] = int64(internal.RoundCredit(internal.WelfareGrantedFor(acc)) + 0.5)
	}

	views := make([]map[string]any, 0, len(tasks))
	for _, t := range tasks {
		views = append(views, growthTaskView(t))
	}
	// Task availability, so the panel can disable the "run all tasks" button
	// instead of firing a no-op that reports success. A mature account has every
	// task claimed and nothing to accept — clicking used to return
	// "完成 +0 积分", which looked like the run happened.
	acceptN, claimN, doneN := 0, 0, 0
	for _, t := range tasks {
		if t.Claimed {
			doneN++
			continue
		}
		if t.Claimable {
			claimN++
		}
		if s := strings.TrimSpace(t.AcceptStatus); !t.Locked && (s == "" || s == "not_accepted") {
			acceptN++
		}
	}
	summary["task_avail"] = map[string]any{
		"total":      len(tasks),
		"accept":     acceptN,
		"claim":      claimN,
		"claimed":    doneN,
		"actionable": acceptN + claimN,
	}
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
	if acc == nil {
		return nil, false
	}
	if cr, err := internal.Info.GetCachedCredits(acc); err == nil && cr != nil && len(cr.Packages) > 0 {
		return cr.Packages, true
	}
	if lg := internal.CreditLastGoodLoad(string(acc.Provider), acc.UID); lg != nil && len(lg.Packages) > 0 {
		return lg.Packages, true
	}
	return nil, false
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

func fetchLotteryChances(acc *core.Account) (int, bool) {
	c := wb_cn.Core{}
	// /activity/growth/lottery/summary is the endpoint the web growth center
	// actually calls (verified in the 2026-12-08 capture); /lottery/chances is
	// an unverified fallback.
	if spec, err := c.GrowthLotterySummarySpec(acc); err == nil {
		if data, e := internal.GrowthDo(spec); e == nil {
			var r wb_cn.GrowthLotteryChances
			if json.Unmarshal(data, &r) == nil {
				return r.Chances, true
			}
		}
	}
	if spec, err := c.GrowthLotteryChancesSpec(acc); err == nil {
		if data, e := internal.GrowthDo(spec); e == nil {
			var r wb_cn.GrowthLotteryChances
			if json.Unmarshal(data, &r) == nil {
				if r.Balance != 0 {
					return r.Balance, true
				}
				return r.Chances, true
			}
		}
	}
	return 0, false
}

func fetchBuddyQuota(acc *core.Account) (affordable, cost, maxOpen int, err error) {
	spec, err := (wb_cn.Core{}).GrowthBuddyQuotaSpec(acc)
	if err != nil {
		return 0, 0, 0, err
	}
	data, err := internal.GrowthDo(spec)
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

func growthAcceptCandidateCodes(tasks []wb_cn.GrowthTask) []string {
	codes := make([]string, 0)
	for _, t := range tasks {
		if t.Claimed || t.Locked || strings.TrimSpace(t.TaskCode) == "" {
			continue
		}
		if s := strings.TrimSpace(t.AcceptStatus); s == "" || s == "not_accepted" {
			codes = append(codes, t.TaskCode)
		}
	}
	return codes
}

// runGrowthTaskAutomation: accept pending, claim completed rewards.
func runGrowthTaskAutomation(acc *core.Account, claim bool) (int64, []string, error) {
	// Per-account serialisation: the front-end manual run and the background
	// auto-claim ticker can both drive the same account's accept/claim chain.
	// Serialise per account so they don't race (double accept / claim calls).
	if acc != nil && acc.UID != "" {
		lk := internal.AuthRefreshLock("growth:" + acc.UID)
		lk.Lock()
		defer lk.Unlock()
	}
	c := wb_cn.Core{}
	logs := []string{}
	listSpec, err := c.GrowthListTasksSpec(acc)
	if err != nil {
		return 0, logs, err
	}
	data, err := internal.GrowthDo(listSpec)
	if err != nil {
		return 0, logs, err
	}
	tasks := wb_cn.ParseGrowthTasks(data)

	codes := growthAcceptCandidateCodes(tasks)
	if len(codes) > 0 {
		aspec, _ := c.GrowthAcceptTasksSpec(acc, codes)
		if adata, aerr := internal.GrowthDo(aspec); aerr != nil {
			logs = append(logs, "接取失败: "+shared.Truncate(aerr.Error(), 160))
		} else {
			results, _ := wb_cn.ParseGrowthAccept(adata, codes)
			count := 0
			for _, r := range results {
				if r.Status != "error" {
					count++
				}
			}
			logs = append(logs, fmt.Sprintf("已接取任务: %d", count))
		}
		if reData, rerr := internal.GrowthDo(listSpec); rerr == nil {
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
			logs = append(logs, "当前账号没有可接取或可领取的任务（成长任务已全部完成或未下发）")
			return 0, logs, nil
		}
	}

	earned := int64(0)
	if claim {
		for _, t := range tasks {
			if !t.Claimable || t.Claimed {
				continue
			}
			cspec, _ := c.GrowthClaimSpec(acc, t.TaskCode)
			cdata, cerr := internal.GrowthDo(cspec)
			if cerr != nil {
				logs = append(logs, "领取 "+t.TaskCode+" 失败: "+shared.Truncate(cerr.Error(), 120))
				continue
			}
			var r wb_cn.GrowthClaimResult
			_ = json.Unmarshal(cdata, &r)
			if !r.AlreadyClaimed && r.Credit > 0 {
				earned += r.Credit
				internal.AddWelfareGrantTypedDeduped(acc, float64(r.Credit), "growth", "成长任务："+t.TaskCode, "growth:"+t.TaskCode+":"+shared.TodayCST(), true)
				logs = append(logs, fmt.Sprintf("领取 %s +%d", t.TaskCode, r.Credit))
			}
		}
	}
	return earned, logs, nil
}

// --- growth run job (async) ------------------------------------------------

type growthRunJob struct {
	mu         sync.Mutex
	running    bool
	startedAt  time.Time
	finishedAt time.Time
	earned     int64
	logs       []string
	err        string
}

func (j *growthRunJob) finish(earned int64, logs []string, errRun error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.running = false
	j.finishedAt = time.Now()
	j.earned = earned
	j.logs = append([]string(nil), logs...)
	if errRun != nil {
		j.err = shared.Truncate(errRun.Error(), 200)
	}
}

func (j *growthRunJob) snapshot() map[string]any {
	j.mu.Lock()
	defer j.mu.Unlock()
	out := map[string]any{
		"running": j.running, "started_at": j.startedAt.Format(time.RFC3339),
		"earned": j.earned, "logs": append([]string(nil), j.logs...), "finished_at": "",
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

// HandleGrowthTaskRun implements POST /plugins/growth/tasks/run (夜猫子任务).
func HandleGrowthTaskRun(body []byte) internal.ManagementResponse {
	var req struct {
		AuthIndex string `json:"auth_index"`
		Claim     *bool  `json:"claim"`
		Async     bool   `json:"async"`
	}
	_ = json.Unmarshal(body, &req)
	claim := true
	if req.Claim != nil {
		claim = *req.Claim
	}
	if req.Async && strings.TrimSpace(req.AuthIndex) != "" && strings.TrimSpace(req.AuthIndex) != "all" {
		acc, e, err := resolveGrowthAccount(req.AuthIndex)
		if err != nil {
			return internal.JSONResp(http.StatusNotFound, map[string]any{"error": err.Error()})
		}
		job := &growthRunJob{running: true, startedAt: time.Now()}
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
		go func() {
			earned, logs, errRun := runGrowthTaskAutomation(acc, claim)
			job.finish(earned, logs, errRun)
			internal.Info.Invalidate(acc)
			invalidateGrowthCache(e.AuthIndex)
		}()
		return internal.JSONResp(http.StatusOK, map[string]any{
			"ok": true, "async": true,
			"results": []map[string]any{{"auth_index": e.AuthIndex, "ok": true, "logs": []string{"已触发，后台执行中"}}},
		})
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
		earned, logs, errRun := runGrowthTaskAutomation(acc, claim)
		row := map[string]any{"auth_index": e.AuthIndex, "nickname": acc.Nickname, "ok": errRun == nil, "logs": logs, "credit_added": earned}
		if errRun != nil {
			row["logs"] = append(logs, "任务失败: "+shared.Truncate(errRun.Error(), 160))
			row["ok"] = false
		} else {
			total += earned
		}
		internal.Info.Invalidate(acc)
		invalidateGrowthCache(e.AuthIndex)
		results = append(results, row)
	}
	return internal.JSONResp(http.StatusOK, map[string]any{"ok": true, "credit_added": total, "results": results})
}

// HandleGrowthTaskRunStatus implements GET /plugins/growth/tasks/run/status.
func HandleGrowthTaskRunStatus(authIndex string) internal.ManagementResponse {
	authIndex = strings.TrimSpace(authIndex)
	if authIndex == "" {
		return internal.JSONResp(http.StatusBadRequest, map[string]any{"error": "auth_index is required"})
	}
	value, ok := growthRunJobs.Load(authIndex)
	if !ok {
		return internal.JSONResp(http.StatusOK, map[string]any{"ok": true, "running": false})
	}
	snap := value.(*growthRunJob).snapshot()
	snap["ok"] = true
	snap["auth_index"] = authIndex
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
	spec, _ := (wb_cn.Core{}).GrowthClaimSpec(acc, strings.TrimSpace(req.TaskCode))
	data, cerr := internal.GrowthDo(spec)
	if cerr != nil {
		return internal.JSONResp(http.StatusBadGateway, map[string]any{"error": shared.Truncate(cerr.Error(), 200)})
	}
	var r wb_cn.GrowthClaimResult
	_ = json.Unmarshal(data, &r)
	if !r.AlreadyClaimed && r.Credit > 0 {
		internal.AddWelfareGrantTypedDeduped(acc, float64(r.Credit), "growth", "成长任务："+strings.TrimSpace(req.TaskCode), "growth:"+strings.TrimSpace(req.TaskCode)+":"+shared.TodayCST(), true)
	}
	internal.Info.Invalidate(acc)
	invalidateGrowthCache(req.AuthIndex)
	return internal.JSONResp(http.StatusOK, map[string]any{"ok": true, "credit": r.Credit, "energy": r.Energy})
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

// --- travel ----------------------------------------------------------------

func HandleGrowthTravel(body []byte) internal.ManagementResponse {
	var req struct {
		AuthIndex string `json:"auth_index"`
	}
	_ = json.Unmarshal(body, &req)
	files, err := hostauth.ListAuthFiles()
	if err != nil {
		return internal.JSONResp(http.StatusInternalServerError, map[string]any{"error": err.Error()})
	}
	results := []map[string]any{}
	for _, e := range manualGrowthEntries(files, req.AuthIndex) {
		acc, aerr := internal.AccountFromEntry(e)
		if aerr != nil || acc == nil || acc.Provider != core.ProviderWBCN {
			continue
		}
		if fresh := internal.EnsureFreshCredential(core.Dispatch(acc.Provider), acc, e.AuthIndex); fresh != nil {
			acc = fresh
		}
		msg, errRun := runAutoTravel(acc, e.AuthIndex)
		row := map[string]any{"auth_index": e.AuthIndex, "nickname": acc.Nickname, "ok": errRun == nil, "msg": msg}
		if errRun != nil {
			row["error"] = shared.Truncate(errRun.Error(), 160)
		} else {
			internal.Info.Invalidate(acc)
			invalidateGrowthCache(e.AuthIndex)
		}
		results = append(results, row)
	}
	return internal.JSONResp(http.StatusOK, map[string]any{"ok": true, "results": results})
}

// runAutoTravel: idle&!daily→depart; arrived→claim; else no-op.
// authIndex is the cache key used by runTravelAutoTick to re-resolve the account
// (FindAccountEntry expects an auth_index, NOT a uid — a key mismatch here would
// silently break the auto-travel loop).
func runAutoTravel(acc *core.Account, authIndex string) (string, error) {
	c := wb_cn.Core{}
	spec, _ := c.GrowthTravelStatusSpec(acc)
	data, err := internal.GrowthDo(spec)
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
		ddata, derr := internal.GrowthDo(dspec)
		if derr != nil {
			return "", derr
		}
		// The depart response carries the new traveling state (record_id,
		// depart_at, arrive_at, server_now, location). Store it immediately so
		// the next growth/tasks read does not serve the pre-depart idle view
		// from travelStateCache for up to travelCacheStaleAfter.
		storeTravelFromResponse(authIndex, ddata)
		invalidateGrowthCache(authIndex)
		return "猫猫可旅行，已自动出发", nil
	case st.State == "arrived" && st.RecordID != 0:
		cspec, _ := c.GrowthTravelClaimSpec(acc, st.RecordID)
		cdata, cerr := internal.GrowthDo(cspec)
		if cerr != nil {
			return "", cerr
		}
		// The claim response flips state to idle (with the postcard). Refresh the
		// cached travel view from it so the panel leaves "待领奖" immediately.
		storeTravelFromResponse(authIndex, cdata)
		invalidateGrowthCache(authIndex)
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
// keep advancing between (possibly slow) panel polls. The ticker is the sole
// writer; the summary reads it and only falls back to a live fetch when the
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
	if authIndex == "" {
		return
	}
	travelStateMu.Lock()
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
}

// loadTravelState returns the cached view when it is still fresh.
func loadTravelState(authIndex string) (wb_cn.TravelView, int64, bool) {
	travelStateMu.RLock()
	defer travelStateMu.RUnlock()
	e, ok := travelStateCache[authIndex]
	if !ok || time.Since(e.at) > travelCacheStaleAfter {
		return wb_cn.TravelView{}, 0, false
	}
	return e.view, e.recordID, true
}

// refreshTravelState fetches travel/status for one account and caches the view.
// Called by the background ticker on the state-only path (auto-travel off,
// "All" view, or a focused account).
//
// The clock offset is measured HERE, at response time, and banked into the
// cached view. Consumers therefore never re-measure it: local_now - server_now
// stays pinned to the moment the payload arrived.
func refreshTravelState(acc *core.Account, authIndex string) {
	c := wb_cn.Core{}
	spec, err := c.GrowthTravelStatusSpec(acc)
	if err != nil {
		return
	}
	data, err := internal.GrowthDo(spec)
	if err != nil {
		return
	}
	storeTravelFromResponse(authIndex, data)
}

// travelSummaryFor builds the panel's travel block from the cache, falling back
// to a live fetch when the cache is cold.
func travelSummaryFor(acc *core.Account, authIndex string) (map[string]any, bool) {
	v, recordID, ok := loadTravelState(authIndex)
	if !ok {
		refreshTravelState(acc, authIndex)
		v, recordID, ok = loadTravelState(authIndex)
		if !ok {
			return nil, false
		}
	}
	out := travelViewToSummary(v)
	out["record_id"] = recordID
	return out, true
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
	var req struct {
		AuthIndex string `json:"auth_index"`
	}
	_ = json.Unmarshal(body, &req)
	files, err := hostauth.ListAuthFiles()
	if err != nil {
		return internal.JSONResp(http.StatusInternalServerError, map[string]any{"error": err.Error()})
	}
	results := []map[string]any{}
	for _, e := range manualGrowthEntries(files, req.AuthIndex) {
		acc, aerr := internal.AccountFromEntry(e)
		if aerr != nil || acc == nil || acc.Provider != core.ProviderWBCN {
			continue
		}
		if fresh := internal.EnsureFreshCredential(core.Dispatch(acc.Provider), acc, e.AuthIndex); fresh != nil {
			acc = fresh
		}
		msg, errRun := runAutoStreakLottery(acc)
		row := map[string]any{"auth_index": e.AuthIndex, "nickname": acc.Nickname, "ok": errRun == nil, "msg": msg}
		if errRun != nil {
			row["error"] = shared.Truncate(errRun.Error(), 160)
		} else {
			internal.Info.Invalidate(acc)
			invalidateGrowthCache(e.AuthIndex)
		}
		results = append(results, row)
	}
	return internal.JSONResp(http.StatusOK, map[string]any{"ok": true, "results": results})
}

// runAutoStreakLottery: redeem unlocked tiers, then spend lottery chances.
func runAutoStreakLottery(acc *core.Account) (string, error) {
	c := wb_cn.Core{}
	parts := []string{}
	sspec, _ := c.GrowthStreakSpec(acc)
	if data, err := internal.GrowthDo(sspec); err == nil {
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
				if _, rerr := internal.GrowthDo(rspec); rerr != nil {
					if strings.Contains(rerr.Error(), "不足") {
						continue // tier not unlocked — normal skip
					}
					parts = append(parts, "兑换"+t.id+"失败:"+shared.Truncate(rerr.Error(), 80))
					continue
				}
				parts = append(parts, "兑换连登"+t.id+"成功")
			}
		}
	}
	// lottery draws — cap the loop so a bogus/oversized upstream "chances" value
	// can never spin an unbounded number of draw requests.
	chances, _ := fetchLotteryChances(acc)
	const maxLotteryDraws = 50
	if chances > maxLotteryDraws {
		chances = maxLotteryDraws
	}
	drawn := 0
	for i := 0; i < chances; i++ {
		dspec, _ := c.GrowthLotteryDrawSpec(acc)
		if _, derr := internal.GrowthDo(dspec); derr != nil {
			break
		}
		drawn++
	}
	if drawn > 0 {
		parts = append(parts, fmt.Sprintf("抽奖 %d 次", drawn))
	}
	if len(parts) == 0 {
		return "连登/抽奖无需操作", nil
	}
	return strings.Join(parts, "；"), nil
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
	affordable, _, maxOpen, qerr := fetchBuddyQuota(acc)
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
	data, oerr := internal.GrowthDo(spec)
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
	st := loadPluginState()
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
	_ = updatePluginState(func(st *pluginStateFile) error {
		if st.AutoTravel == nil {
			st.AutoTravel = &autoTravelState{}
		}
		st.AutoTravel.Enabled = *req.Enabled
		return nil
	})
	return internal.JSONResp(http.StatusOK, map[string]any{"enabled": *req.Enabled})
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
		if fresh := internal.EnsureFreshCredential(core.Dispatch(acc.Provider), acc, e.AuthIndex); fresh != nil {
			acc = fresh
		}
		if wantRegion != "" && internal.ProviderRegion(acc.Provider) != wantRegion {
			continue
		}
		// CN daily chat-activity report only; intl now uses the daily check-in.
		if acc.Provider != core.ProviderWBCN {
			continue
		}
		errRun := cnDailyActivity(acc, e.AuthIndex)
		row := map[string]any{"auth_index": e.AuthIndex, "nickname": acc.Nickname, "status": "ok"}
		if errRun != nil {
			row["status"] = "failed"
			row["error"] = shared.Truncate(errRun.Error(), 160)
			failed++
		} else {
			internal.Info.Invalidate(acc)
			invalidateGrowthCache(e.AuthIndex)
			reported++
		}
		results = append(results, row)
	}
	return internal.JSONResp(http.StatusOK, map[string]any{
		"ok": true, "reported": reported, "already": already, "failed": failed, "results": results,
	})
}

// cnDailyActivity runs the CN daily-activity flow: ONE real model request on
// the cheapest model (the desktop client's chat carries the growthEvent that
// lights the consecutive-login streak), followed by the client's /v2/report
// telemetry. A bare report without a model request does NOT count as activity
// upstream, which is why accounts whose schedule skipped this action stayed at
// 0 streak days.
func cnDailyActivity(acc *core.Account, authIndex string) error {
	if acc == nil {
		return fmt.Errorf("nil account")
	}
	if fresh := internal.EnsureFreshCredential(core.Dispatch(acc.Provider), acc, authIndex); fresh != nil {
		acc = fresh
	}
	c := wb_cn.Core{}
	mctx, mcancel := internal.ReqCtx()
	models, merr := internal.Info.GetModels(mctx, acc)
	mcancel()
	if merr != nil {
		return fmt.Errorf("models unavailable: %v", merr)
	}
	if len(models) == 0 {
		return fmt.Errorf("models unavailable: empty catalogue")
	}
	model := internal.PickCheapestModel(models)
	if model == "" {
		return fmt.Errorf("models unavailable: no concrete model")
	}
	chatBody := []byte(`{"messages":[{"role":"user","content":"Hi"}],"max_tokens":10,"reasoning_effort":"none"}`)
	acc.Models = models
	spec, serr := c.SpecChat(acc, chatBody, model, false)
	if serr != nil {
		return fmt.Errorf("daily chat: %w", serr)
	}
	if spec.Timeout <= 0 || spec.Timeout < 60*time.Second {
		spec.Timeout = 60 * time.Second
	}
	cctx, ccancel := internal.ReqCtxFor(spec.Timeout)
	body, status, derr := internal.Eng.Do(cctx, *spec)
	ccancel()
	if derr != nil {
		return fmt.Errorf("daily chat: %w", derr)
	}
	if status >= 400 {
		return fmt.Errorf("daily chat http %d", status)
	}
	if strings.TrimSpace(string(body)) == "" {
		return fmt.Errorf("daily chat: empty response")
	}
	// The chat is the activity evidence; the report mirrors the desktop
	// telemetry. A report failure after a successful chat is still surfaced so
	// the operator knows the verification call did not land.
	if rerr := reportActivity(acc); rerr != nil {
		return fmt.Errorf("daily report: %w", rerr)
	}
	return nil
}

// reportActivity posts one chat_request_send event to the billing domain.
func reportActivity(acc *core.Account) error {
	c := wb_cn.Core{}
	spec, err := c.ReportActivitySpec(acc)
	if err != nil {
		return err
	}
	_, err = internal.GrowthDoRaw(spec)
	return err
}

// resolveGrowthAccount returns the CN account for authIndex ("all"/"" -> first CN).
func resolveGrowthAccount(authIndex string) (*core.Account, hostauth.HostAuthEntry, error) {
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
	return nil, hostauth.HostAuthEntry{}, fmt.Errorf("account not found")
}

// HandleUIFocus lets the front end declare what it is viewing on the growth
// panel, so the background travel ticker can back off:
//
//	{"auth_index":"<idx>"}  → skip that one account (front end drives it)
//	{"auth_index":"all"}    → operator on manual All view → pause whole ticker
//	{"auth_index":""} or absent → no focus → background polls everyone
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
