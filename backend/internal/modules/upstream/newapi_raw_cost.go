package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const groupCostSourceRawLog = "raw_consumption_log"

func newAPIStatisticsPending(err error) bool {
	var detail *RequestError
	return errors.As(err, &detail) && detail.MessageKey == ErrorRequest &&
		detail.StatusCode == http.StatusOK && detail.Reason == "" &&
		strings.EqualFold(strings.TrimSpace(detail.UpstreamMessage), "Statistics are still being calculated. Try again later.")
}

type newAPIRawUsage struct {
	groups map[string]int64
	keys   map[string]int64
	// Missing Key identity does not invalidate consumption-time group attribution.
	unidentifiedKeyQuota int64
}

func (s *PlatformService) fetchNewAPIRawUsage(ctx context.Context, session Session, date string) (newAPIRawUsage, error) {
	fail := func(reason string) error {
		return datedCostError(PlatformNewAPI, "metrics", "原始消费日志："+reason)
	}
	start, end, err := businessDayUnixBounds(date)
	if err != nil {
		return newAPIRawUsage{}, fail("指定日期无效")
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	result := newAPIRawUsage{groups: map[string]int64{}, keys: map[string]int64{}}
	seen := map[string]bool{}
	var totalQuota int64
	err = s.readNewAPICostLog(ctx, session.BaseURL, newAPIAuthOptions(session), start, end, "2", fail, func(row map[string]any) error {
		kind, kindOK := strictNumericID(row["type"], false)
		ts, tsOK := strictNumericID(row["created_at"], false)
		at, _ := strconv.ParseInt(ts, 10, 64)
		quota, quotaOK := strictNumericID(row["quota"], true)
		q, _ := strconv.ParseInt(quota, 10, 64)
		group, groupOK := row["group"].(string)
		id, idOK := row["request_id"].(string)
		if !kindOK || kind != "2" || !tsOK || at < start || at > end || !quotaOK || !groupOK ||
			!idOK || strings.TrimSpace(id) == "" || seen[id] || q > maxNewAPILogQuota-totalQuota {
			return errors.New("消费日期、金额、分组或请求标识无效或重复")
		}
		seen[id] = true
		totalQuota += q
		result.groups[strings.TrimSpace(group)] += q
		key, keyOK := strictNumericID(row["token_id"], false)
		if keyOK {
			result.keys[key] += q
		} else {
			result.unidentifiedKeyQuota += q
		}
		return nil
	})
	if err != nil {
		return newAPIRawUsage{}, err
	}
	return result, nil
}

const maxNewAPILogQuota = int64(9007199254740991)
const newAPICostLogMaxRows = 10000 // Equality does not prove completeness when the upstream caps its count.

type newAPICostLogIssue string

const (
	costLogMissingData  newAPICostLogIssue = "missing_data"
	costLogMissingItems newAPICostLogIssue = "missing_items"
	costLogInvalidTotal newAPICostLogIssue = "invalid_total"
	costLogRowLimit     newAPICostLogIssue = "row_limit"
	costLogPageCount    newAPICostLogIssue = "page_count"
	costLogPageNumber   newAPICostLogIssue = "page_number"
)

// The wrapped error keeps the existing Key and refund error contracts.
type newAPICostLogError struct {
	err           error
	issue         newAPICostLogIssue
	page          int
	declaredTotal string // Canonical integer, or "unknown".
}

func (e *newAPICostLogError) Error() string { return e.err.Error() }
func (e *newAPICostLogError) Unwrap() error { return e.err }

func (e *newAPICostLogError) groupReason() string {
	switch e.issue {
	case costLogMissingData:
		return "补查缺少日志数据"
	case costLogMissingItems:
		return "补查缺少完整日志列表"
	case costLogInvalidTotal:
		return "补查返回的日志总数无效"
	case costLogRowLimit:
		return fmt.Sprintf("补查日志总数达到 %d 条读取上限", newAPICostLogMaxRows)
	case costLogPageCount:
		return "补查分页数量不一致，不能确认完整消费记录"
	case costLogPageNumber:
		return "补查返回的页码与请求不一致"
	default:
		return "补查未完成，原因尚未确认"
	}
}

func costLogNumericID(value any, allowZero bool) (string, bool) {
	if numeric, ok := value.(json.Number); ok {
		integer, err := numeric.Int64()
		if err != nil || integer < 0 || integer > maxNewAPILogQuota || !allowZero && integer == 0 {
			return "", false
		}
		return strconv.FormatInt(integer, 10), true
	}
	return strictNumericID(value, allowZero)
}

// readNewAPICostLog applies the existing pagination checks to one type and window.
func (s *PlatformService) readNewAPICostLog(ctx context.Context, baseURL string, options requestOptions, start, end int64, logType string, fail func(string) error, visit func(map[string]any) error) error {
	const pageSize = 100
	declared, count := -1, 0
	for page := 1; page <= newAPICostLogMaxRows/pageSize; page++ {
		siteID := datedUsageSiteID(ctx)
		if s.datedUsagePaused(siteID) {
			return datedUsagePauseError()
		}
		path := baseURL + "/api/log/self?type=" + logType + "&start_timestamp=" + strconvInt(start) + "&end_timestamp=" + strconvInt(end) + "&p=" + strconv.Itoa(page) + "&page_size=" + strconv.Itoa(pageSize)
		reqCtx, stop := context.WithTimeout(ctx, keyUsageRequestTimeout)
		response, readErr := s.httpClient.requestJSONWithContextLimit(reqCtx, path, options, 8*1024*1024)
		stop()
		s.recordDatedUsageRateLimit(siteID, path, response, readErr)
		if readErr != nil {
			return readErr
		}
		envelope, ok := response.Payload.(map[string]any)
		if !ok || envelope["success"] != true {
			return fail("没有明确成功结果")
		}
		data, valid := envelope["data"].(map[string]any)
		rows, rowsOK := data["items"].([]any)
		totalID, totalOK := costLogNumericID(data["total"], true)
		total, totalErr := strconv.Atoi(totalID)
		if !totalOK || totalErr != nil {
			totalID = "unknown"
		}
		const incomplete = "缺少完整列表或总数达到读取上限"
		pageFailure := func(issue newAPICostLogIssue, reason string) error {
			return &newAPICostLogError{err: fail(reason), issue: issue, page: page, declaredTotal: totalID}
		}
		switch {
		case !valid:
			return pageFailure(costLogMissingData, incomplete)
		case !rowsOK:
			return pageFailure(costLogMissingItems, incomplete)
		case !totalOK || totalErr != nil:
			return pageFailure(costLogInvalidTotal, incomplete)
		case total >= newAPICostLogMaxRows:
			return pageFailure(costLogRowLimit, incomplete)
		}
		if declared < 0 {
			declared = total
		}
		wantCount := min(pageSize, declared-count)
		if total != declared || len(rows) != wantCount {
			return pageFailure(costLogPageCount, "分页数量不一致，不能确认完整消费记录")
		}
		if value, present := data["page"]; present {
			p, valid := costLogNumericID(value, false)
			if !valid || p != strconv.Itoa(page) {
				return pageFailure(costLogPageNumber, "返回页码不一致")
			}
		}
		for _, item := range rows {
			row, ok := item.(map[string]any)
			if !ok {
				return fail("消费记录格式不正确")
			}
			if err := visit(row); err != nil {
				return fail(err.Error())
			}
			count++
		}
		if count == declared {
			return nil
		}
	}
	return fail("分页达到读取上限")
}

func rawLogAmount(quota int64, session Session) (float64, error) {
	amount := quotaToUSDWithUnit(float64Pointer(float64(quota)), session.QuotaPerUnit)
	if amount == nil || !finiteNonnegative(*amount) || quota > 0 && *amount == 0 {
		return 0, datedCostError(PlatformNewAPI, "metrics", "原始消费金额换算无效，不能确认费用")
	}
	return *amount, nil
}

func rawLogGroupStats(result newAPIRawUsage, session Session) ([]GroupDailyStat, error) {
	stats := make([]GroupDailyStat, 0, len(result.groups))
	for group, quota := range result.groups {
		amount, err := rawLogAmount(quota, session)
		if err != nil {
			return nil, err
		}
		stats = append(stats, GroupDailyStat{GroupName: group, TodayActualCost: amount})
	}
	return stats, nil
}

func rawLogKeyStats(result newAPIRawUsage, catalog []KeyUsageTodayStat, session Session) ([]KeyUsageTodayStat, error) {
	items := append([]KeyUsageTodayStat(nil), catalog...)
	known := make(map[string]bool)
	for i := range items {
		var quota int64
		for _, id := range items[i].KeyIDs {
			known[id] = true
			quota += result.keys[id]
		}
		amount, err := rawLogAmount(quota, session)
		if err != nil {
			return nil, err
		}
		items[i].TodayAmount = amount
	}
	for id, quota := range result.keys {
		if !known[id] && quota != 0 {
			return nil, datedCostError(PlatformNewAPI, "metrics", "原始消费日志包含当前Key列表无法对应的消费")
		}
	}
	if result.unidentifiedKeyQuota != 0 {
		return nil, datedCostError(PlatformNewAPI, "metrics", "原始消费日志存在缺少Key编号的消费")
	}
	return items, nil
}

func rawCostFallbackError(original, fallback error) error {
	var detail *RequestError
	result := RequestError{MessageKey: siteErrorKey(fallback), Platform: PlatformNewAPI, Stage: "metrics"}
	if errors.As(fallback, &detail) {
		result = *detail
	}
	result.Cause = fallback
	result.UpstreamMessage = safeCostReason(fmt.Sprintf("读取原始消费记录补查失败：%s；原统计未通过：%s", costFailureCause(fallback), costFailureCause(original)))
	return &result
}

func (s *PlatformService) fetchRawLogGroupCosts(ctx context.Context, session Session, groups []GroupInfo, date string, before float64, original error) (GroupCostFetchResult, error) {
	fail := func(err error) (GroupCostFetchResult, error) {
		return GroupCostFetchResult{}, &groupCostFetchError{
			err: rawCostFallbackError(original, err), path: "summary",
			rawSummaryError: original, rawSupplementError: err,
		}
	}
	usage, err := s.fetchNewAPIRawUsage(ctx, session, date)
	if err != nil {
		return fail(err)
	}
	after, _, err := s.fetchAccountCostForDateContext(ctx, session, date)
	if err != nil {
		return fail(err)
	}
	stats, err := rawLogGroupStats(usage, session)
	if err != nil {
		return fail(err)
	}
	result, err := reconcileGroupCosts(session.Platform, groups, stats, before, after)
	if err != nil {
		return fail(err)
	}
	result.Source = groupCostSourceRawLog
	return result, nil
}

func (s *PlatformService) fetchRawLogKeyCosts(ctx context.Context, session Session, date string, catalog []KeyUsageTodayStat, before float64, original error) ([]KeyUsageTodayStat, float64, time.Time, error) {
	fail := func(err error) ([]KeyUsageTodayStat, float64, time.Time, error) {
		return nil, 0, time.Time{}, rawCostFallbackError(original, err)
	}
	usage, err := s.fetchNewAPIRawUsage(ctx, session, date)
	if err != nil {
		return fail(err)
	}
	items, err := rawLogKeyStats(usage, catalog, session)
	if err != nil {
		return fail(err)
	}
	after, at, err := s.fetchAccountCostForDateContext(ctx, session, date)
	if err != nil {
		return fail(err)
	}
	if err = validateDatedKeyCollection(date, before, after, items); err != nil {
		return fail(err)
	}
	return items, after, at, nil
}
