package upstream

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"transithub/backend/internal/shared/businesstime"
)

// AIQueryWindow keeps the requested precision explicit. Date queries cover
// Singapore calendar days; exact timestamps use a half-open interval.
type AIQueryWindow struct {
	From      time.Time `json:"from"`
	To        time.Time `json:"to"`
	Timezone  string    `json:"timezone"`
	StartDate string    `json:"startDate,omitempty"`
	EndDate   string    `json:"endDate,omitempty"`
}

func ParseAIQueryWindow(from, to, startDate, endDate, timezone string, now time.Time) (AIQueryWindow, error) {
	window := AIQueryWindow{Timezone: businesstime.Timezone}
	if timezone != "" && timezone != businesstime.Timezone {
		return window, errors.New("业务日期请使用 Asia/Singapore 时区")
	}
	if from != "" || to != "" {
		begin, begErr := time.Parse(time.RFC3339, from)
		end, endErr := time.Parse(time.RFC3339, to)
		if startDate != "" || endDate != "" || begErr != nil || endErr != nil ||
			begin.Nanosecond() != 0 || end.Nanosecond() != 0 || !begin.Before(end) || end.After(now) {
			return window, errors.New("请指定有效的秒级起止时间（带时区），结束时间不得晚于现在；日期和时间不可混用")
		}
		window.From, window.To = begin.UTC(), end.UTC()
		return window, nil
	}
	begin, _, begErr := businesstime.Bounds(startDate)
	_, end, endErr := businesstime.Bounds(endDate)
	if begErr != nil || endErr != nil || startDate > endDate || endDate > businesstime.DateAt(now) {
		return window, errors.New("请指定有效的新加坡起止日期，结束日期不得晚于今天")
	}
	window.From, window.To = begin.UTC(), end.Add(time.Nanosecond).UTC()
	window.StartDate, window.EndDate = startDate, endDate
	return window, nil
}

// Business IDs and names come from dedicated business fields only. This check
// rejects credential-like text without comparing against or deriving secrets.
var aiBusinessIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
var aiCredentialShape = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(?:sk[-_]|eyJ[a-z0-9_-]{12,}|bearer\s+|(?:api[_-]?key|access[_-]?token|refresh[_-]?token|password|cookie|authorization)\s*[:=])`)

func LooksLikeAICredential(value string) bool {
	return aiCredentialShape.MatchString(value) || len(credentialMarkers(value)) != 0
}

// UnsafeAIQueryText rejects recognizable credential and masked-Key selectors on
// business query inputs without comparing against any stored secret.
var aiMaskedCredentialShape = regexp.MustCompile(`[^\s*•●]{0,4}[*•●]{3,}[^\s*•●]{0,4}`)

func UnsafeAIQueryText(value string) bool {
	return LooksLikeAICredential(value) || aiMaskedCredentialShape.MatchString(value)
}

func SafeAIBusinessID(value string) bool {
	return aiBusinessIDPattern.MatchString(value) && !LooksLikeAICredential(value)
}

func SafeAIBusinessLabel(value string) bool {
	return value != "" && len(value) <= 256 && strings.TrimSpace(value) == value &&
		!strings.ContainsFunc(value, unicode.IsControl) && !strings.ContainsAny(value, "@?=\\\"'`") &&
		!strings.Contains(strings.ToLower(value), "://") && !LooksLikeAICredential(value) &&
		safeUpstreamMessage(value) == value
}

func SafeAIKeyBusinessName(value, bindingID string) bool {
	if SafeAIBusinessLabel(value) {
		return true
	}
	// Managed NewAPI names can end with the independent real_connection ID.
	// Only the already scoped binding ID may justify this name format.
	if bindingID != "" && SafeAIBusinessID(bindingID) {
		if prefix, ok := strings.CutSuffix(value, "-"+bindingID); ok {
			return len(prefix) <= 17 && SafeAIBusinessLabel(prefix)
		}
	}
	return false
}

type AIBillingSummaryQuery struct {
	SiteID, Group, Model, KeyID, KeyName, BindingID string
	GroupID, GroupName                              string
	BindingGroupID, BindingGroupName                string
	KnownKey                                        bool
	Stream                                          *bool
	RequestType, BillingMode                        string
	BillingType                                     *int
	Window                                          AIQueryWindow
	AsOf                                            time.Time
}

