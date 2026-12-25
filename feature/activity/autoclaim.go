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
	// RunID identifies the current or last run so the UI can distinguish a new
	// terminal state from an old placeholder.
	RunID    string `json:"run_id,omitempty"`
	RunState string `json:"run_state,omitempty"`
	// ActionProgress stores the last confirmed action/sub-step state for the CST
	// business day, keyed by action name. It prevents a retry after a later
	// action fails from replaying a conversation or reward action that already
	// succeeded.
	ActionProgress map[string]string `json:"action_progress,omitempty"`
	ProgressDate   string            `json:"progress_date,omitempty"`
	// ActionAttempts records the number of attempts for an action on the
	// current business day, so a retry can back off instead of re-sending a
	// side-effecting request in a tight loop.
	ActionAttempts map[string]int `json:"action_attempts,omitempty"`
	// FailCount / RetryAfter let a failed scheduled run retry later the same
	// day instead of being stamped as "done today". Without them a single
	// transient failure (expired token, upstream 5xx) silenced the account
	// until the next calendar day.
	FailCount  int    `json:"fail_count,omitempty"`
	RetryAfter string `json:"retry_after,omitempty"`
	// LastAttemptDate is the CST business day of the last run attempt (success
	// or failure). A new day resets FailCount/RetryAfter without waiting for a
	// success or max-retry close.
	LastAttemptDate string `json:"last_attempt_date,omitempty"`
	// ConfigVersion versions the action-list semantics. Version 0 means the
	// record predates explicit versioning; migration is read-only and only
	// changes defaults when the stored action list matches a known historical
	// default (so a user's custom list is never overwritten).
	ConfigVersion int `json:"config_version,omitempty"`
	// ActionsSource records whether the action list came from an explicit user
	// save ("user") or was inherited from a legacy default ("legacy").
	ActionsSource string `json:"actions_source,omitempty"`
}

// currentAutoClaimConfigVersion is bumped whenever the default action list or
// its semantics change. Migration only maps records that provably match a
// previous default.
const currentAutoClaimConfigVersion = 2

// maxAutoClaimRetries bounds same-day retries after a failed scheduled run.
// Backoff doubles per attempt: 15m, 30m, 60m, then give up until tomorrow.
const (
	maxAutoClaimRetries = 3
	autoClaimRetryBase  = 15 * time.Minute
	// maxActionAttemptsPerDay bounds same-day retries of a single failed action
	// (e.g. a permanently failing task) so the scheduler does not hammer it.
	maxActionAttemptsPerDay = 3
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
	pluginStateMu         sync.Mutex
	autoClaimRunMu        sync.Mutex
	autoClaimLocksMu      sync.Mutex
	autoClaimAccountLocks = map[string]*sync.Mutex{}
	schedOnce             sync.Once
	// schedStop is closed by StopSchedulers to halt all background tickers when
	// the host unloads/reloads the plugin (otherwise they keep hitting upstream
	// and re-binding the 8788 callback port).
	schedStop     = make(chan struct{})
	schedStopOnce sync.Once
)

func pluginStatePath() string {
	return shared.ResolveStorePath(hostauth.AuthDir(), pluginStateFileName)
}

var (
	pluginStateOverride *pluginStateFile
	pluginStateSaveErr  error
	pluginStateMuHeld   bool
)

func loadPluginState() *pluginStateFile {
	if pluginStateOverride != nil {
		return pluginStateOverride
	}
	st := &pluginStateFile{AutoClaim: map[string]autoClaimConfig{}}
	shared.LoadJSONFile(pluginStatePath(), st)
	if st.AutoClaim == nil {
		st.AutoClaim = map[string]autoClaimConfig{}
	}
	return st
}

func savePluginState(st *pluginStateFile) error {
	if pluginStateSaveErr != nil {
		return pluginStateSaveErr
	}
	if pluginStateOverride != nil {
		return nil
	}
	return shared.SaveJSONFile(pluginStatePath(), st)
}

