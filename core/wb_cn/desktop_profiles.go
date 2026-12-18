package wb_cn

import (
	"net/http"
	"strings"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
)

// These profiles describe individual desktop transports in the 2026-12-10
// captures. Unobserved endpoints deliberately keep their existing transport.
const wbDesktopElectronUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) WorkBuddy/5.12.3 Chrome/138.0.7204.251 Electron/37.10.3 Safari/537.36"

func wbDesktopAPIBase(t credTokens) string {
	if normalizeProduct(t.Product) == prodWorkBuddy {
		return chatBaseURL
	}
	return realmBaseURL
}

func wbDesktopClientHeaders(acc *core.Account, t credTokens, device bool) http.Header {
	h := http.Header{}
	h.Set("X-Request-ID", wbMessageID())
	h.Set("X-Client-Version", desktopVersionCN())
	h.Set("X-Client-Platform", "windows")
	h.Set("X-Client-Product", "WorkBuddy")
	if device {
		if token := wbDeviceToken(acc, t); token != "" {
			h.Set("X-Device-Token", token)
		}
	}
	return h
}

func applyWBDesktopAuth(h http.Header, acc *core.Account, t credTokens) {
	if token := strings.TrimSpace(t.AccessToken); token != "" {
		h.Set("Authorization", "Bearer "+token)
	}
	if uid := strings.TrimSpace(acc.UID); uid != "" {
		h.Set("X-User-Id", uid)
	}
	h.Set("X-Domain", chatXDomain)
}

// wbDesktopConfigHeaders matches wb L136/449/741/1089, without browser origins.
func wbDesktopDeviceTokenReady(acc *core.Account, t credTokens) bool {
	if acc != nil && acc.Opaque != nil {
		if ready, ok := acc.Opaque["deviceTokenReady"].(bool); ok {
			return ready
		}
	}
	// Without an explicit runtime marker, only a persisted SDK token proves that
	// token initialization has completed; an absent field is startup state.
	return strings.TrimSpace(t.DeviceToken) != ""
}

func wbDesktopConfigHeaders(acc *core.Account, t credTokens) http.Header {
	ready := wbDesktopDeviceTokenReady(acc, t)
	h := wbDesktopClientHeaders(acc, t, ready)
	applyWBDesktopAuth(h, acc, t)
	h.Set("Accept", "application/json, text/plain, */*")
	h.Set("User-Agent", realmUA)
	h.Set("X-Product", "SaaS")
	h.Set("X-Requested-With", "XMLHttpRequest")
	h.Set("Connection", "close")
	return h
}

// Refresh is not a chat request: live L6/163 contain no SDK or trace headers.
func wbDesktopRefreshHeaders(acc *core.Account, t credTokens) http.Header {
	h := wbDesktopClientHeaders(acc, t, wbDesktopDeviceTokenReady(acc, t))
	applyWBDesktopAuth(h, acc, t)
	h.Set("Accept", "application/json, text/plain, */*")
	h.Set("Content-Type", "application/json")
	h.Set("User-Agent", realmUA)
	h.Set("X-Product", "SaaS")
	h.Set("X-Refresh-Token", t.RefreshToken)
	h.Set("X-Auth-Refresh-Source", "plugin")
	h.Set("Connection", "keep-alive")
	return h
}

// wbDesktopBillingHeaders matches the personal summary/free calls wb L547/548.
func wbDesktopBillingHeaders(acc *core.Account, t credTokens) http.Header {
	h := wbDesktopAxiosHeaders(acc, t)
	h.Set("Accept-Language", "zh")
	return h
}

// Ambassador status (live L92) shares axios but has no language header.
func wbDesktopAxiosHeaders(acc *core.Account, t credTokens) http.Header {
	h := wbDesktopClientHeaders(acc, t, true)
	applyWBDesktopAuth(h, acc, t)
	h.Set("Accept", "application/json")
	h.Set("Content-Type", "application/json")
	h.Set("User-Agent", "axios/1.16.1")
	h.Set("Accept-Encoding", "gzip, compress, deflate, br")
	h.Set("Connection", "keep-alive")
	return h
}

func wbDesktopCheckinHeaders(acc *core.Account, t credTokens) http.Header {
	h := wbDesktopAxiosHeaders(acc, t)
	h.Set("User-Agent", wbDesktopElectronUA)
	return h
}

// Node fetch is observed for buddy/info (wb L72) and entitlement (live L61).
func wbDesktopNodeHeaders(acc *core.Account, t credTokens) http.Header {
	h := wbDesktopClientHeaders(acc, t, true)
	applyWBDesktopAuth(h, acc, t)
	h.Set("Accept", "application/json")
	h.Set("Content-Type", "application/json")
	h.Set("User-Agent", "node")
	h.Set("Accept-Language", "*")
	h.Set("Sec-Fetch-Mode", "cors")
	h.Set("Accept-Encoding", "br, gzip, deflate")
	h.Set("Connection", "keep-alive")
	return h
}

func wbDesktopRecommendHeaders(acc *core.Account, t credTokens) http.Header {
	h := wbDesktopClientHeaders(acc, t, true)
	applyWBDesktopAuth(h, acc, t)
	h.Set("Accept", "application/json, text/plain, */*")
	h.Set("User-Agent", desktopUA)
	h.Set("X-Product", "SaaS")
	h.Set("Connection", "keep-alive")
	return h
}

// Anonymous report batches (wb L26) have neither auth nor device/domain fields;
// authenticated batches (wb L31) have all four. The plugin keeps its own small
// event payload rather than fabricating the desktop's full telemetry stream.
func wbDesktopReportHeaders(acc *core.Account, t credTokens, authenticated bool) http.Header {
	h := wbDesktopClientHeaders(acc, t, authenticated)
	if authenticated {
		applyWBDesktopAuth(h, acc, t)
	}
	h.Set("Accept", "application/json, text/plain, */*")
	h.Set("Content-Type", "application/json;charset=UTF-8")
	h.Set("User-Agent", desktopUA)
	h.Set("X-Product", "SaaS")
	h.Set("Connection", "keep-alive")
	return h
}
