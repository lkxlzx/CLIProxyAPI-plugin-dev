package floor

import (
	"errors"
	"testing"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

func TestFloorRejectsMissingAndMalformedValues(t *testing.T) {
	shared.InjectHost(func(method string, _ []byte) ([]byte, error) {
		t.Errorf("invalid floor reached %s", method)
		return nil, errors.New("unexpected host call")
	})
	defer shared.InjectHost(nil)
	for _, field := range []string{"", `,"floor":null`, `,"floor":"1,000"`, `,"floor":-1`, `,"floor":1e999`, `,"floor":false`} {
		if r := HandleCreditsFloorSet([]byte(`{"auth_index":"synthetic"` + field + `}`)); r.StatusCode != 400 {
			t.Fatalf("field %s: %d %s", field, r.StatusCode, r.Body)
		}
	}
}
