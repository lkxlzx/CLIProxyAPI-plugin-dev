package activity

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sync"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// All producers hold autoClaimAccountLock for the whole read/execute/write
// sequence. Progress writes merge into the current config, not the old snapshot.
type actionProgress struct {
	authIndex, runID, day string
	states                map[string]string
	attempts              map[string]int
}

func newActionProgress(authIndex, runID, day string, cfg autoClaimConfig) *actionProgress {
	p := &actionProgress{authIndex: authIndex, runID: runID, day: day, states: map[string]string{}, attempts: map[string]int{}}
	if cfg.ProgressDate == day {
		maps.Copy(p.states, cfg.ActionProgress)
		maps.Copy(p.attempts, cfg.ActionAttempts)
	}
	return p
}

var errStaleRun = errors.New("auto-claim run superseded")

func (p *actionProgress) save(key, state string) error {
	if key != "" {
		p.states[key] = state
	}
	return updatePluginState(func(st *pluginStateFile) error {
		u, exists := st.AutoClaim[p.authIndex]
		if u.ProgressDate > p.day || (p.runID != "" && (u.RunID != p.runID || u.RunState != "running")) {
			return errStaleRun
		}
		if !exists {
			u.ProgressOnly = true
		}
		u.ProgressDate = p.day
		u.ActionProgress = maps.Clone(p.states)
		u.ActionAttempts = maps.Clone(p.attempts)
		st.AutoClaim[p.authIndex] = u
		return nil
	})
}

func uncertain(state string) bool { return state == "unknown" || state == "in_progress" }

// Persist intent before each call and confirmation before advancing. If a
// post-call write fails, the durable in_progress marker blocks blind replay.
func (p *actionProgress) daily(ctx context.Context, chat func() (bool, error), report func() error) (string, error) {
	const action, chatKey, reportKey = "daily_bonus", "daily_bonus:chat", "daily_bonus:report"
	for _, k := range []string{action, chatKey, reportKey} {
		if uncertain(p.states[k]) {
			return "unknown", fmt.Errorf("%s 结果未知，待核对", k)
		}
	}
	// Older sidecars only recorded success for the overall action.
	if p.states[action] == "succeeded" || (p.states[chatKey] == "succeeded" && p.states[reportKey] == "succeeded") {
		return "already", nil
	}
	for _, key := range []string{chatKey, reportKey} {
		if p.states[key] == "succeeded" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return "failed", err
		}
		if err := p.save(key, "in_progress"); err != nil {
			return "failed", fmt.Errorf("%s 进度保存失败: %w", key, err)
		}
		var unknown bool
		var err error
		if key == chatKey {
			unknown, err = chat()
		} else {
			err = report()
			unknown = isAmbiguousActionErr(err)
		}
		state := "succeeded"
		if unknown {
			state = "unknown"
			if err == nil {
				err = errors.New("结果未知，待核对")
			}
		} else if err != nil {
			state = "failed"
		}
		p.states[key] = state
		if state != "succeeded" || key == reportKey {
			p.states[action] = state
		}
		if saveErr := p.save("", ""); saveErr != nil {
			return "unknown", fmt.Errorf("%s 结果保存失败，待核对: %w", key, saveErr)
		}
		if err != nil {
			return state, fmt.Errorf("%s: %w", key, err)
		}
	}
	return "ok", nil
}

func (p *actionProgress) runDaily(ctx context.Context, acc *core.Account) (string, error) {
	// Report-only retries also need fresh credentials. Cache the refresh for
	// this attempt so the report uses exactly the account that sent the chat.
	fresh := sync.OnceValue(func() *core.Account {
		return internal.EnsureFreshCredential(core.Dispatch(acc.Provider), acc, p.authIndex)
	})
	return p.daily(ctx, func() (bool, error) { return cnDailyActivityChatOutcome(ctx, fresh()) }, func() error { return reportActivity(ctx, fresh()) })
}

func manualDailyActivity(acc *core.Account, authIndex string) (string, error) {
	if acc == nil || acc.Provider != core.ProviderWBCN || authIndex == "" {
		return "failed", errors.New("CN account required")
	}
	lock := autoClaimAccountLock(authIndex)
	if !lock.TryLock() {
		return "failed", errors.New("该账号已有任务正在执行，请稍后再试")
	}
	defer lock.Unlock()
	st, err := pluginStateSnapshot()
	if err != nil {
		return "failed", fmt.Errorf("读取每日活跃进度失败: %w", err)
	}
	p := newActionProgress(authIndex, "", shared.TodayCST(), st.AutoClaim[authIndex])
	return p.runDaily(context.Background(), acc)
}