func updatePluginState(mutate func(*pluginStateFile) error) error {
	pluginStateMu.Lock()
	defer pluginStateMu.Unlock()
	st := loadPluginState()
	if err := mutate(st); err != nil {
		return err
	}
	if err := savePluginState(st); err != nil {
		// Persist failure must be visible to the caller; the in-memory override
		// still keeps the progress marker so the process cannot silently replay.
		if pluginStateOverride != nil {
			pluginStateOverride = st
		}
		return err
	}
	if pluginStateOverride != nil {
		pluginStateOverride = st
	}
	return nil
}

// autoClaimAccountLock returns the per-account run mutex. Different accounts
// can run concurrently; the same account serialises manual and scheduled runs.
func autoClaimAccountLock(authIndex string) *sync.Mutex {
	autoClaimLocksMu.Lock()
	defer autoClaimLocksMu.Unlock()
	lk := autoClaimAccountLocks[authIndex]
	if lk == nil {
		lk = &sync.Mutex{}
		autoClaimAccountLocks[authIndex] = lk
	}
	return lk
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
		return []string{"checkin", "daily_bonus", "growth_tasks", "travel", "streak_lottery", "buddy_open"}
	case core.ProviderCodeArts:
		// CodeArts supports daily check-in (delivery→claim) but has no WB growth
		// center; "daily_bonus" targets a WB-only billing endpoint so it would be
		// a no-op for CA. Default CA to its real action.
		return []string{"checkin"}
	default:
		// Intl WorkBuddy now has the same daily check-in as CN (verified by the
		// 2026-12-23 capture); it replaces the old daily-activity report.
		return []string{"checkin"}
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
	// Migration warning: a legacy CN list that predates daily_bonus is kept
	// verbatim (never silently upgraded because it consumes a paid chat) but
	// surfaced so the operator can opt in explicitly.
	migrationWarning := ""
	if cfg.ActionsSource == "legacy" {
		hasDaily := false
		for _, a := range cfg.Actions {
			if strings.EqualFold(strings.TrimSpace(a), "daily_bonus") {
				hasDaily = true
				break
			}
		}
		if !hasDaily {
			migrationWarning = "旧默认动作列表缺少每日活跃；不会自动新增（会产生一次模型调用），如需启用请手动勾选"
		}
	}
	return map[string]any{
		"auth_index": authIndex, "enabled": cfg.Enabled, "time": cfg.Time,
		"migration_warning": migrationWarning,
		"actions":           cfg.Actions, "interval_seconds": interval, "claim_only": cfg.ClaimOnly,
		"last_attempt_date": cfg.LastAttemptDate,
		"next_run_at":       nextRunFor(cfg, time.Now()), "last_run_at": cfg.LastRunAt, "last_result": cfg.LastResult,
		"run_id": cfg.RunID, "run_state": cfg.RunState,
		"config_version": cfg.ConfigVersion, "actions_source": cfg.ActionsSource,
		"progress_date": cfg.ProgressDate,
		// configured lets the UI distinguish "never set" from "reset to default",
		// so it stops painting every unconfigured row as a 09:00 schedule.
		"configured": configured,
	}
}

// legacyAutoActions lists historical default action sets per provider. A stored
// list is only migrated when it matches one of these verbatim (order and
// contents), so a user-customized list is never rewritten.
func legacyAutoActions(prov core.Provider) [][]string {
	switch prov {
	case core.ProviderWBCN:
		return [][]string{
			{"checkin", "growth_tasks", "travel", "streak_lottery", "buddy_open"},
			{"checkin", "daily_bonus", "growth_tasks", "travel", "streak_lottery", "buddy_open"},
		}
	case core.ProviderCodeArts, core.ProviderWBIntl:
		return [][]string{{"checkin"}}
	}
	return nil
}

func actionsEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if strings.TrimSpace(a[i]) != strings.TrimSpace(b[i]) {
			return false
		}
	}
	return true
}