type AIBillingAmountBasis struct {
	RawUnit             string     `json:"rawUnit"`
	QuotaPerUnit        *float64   `json:"quotaPerUnit,omitempty"`
	UnitVerifiedAt      *time.Time `json:"unitVerifiedAt,omitempty"`
	StationAmount       *float64   `json:"stationAmount,omitempty"`
	DisplayAmount       *float64   `json:"displayAmount,omitempty"`
	DisplayMode         string     `json:"displayMode,omitempty"`
	DisplayRate         *float64   `json:"displayRate,omitempty"`
	CurrentRechargeRate *float64   `json:"currentRechargeRate,omitempty"`
	AccountingReference *float64   `json:"accountingReference,omitempty"`
	ConversionNote      string     `json:"conversionNote,omitempty"`
}

type AIBillingSummary struct {
	SiteID          string                `json:"siteId,omitempty"`
	SiteName        string                `json:"siteName,omitempty"`
	Platform        Platform              `json:"platform,omitempty"`
	Status          string                `json:"status"`
	Reason          string                `json:"reason,omitempty"`
	Retryable       bool                  `json:"retryable"`
	Source          string                `json:"source,omitempty"`
	SourcePath      string                `json:"sourcePath,omitempty"`
	RequestedWindow *AIQueryWindow        `json:"requestedWindow,omitempty"`
	Window          *AIQueryWindow        `json:"window,omitempty"`
	Filters         map[string]string     `json:"filters,omitempty"`
	FilterNote      string                `json:"filterNote,omitempty"`
	WindowNote      string                `json:"windowNote,omitempty"`
	KeyIdentityAt   *time.Time            `json:"keyIdentityAt,omitempty"`
	KeyIdentityNote string                `json:"keyIdentityNote,omitempty"`
	Metrics         map[string]float64    `json:"metrics,omitempty"`
	Missing         []string              `json:"missing,omitempty"`
	RateWindow      string                `json:"rateWindow,omitempty"`
	CacheRateNote   string                `json:"cacheRateNote,omitempty"`
	AmountBasis     *AIBillingAmountBasis `json:"amountBasis,omitempty"`
	ObservedAt      *time.Time            `json:"observedAt,omitempty"`
	HTTPStatus      int                   `json:"httpStatus,omitempty"`
	RemoteReason    string                `json:"remoteReason,omitempty"`
}

func billingFailure(result *AIBillingSummary, status, reason string, retry bool) {
	result.Status, result.Reason, result.Retryable = status, reason, retry
}

func billingNetworkFailure(result *AIBillingSummary, err error) {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		billingFailure(result, "partial", "上游账单查询未在本次时间内完成，请继续未读取页或减少查询目标后重试", true)
		return
	}
	var diagnostic StationPerformance
	stationPerformanceFailure(&diagnostic, err)
	result.HTTPStatus = diagnostic.HTTPStatus
	result.RemoteReason = diagnostic.RemoteReason
	billingFailure(result, diagnostic.Status, diagnostic.Reason, diagnostic.Retryable)
	var remote *RequestError
	if !errors.As(err, &remote) || remote.RemoteChallenge {
		return
	}
	switch remote.RemoteReason {
	case "USER_ERROR_VIEW_DISABLED":
		result.RemoteReason = "USER_ERROR_VIEW_DISABLED"
		billingFailure(result, "not_supported", "站方未开放普通用户错误记录查看", false)
	case "API_KEY_NOT_FOUND":
		result.RemoteReason = "API_KEY_NOT_FOUND"
		billingFailure(result, "not_mapped", "站方报告已登记 Key 编号不存在，请核对本站原 Key 及调度站的账号绑定", false)
	case "API_KEY_USAGE_FORBIDDEN":
		result.RemoteReason = "API_KEY_USAGE_FORBIDDEN"
		billingFailure(result, "not_authorized", "站方明确禁止当前普通用户查询该 Key 的用量，请核对本站已保存登录账号及 Key 登记", false)
	case "TOKEN_EXPIRED":
		billingFailure(result, "not_authorized", "站方报告普通用户登录已过期，请在本站重新登录", false)
	case "INVALID_TOKEN":
		billingFailure(result, "not_authorized", "站方报告当前普通用户登录无效，请在本站重新登录", false)
	case "TOKEN_REVOKED":
		billingFailure(result, "not_authorized", "站方报告当前普通用户登录已被撤销，请在本站重新登录", false)
	case "SESSION_BINDING_MISMATCH":
		billingFailure(result, "not_authorized", "站方报告当前登录与账号绑定不匹配，请核对原账号并重新登录", false)
	case "USER_NOT_FOUND":
		billingFailure(result, "not_authorized", "站方报告当前登录用户不存在，请核对原上游账号", false)
	case "USER_INACTIVE":
		billingFailure(result, "not_authorized", "站方报告当前登录用户已停用，请核对上游账号状态", false)
	case "RATE_LIMITED":
		billingFailure(result, "network_error", "站方限制查询频率，请稍后重试", true)
	}
}

