package wb_cn

import (
	"net/http"
	"strings"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
)

// cnDesktopHeaders builds the desktop's static identity without touching the
// legacy interaction caches used by chatHeaders and the IDE path.
func cnDesktopHeaders(acc *core.Account, t credTokens) http.Header {
	h := make(http.Header)
	uid := strings.TrimSpace(acc.UID)
	if uid == "" {
		uid = "anonymous"
	}
	token := strings.TrimSpace(t.AccessToken)
	_, xDomain := chatEndpoint(prodWorkBuddy)
	h.Set("Content-Type", "application/json")
	h.Set("Accept", "application/json")
	h.Set("X-Product", "SaaS")
	h.Set("X-Domain", xDomain)
	h.Set("X-User-Id", uid)
	if token != "" {
		h.Set("Authorization", "Bearer "+token)
	}
	if strings.HasPrefix(token, "ck_") || strings.HasPrefix(token, "pt_") {
		h.Set("X-API-Key", token)
	}
	if enterprise := strings.TrimSpace(t.EnterpriseID); enterprise != "" {
		h.Set("X-Enterprise-Id", enterprise)
		h.Set("X-Tenant-Id", enterprise)
	} else if dt := wbDeviceToken(acc, t); dt != "" {
		h.Set("X-Device-Token", dt)
	}
	h.Set("X-Agent-Intent", "craft")
	h.Set("X-Agent-Runtime", "local-agent")
	h.Set("X-Auth-Method", "bearer")
	h.Set("X-Client-Version", desktopVersionCN())
	h.Set("X-Client-Platform", wbClientPlatform)
	h.Set("X-Client-Product", "WorkBuddy")
	h.Set("X-Private-Data", "false")
	h.Set("X-IDE-Name", "WorkBuddy")
	h.Set("X-IDE-Type", "WorkBuddy")
	h.Set("X-IDE-Version", desktopVersionCN())
	h.Set("X-Userinfo", wbUserinfo(uid))
	h.Set("User-Agent", desktopUA)
	applyWBDesktopStainless(h)
	return h
}
