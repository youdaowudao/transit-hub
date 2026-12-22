package upstream

import (
	"context"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"

	"transithub/backend/internal/shared/businesstime"
)

// FetchSub2APIGroupStatsRange reads aggregate group revenue for a date range.
func (s *PlatformService) FetchSub2APIGroupStatsRange(ctx context.Context, session Session, startDate, endDate string) ([]AccountGroupStat, error) {
	if session.Platform != PlatformSub2API || !session.IsAuthenticated() {
		return nil, newRequestError(ErrorAuth, PlatformSub2API)
	}
	query := url.Values{"start_date": {startDate}, "end_date": {endDate}, "timezone": {businesstime.Timezone}}
	statsURL := session.BaseURL + "/api/v1/admin/dashboard/groups?" + query.Encode()
	options := optionsWithURLSecrets(adminAuthOptions(session), statsURL)
	response, err := s.httpClient.requestJSONWithContext(ctx, statsURL, options)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	if failure := groupStatsBusinessFailure(response.Payload, options); failure != nil {
		return nil, failure
	}
	return parseSub2APIGroupStatItems(response.Payload, startDate, endDate)
}

// FetchSub2APIAccountGroupMatrix obtains all account/group combinations in
// one source aggregation, including groups with no current registration.
func (s *PlatformService) FetchSub2APIAccountGroupMatrix(ctx context.Context, session Session, startDate, endDate string) ([]AccountGroupUsage, error) {
	if session.Platform != PlatformSub2API || !session.IsAuthenticated() {
		return nil, newRequestError(ErrorAuth, PlatformSub2API)
	}
	query := url.Values{
		"include_window_stats": {"1"}, "dimension": {"account_group"},
		"start_date": {startDate}, "end_date": {endDate}, "timezone": {businesstime.Timezone},
	}
	statsURL := session.BaseURL + "/api/v1/admin/usage/cache-hit-rate?" + query.Encode()
	options := optionsWithURLSecrets(adminAuthOptions(session), statsURL)
	options.PreserveJSONNumbers = true
	response, err := s.httpClient.requestJSONWithContext(ctx, statsURL, options)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	if failure := groupStatsBusinessFailure(response.Payload, options); failure != nil {
		return nil, failure
	}
	return parseAccountGroupMatrix(response.Payload, startDate, endDate)
}

func parseAccountGroupMatrix(payload any, startDate, endDate string) ([]AccountGroupUsage, error) {
	invalid := func() ([]AccountGroupUsage, error) {
		return nil, newRequestError(ErrorInvalidResponse, PlatformSub2API)
	}
	top, ok := payload.(map[string]any)
	if !ok || businessFailureCode(top["code"]) {
		return invalid()
	}
	data, ok := top["data"].(map[string]any)
	window, windowOK := data["stats_window"].(map[string]any)
	rows, rowsOK := data["rows"].([]any)
	groupID, groupOK := matrixInteger(window["group_id"])
	if !ok || !windowOK || !rowsOK || !groupOK || groupID != 0 ||
		window["start_date"] != startDate || window["end_date"] != endDate {
		return invalid()
	}
	out := make([]AccountGroupUsage, 0, len(rows))
	seen := make(map[[2]int64]bool, len(rows))
	for _, value := range rows {
		row, ok := value.(map[string]any)
		account, accountOK := matrixInteger(row["account_id"])
		group, groupOK := matrixInteger(row["group_id"])
		requests, requestsOK := matrixInteger(row["requests"])
		standard := matrixAmount(row["standard_cost"])
		actual := matrixAmount(row["user_cost"])
		name, nameOK := row["group_name"].(string)
		key := [2]int64{account, group}
		if !ok || !accountOK || account <= 0 || !groupOK || group < 0 || !requestsOK || requests < 0 ||
			standard == nil || actual == nil || !nameOK || seen[key] {
			return invalid()
		}
		seen[key] = true
		out = append(out, AccountGroupUsage{AccountID: strconv.FormatInt(account, 10), GroupID: strconv.FormatInt(group, 10),
			GroupName: name, StandardCost: *standard, ActualCost: *actual, Requests: requests})
	}
	return out, nil
}

func matrixInteger(value any) (int64, bool) {
	switch value.(type) {
	case json.Number, float64:
		return billingInteger(value)
	default:
		return 0, false
	}
}

func matrixAmount(value any) *float64 {
	switch value.(type) {
	case json.Number, float64:
		n := readNumber(value)
		if n != nil && finiteNonnegative(*n) {
			return n
		}
	}
	return nil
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

// parseSub2APIGroupStatItems 校验分组、金额和日期。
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
		if number, ok := rawID.(json.Number); ok {
			rawID = number.String()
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
