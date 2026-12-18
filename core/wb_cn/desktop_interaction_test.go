package wb_cn

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

type cnCaptureRelation struct{ forward, reverse map[string]string }

func resetCNDesktopSessions() {
	cnDesktopSessions.Lock()
	cnDesktopSessions.entries = make(map[string]*cnDesktopSession)
	cnDesktopSessions.Unlock()
}

func cnDesktopSpec(t *testing.T, acc *core.Account, session string, input map[string]any, model string) (*engine.RequestSpec, map[string]any) {
	t.Helper()
	payload, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := (Core{}).SpecChatWithSession(acc, payload, model, true, session)
	if err != nil {
		t.Fatal(err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(spec.Body))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := io.ReadAll(zr)
	_ = zr.Close()
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(plain, &body); err != nil {
		t.Fatal(err)
	}
	return spec, body
}

func uuidVersion(id string, version byte) bool {
	id = strings.ReplaceAll(id, "-", "")
	return len(id) == 32 && id[12] == version
}

func baggageValue(h http.Header, key string) string {
	for _, item := range strings.Split(h.Get("baggage"), ",") {
		k, v, ok := strings.Cut(item, "=")
		if ok && k == key {
			return v
		}
	}
	return ""
}

func TestWBDesktopSessionInteractionLifecycle(t *testing.T) {
	resetCNDesktopSessions()
	acc := cnTestAccount()
	first := map[string]any{"messages": []any{cnMsg("user", "plain first")}}
	s1, b1 := cnDesktopSpec(t, acc, "host-session-main", first, "deepseek-v4.1-flash")
	m1 := cnHarnessMeta(t, b1)
	if _, exists := b1["conversation_id"]; exists {
		t.Fatal("desktop wire body unexpectedly gained conversation_id")
	}
	if !uuidVersion(s1.Headers.Get("X-Conversation-ID"), '4') {
		t.Errorf("main conversation id = %q, want stable UUIDv4", s1.Headers.Get("X-Conversation-ID"))
	}
	if m1["stepIndex"] != float64(0) {
		t.Fatalf("first interaction stepIndex = %v, want 0", m1["stepIndex"])
	}

	loop := map[string]any{"messages": []any{
		cnMsg("user", "plain first"),
		map[string]any{"role": "assistant", "content": "calling", "tool_calls": []any{map[string]any{"id": "c1", "type": "function", "function": map[string]any{"name": "f", "arguments": "{}"}}}},
		map[string]any{"role": "tool", "tool_call_id": "c1", "content": "done"},
	}}
	s2, b2 := cnDesktopSpec(t, acc, "host-session-main", loop, "deepseek-v4.1-flash")
	m2 := cnHarnessMeta(t, b2)
	if s2.Headers.Get("X-Conversation-ID") != s1.Headers.Get("X-Conversation-ID") {
		t.Error("main conversation changed inside host session")
	}
	for _, key := range []string{"X-Conversation-Request-ID", "X-B3-TraceId", "X-B3-ParentSpanId"} {
		if s2.Headers.Get(key) != s1.Headers.Get(key) {
			t.Errorf("tool loop changed %s", key)
		}
	}
	if s2.Headers.Get("X-B3-SpanId") == s1.Headers.Get("X-B3-SpanId") || s2.Headers.Get("X-Request-ID") == s1.Headers.Get("X-Request-ID") {
		t.Error("per-request span/message IDs were reused in tool loop")
	}
	if m2["stepIndex"] != float64(1) {
		t.Errorf("tool loop stepIndex = %v, want 1", m2["stepIndex"])
	}
	prev, ok := m2["previous"].(map[string]any)
	if !ok || prev["conversationMessageId"] != s1.Headers.Get("X-Conversation-Message-ID") {
		t.Errorf("tool loop previous pointer = %v, want prior generated message ID %q", m2["previous"], s1.Headers.Get("X-Conversation-Message-ID"))
	}
	if m2["contextWindowId"] != m1["contextWindowId"] {
		t.Error("tool loop changed contextWindowId")
	}

	plainTurn := map[string]any{"messages": []any{cnMsg("user", "plain first"), cnMsg("assistant", "done"), cnMsg("user", "plain second")}}
	s3, b3 := cnDesktopSpec(t, acc, "host-session-main", plainTurn, "deepseek-v4.1-flash")
	m3 := cnHarnessMeta(t, b3)
	if s3.Headers.Get("X-Conversation-ID") != s1.Headers.Get("X-Conversation-ID") {
		t.Error("new user turn changed main conversation")
	}
	if s3.Headers.Get("X-Conversation-Request-ID") == s2.Headers.Get("X-Conversation-Request-ID") || s3.Headers.Get("X-B3-TraceId") == s2.Headers.Get("X-B3-TraceId") {
		t.Error("new user turn reused interaction identifiers")
	}
	if m3["stepIndex"] != float64(0) {
		t.Errorf("new turn stepIndex = %v, want 0", m3["stepIndex"])
	}
	if m3["contextWindowId"] != m2["contextWindowId"] {
		t.Error("plain-text new turn must reuse the context window, as captured")
	}
	if _, exists := m3["previousWindowId"]; exists {
		t.Error("plain-text new turn must not invent previousWindowId")
	}

	toolTurn := map[string]any{"messages": []any{
		cnMsg("user", "plain first"), cnMsg("assistant", "done"),
		cnMsg("user", "plain second"), cnMsg("assistant", "tool work"), cnMsg("tool", "result"),
		cnMsg("user", "after tool"),
	}}
	_, b4 := cnDesktopSpec(t, acc, "host-session-main", toolTurn, "deepseek-v4.1-flash")
	m4 := cnHarnessMeta(t, b4)
	if m4["stepIndex"] != float64(0) || m4["contextWindowId"] == m3["contextWindowId"] || m4["previousWindowId"] != m3["contextWindowId"] {
		t.Errorf("tool-following turn lifecycle = step %v, window %v, previous %v", m4["stepIndex"], m4["contextWindowId"], m4["previousWindowId"])
	}
}

func TestWBDesktopCompactTopicAndIsolation(t *testing.T) {
	resetCNDesktopSessions()
	acc := cnTestAccount()
	compact := map[string]any{"messages": []any{
		cnMsg("system", "s"),
		map[string]any{"role": "user", "content": "old compact text", "isCompactInternal": true, "skipRun": true, "agent": "cli"},
		cnMsg("user", "current question"),
	}}
	compactSpec, compactBody := cnDesktopSpec(t, acc, "compact-session", compact, "deepseek-v4.1-flash")
	if compactSpec.Headers.Get("X-Agent-Purpose") != "conversation:compact" || compactSpec.Headers.Get("X-Context-Compacted") != "auto" {
		t.Errorf("compact purpose/header = %q / %q", compactSpec.Headers.Get("X-Agent-Purpose"), compactSpec.Headers.Get("X-Context-Compacted"))
	}
	compactMeta := cnHarnessMeta(t, compactBody)
	if !uuidVersion(shared.Str(compactMeta["contextWindowId"]), '7') {
		t.Errorf("compact window = %v, want UUIDv7", compactMeta["contextWindowId"])
	}
	compactGrowth := cnGrowthEvent(t, compactBody)
	if compactGrowth == nil || compactGrowth["extra"].(map[string]any)["inputLength"] != float64(len("old compact textcurrent question")) {
		t.Errorf("compact growth event = %v", compactGrowth)
	}

	mainBody := map[string]any{"messages": []any{cnMsg("system", "s"), compact["messages"].([]any)[1], cnMsg("user", "current question"), cnMsg("assistant", "answer"), cnMsg("user", "next question")}}
	mainSpec, mainOut := cnDesktopSpec(t, acc, "compact-session", mainBody, "deepseek-v4.1-flash")
	mainMeta := cnHarnessMeta(t, mainOut)
	if mainSpec.Headers.Get("X-Agent-Purpose") != "conversation" || mainSpec.Headers.Get("X-Context-Compacted") != "" {
		t.Errorf("historical compact marker leaked into next purpose/header: %q / %q", mainSpec.Headers.Get("X-Agent-Purpose"), mainSpec.Headers.Get("X-Context-Compacted"))
	}
	if mainMeta["contextWindowId"] != compactMeta["contextWindowId"] {
		t.Error("topic/next plain turn polluted or rotated the compact window")
	}

	beforeTopic := map[string]any{"messages": []any{cnMsg("system", "Generate a title"), cnMsg("user", "<session>topic before main</session>")}}
	topicBefore, topicBeforeBody := cnDesktopSpec(t, acc, "topic-before", beforeTopic, "wb-lite")
	if topicBeforeSpecPurpose(topicBefore) != "conversation_topic" {
		t.Fatal("pre-main title request purpose is not topic")
	}
	topicMeta := cnHarnessMeta(t, topicBeforeBody)
	if _, ok := topicMeta["stepIndex"]; ok {
		t.Error("topic metadata unexpectedly contains stepIndex")
	}
	if !uuidVersion(topicBefore.Headers.Get("X-Conversation-ID"), '7') {
		t.Errorf("topic conversation id = %q, want temporary UUIDv7", topicBefore.Headers.Get("X-Conversation-ID"))
	}
	mainAfterTopic := map[string]any{"messages": []any{cnMsg("user", "topic before main")}}
	mainAfter, mainAfterBody := cnDesktopSpec(t, acc, "topic-before", mainAfterTopic, "deepseek-v4.1-flash")
	if mainAfter.Headers.Get("X-Conversation-ID") == topicBefore.Headers.Get("X-Conversation-ID") {
		t.Error("topic temporary conversation contaminated main conversation")
	}
	for _, key := range []string{"X-B3-TraceId", "X-B3-ParentSpanId"} {
		if mainAfter.Headers.Get(key) != topicBefore.Headers.Get(key) {
			t.Errorf("pre-main topic and main do not share %s", key)
		}
	}
	if mainAfter.Headers.Get("X-Conversation-Request-ID") == topicBefore.Headers.Get("X-Conversation-Request-ID") {
		t.Error("topic and main must use different wire conversation-request IDs")
	}
	if _, ok := cnHarnessMeta(t, mainAfterBody)["stepIndex"]; !ok {
		t.Error("main request after title has no stepIndex")
	}

	resetCNDesktopSessions()
	noSession1, _ := cnDesktopSpec(t, acc, "", map[string]any{"messages": []any{cnMsg("user", "isolated")}}, "deepseek-v4.1-flash")
	noSession2, _ := cnDesktopSpec(t, acc, "", map[string]any{"messages": []any{cnMsg("user", "isolated")}}, "deepseek-v4.1-flash")
	if noSession1.Headers.Get("X-Conversation-ID") == noSession2.Headers.Get("X-Conversation-ID") {
		t.Error("requests without host session unexpectedly shared a conversation")
	}
	otherAccount := cnTestAccount()
	otherAccount.UID = "other-account"
	other, _ := cnDesktopSpec(t, otherAccount, "shared-session", map[string]any{"messages": []any{cnMsg("user", "isolated")}}, "deepseek-v4.1-flash")
	accountA, _ := cnDesktopSpec(t, acc, "shared-session", map[string]any{"messages": []any{cnMsg("user", "isolated")}}, "deepseek-v4.1-flash")
	if other.Headers.Get("X-Conversation-ID") == accountA.Headers.Get("X-Conversation-ID") {
		t.Error("accounts unexpectedly shared a session conversation")
	}
}

func topicBeforeSpecPurpose(spec *engine.RequestSpec) string {
	return spec.Headers.Get("X-Agent-Purpose")
}

func TestWBDesktopMetadataPreservedAndLifecycleAligned(t *testing.T) {
	resetCNDesktopSessions()
	acc := cnTestAccount()
	const originalGrowth = `[{"eventCode":"chat_request_send","id":"official","extra":{"inputLength":17}}]`
	meta := map[string]any{"schemaVersion": 99, "harnessVersion": "caller", "extension": map[string]any{"keep": true}}
	metaRaw, _ := json.Marshal(meta)
	input := map[string]any{
		"messages":   []any{cnMsg("user", "metadata check")},
		"metadata":   map[string]any{"keep": "yes", "workbuddy": map[string]any{"conversation_id": "explicit", "interaction_id": "interaction-explicit", "trace_id": "trace-explicit", "parent_span_id": "parent-explicit", "prompt_id": "prompt-explicit", "client_send_time": "123", "context_window_id": "window-explicit", "step_index": 7}},
		"extra_vars": map[string]any{"growthEvent": originalGrowth, "harnessMetadata": string(metaRaw), "other": "preserve"},
	}
	spec, out := cnDesktopSpec(t, acc, "metadata-session", input, "deepseek-v4.1-flash")
	if spec.Headers.Get("X-Conversation-ID") != "explicit" || spec.Headers.Get("X-Conversation-Request-ID") != "interaction-explicit" || spec.Headers.Get("X-B3-TraceId") != "trace-explicit" || spec.Headers.Get("X-B3-ParentSpanId") != "parent-explicit" {
		t.Errorf("explicit lifecycle metadata/header mismatch: conv=%q convReq=%q trace=%q parent=%q", spec.Headers.Get("X-Conversation-ID"), spec.Headers.Get("X-Conversation-Request-ID"), spec.Headers.Get("X-B3-TraceId"), spec.Headers.Get("X-B3-ParentSpanId"))
	}
	if baggageValue(spec.Headers, "workbuddy.client_send_time") != "123" || baggageValue(spec.Headers, "codebuddy.conversation_request_id") != "prompt-explicit" {
		t.Errorf("explicit baggage controls were not applied: %q", spec.Headers.Get("baggage"))
	}
	outMeta := out["metadata"].(map[string]any)
	if outMeta["keep"] != "yes" {
		t.Errorf("unrelated metadata was dropped: %v", outMeta)
	}
	if _, leaked := outMeta["workbuddy"]; leaked {
		t.Errorf("local WorkBuddy controls leaked into request metadata: %v", outMeta)
	}
	extra := out["extra_vars"].(map[string]any)
	if extra["growthEvent"] != originalGrowth || extra["other"] != "preserve" {
		t.Errorf("official extra_vars changed: %v", extra)
	}
	outHarness := cnHarnessMeta(t, out)
	if outHarness["schemaVersion"] != float64(1) || outHarness["harnessVersion"] != cnHarnessVersion || outHarness["contextWindowId"] != "window-explicit" || outHarness["stepIndex"] != float64(7) {
		t.Errorf("lifecycle harness/header inputs mismatch: %v", outHarness)
	}
	if ext, ok := outHarness["extension"].(map[string]any); !ok || ext["keep"] != true {
		t.Errorf("unknown harness extension was dropped: %v", outHarness)
	}
}

func TestWBDesktopConcurrentSameInteraction(t *testing.T) {
	resetCNDesktopSessions()
	acc := cnTestAccount()
	const workers = 24
	var wg sync.WaitGroup
	results := make(chan *engine.RequestSpec, workers)
	errors := make(chan error, workers)
	payload, _ := json.Marshal(map[string]any{"messages": []any{cnMsg("user", "same prompt")}})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			spec, err := (Core{}).SpecChatWithSession(acc, payload, "deepseek-v4.1-flash", true, "parallel-session")
			if err != nil {
				errors <- err
				return
			}
			results <- spec
		}()
	}
	wg.Wait()
	close(results)
	close(errors)
	for err := range errors {
		t.Fatal(err)
	}
	var conv, convReq, trace, parent string
	messages, spans := map[string]bool{}, map[string]bool{}
	for spec := range results {
		h := spec.Headers
		if conv == "" {
			conv, convReq, trace, parent = h.Get("X-Conversation-ID"), h.Get("X-Conversation-Request-ID"), h.Get("X-B3-TraceId"), h.Get("X-B3-ParentSpanId")
		} else if conv != h.Get("X-Conversation-ID") || convReq != h.Get("X-Conversation-Request-ID") || trace != h.Get("X-B3-TraceId") || parent != h.Get("X-B3-ParentSpanId") {
			t.Fatal("concurrent requests split one session/interaction lifecycle")
		}
		if messages[h.Get("X-Conversation-Message-ID")] || spans[h.Get("X-B3-SpanId")] {
			t.Fatal("concurrent request IDs were reused")
		}
		messages[h.Get("X-Conversation-Message-ID")] = true
		spans[h.Get("X-B3-SpanId")] = true
	}
	if len(messages) != workers || len(spans) != workers {
		t.Fatalf("unique per-request ids = %d messages / %d spans, want %d", len(messages), len(spans), workers)
	}
}

