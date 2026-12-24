package wb_cn

// travel.go: Buddy travel state machine. The countdown is entirely
// server-timed: every timestamp is a unix SECOND, and `server_now` is the
// server's own clock, so a broken local clock cannot make the buddy return
// early. Measured on 2026-12-08:
//
//	idle       depart_at=0 arrive_at=0            nothing to do
//	traveling  server_now < arrive_at             countdown = arrive_at - server_now
//	arrived    server_now >= arrive_at            claim is available
//
// arrive_at - depart_at == duration_hours * 3600 exactly (verified 1h and 3h),
// so the remaining time can be recomputed locally once server_now drifts stale.

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// Travel states as returned by the server.
const (
	TravelStateIdle      = "idle"
	TravelStateTraveling = "traveling"
	TravelStateArrived   = "arrived"
)

// TravelLocation is one destination from travel/config.
type TravelLocation struct {
	ID               int    `json:"id"`
	Code             string `json:"code"`
	Name             string `json:"name"`
	Description      string `json:"description"`
	CoverURL         string `json:"cover_url"`
	DurationHoursMin int    `json:"duration_hours_min"`
	DurationHoursMax int    `json:"duration_hours_max"`
	RewardCreditMin  int    `json:"reward_credit_min"`
	RewardCreditMax  int    `json:"reward_credit_max"`
	Sort             int    `json:"sort"`
}

// TravelLetter is the postcard the buddy sends on arrival.
type TravelLetter struct {
	ID        int    `json:"id"`
	Text      string `json:"text"`
	GuideText string `json:"guide_text"`
}

// TravelLocationState is the location block inside travel/status (null when idle).
type TravelLocationState struct {
	ID            int    `json:"id"`
	Code          string `json:"code"`
	Name          string `json:"name"`
	DurationHours int    `json:"duration_hours"`
	CoverURL      string `json:"cover_url"`
}

// TravelStatus is the raw travel/status payload.
type TravelStatus struct {
	State             string               `json:"state"`
	BuddyID           int64                `json:"buddy_id"`
	RecordID          int64                `json:"record_id"`
	Location          *TravelLocationState `json:"location"`
	DepartAt          int64                `json:"depart_at"`
	ArriveAt          int64                `json:"arrive_at"`
	ServerNow         int64                `json:"server_now"`
	Letter            *TravelLetter        `json:"letter"`
	UseDeeplink       string               `json:"use_deeplink"`
	DailyLimitReached bool                 `json:"daily_limit_reached"`
	DurationHours     int                  `json:"duration_hours"`
	RewardCredit      int                  `json:"reward_credit"`
}

// TravelView is the derived view the scheduler acts on.
type TravelView struct {
	State string `json:"state"`
	// CanDepart is true only when idle AND the daily limit has not been hit.
	CanDepart bool `json:"canDepart"`
	// CanClaim is true when the buddy has arrived and the reward is unclaimed.
	CanClaim bool `json:"canClaim"`
	// RemainingSeconds counts down to arrive_at; 0 once arrived/idle.
	RemainingSeconds int64 `json:"remainingSeconds"`
	// ServerOffsetSeconds = local_now - server_now. Use it to translate any
	// server timestamp into local time (clock skew + timezone are already
	// accounted for because both sides are unix seconds).
	ServerOffsetSeconds int64 `json:"serverOffsetSeconds"`
	// ArriveAtLocal is arrive_at converted with the measured offset; empty when
	// the buddy is not traveling.
	ArriveAtLocal string `json:"arriveAtLocal,omitempty"`
	// LocationName / RewardCredit are echoed for the panel.
	LocationName string `json:"locationName,omitempty"`
	RewardCredit int    `json:"rewardCredit,omitempty"`
	// DailyLimitReached blocks a new departure even when idle.
	DailyLimitReached bool `json:"dailyLimitReached"`
	// ReadyAt is the local time the claim becomes available (== ArriveAtLocal
	// while traveling; empty otherwise).
	ReadyAt string `json:"readyAt,omitempty"`
	// Letter is the postcard the buddy writes on arrival. Upstream sends the
	// full prose (with line breaks and a sign-off naming the destination), so
	// it is carried verbatim; nil while traveling/idle.
	Letter *TravelLetter `json:"letter,omitempty"`
}

