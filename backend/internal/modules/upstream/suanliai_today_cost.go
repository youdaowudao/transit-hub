package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// TodayNetConsume is a display value for the upstream sites page. Existing
// dashboard, account and group calculations continue to use TodayConsume.
type TodayNetConsume struct {
	Date  string   `json:"date"`
	Value *float64 `json:"value"`
	Error string   `json:"error,omitempty"`
}

func isSuanliaiCostSite(platform Platform, baseURL string) bool {
	if platform != PlatformNewAPI {
		return false
	}
	base, err := url.Parse(baseURL)
	return err == nil && base.Scheme == "https" && strings.EqualFold(base.Hostname(), "suanliai.top") &&
		(base.Port() == "" || base.Port() == "443") && strings.TrimRight(base.EscapedPath(), "/") == "" &&
		base.User == nil && base.RawQuery == "" && !base.ForceQuery && base.Fragment == ""
}

func (s *PlatformService) readSuanliaiTodayCost(ctx context.Context, session Session, date string) *TodayNetConsume {
	result := &TodayNetConsume{Date: date}
	amount, err := s.fetchSuanliaiNetCost(ctx, session, date)
	if err != nil {
		result.Error = "读取本站扣退款失败：" + costFailureCause(err) + "。今日净成本暂无法确认，请核查上游账单后同步这个站点重试。不会修改主站。"
		return result
	}
	result.Value = &amount
	return result
}

func (s *PlatformService) fetchSuanliaiNetCost(ctx context.Context, session Session, date string) (float64, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	remainingByTask := make(map[string]int64)
	seenCharges := make(map[string]bool)
	type refundEntry struct {
		task      string
		at, quota int64
	}
	seenRefunds := make(map[refundEntry]bool)
	var netQuota int64
	for _, logType := range []string{"2", "6"} {
		label := "扣费"
		if logType == "6" {
			label = "退款"
		}
		readError := func(reason string) error {
			return datedCostError(PlatformNewAPI, "metrics", strings.ReplaceAll(reason, "消费记录", "账单记录"))
		}
		err := s.readNewAPICostLog(ctx, session, date, logType, readError, func(row map[string]any, start, end int64) error {
			kind, _ := strictNumericID(row["type"], false)
			timestamp, timestampOK := strictNumericID(row["created_at"], false)
			at, _ := strconv.ParseInt(timestamp, 10, 64)
			amount, amountOK := strictNumericID(row["quota"], true)
			quota, _ := strconv.ParseInt(amount, 10, 64)
			if kind != logType || !timestampOK || at < start || at > end || !amountOK {
				return errors.New("存在类型、时间或额度不正确的记录")
			}
			task := suanliaiLogTask(row)
			if logType == "2" {
				requestID, _ := row["request_id"].(string)
				if strings.TrimSpace(requestID) == "" || seenCharges[requestID] || quota > maxNewAPILogQuota-netQuota {
					return errors.New("扣费请求编号缺失、重复或额度总和超过可确认范围")
				}
				seenCharges[requestID] = true
				netQuota += quota
				if task != "" {
					remainingByTask[task] += quota
				}
				return nil
			}
			entry := refundEntry{task: task, at: at, quota: quota}
			if task == "" || seenRefunds[entry] {
				return errors.New("退款任务编号缺失或出现无法区分的重复退款")
			}
			seenRefunds[entry] = true
			remaining, matched := remainingByTask[task]
			if !matched {
				return nil // The page only nets refunds against charges in this day.
			}
			if quota > remaining {
				return errors.New("同任务的退款超过当天扣费")
			}
			remainingByTask[task] -= quota
			netQuota -= quota
			return nil
		})
		if err != nil {
			return 0, datedCostError(PlatformNewAPI, "metrics", label+"明细："+costFailureCause(err))
		}
	}
	return rawLogAmount(netQuota, session)
}

func suanliaiLogTask(row map[string]any) string {
	if task, ok := row["task_id"].(string); ok && strings.TrimSpace(task) != "" {
		return strings.TrimSpace(task)
	}
	other, _ := row["other"].(map[string]any)
	if value, ok := row["other"].(string); ok && value != "" {
		if err := json.Unmarshal([]byte(value), &other); err != nil {
			return ""
		}
	}
	task, _ := other["task_id"].(string)
	return strings.TrimSpace(task)
}
