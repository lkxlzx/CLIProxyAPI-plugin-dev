package main

// management.go: the plugin management hub. Registers routes and dispatches
// /plugins/* calls (after collapsing the provider prefix) to the feature
// subpackages: model / oauth / account / schedule / activity / health.

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/feature/account"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/feature/activity"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/feature/floor"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/feature/health"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/feature/model"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/feature/oauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/feature/schedule"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

const managementBase = "/plugins"

type managementRoute struct {
	Method      string `json:"method"`
	Path        string `json:"path"`
	Menu        string `json:"menu,omitempty"`
	Description string `json:"description,omitempty"`
}

type managementResource struct {
	Path        string `json:"path"`
	Menu        string `json:"menu,omitempty"`
	Description string `json:"description,omitempty"`
}

type managementRegistrationResponse struct {
	Routes    []managementRoute    `json:"routes,omitempty"`
	Resources []managementResource `json:"resources,omitempty"`
}

func managementRegistrationEnvelope() ([]byte, error) {
	// Base routes are declared bare and also under each provider prefix so the
	// host's exact-path management router accepts the UI's
	// /plugins/{workbuddy|workbuddy-cn|codearts}/<feature> calls. The dispatcher
	// normalizes the provider segment away before handling.
	base := []managementRoute{
		{Method: http.MethodGet, Path: "/plugins/models", Description: "Merged model catalogue."},
		{Method: http.MethodPost, Path: "/plugins/import", Description: "Import a credential document."},
		{Method: http.MethodPost, Path: "/plugins/oauth/start", Description: "Start OAuth login."},
		{Method: http.MethodPost, Path: "/plugins/oauth/poll", Description: "Poll OAuth login."},
		{Method: http.MethodGet, Path: "/plugins/accounts", Description: "List accounts."},
		{Method: http.MethodGet, Path: "/plugins/accounts/changes", Description: "Account membership changes."},
		{Method: http.MethodGet, Path: "/plugins/accounts/status", Description: "Account status."},
		{Method: http.MethodGet, Path: "/plugins/accounts/credits", Description: "Account credits."},
		{Method: http.MethodPost, Path: "/plugins/accounts/product", Description: "Set product."},
		{Method: http.MethodGet, Path: "/plugins/accounts/detail", Description: "Account detail."},
		{Method: http.MethodGet, Path: "/plugins/accounts/usage", Description: "Account credit usage flow (official ledger + grants)."},
		{Method: http.MethodPost, Path: "/plugins/accounts/disabled", Description: "Enable/disable."},
		{Method: http.MethodPost, Path: "/plugins/accounts/proxy", Description: "Set proxy."},
		{Method: http.MethodPost, Path: "/plugins/accounts/test", Description: "Test credential."},
		{Method: http.MethodPost, Path: "/plugins/accounts/renew", Description: "Renew token."},
		{Method: http.MethodPost, Path: "/plugins/refresh", Description: "Refresh credits."},
		{Method: http.MethodPost, Path: "/plugins/checkin", Description: "Daily check-in."},
		{Method: http.MethodPost, Path: "/plugins/dailybonus", Description: "Daily activity report."},
		{Method: http.MethodGet, Path: "/plugins/scheduling", Description: "Scheduling settings."},
		{Method: http.MethodPost, Path: "/plugins/scheduling", Description: "Set scheduling."},
		{Method: http.MethodPost, Path: "/plugins/scheduling/cleanup", Description: "Retry scheduling cleanup."},
		{Method: http.MethodGet, Path: "/plugins/token-quota", Description: "Read token quota."},
		{Method: http.MethodPost, Path: "/plugins/token-quota", Description: "Set token quota."},
		{Method: http.MethodPost, Path: "/plugins/token-quota/reset", Description: "Reset token quota."},
		{Method: http.MethodGet, Path: "/plugins/credits-floor", Description: "Read per-account credits floor."},
		{Method: http.MethodPost, Path: "/plugins/credits-floor", Description: "Set per-account credits floor."},
		{Method: http.MethodGet, Path: "/plugins/growth/tasks", Description: "Growth tasks."},
		{Method: http.MethodPost, Path: "/plugins/growth/tasks", Description: "Growth tasks."},
		{Method: http.MethodPost, Path: "/plugins/growth/tasks/run", Description: "Run growth tasks."},
		{Method: http.MethodGet, Path: "/plugins/growth/tasks/run/status", Description: "Growth task run status."},
		{Method: http.MethodGet, Path: "/plugins/growth/batch/status", Description: "Growth batch run status."},
		{Method: http.MethodPost, Path: "/plugins/growth/tasks/claim", Description: "Claim growth task."},
		{Method: http.MethodGet, Path: "/plugins/growth/auto-claim", Description: "Auto-claim settings."},
		{Method: http.MethodPost, Path: "/plugins/growth/auto-claim", Description: "Set auto-claim."},
		{Method: http.MethodGet, Path: "/plugins/growth/auto-travel", Description: "Auto-travel settings."},
		{Method: http.MethodPost, Path: "/plugins/growth/auto-travel", Description: "Set auto-travel."},
		{Method: http.MethodPost, Path: "/plugins/growth/travel", Description: "Run cat travel."},
		{Method: http.MethodPost, Path: "/plugins/growth/streak-bonus", Description: "Streak bonus."},
		{Method: http.MethodPost, Path: "/plugins/growth/buddy/open", Description: "Open buddy box."},
		{Method: http.MethodPost, Path: "/plugins/growth/ui-focus", Description: "Report UI focus account."},
	}
	routes := make([]managementRoute, 0, len(base)*4)
	routes = append(routes, base...)
	for _, prov := range []string{"workbuddy", "workbuddy-cn", "codearts"} {
		for _, r := range base {
			rp := r
			rp.Path = strings.Replace(r.Path, "/plugins/", "/plugins/"+prov+"/", 1)
			routes = append(routes, rp)
		}
	}
	return shared.OK(managementRegistrationResponse{
		Routes:    routes,
		Resources: []managementResource{{Path: "/panel", Menu: "WorkBuddy", Description: "账号、模型、活动、调度与健康"}},
	})
}

