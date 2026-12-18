package wb_cn

import (
	_ "embed"
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
)

//go:embed testdata/desktop_http_20261210.json
var desktopHTTPFixtureJSON []byte

type capturedRequestFixture struct {
	Method            string            `json:"method"`
	URL               string            `json:"url"`
	Headers           map[string]string `json:"headers"`
	Body              json.RawMessage   `json:"body"`
	CapturedBodyBytes int               `json:"captured_body_bytes"`
	PluginReport      bool              `json:"plugin_report"`
	Sources           []string          `json:"sources"`
}

type capturedFixtureSet struct {
	SourceRows  map[string]int           `json:"source_rows"`
	MatchedRows int                      `json:"matched_rows"`
	Fixtures    []capturedRequestFixture `json:"fixtures"`
}

func TestWBDesktopCapturedHTTPReplay(t *testing.T) {
	var set capturedFixtureSet
	if err := json.Unmarshal(desktopHTTPFixtureJSON, &set); err != nil {
		t.Fatal(err)
	}
	if set.SourceRows["wb"] != 1682 || set.SourceRows["live"] != 188 {
		t.Fatalf("capture row counts = %v", set.SourceRows)
	}
	matched := 0
	for _, fixture := range set.Fixtures {
		matched += len(fixture.Sources)
		for _, source := range fixture.Sources {
			t.Run(source, func(t *testing.T) {
				replayCapturedRequest(t, fixture)
			})
		}
	}
	if matched != set.MatchedRows || matched != 385 {
		t.Fatalf("matched capture rows = %d, fixture says %d", matched, set.MatchedRows)
	}
}

func replayCapturedRequest(t *testing.T, fixture capturedRequestFixture) {
	t.Helper()
	wantURL, err := url.Parse(fixture.URL)
	if err != nil {
		t.Fatal(err)
	}
	wantHeaders := make(http.Header)
	for k, v := range fixture.Headers {
		wantHeaders.Set(k, v)
	}
	acc := desktopFixtureAccount(prodWorkBuddy)
	acc.Opaque["deviceToken"] = nil
	if wantHeaders.Get("X-Device-Token") != "" {
		acc.Opaque["deviceTokenReady"] = true
	} else {
		acc.Opaque["deviceTokenReady"] = false
	}
	tok, err := tokensOf(acc)
	if err != nil {
		t.Fatal(err)
	}

	var spec *engine.RequestSpec
	switch wantURL.Path {
	case pathConfig:
		spec, err = (Core{}).SpecModels(acc)
	case pathAuthRefresh:
		spec = &engine.RequestSpec{Method: "POST", URL: wbDesktopAPIBase(tok) + pathAuthRefresh,
			Headers: wbDesktopRefreshHeaders(acc, tok), Body: []byte("{}")}
	case creditsSummaryPath:
		spec = creditsSpec(acc, tok, creditsSummaryPath, nil, nil)
	case creditsFreePath:
		var capturedBody struct {
			SlicePeriodStartTime string `json:"SlicePeriodStartTime"`
		}
		var capturedJSON string
		if err := json.Unmarshal(fixture.Body, &capturedJSON); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(capturedJSON), &capturedBody); err != nil {
			t.Fatal(err)
		}
		day, err := time.ParseInLocation("2006-01-02 15:04:05", capturedBody.SlicePeriodStartTime, time.FixedZone("CST", 8*60*60))
		if err != nil {
			t.Fatal(err)
		}
		spec = wbDesktopFreeCreditsSpec(acc, tok, day)

	case checkinStatusPath, checkinActionPath:
		spec, err = checkinSpec(acc, wantURL.Path)
	case growthBuddyInfoPath, ambassadorStatusPath:
		spec, err = activitySpec(acc, tok, "GET", wantURL.Path, nil, nil), nil
	case cloudAgentEntitlePath:
		spec, err = cloudAgentSpec(acc, wantURL.Path)
	case recommendScenesPath, recommendQueriesPath:
		spec, err = recommendSpec(acc, wantURL.Path)
	case billingReportPath:
		authenticated := wantHeaders.Get("Authorization") != ""
		if !authenticated {
			spec, err = (Core{}).ReportActivitySpec(acc)
			if err != nil {
				t.Fatal(err)
			}
			spec.Headers = wbDesktopReportHeaders(acc, tok, false)
		} else {
			spec, err = (Core{}).ReportActivitySpec(acc)
		}
	default:
		t.Fatalf("unexpected fixture route %s", fixture.URL)
	}
	if err != nil {
		t.Fatal(err)
	}
	if spec.Method != fixture.Method {
		t.Errorf("method=%s want=%s", spec.Method, fixture.Method)
	}
	gotURL, err := url.Parse(spec.URL)
	if err != nil {
		t.Fatal(err)
	}
	if gotURL.Scheme != wantURL.Scheme || gotURL.Host != wantURL.Host || gotURL.EscapedPath() != wantURL.EscapedPath() || gotURL.RawQuery != wantURL.RawQuery {
		t.Errorf("URL=%s want=%s", spec.URL, fixture.URL)
	}
	assertCapturedHeaders(t, spec.Headers, wantHeaders, len(spec.Body), fixture.CapturedBodyBytes, fixture.PluginReport)
	assertCapturedHost(t, wantHeaders, wantURL.Host)
	assertCapturedBody(t, spec.Body, fixture.Body, fixture.PluginReport, fixture.CapturedBodyBytes)
}

