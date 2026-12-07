package main

import (
	"embed"
	"encoding/base64"
)

//go:embed ui/preview/index.html ui/assets/workbuddy-icon.svg
var uiFS embed.FS

var pluginLogo = func() string {
	data, err := uiFS.ReadFile("ui/assets/workbuddy-icon.svg")
	if err != nil {
		return ""
	}
	return "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString(data)
}()
