package activity

// autoclaim.go: per-account automatic claim schedules + global cat auto-travel,
// with a background scheduler tick. Ported from V2 autoclaim.go / travel_auto.go.
// Persisted in a sidecar *.dat under the host auth dir.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_cn"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

const pluginStateFileName = "workbuddy-plugin-state.dat"

const (
	defaultAutoClaimIntervalSeconds = 1
	maxAutoClaimIntervalSeconds     = 300
)

type autoClaimConfig struct {
	Enabled         bool     `json:"enabled"`
	Time            string   `json:"time"`
	Actions         []string `json:"actions,omitempty"`
	IntervalSeconds int      `json:"interval_seconds,omitempty"`
	ClaimOnly       bool     `json:"claim_only,omitempty"`
	LastRunDate     string   `json:"last_run_date,omitempty"`
	LastRunAt       string   `json:"last_run_at,omitempty"`
	LastResult      string   `json:"last_result,omitempty"`
	// FailCount / RetryAfter let a failed scheduled run retry later the same
	// day instead of being stamped as "done today". Without them a single
	// transient failure (expired token, upstream 5xx) silenced the account
	// until the next calendar day.
	FailCount  int    `json:"fail_count,omitempty"`
	RetryAfter string `json:"retry_after,omitempty"`
}

// maxAutoClaimRetries bounds same-day retries after a failed scheduled run.
// Backoff doubles per attempt: 15m, 30m, 60m, then give up until tomorrow.
const (
	maxAutoClaimRetries = 3
	autoClaimRetryBase  = 15 * time.Minute
)

func autoClaimRetryDelay(fails int) time.Duration {
	if fails <= 0 {
		return autoClaimRetryBase
	}
	d := autoClaimRetryBase << uint(fails-1)
	if d > autoClaimRetryBase*4 {
		d = autoClaimRetryBase * 4
	}
	return d
}

type autoTravelState struct {
	Enabled bool `json:"enabled"`
}

type pluginStateFile struct {
	AutoClaim  map[string]autoClaimConfig `json:"auto_claim,omitempty"`
	AutoTravel *autoTravelState           `json:"auto_travel,omitempty"`
}

var (
	pluginStateMu  sync.Mutex
	autoClaimRunMu sync.Mutex
	schedOnce      sync.Once
	// schedStop is closed by StopSchedulers to halt all background tickers when
	// the host unloads/reloads the plugin (otherwise they keep hitting upstream
	// and re-binding the 8788 callback port).
	schedStop     = make(chan struct{})
	schedStopOnce sync.Once
)

func pluginStatePath() string {
	return shared.ResolveStorePath(hostauth.AuthDir(), pluginStateFileName)
}

func loadPluginState() *pluginStateFile {
	st := &pluginStateFile{AutoClaim: map[string]autoClaimConfig{}}
	shared.LoadJSONFile(pluginStatePath(), st)
	if st.AutoClaim == nil {
		st.AutoClaim = map[string]autoClaimConfig{}
	}
	return st
}

func savePluginState(st *pluginStateFile) error { return shared.SaveJSONFile(pluginStatePath(), st) }

func updatePluginState(mutate func(*pluginStateFile) error) error {
	pluginStateMu.Lock()
	defer pluginStateMu.Unlock()
	st := loadPluginState()
	if err := mutate(st); err != nil {
		return err
	}
	return savePluginState(st)
}

func normalizeAutoClaimTime(v string) (string, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return "09:00", nil
	}
	p, err := time.Parse("15:04", v)
	if err != nil {
		return "", fmt.Errorf("invalid time %q, want HH:MM", v)
	}
	return p.Format("15:04"), nil
}

func normalizeAutoClaimInterval(v int) (int, error) {
	if v <= 0 {
		return defaultAutoClaimIntervalSeconds, nil
	}
	if v > maxAutoClaimIntervalSeconds {
		return 0, fmt.Errorf("interval_seconds must be between 1 and %d", maxAutoClaimIntervalSeconds)
	}
	return v, nil
}

