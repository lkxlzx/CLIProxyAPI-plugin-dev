package internal

import (
	"encoding/json"
	"net/http"
	"strings"
)

// ManagementRequest / ManagementResponse are the host RPC shapes for management.handle.
type ManagementRequest struct {
	Method  string              `json:"Method"`
	Path    string              `json:"Path"`
	Headers http.Header         `json:"Headers"`
	Query   map[string][]string `json:"Query"`
	Body    []byte              `json:"Body"`
}

type ManagementResponse struct {
	StatusCode int         `json:"StatusCode"`
	Headers    http.Header `json:"Headers"`
	Body       []byte      `json:"Body"`
}

type ManagementRoute struct {
	Method      string `json:"method"`
	Path        string `json:"path"`
	Menu        string `json:"menu,omitempty"`
	Description string `json:"description,omitempty"`
}

type ManagementResource struct {
	Path        string `json:"path"`
	Menu        string `json:"menu,omitempty"`
	Description string `json:"description,omitempty"`
}

type ManagementRegistrationResponse struct {
	Routes    []ManagementRoute    `json:"routes,omitempty"`
	Resources []ManagementResource `json:"resources,omitempty"`
}

func JSONResp(status int, v any) ManagementResponse {
	body, _ := json.Marshal(v)
	h := http.Header{}
	h.Set("Content-Type", "application/json; charset=utf-8")
	// Management data is live (credits/usage/status) — never let a browser or
	// intermediate cache serve a stale copy after the plugin is upgraded.
	h.Set("Cache-Control", "no-store, no-cache, must-revalidate")
	h.Set("Pragma", "no-cache")
	return ManagementResponse{StatusCode: status, Headers: h, Body: body}
}

func HTMLResp(body []byte) ManagementResponse {
	h := http.Header{}
	h.Set("Content-Type", "text/html; charset=utf-8")
	// The panel is embedded in the binary; a cached HTML copy from an older
	// build would keep rendering the old layout after an upgrade.
	h.Set("Cache-Control", "no-store, no-cache, must-revalidate")
	h.Set("Pragma", "no-cache")
	return ManagementResponse{StatusCode: http.StatusOK, Headers: h, Body: body}
}

func FirstQuery(q map[string][]string, key string) string {
	if q == nil || len(q[key]) == 0 {
		return ""
	}
	return strings.TrimSpace(q[key][0])
}

func NormalizeProviderPath(path string) string {
	const prefix = "/plugins/"
	if !strings.HasPrefix(path, prefix) {
		return path
	}
	rest := path[len(prefix):]
	for _, prov := range []string{"workbuddy-cn", "workbuddy", "codearts"} {
		if strings.HasPrefix(rest, prov+"/") {
			return prefix + rest[len(prov)+1:]
		}
	}
	return path
}
