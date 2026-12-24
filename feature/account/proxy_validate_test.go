package account

import (
	"net/http"
	"testing"
)

// Invalid proxy URLs must be rejected BEFORE any host call (hostauth.GetAuth).
// These run without a host installed: a validation bug that lets an invalid
// value through would instead reach GetAuth and fail differently / panic.
func TestHandleAccountProxyRejectsInvalid(t *testing.T) {
	cases := []struct {
		name  string
		proxy string
	}{
		{"ftp scheme", "ftp://nope"},
		{"no host", "socks5://"},
		{"no scheme", "192.168.1.2:20010"},
		{"garbage", "not a url"},
		{"empty scheme with host", "://1.2.3.4:80"},
	}
	for _, c := range cases {
		body := []byte(`{"auth_index":"x","proxy_url":"` + c.proxy + `"}`)
		resp := HandleAccountProxy(body)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s (%q): want 400 got %d body=%s", c.name, c.proxy, resp.StatusCode, resp.Body)
		}
	}
}

func TestHandleAccountProxyRequiresField(t *testing.T) {
	// Omitting proxy_url must not clear a configured proxy.
	resp := HandleAccountProxy([]byte(`{"auth_index":"x"}`))
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("missing proxy_url status = %d, want 400", resp.StatusCode)
	}
}
