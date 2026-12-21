package codearts

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestRefreshTokenRotatesExpiration is the end-to-end check for the STS
// auto-renew path: a refresh must (a) install the NEW expiration, (b) write it
// into acc.Raw so the caller can persist it, and (c) leave ExpiresSoon false
// afterwards (otherwise every tick would refresh again).
func TestRefreshTokenRotatesExpiration(t *testing.T) {
	oldExp := time.Now().Add(-10 * time.Minute) // already expired
	newExp := time.Now().Add(2 * time.Hour)     // fresh from upstream

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != epOAuthTokens {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"refresh_token": "rt-new",
			"credentials": map[string]any{
				"access_key_id":     "ak-new",
				"secret_access_key": "sk-new",
				"security_token":    "st-new",
				"expiration":        newExp.Format(time.RFC3339),
			},
		})
	}))
	defer srv.Close()

	prev := stsHost
	stsHost = srv.URL
	defer func() { stsHost = prev }()

	jwk := func() ecJWK {
		key, err := generateKeyPair()
		if err != nil {
			t.Fatalf("generate key: %v", err)
		}
		return jwkFromKey(key)
	}()
	raw, _ := json.Marshal(map[string]any{
		"type": "codearts", "provider": "codearts",
		"auth": map[string]any{
			"access_key_id": "ak", "secret_access_key": "sk", "cloud_dragon_token": "st",
			"expiration":       oldExp.Format(time.RFC3339),
			"refresh_token":    "rt-old",
			"dpop_private_key": jwk,
			"code_verifier":    "verifier",
			"client_id":        clientID,
			"updated_at":       oldExp.Add(-2 * time.Hour).Unix(),
		},
		"account": map[string]any{"uid": "u1", "domain_id": "d1"},
	})
	acc, err := (Core{}).ParseCredential(raw)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if !(Core{}).ExpiresSoon(acc) {
		t.Fatal("precondition: expired token should be ExpiresSoon")
	}

	if err := (Core{}).RefreshToken(acc); err != nil {
		t.Fatalf("RefreshToken: %v", err)
	}

	// (a) in-memory opaque must carry the new expiration
	exp, ok := expiresAt(acc)
	if !ok {
		t.Fatal("expiresAt unparsable after refresh")
	}
	if time.Until(exp) < 90*time.Minute {
		t.Fatalf("expiration not rotated: got %v (remain %v)", exp, time.Until(exp))
	}
	// (b) acc.Raw must contain the rotated credentials — this is what the caller persists
	var doc map[string]any
	if err := json.Unmarshal(acc.Raw, &doc); err != nil {
		t.Fatalf("acc.Raw invalid: %v", err)
	}
	auth, _ := doc["auth"].(map[string]any)
	if fmt.Sprint(auth["cloud_dragon_token"]) != "st-new" {
		t.Fatalf("Raw not updated: security_token=%v", auth["cloud_dragon_token"])
	}
	if fmt.Sprint(auth["refresh_token"]) != "rt-new" {
		t.Fatalf("Raw refresh_token not rotated: %v", auth["refresh_token"])
	}
	// (c) a re-parsed credential (what the next tick reads from disk) must be fresh
	reparsed, perr := (Core{}).ParseCredential(acc.Raw)
	if perr != nil {
		t.Fatalf("re-parse persisted Raw: %v", perr)
	}
	if (Core{}).ExpiresSoon(reparsed) {
		t.Fatal("re-parsed credential still reports ExpiresSoon — auto-renew would loop")
	}
}

// TestRefreshTokenLegacyCredentialFallback covers the legacy `credential`
// envelope ({access, secret, securitytoken, expires_at}): reading only the
// modern `credentials` object surfaced a valid rotation as "no security_token".
func TestRefreshTokenLegacyCredentialFallback(t *testing.T) {
	newExp := time.Now().Add(2 * time.Hour)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"refresh_token": "rt-legacy-new",
			"credential": map[string]any{
				"access":        "ak-legacy",
				"secret":        "sk-legacy",
				"securitytoken": "st-legacy",
				"expires_at":    newExp.Format(time.RFC3339),
			},
		})
	}))
	defer srv.Close()
	prev := stsHost
	stsHost = srv.URL
	defer func() { stsHost = prev }()

	key, err := generateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{
		"type": "codearts", "provider": "codearts",
		"auth": map[string]any{
			"access_key_id": "ak", "secret_access_key": "sk", "cloud_dragon_token": "st",
			"expiration":       time.Now().Add(-time.Hour).Format(time.RFC3339),
			"refresh_token":    "rt-old",
			"dpop_private_key": jwkFromKey(key),
			"code_verifier":    "verifier", "client_id": clientID,
			"updated_at": time.Now().Add(-3 * time.Hour).Unix(),
		},
		"account": map[string]any{"uid": "u-legacy", "domain_id": "d-legacy"},
	})
	acc, err := (Core{}).ParseCredential(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := (Core{}).RefreshToken(acc); err != nil {
		t.Fatalf("RefreshToken legacy envelope: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(acc.Raw, &doc); err != nil {
		t.Fatal(err)
	}
	auth, _ := doc["auth"].(map[string]any)
	if auth["cloud_dragon_token"] != "st-legacy" || auth["refresh_token"] != "rt-legacy-new" || auth["access_key_id"] != "ak-legacy" {
		t.Fatalf("legacy refresh not persisted: %+v", auth)
	}
}
