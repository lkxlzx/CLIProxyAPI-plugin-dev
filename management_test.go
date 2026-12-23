package main

import (
	"strings"
	"testing"
)

func TestInjectPanelVersion(t *testing.T) {
	page := []byte("<html><head><title>x</title></head><body></body></html>")
	out := string(injectPanelVersion(page, "3.5.17"))
	if !strings.Contains(out, `<meta name="plugin-version" content="3.5.17">`) {
		t.Fatalf("meta not injected: %s", out)
	}
	// Idempotent: a second call replaces, never duplicates.
	out2 := string(injectPanelVersion([]byte(out), "3.5.18"))
	if strings.Count(out2, `name="plugin-version"`) != 1 || !strings.Contains(out2, `content="3.5.18"`) {
		t.Fatalf("version not replaced: %s", out2)
	}
}