func assertCapturedHeaders(t *testing.T, got, want http.Header, generatedBodyBytes, capturedBodyBytes int, pluginReport bool) {
	t.Helper()
	wantSpec := want.Clone()
	gotSpec := got.Clone()
	expectHost := wantSpec.Get("Host")
	wantSpec.Del("Host")
	gotSpec.Del("Host")
	wantLength := wantSpec.Get("Content-Length")
	if capturedBodyBytes == 0 {
		if wantLength != "" {
			t.Errorf("empty capture body has Content-Length=%q", wantLength)
		}
	} else if !isDecimal(wantLength) {
		t.Errorf("invalid captured Content-Length %q", wantLength)
	} else if parsed, _ := strconv.Atoi(wantLength); parsed != capturedBodyBytes {
		t.Errorf("captured Content-Length=%s body bytes=%d", wantLength, capturedBodyBytes)
	}
	gotSpec.Del("Content-Length")
	if generatedBodyBytes > 0 {
		gotSpec.Set("Content-Length", strconv.Itoa(generatedBodyBytes))
	}
	if pluginReport {
		// The plugin intentionally emits only its minimal event, not desktop
		// telemetry. The fixture still pins the original serialized byte count.
		if generatedBodyBytes == 0 {
			t.Error("plugin report has empty body")
		}
		wantSpec.Del("Content-Length")
		gotSpec.Del("Content-Length")
	} else if generatedBodyBytes != capturedBodyBytes {
		t.Errorf("generated body bytes=%d capture=%d", generatedBodyBytes, capturedBodyBytes)
	}
	for k, values := range wantSpec {
		if len(values) == 1 && values[0] == "<dynamic>" {
			if len(gotSpec.Values(k)) == 0 || gotSpec.Get(k) == "" {
				t.Errorf("captured dynamic credential/ID header %s is missing", k)
			}
			wantSpec[k] = gotSpec.Values(k)
		}
	}
	if !reflect.DeepEqual(gotSpec, wantSpec) {
		t.Errorf("header keys/static values differ\ngot  %v\nwant %v", gotSpec, wantSpec)
	}
	if expectHost == "" {
		t.Error("capture has no Host header")
	}
}

func assertCapturedHost(t *testing.T, headers http.Header, urlHost string) {
	t.Helper()
	if got := headers.Get("Host"); !strings.EqualFold(got, urlHost) {
		t.Errorf("Host=%q URL host=%q", got, urlHost)
	}
}

func assertCapturedBody(t *testing.T, got []byte, want json.RawMessage, pluginReport bool, capturedBodyBytes int) {
	t.Helper()
	if !pluginReport && len(got) != capturedBodyBytes {
		t.Errorf("generated body bytes=%d capture=%d", len(got), capturedBodyBytes)
	}
	if pluginReport {
		var events []map[string]any
		if err := json.Unmarshal(got, &events); err != nil {
			t.Fatal(err)
		}
		if len(events) != 1 || events[0]["eventCode"] != "chat_request_send" {
			t.Errorf("plugin report event contract changed: %s", got)
		}
		if capturedBodyBytes <= 0 {
			t.Error("captured report must have a serialized body")
		}
		return
	}
	if len(want) == 0 || string(want) == "null" {
		if len(got) != 0 {
			t.Errorf("body=%s want empty", got)
		}
		return
	}
	var capturedText string
	if err := json.Unmarshal(want, &capturedText); err != nil {
		t.Fatalf("capture body string not JSON: %v", err)
	}
	var gotJSON, wantJSON any
	if err := json.Unmarshal(got, &gotJSON); err != nil {
		t.Fatalf("generated body is invalid JSON: %v", err)
	}
	if err := json.Unmarshal([]byte(capturedText), &wantJSON); err != nil {
		t.Fatalf("captured request body is invalid JSON: %v", err)
	}
	if !reflect.DeepEqual(gotJSON, wantJSON) {
		t.Errorf("body mismatch\ngot  %s\nwant %s", got, capturedText)
	}
}

func isDecimal(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