var billingRangeLimitMessage = regexp.MustCompile(`^The time range cannot exceed ([0-9]{1,5}) days$`)

// NewAPI's documented range rejection and statistics-pending response are
// known business errors. Project the fixed meaning and numeric limit only,
// not arbitrary response text.
func billingStatFailure(payload map[string]any, status int) *aiReadFailure {
	message, _ := payload["message"].(string)
	if matches := billingRangeLimitMessage.FindStringSubmatch(message); len(matches) == 2 {
		days, err := strconv.Atoi(matches[1])
		if err == nil && days > 0 {
			return &aiReadFailure{status: "not_supported", message: fmt.Sprintf("站方允许的查询时间范围最多 %d 天，请缩短起止时间后重试", days), httpStatus: status}
		}
	}
	if strings.EqualFold(strings.TrimSpace(message), "Statistics are still being calculated. Try again later.") {
		return &aiReadFailure{status: "partial", message: "站方仍在计算用量统计，本次未取得汇总，请稍后重试", httpStatus: status}
	}
	if message == "Invalid user ID" {
		return &aiReadFailure{status: "not_authorized", message: "站方报告当前普通用户编号无效，请核对本站登录账号", httpStatus: status}
	}
	if message == "Failed to query statistics" {
		return &aiReadFailure{status: "partial", message: "站方报告用量统计查询失败，请检查站方统计服务后重试", httpStatus: status}
	}
	if message == "Failed to query logs" {
		return &aiReadFailure{status: "partial", message: "站方报告账单列表查询失败，请稍后重试", httpStatus: status}
	}
	if message == "Failed to query rpm/tpm" {
		return &aiReadFailure{status: "partial", message: "站方报告请求速率统计查询失败，本次未返回账户汇总，请稍后重试", httpStatus: status}
	}
	return &aiReadFailure{status: "partial", message: "站方拒绝账单查询，具体原因无法安全确认；请检查站方接口及设置后重试", httpStatus: status}
}

// A billing query permits only its selected native GET endpoint and, for
// NewAPI, the existing public amount conversion settings endpoint.
func withAIBillingRead(ctx context.Context, site *Site, allowed func(context.Context) bool, slots *AIReadSlots, recordPath ...string) (context.Context, error) {
	ctx, err := WithAIRead(ctx, site.BaseURL, false, allowed, slots)
	if err != nil {
		return ctx, err
	}
	scope := ctx.Value(aiReadContextKey{}).(aiReadScope)
	if scope.base.Scheme != "https" {
		return ctx, errors.New("本站 API 地址需要使用 HTTPS 才能安全查询账户用量")
	}
	scope.stationDiagnostics = true
	scope.billingRead = true
	switch site.Platform {
	case PlatformNewAPI:
		scope.paths = map[string]bool{"/api/log/self/stat": true, "/api/status": true}
	case PlatformSub2API:
		scope.paths = map[string]bool{"/api/v1/usage/stats": true}
	default:
		return ctx, errors.New("本站平台协议尚未确认安全的账户汇总接口")
	}
	if len(recordPath) > 0 {
		if !billingRecordPathAllowed(site.Platform, recordPath[0]) {
			return ctx, errors.New("本站账单请求路径超出已授权的只读接口范围")
		}
		scope.paths = map[string]bool{recordPath[0]: true}
		if site.Platform == PlatformNewAPI {
			scope.paths["/api/status"] = true
		}
	}
	return context.WithValue(ctx, aiReadContextKey{}, scope), nil
}

