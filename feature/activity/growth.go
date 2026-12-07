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
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_intl"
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
				summary["tiers"] = []map[string]any{
					{"tier": "7d", "status": internal.FirstNonEmptyLocal(s.RedemptionStatus.Tier7dStatus, "locked")},
					{"tier": "14d", "status": internal.FirstNonEmptyLocal(s.RedemptionStatus.Tier14dStatus, "locked")},
					{"tier": "28d", "status": internal.FirstNonEmptyLocal(s.RedemptionStatus.Tier28dStatus, "locked")},
				}
			}
		}
	}
	if ch, ok := fetchLotteryChances(acc); ok {
		summary["lottery_chances"] = ch
	}
	if spec, e1 := c.GrowthTravelStatusSpec(acc); e1 == nil {
		if data, e2 := internal.GrowthDo(spec); e2 == nil {
			var tv wb_cn.GrowthTravel
			if json.Unmarshal(data, &tv) == nil {
				summary["travel"] = map[string]any{"state": tv.State, "daily_limit_reached": tv.DailyLimitReached, "reward_credit": tv.RewardCredit, "record_id": tv.RecordID}
			}
		}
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
	summary["total_granted"] = int64(internal.RoundCredit(internal.WelfareGrantedFor(acc)) + 0.5)

	views := make([]map[string]any, 0, len(tasks))
	for _, t := range tasks {
		views = append(views, growthTaskView(t))
	}
	return internal.JSONResp(http.StatusOK, map[string]any{
		"account": map[string]any{
			"auth_index": e.AuthIndex, "auth_id": e.ID, "name": e.Name,
			"nickname": acc.Nickname, "uid_masked": shared.MaskUID(acc.UID),
		},
		"summary": summary, "tasks": views, "fetched_at": time.Now().Format(time.RFC3339),
	})
}

