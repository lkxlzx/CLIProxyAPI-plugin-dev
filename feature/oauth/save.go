package oauth

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
)

// Providers retain completed logins for five minutes. Keep the public reply a
// little longer, never an Account, callback code, state or physical path.
const (
	loginReceiptTTL  = 6 * time.Minute
	maxLoginReceipts = 512
)

type loginCall struct {
	done        chan struct{}
	body        []byte
	matched     bool
	pendingAuto bool
}

var loginCalls = struct {
	sync.Mutex
	entries map[[32]byte]*loginCall
}{entries: make(map[[32]byte]*loginCall)}

func pollResponse(status, message string) internal.ManagementResponse {
	return internal.JSONResp(http.StatusOK, map[string]any{"status": status, "Status": status, "message": message, "Message": message})
}

// Serialize the provider exchange as well as the write. A manual callback
// arriving during an automatic pending poll must still get to submit its code.
func pollManagementLogin(prov core.Provider, oc core.OAuthCore, state string, metadata map[string]any) (internal.ManagementResponse, bool) {
	key := sha256.Sum256([]byte(string(prov) + "\x00" + state))
	code, _ := metadata["code"].(string)
	loginCalls.Lock()
	for loginCalls.entries[key] != nil {
		call := loginCalls.entries[key]
		loginCalls.Unlock()
		<-call.done
		if !call.pendingAuto || code == "" {
			return internal.JSONResp(http.StatusOK, json.RawMessage(call.body)), call.matched
		}
		loginCalls.Lock()
	}
	if len(loginCalls.entries) >= maxLoginReceipts {
		// Never evict a live receipt and replay a possibly spent credential.
		loginCalls.Unlock()
		return pollResponse("pending", "login queue busy"), true
	}
	call := &loginCall{done: make(chan struct{})}
	loginCalls.entries[key] = call
	loginCalls.Unlock()

	var retain bool
	defer func() {
		loginCalls.Lock()
		if retain {
			time.AfterFunc(loginReceiptTTL, func() {
				loginCalls.Lock()
				delete(loginCalls.entries, key)
				loginCalls.Unlock()
			})
		} else {
			delete(loginCalls.entries, key)
		}
		close(call.done)
		loginCalls.Unlock()
	}()
	result, err := oc.PollOAuth(state, metadata)
	var resp internal.ManagementResponse
	switch {
	case err != nil || result == nil || result.Status == "error":
		resp = pollResponse("error", "oauth login failed or expired")
	case result.Status == "pending":
		call.matched, call.pendingAuto = true, code == ""
		resp = pollResponse("pending", "waiting for browser authorization")
	case result.Status == "success" && result.Account != nil && result.Account.Provider == prov && strings.TrimSpace(result.Account.UID) != "":
		call.matched = true
		resp, retain = saveManagementLogin(result.Account)
	default:
		resp = pollResponse("error", "invalid oauth result")
	}
	call.body = bytes.Clone(resp.Body)
	return resp, call.matched
}

func saveFailed(unconfirmed bool) (internal.ManagementResponse, bool) {
	message := "save auth failed"
	if unconfirmed {
		message = "save auth not confirmed"
	}
	return internal.JSONResp(http.StatusOK, map[string]any{
		"status": "success", "Status": "success", "saved": false, "save_error": message,
		"message": message, "Message": message,
	}), unconfirmed
}

func saveManagementLogin(acc *core.Account) (internal.ManagementResponse, bool) {
	resp, err := internal.SaveManagedCredential(authNameFor(acc), acc, nil)
	if err != nil {
		return saveFailed(errors.Is(err, hostauth.ErrSaveUnconfirmed))
	}
	resp["status"], resp["Status"] = "success", "success"
	resp["message"], resp["Message"] = "login complete", "login complete"
	resp["saved"], resp["uid"], resp["provider"] = true, acc.UID, string(acc.Provider)
	return internal.JSONResp(http.StatusOK, resp), true
}
