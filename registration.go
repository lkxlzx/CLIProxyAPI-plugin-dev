package main

import (
	"encoding/json"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

const (
	pluginName   = "WorkBuddy × CodeArts"
	pluginAuthor = "lkxlzx"
	pluginRepo   = "https://github.com/lkxlzx/CLIProxyAPI-plugin-dev"
)

// pluginVersion is stamped at build time by the release workflow via
// -ldflags "-X main.pluginVersion=x.y.z". The default is the local dev marker so
// a plain `go build` still reports something sane; tagged releases always carry
// the real version.
var pluginVersion = "3.0.4-dev"

type configField struct {
	Name        string `json:"Name"`
	Type        string `json:"Type"`
	Default     any    `json:"Default,omitempty"`
	Description string `json:"Description,omitempty"`
}

type pluginMetadata struct {
	Name             string        `json:"Name"`
	Version          string        `json:"Version"`
	Author           string        `json:"Author"`
	GitHubRepository string        `json:"GitHubRepository"`
	Logo             string        `json:"Logo"`
	ConfigFields     []configField `json:"ConfigFields"`
}

type registrationCapability struct {
	AuthProvider          bool     `json:"auth_provider"`
	ModelProvider         bool     `json:"model_provider"`
	Executor              bool     `json:"executor"`
	RequestInterceptor    bool     `json:"request_interceptor"`
	UsagePlugin           bool     `json:"usage_plugin"`
	ManagementAPI         bool     `json:"management_api"`
	ExecutorModelScope    string   `json:"executor_model_scope"`
	ExecutorInputFormats  []string `json:"executor_input_formats,omitempty"`
	ExecutorOutputFormats []string `json:"executor_output_formats,omitempty"`
}

type registrationResponse struct {
	SchemaVersion uint32                 `json:"schema_version"`
	Metadata      pluginMetadata         `json:"metadata"`
	Capabilities  registrationCapability `json:"capabilities"`
}

func registrationEnvelope() ([]byte, error) {
	return shared.OK(registrationResponse{
		SchemaVersion: 10,
		Metadata: pluginMetadata{
			Name:             pluginName,
			Version:          pluginVersion,
			Author:           pluginAuthor,
			GitHubRepository: pluginRepo,
			Logo:             pluginLogo,
			ConfigFields:     []configField{},
		},
		Capabilities: registrationCapability{
			AuthProvider:          true,
			ModelProvider:         true,
			Executor:              true,
			RequestInterceptor:    true,
			UsagePlugin:           true,
			ManagementAPI:         true,
			ExecutorModelScope:    "oauth",
			ExecutorInputFormats:  []string{"chat-completions"},
			ExecutorOutputFormats: []string{"chat-completions"},
		},
	})
}

type authProviderEntry struct {
	Identifier string `json:"identifier"`
	Name       string `json:"name,omitempty"`
	Logo       string `json:"logo,omitempty"`
}

type identifierResponse struct {
	Identifier          string              `json:"identifier"`
	Identifiers         []string            `json:"identifiers,omitempty"`
	CredentialProviders []string            `json:"credential_providers,omitempty"`
	Entries             []authProviderEntry `json:"entries,omitempty"`
}

func identifierEnvelope() ([]byte, error) {
	return shared.OK(identifierResponse{
		Identifier:  "workbuddy",
		Identifiers: []string{"workbuddy", "workbuddy-cn", "codearts"},
		Entries: []authProviderEntry{
			{Identifier: "workbuddy", Name: "WorkBuddy 国际版", Logo: pluginLogo},
			{Identifier: "workbuddy-cn", Name: "WorkBuddy 国内版", Logo: pluginLogo},
			{Identifier: "codearts", Name: "CodeArts 盘古助手", Logo: pluginLogo},
		},
	})
}

// configurePlugin validates the host-supplied config_yaml on plugin.register /
// reconfigure. The plugin currently exposes no user-configurable fields (OAuth
// state TTL is fixed at 5m in each core), so this only checks that an optional
// config_yaml blob, if present, is valid JSON — malformed input is ignored so a
// bad config never blocks registration.
func configurePlugin(raw []byte) {
	if len(raw) == 0 {
		return
	}
	var req struct {
		ConfigYAML []byte `json:"config_yaml"`
	}
	if json.Unmarshal(raw, &req) != nil || len(req.ConfigYAML) == 0 {
		return
	}
	var obj map[string]any
	_ = json.Unmarshal(req.ConfigYAML, &obj)
}

// errorEnvelopeJSON / management registration/shape live in management.go.
func errorEnvelopeJSON(code, message string) ([]byte, error) {
	return shared.Err(code, message, 0), nil
}
