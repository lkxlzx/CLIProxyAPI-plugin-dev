package wb_intl

import (
	"encoding/json"
	"testing"
)

// The daily-activity report event must mirror the captured client's
// chat_request_send payload: the real model id/name pair, max-mode flag, and
// the required userId. A fabricated model name is a risk-control signal.
func TestReportActivitySpecMatchesCapture(t *testing.T) {
	acc := intlTestAccount()
	spec, err := (Core{}).ReportActivitySpec(acc)
	if err != nil {
		t.Fatal(err)
	}
	if spec.Method != "POST" || spec.URL != "https://www.workbuddy.ai/v2/report" {
		t.Fatalf("spec = %s %s", spec.Method, spec.URL)
	}
	// Anonymous report profile (capture): no Authorization / X-User-Id.
	if spec.Headers.Get("Authorization") != "" || spec.Headers.Get("X-User-Id") != "" {
		t.Fatalf("report must be anonymous, got %v", spec.Headers)
	}
	if spec.Headers.Get("X-Client-Product") != "workbuddy-ai" || spec.Headers.Get("User-Agent") != desktopUA {
		t.Fatalf("report headers = %v", spec.Headers)
	}
	var events []map[string]any
	if err := json.Unmarshal(spec.Body, &events); err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 {
		t.Fatalf("events = %d", len(events))
	}
	ev := events[0]
	if ev["eventCode"] != "chat_request_send" {
		t.Fatalf("eventCode = %v", ev["eventCode"])
	}
	if ev["requestModelId"] != "deepseek-v4.1-flash" || ev["requestModelName"] != "Deepseek-V4.1-Flash" {
		t.Fatalf("model pair = %v / %v", ev["requestModelId"], ev["requestModelName"])
	}
	if ev["isMaxMode"] != true {
		t.Fatalf("isMaxMode = %v", ev["isMaxMode"])
	}
	if ev["agentName"] != "cli" || ev["agentType"] != "main" {
		t.Fatalf("agent = %v/%v", ev["agentName"], ev["agentType"])
	}
	if ev["userId"] != acc.UID {
		t.Fatalf("userId = %v want %s", ev["userId"], acc.UID)
	}
	for _, k := range []string{"conversationId", "requestId", "traceId", "rootRequestId", "parentConversationId"} {
		if s, _ := ev[k].(string); s == "" {
			t.Errorf("missing %s", k)
		}
	}
}
