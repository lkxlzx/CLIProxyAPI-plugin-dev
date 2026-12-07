package main

import (
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/feature/model"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/feature/oauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/feature/schedule"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// handleMethod is the single RPC entry: route each plugin method.
// Provider-specific methods (auth/model/executor) are routed to the right
// Core by inspecting the request; management is routed by path prefix.
func handleMethod(method string, raw []byte) ([]byte, error) {
	switch method {
	case "plugin.register", "plugin.reconfigure":
		configurePlugin(raw)
		return registrationEnvelope()
	case "management.register":
		return managementRegistrationEnvelope()
	case "management.handle":
		return handleManagement(raw)
	case "auth.identifier":
		return identifierEnvelope()
	case "auth.parse":
		return oauth.HandleAuthParse(raw)
	case "auth.login.start":
		return oauth.HandleAuthLoginStart(raw)
	case "auth.login.poll":
		return oauth.HandleAuthLoginPoll(raw)
	case "auth.refresh":
		return oauth.HandleAuthRefresh(raw)
	case "model.static":
		return model.HandleModelStatic(raw)
	case "model.for_auth":
		return model.HandleModelForAuth(raw)
	case "executor.identifier":
		return model.HandleExecutorIdentifier()
	case "executor.execute":
		return routeExecutor(raw, false)
	case "executor.execute_stream":
		return routeExecutor(raw, true)
	case "executor.count_tokens":
		return handleExecutorCountTokens(raw)
	case "request.intercept_before":
		return shared.OK(schedule.RequestInterceptResponse{})
	case "request.intercept_after":
		return schedule.HandleInterceptAfter(raw)
	case "usage.handle":
		return schedule.HandleUsageRecord(raw)
	default:
		return errorEnvelopeJSON("unknown_method", "unknown method: "+method)
	}
}
