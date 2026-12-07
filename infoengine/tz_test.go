package infoengine

import (
	"fmt"
	"os"
	"os/exec"
	"testing"
)

// TestTimeZoneIndependence re-runs TestIdleCreditsFresh in a subprocess with a
// forced timezone, so the CI (UTC) behavior is reproduced regardless of host TZ.
func TestTimeZoneIndependence(t *testing.T) {
	if os.Getenv("TZ_SUBPROC") == "1" {
		TestIdleCreditsFresh(t)
		return
	}
	for _, tz := range []string{"UTC", "Asia/Shanghai", "America/New_York"} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestIdleCreditsFresh$", "-test.v")
		cmd.Env = append(os.Environ(), "TZ="+tz, "TZ_SUBPROC=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("TZ=%s failed:\n%s", tz, out)
		}
		fmt.Printf("TZ=%s ok\n", tz)
	}
}