func billingKeyIDs(stat KeyUsageTodayStat) []string {
	if len(stat.KeyIDs) != 0 {
		return stat.KeyIDs
	}
	return []string{stat.KeyID}
}

func (s *Service) resolveBillingKey(ctx context.Context, site *Site, q AIBillingSummaryQuery) (keyID, keyName string, observed *time.Time, err error) {
	if q.KeyID == "" && q.KeyName == "" {
		return "", "", nil, nil
	}
	if q.KeyID != "" {
		if billingPositiveID(q.KeyID) != q.KeyID {
			return "", "", nil, errors.New("请使用已登记的数字 Key 编号")
		}
	}
	if q.KeyName != "" && !SafeAIKeyBusinessName(q.KeyName, q.BindingID) {
		return "", "", nil, errors.New("Key 名称无法确认为安全的业务名称，请使用已登记业务编号")
	}
	if site.Platform == PlatformSub2API && q.KeyID != "" && q.KeyName == "" {
		return q.KeyID, "", nil, nil
	}
	store := s.keyUsageStore()
	if store == nil {
		return "", "", nil, errors.New("本站没有可用的 Key 业务目录，请核对已登记账号")
	}
	snapshot, readErr := store.GetKeyUsageSnapshot(ctx, site.ID)
	if readErr != nil || snapshot == nil || !snapshot.Complete {
		return "", "", nil, errors.New("本站未取得完整的已保存 Key 业务目录，请核对站点和编号")
	}
	var matches []KeyUsageTodayStat
	for _, item := range snapshot.Items {
		if q.KeyID != "" && !containsBillingID(billingKeyIDs(item), q.KeyID) {
			continue
		}
		if q.KeyName != "" && item.KeyName != q.KeyName {
			continue
		}
		if site.Platform == PlatformNewAPI && q.Group != "" && item.GroupName != q.Group {
			continue
		}
		matches = append(matches, item)
	}
	if len(matches) != 1 || len(billingKeyIDs(matches[0])) != 1 || matches[0].Merged {
		return "", "", nil, errors.New("已保存 Key 业务编号或名称无法唯一对应，请核对站点、Key 编号和分组")
	}
	item := matches[0]
	keyID = billingKeyIDs(item)[0]
	if billingPositiveID(keyID) != keyID {
		return "", "", nil, errors.New("本站 Key 业务编号无效，请重新核对站点记录")
	}
	if site.Platform == PlatformNewAPI {
		if !SafeAIKeyBusinessName(item.KeyName, q.BindingID) {
			return "", "", nil, errors.New("本站只支持按 Key 名称筛选，该名称无法确认为安全业务名称")
		}
		for _, other := range snapshot.Items {
			if other.KeyName == item.KeyName && !containsBillingID(billingKeyIDs(other), keyID) &&
				(q.Group == "" || q.Group == other.GroupName) {
				return "", "", nil, errors.New("本站 Key 名称重复，请明确选择已登记分组和唯一 Key")
			}
		}
		keyName = item.KeyName
	}
	if !snapshot.CollectedAt.IsZero() {
		at := snapshot.CollectedAt.UTC()
		observed = &at
	}
	return keyID, keyName, observed, nil
}

func containsBillingID(ids []string, id string) bool {
	for _, value := range ids {
		if value == id {
			return true
		}
	}
	return false
}

