package activity

// autoclaim.go: per-account automatic claim schedules + global cat auto-travel,
// with a background scheduler tick. Ported from V2 autoclaim.go / travel_auto.go.
// Persisted in a sidecar *.dat under the host auth dir.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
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
	ProgressOnly    bool     `json:"progress_only,omitempty"`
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
	activeAutoRuns        = map[string]string{} // auth index → run ID, guarded by pluginStateMu
	autoClaimLocksMu      sync.Mutex
	autoClaimAccountLocks = map[string]*sync.Mutex{}
)

func pluginStatePath() string {
	return shared.ResolveStorePath(hostauth.AuthDir(), pluginStateFileName)
}

var (
	pluginStateOverride *pluginStateFile
	pluginStateSaveErr  error
)

func pluginStateSnapshot() (*pluginStateFile, error) {
	pluginStateMu.Lock()
	defer pluginStateMu.Unlock()
	return readPluginState()
}

func loadPluginState() *pluginStateFile {
	st, err := pluginStateSnapshot()
	if err != nil {
		shared.Log("warn", "activity state unavailable", map[string]any{"error": err.Error()})
		return &pluginStateFile{AutoClaim: map[string]autoClaimConfig{}}
	}
	return st
}

// A failed read is not an empty store. Never overwrite unreadable progress
// with a new intent marker: the missing data could include a paid chat.
func readPluginState() (*pluginStateFile, error) {
	if pluginStateOverride != nil {
		st := *pluginStateOverride
		st.AutoClaim = maps.Clone(st.AutoClaim)
		if st.AutoTravel != nil {
			travel := *st.AutoTravel
			st.AutoTravel = &travel
		}
		return &st, nil
	}
	st := &pluginStateFile{}
	raw, err := os.ReadFile(pluginStatePath())
	if err == nil {
		if err = json.Unmarshal(raw, st); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if st.AutoClaim == nil {
		st.AutoClaim = map[string]autoClaimConfig{}
	}
	return st, nil
}

func updatePluginState(mutate func(*pluginStateFile) error) error {
	pluginStateMu.Lock()
	defer pluginStateMu.Unlock()
	return updatePluginStateLocked(mutate)
}

func updatePluginStateLocked(mutate func(*pluginStateFile) error) error {
	st, err := readPluginState()
	if err != nil {
		return err
	}
	if err = mutate(st); err != nil {
		return err
	}
	if pluginStateSaveErr != nil {
		return pluginStateSaveErr
	}
	if pluginStateOverride != nil {
		pluginStateOverride = st
		return nil
	}
	return shared.SaveJSONFile(pluginStatePath(), st)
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

// A crash or a failed final write can leave a durable running marker without
// a worker. Check ownership under pluginStateMu while capturing the marker so
// a run that just finished cannot be mistaken for an abandoned one.
func autoClaimForViewLocked(idx string, cfg autoClaimConfig) autoClaimConfig {
	if cfg.RunState == "running" && (cfg.RunID == "" || activeAutoRuns[idx] != cfg.RunID) {
		cfg.RunState = "unknown"
	}
	return cfg
}

func autoClaimViewSnapshot() (*pluginStateFile, error) {
	pluginStateMu.Lock()
	defer pluginStateMu.Unlock()
	st, err := readPluginState()
	if err != nil {
		return nil, err
	}
	for idx, cfg := range st.AutoClaim {
		st.AutoClaim[idx] = autoClaimForViewLocked(idx, cfg)
	}
	return st, nil
}

// HandleAutoClaimGet implements GET /plugins/growth/auto-claim: {items:[...]}.
func HandleAutoClaimGet() internal.ManagementResponse {
	st, err := autoClaimViewSnapshot()
	if err != nil {
		return internal.JSONResp(http.StatusInternalServerError, map[string]any{"ok": false, "error": "读取自动领取配置失败"})
	}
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
		v := autoClaimView(e.AuthIndex, cfg, ok && !cfg.ProgressOnly)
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
	// Older clients include unhydrated form defaults in immediate runs. A run
	// may update progress, but only an explicit settings save changes the plan.
	if req.RunNow {
		return runAutoClaimNow(authIndex)
	}
	var cfg autoClaimConfig
	if err := updatePluginState(func(st *pluginStateFile) error {
		cfg = st.AutoClaim[authIndex]
		cfg.ProgressOnly = false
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
		cfg = autoClaimForViewLocked(authIndex, cfg)
		return nil
	}); err != nil {
		return internal.JSONResp(http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
	}
	return internal.JSONResp(http.StatusOK, map[string]any{"ok": true, "item": autoClaimView(authIndex, cfg, true)})
}

func runAutoClaimNow(authIndex string) internal.ManagementResponse {
	out := map[string]any{"ok": true}
	_, acc, err := internal.FindAccountEntry(authIndex)
	if err != nil || acc == nil {
		out["run_error"] = "account not found"
	} else if lock := autoClaimAccountLock(authIndex); !lock.TryLock() {
		out["run_error"] = "该账号已有自动领取任务正在执行，请稍后再试"
	} else {
		started := time.Now()
		run, err := beginAutoRun(authIndex, started, false)
		if err != nil {
			lock.Unlock()
			out["run_error"] = err.Error()
		} else if !workers.launch(func(ctx context.Context) {
			defer lock.Unlock()
			executeAutoRun(ctx, authIndex, acc, run, started)
		}) {
			finishAutoRun(authIndex, run.RunID, "", context.Canceled, started)
			lock.Unlock()
			out["run_error"] = "activity workers stopped"
		} else {
			out["run_triggered"] = true
			out["run_result"] = "已触发，后台执行中"
			out["run_id"], out["run_state"] = run.RunID, run.RunState
			out["item"] = autoClaimView(authIndex, run, !run.ProgressOnly)
		}
	}
	return internal.JSONResp(http.StatusOK, out)
}

func persistActionProgress(authIndex, businessDay string, progress map[string]string, attempts map[string]int) error {
	p := &actionProgress{authIndex: authIndex, day: businessDay, states: progress, attempts: attempts}
	return p.save("", "")
}

func autoDue(cfg autoClaimConfig, now time.Time) bool {
	now = schedNowCST(now)
	today := now.Format(time.DateOnly)
	if !cfg.Enabled || cfg.LastRunDate == today {
		return false
	}
	p, err := time.Parse("15:04", cfg.Time)
	if err != nil || now.Hour()*60+now.Minute() < p.Hour()*60+p.Minute() {
		return false
	}
	if cfg.LastAttemptDate == "" || cfg.LastAttemptDate == today {
		if retry, err := time.Parse(time.RFC3339, cfg.RetryAfter); err == nil && now.Before(retry) {
			return false
		}
	}
	return true
}

var errNotDue = errors.New("auto-claim no longer due")

// Recheck under the account lock and in the same write as the new identity.
func beginAutoRun(authIndex string, now time.Time, scheduled bool) (autoClaimConfig, error) {
	pluginStateMu.Lock()
	defer pluginStateMu.Unlock()
	var cfg autoClaimConfig
	err := updatePluginStateLocked(func(st *pluginStateFile) error {
		var exists bool
		cfg, exists = st.AutoClaim[authIndex]
		if !exists {
			cfg.ProgressOnly = true
		}
		if scheduled && !autoDue(cfg, now) {
			return errNotDue
		}
		cfg.RunID = "auto-" + wb_cn.GrowthClientToken()
		cfg.RunState = "running"
		cfg.LastResult = ""
		cfg.LastRunAt = now.Format(time.RFC3339)
		st.AutoClaim[authIndex] = cfg
		return nil
	})
	if err == nil {
		activeAutoRuns[authIndex] = cfg.RunID
	}
	return cfg, err
}

func executeAutoRun(ctx context.Context, authIndex string, acc *core.Account, cfg autoClaimConfig, started time.Time) {
	var result string
	var err error
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("auto-claim panic: %v", r)
		}
		finishAutoRun(authIndex, cfg.RunID, result, err, started)
		invalidateGrowthCache(authIndex)
	}()
	result, err = runAutoActions(ctx, acc, authIndex, cfg, schedNowCST(started).Format(time.DateOnly))
}

func runAutoClaimForAccount(acc *core.Account, authIndex string, cfg autoClaimConfig) (string, error) {
	return runAutoActions(context.Background(), acc, authIndex, cfg, shared.TodayCST())
}

func runAutoActions(ctx context.Context, acc *core.Account, authIndex string, cfg autoClaimConfig, day string) (string, error) {
	if acc == nil {
		return "", errors.New("nil account")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	p := newActionProgress(authIndex, cfg.RunID, day, cfg)
	interval := time.Duration(max(1, cfg.IntervalSeconds)) * time.Second
	var parts []string
	var firstErr error
	executed, confirmed := 0, 0
	for _, action := range effectiveAutoActions(cfg, acc.Provider) {
		if ctx.Err() != nil {
			return strings.Join(parts, "；"), ctx.Err()
		}
		key := strings.ToLower(strings.TrimSpace(action))
		applicable := acc.Provider == core.ProviderWBCN
		switch key {
		case "checkin":
			applicable = applicable || acc.Provider == core.ProviderCodeArts || acc.Provider == core.ProviderWBIntl
		case "growth_tasks", "travel", "streak_lottery", "buddy_open", "daily_bonus":
		default:
			applicable = false
		}
		if !applicable {
			parts = append(parts, "不适用于当前账号:"+key)
			// An unrecognized action must never erase a sub-step or uncertain marker.
			if strings.Contains(key, ":") || uncertain(p.states[key]) || p.states[key] == "succeeded" {
				continue
			}
			if err := p.save(key, "skipped"); err != nil {
				return strings.Join(parts, "；"), err
			}
			continue
		}
		if uncertain(p.states[key]) || (key == "daily_bonus" && (uncertain(p.states["daily_bonus:chat"]) || uncertain(p.states["daily_bonus:report"]))) {
			parts = append(parts, "待核对未知:"+key)
			if firstErr == nil {
				firstErr = fmt.Errorf("%s 结果未知，待核对", key)
			}
			continue
		}
		if p.states[key] == "succeeded" {
			parts = append(parts, "已跳过已完成:"+key)
			confirmed++
			continue
		}
		if p.attempts[key] >= maxActionAttemptsPerDay {
			parts = append(parts, "今日重试已达上限:"+key)
			if firstErr == nil {
				firstErr = fmt.Errorf("今日重试已达上限:%s", key)
			}
			continue
		}
		if executed > 0 && !waitActivity(ctx, interval) {
			return strings.Join(parts, "；"), ctx.Err()
		}
		p.attempts[key]++
		var msg string
		var err error
		if key == "daily_bonus" {
			var status string
			status, err = p.runDaily(ctx, acc)
			msg = "每日活跃成功"
			if status == "already" {
				msg = "每日活跃已完成"
			}
			if err != nil {
				msg = err.Error()
				// A failed post-call write must not be overwritten by another action.
				if status == "unknown" || uncertain(p.states["daily_bonus:chat"]) || uncertain(p.states["daily_bonus:report"]) {
					return strings.Join(append(parts, msg), "；"), err
				}
			}
		} else {
			if err = p.save(key, "in_progress"); err != nil {
				return strings.Join(parts, "；"), fmt.Errorf("progress persist failed: %w", err)
			}
			// Manual RunNow may target disabled credentials skipped by the STS ticker.
			if key != "checkin" {
				acc = internal.EnsureFreshCredential(core.Dispatch(acc.Provider), acc, authIndex)
			}
			msg, err = runAutoAction(ctx, acc, authIndex, key)
			state := "succeeded"
			if err != nil {
				state = "failed"
				if isAmbiguousActionErr(err) {
					state = "unknown"
					msg += "，结果未知，待核对"
				}
			}
			if saveErr := p.save(key, state); saveErr != nil {
				return strings.Join(append(parts, msg), "；"), fmt.Errorf("%s 结果保存失败: %w", key, saveErr)
			}
		}
		parts = append(parts, msg)
		executed++
		if err == nil {
			confirmed++
		} else if firstErr == nil {
			firstErr = err
		}
	}
	internal.Info.Invalidate(acc)
	if confirmed == 0 && firstErr == nil {
		firstErr = fmt.Errorf("no applicable actions for %s", acc.Provider)
	}
	return strings.Join(parts, "；"), firstErr
}

func runAutoAction(ctx context.Context, acc *core.Account, authIndex, key string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	switch key {
	case "checkin":
		r := checkinOne(ctx, acc, authIndex)
		status := shared.Str(r["status"])
		if status == "no_activity" {
			return "签到无活动", nil
		}
		if r["ok"] != true || status == "partial" {
			return "签到失败", errors.New(firstNonEmptyStr(shared.Str(r["error"]), shared.Str(r["message"]), "签到失败"))
		}
		if status == "already" || r["already"] == true {
			return "签到已签", nil
		}
		return "签到成功", nil
	case "growth_tasks":
		credit, logs, err := runGrowthTaskAutomation(ctx, acc, true)
		msg := fmt.Sprintf("成长任务 +%d", credit)
		if len(logs) > 0 {
			msg += " [" + strings.Join(logs, "；") + "]"
		}
		return msg, err
	case "travel":
		return runAutoTravel(ctx, acc, authIndex)
	case "streak_lottery":
		return runAutoStreakLottery(ctx, acc)
	case "buddy_open":
		return autoOpenBuddy(ctx, acc)
	}
	return "", fmt.Errorf("unknown action: %s", key)
}

// isAmbiguousActionErr reports whether an action error is a transport timeout
// or cancellation where the request may have reached upstream. Such outcomes
// are marked unknown and never auto-retried.
func isAmbiguousActionErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errActivityTransport) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "timeout") || strings.Contains(msg, "deadline exceeded") ||
		strings.Contains(msg, "context canceled") || strings.Contains(msg, "canceled") ||
		strings.Contains(msg, "eof") || strings.Contains(msg, "connection reset") ||
		strings.Contains(msg, "http 5") || strings.Contains(msg, "http 408")
}

