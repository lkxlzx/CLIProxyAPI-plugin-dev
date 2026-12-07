package wb_intl

// products.go: per-product client identities for WorkBuddy Intl (mirrors wb_cn
// with intl version numbers). Ported from V2 client_identity.go.

import "strings"

const (
	prodWorkBuddy = "workbuddy"
	prodVSCode    = "vscode"
	prodIDE       = "ide"
	prodCLI       = "cli"
)

const (
	vscodeProductName    = "CodeBuddy"
	vscodePlatformName   = "VSCode"
	vscodeIDEVersion     = "1.119.0"
	vscodeProductVersion = "4.12.39997873"

	ideProductName        = "CodeBuddy"
	ideIDEType            = "CodeBuddyIDE"
	ideProductVersionIntl = "4.12.2"

	cliVersionIntl = "2.182.0"
)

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

func productUA(product string) string {
	switch normalizeProduct(product) {
	case prodVSCode:
		return vscodePlatformName + "/" + vscodeIDEVersion + " " + vscodeProductName + "/" + vscodeProductVersion
	case prodIDE:
		// INTL IDE UA is single-segment: CodeBuddyIDE/4.12.2
		return ideIDEType + "/" + ideProductVersionIntl
	case prodCLI:
		return "CLI/" + cliVersionIntl + " CodeBuddy/" + cliVersionIntl
	default:
		return desktopUA
	}
}

func chatEndpoint(product string) (baseURL, xDomain string) {
	switch normalizeProduct(product) {
	case prodVSCode:
		return "https://www.workbuddy.ai", "www.workbuddy.ai"
	case prodIDE:
		return "https://www.workbuddy.ai", "www.workbuddy.ai"
	case prodCLI:
		return "https://www.workbuddy.ai", "www.workbuddy.ai"
	default:
		return "https://www.workbuddy.ai", "www.workbuddy.ai"
	}
}
