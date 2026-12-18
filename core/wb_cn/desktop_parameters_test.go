package wb_cn

import (
	"encoding/json"
	"sync"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
)

const desktopParameterConfig = `{"code":0,"data":{"agents":[{"name":"cli","models":["capture-hy","capture-ds"]}],"models":[{"id":"capture-hy","temperature":0.9,"reasoning":{"supportedEfforts":["high"],"defaultEffort":"high","canDisableThinking":false}},{"id":"capture-ds","temperature":1,"reasoning":{"supportedEfforts":["high","max"],"defaultEffort":"max","canDisableThinking":true}}]}}`

func TestDesktopCatalogueConcurrentReplaceAndRead(t *testing.T) {
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				if _, err := (Core{}).ParseModels([]byte(desktopParameterConfig)); err != nil {
					t.Error(err)
					return
				}
				cnTemperatureFor("capture-hy")
				cnCanDisableThinking("capture-ds")
			}
		}()
	}
	wg.Wait()
	if v, ok := cnTemperatureFor("capture-hy"); !ok || v != 0.9 {
		t.Fatalf("catalogue temperature = %v, %v", v, ok)
	}
	// A refresh that removes the value must not retain the preceding catalogue.
	if _, err := (Core{}).ParseModels([]byte(`{"code":0,"data":{"agents":[{"name":"cli","models":["capture-hy"]}],"models":[{"id":"capture-hy"}]}}`)); err != nil {
		t.Fatal(err)
	}
	if _, ok := cnTemperatureFor("capture-hy"); ok {
		t.Fatal("stale temperature survived a catalogue replacement")
	}
}

func TestDesktopThinkingOffHonoursCatalogueWithoutChangingIDE(t *testing.T) {
	models, err := (Core{}).ParseModels([]byte(desktopParameterConfig))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ model, product, want string }{
		{"capture-hy", prodWorkBuddy, "high"},
		{"capture-ds", prodWorkBuddy, "none"},
		{"capture-hy", prodIDE, "none"},
	} {
		body := map[string]any{"model": tc.model, "reasoning_effort": "none"}
		applyModelParams(body, models, tc.product)
		if body["reasoning_effort"] != tc.want {
			t.Errorf("%s/%s effort = %v, want %s", tc.product, tc.model, body["reasoning_effort"], tc.want)
		}
	}
}

func TestDesktopAccountInfoSummaryAndIDECompatibility(t *testing.T) {
	c := Core{}
	acc := &core.Account{Provider: core.ProviderWBCN, UID: "summary-fixture", Opaque: map[string]any{"accessToken": "fixture", "product": "workbuddy"}}
	spec, err := c.SpecAccountInfo(acc)
	if err != nil {
		t.Fatal(err)
	}
	if spec.URL != "https://www.workbuddy.cn/billing/meter/get-user-resource-summary" || string(spec.Body) != "{}" {
		t.Fatalf("summary request = %s %s", spec.URL, spec.Body)
	}
	raw := []byte(`{"code":0,"data":{"SubscriptionPackageName":"fixture-pro","IsPaidUser":true,"TotalCredits":75,"Packages":[{"CycleTotalCapacity":100,"CycleRemainCapacity":75}],"CreditGroups":[]}}`)
	info, err := c.ParseAccountInfo(raw)
	if err != nil {
		t.Fatal(err)
	}
	if info.Credits == nil || info.Credits.Remain != 75 || info.Credits.Size != 100 || info.Package != "fixture-pro" || !info.PlanPaid {
		b, _ := json.Marshal(info)
		t.Fatalf("summary account = %s", b)
	}
	acc.Opaque["product"] = "ide"
	ide, err := c.SpecAccountInfo(acc)
	if err != nil {
		t.Fatal(err)
	}
	if ide.URL != billingBase+pathBillingUse {
		t.Fatalf("IDE legacy request changed: %s", ide.URL)
	}
	info, err = c.ParseAccountInfo([]byte(`{"code":0,"data":{"Response":{"Data":{"Accounts":[{"CycleCapacitySize":10,"CycleCapacityRemain":4}]}}}}`))
	if err != nil || info == nil || info.Credits.Remain != 4 {
		t.Fatalf("IDE legacy parser = %+v, %v", info, err)
	}
}

func TestCatalogueBusinessErrorKeepsLastSnapshot(t *testing.T) {
	if _, err := (Core{}).ParseModels([]byte(desktopParameterConfig)); err != nil {
		t.Fatal(err)
	}
	if _, err := (Core{}).ParseModels([]byte(`{"code":10001,"data":{}}`)); err == nil {
		t.Fatal("config business error accepted")
	}
	if v, ok := cnTemperatureFor("capture-hy"); !ok || v != 0.9 {
		t.Fatal("business error replaced last usable catalogue")
	}
}