// effectiveAutoActions resolves the action chain for a stored config. A legacy
// record whose list matches a known historical default is migrated to the
// current default in memory; a custom list is preserved untouched. An empty
// list means "use provider default" only for records never explicitly saved.
// A CN legacy default that predates daily_bonus is NOT upgraded to the current
// default automatically because daily_bonus consumes a paid model request;
// the caller must opt in explicitly.
func effectiveAutoActions(cfg autoClaimConfig, prov core.Provider) []string {
	if cfg.ConfigVersion >= currentAutoClaimConfigVersion {
		if len(cfg.Actions) > 0 {
			return append([]string(nil), cfg.Actions...)
		}
		return defaultAutoActions(prov)
	}
	if len(cfg.Actions) == 0 {
		return defaultAutoActions(prov)
	}
	if cfg.ActionsSource != "user" {
		for _, legacy := range legacyAutoActions(prov) {
			if actionsEqual(cfg.Actions, legacy) {
				// Never silently add a consuming action to an existing list.
				if prov == core.ProviderWBCN && len(cfg.Actions) == len(legacyAutoActions(prov)[0]) {
					return append([]string(nil), cfg.Actions...)
				}
				return defaultAutoActions(prov)
			}
		}
	}
	return append([]string(nil), cfg.Actions...)
}

// migrateAutoClaimConfig upgrades a stored record in memory to the current
// config version. It is pure (no persistence) and idempotent.
func migrateAutoClaimConfig(cfg autoClaimConfig, prov core.Provider) autoClaimConfig {
	if cfg.ConfigVersion >= currentAutoClaimConfigVersion {
		return cfg
	}
	if len(cfg.Actions) == 0 {
		cfg.Actions = defaultAutoActions(prov)
		cfg.ActionsSource = "legacy"
		cfg.ConfigVersion = currentAutoClaimConfigVersion
		return cfg
	}
	if cfg.ActionsSource != "user" {
		for i, legacy := range legacyAutoActions(prov) {
			if actionsEqual(cfg.Actions, legacy) {
				cfg.ActionsSource = "legacy"
				// The pre-daily_bonus CN default is preserved verbatim and left
				// at its old version so the UI keeps surfacing the migration
				// warning (never silently add a consuming chat action).
				if prov == core.ProviderWBCN && i == 0 {
					return cfg
				}
				cfg.ConfigVersion = currentAutoClaimConfigVersion
				return cfg
			}
		}
	}
	cfg.ConfigVersion = currentAutoClaimConfigVersion
	return cfg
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
		if acc, aerr := internal.AccountFromEntry(e); aerr == nil && acc != nil {
			cfg = migrateAutoClaimConfig(cfg, acc.Provider)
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
			cfg.ActionsSource = "user"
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
		if cfg.ConfigVersion < currentAutoClaimConfigVersion {
			cfg.ConfigVersion = currentAutoClaimConfigVersion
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
		} else if !autoClaimAccountLock(authIndex).TryLock() {
			out["run_error"] = "该账号已有自动领取任务正在执行，请稍后再试"
		} else {
			out["run_triggered"] = true
			out["run_result"] = "已触发，后台执行中"
			runID := fmt.Sprintf("auto-%d", time.Now().UnixNano())
			out["run_id"] = runID
			out["run_state"] = "running"
			cfg.RunID = runID
			cfg.RunState = "running"
			_ = updatePluginState(func(st *pluginStateFile) error {
				u := st.AutoClaim[authIndex]
				u.RunID = runID
				u.RunState = "running"
				st.AutoClaim[authIndex] = u
				return nil
			})
			go func(authIndex string, acc *core.Account, cfg autoClaimConfig) {
				defer autoClaimAccountLock(authIndex).Unlock()
				result, errRun := runAutoClaimForAccount(acc, authIndex, cfg)
				stampAutoClaimResult(authIndex, result, errRun, time.Now())
				internal.Info.Invalidate(acc)
				invalidateGrowthCache(authIndex)
			}(authIndex, acc, cfg)
		}
	}
	return internal.JSONResp(http.StatusOK, out)
}

// persistActionProgress writes the per-action progress for the CST business
// day. It returns an error so the caller can refuse to start a side-effecting
// action when the progress cannot be durably recorded.
func persistActionProgress(authIndex, businessDay string, progress map[string]string, attempts map[string]int) error {
	return updatePluginState(func(st *pluginStateFile) error {
		u := st.AutoClaim[authIndex]
		u.ProgressDate = businessDay
		u.ActionProgress = make(map[string]string, len(progress))
		for k, v := range progress {
			u.ActionProgress[k] = v
		}
		if len(attempts) > 0 {
			u.ActionAttempts = make(map[string]int, len(attempts))
			for k, v := range attempts {
				u.ActionAttempts[k] = v
			}
		} else {
			u.ActionAttempts = nil
		}
		st.AutoClaim[authIndex] = u
		return nil
	})
}

