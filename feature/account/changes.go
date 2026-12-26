package account

import (
	"net/http"
	"strconv"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
)

func HandleAccountChanges(query map[string][]string) internal.ManagementResponse {
	since, err := strconv.ParseUint(internal.FirstQuery(query, "since"), 10, 64)
	if err != nil {
		return internal.JSONResp(http.StatusBadRequest, map[string]any{"error": "invalid account revision"})
	}
	return internal.JSONResp(http.StatusOK, internal.PanelChanges(internal.FirstQuery(query, "instance_id"), since))
}
