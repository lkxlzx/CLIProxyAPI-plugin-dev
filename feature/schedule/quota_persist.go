package schedule

// persistQuota writes q back into the auth doc's token_quota block.

import (
	"encoding/json"
	"strings"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
)

func persistQuota(name string, q *tokenQuotaConfig) {
	name = strings.TrimSpace(name)
	if name == "" || q == nil {
		return
	}
	files, err := hostauth.ListAuthFiles()
	if err != nil {
		return
	}
	for _, f := range files {
		if f.Name != name && f.ID != name {
			continue
		}
		// Use the shared per-document lock so this write serialises with proxy /
		// check-in / disable edits on the same credential (no lost update).
		_ = hostauth.UpdateAuth(f.AuthIndex, func(doc map[string]json.RawMessage) (bool, error) {
			rawQ, _ := json.Marshal(q)
			doc[tokenQuotaKey] = rawQ
			return true, nil
		})
		return
	}
}
