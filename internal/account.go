package internal

import (
	"encoding/base64"
	"encoding/json"
	"strings"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

var ErrNoProvider = &providerErr{}

type providerErr struct{}

func (*providerErr) Error() string { return "no provider" }

func AccountFromEntry(e hostauth.HostAuthEntry) (*core.Account, error) {
	raw, _, err := hostauth.GetAuth(e.AuthIndex)
	if err != nil {
		return nil, err
	}
	prov := ProvForAccountEntry(e, raw)
	if prov == "" {
		return nil, ErrNoProvider
	}
	acc, err := core.Dispatch(prov).ParseCredential(raw)
	if err != nil {
		return nil, err
	}
	acc.ProxyURL = shared.FirstNonEmpty(StringFromAuthRaw(raw, "proxy_url"), StringFromAuthRaw(raw, "proxy"))
	return acc, nil
}

func ProvForAccountEntry(e hostauth.HostAuthEntry, raw []byte) core.Provider {
	if p := hostauth.ProviderOfEntry(e); p != "" {
		return p
	}
	k := ProviderKeyFromStorage(raw)
	switch k {
	case "codearts":
		return core.ProviderCodeArts
	case "workbuddy-cn":
		return core.ProviderWBCN
	case "workbuddy":
		return core.ProviderWBIntl
	}
	return ""
}

func StringFromAuthRaw(raw []byte, key string) string {
	var doc map[string]json.RawMessage
	if json.Unmarshal(raw, &doc) != nil {
		return ""
	}
	var s string
	_ = json.Unmarshal(doc[key], &s)
	return strings.TrimSpace(s)
}

func ProviderRegion(p core.Provider) string {
	switch p {
	case core.ProviderWBCN:
		return "cn"
	case core.ProviderCodeArts:
		return "codearts"
	default:
		return "intl"
	}
}

func FindAccountEntry(idx string) (hostauth.HostAuthEntry, *core.Account, error) {
	raw, resp, err := hostauth.GetAuth(idx)
	if err != nil {
		return hostauth.HostAuthEntry{}, nil, err
	}
	e := hostauth.HostAuthEntry{AuthIndex: resp.AuthIndex, Name: resp.Name, Path: resp.Path, Provider: string(ProvForAccountEntry(hostauth.HostAuthEntry{Name: resp.Name}, raw))}
	acc, perr := core.Dispatch(ProvForAccountEntry(e, raw)).ParseCredential(raw)
	return e, acc, perr
}

func AcctStatus(e hostauth.HostAuthEntry) string {
	if e.Disabled {
		return "disabled"
	}
	if e.Status != "" {
		return e.Status
	}
	return "active"
}

// LastRequestFromEntry derives "last request" info from the host's unified
// request history (recent_requests buckets) + lifetime counters, so the panel
// reuses CPA's records instead of a plugin-side stats engine. Returns the most
// recent non-empty bucket's time label (HH:MM-HH:MM today) and whether any
// request was recorded at all.
func LastRequestFromEntry(e hostauth.HostAuthEntry) (lastAt string, hasAny bool) {
	hasAny = e.Success > 0 || e.Failed > 0
	// recent_requests is newest-last; scan backwards for the last active bucket.
	for i := len(e.RecentRequests) - 1; i >= 0; i-- {
		b := e.RecentRequests[i]
		if b.Success > 0 || b.Failed > 0 {
			return shared.Str(b.Time), true
		}
	}
	return "", hasAny
}

// ChatEndpointFor returns the upstream chat-completions URL for an account's
// provider so the detail panel can display it (codearts/wb credentials do not
// carry it in a uniform field). Hosts mirror the per-provider chat constants.
func ChatEndpointFor(acc *core.Account) string {
	if acc == nil {
		return ""
	}
	switch acc.Provider {
	case core.ProviderCodeArts:
		return "https://snap-access.cn-north-4.myhuaweicloud.com/api/v2/chat/completions"
	case core.ProviderWBCN:
		return "https://www.workbuddy.cn/v2/chat/completions"
	case core.ProviderWBIntl:
		return "https://www.workbuddy.ai/v2/chat/completions"
	}
	return ""
}

func ProviderKeyFromStorage(storage []byte) string {
	decoded := storage
	var asStr string
	if len(storage) > 0 && storage[0] == '"' {
		if json.Unmarshal(storage, &asStr) == nil {
			decoded = []byte(asStr)
		}
	}
	if len(decoded) > 0 && decoded[0] != '{' {
		if b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(decoded))); err == nil {
			decoded = b
		}
	}
	if len(decoded) == 0 {
		return ""
	}
	var doc struct {
		Type          string `json:"type"`
		Provider      string `json:"provider"`
		OAuthProvider string `json:"oauth_provider"`
	}
	if json.Unmarshal(decoded, &doc) != nil {
		if strings.Contains(strings.ToLower(string(decoded)), "codearts") {
			return "codearts"
		}
		return ""
	}
	// Two-pass: an EXPLICIT region marker wins over the generic product type.
	// OAuth CN credentials carry {"type":"workbuddy","provider":"workbuddy-cn"} —
	// `type` is the product family shared by CN and intl, `provider` is the real
	// region. A single in-order pass would hit `type:"workbuddy"` first and
	// misclassify CN as intl. So scan for codearts / workbuddy-cn across ALL
	// fields before falling back to the generic workbuddy → intl.
	fields := []string{doc.Provider, doc.OAuthProvider, doc.Type}
	for _, v := range fields {
		if strings.Contains(strings.ToLower(strings.TrimSpace(v)), "codearts") {
			return "codearts"
		}
	}
	for _, v := range fields {
		if strings.EqualFold(strings.TrimSpace(v), "workbuddy-cn") {
			return "workbuddy-cn"
		}
	}
	for _, v := range fields {
		if strings.EqualFold(strings.TrimSpace(v), "workbuddy") {
			return "workbuddy"
		}
	}
	return ""
}

// (providerFromRequest / firstNonEmptyStr removed: dead code — no internal caller.)
