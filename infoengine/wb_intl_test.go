package infoengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_intl"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
)

const (
	wbIntlSummaryPath = "/billing/meter/get-user-resource-summary"
	wbIntlPaidPath    = "/billing/meter/get-user-resource-paid-packages"
	wbIntlFreePath    = "/billing/meter/get-user-resource-free-packages"
	wbIntlLegacyPath  = "/v2/billing/meter/get-user-resource"
	// wbIntlExpiredKey / wbIntlValidKey are synthetic call buckets: the
	// expired-history and valid-period queries reuse wbIntlFreePath, so they are
	// counted separately by request body.
	wbIntlExpiredKey = "expired-history"
	wbIntlValidKey   = "valid-period"
)

// Keep the real provider's request construction, multi-source orchestration and
// parsers; only redirect the resulting requests to a local HTTP server.
// These tests must remain serial because core.Register changes a global slot.
type localWBIntlCore struct {
	wb_intl.Core
	target *url.URL
}

func (c localWBIntlCore) localSpec(spec *engine.RequestSpec) (*engine.RequestSpec, error) {
	u, err := url.Parse(spec.URL)
	if err != nil {
		return nil, err
	}
	u.Scheme, u.Host = c.target.Scheme, c.target.Host
	local := *spec
	local.URL = u.String()
	return &local, nil
}

func (c localWBIntlCore) FetchCredits(acc *core.Account, do core.ModelDo) (*core.CreditSnapshot, error) {
	return c.Core.FetchCredits(acc, func(spec *engine.RequestSpec) ([]byte, error) {
		local, err := c.localSpec(spec)
		if err != nil {
			return nil, err
		}
		return do(local)
	})
}

func (c localWBIntlCore) SpecAccountInfo(acc *core.Account) (*engine.RequestSpec, error) {
	spec, err := c.Core.SpecAccountInfo(acc)
	if err != nil {
		return nil, err
	}
	return c.localSpec(spec)
}

// Mutable responses let invalidation tests prove a fresh value was fetched,
// rather than merely counting another request that returns the old value.
type wbIntlUpstream struct {
	mu     sync.Mutex
	calls  map[string]int
	remain float64
	plan   string
	status int
}

