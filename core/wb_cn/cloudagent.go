package wb_cn

// cloudagent.go: Cloud Agent / assistant state the official desktop client
// exposes (main/server.js CloudAgentService + CloudAssistantService). All are
// read-only; verified live against a personal account on 2026-12-07.
//
//	GET /v2/user/cloudagent/quota            quota snapshot
//	GET /v2/user/cloudagent/entitlement      feature flags for the assistant
//	GET /v2/user/cloudagent/agents           agent list
//	GET /v2/user/cloudagent/agents/granted   agents granted to this user
//
// The client passes `quota` and `agents` straight through; only entitlement has
// a pinned shape (orchestratorEnabled / installed / teamsEnabled /
// exclusiveEnabled / assistantsEnabled), reproduced below.

import (
	"encoding/json"
	"fmt"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
)

const (
	cloudAgentQuotaPath   = "/v2/user/cloudagent/quota"
	cloudAgentEntitlePath = "/v2/user/cloudagent/entitlement"
	cloudAgentAgentsPath  = "/v2/user/cloudagent/agents"
	cloudAgentGrantedPath = "/v2/user/cloudagent/agents/granted"
)

// CloudAgentEntitlement mirrors CloudAssistantService.getEntitlement.
type CloudAgentEntitlement struct {
	Enabled           bool `json:"enabled"`
	OrchestratorOn    bool `json:"orchestratorEnabled"`
	Installed         bool `json:"installed"`
	TeamsEnabled      bool `json:"teamsEnabled"`
	ExclusiveEnabled  bool `json:"exclusiveEnabled"`
	AssistantsEnabled bool `json:"assistantsEnabled"`
}

// cloudAgentSpec builds a GET spec using the standard billing identity.
func cloudAgentSpec(acc *core.Account, path string) (*engine.RequestSpec, error) {
	t, err := tokensOf(acc)
	if err != nil {
		return nil, err
	}
	h := billingHeaders(acc, t)
	h.Set("X-IDE-Type", "WorkBuddy")
	h.Set("X-IDE-Name", "WorkBuddy")
	h.Set("X-IDE-Version", desktopVersionCN())
	if dept := departmentInfo(acc); dept != "" && !(normalizeProduct(t.Product) == prodWorkBuddy && path == cloudAgentEntitlePath) {
		h.Set("X-Department-Info", dept)
	}
	if normalizeProduct(t.Product) == prodWorkBuddy && path == cloudAgentEntitlePath {
		h = wbDesktopNodeHeaders(acc, t)
	}
	return &engine.RequestSpec{
		Method: "GET", URL: chatBaseURL + path, Headers: h,
		ProxyURL: acc.ProxyURL, BucketKey: growthBucketKey(acc),
	}, nil
}

// CloudAgentQuotaSpec fetches the cloud-agent quota snapshot.
func (Core) CloudAgentQuotaSpec(acc *core.Account) (*engine.RequestSpec, error) {
	return cloudAgentSpec(acc, cloudAgentQuotaPath)
}

// CloudAgentEntitlementSpec fetches the assistant feature flags.
func (Core) CloudAgentEntitlementSpec(acc *core.Account) (*engine.RequestSpec, error) {
	return cloudAgentSpec(acc, cloudAgentEntitlePath)
}

// CloudAgentAgentsSpec lists the account's cloud agents.
func (Core) CloudAgentAgentsSpec(acc *core.Account) (*engine.RequestSpec, error) {
	return cloudAgentSpec(acc, cloudAgentAgentsPath)
}

// CloudAgentGrantedSpec lists agents granted to the account.
func (Core) CloudAgentGrantedSpec(acc *core.Account) (*engine.RequestSpec, error) {
	return cloudAgentSpec(acc, cloudAgentGrantedPath)
}

// ParseCloudAgentEntitlement decodes {code,data:{...}} with the client's
// fallback: `enabled` is true when either orchestratorEnabled or enabled is set,
// and assistantsEnabled defaults to enabled && installed.
func ParseCloudAgentEntitlement(raw []byte) (*CloudAgentEntitlement, error) {
	var root struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			Enabled             bool  `json:"enabled"`
			OrchestratorEnabled bool  `json:"orchestratorEnabled"`
			Installed           bool  `json:"installed"`
			TeamsEnabled        bool  `json:"teamsEnabled"`
			ExclusiveEnabled    bool  `json:"exclusiveEnabled"`
			AssistantsEnabled   *bool `json:"assistantsEnabled"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, fmt.Errorf("cloudagent entitlement not JSON: %w", err)
	}
	if root.Code != 0 {
		return nil, fmt.Errorf("cloudagent entitlement code=%d msg=%s", root.Code, root.Msg)
	}
	d := root.Data
	out := &CloudAgentEntitlement{
		Enabled:          d.OrchestratorEnabled || d.Enabled,
		OrchestratorOn:   d.OrchestratorEnabled || d.Enabled,
		Installed:        d.Installed,
		TeamsEnabled:     d.TeamsEnabled,
		ExclusiveEnabled: d.ExclusiveEnabled,
	}
	if d.AssistantsEnabled != nil {
		out.AssistantsEnabled = *d.AssistantsEnabled
	} else {
		out.AssistantsEnabled = out.Enabled && out.Installed
	}
	return out, nil
}

// ParseCloudAgentQuota returns the raw quota data object (the client passes it
// through unchanged; the shape is not pinned upstream).
func ParseCloudAgentQuota(raw []byte) (map[string]any, error) {
	return parseDataObject(raw, "cloudagent quota")
}

// ParseCloudAgentAgents returns the raw agent list payload.
func ParseCloudAgentAgents(raw []byte) (map[string]any, error) {
	return parseDataObject(raw, "cloudagent agents")
}

// parseDataObject unwraps {code,msg,data} and returns data as a map.
func parseDataObject(raw []byte, what string) (map[string]any, error) {
	var root struct {
		Code int            `json:"code"`
		Msg  string         `json:"msg"`
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, fmt.Errorf("%s not JSON: %w", what, err)
	}
	if root.Code != 0 {
		return nil, fmt.Errorf("%s code=%d msg=%s", what, root.Code, root.Msg)
	}
	return root.Data, nil
}