func defaultAutoActions(prov core.Provider) []string {
	switch prov {
	case core.ProviderWBCN:
		return []string{"checkin", "growth_tasks", "travel", "streak_lottery", "buddy_open"}
	case core.ProviderCodeArts:
		// CodeArts supports daily check-in (delivery→claim) but has no WB growth
		// center; "daily_bonus" targets a WB-only billing endpoint so it would be
		// a no-op for CA. Default CA to its real action.
		return []string{"checkin"}
	default:
		// Intl WorkBuddy has no check-in but DOES have the daily-activity
		// programme: run one low-cost chat + report chat_request_send to
		// www.workbuddy.ai/v2/report (same streak logic as CN, different host).
		// That is the "daily_bonus" action.
		return []string{"daily_bonus"}
	}
}

// schedNowCST returns `now` converted to the CST zone the scheduler reasons in,
// so the configured HH:MM and the "today" date key are always interpreted in the
// same zone as LastRunDate (written via shared.TodayCST). Without this, a host on
// a non-CST timezone would fire at the wrong local time and mis-dedupe the day.
func schedNowCST(now time.Time) time.Time { return now.In(shared.CSTLoc) }

func nextRunFor(cfg autoClaimConfig, now time.Time) string {
	if !cfg.Enabled {
		return ""
	}
	p, err := time.Parse("15:04", cfg.Time)
	if err != nil {
		return ""
	}
	now = schedNowCST(now)
	next := time.Date(now.Year(), now.Month(), now.Day(), p.Hour(), p.Minute(), 0, 0, shared.CSTLoc)
	if !next.After(now) {
		if cfg.LastRunDate != now.Format("2006-01-02") {
			return "即将执行"
		}
		next = next.AddDate(0, 0, 1)
	}
	return next.Format(time.RFC3339)
}

func autoClaimView(authIndex string, cfg autoClaimConfig, configured bool) map[string]any {
	if cfg.Time == "" {
		cfg.Time = "09:00"
	}
	interval := cfg.IntervalSeconds
	if interval <= 0 {
		interval = defaultAutoClaimIntervalSeconds
	}
	return map[string]any{
		"auth_index": authIndex, "enabled": cfg.Enabled, "time": cfg.Time,
		"actions": cfg.Actions, "interval_seconds": interval, "claim_only": cfg.ClaimOnly,
		"next_run_at": nextRunFor(cfg, time.Now()), "last_run_at": cfg.LastRunAt, "last_result": cfg.LastResult,
		// configured lets the UI distinguish "never set" from "reset to default",
		// so it stops painting every unconfigured row as a 09:00 schedule.
		"configured": configured,
	}
}

// HandleAutoClaimGet implements GET /plugins/growth/auto-claim: {items:[...]}.
func HandleAutoClaimGet() internal.ManagementResponse {
	st := loadPluginState()
	files, err := hostauth.ListAuthFiles()
	if err != nil {
		return internal.JSONResp(http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error(), "items": []any{}})
	}
	items := make([]map[string]any, 0, len(files))
	for _, e := range files {
		if strings.TrimSpace(e.AuthIndex) == "" {
			continue
		}
		cfg, ok := st.AutoClaim[e.AuthIndex]
		if !ok {
			cfg = autoClaimConfig{Enabled: false, Time: "09:00"}
		}
		v := autoClaimView(e.AuthIndex, cfg, ok)
		v["name"] = e.Name
		v["label"] = e.Label
		items = append(items, v)
	}
	return internal.JSONResp(http.StatusOK, map[string]any{"ok": true, "items": items})
}

