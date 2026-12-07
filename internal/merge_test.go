package internal

import (
	"encoding/json"
	"testing"
)

// MergePreservingManagedFields must keep the rotated credential's tokens while
// carrying plugin-managed side fields from the current on-disk doc — and must
// not drop the auth block when the fresh doc omits it (V3 #2/#23 edge).
func TestMergePreservingManagedFields(t *testing.T) {
	cur := []byte(`{"type":"workbuddy","provider":"workbuddy-cn","proxy_url":"socks5://1.2.3.4:1080","disabled":true,"auth":{"accessToken":"OLD","product":"vscode"}}`)
	fresh := []byte(`{"type":"workbuddy","provider":"workbuddy-cn","auth":{"accessToken":"NEW","refreshToken":"R2"}}`)
	out := MergePreservingManagedFields(cur, fresh)
	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatalf("bad json: %v", err)
	}
	// side fields from cur preserved
	if doc["proxy_url"] != "socks5://1.2.3.4:1080" {
		t.Errorf("proxy_url lost: %v", doc["proxy_url"])
	}
	if doc["disabled"] != true {
		t.Errorf("disabled lost: %v", doc["disabled"])
	}
	auth := doc["auth"].(map[string]any)
	// tokens from fresh
	if auth["accessToken"] != "NEW" {
		t.Errorf("token should be fresh, got %v", auth["accessToken"])
	}
	// product mirrored from cur
	if auth["product"] != "vscode" {
		t.Errorf("auth.product lost: %v", auth["product"])
	}

	// fresh with NO auth block → keep cur's auth entirely.
	fresh2 := []byte(`{"type":"workbuddy","provider":"workbuddy-cn"}`)
	out2 := MergePreservingManagedFields(cur, fresh2)
	var doc2 map[string]any
	if err := json.Unmarshal(out2, &doc2); err != nil {
		t.Fatalf("bad json2: %v", err)
	}
	if _, ok := doc2["auth"]; !ok {
		t.Errorf("auth block dropped when fresh lacks it")
	}
}