func billingSummaryParams(site *Site, q AIBillingSummaryQuery, now time.Time) (string, url.Values, AIQueryWindow, error) {
	window := q.Window
	params := url.Values{}
	if q.Group != "" && !SafeAIBusinessLabel(q.Group) || q.Model != "" && (!SafeAIBusinessLabel(q.Model) || strings.Contains(q.Model, "%")) {
		return "", nil, window, errors.New("请使用安全的站内分组及精确模型业务名称")
	}
	if q.Model != "" {
		params.Set("model", q.Model)
	}
	switch site.Platform {
	case PlatformNewAPI:
		if q.Stream != nil || q.RequestType != "" || q.BillingType != nil || q.BillingMode != "" {
			return "", nil, window, errors.New("NewAPI 现有账户汇总不支持流式、请求类型及计费类别筛选，可按时间、模型、分组和已登记 Key 查询")
		}
		if window.To.After(now) {
			window.To = now.Truncate(time.Second).UTC()
		}
		if !window.From.Before(window.To) {
			return "", nil, window, errors.New("当前业务日尚无完整秒级查询范围")
		}
		params.Del("model")
		if q.Model != "" {
			params.Set("model_name", q.Model)
		}
		if q.Group != "" {
			params.Set("group", q.Group)
		}
		params.Set("type", "2")
		params.Set("start_timestamp", strconv.FormatInt(window.From.Unix(), 10))
		params.Set("end_timestamp", strconv.FormatInt(window.To.Unix()-1, 10))
		return "/api/log/self/stat", params, window, nil
	case PlatformSub2API:
		if window.StartDate == "" {
			startDate, endDate := businesstime.DateAt(window.From), businesstime.DateAt(window.To.Add(-time.Second))
			start, _, _ := businesstime.Bounds(startDate)
			_, end, _ := businesstime.Bounds(endDate)
			if !start.Equal(window.From) || !end.Add(time.Nanosecond).Equal(window.To) {
				return "", nil, window, errors.New("SUB 账户汇总仅支持新加坡整日，请改用明确日期范围；本站无法安全取得精确小时明细")
			}
			window.StartDate, window.EndDate = startDate, endDate
		}
		if q.Group != "" {
			if billingPositiveID(q.Group) != q.Group {
				return "", nil, window, errors.New("SUB 分组筛选需要实际数字分组编号")
			}
			params.Set("group_id", q.Group)
		}
		if q.Stream != nil && q.RequestType != "" {
			return "", nil, window, errors.New("流式与请求类型筛选不能同时使用，请保留一个条件")
		}
		if q.Stream != nil {
			params.Set("stream", strconv.FormatBool(*q.Stream))
		}
		if q.RequestType != "" {
			switch q.RequestType {
			case "unknown", "sync", "stream", "ws_v2", "cyber", "live":
				params.Set("request_type", q.RequestType)
			default:
				return "", nil, window, errors.New("本站请求类型筛选无效")
			}
		}
		if q.BillingType != nil {
			if *q.BillingType != 0 && *q.BillingType != 1 {
				return "", nil, window, errors.New("计费类型请选择 0（余额）或 1（订阅）")
			}
			params.Set("billing_type", strconv.Itoa(*q.BillingType))
		}
		if q.BillingMode != "" {
			switch q.BillingMode {
			case "token", "image", "per_request", "video":
				params.Set("billing_mode", q.BillingMode)
			default:
				return "", nil, window, errors.New("本站计费模式筛选无效")
			}
		}
		params.Set("start_date", window.StartDate)
		params.Set("end_date", window.EndDate)
		params.Set("timezone", businesstime.Timezone)
		params.Set("include_cache_hit_rate", "true")
		return "/api/v1/usage/stats", params, window, nil
	default:
		return "", nil, window, errors.New("本站没有已确认安全的账户汇总接口")
	}
}

func (s *Service) billingSite(ctx context.Context, user, workspace, siteID string, allowed func(context.Context) bool, slots *AIReadSlots, result *AIBillingSummary) *Site {
	if !allowed(ctx) {
		billingFailure(result, "not_authorized", "当前工作区的读取许可无法确认", false)
		return nil
	}
	site, err := s.GetAIReadSite(ctx, user, workspace, siteID)
	if err != nil || site == nil {
		result.Reason = "当前工作区内没有可读取的所选站点，请查询站点目录后重试"
		return nil
	}
	result.SiteID = site.ID
	if site.Platform == PlatformNewAPI || site.Platform == PlatformSub2API {
		result.Platform = site.Platform
	}
	if SafeAIBusinessLabel(site.Name) {
		result.SiteName = site.Name
	}
	if !site.IsEnabled() {
		billingFailure(result, "disabled", "站点已停用，本次没有读取上游", false)
		return nil
	}
	if SiteReadAuthError(site) != nil {
		billingFailure(result, "not_authorized", "本站登录不可用，请在站点设置中重新登录", false)
		return nil
	}
	site, err = s.PrepareAIReadSession(ctx, site, allowed, slots)
	if err != nil {
		billingNetworkFailure(result, err)
		return nil
	}
	if !AIReadUserSession(site) {
		billingFailure(result, "not_authorized", "本站没有可用的普通用户登录，请在站点设置中重新登录", false)
		return nil
	}
	return site
}

