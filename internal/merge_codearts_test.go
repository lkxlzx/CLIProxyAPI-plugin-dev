package internal

import (
	"encoding/json"
	"testing"
)

// A CodeArts STS rotation must survive the merge with the older on-disk
// document. The old document carries the SAME snake_case auth keys as the
// rotated credential (cloud_dragon_token / access_key_id / secret_access_key /
// expiration / refresh_token / refresh_expires_at / updated_at / ...); before
// credentialFieldKeys covered them, `cur` overwrote the fresh STS with the
// expired one, so ExpiresSoon stayed true, every poll refreshed again and the
// churned single-use refresh_token eventually failed ("refresh failed").
func TestMergePreservingManagedFieldsKeepsRotatedCodeArtsSTS(t *testing.T) {
	cur := []byte(`{
		"type":"codearts","provider":"codearts",
		"label":"old-label","note":"keep me","proxy_url":"http://127.0.0.1:7890",
		"disabled":false,
		"account":{"uid":"u-1","domain_id":"d-1","nickname":"nick"},
		"auth":{
			"access_key_id":"OLD_AK","secret_access_key":"OLD_SK",
			"cloud_dragon_token":"OLD_STS","expiration":"2026-12-25T10:00:00Z",
			"refresh_token":"OLD_RT","refresh_expires_at":100,
			"code_verifier":"OLD_CV","client_id":"codearts-agent",
			"dpop_private_key":{"kty":"EC","crv":"P-256","x":"OLD_X","y":"OLD_Y","d":"OLD_D"},
			"updated_at":100
		}
	}`)
	fresh := []byte(`{
		"type":"codearts","provider":"codearts",
		"label":"new-label",
		"auth":{
			"access_key_id":"NEW_AK","secret_access_key":"NEW_SK",
			"cloud_dragon_token":"NEW_STS","expiration":"2026-12-25T14:00:00Z",
			"refresh_token":"NEW_RT","refresh_expires_at":200,
			"code_verifier":"NEW_CV","client_id":"codearts-agent",
			"dpop_private_key":{"kty":"EC","crv":"P-256","x":"NEW_X","y":"NEW_Y","d":"NEW_D"},
			"updated_at":200
		}
	}`)
	out := MergePreservingManagedFields(cur, fresh)
	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatalf("bad json: %v", err)
	}
	auth, _ := doc["auth"].(map[string]any)
	for k, want := range map[string]any{
		"access_key_id":      "NEW_AK",
		"secret_access_key":  "NEW_SK",
		"cloud_dragon_token": "NEW_STS",
		"expiration":         "2026-12-25T14:00:00Z",
		"refresh_token":      "NEW_RT",
		"refresh_expires_at": float64(200),
		"code_verifier":      "NEW_CV",
		"updated_at":         float64(200),
	} {
		if auth[k] != want {
			t.Errorf("auth.%s = %v, want fresh %v", k, auth[k], want)
		}
	}
	dpop, _ := auth["dpop_private_key"].(map[string]any)
	if dpop["x"] != "NEW_X" || dpop["d"] != "NEW_D" {
		t.Errorf("dpop_private_key overwritten by old doc: %v", dpop)
	}
	// Non-credential fields from the on-disk doc must survive the merge.
	if doc["note"] != "keep me" {
		t.Errorf("note lost: %v", doc["note"])
	}
	if doc["proxy_url"] != "http://127.0.0.1:7890" {
		t.Errorf("proxy_url lost: %v", doc["proxy_url"])
	}
	if doc["label"] != "old-label" {
		t.Errorf("label should come from cur, got %v", doc["label"])
	}
	if _, ok := doc["account"]; !ok {
		t.Errorf("account block lost: %v", doc)
	}
}

// Flat (hub-export) CodeArts docs carry the STS fields at top level; they must
// also be taken from fresh, not from cur.
func TestMergePreservingManagedFieldsKeepsFlatCodeArtsSTS(t *testing.T) {
	cur := []byte(`{"type":"codearts","cloud_dragon_token":"OLD","expiration":"old","refresh_token":"OLD_RT","proxy_url":"p1"}`)
	fresh := []byte(`{"type":"codearts","cloud_dragon_token":"NEW","expiration":"new","refresh_token":"NEW_RT"}`)
	out := MergePreservingManagedFields(cur, fresh)
	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatalf("bad json: %v", err)
	}
	if doc["cloud_dragon_token"] != "NEW" || doc["expiration"] != "new" || doc["refresh_token"] != "NEW_RT" {
		t.Errorf("flat STS fields overwritten by cur: %v", doc)
	}
	if doc["proxy_url"] != "p1" {
		t.Errorf("proxy_url lost: %v", doc["proxy_url"])
	}
}
