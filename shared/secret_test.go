package shared
import "testing"
func TestIsSecretField(t *testing.T){
	secret:=[]string{"auth","accessToken","access_token","refreshToken","refresh_token","id_token","token","apiKey","api_key","secret","client_secret","session_key","security_token","dpop_private_key","code_verifier","password"}
	for _,k:=range secret{ if !IsSecretField(k){t.Errorf("%q should be secret",k)} }
	safe:=[]string{"uid","domain","expiresAt","realm","platform","product","nickname","label","disabled","priority","weight"}
	for _,k:=range safe{ if IsSecretField(k){t.Errorf("%q should NOT be secret",k)} }
}
