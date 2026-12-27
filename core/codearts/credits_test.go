package codearts

import "testing"

func TestParseCreditsDistinguishesExplicitZero(t *testing.T) {
	for _, tc := range []struct {
		name, body       string
		hasBalance, zero bool
		size, remain     float64
	}{
		{"zero", `{"metrics":[{"name":"usageTotalPackageCredit","package_credit_amount":0,"package_credit_used":0,"package_credit_remain":0}]}`, true, true, 0, 0},
		{"numeric strings", `{"metrics":[{"name":"usageTotalPackageCredit","package_credit_amount":"0.00","package_credit_used":"0","package_credit_remain":" 0 "}]}`, true, true, 0, 0},
		{"empty", `{}`, false, false, 0, 0},
		{"empty metric", `{"metrics":[{"name":"usageTotalPackageCredit"}]}`, false, false, 0, 0},
		{"wrong metric", `{"metrics":[{"name":"usageBasicPackageCredit","package_credit_amount":0,"package_credit_used":0,"package_credit_remain":0}]}`, false, false, 0, 0},
		{"missing", `{"metrics":[{"name":"usageTotalPackageCredit","package_credit_used":0,"package_credit_remain":0}]}`, false, false, 0, 0},
		{"null", `{"metrics":[{"name":"usageTotalPackageCredit","package_credit_amount":0,"package_credit_used":0,"package_credit_remain":null}]}`, false, false, 0, 0},
		{"malformed", `{"metrics":[{"name":"usageTotalPackageCredit","package_credit_amount":0,"package_credit_used":"0?","package_credit_remain":0}]}`, false, false, 0, 0},
		{"nonfinite", `{"metrics":[{"name":"usageTotalPackageCredit","package_credit_amount":0,"package_credit_used":0,"package_credit_remain":"NaN"}]}`, false, false, 0, 0},
		{"spent", `{"metrics":[{"name":"usageTotalPackageCredit","package_credit_amount":8,"package_credit_used":8,"package_credit_remain":0}]}`, true, false, 8, 0},
		{"unlimited", `{"metrics":[{"name":"usageTotalPackageCredit","package_credit_amount":-1,"package_credit_used":0,"package_credit_remain":-1}]}`, true, false, -1, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snap, err := (Core{}).ParseCredits([]byte(tc.body))
			if err != nil || snap == nil || snap.HasBalance() != tc.hasBalance || snap.ConfirmedZero != tc.zero || snap.Size != tc.size || snap.Remain != tc.remain {
				t.Fatalf("unexpected parsed credits %+v, err = %v", snap, err)
			}
		})
	}
}
