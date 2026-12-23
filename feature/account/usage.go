package account

// usage.go: the account credit-flow endpoint behind the detail modal's
// 「积分流水」 card. The flow is the official consumption ledger
// (get-user-request-usage: per-request model/client/credit) plus the locally
// recorded grant rows (daily check-in / intl daily activity / growth tasks /
// cat travel), merged newest-first. `format=csv` exports the same rows so the
// modal's 导出 button reuses the official ledger data.

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/internal"
	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/shared"
)

// HandleAccountUsage implements GET /plugins/accounts/usage.
// Query: auth_index (required), range=today|7d|30d (default 7d), start/end
// ("2006-01-02 15:04:05" CST, overrides range), format=json|csv.
func HandleAccountUsage(query map[string][]string) internal.ManagementResponse {
	get := func(key string) string {
		if v, ok := query[key]; ok && len(v) > 0 {
			return strings.TrimSpace(v[0])
		}
		return ""
	}
	idx := get("auth_index")
	if idx == "" {
		return internal.JSONResp(http.StatusBadRequest, map[string]any{"ok": false, "error": "auth_index is required"})
	}
	e, acc, err := internal.FindAccountEntry(idx)
	if err != nil || acc == nil {
		return internal.JSONResp(http.StatusNotFound, map[string]any{"ok": false, "error": "account not found"})
	}
	win := internal.ResolveUsageRange(get("range"), get("start"), get("end"), time.Now())
	rows, source := internal.CachedMergedCreditHistory(acc, win.Start, win.End)
	if strings.EqualFold(get("format"), "csv") {
		return csvUsageResponse(e.Name, acc.Nickname, win, rows)
	}
	return internal.JSONResp(http.StatusOK, map[string]any{
		"ok": true, "auth_index": e.AuthIndex, "nickname": acc.Nickname,
		"range": win.Key, "start": win.Start, "end": win.End,
		"source": source, "total": len(rows), "items": rows,
	})
}

// csvUsageResponse renders the merged rows as UTF-8-BOM CSV (Excel-friendly).
func csvUsageResponse(name, nickname string, win internal.UsageRange, rows []internal.UsageRow) internal.ManagementResponse {
	var buf bytes.Buffer
	buf.WriteString("\xEF\xBB\xBF") // BOM so Excel opens UTF-8 correctly
	w := csv.NewWriter(&buf)
	_ = w.Write([]string{"时间", "类型", "说明", "积分变动", "余额", "模型", "客户端", "请求ID", "来源"})
	for _, r := range rows {
		balance := ""
		if r.HasBalance {
			balance = fmtFloat(r.Balance)
		}
		_ = w.Write([]string{
			r.Time, usageTypeLabel(r.Type), r.Note,
			fmtFloat(r.Amount), balance,
			r.Model, r.Client, r.RequestID, r.Source,
		})
	}
	w.Flush()
	filename := "credit-usage-" + sanitizeFilename(shared.FirstNonEmpty(nickname, name, "account")) + "-" + win.Key + ".csv"
	return internal.ManagementResponse{
		StatusCode: http.StatusOK,
		Headers: http.Header{
			"Content-Type":        []string{"text/csv; charset=utf-8"},
			"Content-Disposition": []string{`attachment; filename="` + filename + `"`},
			"Cache-Control":       []string{"no-store, no-cache, must-revalidate"},
		},
		Body: buf.Bytes(),
	}
}

// fmtFloat renders a credit amount with up to 8 decimals, trimming trailing
// zeros (the official ledger carries values like 8.16999999).
func fmtFloat(v float64) string {
	s := fmt.Sprintf("%.8f", v)
	s = strings.TrimRight(s, "0")
	s = strings.TrimRight(s, ".")
	if s == "-0" || s == "" {
		return "0"
	}
	return s
}

func usageTypeLabel(t string) string {
	switch t {
	case "consume":
		return "积分消耗"
	case "free":
		return "免费请求"
	case "checkin":
		return "签到奖励"
	case "daily":
		return "每日活跃"
	case "growth":
		return "成长任务"
	case "travel":
		return "猫猫旅行"
	case "lottery":
		return "连登抽奖"
	case "grant":
		return "积分增加"
	default:
		return t
	}
}

func sanitizeFilename(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "account"
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	if b.Len() == 0 {
		return "account"
	}
	return b.String()
}
