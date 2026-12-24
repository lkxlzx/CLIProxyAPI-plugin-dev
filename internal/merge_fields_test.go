package internal

import (
	"encoding/json"
	"testing"
)

func TestMergePreservingManagedFieldsKeepsAllNonCredentialFields(t *testing.T) {
	cur := []byte(`{"type":"workbuddy","provider":"workbuddy-cn","proxy_url":"socks5://1.2.3.4:1080","proxy":"socks5://old:1080","disabled":true,"credits_floor":42,"note":"keep me","token_quota":{"enabled":true},"sched_auto_priority":20,"custom_field":{"x":1},"auth":{"accessToken":"OLD","refreshToken":"R_OLD","product":"vscode","domain":"www.codebuddy.cn"}}`)
	fresh := []byte(`{"type":"workbuddy","provider":"workbuddy-cn","auth":{"accessToken":"NEW","refreshToken":"R_NEW","product":"workbuddy"}}`)
	out := MergePreservingManagedFields(cur, fresh)
	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatalf("bad json: %v", err)
	}
	for _, k := range []string{"proxy_url", "proxy", "disabled", "credits_floor", "note", "token_quota", "sched_auto_priority", "custom_field"} {
		if _, ok := doc[k]; !ok {
			t.Errorf("managed field %q lost: %v", k, doc)
		}
	}
	if doc["credits_floor"] != float64(42) || doc["note"] != "keep me" {
		t.Errorf("managed values changed: floor=%v note=%v", doc["credits_floor"], doc["note"])
	}
	auth, _ := doc["auth"].(map[string]any)
	if auth["accessToken"] != "NEW" || auth["refreshToken"] != "R_NEW" {
		t.Errorf("fresh tokens not retained: %v", auth)
	}
	if auth["product"] != "vscode" || auth["domain"] != "www.codebuddy.cn" {
		t.Errorf("auth metadata not preserved: %v", auth)
	}
}
