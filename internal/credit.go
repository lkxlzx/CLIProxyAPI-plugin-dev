package internal

// credit.go: shared small helpers for credit-multiplier parsing and HTTP-status
// classification, used by account/health/model/executor.

import (
	"fmt"
	"strings"

	"github.com/lkxlzx/CLIProxyAPI-plugin-dev/v3/core"
)

// PickCheapestModel returns the concrete model id with the smallest credit
// multiplier (a genuine 0-credit free model wins). Skips the abstract "auto"
// router. Used by the credential test and the intl daily-activity chat.
func PickCheapestModel(models []core.ModelInfo) string {
	best := ""
	bestVal := 1e18
	have := false
	var aliasFallback string
	for _, m := range models {
		id := strings.TrimSpace(m.ID)
		if id == "" {
			continue
		}
		if strings.EqualFold(id, "auto") {
			continue
		}
		credits := strings.TrimSpace(m.Credits)
		if credits == "" {
			if aliasFallback == "" {
				aliasFallback = id
			}
			continue
		}
		v := ParseCreditsValue(credits)
		if !have || v < bestVal {
			best, bestVal, have = id, v, true
		}
	}
	if have {
		return best
	}
	if aliasFallback != "" {
		return aliasFallback
	}
	if len(models) > 0 {
		return strings.TrimSpace(models[0].ID)
	}
	return ""
}

// ParseCreditsValue turns "x1.00" / "1.00x" / "1.00" into a float.
func ParseCreditsValue(v string) float64 {
	v = strings.TrimSpace(v)
	v = strings.TrimPrefix(strings.TrimSuffix(v, "x"), "x")
	v = strings.TrimSuffix(strings.TrimSuffix(v, "X"), "×")
	var f float64
	fmt.Sscanf(strings.TrimSpace(v), "%f", &f)
	return f
}

// ClassifyStatus maps an upstream HTTP status to a short status label for the
// per-account "可用状态" column.
func ClassifyStatus(status int) string {
	switch {
	case status == 429:
		return "quota"
	case status == 401 || status == 403:
		return "auth"
	case status >= 500:
		return "error"
	case status >= 400:
		return "failed"
	default:
		return "ok"
	}
}