func (s *Service) ReadAIBillingSummary(ctx context.Context, user, workspace string, q AIBillingSummaryQuery, allowed func(context.Context) bool, slots *AIReadSlots) AIBillingSummary {
	result := AIBillingSummary{Status: "not_mapped", RequestedWindow: &q.Window}
	site := s.billingSite(ctx, user, workspace, q.SiteID, allowed, slots, &result)
	if site == nil {
		return result
	}
	return s.readAIBillingSummaryForSite(ctx, user, workspace, site, q, allowed, slots, result)
}

func (s *Service) readAIBillingSummaryForSite(ctx context.Context, user, workspace string, site *Site, q AIBillingSummaryQuery, allowed func(context.Context) bool, slots *AIReadSlots, result AIBillingSummary) AIBillingSummary {
	ctx, path, params, ok := s.prepareBillingSummary(ctx, site, q, allowed, slots, &result)
	if !ok {
		return result
	}

	raw, err := s.platformService.AIReadGET(ctx, site, path, params, true)
	if err != nil {
		billingNetworkFailure(&result, err)
		return result
	}
	at := time.Now().UTC()
	result.ObservedAt = &at
	result.HTTPStatus = 200
	if !s.projectBillingSummary(ctx, site, raw, &result) {
		billingFailure(&result, "shape_changed", "站方没有返回可确认的账户消费汇总，请核对本站接口版本", true)
		return result
	}
	if !s.billingSiteUnchanged(ctx, user, workspace, site) {
		result.Metrics, result.AmountBasis = nil, nil
		billingFailure(&result, "partial", "查询期间本站登录或配置发生变化，结果未采用，请重新查询", true)
	}
	return result
}

func (s *Service) prepareBillingSummary(ctx context.Context, site *Site, q AIBillingSummaryQuery, allowed func(context.Context) bool, slots *AIReadSlots, result *AIBillingSummary) (context.Context, string, url.Values, bool) {
	if site.Platform == PlatformNewAPI && q.KeyID != "" {
		billingFailure(result, "not_supported", "NewAPI 按数字 Key 编号的完整历史汇总须从精确匹配的账单明细统计", false)
		return ctx, "", nil, false
	}
	selectedGroup, otherGroup := q.GroupID, q.GroupName
	if site.Platform == PlatformNewAPI {
		selectedGroup, otherGroup = q.GroupName, q.GroupID
	}
	if selectedGroup != "" {
		if q.Group != "" && q.Group != selectedGroup {
			billingFailure(result, "not_mapped", "指定分组条件不一致", false)
			return ctx, "", nil, false
		}
		q.Group = selectedGroup
	}
	if otherGroup != "" && (site.Platform == PlatformNewAPI && otherGroup != q.BindingGroupID ||
		site.Platform == PlatformSub2API && otherGroup != q.BindingGroupName) {
		billingFailure(result, "not_supported", "请使用本站原生分组筛选（NewAPI 分组名称、Sub2API 数字编号）", false)
		return ctx, "", nil, false
	}
	if q.BindingGroupID != "" || q.BindingGroupName != "" {
		group := q.BindingGroupName
		if site.Platform == PlatformSub2API {
			group = q.BindingGroupID
		}
		if group == "" || q.Group != "" && q.Group != group {
			billingFailure(result, "not_mapped", "指定分组与该账号已登记的上游分组不一致，请核对绑定或直接查询明确的上游分组", false)
			return ctx, "", nil, false
		}
		q.Group = group
	}
	now := time.Now().UTC()
	if !q.AsOf.IsZero() && q.AsOf.Before(now) {
		now = q.AsOf
	}
	path, params, window, err := billingSummaryParams(site, q, now)
	if err != nil {
		billingFailure(result, "not_supported", err.Error(), false)
		return ctx, "", nil, false
	}
	ctx, err = withAIBillingRead(ctx, site, allowed, slots)
	if err != nil {
		billingFailure(result, "not_supported", err.Error(), false)
		return ctx, "", nil, false
	}
	keyID, keyName, keyAt, err := s.resolveBillingKey(ctx, site, q)
	if err != nil {
		billingFailure(result, "not_mapped", err.Error(), false)
		return ctx, "", nil, false
	}
	if keyName != "" {
		params.Set("token_name", keyName)
		result.KeyIdentityNote = "按本站已保存业务名称筛选，历史名称与 Key 编号是否持续一致未获证明"
	} else if keyID != "" {
		params.Set("api_key_id", keyID)
	}
	result.KeyIdentityAt = keyAt
	result.Source, result.SourcePath, result.Window = "own_upstream_usage", path, &window
	result.FilterNote = "所列为站方原生请求条件，实际站点版本的筛选行为尚未独立核验"
	if site.Platform == PlatformSub2API && window.To.After(time.Now()) {
		result.WindowNote = "所选日期包含尚未结束的业务日，汇总仅反映站方查询时已有数据"
	}
	if site.Platform == PlatformNewAPI && window.To.Before(q.Window.To) {
		result.WindowNote = "开放业务日已按查询时刻的上一完整秒截取消费范围"
	}
	result.Filters = make(map[string]string, len(params)+1)
	for key := range params {
		result.Filters[key] = params.Get(key)
	}
	if keyID != "" && keyName != "" {
		result.Filters["registered_key_id"] = keyID
	}

	return ctx, path, params, true
}