func TestWBDesktopOriginalCaptureReplay(t *testing.T) {
	captureRoot := os.Getenv("WB_CN_CAPTURE_ROOT")
	if captureRoot == "" {
		_, file, _, ok := runtime.Caller(0)
		if !ok {
			t.Fatal("runtime.Caller could not locate package directory")
		}
		captureRoot = filepath.Join(filepath.Dir(file), "..", "..", "cap", "wb")
	}
	capturePath := filepath.Join(captureRoot, "http-20261210.jsonl")
	f, err := os.Open(capturePath)
	if err != nil {
		t.Skipf("original WB capture unavailable: %v", err)
	}
	defer f.Close()
	resetCNDesktopSessions()

	checkRelation := func(t *testing.T, label, source, target string, r *cnCaptureRelation) {
		t.Helper()
		if source == "" || target == "" {
			t.Fatalf("%s ID missing: source=%q target=%q", label, source, target)
		}
		if prior := r.forward[source]; prior != "" && prior != target {
			t.Errorf("%s split one captured ID %q into %q and %q", label, source, prior, target)
		}
		if prior := r.reverse[target]; prior != "" && prior != source {
			t.Errorf("%s merged captured IDs %q and %q into %q", label, prior, source, target)
		}
		r.forward[source], r.reverse[target] = target, source
	}
	var catalogue []core.ModelInfo
	readCapture := func() []map[string]any {
		t.Helper()
		data, err := io.ReadAll(f)
		if err != nil {
			t.Fatal(err)
		}
		var rows []map[string]any
		for _, line := range bytes.Split(data, []byte("\n")) {
			if len(bytes.TrimSpace(line)) == 0 {
				continue
			}
			var row map[string]any
			if err := json.Unmarshal(line, &row); err != nil {
				t.Fatalf("capture JSONL parse: %v", err)
			}
			if shared.Str(row["path"]) == "/v3/config" && len(catalogue) == 0 {
				catalogue, err = (Core{}).ParseModels([]byte(shared.Str(row["resp_body"])))
				if err != nil {
					t.Fatal(err)
				}
			}
			if strings.Contains(shared.Str(row["path"]), "/v2/chat/completions") {
				body, ok := row["req_body"].(string)
				var parsed map[string]any
				if !ok || json.Unmarshal([]byte(body), &parsed) != nil {
					continue
				}
				rows = append(rows, row)
			}

		}
		return rows
	}
	rows := readCapture()
	if len(rows) != 170 {
		t.Fatalf("original capture contains %d parseable chat bodies, want 170", len(rows))
	}
	acc := cnTestAccount()
	acc.Models = catalogue
	if len(catalogue) == 0 {
		t.Fatal("capture catalogue missing")
	}
	relations := map[string]*cnCaptureRelation{}
	prevMessage := map[string]string{}
	seenGrowth := 0
	purposeCounts := map[string]int{}
	dynamicHeaders := map[string]bool{
		"host": true, "connection": true, "content-length": true, "accept-encoding": true,
		"authorization": true, "x-device-token": true,

		"x-conversation-id": true, "x-conversation-request-id": true, "x-root-request-id": true,
		"x-conversation-message-id": true, "x-request-id": true, "x-agent-purpose": true,
		"x-agent-type": true, "x-context-compacted": true, "x-trace-id": true,
		"x-b3-traceid": true, "x-b3-spanid": true, "x-b3-parentspanid": true,
		"x-b3-sampled": true, "traceparent": true, "b3": true, "baggage": true,
	}
	for rowIndex, row := range rows {
		var input map[string]any
		if err := json.Unmarshal([]byte(shared.Str(row["req_body"])), &input); err != nil {
			t.Fatalf("capture row %d body parse: %v", rowIndex, err)
		}
		if _, exists := input["conversation_id"]; exists {
			t.Errorf("capture row %d unexpectedly includes conversation_id", rowIndex)
		}
		rawHeaderRows, _ := row["req_headers"].([]any)
		rawHeaders := make(http.Header)
		for _, raw := range rawHeaderRows {
			pair, _ := raw.([]any)
			if len(pair) == 2 {
				rawHeaders.Add(shared.Str(pair[0]), shared.Str(pair[1]))
			}
		}
		baggage := rawHeaders.Get("baggage")
		session := baggageValue(rawHeaders, "codebuddy.session_id")
		if session == "" {
			t.Fatalf("capture row %d missing host-session baggage anchor: %q", rowIndex, baggage)
		}
		model := shared.Str(input["model"])
		purpose := rawHeaders.Get("X-Agent-Purpose")
		purposeCounts[purpose]++
		// The official event is removed only in the replay copy so generated
		// growthEvent presence and inputLength can be checked against the capture.
		wantGrowth := cnGrowthEvent(t, input)
		if wantGrowth != nil {
			seenGrowth++
		}
		metaIn := cnHarnessMeta(t, input)
		if extra, ok := input["extra_vars"].(map[string]any); ok {
			delete(extra, "growthEvent")
			delete(extra, "harnessMetadata")
		}
		if uid := rawHeaders.Get("X-User-Id"); uid != "" {
			acc.UID = uid
		}
		spec, output := cnDesktopSpec(t, acc, session, input, model)
		if got := spec.Headers.Get("X-Agent-Purpose"); got != purpose {
			t.Errorf("capture row %d purpose = %q, want %q", rowIndex, got, purpose)
		}
		for key, values := range rawHeaders {
			k := strings.ToLower(key)
			if dynamicHeaders[k] || strings.HasPrefix(k, "sec-") || strings.HasPrefix(k, "proxy-") || k == "transfer-encoding" || k == "upgrade" {
				continue
			}
			got := spec.Headers.Get(key)
			if len(values) > 0 && got != values[0] {
				t.Errorf("capture row %d static header %s = %q, want %q", rowIndex, key, got, values[0])
			}
		}
		for _, key := range []string{"model", "stream", "stream_options", "reasoning_effort", "cache_retention", "reasoning_summary", "verbosity", "temperature", "max_tokens", "tools"} {
			want, hasWant := input[key]
			got, hasGot := output[key]
			if hasWant != hasGot || hasWant && !reflect.DeepEqual(want, got) {
				t.Errorf("capture row %d body parameter %s = %#v (present=%v), want %#v (present=%v)", rowIndex, key, got, hasGot, want, hasWant)
			}
		}
		if _, has := output["conversation_id"]; has {
			t.Errorf("capture row %d replay body gained conversation_id", rowIndex)
		}
		metaOut := cnHarnessMeta(t, output)
		for _, key := range []string{"schemaVersion", "harnessVersion", "stepIndex"} {
			if !reflect.DeepEqual(metaIn[key], metaOut[key]) {
				t.Errorf("capture row %d harness %s = %v, want %v", rowIndex, key, metaOut[key], metaIn[key])
			}
		}
		checkRelation(t, "conversation", rawHeaders.Get("X-Conversation-ID"), spec.Headers.Get("X-Conversation-ID"), relationFor(relations, "conversation"))
		checkRelation(t, "wire interaction", rawHeaders.Get("X-Conversation-Request-ID"), spec.Headers.Get("X-Conversation-Request-ID"), relationFor(relations, "wire-interaction"))
		checkRelation(t, "trace", rawHeaders.Get("X-B3-TraceId"), spec.Headers.Get("X-B3-TraceId"), relationFor(relations, "trace"))
		checkRelation(t, "parent", rawHeaders.Get("X-B3-ParentSpanId"), spec.Headers.Get("X-B3-ParentSpanId"), relationFor(relations, "parent"))
		checkRelation(t, "message", rawHeaders.Get("X-Conversation-Message-ID"), spec.Headers.Get("X-Conversation-Message-ID"), relationFor(relations, "message"))
		checkRelation(t, "session baggage", baggageValue(rawHeaders, "codebuddy.session_id"), baggageValue(spec.Headers, "codebuddy.session_id"), relationFor(relations, "session"))
		if purpose != "conversation_topic" {
			trace := spec.Headers.Get("X-B3-TraceId")
			step := shared.ToInt(metaOut["stepIndex"])
			previous := prevMessage[trace]
			gotPrev, hasPrev := metaOut["previous"].(map[string]any)
			if step == 0 && hasPrev {
				t.Errorf("capture row %d first step carries previous pointer %v", rowIndex, gotPrev)
			}
			if step > 0 && (!hasPrev || gotPrev["conversationMessageId"] != previous) {
				t.Errorf("capture row %d previous pointer = %v, want prior generated message %q", rowIndex, metaOut["previous"], previous)
			}
			prevMessage[trace] = spec.Headers.Get("X-Conversation-Message-ID")
		}
		gotGrowth := cnGrowthEvent(t, output)
		if wantGrowth == nil && gotGrowth != nil {
			t.Errorf("capture row %d unexpectedly generated growthEvent", rowIndex)
		}
		if wantGrowth != nil {
			if gotGrowth == nil {
				t.Errorf("capture row %d failed to generate growthEvent", rowIndex)
			} else {
				wantExtra, _ := wantGrowth["extra"].(map[string]any)
				gotExtra, _ := gotGrowth["extra"].(map[string]any)
				if gotExtra["inputLength"] != wantExtra["inputLength"] {
					t.Errorf("capture row %d growth inputLength = %v, want %v", rowIndex, gotExtra["inputLength"], wantExtra["inputLength"])
				}
			}
		}
	}
	if seenGrowth != 8 {
		t.Errorf("capture has %d first-call growth events, want 8", seenGrowth)
	}
	if purposeCounts["conversation:compact"] != 1 || purposeCounts["conversation_topic"] != 2 {
		t.Errorf("capture purpose distribution = %v", purposeCounts)
	}
}

func relationFor(relations map[string]*cnCaptureRelation, key string) *cnCaptureRelation {
	if relations[key] == nil {
		relations[key] = &cnCaptureRelation{forward: map[string]string{}, reverse: map[string]string{}}
	}
	return relations[key]
}
