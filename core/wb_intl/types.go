package wb_intl

// WorkBuddy 国际版 core — fully independent (own endpoints, UA, headers, parse).
// Desktop model profile verified against the 2026-12-10 INTL capture.
// X-Private-Data=true and X-Client-Product=workbuddy-ai are region-specific.
const (
	realmBaseURL   = "https://www.workbuddy.ai"
	chatXDomain    = "www.workbuddy.ai"
	chatBaseURL    = "https://www.workbuddy.ai"
	billingBase    = "https://www.workbuddy.ai"
	desktopUA      = "WorkBuddy/5.12.3 WorkBuddy/5.12.3 CLI/2.181.0"
	realmUA        = "workbuddy-ai/5.12.3 workbuddy-ai/5.12.3 CLI/2.181.0"
	ideVersion     = "5.9.4"
	productName    = "workbuddy"
	realmDomain    = "www.workbuddy.ai"
	acceptLanguage = "en-US"

	openAISDKPackageVersion = "7.39.0"
	openAISDKRuntimeVersion = "v22.21.1"

	desktopClientVersionIntl = "5.12.3"

	// billingUA is the axios default UA the desktop client uses on the credit
	// routes; it is NOT the agent string used on the model route.
	billingUA = "axios/1.16.1"
	// intlAcceptLanguage is what the credit routes send (Chinese desktop client).
	intlAcceptLanguage = "zh"
)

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