// autoOpenBuddy opens the buddy box up to affordable quota.
func autoOpenBuddy(ctx context.Context, acc *core.Account) (string, error) {
	affordable, _, maxOpen, err := fetchBuddyQuota(ctx, acc)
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
	if _, oerr := growthDo(ctx, spec); oerr != nil {
		return "", oerr
	}
	return fmt.Sprintf("开启盲盒 %d 个", count), nil
}

// stampAutoClaimResult records the outcome of one auto-claim run. A failed
// run is NOT stamped as done-today until maxAutoClaimRetries is exhausted;
// instead a retry backoff is stored so the next tick can try again.
func stampAutoClaimResult(authIndex, result string, errRun error, now time.Time) {
	finishAutoRun(authIndex, "", result, errRun, now)
}

func finishAutoRun(authIndex, runID, result string, errRun error, now time.Time) {
	if err := persistAutoRunResult(authIndex, runID, result, errRun, now); err != nil && !errors.Is(err, errStaleRun) {
		shared.Log("warn", "auto-claim result persist failed", map[string]any{
			"auth_index": authIndex, "error": err.Error(),
		})
	}
}

func persistAutoRunResult(authIndex, runID, result string, errRun error, now time.Time) error {
	pluginStateMu.Lock()
	defer pluginStateMu.Unlock()
	if activeAutoRuns[authIndex] == runID {
		delete(activeAutoRuns, authIndex)
	}
	return updatePluginStateLocked(func(st *pluginStateFile) error {
		u := st.AutoClaim[authIndex]
		if u.RunID != runID || (runID != "" && u.RunState != "running") {
			return errStaleRun
		}
		day := now.In(shared.CSTLoc).Format("2006-01-02")
		// A new business day starts with a clean retry counter; the previous
		// day's progress stays in the file for reconciliation but is not
		// inherited by the new day's action chain.
		if u.LastAttemptDate != "" && u.LastAttemptDate != day {
			u.FailCount = 0
			u.RetryAfter = ""
		}
		if u.LastAttemptDate == "" && u.LastRunDate != "" && u.LastRunDate != day {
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
			u.RunState = "failed"
			if u.ProgressDate == day {
				for _, state := range u.ActionProgress {
					if state == "succeeded" {
						u.RunState = "partial"
						break
					}
				}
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
	})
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
// shared per-auth lock. Accounts serving traffic are additionally rotated by the
// event-driven request-hit refresh (internal.refreshCredentialOnHit); this tick
// is the fallback for accounts with no traffic.
func runSTSRefreshTick(ctx context.Context, now time.Time) {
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
		if ctx.Err() != nil {
			return
		}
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

func runAutoClaimTick(ctx context.Context, now time.Time) {
	snapshot := loadPluginState()
	if len(snapshot.AutoClaim) == 0 {
		return
	}
	files, err := hostauth.ListAuthFiles()
	if err != nil {
		return
	}
	for _, f := range files {
		if ctx.Err() != nil {
			return
		}
		idx := f.AuthIndex
		if f.Disabled || !autoDue(snapshot.AutoClaim[idx], now) {
			continue
		}
		lock := autoClaimAccountLock(idx)
		if !lock.TryLock() {
			continue
		}
		func() {
			defer lock.Unlock()
			acc, err := internal.AccountFromEntry(f)
			if err != nil || acc == nil || ctx.Err() != nil {
				return
			}
			cfg, err := beginAutoRun(idx, now, true)
			if err != nil {
				if !errors.Is(err, errNotDue) {
					shared.Log("warn", "auto-claim start failed", map[string]any{"auth_index": idx, "error": err.Error()})
				}
				return
			}
			executeAutoRun(ctx, idx, acc, cfg, now)
		}()
	}
}

// runTravelAutoTick refreshes every enabled WB-CN account's cat-travel state
// and, when auto-travel is on, acts on it (idle→depart / arrived→claim).
//
// The STATE REFRESH is unconditional: the panel's countdown reads from
// travelStateCache, so it must stay warm even when auto-travel is off and even
// when no browser is open. Only the ACTIONS are gated by the config.
func runTravelAutoTick(ctx context.Context, now time.Time) {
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
	// Browsing the activity panel is read-only. Only a concurrent travel
	// operation on the same account can prevent an automatic action.
	for _, e := range files {
		if ctx.Err() != nil {
			return
		}
		if e.Disabled {
			continue
		}
		acc, aerr := internal.AccountFromEntry(e)
		if aerr != nil || acc == nil || acc.Provider != core.ProviderWBCN {
			continue
		}
		if !actOnIt {
			// State-only refresh: keeps the cached countdown authoritative
			// without touching the cat.
			refreshTravelState(ctx, acc, e.AuthIndex)
			continue
		}
		// Runs idle→depart / arrived→claim for this account and updates the cache.
		_, _ = runAutoTravel(ctx, acc, e.AuthIndex)
	}
}