func (s *Service) billingSiteUnchanged(ctx context.Context, user, workspace string, site *Site) bool {
	checkCtx := ctx
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		var cancel context.CancelFunc
		checkCtx, cancel = context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
	}
	current, currentErr := s.GetAIReadSite(checkCtx, user, workspace, site.ID)
	return currentErr == nil && current != nil && current.BaseURL == site.BaseURL && current.Platform == site.Platform &&
		s.validateSiteReadResult(checkCtx, *site, *site.Session) == nil
}

func (s *Service) projectBillingSummary(ctx context.Context, site *Site, raw map[string]any, result *AIBillingSummary) bool {
	data, ok := raw["data"].(map[string]any)
	if !ok {
		return false
	}
	result.Metrics = map[string]float64{}
	result.Status = "ok"
	var amount *float64
	if site.Platform == PlatformNewAPI {
		if raw["success"] != true {
			return false
		}
		quota, valid := costLogNumericID(data["quota"], true)
		if !valid {
			return false
		}
		num, _ := strconv.ParseFloat(quota, 64)
		result.Metrics["quota"] = num
		for _, key := range []string{"rpm", "tpm"} {
			if value, valid := costLogNumericID(data[key], true); valid {
				v, _ := strconv.ParseFloat(value, 64)
				result.Metrics[key] = v
				result.RateWindow = "公开协议为当前最近一分钟，本站实际版本的速率时间范围未核实"
			}
		}
		basis := s.billingQuotaBasis(ctx, site, num)
		result.AmountBasis = &basis
		amount = basis.StationAmount
		if amount == nil {
			result.Missing = append(result.Missing, "quotaPerUnit")
			billingFailure(result, "partial", "已取得上游原始额度，暂未确认换算单位；可按原额度核对费用", true)
		}
	} else {
		code, valid := costLogNumericID(raw["code"], true)
		if !valid || code != "0" {
			return false
		}
		for _, key := range []string{"total_requests", "total_input_tokens", "total_output_tokens", "total_cache_tokens", "total_cache_creation_tokens", "total_cache_read_tokens", "total_tokens"} {
			if id, valid := costLogNumericID(data[key], true); valid {
				result.Metrics[key], _ = strconv.ParseFloat(id, 64)
			} else {
				result.Missing = append(result.Missing, key)
			}
		}
		for _, key := range []string{"total_cost", "total_actual_cost", "average_duration_ms"} {
			if value := readNumber(data[key]); value != nil && finiteNonnegative(*value) {
				result.Metrics[key] = *value
			} else {
				result.Missing = append(result.Missing, key)
			}
		}
		if len(result.Metrics) == 0 {
			return false
		}
		if cost, exists := result.Metrics["total_actual_cost"]; exists {
			amount = &cost
		}
		if data["cache_hit_rate_allowed"] == true {
			input, haveInput := result.Metrics["total_input_tokens"]
			creation, haveCreation := result.Metrics["total_cache_creation_tokens"]
			read, haveRead := result.Metrics["total_cache_read_tokens"]
			if total := input + creation + read; haveInput && haveCreation && haveRead && total > 0 {
				result.Metrics["cache_hit_rate_percent"] = read / total * 100
			} else {
				result.CacheRateNote = "站方已允许显示缓存命中率，但本范围缺少有效的输入及缓存分母"
			}
		} else {
			result.CacheRateNote = "站方未明确开放缓存命中率，已保留其实际返回的缓存用量"
		}
		result.AmountBasis = &AIBillingAmountBasis{RawUnit: "station_USD", StationAmount: amount}
		if len(result.Missing) != 0 {
			billingFailure(result, "partial", "已取得站方提供的用量汇总，部分业务字段未返回", false)
		}
	}
	if site.RechargeRate > 0 && isFinite(site.RechargeRate) {
		rate := site.RechargeRate
		result.AmountBasis.CurrentRechargeRate = &rate
		result.AmountBasis.AccountingReference = AIReadAccountingAmount(amount, rate)
		result.AmountBasis.ConversionNote = "按当前已保存充值倍率换算的参考值，历史充值倍率未核实"
		if site.Platform == PlatformNewAPI && result.AmountBasis.QuotaPerUnit != nil {
			result.AmountBasis.ConversionNote = "按查询时核实的额度单位及当前充值倍率换算，历史单位和充值倍率未核实"
		}
	}
	if amount != nil {
		if result.AmountBasis.ConversionNote != "" {
			result.AmountBasis.ConversionNote += "。"
		}
		result.AmountBasis.ConversionNote += "站方计费记录口径，未核实余额、订阅和现金支付的独立变化"
	}
	return true
}