// handleManagement dispatches plugin management routes.
func handleManagement(raw []byte) ([]byte, error) {
	var req internal.ManagementRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	path := strings.TrimRight(req.Path, "/")

	// Panel page resource.
	if req.Method == http.MethodGet && strings.Contains(path, "/v0/resource/plugins/workbuddy") {
		page, err := uiFS.ReadFile("ui/preview/index.html")
		if err != nil {
			b, _ := shared.OK(internal.JSONResp(500, map[string]any{"error": err.Error()}))
			return b, nil
		}
		// Inject the build version as a meta tag so the page can tell which
		// plugin build rendered it (and so a cached copy is identifiable).
		page = injectPanelVersion(page, pluginVersion)
		b, _ := shared.OK(internal.HTMLResp(page))
		return b, nil
	}

	path = strings.TrimPrefix(path, "/v0/management")
	path = internal.NormalizeProviderPath(path)
	resp := dispatchManagement(req.Method, path, req)
	b, _ := shared.OK(resp)
	return b, nil
}

// injectPanelVersion stamps <meta name="plugin-version" content="..."> into the
// embedded panel HTML (idempotent: replaces an existing tag if present).
func injectPanelVersion(page []byte, version string) []byte {
	if version == "" {
		return page
	}
	const marker = `<meta name="plugin-version" content="`
	html := string(page)
	if i := strings.Index(html, marker); i >= 0 {
		if j := strings.Index(html[i:], ">"); j >= 0 {
			html = html[:i] + marker + version + `">` + html[i+j+1:]
			return []byte(html)
		}
	}
	head := "<head>"
	if i := strings.Index(html, head); i >= 0 {
		insert := i + len(head)
		html = html[:insert] + "\n" + marker + version + `">` + html[insert:]
	}
	return []byte(html)
}