// HandleAutoClaimSet implements POST /plugins/growth/auto-claim.
func HandleAutoClaimSet(body []byte) internal.ManagementResponse {
	var req struct {
		AuthIndex       string   `json:"auth_index"`
		Enabled         *bool    `json:"enabled"`
		Time            string   `json:"time"`
		Actions         []string `json:"actions"`
		IntervalSeconds *int     `json:"interval_seconds"`
		ClaimOnly       *bool    `json:"claim_only"`
		RunNow          bool     `json:"run_now"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return internal.JSONResp(http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
	}
	authIndex := strings.TrimSpace(req.AuthIndex)
	if authIndex == "" || authIndex == "all" {
		return internal.JSONResp(http.StatusBadRequest, map[string]any{"ok": false, "error": "auth_index is required"})
	}
	var cfg autoClaimConfig
	var setErr error
	if err := updatePluginState(func(st *pluginStateFile) error {
		cfg = st.AutoClaim[authIndex]
		wasEnabled := cfg.Enabled
		oldTime := cfg.Time
		if req.Enabled != nil {
			cfg.Enabled = *req.Enabled
		}
		timeChanged := false
		if strings.TrimSpace(req.Time) != "" {
			n, e := normalizeAutoClaimTime(req.Time)
			if e != nil {
				return e
			}
			if n != oldTime {
				timeChanged = true
			}
			cfg.Time = n
		}
		if cfg.Time == "" {
			cfg.Time = "09:00"
		}
		if req.Actions != nil {
			cfg.Actions = append([]string(nil), req.Actions...)
		}
		if req.IntervalSeconds != nil {
			n, e := normalizeAutoClaimInterval(*req.IntervalSeconds)
			if e != nil {
				return e
			}
			cfg.IntervalSeconds = n
		}
		if cfg.IntervalSeconds <= 0 {
			cfg.IntervalSeconds = defaultAutoClaimIntervalSeconds
		}
		if req.ClaimOnly != nil {
			cfg.ClaimOnly = *req.ClaimOnly
		}
			if timeChanged || (cfg.Enabled && !wasEnabled) {
				cfg.LastRunDate = ""
				cfg.FailCount = 0
				cfg.RetryAfter = ""
			}
		st.AutoClaim[authIndex] = cfg
		return nil
	}); err != nil {
		setErr = err
	}
	if setErr != nil {
		return internal.JSONResp(http.StatusBadRequest, map[string]any{"ok": false, "error": setErr.Error()})
	}
	out := map[string]any{"ok": true, "item": autoClaimView(authIndex, cfg, true)}
	if req.RunNow {
		e, _, err := internal.FindAccountEntry(authIndex)
		acc, aerr := internal.AccountFromEntry(e)
		if err != nil || aerr != nil || acc == nil {
			out["run_error"] = "account not found"
		} else if !autoClaimRunMu.TryLock() {
			out["run_error"] = "已有自动领取任务正在执行，请稍后再试"
		} else {
			out["run_triggered"] = true
			out["run_result"] = "已触发，后台执行中"
			go func(authIndex string, acc *core.Account, cfg autoClaimConfig) {
				defer autoClaimRunMu.Unlock()
				result, errRun := runAutoClaimForAccount(acc, authIndex, cfg)
				stampAutoClaimResult(authIndex, result, errRun, time.Now())
				internal.Info.Invalidate(acc)
				invalidateGrowthCache(authIndex)
			}(authIndex, acc, cfg)
		}
	}
	return internal.JSONResp(http.StatusOK, out)
}

// runAutoClaimForAccount executes the configured action chain for one account.
func runAutoClaimForAccount(acc *core.Account, authIndex string, cfg autoClaimConfig) (string, error) {
	if acc == nil {
		return "", fmt.Errorf("nil account")
	}
	region := internal.ProviderRegion(acc.Provider)
	actions := cfg.Actions
	if len(actions) == 0 {
		actions = defaultAutoActions(acc.Provider)
	}
	interval := time.Duration(cfg.IntervalSeconds) * time.Second
	if interval <= 0 {
		interval = time.Duration(defaultAutoClaimIntervalSeconds) * time.Second
	}
	var parts []string
	var firstErr error
	executed := 0
	for _, action := range actions {
		key := strings.ToLower(strings.TrimSpace(action))
		// daily_bonus = daily chat-activity report, valid for BOTH realms (CN
		// reports to codebuddy.cn, intl to www.workbuddy.ai). Everything else
		// (checkin/growth/travel/streak/buddy) targets CN or CodeArts only.
		if key == "daily_bonus" && region != "cn" && region != "intl" {
			continue
		}
		if key != "daily_bonus" && region != "cn" && region != "codearts" {
			continue
		}
		if executed > 0 && interval > 0 {
			time.Sleep(interval)
		}
		executed++
		switch key {
		case "checkin":
			if acc.Provider != core.ProviderWBCN && acc.Provider != core.ProviderCodeArts {
				continue
			}
			r := checkinOne(acc, authIndex)
			if ok, _ := r["ok"].(bool); !ok {
				if firstErr == nil {
					firstErr = fmt.Errorf("%v", r["message"])
				}
				parts = append(parts, "签到失败")
			} else {
				parts = append(parts, "签到成功")
			}
		case "growth_tasks":
			if acc.Provider != core.ProviderWBCN {
				continue
			}
			credit, logs, err := runGrowthTaskAutomation(acc, true)
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				parts = append(parts, "任务执行失败")
			} else if len(logs) > 0 {
				parts = append(parts, fmt.Sprintf("成长任务 +%d [%s]", credit, strings.Join(logs, "；")))
			} else {
				parts = append(parts, fmt.Sprintf("成长任务 +%d", credit))
			}
		case "travel":
			if acc.Provider != core.ProviderWBCN {
				continue
			}
			if msg, err := runAutoTravel(acc, authIndex); err != nil {
				if firstErr == nil {
					firstErr = err
				}
				parts = append(parts, "猫猫旅行失败")
			} else {
				parts = append(parts, msg)
			}
		case "streak_lottery":
			if acc.Provider != core.ProviderWBCN {
				continue
			}
			if msg, err := runAutoStreakLottery(acc); err != nil {
				if firstErr == nil {
					firstErr = err
				}
				parts = append(parts, "连登抽奖失败")
			} else {
				parts = append(parts, msg)
			}
		case "buddy_open":
			if acc.Provider != core.ProviderWBCN {
				continue
			}
			if msg, err := autoOpenBuddy(acc); err != nil {
				if firstErr == nil {
					firstErr = err
				}
				parts = append(parts, "盲盒开启失败")
			} else {
				parts = append(parts, msg)
			}
		case "daily_bonus":
			// CN: report-only (daily chat is a separate growth action). Intl: the
			// daily-activity programme is "one cheap chat + report" (no check-in).
			var berr error
			if acc.Provider == core.ProviderWBIntl {
				berr = intlDailyActivity(acc, authIndex)
			} else {
				berr = reportActivity(acc)
			}
			if berr != nil {
				if firstErr == nil {
					firstErr = berr
				}
				parts = append(parts, "每日活跃上报失败")
			} else {
				parts = append(parts, "每日活跃上报成功")
			}
		}
	}
	internal.Info.Invalidate(acc)
	if len(parts) == 0 {
		parts = append(parts, "无可执行动作")
	}
	return strings.Join(parts, "；"), firstErr
}

// autoOpenBuddy opens the buddy box up to affordable quota.
func autoOpenBuddy(acc *core.Account) (string, error) {
	affordable, _, maxOpen, err := fetchBuddyQuota(acc)
	if err != nil {
		return "", err
	}
	if affordable <= 0 {
		return "能量不足，跳过盲盒", nil
	}
	count := affordable
	if maxOpen > 0 && count > maxOpen {
		count = maxOpen
	}
	spec, _ := wb_cn.Core{}.GrowthBuddyOpenSpec(acc, count)
	if _, oerr := internal.GrowthDo(spec); oerr != nil {
		return "", oerr
	}
	return fmt.Sprintf("开启盲盒 %d 个", count), nil
}

// stampAutoClaimResult records the outcome of one auto-claim run. A failed
// run is NOT stamped as done-today until maxAutoClaimRetries is exhausted;
// instead a retry backoff is stored so the next tick can try again.
func stampAutoClaimResult(authIndex, result string, errRun error, now time.Time) {
	_ = updatePluginState(func(st *pluginStateFile) error {
		u := st.AutoClaim[authIndex]
		u.LastRunAt = now.Format(time.RFC3339)
		if errRun == nil {
			u.LastRunDate = shared.TodayCST()
			u.FailCount = 0
			u.RetryAfter = ""
			u.LastResult = result
		} else {
			u.LastResult = "失败: " + shared.Truncate(errRun.Error(), 160)
			u.FailCount++
			if u.FailCount >= maxAutoClaimRetries {
				u.LastRunDate = shared.TodayCST()
				u.RetryAfter = ""
			} else {
				u.RetryAfter = now.Add(autoClaimRetryDelay(u.FailCount)).Format(time.RFC3339)
			}
		}
		st.AutoClaim[authIndex] = u
		return nil
	})
}

// --- scheduler -------------------------------------------------------------

func StartSchedulers() {
	schedOnce.Do(func() {
		// STS refresher on its OWN goroutine. Sharing the auto-claim loop meant a
		// panic in claim/travel killed token renewal too, and the panel kept 401ing
		// until the process was restarted. Independent goroutine + recover keeps the
		// renewal lane alive.
		go func() {
			defer func() {
				if r := recover(); r != nil {
					shared.Log("error", "sts refresh ticker panic", map[string]any{"panic": fmt.Sprintf("%v", r)})
				}
			}()
			select {
			case <-schedStop:
				return
			case <-time.After(5 * time.Second): // let host auth-list load first
			}
			runSTSRefreshTick(time.Now())
			ticker := time.NewTicker(30 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-schedStop:
					return
				case now := <-ticker.C:
					runSTSRefreshTick(now)
				}
			}
		}()
		// Auto-claim lane. No longer carries the STS refresher.
		go func() {
			select {
			case <-schedStop:
				return
			case <-time.After(5 * time.Second): // let host auth-list load first
			}
			ticker := time.NewTicker(30 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-schedStop:
					return
				case now := <-ticker.C:
					runAutoClaimTick(now)
				}
			}
		}()
		// Fast activity tick (15s), backend-only: refresh every enabled WB-CN
		// account's cat-travel state (and auto depart/claim) so "arrived →
		// reward" is picked up promptly even with no browser open. Travel is a
		// single cheap request per account; this does NOT depend on the UI.
		go func() {
			select {
			case <-schedStop:
				return
			case <-time.After(4 * time.Second):
			}
			at := time.NewTicker(15 * time.Second)
			defer at.Stop()
			for {
				select {
				case <-schedStop:
					return
				case now := <-at.C:
					runTravelAutoTick(now)
				}
			}
		}()
		// Backend "global refresh" cadence (2.5s — the same beat high-frequency
		// accounts refresh on). Independent of the UI and of the scheduling toggle:
		// it touches every account's credits, so an IDLE account is re-fetched at
		// the first tick AFTER one of its packages expires (see infoengine idle
		// logic), even when no browser is open.
		go func() {
			select {
			case <-schedStop:
				return
			case <-time.After(3 * time.Second):
			}
			gt := time.NewTicker(2500 * time.Millisecond)
			defer gt.Stop()
			for {
				select {
				case <-schedStop:
					return
				case <-gt.C:
					internal.RunGlobalCreditTick()
				}
			}
		}()
	})
}

// StopSchedulers halts every background ticker started by StartSchedulers. Safe
// to call multiple times; called from cliproxyPluginShutdown.
func StopSchedulers() {
	schedStopOnce.Do(func() { close(schedStop) })
}

// STS background refresh pacing. A SUCCESS buys stsMinRotateGap; a FAILURE backs
// off 2/4/8/16/30min. Stamping the throttle BEFORE the attempt (the old bug) let
// one transient failure silence the account for 25 minutes.
const (
	stsMinRotateGap = 20 * time.Minute
	stsRetryBase    = 2 * time.Minute
	stsRetryMax     = 30 * time.Minute
)

var (
	stsRefreshMu     sync.Mutex
	stsRefreshNext   = map[string]time.Time{} // earliest next attempt
	stsRefreshFailed = map[string]int{}       // consecutive failure count
)

// runSTSRefreshTick pre-warms short-lived access tokens (CodeArts STS ~2h) in
// the BACKGROUND so the request path never pays a synchronous refresh cost. Only
// tokens already in their lead window are touched; refresh is persisted
// (refresh_token is single-use, must be written back) and serialized by the
// shared per-auth lock.
func runSTSRefreshTick(now time.Time) {
	files, err := hostauth.ListAuthFiles()
	if err != nil {
		return
	}
	// Prune pacing entries for accounts that no longer exist (bounded, no stale
	// growth — V3 #23).
	live := make(map[string]struct{}, len(files))
	for _, e := range files {
		live[e.AuthIndex] = struct{}{}
	}
	stsRefreshMu.Lock()
	for k := range stsRefreshNext {
		if _, ok := live[k]; !ok {
			delete(stsRefreshNext, k)
			delete(stsRefreshFailed, k)
		}
	}
	stsRefreshMu.Unlock()
	for _, e := range files {
		if e.Disabled {
			continue
		}
		acc, aerr := internal.AccountFromEntry(e)
		if aerr != nil || acc == nil {
			continue
		}
		prov := core.Dispatch(acc.Provider)
		rc, ok := prov.(core.RefreshableCredential)
		if !ok || !rc.ExpiresSoon(acc) {
			continue
		}
		stsRefreshMu.Lock()
		next := stsRefreshNext[e.AuthIndex]
		if !next.IsZero() && now.Before(next) {
			stsRefreshMu.Unlock()
			continue
		}
		stsRefreshMu.Unlock()

		fresh := internal.RefreshCredentialLocked(prov, e.AuthIndex, acc)

		stsRefreshMu.Lock()
		if fresh == nil {
			stsRefreshFailed[e.AuthIndex]++
			fails := stsRefreshFailed[e.AuthIndex]
			if fails > 4 {
				fails = 4
			}
			d := stsRetryBase << uint(fails-1)
			if d > stsRetryMax {
				d = stsRetryMax
			}
			stsRefreshNext[e.AuthIndex] = now.Add(d)
		} else {
			delete(stsRefreshFailed, e.AuthIndex)
			stsRefreshNext[e.AuthIndex] = now.Add(stsMinRotateGap)
			internal.Info.Invalidate(acc)
		}
		stsRefreshMu.Unlock()
	}
}

func runAutoClaimTick(now time.Time) {
	if !autoClaimRunMu.TryLock() {
		return
	}
	defer autoClaimRunMu.Unlock()
	snapshot := loadPluginState()
	if len(snapshot.AutoClaim) == 0 {
		return
	}
	files, err := hostauth.ListAuthFiles()
	if err != nil {
		return
	}
	byIndex := map[string]hostauth.HostAuthEntry{}
	for _, f := range files {
		byIndex[f.AuthIndex] = f
	}
	// Reason in CST (matching LastRunDate written via shared.TodayCST), so the
	// HH:MM schedule and the "already ran today" key agree on a non-CST host.
	nowCST := schedNowCST(now)
	today := nowCST.Format("2006-01-02")
	for authIndex, cfg := range snapshot.AutoClaim {
		if !cfg.Enabled {
			continue
		}
		f, ok := byIndex[authIndex]
		if !ok || f.Disabled {
			continue
		}
		p, err := time.Parse("15:04", cfg.Time)
		if err != nil {
			continue
		}
		if cfg.LastRunDate == today {
			continue
		}
		if cfg.RetryAfter != "" {
			if ra, perr := time.Parse(time.RFC3339, cfg.RetryAfter); perr == nil && now.Before(ra) {
				continue
			}
		}
		due := time.Date(nowCST.Year(), nowCST.Month(), nowCST.Day(), p.Hour(), p.Minute(), 0, 0, shared.CSTLoc)
		if nowCST.Before(due) {
			continue
		}
		e, _, aerr := internal.FindAccountEntry(authIndex)
		acc, perr := internal.AccountFromEntry(e)
		if aerr != nil || perr != nil || acc == nil {
			continue
		}
		result, errRun := runAutoClaimForAccount(acc, authIndex, cfg)
		stampAutoClaimResult(authIndex, result, errRun, now)
		invalidateGrowthCache(authIndex)
	}
}

// runTravelAutoTick refreshes every enabled WB-CN account's cat-travel state
// and, when auto-travel is on, acts on it (idle→depart / arrived→claim).
//
// The STATE REFRESH is unconditional: the panel's countdown reads from
// travelStateCache, so it must stay warm even when auto-travel is off and even
// when no browser is open. Only the ACTIONS are gated by the config.
func runTravelAutoTick(now time.Time) {
	st := loadPluginState()
	actOnIt := st.AutoTravel != nil && st.AutoTravel.Enabled
	// Poll every enabled WB-CN account's live travel status directly — do NOT
	// rely on travelCache, which is only populated when the growth panel happens
	// to be open. Otherwise an "arrived → reward waiting" cat would never be
	// claimed while the UI is closed (cache goes stale and is skipped).
	files, err := hostauth.ListAuthFiles()
	if err != nil {
		return
	}
	// Front-end hand-off applies to ACTIONS only. If the operator is on the
	// "All" view (manual batch), don't act; if a specific account is focused,
	// skip acting on that one (the front end drives it). State refresh still
	// runs for everyone so the countdown never goes stale.
	focus := internal.UIFocusAccount()
	skipActions := focus == internal.UIFocusAll
	for _, e := range files {
		if e.Disabled {
			continue
		}
		acc, aerr := internal.AccountFromEntry(e)
		if aerr != nil || acc == nil || acc.Provider != core.ProviderWBCN {
			continue
		}
		focused := focus != "" && focus != internal.UIFocusAll && e.AuthIndex == focus

		if !actOnIt || skipActions || focused {
			// State-only refresh: keeps the cached countdown authoritative
			// without touching the cat.
			refreshTravelState(acc, e.AuthIndex)
			continue
		}
		// Runs idle→depart / arrived→claim for this account and updates the cache.
		_, _ = runAutoTravel(acc, e.AuthIndex)
	}
}
