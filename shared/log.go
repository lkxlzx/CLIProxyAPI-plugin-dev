package shared

// Log sends a structured entry through the host logger (best effort).
func Log(level, message string, fields map[string]any) {
	payload := map[string]any{"level": level, "message": message}
	if len(fields) > 0 {
		payload["fields"] = fields
	}
	_, _ = HostCall("host.log", MustJSON(payload))
}
