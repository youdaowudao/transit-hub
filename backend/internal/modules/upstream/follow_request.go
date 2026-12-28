package upstream

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
	"transithub/backend/internal/shared/businesstime"
)

// Only the request correlation fields survive the admin usage response.
type MainUsageReference struct {
	ID        string
	CreatedAt time.Time
}

func (s *PlatformService) LatestMainUsageReference(ctx context.Context, session Session, accountID string) (MainUsageReference, error) {
	if session.Platform != PlatformSub2API || !session.IsAuthenticated() || billingPositiveID(accountID) == "" {
		return MainUsageReference{}, errors.New("主站账号或管理员登录失效")
	}
	q := url.Values{"account_id": {accountID}, "page": {"1"}, "page_size": {"20"}, "sort_by": {"created_at"}, "sort_order": {"desc"}}
	opts := adminAuthOptions(session)
	opts.PreserveJSONNumbers = true
	opts.NoRedirect = true
	res, err := s.httpClient.requestJSONWithContext(ctx, session.BaseURL+"/api/v1/admin/usage?"+q.Encode(), opts)
	if err != nil {
		return MainUsageReference{}, errors.New("读取主站最近请求失败，请检查登录和主站用量接口后重试")
	}
	root, ok := res.Payload.(map[string]any)
	page, itemsOK := root["data"].(map[string]any)
	items, valid := page["items"].([]any)
	total, present := billingInteger(page["total"])
	code, codeOK := billingInteger(root["code"])
	if !ok || !itemsOK || !valid || !present || total < 0 || int64(len(items)) != min(total, 20) || !codeOK || code != 0 {
		return MainUsageReference{}, errors.New("主站最近请求列表不完整")
	}
	var found MainUsageReference
	ambiguous := false
	for _, item := range items {
		row, _ := item.(map[string]any)
		id, _ := row["upstream_request_id"].(string)
		if billingPositiveID(row["account_id"]) != accountID {
			return MainUsageReference{}, errors.New("主站返回了其他账号的用量，已放弃本轮核对")
		}
		raw, _ := row["created_at"].(string)
		at, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil || at.IsZero() {
			return MainUsageReference{}, errors.New("主站请求时间或上游请求号无法确认")
		}
		if at.After(found.CreatedAt) {
			found = MainUsageReference{id, at}
			ambiguous = false
		} else if at.Equal(found.CreatedAt) && found.ID != id {
			ambiguous = true
		}
	}
	if ambiguous {
		return MainUsageReference{}, errors.New("主站同一时刻有多条不同请求，无法唯一确定最近用量，请再成功调用一次")
	}
	if found.ID != "" && !SafeAIBillingRequestID(found.ID) {
		return MainUsageReference{}, errors.New("主站最近一笔用量的上游请求号无法确认")
	}
	return found, nil
}

// A Sub2API usage row can store the forwarded correlation ID in the
// client namespace. Match exactly one prefix, never an arbitrary suffix.
func billingRequestMatches(id string, actual any) bool {
	return actual == id || (!strings.HasPrefix(id, "client:") && actual == "client:"+id)
}

func (s *Service) VerifyUsageReference(ctx context.Context, user, ws, site string, ref MainUsageReference) (string, error) {
	if !SafeAIBillingRequestID(ref.ID) || ref.CreatedAt.IsZero() {
		return "", errors.New("请求资料不完整")
	}
	query := AIBillingRecordQuery{AIBillingSummaryQuery: AIBillingSummaryQuery{SiteID: site, Window: AIQueryWindow{From: ref.CreatedAt.Add(-10 * time.Minute), To: ref.CreatedAt.Add(10 * time.Minute)}}, Mode: "request", Kind: "consumption", RequestID: ref.ID, PageSize: 100, MaxPages: 5, verifyWindow: true}
	result := s.ReadAIBillingRecords(ctx, user, ws, query, func(c context.Context) bool { return c.Err() == nil }, NewAIReadSlots())
	if result.Status == "no_data" && result.Pagination != nil && result.Pagination.Complete {
		return "", nil
	}
	if result.Status != "ok" || result.Pagination == nil || !result.Pagination.Complete {
		return "", errors.New("上游账单查询没有读完，请检查上游登录、访问权限或分页后重试")
	}
	if len(result.Records) != 1 {
		return "", errors.New("上游账单未能唯一定位本次请求，请核对站点用量")
	}
	record := result.Records[0]
	at, _ := time.Parse(time.RFC3339Nano, fmt.Sprint(record["created_at"]))
	actual, _ := record["request_id"].(string)
	matches := actual == ref.ID
	if result.Platform == PlatformSub2API {
		matches = billingRequestMatches(ref.ID, actual)
	}
	if !matches || at.Before(query.Window.From) || !at.Before(query.Window.To) {
		return "", errors.New("上游返回的请求号或时间不一致")
	}
	field := "api_key_id"
	if result.Platform == PlatformNewAPI {
		field = "token_id"
	}
	key := billingPositiveID(record[field])
	if key == "" || strings.HasPrefix(key, "-") {
		return "", errors.New("这笔账单没有可确认的上游 Key 编号")
	}
	return key, nil
}

func (s *Service) FollowUsageMismatch(ctx context.Context, siteID, user, ws, key string, last, timeNow time.Time) bool {
	store := s.keyUsageStore()
	if store == nil || businesstime.DateAt(last) != businesstime.DateAt(timeNow) {
		return false
	}
	site, err := s.GetSite(ctx, siteID)
	if err != nil || site == nil || site.UserID != user || site.AdminAccountID != ws || !site.IsEnabled() {
		return false
	}
	snapshot, err := store.GetKeyUsageSnapshot(ctx, siteID)
	if err != nil || snapshot == nil || !snapshot.Complete || snapshot.FailureAt != nil || snapshot.Timezone != businesstime.Timezone || snapshot.BusinessDate != businesstime.DateAt(timeNow) || !snapshot.StartedAt.After(last) {
		return false
	}
	for _, row := range snapshot.Items {
		if row.KeyID == key && !row.Merged {
			return row.TodayAmount == 0
		}
	}
	return false
}
