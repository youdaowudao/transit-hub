package upstream

import (
	"context"
	"errors"
	"log"
	"net/url"
	"strings"
	"time"

	"transithub/backend/internal/shared/businesstime"
)

// DisplayCurrency belongs to the upstream site's presentation only. Values in
// Metrics and the user's recharge rate remain in their original units.
type DisplayCurrency struct {
	Mode        string  `json:"mode,omitempty"`
	Rate        float64 `json:"rate,omitempty"`
	Symbol      string  `json:"symbol,omitempty"`
	AttemptedAt int64   `json:"attemptedAt"`
	VerifiedAt  int64   `json:"verifiedAt,omitempty"`
	Error       string  `json:"error,omitempty"`
}

const displayUnitChanged = "上游额度单位已变化，请核对上游设置并重新验证站点后点「刷新」。原核算未调整，不会修改主站。"

func (d *DisplayCurrency) usable() bool {
	if d == nil || d.VerifiedAt <= 0 || d.Rate <= 0 || !isFinite(d.Rate) {
		return false
	}
	switch d.Mode {
	case "USD":
		return d.Rate == 1
	case "CNY", "TOKENS":
		return true
	case "CUSTOM":
		return strings.TrimSpace(d.Symbol) != ""
	}
	return false
}

func effectiveQuotaUnit(session Session) float64 {
	if session.QuotaPerUnit <= 0 {
		return defaultQuotaPerUnit
	}
	return session.QuotaPerUnit
}

// The existing authenticated login request still determines the accounting
// unit. Its fallback and legacy aliases cannot establish a display rate.
func (s *PlatformService) loginNewAPIStatus(session Session) (float64, *DisplayCurrency) {
	start := s.keyUsageNow()
	response, err := s.httpClient.requestJSON(session.BaseURL+"/api/status", newAPIAuthOptions(session))
	unit := float64(defaultQuotaPerUnit)
	if err != nil {
		log.Printf("new-api /api/status fetch failed base_url=%s err=%v, using default quota_per_unit", safeHost(session.BaseURL), err)
	} else if q := firstNumber(dataRecord(response.Payload), []string{"quota_per_unit", "quotaPerUnit"}); q != nil && *q > 0 {
		unit = *q
	}
	return unit, parseDisplayCurrency(response, err, unit, start, s.keyUsageNow())
}

// A nil result means that the latest saved value should be left untouched.
func (s *PlatformService) refreshDisplayCurrency(ctx context.Context, session Session, previous *DisplayCurrency) *DisplayCurrency {
	start := s.keyUsageNow()
	if previous.usable() && businesstime.DateAt(time.UnixMilli(previous.VerifiedAt)) == businesstime.DateAt(start) {
		return nil
	}
	endpoint, err := url.Parse(strings.TrimRight(session.BaseURL, "/") + "/api/status")
	if err != nil || endpoint.User != nil {
		return &DisplayCurrency{AttemptedAt: start.UnixMilli(), Error: "站点地址无效或包含登录资料，请检查网站地址"}
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	response, err := s.httpClient.requestJSONWithContext(ctx, endpoint.String(), requestOptions{NoRedirect: true})
	return parseDisplayCurrency(response, err, effectiveQuotaUnit(session), start, s.keyUsageNow())
}

func parseDisplayCurrency(response jsonResponse, err error, unit float64, start, completed time.Time) *DisplayCurrency {
	failure := func(reason string) *DisplayCurrency {
		return &DisplayCurrency{AttemptedAt: start.UnixMilli(), Error: reason}
	}
	if err != nil {
		var detail *RequestError
		if errors.As(err, &detail) {
			if detail.StatusCode >= 300 && detail.StatusCode < 400 {
				return failure("上游换算设置接口要求跳转，无法确认是本站设置")
			}
			if detail.UpstreamMessage == "" && detail.StatusCode > 0 {
				return failure("上游没有返回具体原因，请查看本站同步日志")
			}
		}
		return failure(costFailureCause(err))
	}
	if !response.Direct {
		return failure("上游换算设置并非由本站接口直接返回")
	}
	record, _ := response.Payload.(map[string]any)
	data, _ := record["data"].(map[string]any)
	if record["success"] != true || data == nil {
		return failure("上游未明确确认成功或未返回换算设置")
	}
	q := readNumber(data["quota_per_unit"])
	if q == nil || *q <= 0 {
		return failure("上游未返回有效的每美元额度")
	}
	if *q != unit {
		return failure(displayUnitChanged)
	}
	d := &DisplayCurrency{Mode: safeString(data, "quota_display_type"), AttemptedAt: start.UnixMilli(), VerifiedAt: completed.UnixMilli()}
	switch d.Mode {
	case "USD":
		d.Rate, d.Symbol = 1, "$"
	case "TOKENS":
		d.Rate = unit
	case "CNY":
		rate := readNumber(data["usd_exchange_rate"])
		if rate == nil || *rate <= 0 {
			return failure("上游未返回有效的人民币汇率")
		}
		d.Rate, d.Symbol = *rate, "¥"
	case "CUSTOM":
		rate := readNumber(data["custom_currency_exchange_rate"])
		d.Symbol = strings.TrimSpace(safeString(data, "custom_currency_symbol"))
		if rate == nil || *rate <= 0 || d.Symbol == "" {
			return failure("上游自定义单位的汇率无效或缺少符号")
		}
		d.Rate = *rate
	default:
		return failure("上游未说明显示单位，或该单位暂不支持")
	}
	return d
}

// Called under the site lock after checking identity. A failed same-unit
// check keeps a compatible verified value, without advancing its date.
func mergeDisplayCurrency(current *Site, session Session, checked *DisplayCurrency) *DisplayCurrency {
	previous := current.Metrics.DisplayCurrency
	if previous == nil || current.Session == nil || effectiveQuotaUnit(*current.Session) != effectiveQuotaUnit(session) {
		return checked
	}
	if checked == nil || checked.AttemptedAt < previous.AttemptedAt {
		return previous
	}
	if checked.Error == "" || checked.Error == displayUnitChanged || !previous.usable() {
		return checked
	}
	retained := *previous
	retained.AttemptedAt, retained.Error = checked.AttemptedAt, checked.Error
	return &retained
}
