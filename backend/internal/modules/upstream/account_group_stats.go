package upstream

import (
	"context"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"

	"transithub/backend/internal/shared/businesstime"
)

// FetchSub2APIAccountGroupStats 只读读取主站某个账号在指定新加坡业务日范围内各分组的实收与标准价。
// 主站对解析失败或小于等于 0 的 account_id 不做过滤，会返回全站数据，所以发请求前必须确认账号 ID 是正整数。
func (s *PlatformService) FetchSub2APIAccountGroupStats(ctx context.Context, session Session, accountID, startDate, endDate string) ([]AccountGroupStat, error) {
	accountID = strings.TrimSpace(accountID)
	if id, err := strconv.ParseInt(accountID, 10, 64); err != nil || id <= 0 {
		return nil, newRequestError(ErrorRequest, PlatformSub2API)
	}
	return s.fetchSub2APIGroupStats(ctx, session, accountID, startDate, endDate)
}

// FetchSub2APIGroupStatsRange 只读读取主站全站在指定新加坡业务日范围内各分组的实收与标准价（不带 account_id）。
func (s *PlatformService) FetchSub2APIGroupStatsRange(ctx context.Context, session Session, startDate, endDate string) ([]AccountGroupStat, error) {
	return s.fetchSub2APIGroupStats(ctx, session, "", startDate, endDate)
}

func (s *PlatformService) fetchSub2APIGroupStats(ctx context.Context, session Session, accountID, startDate, endDate string) ([]AccountGroupStat, error) {
	if session.Platform != PlatformSub2API || !session.IsAuthenticated() {
		return nil, newRequestError(ErrorAuth, PlatformSub2API)
	}
	query := url.Values{}
	query.Set("start_date", startDate)
	query.Set("end_date", endDate)
	query.Set("timezone", businesstime.Timezone)
	if accountID != "" {
		query.Set("account_id", accountID)
	}
	options := adminAuthOptions(session)
	statsURL := session.BaseURL + "/api/v1/admin/dashboard/groups?" + query.Encode()
	options = optionsWithURLSecrets(options, statsURL)
	response, err := s.httpClient.requestJSONWithContext(ctx, statsURL, options)
	if err != nil {
		// 响应头已到、读正文时超时或被取消：共享客户端会报成“数据格式不正确”，这里还原成上下文错误，
		// 调用方才能说“读取超过允许的时间”。
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, err
	}
	// 业务失败先于其他检查：data 为空或分组清单为空的失败响应，也要带着主站给的原因报错。
	if failure := groupStatsBusinessFailure(response.Payload, options); failure != nil {
		return nil, failure
	}
	return parseSub2APIGroupStatItems(response.Payload, startDate, endDate)
}

// groupStatsBusinessFailure 识别 HTTP 200 + 业务失败码的响应。主站给的原因用本次请求的凭据和响应里的凭据字段遮盖、截断后，
// 放进 UpstreamMessage，页面通过“（主站返回：…）”显示。没有失败码或失败码表示成功时返回 nil。
func groupStatsBusinessFailure(payload any, options requestOptions) *RequestError {
	top, ok := payload.(map[string]any)
	if !ok || !businessFailureCode(top["code"]) {
		return nil
	}
	failure := newRequestError(ErrorRequest, PlatformSub2API)
	if message, ok := responseMessage(top); ok {
		failure.UpstreamMessage = safeRequestMessage(message, options, responseCredentialSecrets(top)...)
	}
	return failure
}

// businessFailureCode：数字 code 非零，或字符串 code 不是 0 / success / ok，都表示主站的业务失败。
func businessFailureCode(code any) bool {
	switch value := code.(type) {
	case float64:
		return value != 0
	case json.Number:
		parsed, err := value.Float64()
		return err != nil || parsed != 0
	case string:
		text := strings.ToLower(strings.TrimSpace(value))
		return text != "0" && text != "success" && text != "ok"
	}
	return false
}

// dateFieldMismatch：响应里写了这个日期字段（值不是 null），就必须是与请求一致的字符串；
// 写成数字等其他类型也算不一致，不能当成“没写”而采用别的日期的金额。
func dateFieldMismatch(envelope map[string]any, keys []string, want string) bool {
	for _, key := range keys {
		value, exists := envelope[key]
		if !exists || value == nil {
			continue
		}
		text, ok := value.(string)
		if !ok || strings.TrimSpace(text) != want {
			return true
		}
	}
	return false
}

// parseSub2APIGroupStatItems 严格解析 dashboard/groups 的响应：任何一行缺字段、金额不是有限的非负数、
// group_id 重复，或者响应里的日期与请求不一致，都按响应无效处理，不把缺失当成 0。
func parseSub2APIGroupStatItems(payload any, startDate, endDate string) ([]AccountGroupStat, error) {
	// 主站有时用 HTTP 200 加非零的 code 表示业务失败：不能把它带的空分组清单当成“没有用量”。
	// （fetch 已先用 groupStatsBusinessFailure 带着原因报过错；这里是兜底，不带原因。）
	if top, ok := payload.(map[string]any); ok && businessFailureCode(top["code"]) {
		return nil, newRequestError(ErrorRequest, PlatformSub2API)
	}
	items, ok := sub2APIAdminDashboardGroupItems(payload)
	if !ok {
		return nil, newRequestError(ErrorInvalidResponse, PlatformSub2API)
	}
	// 日期可能写在 data 里，也可能写在响应顶层：两处只要写了就必须与请求一致。
	envelopes := []map[string]any{dataRecord(payload)}
	if top, ok := payload.(map[string]any); ok {
		envelopes = append(envelopes, top)
	}
	for _, envelope := range envelopes {
		if dateFieldMismatch(envelope, []string{"start_date", "startDate"}, startDate) || dateFieldMismatch(envelope, []string{"end_date", "endDate"}, endDate) {
			return nil, newRequestError(ErrorInvalidResponse, PlatformSub2API)
		}
	}
	stats := make([]AccountGroupStat, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		record, ok := item.(map[string]any)
		if !ok {
			return nil, newRequestError(ErrorInvalidResponse, PlatformSub2API)
		}
		rawID := record["group_id"]
		if rawID == nil {
			rawID = record["groupId"]
		}
		groupID, ok := strictNumericID(rawID, true)
		if !ok {
			return nil, newRequestError(ErrorInvalidResponse, PlatformSub2API)
		}
		if _, duplicate := seen[groupID]; duplicate {
			return nil, newRequestError(ErrorInvalidResponse, PlatformSub2API)
		}
		seen[groupID] = struct{}{}
		actual := firstNumber(record, []string{"actual_cost", "actualCost"})
		standard := firstNumber(record, []string{"cost"})
		if actual == nil || standard == nil || !finiteNonnegative(*actual) || !finiteNonnegative(*standard) {
			return nil, newRequestError(ErrorInvalidResponse, PlatformSub2API)
		}
		name := ""
		if value := firstString(record, []string{"group_name", "groupName", "name"}); value != nil {
			name = strings.TrimSpace(*value)
		}
		stats = append(stats, AccountGroupStat{GroupID: groupID, GroupName: name, ActualCost: *actual, StandardCost: *standard})
	}
	return stats, nil
}
