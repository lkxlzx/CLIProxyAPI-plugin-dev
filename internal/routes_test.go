package internal

import "testing"

func TestNormalizeProviderPath(t *testing.T) {
	cases := map[string]string{
		"/plugins/workbuddy/accounts":           "/plugins/accounts",
		"/plugins/workbuddy-cn/accounts/status": "/plugins/accounts/status",
		"/plugins/codearts/oauth/start":         "/plugins/oauth/start",
		"/plugins/workbuddy/growth/tasks":       "/plugins/growth/tasks",
		"/plugins/workbuddy/token-quota/reset":  "/plugins/token-quota/reset",
		"/plugins/models":                       "/plugins/models",
		"/plugins/workbuddy":                    "/plugins/workbuddy", // no trailing slash -> unchanged
	}
	for in, want := range cases {
		if got := NormalizeProviderPath(in); got != want {
			t.Errorf("NormalizeProviderPath(%q)=%q want %q", in, got, want)
		}
	}
}