// runAutoClaimForAccount executes the configured action chain for one account.
func runAutoClaimForAccount(acc *core.Account, authIndex string, cfg autoClaimConfig) (string, error) {
	if acc == nil {
		return "", fmt.Errorf("nil account")
	}
	// Manual RunNow may target a disabled account whose token the background
	// ticker never refreshes; pre-refresh before running the action chain.
	if fresh := internal.EnsureFreshCredential(core.Dispatch(acc.Provider), acc, authIndex); fresh != nil {
		acc = fresh
	}
	region := internal.ProviderRegion(acc.Provider)
	actions := effectiveAutoActions(cfg, acc.Provider)
	interval := time.Duration(cfg.IntervalSeconds) * time.Second
	if interval <= 0 {
		interval = time.Duration(defaultAutoClaimIntervalSeconds) * time.Second
	}
	var parts []string
	var firstErr error
	executed := 0
	ranActions := 0
	businessDay := shared.NowCST().Format("2006-01-02")
	// Actions are persisted with progress per CST business day so a retry after
	// one action fails does not replay actions that already succeeded.
	progress := map[string]string{}
	attempts := map[string]int{}
	if cfg.ProgressDate == businessDay {
		for k, v := range cfg.ActionProgress {
			progress[k] = v
		}
		for k, v := range cfg.ActionAttempts {
			attempts[k] = v
		}
	}
	saveProgress := func(action, state string) error {
		progress[action] = state
		return persistActionProgress(authIndex, businessDay, progress, attempts)
	}
	// persistFailure tracks a post-action write failure: the outcome is unknown
	// to durable storage, so the action must not be replayed automatically.
	persistFailure := false
	if err := updatePluginState(func(st *pluginStateFile) error {
		u := st.AutoClaim[authIndex]
		if u.RunID == "" {
			u.RunID = cfg.RunID
		}
		if u.RunState == "" {
			u.RunState = "running"
		}
		st.AutoClaim[authIndex] = u
		return nil
	}); err != nil {
		return "", fmt.Errorf("persist run state: %w", err)
	}
	for _, action := range actions {
		key := strings.ToLower(strings.TrimSpace(action))
		// daily_bonus = CN daily chat-activity report. Intl now uses check-in,
		// which is handled by the "checkin" action below.
		if key == "daily_bonus" && region != "cn" {
			progress[key] = "skipped"
			parts = append(parts, "每日活跃不适用于当前区域")
			continue
		}
		if key != "daily_bonus" && region != "cn" && region != "intl" && region != "codearts" {
			continue
		}
		if progress[key] == "succeeded" {
			parts = append(parts, "已跳过已完成:"+key)
			continue
		}
		if progress[key] == "in_progress" || progress[key] == "unknown" {
			parts = append(parts, "待核对未知:"+key)
			continue
		}
		// Pre-write an in-progress marker before any side-effecting call. If the
		// process dies or the call times out, the marker remains and the next
		// run refuses to replay the action until it is reconciled.
		if err := saveProgress(key, "in_progress"); err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("progress persist failed: %w", err)
			}
			parts = append(parts, "进度持久化失败，已停止:"+key)
			break
		}
		// Per-action same-day retry cap: a repeatedly failing action must not
		// be re-sent indefinitely in tight loops. Successful/unknown actions are
		// handled by progress above; failed actions stop after maxActionAttempts.
		if attempts[key] >= maxActionAttemptsPerDay {
			parts = append(parts, "今日重试已达上限:"+key)
			progress[key] = "failed"
			continue
		}
		attempts[key]++
		_ = persistActionProgress(authIndex, businessDay, progress, attempts)
		if executed > 0 && interval > 0 {
			time.Sleep(interval)
		}
		executed++
		ranActions++
		actionOK := true
		actionUnknown := false
		switch key {
		case "checkin":
			if acc.Provider != core.ProviderWBCN && acc.Provider != core.ProviderWBIntl && acc.Provider != core.ProviderCodeArts {
				parts = append(parts, "签到不适用于当前账号")
				progress[key] = "skipped"
				continue
			}
			r := checkinOne(acc, authIndex)
			ok, _ := r["ok"].(bool)
			status := shared.Str(r["status"])
			if !ok && status != "no_activity" {
				msg := fmt.Sprintf("%v", r["message"])
				if firstErr == nil {
					firstErr = fmt.Errorf("%s", msg)
				}
				if isAmbiguousActionErr(fmt.Errorf("%s", msg)) {
					parts = append(parts, "签到结果未知，待核对")
					actionOK = false
					actionUnknown = true
				} else {
					parts = append(parts, "签到失败")
					actionOK = false
				}
			} else if status == "no_activity" {
				parts = append(parts, "签到无活动")
			} else if status == "already" {
				parts = append(parts, "签到已签")
			} else {
				parts = append(parts, "签到成功")
			}
		case "growth_tasks":
			if acc.Provider != core.ProviderWBCN {
				parts = append(parts, "成长任务不适用于当前账号")
				progress[key] = "skipped"
				continue
			}
			credit, logs, err := runGrowthTaskAutomation(acc, true)
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				if isAmbiguousActionErr(err) {
					parts = append(parts, "任务执行结果未知，待核对")
					actionOK = false
					actionUnknown = true
				} else {
					parts = append(parts, "任务执行失败")
					actionOK = false
				}
			} else if len(logs) > 0 {
				parts = append(parts, fmt.Sprintf("成长任务 +%d [%s]", credit, strings.Join(logs, "；")))
			} else {
				parts = append(parts, fmt.Sprintf("成长任务 +%d", credit))
			}
		case "travel":
			if acc.Provider != core.ProviderWBCN {
				parts = append(parts, "猫猫旅行不适用于当前账号")
				progress[key] = "skipped"
				continue
			}
			if msg, err := runAutoTravel(acc, authIndex); err != nil {
				if firstErr == nil {
					firstErr = err
				}
				if isAmbiguousActionErr(err) {
					parts = append(parts, "猫猫旅行结果未知，待核对")
					actionOK = false
					actionUnknown = true
				} else {
					parts = append(parts, "猫猫旅行失败")
					actionOK = false
				}
			} else {
				parts = append(parts, msg)
			}
		case "streak_lottery":
			if acc.Provider != core.ProviderWBCN {
				parts = append(parts, "连登抽奖不适用于当前账号")
				progress[key] = "skipped"
				continue
			}
			if msg, err := runAutoStreakLottery(acc); err != nil {
				if firstErr == nil {
					firstErr = err
				}
				if isAmbiguousActionErr(err) {
					parts = append(parts, "连登抽奖结果未知，待核对")
					actionOK = false
					actionUnknown = true
				} else {
					parts = append(parts, "连登抽奖失败")
					actionOK = false
				}
			} else {
				parts = append(parts, msg)
			}
		case "buddy_open":
			if acc.Provider != core.ProviderWBCN {
				parts = append(parts, "盲盒不适用于当前账号")
				progress[key] = "skipped"
				continue
			}
			if msg, err := autoOpenBuddy(acc); err != nil {
				if firstErr == nil {
					firstErr = err
				}
				if isAmbiguousActionErr(err) {
					parts = append(parts, "盲盒开启结果未知，待核对")
					actionOK = false
					actionUnknown = true
				} else {
					parts = append(parts, "盲盒开启失败")
					actionOK = false
				}
			} else {
				parts = append(parts, msg)
			}
		case "daily_bonus":
			// CN: one real model request + report (the model request is what
			// the server counts as daily activity / consecutive login). The
			// conversation and the report are tracked as sub-steps so a failed
			// report never replays a successful conversation.
			if progress["daily_bonus:chat"] != "succeeded" {
				chatUnknown, cerr := cnDailyActivityChatOutcome(acc, authIndex)
				if cerr != nil {
					if firstErr == nil {
						firstErr = cerr
					}
					if chatUnknown {
						// The request may have reached upstream; do NOT auto-retry
						// the conversation. Leave an unknown marker for manual
						// reconciliation.
						progress[key] = "unknown"
						progress["daily_bonus:chat"] = "unknown"
						parts = append(parts, "每日活跃对话结果未知，待核对")
						actionOK = false
						actionUnknown = true
					} else {
						parts = append(parts, "每日活跃对话失败")
						actionOK = false
					}
				} else if serr := saveProgress("daily_bonus:chat", "succeeded"); serr != nil {
					if firstErr == nil {
						firstErr = serr
					}
					parts = append(parts, "每日活跃对话完成但进度保存失败")
					actionOK = false
				}
			}
			if actionOK && !actionUnknown {
				if rerr := reportActivity(acc); rerr != nil {
					if firstErr == nil {
						firstErr = rerr
					}
					parts = append(parts, "每日活跃上报失败")
					actionOK = false
				} else {
					parts = append(parts, "每日活跃成功")
				}
			}
		default:
			parts = append(parts, "未知动作:"+key)
			progress[key] = "skipped"
			continue
		}
		if actionUnknown {
			if serr := saveProgress(key, "unknown"); serr != nil {
				persistFailure = true
				if firstErr == nil {
					firstErr = serr
				}
				parts = append(parts, "结果未知且进度持久化失败:"+key)
			}
		} else if actionOK {
			if serr := saveProgress(key, "succeeded"); serr != nil {
				persistFailure = true
				if firstErr == nil {
					firstErr = serr
				}
				parts = append(parts, "执行成功但进度持久化失败:"+key)
			}
		} else {
			// A failed action may or may not have reached upstream. Keep a
			// failed marker so a retry is allowed, but preserve any sub-step
			// successes already recorded (e.g. daily_bonus:chat).
			if serr := saveProgress(key, "failed"); serr != nil {
				persistFailure = true
				if firstErr == nil {
					firstErr = serr
				}
				parts = append(parts, "失败结果持久化失败:"+key)
			}
		}
	}
	if persistFailure {
		// Refuse further automatic replay until the operator reconciles; the
		// in-memory marker remains in the override map when a store error was
		// injected.
		if len(parts) == 0 {
			parts = append(parts, "进度持久化异常")
		}
	} else if len(progress) > 0 {
		// Persist skipped/not-applicable classifications recorded during the
		// run so a later retry does not re-evaluate them as unexecuted.
		_ = persistActionProgress(authIndex, businessDay, progress, attempts)
	}
	if firstErr != nil && len(progress) > 0 {
		// Some actions may have completed before the failure. Surface that as
		// partial rather than a flat failed state so the UI can report it.
		anyOK := false
		for _, st := range progress {
			if st == "succeeded" {
				anyOK = true
				break
			}
		}
		if anyOK {
			_ = updatePluginState(func(st *pluginStateFile) error {
				u := st.AutoClaim[authIndex]
				u.RunState = "partial"
				st.AutoClaim[authIndex] = u
				return nil
			})
		}
	}
	internal.Info.Invalidate(acc)
	if len(parts) == 0 || ranActions == 0 {
		if len(parts) == 0 {
			parts = append(parts, "无可执行动作")
		}
		// Nothing ran: report a non-nil error so the run is not stamped as a
		// successful day and retried later if actions become applicable.
		if firstErr == nil {
			firstErr = fmt.Errorf("no applicable actions for %s", acc.Provider)
		}
	}
	return strings.Join(parts, "；"), firstErr
}