// dispatchManagement is the hub: route each normalized path to its feature pkg.
func dispatchManagement(method, path string, req internal.ManagementRequest) internal.ManagementResponse {
	switch {
	case method == http.MethodGet && path == "/plugins/models":
		return model.HandleModelsGet()
	case method == http.MethodPost && path == "/plugins/import":
		return handleImport(req.Body)
	case method == http.MethodPost && path == "/plugins/oauth/start":
		return oauth.HandleOAuthStart(req.Body)
	case method == http.MethodPost && path == "/plugins/oauth/poll":
		return oauth.HandleOAuthPoll(req.Body)
	case method == http.MethodGet && path == "/plugins/accounts":
		if internal.FirstQuery(req.Query, "fresh") == "1" {
			return account.HandleRefresh()
		}
		return account.HandleAccountsList()
	case method == http.MethodGet && path == "/plugins/accounts/changes":
		return account.HandleAccountChanges(req.Query)
	case method == http.MethodGet && path == "/plugins/accounts/status":
		return health.HandleAccountsStatus()
	case method == http.MethodGet && path == "/plugins/accounts/credits":
		return account.HandleAccountsCredits()
	case method == http.MethodPost && path == "/plugins/accounts/product":
		return account.HandleAccountProduct(req.Body)
	case method == http.MethodGet && path == "/plugins/accounts/detail":
		return account.HandleAccountDetail(internal.FirstQuery(req.Query, "auth_index"), internal.FirstQuery(req.Query, "fresh") == "1")
	case method == http.MethodGet && path == "/plugins/accounts/usage":
		return account.HandleAccountUsage(req.Query)
	case method == http.MethodPost && path == "/plugins/accounts/disabled":
		return account.HandleAccountDisabled(req.Body)
	case method == http.MethodPost && path == "/plugins/accounts/proxy":
		return account.HandleAccountProxy(req.Body)
	case method == http.MethodPost && path == "/plugins/accounts/test":
		return health.HandleAccountTest(req.Body)
	case method == http.MethodPost && path == "/plugins/accounts/renew":
		return health.HandleAccountRenew(req.Body)
	case method == http.MethodPost && path == "/plugins/refresh":
		return account.HandleRefresh()
	case method == http.MethodGet && path == "/plugins/token-quota":
		return schedule.HandleTokenQuotaGet()
	case method == http.MethodPost && path == "/plugins/token-quota":
		return schedule.HandleTokenQuotaSet(req.Body)
	case method == http.MethodPost && path == "/plugins/token-quota/reset":
		return schedule.HandleTokenQuotaReset(req.Body)
	case method == http.MethodGet && path == "/plugins/credits-floor":
		return floor.HandleCreditsFloorGet()
	case method == http.MethodPost && path == "/plugins/credits-floor":
		return floor.HandleCreditsFloorSet(req.Body)
	case method == http.MethodGet && path == "/plugins/scheduling":
		return schedule.HandleSchedulingGet()
	case method == http.MethodPost && path == "/plugins/scheduling":
		return schedule.HandleSchedulingSet(req.Body)
	case method == http.MethodPost && path == "/plugins/scheduling/cleanup":
		return schedule.HandleSchedulingCleanup()
	case method == http.MethodPost && path == "/plugins/checkin":
		return activity.HandleCheckin(req.Body)
	case method == http.MethodPost && path == "/plugins/dailybonus":
		return activity.HandleDailyBonus(req.Body)
	case (method == http.MethodGet || method == http.MethodPost) && path == "/plugins/growth/tasks":
		return activity.HandleGrowth(req)
	case method == http.MethodPost && path == "/plugins/growth/tasks/run":
		return activity.HandleGrowthTaskRun(req.Body)
	case method == http.MethodGet && path == "/plugins/growth/tasks/run/status":
		return activity.HandleGrowthTaskRunStatusWithRunID(internal.FirstQuery(req.Query, "auth_index"), internal.FirstQuery(req.Query, "run_id"))
	case method == http.MethodGet && path == "/plugins/growth/batch/status":
		return activity.HandleGrowthBatchStatus(internal.FirstQuery(req.Query, "batch_id"))
	case method == http.MethodPost && path == "/plugins/growth/tasks/claim":
		return activity.HandleGrowthTaskClaim(req.Body)
	case method == http.MethodGet && path == "/plugins/growth/auto-claim":
		return activity.HandleAutoClaimGet()
	case method == http.MethodPost && path == "/plugins/growth/auto-claim":
		return activity.HandleAutoClaimSet(req.Body)
	case method == http.MethodGet && path == "/plugins/growth/auto-travel":
		return activity.HandleAutoTravelGet()
	case method == http.MethodPost && path == "/plugins/growth/auto-travel":
		return activity.HandleAutoTravelSet(req.Body)
	case method == http.MethodPost && path == "/plugins/growth/travel":
		return activity.HandleGrowthTravel(req.Body)
	case method == http.MethodPost && path == "/plugins/growth/streak-bonus":
		return activity.HandleGrowthStreak(req.Body)
	case method == http.MethodPost && path == "/plugins/growth/buddy/open":
		return activity.HandleGrowthBuddy(req.Body)
	case method == http.MethodPost && path == "/plugins/growth/ui-focus":
		return activity.HandleUIFocus(req.Body)
	case method == http.MethodGet && strings.HasPrefix(path, "/plugins/growth/tasks"):
		return activity.HandleGrowth(req)
	default:
		return internal.JSONResp(http.StatusNotFound, map[string]any{"error": "unknown route: " + path})
	}
}
