package wb_cn

// WorkBuddy 国内版 core — fully independent (own endpoints, UA, headers, parse).
const (
	realmBaseURL   = "https://copilot.tencent.com" // realm login/config base
	chatXDomain    = "www.workbuddy.cn"            // chat X-Domain for CN workbuddy product
	chatBaseURL    = "https://www.workbuddy.cn"    // chat POST base (CN workbuddy product)
	billingBase    = "https://www.codebuddy.cn"    // billing/report base for CN
	// Live capture 2026-12-07 (WorkBuddy desktop 5.12.3): the UA repeats the
	// product token twice by design — that duplication is itself a fingerprint.
	desktopUA      = "WorkBuddy/5.12.3 WorkBuddy/5.12.3 CLI/2.181.0"
	realmUA        = "WorkBuddy/5.12.3 WorkBuddy/5.12.3 CLI/2.181.0"
	productName    = "workbuddy"
	realmDomain    = "copilot.tencent.com"
	acceptLanguage = "zh-CN"

	// Official OpenAI Node SDK fingerprint carried by the workbuddy desktop
	// client's embedded runtime (X-Stainless-* headers).
	//
	// Re-measured 2026-12-10 over 171 model requests: SDK 7.39.0 on node
	// v22.21.1. The desktop transport now forwards the SDK family instead of
	// stripping it, so these do reach the wire on model traffic.
	openAISDKPackageVersion = "7.39.0"
	openAISDKRuntimeVersion = "v22.21.1"

	// Product-scoped aliases: the IDE bundles a newer Node runtime than the
	// desktop client, so the two profiles stay separate constants.
	wbDesktopSDKPackageVersion = openAISDKPackageVersion
	wbDesktopSDKRuntimeVersion = openAISDKRuntimeVersion

	desktopClientVersionCN = "5.12.3"
)

func desktopVersionCN() string { return desktopClientVersionCN }

const (
	pathChat        = "/v2/chat/completions"
	pathConfig      = "/v3/config"
	pathAuthState   = "/v2/plugin/auth/state"
	pathAuthToken   = "/v2/plugin/auth/token"
	pathAuthAccount = "/v2/plugin/login/account"
	pathAuthRefresh = "/v2/plugin/auth/token/refresh"
	pathBillingUse  = "/v2/billing/meter/get-user-resource"
	pathBillingSumm = "/billing/meter/get-user-resource-summary"
	pathPaymentType = "/v2/billing/meter/get-payment-type"
)

// credTokens is the persisted WorkBuddy credential.
type credTokens struct {
	AccessToken  string `json:"accessToken"`
	RefreshToken string `json:"refreshToken"`
	ExpiresAt    int64  `json:"expiresAt"`
	Domain       string `json:"domain"`
	Realm        string `json:"realm"`
	Platform     string `json:"platform"`
	Product      string `json:"product"`
	DeviceToken  string `json:"deviceToken"`
	EnterpriseID string `json:"-"`
}
