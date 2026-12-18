package wb_cn

import (
	"encoding/json"
	"testing"
)

func TestGrowthParseNoPanic(t *testing.T) {
	junk := []json.RawMessage{
		nil, json.RawMessage("null"), json.RawMessage("{}"), json.RawMessage("[]"),
		json.RawMessage(`{"tasks":[{"progress":123}]}`),
		json.RawMessage(`{"tasks":[{"progress":{"current":"x","target":null}}]}`),
		json.RawMessage(`{"results":"x"}`),
		json.RawMessage(`{"balance":"99999999999999999999"}`),
		json.RawMessage(`{"state":null,"record_id":1e300}`),
	}
	for _, in := range junk {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("PANIC int %q: %v", string(in), r)
				}
			}()
			_ = ParseGrowthTasks(in)
			_, _ = ParseGrowthAccept(in, []string{"a", "b"})
			_, _ = UnwrapGrowthData(in)
			_, _ = ParseCheckinStatus(in)
		}()
	}
}
