package upstream

import (
	"errors"
	"log"
	"net/http"
	"time"
)

// newAPISubscriptionBalance 是 New API 有效订阅的剩余额度（quota 单位）和最近到期时间。
type newAPISubscriptionBalance struct {
	RemainingQuota float64
	ExpireAt       *time.Time
}

// fetchNewAPISubscriptionBalance 读取 /api/subscription/self 中有效订阅的剩余额度。
// 订阅是直接付款购买的，不经过钱包，所以钱包余额里没有这部分；剩余额度按钱包余额同样计入上游余额。
// 订阅期间的消费照常写入使用日志，今日消费已经包含，成本不需要另外处理。
// 上游没有订阅功能（404/405）或读取失败时返回零值，余额沿用钱包余额。
func (s *PlatformService) fetchNewAPISubscriptionBalance(session Session, options requestOptions) newAPISubscriptionBalance {
	response, err := s.httpClient.requestJSON(session.BaseURL+"/api/subscription/self", options)
	if err != nil {
		var detail *RequestError
		if !errors.As(err, &detail) || (detail.StatusCode != http.StatusNotFound && detail.StatusCode != http.StatusMethodNotAllowed) {
			log.Printf("new-api subscription request failed base_url=%s err=%v", safeHost(session.BaseURL), err)
		}
		return newAPISubscriptionBalance{}
	}
	return parseNewAPISubscriptionBalance(response.Payload, s.keyUsageNow())
}

func parseNewAPISubscriptionBalance(payload any, now time.Time) newAPISubscriptionBalance {
	rows, _ := dataRecord(payload)["subscriptions"].([]any)
	result := newAPISubscriptionBalance{}
	for _, row := range rows {
		record, _ := row.(map[string]any)
		sub, _ := record["subscription"].(map[string]any)
		if sub == nil {
			continue
		}
		status, _ := sub["status"].(string)
		total := firstNumber(sub, []string{"amount_total"})
		used := firstNumber(sub, []string{"amount_used"})
		end := firstNumber(sub, []string{"end_time"})
		// amount_total 为 0 表示不限额度，没有可计入余额的确定金额。
		if status != "active" || total == nil || *total <= 0 || end == nil || int64(*end) <= now.Unix() {
			continue
		}
		remaining := *total
		if used != nil {
			remaining -= *used
		}
		if remaining > 0 {
			result.RemainingQuota += remaining
		}
		expireAt := time.Unix(int64(*end), 0).UTC()
		if result.ExpireAt == nil || expireAt.Before(*result.ExpireAt) {
			result.ExpireAt = &expireAt
		}
	}
	return result
}
