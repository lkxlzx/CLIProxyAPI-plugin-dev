package codearts

import "os"
import "strings"

// Constants / endpoints (Huawei Cloud CodeArts snap gateway).
const (
	clientID     = "codearts-agent"
	pluginIdent  = "snap_AIIDE"
	pluginVer    = "5.2.0"
	redirectPath = "/oauth/callback"
)

var (
	snapHost    = envOr("WB_CODEARTS_SNAP_HOST", "https://snap-access.cn-north-4.myhuaweicloud.com")
	snapManager = envOr("WB_CODEARTS_SNAP_MANAGER", "")
	portalHost  = envOr("WB_CODEARTS_PORTAL_HOST", "https://codearts.huaweicloud.com/portal")
	stsHost     = envOr("WB_CODEARTS_STS_HOST", "https://sts.cn-north-4.myhuaweicloud.com")
)

const (
	epChat          = "/api/v2/chat/completions"
	epOAuthTokens   = "/v1/oauth2/tokens"
	epLoginTicket   = "/v1/login/ticket"
	epModelBuiltin  = "/v1/model/builtin"
	epAgentList     = "/v1/agent-center/agents/useragents"
	epAgentDetail   = "/v1/agent-center/agents/detail"
	epBenefitConfig = "/api/v1/gateway/config"
	epBenefitClaim  = "/api/v1/benefit/claim"
	epCreditList    = "/v1/ops/delivery"
	epCreditClaim   = "/v1/ops/claim"
	epCreditConfirm = "/v1/ops/confirm"
	epPackageInfo   = "/v1/statistics/plugin"
)

func envOr(key, fb string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fb
}

func snapManagerBase() string {
	if snapManager != "" {
		return snapManager
	}
	return snapHost + "/snap-manager"
}

// credTokens is the persisted CodeArts credential (STS AK/SK + refresh).
type credTokens struct {
	AccessKeyID     string `json:"access_key_id,omitempty"`
	SecretAccessKey string `json:"secret_access_key,omitempty"`
	SecurityToken   string `json:"cloud_dragon_token,omitempty"`
	Expiration      string `json:"expiration,omitempty"`
	RefreshToken    string `json:"refresh_token,omitempty"`
	// RefreshExpiresAt is the refresh_token's own expiry (unix seconds, ~30d).
	// This is the credential's real validity window — the STS `Expiration` above
	// is only the short-lived access token (~2h, auto-renewed). Surfaced to UI.
	RefreshExpiresAt int64  `json:"refresh_expires_at,omitempty"`
	CodeVerifier     string `json:"code_verifier,omitempty"`
	ClientID         string `json:"client_id,omitempty"`
	DPoPPrivateKey   *ecJWK `json:"dpop_private_key,omitempty"`
	UpdatedAt        int64  `json:"updated_at,omitempty"`
}
