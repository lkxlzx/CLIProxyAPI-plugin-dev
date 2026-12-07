package wb_cn

// products.go: per-product client identities for WorkBuddy CN. The official
// client family has four products (workbuddy desktop / vscode / ide / cli),
// each with a DIFFERENT UA, X-IDE-*, Accept/Encoding, body rule and endpoint.
// WorkBuddy correlates the account with the exact client; using the wrong
// product profile is a fingerprint mismatch. Ported from V2 client_identity.go.

import (
	"strings"
)

const (
	prodWorkBuddy = "workbuddy"
	prodVSCode    = "vscode"
	prodIDE       = "ide"
	prodCLI       = "cli"
)

// version constants (CN realm; live-captured 2026-12-07).
const (
	dVerCN = "5.12.3" // workbuddy desktop CN

	vscodeProductName    = "CodeBuddy"
	vscodePlatformName   = "VSCode"
	vscodeIDEVersion     = "1.119.0"
	vscodeProductVersion = "4.12.39997873"

	ideProductName      = "CodeBuddy"
	ideIDEType          = "CodeBuddyIDE"
	ideProductVersionCN = "4.12.4"

	cliVersionCN = "2.181.0"
)

// normalizeProduct maps credential spellings to a canonical product.
func normalizeProduct(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "vscode", "vsc", "plugin", "extension":
		return prodVSCode
	case "cli", "codebuddy", "codebuddy-code", "codebuddycode":
		return prodCLI
	case "ide", "codebuddy-ide", "codebuddyide":
		return prodIDE
	default:
		return prodWorkBuddy
	}
}

// productUA returns the User-Agent for a product in the CN realm.
func productUA(product string) string {
	switch normalizeProduct(product) {
	case prodVSCode:
		return vscodePlatformName + "/" + vscodeIDEVersion + " " + vscodeProductName + "/" + vscodeProductVersion
	case prodIDE:
		v := ideProductVersionCN
		return ideIDEType + "/" + v + " " + ideProductName + "/" + v
	case prodCLI:
		return "CLI/" + cliVersionCN + " CodeBuddy/" + cliVersionCN
	default:
		return desktopUA
	}
}

// productVertex is unused for wb (kept for symmetry/doc).

// chatEndpoint returns (baseURL, xDomain) for a product in the CN realm.
func chatEndpoint(product string) (baseURL, xDomain string) {
	switch normalizeProduct(product) {
	case prodVSCode:
		return "https://www.workbuddy.cn", "www.workbuddy.cn"
	case prodIDE:
		// CodeBuddy CN IDE posts to copilot.tencent.com, X-Domain www.codebuddy.cn.
		return "https://copilot.tencent.com", "www.codebuddy.cn"
	case prodCLI:
		return "https://www.workbuddy.cn", "www.workbuddy.cn"
	default:
		return "https://www.workbuddy.cn", "www.workbuddy.cn"
	}
}
