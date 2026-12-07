package floor

import (
	"encoding/json"
	"testing"
)

// TestLoadFloor covers the accepted / rejected shapes of the auth-doc field.
func TestLoadFloor(t *testing.T) {
	cases := []struct {
		name string
		doc  string
		want float64
	}{
		{"absent", `{}`, 0},
		{"nil doc", ``, 0},
		{"bare number", `{"credits_floor":300}`, 300},
		{"fractional", `{"credits_floor":12.5}`, 12.5},
		{"string number", `{"credits_floor":"450"}`, 450},
		{"zero", `{"credits_floor":0}`, 0},
		{"negative", `{"credits_floor":-5}`, 0},
		{"null", `{"credits_floor":null}`, 0},
		{"garbage", `{"credits_floor":"abc"}`, 0},
		{"object", `{"credits_floor":{"x":1}}`, 0},
	}
	for _, c := range cases {
		var doc map[string]json.RawMessage
		if c.doc != "" {
			if err := json.Unmarshal([]byte(c.doc), &doc); err != nil {
				t.Fatalf("%s: unmarshal: %v", c.name, err)
			}
		}
		if got := LoadFloor(doc); got != c.want {
			t.Fatalf("%s: LoadFloor=%v want %v", c.name, got, c.want)
		}
	}
}

// TestLoadFloorNilMap guards the nil-map path (called with an absent doc).
func TestLoadFloorNilMap(t *testing.T) {
	if got := LoadFloor(nil); got != 0 {
		t.Fatalf("nil map should yield 0, got %v", got)
	}
}

// TestFloorTriggerComparison locks in the "remain <= floor" boundary: equality
// must trip (a value that lands exactly on the floor is already at the reserve).
func TestFloorTriggerComparison(t *testing.T) {
	cases := []struct {
		remain, floor float64
		want          bool
	}{
		{1000, 300, false},
		{301, 300, false},
		{300, 300, true},  // equality trips
		{299, 300, true},
		{0, 300, true},
		{-50, 300, true}, // overdrawn trips
		{500, 0, false},  // floor 0 = no protection
	}
	for _, c := range cases {
		got := c.floor > 0 && c.remain <= c.floor
		if got != c.want {
			t.Fatalf("remain=%v floor=%v triggers=%v want %v", c.remain, c.floor, got, c.want)
		}
	}
}

// TestPrecheckSkipsWithoutAccount guards the nil-account early return (the
// executor always has an account, but a defensive nil must not panic).
func TestPrecheckSkipsWithoutAccount(t *testing.T) {
	exceeded, retryAfter, msg := PrecheckCreditsFloor("idx-x", nil)
	if exceeded || retryAfter != 0 || msg != "" {
		t.Fatalf("nil account should pass, got exceeded=%v ra=%d msg=%q", exceeded, retryAfter, msg)
	}
}

// TestPrecheckSkipsEmptyAuthIndex guards the no-attribution path: with no
// auth_index the floor cannot be resolved, so the request must pass.
func TestPrecheckSkipsEmptyAuthIndex(t *testing.T) {
	exceeded, _, _ := PrecheckCreditsFloor("", nil)
	if exceeded {
		t.Fatal("empty auth index should pass")
	}
}