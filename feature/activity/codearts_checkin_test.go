package activity

import (
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
)

func TestCodeArtsCheckinCampaignFiltersNonCredit(t *testing.T) {
	credit := map[string]any{"type": "USER_LOGIN", "benefitUnit": "CREDIT"}
	if !internal.IsCodeArtsCheckinCampaign(credit) {
		t.Fatal("CREDIT campaign must count as check-in")
	}
	legacy := map[string]any{"type": "USER_LOGIN"} // older payload omits benefitUnit
	if !internal.IsCodeArtsCheckinCampaign(legacy) {
		t.Fatal("campaign with absent benefitUnit must count as check-in")
	}
	coupon := map[string]any{"type": "USER_LOGIN", "benefitUnit": "COUPON"}
	if internal.IsCodeArtsCheckinCampaign(coupon) {
		t.Fatal("non-credit campaign must not count as check-in")
	}
}

func TestCodeArtsBenefitCreditPrefersPending(t *testing.T) {
	item := map[string]any{"pendingTotalAmount": 88.0, "benefitAmount": 100.0}
	if got := codeartsBenefitCredit(item); got != 88 {
		t.Fatalf("pending preferred = %v want 88", got)
	}
	item = map[string]any{"benefitAmount": 100.0}
	if got := codeartsBenefitCredit(item); got != 100 {
		t.Fatalf("fallback = %v want 100", got)
	}
}

func TestCodeArtsCheckBizCode(t *testing.T) {
	if err := codeartsCheckBizCode([]byte(`{"code":0,"msg":"OK"}`), "claim"); err != nil {
		t.Fatalf("code 0 rejected: %v", err)
	}
	if err := codeartsCheckBizCode([]byte(`{}`), "confirm"); err != nil {
		t.Fatalf("empty envelope rejected: %v", err)
	}
	if err := codeartsCheckBizCode([]byte(``), "confirm"); err != nil {
		t.Fatalf("empty body rejected: %v", err)
	}
	if err := codeartsCheckBizCode([]byte(`{"code":1001,"msg":"already claimed"}`), "claim"); err == nil {
		t.Fatal("non-zero code accepted")
	}
	if err := codeartsCheckBizCode([]byte(`{"error_code":"APIG.0301","error_msg":"Unauthorized"}`), "confirm"); err == nil {
		t.Fatal("error envelope accepted")
	}
}