// isAmbiguousActionErr reports whether an action error is a transport timeout
// or cancellation where the request may have reached upstream. Such outcomes
// are marked unknown and never auto-retried.
func isAmbiguousActionErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "timeout") || strings.Contains(msg, "deadline exceeded") ||
		strings.Contains(msg, "context canceled") || strings.Contains(msg, "canceled") ||
		strings.Contains(msg, "eof") || strings.Contains(msg, "connection reset") ||
		strings.Contains(msg, "http 5")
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
	if err := updatePluginState(func(st *pluginStateFile) error {
		u := st.AutoClaim[authIndex]
		day := now.In(shared.CSTLoc).Format("2006-01-02")
		// A new business day starts with a clean retry counter; the previous
		// day's progress stays in the file for reconciliation but is not
		// inherited by the new day's action chain.
		if u.LastAttemptDate != "" && u.LastAttemptDate != day {
			u.FailCount = 0
			u.RetryAfter = ""
		}
		if u.LastRunDate != "" && u.LastRunDate != day {
			u.FailCount = 0
			u.RetryAfter = ""
		}
		u.LastAttemptDate = day
		u.LastRunAt = now.Format(time.RFC3339)
		if errRun == nil {
			u.LastRunDate = day
			u.FailCount = 0
			u.RetryAfter = ""
			u.LastResult = result
			u.RunState = "succeeded"
		} else {
			u.LastResult = "失败: " + shared.Truncate(errRun.Error(), 160)
			u.FailCount++
			if u.RunState != "partial" {
				u.RunState = "failed"
			}
			if u.FailCount >= maxAutoClaimRetries {
				u.LastRunDate = day
				u.RetryAfter = ""
			} else {
				u.RetryAfter = now.Add(autoClaimRetryDelay(u.FailCount)).Format(time.RFC3339)
			}
		}
		st.AutoClaim[authIndex] = u
		return nil
	}); err != nil {
		shared.Log("warn", "auto-claim result persist failed", map[string]any{
			"auth_index": authIndex, "error": err.Error(),
		})
	}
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
	// stsHeartbeatInterval: force-refresh each account's short-lived STS once an
	// hour even while it is still valid. The CodeArts STS lives ~2h; a 1h
	// heartbeat keeps a full hour of validity in reserve, so the token never
	// drifts into its expiry window and signed reads (model catalogue, test,
	// activity) never see a stale credential.
	stsHeartbeatInterval = time.Hour
)