// ParseTravelStatus decodes a travel/status body into TravelStatus.
//
// Accepts BOTH shapes, because callers reach it through different paths:
//   - the full {code,msg,data} envelope (direct HTTP response), and
//   - the already-unwrapped data object (internal.GrowthDo runs UnwrapGrowthData
//     first, so feature/activity passes the bare payload).
//
// Detecting on the presence of "state" is unambiguous: the envelope has no
// top-level "state", and the data object always does.
func ParseTravelStatus(raw []byte) (*TravelStatus, error) {
	out := &TravelStatus{}
	var probe struct {
		State json.RawMessage `json:"state"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return nil, fmt.Errorf("travel status not JSON: %w", err)
	}
	if len(probe.State) == 0 {
		// Envelope form — unwrap first.
		if err := growthData(raw, out, "travel status"); err != nil {
			return nil, err
		}
		return out, nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return nil, fmt.Errorf("travel status not JSON: %w", err)
	}
	return out, nil
}

// ParseTravelConfig decodes travel/config into its location list.
func ParseTravelConfig(raw []byte) ([]TravelLocation, error) {
	var d struct {
		Locations []TravelLocation `json:"locations"`
	}
	if err := growthData(raw, &d, "travel config"); err != nil {
		return nil, err
	}
	return d.Locations, nil
}

// DeriveTravelView turns a raw status into the scheduling view, measuring the
// clock offset from the caller's local "now" (unix seconds). Pass 0 to use the
// server clock directly.
func DeriveTravelView(st *TravelStatus, nowLocal int64) TravelView {
	var offset int64
	if nowLocal > 0 && st.ServerNow > 0 {
		offset = nowLocal - st.ServerNow
	}
	return DeriveTravelViewWithOffset(st, nowLocal, offset)
}

// DeriveTravelViewWithOffset is DeriveTravelView with a caller-supplied clock
// offset (local - server), so repeated polls keep a stable anchor: measure the
// offset once at response time, then advance nowLocal between polls without the
// offset chasing it.
//
// The countdown is: remaining = (arrive_at + offset) - nowLocal. With
// offset = 0 that degenerates to arrive_at - server_now, which is what the
// server itself reports.
func DeriveTravelViewWithOffset(st *TravelStatus, nowLocal, offset int64) TravelView {
	v := TravelView{
		State:               st.State,
		DailyLimitReached:   st.DailyLimitReached,
		RewardCredit:        st.RewardCredit,
		ServerOffsetSeconds: offset,
	}
	if st.Location != nil {
		v.LocationName = st.Location.Name
	}
	// The postcard is only meaningful once the buddy is back.
	if st.Letter != nil && st.State == TravelStateArrived {
		v.Letter = st.Letter
	}
	if nowLocal <= 0 {
		nowLocal = st.ServerNow + offset
	}

	switch st.State {
	case TravelStateTraveling:
		remaining := (st.ArriveAt + offset) - nowLocal
		ready := formatUnixLocal(st.ArriveAt+offset, st)
		v.ReadyAt = ready
		v.ArriveAtLocal = ready
		if remaining > 0 {
			v.RemainingSeconds = remaining
		} else {
			// Local countdown reached zero while the server still reports
			// traveling. Do NOT promote to arrived/CanClaim locally: only the
			// server can confirm arrival. Keep state traveling with 0 remaining
			// so the caller re-queries the status endpoint instead of claiming
			// based on a client clock.
			v.RemainingSeconds = 0
		}
	case TravelStateArrived:
		v.CanClaim = true
		if st.ArriveAt > 0 {
			ready := formatUnixLocal(st.ArriveAt+offset, st)
			v.ReadyAt = ready
			v.ArriveAtLocal = ready
		}
	case TravelStateIdle:
		v.CanDepart = !st.DailyLimitReached
	default:
		// Unknown state: surface it untouched and let the caller decide.
	}
	return v
}

// formatUnixLocal renders a server unix-second timestamp as local wall time.
// WorkBuddy displays Beijing time; we keep the platform's CST helper so the
// panel and the server agree regardless of the host's timezone.
func formatUnixLocal(sec int64, _ *TravelStatus) string {
	if sec <= 0 {
		return ""
	}
	return shared.FormatCST(time.Unix(sec, 0), "2006-01-02 15:04:05")
}

// TimeUntilReady reports how long (in seconds) until the claim is possible.
// Returns 0 when it is already claimable, and -1 when the buddy is idle.
func (v TravelView) TimeUntilReady() int64 {
	switch v.State {
	case TravelStateTraveling:
		return v.RemainingSeconds
	case TravelStateArrived:
		return 0
	default:
		return -1
	}
}

// Describe renders a one-line human summary (used in logs / panel tooltips).
func (v TravelView) Describe() string {
	switch v.State {
	case TravelStateTraveling:
		return fmt.Sprintf("Buddy 正在 %s，还有 %d 秒返回（%s）",
			v.LocationName, v.RemainingSeconds, v.ReadyAt)
	case TravelStateArrived:
		return fmt.Sprintf("Buddy 已从 %s 返回，可领取 %d 积分", v.LocationName, v.RewardCredit)
	case TravelStateIdle:
		if v.DailyLimitReached {
			return "Buddy 在家，今日旅行次数已用完"
		}
		return "Buddy 在家，可以出发"
	}
	return "Buddy 状态未知: " + v.State
}

// claimResponse is the travel/claim payload (state flips to idle).
type claimResponse struct {
	State        string        `json:"state"`
	RecordID     int64         `json:"record_id"`
	Letter       *TravelLetter `json:"letter"`
	RewardCredit int           `json:"reward_credit"`
	UseDeeplink  string        `json:"use_deeplink"`
}

// TravelClaimResult is the outcome of a claim attempt.
type TravelClaimResult struct {
	Claimed      bool          `json:"claimed"`
	RewardCredit int           `json:"rewardCredit"`
	RecordID     int64         `json:"recordId"`
	Letter       *TravelLetter `json:"letter,omitempty"`
	UseDeeplink  string        `json:"useDeeplink,omitempty"`
	State        string        `json:"state"`
}

// ParseTravelClaim decodes the claim response into a result.
func ParseTravelClaim(raw []byte) (*TravelClaimResult, error) {
	var c claimResponse
	if err := growthData(raw, &c, "travel claim"); err != nil {
		return nil, err
	}
	return &TravelClaimResult{
		Claimed:      c.State == TravelStateIdle,
		RewardCredit: c.RewardCredit,
		RecordID:     c.RecordID,
		Letter:       c.Letter,
		UseDeeplink:  c.UseDeeplink,
		State:        c.State,
	}, nil
}

// MarshalJSON keeps travel responses raw-typed when embedded elsewhere.
var _ = json.Marshal