type billingBasisCacheKey struct{}
type billingBasisCache struct{ basis *AIBillingAmountBasis }

func (s *Service) billingQuotaBasis(ctx context.Context, site *Site, quota float64) AIBillingAmountBasis {
	cache, _ := ctx.Value(billingBasisCacheKey{}).(*billingBasisCache)
	if cache != nil && cache.basis != nil {
		basis := *cache.basis
		if basis.QuotaPerUnit != nil {
			basis.StationAmount = quotaToUSDWithUnit(&quota, *basis.QuotaPerUnit)
			if basis.DisplayRate != nil && basis.StationAmount != nil {
				v := *basis.StationAmount * *basis.DisplayRate
				if isFinite(v) {
					basis.DisplayAmount = &v
				}
			}
		}
		return basis
	}
	basis := AIBillingAmountBasis{RawUnit: "quota"}
	var unit *float64
	display := site.Metrics.DisplayCurrency
	var at time.Time
	if display != nil && display.Error == "" && display.usable() && businesstime.DateAt(time.UnixMilli(display.VerifiedAt)) == businesstime.Today() &&
		site.Session.QuotaPerUnit > 0 && isFinite(site.Session.QuotaPerUnit) {
		value := site.Session.QuotaPerUnit
		unit = &value
		at = time.UnixMilli(display.VerifiedAt).UTC()
	} else if raw, err := s.platformService.AIReadGET(ctx, site, "/api/status", nil, false); err == nil && raw["success"] == true {
		d, _ := raw["data"].(map[string]any)
		if value := readNumber(d["quota_per_unit"]); value != nil && *value > 0 && isFinite(*value) {
			unit = value
			at = time.Now().UTC()
			display = parseDisplayCurrency(jsonResponse{Payload: raw, StatusCode: 200, Direct: true}, nil, *unit, at, at)
		}
	}
	if unit != nil {
		basis.QuotaPerUnit = unit
		basis.UnitVerifiedAt = &at
		basis.StationAmount = quotaToUSDWithUnit(&quota, *unit)
		if display != nil && display.usable() && basis.StationAmount != nil {
			if converted := *basis.StationAmount * display.Rate; !math.IsInf(converted, 0) && !math.IsNaN(converted) {
				basis.DisplayMode, basis.DisplayRate, basis.DisplayAmount = display.Mode, &display.Rate, &converted
			}
		}
	}
	if cache != nil {
		saved := basis
		saved.StationAmount, saved.DisplayAmount = nil, nil
		cache.basis = &saved
	}
	return basis
}