func fetchLotteryChances(acc *core.Account) (int, bool) {
	c := wb_cn.Core{}
	if spec, err := c.GrowthLotteryChancesSpec(acc); err == nil {
		if data, e := internal.GrowthDo(spec); e == nil {
			var r wb_cn.GrowthLotteryChances
			if json.Unmarshal(data, &r) == nil {
				if r.Balance != 0 {
					return r.Balance, true
				}
				if r.Chances != 0 {
					return r.Chances, true
				}
				return 0, true
			}
		}
	}
	if spec, err := c.GrowthLotterySummarySpec(acc); err == nil {
		if data, e := internal.GrowthDo(spec); e == nil {
			var r wb_cn.GrowthLotteryChances
			if json.Unmarshal(data, &r) == nil {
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
				internal.AddWelfareGrantDeduped(acc, float64(r.Credit), "growth:"+t.TaskCode+":"+shared.TodayCST())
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
	for _, e := range files {
		if req.AuthIndex != "" && req.AuthIndex != "all" && e.AuthIndex != req.AuthIndex {
			continue
		}
		if e.Disabled {
			continue
		}
		acc, aerr := internal.AccountFromEntry(e)
		if aerr != nil || acc == nil || acc.Provider != core.ProviderWBCN {
			continue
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
		internal.AddWelfareGrantDeduped(acc, float64(r.Credit), "growth:"+strings.TrimSpace(req.TaskCode)+":"+shared.TodayCST())
	}
	internal.Info.Invalidate(acc)
	return internal.JSONResp(http.StatusOK, map[string]any{"ok": true, "credit": r.Credit, "energy": r.Energy})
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
	for _, e := range files {
		if req.AuthIndex != "" && req.AuthIndex != "all" && e.AuthIndex != req.AuthIndex {
			continue
		}
		acc, aerr := internal.AccountFromEntry(e)
		if aerr != nil || acc == nil || acc.Provider != core.ProviderWBCN {
			continue
		}
		msg, errRun := runAutoTravel(acc, e.AuthIndex)
		row := map[string]any{"auth_index": e.AuthIndex, "nickname": acc.Nickname, "ok": errRun == nil, "msg": msg}
		if errRun != nil {
			row["error"] = shared.Truncate(errRun.Error(), 160)
		} else {
			internal.Info.Invalidate(acc)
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
	switch {
	case st.State == "idle" && !st.DailyLimitReached:
		dspec, _ := c.GrowthTravelDepartSpec(acc, 4)
		if _, derr := internal.GrowthDo(dspec); derr != nil {
			return "", derr
		}
		return "猫猫可旅行，已自动出发", nil
	case st.State == "arrived" && st.RecordID != 0:
		cspec, _ := c.GrowthTravelClaimSpec(acc, st.RecordID)
		cdata, cerr := internal.GrowthDo(cspec)
		if cerr != nil {
			return "", cerr
		}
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
			internal.AddWelfareGrantDeduped(acc, float64(got), "travel:"+strconv.FormatInt(st.RecordID, 10))
		}
		return fmt.Sprintf("猫猫回来，已自动领奖 +%d", got), nil
	default:
		return "猫猫旅行无需操作", nil
	}
}

// (travelCache removed: it was write-only — the auto loop polls live travel
// status directly and never read it, so it was both dead and an unbounded map.)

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
	for _, e := range files {
		if req.AuthIndex != "" && req.AuthIndex != "all" && e.AuthIndex != req.AuthIndex {
			continue
		}
		acc, aerr := internal.AccountFromEntry(e)
		if aerr != nil || acc == nil || acc.Provider != core.ProviderWBCN {
			continue
		}
		msg, errRun := runAutoStreakLottery(acc)
		row := map[string]any{"auth_index": e.AuthIndex, "nickname": acc.Nickname, "ok": errRun == nil, "msg": msg}
		if errRun != nil {
			row["error"] = shared.Truncate(errRun.Error(), 160)
		} else {
			internal.Info.Invalidate(acc)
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
	for _, e := range files {
		if req.AuthIndex != "" && req.AuthIndex != "all" && e.AuthIndex != req.AuthIndex {
			continue
		}
		if e.Disabled {
			continue
		}
		acc, aerr := internal.AccountFromEntry(e)
		if aerr != nil || acc == nil {
			continue
		}
		if wantRegion != "" && internal.ProviderRegion(acc.Provider) != wantRegion {
			continue
		}
		// Skip if already lit today (idempotent batch — re-clicking the button
		// shouldn't re-fire the report).
		if dv := internal.ActivityView(acc, e.AuthIndex); dv != nil {
			if lit, _ := dv["lit"].(bool); lit {
				already++
				results = append(results, map[string]any{"auth_index": e.AuthIndex, "nickname": acc.Nickname, "status": "already"})
				continue
			}
		}
		// CN: report-only. Intl: one cheap chat + report (its daily-activity flow).
		var errRun error
		switch acc.Provider {
		case core.ProviderWBCN:
			errRun = reportActivity(acc)
		case core.ProviderWBIntl:
			errRun = intlDailyActivity(acc, e.AuthIndex)
		default:
			continue
		}
		row := map[string]any{"auth_index": e.AuthIndex, "nickname": acc.Nickname, "status": "ok"}
		if errRun != nil {
			row["status"] = "failed"
			row["error"] = shared.Truncate(errRun.Error(), 160)
			failed++
		} else {
			internal.Info.Invalidate(acc)
			reported++
		}
		results = append(results, row)
	}
	return internal.JSONResp(http.StatusOK, map[string]any{
		"ok": true, "reported": reported, "already": already, "failed": failed, "results": results,
	})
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

// intlDailyActivity runs the international "daily activity" flow: ONE lightweight
// chat on the lowest-multiplier model (so it costs the least credits), then a
// chat_request_send report to www.workbuddy.ai/v2/report to light the growth
// streak — the same continuous-login logic as CN, different host. The report is
// the thing that actually grants the daily credits; the chat is the activity
// evidence the report attests to.
func intlDailyActivity(acc *core.Account, authIndex string) error {
	if acc == nil {
		return fmt.Errorf("nil account")
	}
	ctx, cancel := internal.ReqCtx()
	defer cancel()
	c := core.Dispatch(core.ProviderWBIntl)

	// Pick the cheapest model from the live catalogue. If the catalogue is
	// unavailable, fall back to the report-only path (still lights the streak
	// when the server accepts it).
	models, merr := internal.Info.GetModels(ctx, acc)
	model := ""
	if merr == nil && len(models) > 0 {
		model = internal.PickCheapestModel(models)
	}

	var chatErr error
	if model != "" {
		chatBody := []byte(`{"messages":[{"role":"user","content":"Hi"}],"max_tokens":10,"reasoning_effort":"none"}`)
		acc.Models = models
		spec, serr := c.SpecChat(acc, chatBody, model, false)
		if serr != nil {
			chatErr = serr
		} else {
			if spec.Timeout <= 0 || spec.Timeout < 60*time.Second {
				spec.Timeout = 60 * time.Second
			}
			// Read the response fully; a non-2xx still lets us attempt the report
			// (the report is the thing that grants credits).
			if _, status, derr := internal.Eng.Do(ctx, *spec); derr != nil {
				chatErr = derr
			} else if status >= 400 {
				chatErr = fmt.Errorf("daily chat http %d", status)
			}
		}
	}

	// Report the activity — this is what the server credits for the streak.
	ci := wb_intl.Core{}
	rspec, rerr := ci.ReportActivitySpec(acc)
	if rerr != nil {
		if chatErr != nil {
			return fmt.Errorf("chat: %v; report: %v", chatErr, rerr)
		}
		return rerr
	}
	raw, derr := internal.GrowthDoRaw(rspec)
	if derr != nil {
		return fmt.Errorf("report: %v", derr)
	}
	// The intl /v2/report answers {"code":0,"msg":"OK"}. A 200 with code!=0 means
	// the server silently dropped the event (e.g. missing userId / risk control),
	// which must NOT be reported as success — otherwise the panel claims the daily
	// activity ran when no credit was granted.
	var env struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}
	if json.Unmarshal(raw, &env) == nil && env.Code != 0 {
		return fmt.Errorf("report rejected: code=%d %s", env.Code, shared.Truncate(env.Msg, 120))
	}
	// Report succeeded → record today in the credential so the panel's daily
	// block shows lit/streak immediately (server keeps no history for intl).
	internal.RecordActivity(authIndex)
	// A chat error before this is not fatal to the daily credit (the report
	// already lit the streak).
	return nil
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
