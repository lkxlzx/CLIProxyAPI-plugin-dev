package wb_intl

// WorkBuddy 国际版 core — fully independent (own endpoints, UA, headers, parse).
// Differs from wb_cn: intl UA version 5.9.4, X-Domain www.workbuddy.ai,
// never sends X-Device-Token, X-Private-Data=true, no caller_method.
const (
	realmBaseURL   = "https://www.workbuddy.ai"
	chatXDomain    = "www.workbuddy.ai"
	chatBaseURL    = "https://www.workbuddy.ai"
	billingBase    = "https://www.workbuddy.ai"
	desktopUA      = "WorkBuddy/5.9.4 workbuddy-ai/5.9.4 CLI/2.165.0"
	realmUA        = "WorkBuddy/5.9.4 workbuddy-ai/5.9.4 CLI/2.165.0"
	ideVersion     = "5.9.4"
	productName    = "workbuddy"
	realmDomain    = "www.workbuddy.ai"
	acceptLanguage = "en-US"

	openAISDKPackageVersion = "6.25.0"
	openAISDKRuntimeVersion = "v22.21.1"

	desktopClientVersionIntl = "5.9.4"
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