func (s *wbIntlUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	remain, plan, status := s.remain, s.plan, s.status

	if r.Method != http.MethodPost {
		http.Error(w, "expected POST", http.StatusMethodNotAllowed)
		return
	}
	raw, _ := io.ReadAll(r.Body)
	// The expired-history and valid-period queries both reuse the free path;
	// count them separately so the current-state assertions stay meaningful.
	key := r.URL.Path
	if r.URL.Path == wbIntlFreePath {
		switch {
		case strings.Contains(string(raw), `"Status":[2,3]`):
			key = wbIntlExpiredKey
		case strings.Contains(string(raw), `"OnlyValidPeriod":true`):
			key = wbIntlValidKey
		}
	}
	s.mu.Lock()
	s.calls[key]++
	s.mu.Unlock()

	var body any
	switch r.URL.Path {
	case wbIntlSummaryPath:
		body = map[string]any{"code": 0, "data": map[string]any{
			"SubscriptionPackageName": plan,
			"IsPaidUser":              true,
			"TotalCredits":            remain,
			"Packages": []any{
				map[string]any{"PackageCode": "intl_paid", "CycleTotalCapacity": 100, "CycleRemainCapacity": remain - 10},
				map[string]any{"PackageCode": "intl_free", "CycleTotalCapacity": 20, "CycleRemainCapacity": 10},
			},
		}}
	case wbIntlPaidPath, wbIntlFreePath:
		// Expired-history and valid-period lookups return no rows here so the
		// totals stay deterministic; that handling is covered by the core tests.
		if key == wbIntlExpiredKey || key == wbIntlValidKey {
			body = map[string]any{"code": 0, "data": map[string]any{"TotalCount": 0, "Accounts": []any{}}}
			break
		}
		name, code, size, left := "Intl paid", "intl_paid", float64(100), remain-10
		if r.URL.Path == wbIntlFreePath {
			name, code, size, left = "Intl free", "intl_free", 20, 10
		}
		body = map[string]any{"code": 0, "data": map[string]any{
			"TotalCount": 1,
			"Accounts": []any{map[string]any{
				"CapacityType": 1, "PackageCode": code, "PackageName": name,
				"CycleCapacitySizePrecise":   fmt.Sprint(size),
				"CycleCapacityRemainPrecise": fmt.Sprint(left),
				"CycleCapacityUsedPrecise":   fmt.Sprint(size - left),
			}},
		}}
	case wbIntlLegacyPath:
		if status < http.StatusBadRequest {
			http.Error(w, "unexpected legacy fallback", http.StatusNotFound)
			return
		}
		body = map[string]any{"code": 0, "data": map[string]any{
			"Response": map[string]any{"Data": map[string]any{
				"TotalCount": 1,
				"Accounts": []any{map[string]any{
					"PackageName":         "legacy success-shaped error",
					"CycleCapacityRemain": remain, "CycleCapacitySize": 120,
				}},
			}},
		}}
	default:
		// Any unexpected endpoint is both counted and rejected.
		http.Error(w, "unexpected endpoint", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	// Even an HTTP error carries a valid success-shaped body. Parsing it without
	// checking the status would silently turn an upstream failure into credits.
	_ = json.NewEncoder(w).Encode(body)
}

func (s *wbIntlUpstream) set(remain float64, plan string, status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.remain, s.plan, s.status = remain, plan, status
}

func (s *wbIntlUpstream) assertCalls(t *testing.T, want map[string]int) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !reflect.DeepEqual(s.calls, want) {
		t.Fatalf("upstream calls = %v, want %v (no legacy requests)", s.calls, want)
	}
}

func setupWBIntl(t *testing.T) (*InfoEngine, *core.Account, *wbIntlUpstream) {
	t.Helper()
	upstream := &wbIntlUpstream{calls: make(map[string]int), remain: 90, plan: "Intl Pro", status: http.StatusOK}
	srv := httptest.NewServer(upstream)
	t.Cleanup(srv.Close)
	target, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	previous := core.Dispatch(core.ProviderWBIntl)
	core.Register(core.ProviderWBIntl, localWBIntlCore{target: target})
	t.Cleanup(func() { core.Register(core.ProviderWBIntl, previous) })

	acc, err := (wb_intl.Core{}).ParseCredential([]byte(`{"auth":{"accessToken":"local-test-token","domain":"www.workbuddy.ai","product":"workbuddy"},"account":{"uid":"intl-infoengine-test"}}`))
	if err != nil {
		t.Fatal(err)
	}
	ie := New(engine.New())
	// Freeze cache age so slow CI cannot cross the normal short credits TTL.
	now := time.Now()
	ie.now = func() time.Time { return now }
	return ie, acc, upstream
}

func assertWBIntlCredits(t *testing.T, snap *core.CreditSnapshot, remain float64, plan string) {
	t.Helper()
	if snap == nil {
		t.Fatal("missing credit snapshot")
	}
	if snap.Remain != remain || snap.Size != 120 || snap.Used != 120-remain {
		t.Errorf("credit totals = (remain=%v, size=%v, used=%v), want (%v, 120, %v)", snap.Remain, snap.Size, snap.Used, remain, 120-remain)
	}
	if snap.PlanName != plan || !snap.PlanPaid {
		t.Errorf("credit plan = (%q, paid=%v), want (%q, true)", snap.PlanName, snap.PlanPaid, plan)
	}
}

func TestWBIntlGetCreditsUsesThreeSourcesAndCaches(t *testing.T) {
	ie, acc, upstream := setupWBIntl(t)
	ctx := context.Background()
	first, err := ie.GetCredits(ctx, acc)
	if err != nil {
		t.Fatal(err)
	}
	assertWBIntlCredits(t, first, 90, "Intl Pro")
	packages := make(map[string]core.CreditPackage)
	for _, p := range first.Packages {
		packages[p.Name] = p
	}
	if len(first.Packages) != 2 || packages["Intl paid"].Remain != 80 || packages["Intl free"].Remain != 10 {
		t.Fatalf("paid/free package detail = %+v, want paid=80 and free=10", first.Packages)
	}
	upstream.assertCalls(t, map[string]int{wbIntlSummaryPath: 1, wbIntlPaidPath: 1, wbIntlFreePath: 1, wbIntlExpiredKey: 1, wbIntlValidKey: 1})

	upstream.set(60, "Intl Plus", http.StatusOK)
	cached, err := ie.GetCredits(ctx, acc)
	if err != nil {
		t.Fatal(err)
	}
	assertWBIntlCredits(t, cached, 90, "Intl Pro")
	upstream.assertCalls(t, map[string]int{wbIntlSummaryPath: 1, wbIntlPaidPath: 1, wbIntlFreePath: 1, wbIntlExpiredKey: 1, wbIntlValidKey: 1})

	ie.Invalidate(acc)
	fresh, err := ie.GetCredits(ctx, acc)
	if err != nil {
		t.Fatal(err)
	}
	assertWBIntlCredits(t, fresh, 60, "Intl Plus")
	upstream.assertCalls(t, map[string]int{wbIntlSummaryPath: 2, wbIntlPaidPath: 2, wbIntlFreePath: 2, wbIntlExpiredKey: 2, wbIntlValidKey: 2})
}

func TestWBIntlGetAccountInfoUsesSummaryAndCaches(t *testing.T) {
	ie, acc, upstream := setupWBIntl(t)
	ctx := context.Background()
	check := func(wantRemain float64, wantPlan string) {
		t.Helper()
		info, err := ie.GetAccountInfo(ctx, acc)
		if err != nil {
			t.Fatal(err)
		}
		assertWBIntlCredits(t, info.Credits, wantRemain, wantPlan)
		if info.Package != wantPlan || !info.PlanPaid {
			t.Errorf("account plan = (%q, paid=%v), want (%q, true)", info.Package, info.PlanPaid, wantPlan)
		}
	}
	check(90, "Intl Pro")
	upstream.assertCalls(t, map[string]int{wbIntlSummaryPath: 1})

	upstream.set(60, "Intl Plus", http.StatusOK)
	check(90, "Intl Pro")
	upstream.assertCalls(t, map[string]int{wbIntlSummaryPath: 1})

	ie.Invalidate(acc)
	check(60, "Intl Plus")
	upstream.assertCalls(t, map[string]int{wbIntlSummaryPath: 2})
}

func TestWBIntlHTTPErrorIsNotSuccessfulCacheEntry(t *testing.T) {
	for _, kind := range []string{"credits", "info"} {
		for _, status := range []int{http.StatusUnauthorized, http.StatusServiceUnavailable} {
			t.Run(fmt.Sprintf("%s/HTTP%d", kind, status), func(t *testing.T) {
				ie, acc, upstream := setupWBIntl(t)
				upstream.set(90, "Intl Pro", status)
				var err error
				if kind == "credits" {
					var snap *core.CreditSnapshot
					snap, err = ie.GetCredits(context.Background(), acc)
					if snap != nil {
						t.Fatalf("HTTP %d returned a successful credit snapshot: %+v", status, snap)
					}
				} else {
					var info *core.AccountInfo
					info, err = ie.GetAccountInfo(context.Background(), acc)
					if info != nil {
						t.Fatalf("HTTP %d returned successful account info: %+v", status, info)
					}
				}
				var statusErr *upstreamStatusError
				if !errors.As(err, &statusErr) || statusErr.status != status {
					t.Fatalf("error = %v, want upstream HTTP %d", err, status)
				}
				k := key(kind, cacheKey(acc.Provider, acc.UID))
				ie.mu.Lock()
				entry := ie.cache[k]
				ie.mu.Unlock()
				if entry == nil || entry.err == nil || entry.val != nil {
					t.Fatalf("HTTP failure cached as success: %+v", entry)
				}

				// A recovered upstream becomes visible after invalidation, proving
				// the failed fetch did not poison the account's successful cache.
				upstream.set(60, "Intl Plus", http.StatusOK)
				ie.Invalidate(acc)
				if kind == "credits" {
					snap, err := ie.GetCredits(context.Background(), acc)
					if err != nil {
						t.Fatal(err)
					}
					assertWBIntlCredits(t, snap, 60, "Intl Plus")
				} else {
					info, err := ie.GetAccountInfo(context.Background(), acc)
					if err != nil {
						t.Fatal(err)
					}
					assertWBIntlCredits(t, info.Credits, 60, "Intl Plus")
				}
			})
		}
	}
}
