package activity

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_cn"
)

// TestTravelStateCacheRoundTrip covers the backend-owned countdown state.
//
// The panel used to be the only thing keeping travel state fresh, so a closed
// browser meant a frozen countdown and a cat that never "arrived". The 15s
// backend ticker now refreshes this cache unconditionally (independent of the
// auto-travel switch and of UI focus), and the summary reads it.
func TestTravelStateCacheRoundTrip(t *testing.T) {
	const idx = "test-auth-cache-1"
	v := wb_cn.TravelView{
		State:            wb_cn.TravelStateTraveling,
		RemainingSeconds: 10778,
		ReadyAt:          "2026-12-08 12:00:00",
		LocationName:     "咖啡馆",
		RewardCredit:     8,
	}
	storeTravelState(idx, v, 97543085)

	got, recordID, ok := loadTravelState(idx)
	if !ok {
		t.Fatal("freshly stored state must be readable")
	}
	if got.RemainingSeconds != 10778 || got.LocationName != "咖啡馆" {
		t.Errorf("view = %+v", got)
	}
	if recordID != 97543085 {
		t.Errorf("recordID = %d, want 97543085", recordID)
	}

	sum := travelViewToSummary(got)
	if sum["location_name"] != "咖啡馆" || sum["remaining_seconds"] != int64(10778) {
		t.Errorf("summary = %+v", sum)
	}
}

// TestTravelStateCacheExpires proves a stale entry is rejected rather than
// served forever — the summary then falls back to a live fetch.
func TestTravelStateCacheExpires(t *testing.T) {
	const idx = "test-auth-cache-stale"
	travelStateMu.Lock()
	travelStateCache[idx] = travelCacheEntry{
		view: wb_cn.TravelView{State: wb_cn.TravelStateTraveling, RemainingSeconds: 100},
		at:   time.Now().Add(-2 * travelCacheStaleAfter),
	}
	travelStateMu.Unlock()

	if _, _, ok := loadTravelState(idx); ok {
		t.Error("entry older than travelCacheStaleAfter must not be served")
	}
}

// TestTravelStateCacheEmptyKeyIsNoop guards against storing under "" (accounts
// whose auth_index failed to resolve would otherwise share one bucket).
func TestTravelStateCacheEmptyKeyIsNoop(t *testing.T) {
	storeTravelState("", wb_cn.TravelView{State: wb_cn.TravelStateIdle}, 0)
	if _, _, ok := loadTravelState(""); ok {
		t.Error("empty auth_index must not be cached")
	}
}

// TestStoreTravelFromResponseUpdatesCacheFromDepart guards the "clicked 猫猫旅行
// but still shows 在家待命" regression: the depart/claim response carries the
// new travel state and must replace the cached idle view immediately, not
// wait for the 15s ticker or the 45s stale window.
func TestStoreTravelFromResponseUpdatesCacheFromDepart(t *testing.T) {
	const idx = "test-auth-travel-depart"
	travelStateMu.Lock()
	delete(travelStateCache, idx)
	travelStateMu.Unlock()
	defer func() {
		travelStateMu.Lock()
		delete(travelStateCache, idx)
		travelStateMu.Unlock()
	}()
	storeTravelState(idx, wb_cn.TravelView{State: wb_cn.TravelStateIdle, CanDepart: true}, 0)
	departResp := json.RawMessage(`{"state":"traveling","buddy_id":3220775,"record_id":97543085,"location":{"id":1,"code":"coffee","name":"咖啡馆","duration_hours":3,"cover_url":""},"depart_at":1796687184,"arrive_at":1796697984,"server_now":1796687184,"letter":null,"use_deeplink":"","daily_limit_reached":false,"duration_hours":3,"reward_credit":0}`)
	if !storeTravelFromResponse(idx, departResp) {
		t.Fatal("depart response not stored")
	}
	v, rec, ok := loadTravelState(idx)
	if !ok || v.State != wb_cn.TravelStateTraveling || rec != 97543085 || v.LocationName != "咖啡馆" {
		t.Fatalf("cached view = %+v rec=%d ok=%v", v, rec, ok)
	}
	claimResp := json.RawMessage(`{"state":"idle","record_id":97543085,"letter":{"id":12,"text":"postcard","guide_text":"g"},"reward_credit":7,"use_deeplink":""}`)
	if !storeTravelFromResponse(idx, claimResp) {
		t.Fatal("claim response not stored")
	}
	v, _, ok = loadTravelState(idx)
	if !ok || v.State != wb_cn.TravelStateIdle {
		t.Fatalf("after claim cached view = %+v ok=%v", v, ok)
	}
}

// TestTravelStateCacheDecaysRemaining proves a replayed cached snapshot never
// reports a larger countdown than the time that has elapsed since capture.
func TestTravelStateCacheDecaysRemaining(t *testing.T) {
	const idx = "test-auth-travel-decay"
	travelStateMu.Lock()
	travelStateCache[idx] = travelCacheEntry{
		view: wb_cn.TravelView{State: wb_cn.TravelStateTraveling, RemainingSeconds: 90},
		at:   time.Now().Add(-3 * time.Second),
	}
	travelStateMu.Unlock()
	v, _, ok := loadTravelState(idx)
	if !ok {
		t.Fatal("cached entry missing")
	}
	if v.RemainingSeconds > 87 {
		t.Fatalf("remaining = %d, want <= 87 after 3s replay", v.RemainingSeconds)
	}
	if v.RemainingSeconds < 85 {
		t.Fatalf("remaining = %d, decayed too far", v.RemainingSeconds)
	}
}