var (
	stsRefreshMu     sync.Mutex
	stsRefreshNext   = map[string]time.Time{} // earliest next attempt
	stsRefreshFailed = map[string]int{}       // consecutive failure count
	stsHeartbeatAt   = map[string]time.Time{} // last successful STS rotation per auth
)

// runSTSRefreshTick keeps short-lived access tokens (CodeArts STS ~2h) valid in
// the BACKGROUND so the request path never pays a synchronous refresh cost.
// Two triggers:
//   - expiring: the token entered its lead window (ExpiresSoon)
//   - heartbeat: stsHeartbeatInterval (1h) elapsed since the last successful
//     rotation, so a valid token is still rotated before it can go stale
//
// Refresh is persisted (refresh_token is single-use, must be written back) and
// serialized by the shared per-auth lock.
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
			delete(stsHeartbeatAt, k)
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
		if !ok {
			continue
		}
		expiring := rc.ExpiresSoon(acc)
		// Hourly heartbeat: rotate on a fixed 1h cadence even while the token is
		// still valid. The first tick after startup only stamps the baseline; the
		// first forced heartbeat lands one interval later (or immediately if the
		// token is already expiring).
		stsRefreshMu.Lock()
		hb, seen := stsHeartbeatAt[e.AuthIndex]
		if !seen {
			stsHeartbeatAt[e.AuthIndex] = now
			hb = now
		}
		heartbeatDue := now.Sub(hb) >= stsHeartbeatInterval
		next := stsRefreshNext[e.AuthIndex]
		stsRefreshMu.Unlock()
		if !expiring && !heartbeatDue {
			continue
		}
		if !next.IsZero() && now.Before(next) {
			continue
		}

		// Heartbeat-only rotations must bypass the lead-window gate; expiring
		// tokens use the normal (idempotent) refresh path.
		var fresh *core.Account
		if heartbeatDue && !expiring {
			fresh = internal.ForceRefreshCredentialLocked(prov, e.AuthIndex, acc)
		} else {
			fresh = internal.RefreshCredentialLocked(prov, e.AuthIndex, acc)
		}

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
			stsHeartbeatAt[e.AuthIndex] = now
			internal.Info.Invalidate(acc)
		}
		stsRefreshMu.Unlock()
	}
}

func runAutoClaimTick(now time.Time) {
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
		lock := autoClaimAccountLock(authIndex)
		if !lock.TryLock() {
			continue // manual run in progress for this account
		}
		// Re-read the persisted config under the account lock: a manual run may
		// have just updated progress/run state while this tick held a snapshot.
		if latest, ok := loadPluginState().AutoClaim[authIndex]; ok {
			cfg = latest
		}
		result, errRun := runAutoClaimForAccount(acc, authIndex, cfg)
		stampAutoClaimResult(authIndex, result, errRun, now)
		invalidateGrowthCache(authIndex)
		lock.Unlock()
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
