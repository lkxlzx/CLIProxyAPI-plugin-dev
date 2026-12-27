package health

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core/wb_cn"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/engine"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/hostauth"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/infoengine"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

type inspectionCore struct {
	wb_cn.Core
	url string
}

func (*inspectionCore) FetchModels(*core.Account, core.ModelDo) ([]core.ModelInfo, error) {
	return []core.ModelInfo{{ID: "synthetic", Credits: "0"}}, nil
}
func (c *inspectionCore) SpecChat(*core.Account, []byte, string, bool) (*engine.RequestSpec, error) {
	return &engine.RequestSpec{Method: "POST", URL: c.url, BucketKey: "synthetic"}, nil
}

func TestInspectionRejectsConcurrentTestsAndRecordsEveryResult(t *testing.T) {
	var calls atomic.Int32
	entered, release := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			close(entered)
			<-release
			w.WriteHeader(401)
		case 2:
			w.WriteHeader(429)
		case 3:
			_, _ = w.Write([]byte(`{"choices":[]}`))
		default:
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"OK"}}]}`))
		}
	}))
	defer srv.Close()
	prev := core.Dispatch(core.ProviderWBCN)
	core.Register(core.ProviderWBCN, &inspectionCore{url: srv.URL})
	defer core.Register(core.ProviderWBCN, prev)
	savedInfo := internal.Info
	internal.Info = infoengine.New(internal.Eng)
	defer func() { internal.Info = savedInfo }()
	entry := hostauth.HostAuthEntry{AuthIndex: "inspection-mock", Name: "workbuddy-cn-inspection.json", Provider: "workbuddy-cn"}
	shared.InjectHost(func(method string, _ []byte) ([]byte, error) {
		switch method {
		case "host.auth.list":
			return shared.OK(map[string]any{"files": []hostauth.HostAuthEntry{entry}})
		case "host.auth.get":
			return shared.OK(hostauth.HostAuthGetResp{Name: entry.Name, AuthIndex: entry.AuthIndex, JSON: json.RawMessage(`{"provider":"workbuddy-cn","auth":{"accessToken":"fixture"},"account":{"uid":"test-inspection"}}`)})
		}
		return nil, errors.New(method)
	})
	defer shared.InjectHost(nil)
	if _, err := internal.PanelAccountsFresh(); err != nil {
		t.Fatal(err)
	}
	body := shared.MustJSON(map[string]string{"auth_index": entry.AuthIndex})
	done := make(chan internal.ManagementResponse, 1)
	go func() { done <- HandleAccountTest(body) }()
	select {
	case <-entered:
	case early := <-done:
		t.Fatalf("no chat request: %s", early.Body)
	case <-time.After(5 * time.Second):
		close(release)
		<-done
		t.Fatal("timeout")
	}
	duplicate := HandleAccountTest(body)
	close(release)
	first := <-done
	if duplicate.StatusCode != 409 || calls.Load() != 1 || first.StatusCode != 200 {
		t.Fatalf("duplicate=%d calls=%d first=%s", duplicate.StatusCode, calls.Load(), first.Body)
	}
	for i, want := range []string{"auth", "quota", "error", "ok"} {
		if i > 0 {
			HandleAccountTest(body)
		}
		status, ok := internal.LookupRequestStatus(entry.AuthIndex, entry.ID)
		checked, hasCheck := internal.LastAccountCheck(entry.AuthIndex)
		if !ok || !hasCheck || checked.Before(status.Time) || status.Status != want {
			t.Fatalf("want %s, status=%+v, check=%s", want, status, checked)
		}
	}
}
