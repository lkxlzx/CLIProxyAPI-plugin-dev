package account

import (
	"strings"
	"testing"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
)

func TestCSVUsageResponse(t *testing.T) {
	win := internal.ResolveUsageRange("7d", "", "", time.Date(2026, 12, 23, 10, 0, 0, 0, time.FixedZone("CST", 8*3600)))
	rows := []internal.UsageRow{
		{Time: "2026-12-23 03:00:28", Type: "consume", Note: "写日记", Amount: -8.16999999, Model: "deepseek-v4.1-flash", Client: "WorkBuddy", RequestID: "r1", Source: "official"},
		{Time: "2026-12-22 01:00:00", Type: "daily", Note: "每日活跃", Amount: 25, Source: "official"},
	}
	resp := csvUsageResponse("acct", "昵称", win, rows)
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	body := string(resp.Body)
	if !strings.HasPrefix(body, "\xEF\xBB\xBF") {
		t.Error("CSV missing UTF-8 BOM")
	}
	for _, want := range []string{"时间,类型,说明,积分变动,余额,模型,客户端,请求ID,来源", "2026-12-23 03:00:28,积分消耗,写日记,-8.16999999", "2026-12-22 01:00:00,每日活跃,每日活跃,25", "deepseek-v4.1-flash", "official"} {
		if !strings.Contains(body, want) {
			t.Errorf("CSV missing %q\n%s", want, body)
		}
	}
	cd := resp.Headers.Get("Content-Disposition")
	if !strings.Contains(cd, "attachment") || !strings.Contains(cd, ".csv") {
		t.Errorf("Content-Disposition = %q", cd)
	}
	if ct := resp.Headers.Get("Content-Type"); !strings.Contains(ct, "text/csv") {
		t.Errorf("Content-Type = %q", ct)
	}
}

func TestFmtFloat(t *testing.T) {
	cases := map[float64]string{8.16999999: "8.16999999", 25: "25", -30: "-30", 0: "0", -0.000000001: "0"}
	for in, want := range cases {
		if got := fmtFloat(in); got != want {
			t.Errorf("fmtFloat(%v) = %q want %q", in, got, want)
		}
	}
}
