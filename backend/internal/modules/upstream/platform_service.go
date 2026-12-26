package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"transithub/backend/internal/shared/businesstime"
	"transithub/backend/internal/shared/modelcatalog"
)

// jsonUnmarshalString 将 JSON 字符串解析到目标结构。
func jsonUnmarshalString(s string, v any) error {
	return json.Unmarshal([]byte(s), v)
}

// jsonMarshal 将值序列化为 JSON 字节。
func jsonMarshal(v any) ([]byte, error) {
	return json.Marshal(v)
}

const refreshSkewMS int64 = 60_000

const (
	keyUsageRequestAttempts = 2
	keyUsageRequestTimeout  = 20 * time.Second
	keyUsageRetryDelay      = 150 * time.Millisecond
)

const sub2APIAdminRedeemCodesResponseLimitBytes int64 = 2 * 1024 * 1024

type PlatformService struct {
	httpClient               *HTTPClient
	keyUsageMu               sync.Mutex
	keyUsageBatchUnsupported map[string]bool
	costFallbackUnsupported  map[string]bool
	usageRateLimitedUntil    map[string]time.Time
	now                      func() time.Time
}

func NewPlatformService(httpClient *HTTPClient) *PlatformService {
	return &PlatformService{httpClient: httpClient}
}

// newAPIAuthOptions supports both legacy cookie sessions and system access tokens.
// Legacy new-api requires New-Api-User; newer versions identify token users directly.
func newAPIAuthOptions(session Session) requestOptions {
	return requestOptions{
		Cookie:      session.Cookie,
		UserID:      session.UserID,
		AccessToken: session.AccessToken,
		TokenType:   session.TokenType,
	}
}

// sub2APIUserAuthOptions is intentionally limited to user JWTs. Sub2API Admin API
// Keys are accepted only by /api/v1/admin routes and must not leak to user routes.
func sub2APIUserAuthOptions(session Session) requestOptions {
	return requestOptions{AccessToken: session.AccessToken, TokenType: session.TokenType}
}

func adminAuthOptions(session Session) requestOptions {
	if session.Platform == PlatformSub2API && strings.TrimSpace(session.AdminAPIKey) != "" {
		return requestOptions{AdminAPIKey: session.AdminAPIKey}
	}
	if session.Platform == PlatformNewAPI {
		return newAPIAuthOptions(session)
	}
	return sub2APIUserAuthOptions(session)
}

func (s *PlatformService) NormalizeURL(value string) (string, error) {
	trimmed := strings.TrimSpace(value)
	if !strings.Contains(trimmed, "://") {
		trimmed = "https://" + trimmed
	}
	parsed, err := url.Parse(trimmed)
	// 仅允许 http/https，且主机名必须是合法 IP 或域名，拦截明显写错的站点地址。
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || !isValidHost(parsed.Hostname()) {
		return "", newRequestError(ErrorInvalidURL, "")
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/")
	parsed.RawQuery = ""
	parsed.Fragment = ""
	return strings.TrimRight(parsed.String(), "/"), nil
}

func (s *PlatformService) Login(baseURL string, platform Platform, account string, password string) (LoginResult, error) {
	date := businesstime.DateAt(s.keyUsageNow())
	normalizedURL, err := s.NormalizeURL(baseURL)
	if err != nil {
		return LoginResult{}, err
	}
	switch platform {
	case PlatformNewAPI:
		return s.loginNewAPI(normalizedURL, account, password, date)
	case PlatformSub2API:
		return s.loginSub2API(normalizedURL, account, password, date)
	default:
		result, err := s.loginNewAPI(normalizedURL, account, password, date)
		if err == nil {
			return result, nil
		}
		secondResult, secondErr := s.loginSub2API(normalizedURL, account, password, date)
		if secondErr == nil {
			return secondResult, nil
		}
		var detail *RequestError
		if errors.As(secondErr, &detail) {
			combined := *detail
			combined.Reason = ErrorAutoDetectFailed
			combined.Attempts = []FailureAttempt{failureAttempt(PlatformNewAPI, err), failureAttempt(PlatformSub2API, secondErr)}
			return LoginResult{}, &combined
		}
		return LoginResult{}, secondErr
	}
}

func (s *PlatformService) LoginWithToken(baseURL string, platform Platform, account string, accessToken string, refreshToken string, tokenType string) (LoginResult, error) {
	date := businesstime.DateAt(s.keyUsageNow())
	if platform == PlatformNewAPI {
		return LoginResult{}, newRequestError(ErrorAuth, PlatformSub2API)
	}
	normalizedURL, err := s.NormalizeURL(baseURL)
	if err != nil {
		return LoginResult{}, err
	}
	accessToken = strings.TrimSpace(accessToken)
	refreshToken = strings.TrimSpace(refreshToken)
	tokenType = strings.TrimSpace(tokenType)
	if tokenType == "" {
		tokenType = "Bearer"
	}
	session := Session{AuthMode: AuthModeToken, Platform: PlatformSub2API, BaseURL: normalizedURL, AccessToken: accessToken, RefreshToken: refreshToken, TokenType: tokenType}
	if session.RefreshToken != "" {
		refreshedSession, err := s.refreshSub2APISession(session)
		if err != nil {
			return LoginResult{}, err
		}
		session = refreshedSession
	}
	if strings.TrimSpace(session.AccessToken) == "" {
		return LoginResult{}, newRequestError(ErrorAuth, PlatformSub2API)
	}
	metrics, err := s.fetchSub2APIMetrics(session, date)
	if err != nil {
		return LoginResult{}, err
	}
	return LoginResult{Platform: PlatformSub2API, Session: session, Metrics: metrics}, nil
}

// LoginWithUserKey signs in to new-api with the system access token generated in
// Personal Settings -> Security Settings. The matching ID is optional on newer versions.
func (s *PlatformService) LoginWithUserKey(baseURL string, userID string, accessToken string) (LoginResult, error) {
	date := businesstime.DateAt(s.keyUsageNow())
	normalizedURL, err := s.NormalizeURL(baseURL)
	if err != nil {
		return LoginResult{}, err
	}
	userID = strings.TrimSpace(userID)
	accessToken = strings.TrimSpace(accessToken)
	if accessToken == "" {
		return LoginResult{}, newRequestError(ErrorAuth, PlatformNewAPI)
	}
	session := Session{
		AuthMode:    AuthModeUserKey,
		Platform:    PlatformNewAPI,
		BaseURL:     normalizedURL,
		UserID:      userID,
		AccessToken: accessToken,
		TokenType:   "Bearer",
	}
	actualID, _, err := s.readLoginPrincipal(context.Background(), session)
	if err != nil {
		var detail *RequestError
		if userID == "" && errors.As(err, &detail) && (detail.StatusCode == http.StatusUnauthorized || detail.StatusCode >= 200 && detail.StatusCode < 300 && detail.Reason == ErrorBusinessRejected) {
			converted := *detail
			converted.Reason, converted.Stage = ErrorUserKeyDetectFailed, "verify"
			return LoginResult{}, &converted
		}
		return LoginResult{}, err
	}
	if actualID == "" {
		return LoginResult{}, identityCheckError(PlatformNewAPI, "读取 Key 所属用户时，上游回复成功但没有合法的用户编号，无法确定 Key 属于哪个账号。请在上游确认 Key 是否有效，或填写用户 ID 后重试；没有保存，不会修改主站。")
	}
	session.UserID, session.UserIDConfirmed = actualID, true
	unit, currency := s.loginNewAPIStatus(session)
	session.QuotaPerUnit = unit
	metrics, err := s.fetchNewAPIMetrics(session, nil, date)
	if err != nil {
		return LoginResult{}, err
	}
	metrics.DisplayCurrency = currency
	return LoginResult{Platform: PlatformNewAPI, Session: session, Metrics: metrics}, nil
}

func (s *PlatformService) RefreshSession(session Session) (Session, error) {
	return s.RefreshSessionContext(context.Background(), session)
}

// RefreshSessionContext keeps scheduler shutdown responsive while a refresh request is in flight.
func (s *PlatformService) RefreshSessionContext(ctx context.Context, session Session) (Session, error) {
	return s.refreshSessionContextWithWindow(ctx, session, time.Duration(refreshSkewMS)*time.Millisecond, true)
}

func (s *PlatformService) sessionNeedsRefresh(session Session, window time.Duration, inclusive bool) bool {
	if session.Platform == PlatformNewAPI || session.RefreshToken == "" {
		return false
	}
	if session.ExpiresAt != nil {
		remaining := *session.ExpiresAt - s.keyUsageNow().UnixMilli()
		windowMS := window.Milliseconds()
		if remaining > windowMS || (!inclusive && remaining == windowMS) {
			return false
		}
	}
	return true
}

func (s *PlatformService) refreshSessionContextWithWindow(ctx context.Context, session Session, window time.Duration, inclusive bool) (Session, error) {
	if !s.sessionNeedsRefresh(session, window, inclusive) {
		return session, nil
	}
	return s.refreshSub2APISessionContext(ctx, session)
}

func (s *PlatformService) refreshSub2APISession(session Session) (Session, error) {
	return s.refreshSub2APISessionContext(context.Background(), session)
}

func (s *PlatformService) refreshSub2APISessionContext(ctx context.Context, session Session) (Session, error) {
	response, err := s.httpClient.requestJSONWithContext(ctx, session.BaseURL+"/api/v1/auth/refresh", requestOptions{
		Method: http.MethodPost,
		Body: map[string]string{
			"refresh_token": session.RefreshToken,
		},
	})
	if err != nil {
		return Session{}, withFailureStage(err, "refresh", PlatformSub2API)
	}
	data := dataRecord(response.Payload)
	accessToken := firstString(data, []string{"access_token", "accessToken"})
	if accessToken == nil {
		return Session{}, incompleteLogin(PlatformSub2API, "refresh", response)
	}
	refreshToken := session.RefreshToken
	if value := firstString(data, []string{"refresh_token", "refreshToken"}); value != nil {
		refreshToken = *value
	}
	tokenType := session.TokenType
	if value := firstString(data, []string{"token_type", "tokenType"}); value != nil {
		tokenType = *value
	}
	expiresAt := session.ExpiresAt
	if expiresIn := firstNumber(data, []string{"expires_in", "expiresIn"}); expiresIn != nil {
		next := time.Now().UnixMilli() + int64(*expiresIn*1000)
		expiresAt = &next
	}
	return Session{AuthMode: session.AuthMode, Platform: PlatformSub2API, BaseURL: session.BaseURL, UserID: session.UserID, UserIDConfirmed: session.UserIDConfirmed, AccessToken: *accessToken, RefreshToken: refreshToken, TokenType: tokenType, ExpiresAt: expiresAt}, nil
}

func (s *PlatformService) FetchMetrics(session Session) (Metrics, error) {
	return s.FetchMetricsForDate(session, businesstime.DateAt(s.keyUsageNow()))
}

// LoginAdmin 平台中性的 admin 登录：按平台分发到 sub2api 或 new-api 的 admin 登录流程。
// 登录成功后内部已完成 admin 角色校验。
func (s *PlatformService) LoginAdmin(baseURL string, platform Platform, account string, password string) (Session, error) {
	switch platform {
	case PlatformNewAPI:
		return s.LoginNewAPIAdmin(baseURL, account, password)
	default:
		return s.LoginSub2APIAdmin(baseURL, account, password)
	}
}

// LoginAdminWithKey validates a platform management key without converting it
// into a refreshable login session. Sub2API uses x-api-key; new-api uses its
// system access token together with New-Api-User.
func (s *PlatformService) LoginAdminWithKey(baseURL string, platform Platform, key string, userID string) (Session, error) {
	normalizedURL, err := s.NormalizeURL(baseURL)
	if err != nil {
		return Session{}, err
	}
	key = strings.TrimSpace(key)
	userID = strings.TrimSpace(userID)
	if key == "" || (platform == PlatformNewAPI && userID == "") {
		return Session{}, newRequestError(ErrorAuth, platform)
	}

	session := Session{Platform: platform, BaseURL: normalizedURL}
	switch platform {
	case PlatformSub2API:
		session.AdminAPIKey = key
	case PlatformNewAPI:
		session.AccessToken = key
		session.TokenType = "Bearer"
		session.UserID = userID
		session.QuotaPerUnit = s.fetchNewAPIQuotaPerUnit(session)
	default:
		return Session{}, newRequestError(ErrorAuth, platform)
	}
	if err := s.VerifyAdmin(session); err != nil {
		return Session{}, err
	}
	return session, nil
}

// VerifyAdmin 平台中性的 admin 校验：按 session.Platform 分发到对应平台的校验逻辑。
func (s *PlatformService) VerifyAdmin(session Session) error {
	return s.VerifyAdminContext(context.Background(), session)
}

// VerifyAdminContext is the cancellable counterpart used by scheduled work.
func (s *PlatformService) VerifyAdminContext(ctx context.Context, session Session) error {
	switch session.Platform {
	case PlatformNewAPI:
		return s.VerifyNewAPIAdminContext(ctx, session)
	default:
		return s.VerifySub2APIAdminContext(ctx, session)
	}
}

func (s *PlatformService) LoginSub2APIAdmin(baseURL string, email string, password string) (Session, error) {
	normalizedURL, err := s.NormalizeURL(baseURL)
	if err != nil {
		return Session{}, err
	}
	log.Printf("my-sites sub2api admin login start base_url=%s email=%s", safeHost(normalizedURL), email)
	result, err := s.loginSub2API(normalizedURL, email, password)
	if err != nil {
		log.Printf("my-sites sub2api admin login failed base_url=%s email=%s err=%v", safeHost(normalizedURL), email, err)
		return Session{}, err
	}
	log.Printf("my-sites sub2api admin login token received base_url=%s email=%s token_type=%s expires_at_set=%t refresh_token_set=%t", safeHost(normalizedURL), email, result.Session.TokenType, result.Session.ExpiresAt != nil, result.Session.RefreshToken != "")
	if err := s.VerifySub2APIAdmin(result.Session); err != nil {
		log.Printf("my-sites sub2api admin verify failed base_url=%s email=%s err=%v", safeHost(normalizedURL), email, err)
		return Session{}, err
	}
	log.Printf("my-sites sub2api admin verify passed base_url=%s email=%s", safeHost(normalizedURL), email)
	return result.Session, nil
}

// LoginNewAPIAdmin 登录 new-api admin 并校验 role >= 10。
// 登录成功后同时拉取 /api/status 获取 quota 换算配置。
func (s *PlatformService) LoginNewAPIAdmin(baseURL string, username string, password string) (Session, error) {
	normalizedURL, err := s.NormalizeURL(baseURL)
	if err != nil {
		return Session{}, err
	}
	log.Printf("new-api admin login start base_url=%s username=%s", safeHost(normalizedURL), username)
	result, err := s.loginNewAPI(normalizedURL, username, password)
	if err != nil {
		log.Printf("new-api admin login failed base_url=%s username=%s err=%v", safeHost(normalizedURL), username, err)
		return Session{}, err
	}
	if err := s.VerifyNewAPIAdmin(result.Session); err != nil {
		log.Printf("new-api admin verify failed base_url=%s username=%s err=%v", safeHost(normalizedURL), username, err)
		return Session{}, err
	}
	// 拉取 quota 换算配置
	quotaPerUnit := s.fetchNewAPIQuotaPerUnit(result.Session)
	result.Session.QuotaPerUnit = quotaPerUnit
	log.Printf("new-api admin login+verify passed base_url=%s username=%s quota_per_unit=%.0f", safeHost(normalizedURL), username, quotaPerUnit)
	return result.Session, nil
}

// VerifyNewAPIAdmin 调用 /api/user/self 校验 new-api 用户是否为 admin（role >= 10）。
func (s *PlatformService) VerifyNewAPIAdmin(session Session) error {
	return s.VerifyNewAPIAdminContext(context.Background(), session)
}

func (s *PlatformService) VerifyNewAPIAdminContext(ctx context.Context, session Session) error {
	if session.Platform != PlatformNewAPI || !session.IsAuthenticated() {
		return newRequestError(ErrorAuth, PlatformNewAPI)
	}
	response, err := s.httpClient.requestJSONWithContext(ctx, session.BaseURL+"/api/user/self", newAPIAuthOptions(session))
	if err != nil {
		return err
	}
	selfData := dataRecord(response.Payload)
	role := firstNumber(selfData, []string{"role"})
	if role == nil || *role < 10 {
		log.Printf("new-api admin verify role rejected base_url=%s role=%v", safeHost(session.BaseURL), role)
		return newRequestError(ErrorAuth, PlatformNewAPI)
	}
	return nil
}

// fetchNewAPIQuotaPerUnit 调用 /api/status 获取 new-api 的 quota_per_unit 配置。
// 失败时返回默认值 500000。
func (s *PlatformService) fetchNewAPIQuotaPerUnit(session Session) float64 {
	unit, _ := s.loginNewAPIStatus(session)
	return unit
}

func (s *PlatformService) VerifySub2APIAdmin(session Session) error {
	return s.VerifySub2APIAdminContext(context.Background(), session)
}

func (s *PlatformService) VerifySub2APIAdminContext(ctx context.Context, session Session) error {
	if session.Platform != PlatformSub2API {
		log.Printf("my-sites sub2api admin verify skipped invalid_platform=%s base_url=%s", session.Platform, safeHost(session.BaseURL))
		return newRequestError(ErrorAuth, PlatformSub2API)
	}
	if strings.TrimSpace(session.AdminAPIKey) != "" {
		requestURL := session.BaseURL + "/api/v1/admin/groups?page=1&page_size=1"
		_, err := s.httpClient.requestJSONWithContext(ctx, requestURL, adminAuthOptions(session))
		if err != nil {
			log.Printf("my-sites sub2api admin key verify failed url=%s err=%v", safeHost(requestURL), err)
		}
		return err
	}
	requestURL := session.BaseURL + "/api/v1/auth/me"
	log.Printf("my-sites sub2api admin verify request url=%s token_type=%s access_token_set=%t", safeHost(requestURL), session.TokenType, session.AccessToken != "")
	response, err := s.httpClient.requestJSONWithContext(ctx, requestURL, sub2APIUserAuthOptions(session))
	if err != nil {
		log.Printf("my-sites sub2api admin verify request failed url=%s err=%v", safeHost(requestURL), err)
		return err
	}
	record := dataRecord(response.Payload)
	role := firstString(record, []string{"role"})
	log.Printf("my-sites sub2api admin verify response url=%s payload_type=%T data_keys=%s parsed_role=%s", safeHost(requestURL), response.Payload, recordKeys(record), stringValue(role))
	if role == nil || !strings.EqualFold(*role, "admin") {
		log.Printf("my-sites sub2api admin verify role rejected url=%s parsed_role=%s", safeHost(requestURL), stringValue(role))
		return newRequestError(ErrorAuth, PlatformSub2API)
	}
	return nil
}

func recordKeys(record map[string]any) string {
	if len(record) == 0 {
		return ""
	}
	keys := make([]string, 0, len(record))
	for key := range record {
		keys = append(keys, key)
	}
	return strings.Join(keys, ",")
}

func stringValue(value *string) string {
	if value == nil {
		return "<nil>"
	}
	return *value
}

func (s *PlatformService) FetchSub2APIGroupDailyStats(session Session, groups ...[]GroupInfo) ([]GroupDailyStat, error) {
	stats, err := s.fetchSub2APIGroupUsageSummaryStats(session)
	if err == nil {
		return stats, nil
	}
	return s.FetchSub2APIGroupDailyStatsForDate(session, businesstime.Today(), groups...)
}

// FetchSub2APIGroupUsageSummaryStats 只读取分组汇总接口，供短期成本采样使用。
// 汇总失败时直接返回错误，禁止后台采样退回逐 Key 扫描。
func (s *PlatformService) FetchSub2APIGroupUsageSummaryStats(session Session) ([]GroupDailyStat, error) {
	return s.fetchSub2APIGroupUsageSummaryStatsContext(context.Background(), session)
}

func (s *PlatformService) FetchSub2APIGroupUsageSummaryStatsContext(ctx context.Context, session Session) ([]GroupDailyStat, error) {
	return s.fetchSub2APIGroupUsageSummaryStatsContext(ctx, session)
}

// FetchSub2APIGroupDailyStatsForDate 跳过无日期参数的 usage-summary，按指定新加坡业务日查询。
func (s *PlatformService) FetchSub2APIGroupDailyStatsForDate(session Session, date string, groups ...[]GroupInfo) ([]GroupDailyStat, error) {
	stats, err := s.fetchSub2APIKeyGroupDailyStatsForDate(session, date)
	if err == nil {
		return stats, nil
	}
	if err := s.VerifySub2APIAdmin(session); err != nil {
		return nil, err
	}
	statsURL := session.BaseURL + "/api/v1/admin/dashboard/groups?start_date=" + date + "&end_date=" + date + "&timezone=" + url.QueryEscape(businesstime.Timezone)
	response, err := s.httpClient.requestJSON(statsURL, adminAuthOptions(session))
	if err != nil {
		return nil, err
	}
	items := dataArray(response.Payload)
	if len(items) == 0 {
		if groups, ok := dataRecord(response.Payload)["groups"].([]any); ok {
			items = groups
		}
	}
	stats = make([]GroupDailyStat, 0, len(items))
	for _, item := range items {
		name := firstString(item, []string{"group_name", "groupName", "name"})
		if name == nil || strings.TrimSpace(*name) == "" {
			continue
		}
		stats = append(stats, GroupDailyStat{GroupName: *name, TodayActualCost: sub2APIGroupDailyCost(item)})
	}
	return stats, nil
}

// FetchSub2APIAdminGroupDailyStatsByIDForDate 读取指定新加坡业务日的主站分组营收。
// 严格归因依赖稳定 group_id，因此该方法不使用逐 Key 或分组名称回退。
func (s *PlatformService) FetchSub2APIAdminGroupDailyStatsByIDForDate(session Session, date string) ([]GroupDailyStat, error) {
	if session.Platform != PlatformSub2API || !session.IsAuthenticated() {
		return nil, newRequestError(ErrorAuth, PlatformSub2API)
	}
	statsURL := session.BaseURL + "/api/v1/admin/dashboard/groups?start_date=" + date + "&end_date=" + date + "&timezone=" + url.QueryEscape(businesstime.Timezone)
	response, err := s.httpClient.requestJSON(statsURL, adminAuthOptions(session))
	if err != nil {
		return nil, err
	}
	items, ok := sub2APIAdminDashboardGroupItems(response.Payload)
	if !ok {
		return nil, newRequestError(ErrorInvalidResponse, PlatformSub2API)
	}
	stats := make([]GroupDailyStat, 0, len(items))
	seenGroupIDs := make(map[string]struct{}, len(items))
	for _, item := range items {
		id := strings.TrimSpace(firstStringy(item, []string{"group_id", "groupId"}))
		cost := sub2APIGroupDailyCostPtr(item)
		if id == "" || cost == nil {
			return nil, newRequestError(ErrorInvalidResponse, PlatformSub2API)
		}
		if _, duplicate := seenGroupIDs[id]; duplicate {
			return nil, newRequestError(ErrorInvalidResponse, PlatformSub2API)
		}
		seenGroupIDs[id] = struct{}{}
		name := ""
		if value := firstString(item, []string{"group_name", "groupName", "name"}); value != nil {
			name = strings.TrimSpace(*value)
		}
		stats = append(stats, GroupDailyStat{GroupID: id, GroupName: name, TodayActualCost: *cost})
	}
	return stats, nil
}

func sub2APIAdminDashboardGroupItems(payload any) ([]any, bool) {
	record, ok := payload.(map[string]any)
	if !ok {
		return nil, false
	}
	if rawData, exists := record["data"]; exists {
		switch data := rawData.(type) {
		case []any:
			return data, true
		case map[string]any:
			groups, ok := data["groups"].([]any)
			return groups, ok
		default:
			return nil, false
		}
	}
	groups, ok := record["groups"].([]any)
	return groups, ok
}

// FetchSub2APIAdminUsageStats 调用管理员的 sub2api 站点 /api/v1/admin/usage/stats 接口，
// 查询指定日期范围内的总实际消费（即站点的盈利额度）。
// startDate 和 endDate 格式为 "2006-01-02"，查询当天数据时两者传同一天即可。
func (s *PlatformService) FetchSub2APIAdminUsageStats(session Session, startDate, endDate string) (float64, error) {
	if session.Platform != PlatformSub2API || !session.IsAuthenticated() {
		return 0, newRequestError(ErrorAuth, PlatformSub2API)
	}
	statsURL := session.BaseURL + "/api/v1/admin/usage/stats?start_date=" + startDate + "&end_date=" + endDate + "&timezone=" + url.QueryEscape(businesstime.Timezone)
	response, err := s.httpClient.requestJSON(statsURL, adminAuthOptions(session))
	if err != nil {
		return 0, err
	}
	data := dataRecord(response.Payload)
	cost := firstNumber(data, []string{"total_actual_cost", "totalActualCost", "total_cost", "totalCost"})
	if cost == nil {
		return 0, nil
	}
	return *cost, nil
}

// 单独客户每日消费读取失败的区分原因：主站返回了内容，但不能当作消费金额使用。
const (
	GiftUsageMissingCost  = "admin.upstream.errors.giftUsageMissingCost"
	GiftUsageNegativeCost = "admin.upstream.errors.giftUsageNegativeCost"
)

// FetchSub2APIAdminUserUsageCost 按主站用户查询指定新加坡业务日期范围内的实际消费（与总营收同一口径），
// 只读调用 GET /api/v1/admin/usage/stats?user_id=…。缺少消费金额或金额为负时报错，不当作 0，
// 错误带实际状态码和区分原因，调用方据此写出白话原因。
func (s *PlatformService) FetchSub2APIAdminUserUsageCost(session Session, mainUserID, startDate, endDate string) (float64, error) {
	if session.Platform != PlatformSub2API {
		return 0, newRequestError(ErrorUnsupported, session.Platform)
	}
	if !session.IsAuthenticated() {
		return 0, newRequestError(ErrorAuth, PlatformSub2API)
	}
	query := url.Values{}
	query.Set("user_id", strings.TrimSpace(mainUserID))
	query.Set("start_date", startDate)
	query.Set("end_date", endDate)
	query.Set("timezone", businesstime.Timezone)
	response, err := s.httpClient.requestJSON(session.BaseURL+"/api/v1/admin/usage/stats?"+query.Encode(), adminAuthOptions(session))
	if err != nil {
		return 0, err
	}
	cost := firstNumber(dataRecord(response.Payload), []string{"total_actual_cost", "totalActualCost"})
	if cost == nil {
		requestErr := newRequestErrorWithStatus(ErrorInvalidResponse, PlatformSub2API, response.StatusCode)
		requestErr.Reason = GiftUsageMissingCost
		return 0, requestErr
	}
	if *cost < 0 {
		requestErr := newRequestErrorWithStatus(ErrorInvalidResponse, PlatformSub2API, response.StatusCode)
		requestErr.Reason = GiftUsageNegativeCost
		return 0, requestErr
	}
	return *cost, nil
}

// FetchAdminUsageStatsForScope 按管理员账号/渠道和主站分组读取指定业务日用量。
// 该能力目前只对 Sub2API 有明确的 account_id + group_id 合同；其他平台不猜测替代接口。
func (s *PlatformService) FetchAdminUsageStatsForScope(session Session, accountID, groupID, startDate, endDate string) (AdminUsageStats, error) {
	if session.Platform != PlatformSub2API {
		return AdminUsageStats{}, newRequestError(ErrorUnsupported, session.Platform)
	}
	if !session.IsAuthenticated() {
		return AdminUsageStats{}, newRequestError(ErrorAuth, PlatformSub2API)
	}
	query := url.Values{}
	query.Set("start_date", startDate)
	query.Set("end_date", endDate)
	query.Set("timezone", businesstime.Timezone)
	if strings.TrimSpace(accountID) != "" {
		query.Set("account_id", strings.TrimSpace(accountID))
	}
	if strings.TrimSpace(groupID) != "" {
		query.Set("group_id", strings.TrimSpace(groupID))
	}
	response, err := s.httpClient.requestJSON(session.BaseURL+"/api/v1/admin/usage/stats?"+query.Encode(), adminAuthOptions(session))
	if err != nil {
		return AdminUsageStats{}, err
	}
	data := dataRecord(response.Payload)
	actual := firstNumber(data, []string{"total_actual_cost", "totalActualCost"})
	if actual == nil {
		return AdminUsageStats{}, newRequestError(ErrorInvalidResponse, PlatformSub2API)
	}
	stats := AdminUsageStats{TotalActualCost: *actual}
	stats.TotalAccountCost = firstNumber(data, []string{"total_account_cost", "totalAccountCost"})
	if requests := firstNumber(data, []string{"total_requests", "totalRequests"}); requests != nil {
		stats.TotalRequests = int64(*requests)
	}
	return stats, nil
}

// FetchSub2APIAdminSiteBalance 使用默认过滤规则（排除 admin 角色）统计站点用户总余额。
// my_sites 模块调用此方法时无需关心自定义筛选条件。
func (s *PlatformService) FetchSub2APIAdminSiteBalance(session Session) (AdminSiteBalance, error) {
	return s.FetchSub2APIAdminSiteBalanceFiltered(session, BalanceFilter{ExcludeAdmin: true})
}

// FetchSub2APIAdminSiteBalanceFiltered 按自定义过滤规则统计站点用户总余额。
// 先获取第 1 页以确定总数，然后并发获取剩余页面（并发上限 5），
// 对每个用户按 filter 条件判断是否跳过，最后汇总余额。
func (s *PlatformService) FetchSub2APIAdminSiteBalanceFiltered(session Session, filter BalanceFilter) (AdminSiteBalance, error) {
	if session.Platform != PlatformSub2API || !session.IsAuthenticated() {
		return AdminSiteBalance{}, newRequestError(ErrorAuth, PlatformSub2API)
	}

	const pageSize = 100
	const maxConcurrency = 5
	authOptions := adminAuthOptions(session)

	// 第 1 页顺序获取，确定总用户数。
	firstURL := session.BaseURL + "/api/v1/admin/users?page=1&page_size=" + strconvInt(pageSize)
	firstResponse, err := s.httpClient.requestJSON(firstURL, authOptions)
	if err != nil {
		return AdminSiteBalance{}, err
	}
	firstUsers := dataArray(firstResponse.Payload)
	if len(firstUsers) == 0 {
		return AdminSiteBalance{Balance: 0}, nil
	}
	totalBalance := sumFilteredBalances(firstUsers, filter)

	// 判断是否只有一页。
	total, hasTotal := paginationTotal(firstResponse.Payload)
	if (!hasTotal && len(firstUsers) < pageSize) || (hasTotal && pageSize >= total) {
		return AdminSiteBalance{Balance: totalBalance}, nil
	}

	// 计算剩余页数，并发获取。
	totalPages := (total + pageSize - 1) / pageSize
	if !hasTotal {
		totalPages = 1000
	}

	sem := make(chan struct{}, maxConcurrency)
	var mu sync.Mutex
	var wg sync.WaitGroup
	var fetchErr error

	for page := 2; page <= totalPages; page++ {
		wg.Add(1)
		sem <- struct{}{}
		go func(page int) {
			defer wg.Done()
			defer func() { <-sem }()

			pageURL := session.BaseURL + "/api/v1/admin/users?page=" + strconvInt(int64(page)) + "&page_size=" + strconvInt(pageSize)
			response, err := s.httpClient.requestJSON(pageURL, authOptions)
			if err != nil {
				mu.Lock()
				if fetchErr == nil {
					fetchErr = err
				}
				mu.Unlock()
				return
			}
			users := dataArray(response.Payload)
			if len(users) == 0 {
				return
			}
			pageBalance := sumFilteredBalances(users, filter)
			mu.Lock()
			totalBalance += pageBalance
			mu.Unlock()
		}(page)
	}
	wg.Wait()

	if fetchErr != nil {
		return AdminSiteBalance{}, fetchErr
	}
	return AdminSiteBalance{Balance: totalBalance}, nil
}

// sumFilteredBalances 对一页用户数据按过滤条件计算余额小计。
func sumFilteredBalances(users []any, filter BalanceFilter) float64 {
	var sum float64
	for _, user := range users {
		if filter.ExcludeAdmin {
			role := firstString(user, []string{"role"})
			if role != nil && strings.EqualFold(strings.TrimSpace(*role), "admin") {
				continue
			}
		}
		balance := firstNumber(user, []string{"balance"})
		if balance == nil {
			continue
		}
		if balanceAboveConfiguredThreshold(*balance, filter.ExcludeBalances) {
			continue
		}
		sum += *balance
	}
	return sum
}

// FetchSub2APIAdminGroups 获取管理员站点的所有分组列表。
// 复用 fetchSub2APIAvailableGroupsWithRates，与 fetchSub2APIMetrics 共用同一套
// "默认倍率 + 专属倍率覆盖" 解析逻辑，避免两个入口分别维护、其中一个遗漏修复。
func (s *PlatformService) FetchSub2APIAdminGroups(session Session) ([]GroupInfo, error) {
	if strings.TrimSpace(session.AdminAPIKey) != "" {
		adminGroups, err := s.FetchSub2APIAdminAllGroups(session)
		if err != nil {
			return nil, err
		}
		groups := make([]GroupInfo, 0, len(adminGroups))
		for _, group := range adminGroups {
			platform := group.Platform
			groups = append(groups, GroupInfo{
				ID:                group.ID,
				Name:              group.Name,
				Platform:          &platform,
				Multiplier:        group.Multiplier,
				MultiplierDisplay: group.MultiplierDisplay,
			})
		}
		return groups, nil
	}
	return s.fetchSub2APIAvailableGroupsWithRates(session)
}

// fetchSub2APIAvailableGroupsWithRates 获取 sub2api 用户可见分组列表，并按 sub2api 文档规则
// 合并专属倍率：
//  1. 先以 /api/v1/groups/available 的 rate_multiplier 作为每个分组的默认倍率。
//  2. 再拉取 /api/v1/groups/rates，按相同分组 ID 覆盖默认倍率。
//  3. /groups/rates 缺失某个 ID 时保留默认倍率；出现 available 不包含的未知 ID 时不新增分组
//     （缺少 name、platform 等基础展示字段）。
//
// Multiplier/MultiplierDisplay 始终表示最终生效倍率，供现有业务计算直接使用；
// DefaultMultiplier/DedicatedMultiplier/HasDedicatedMultiplier 是新增的向后兼容字段，
// 仅供前端展示"默认倍率 -> 专属倍率"提示。
//
// /groups/rates 请求失败（含旧版 sub2api 没有该接口的 404）时不影响返回结果，只回退到
// 默认倍率并记录日志，因为 available 已经提供了完整的基础分组列表；调用方（登录、同步）
// 因此不会因为这一个可选接口失败而整体失败。
func (s *PlatformService) fetchSub2APIAvailableGroupsWithRates(session Session) ([]GroupInfo, error) {
	groups, _, _, err := s.fetchSub2APIAvailableGroupsWithRatesAudited(session)
	return groups, err
}

func (s *PlatformService) fetchSub2APIAvailableGroupsWithRatesAudited(session Session) ([]GroupInfo, *GroupSnapshotAudit, *RateNoticeObservation, error) {
	if session.Platform != PlatformSub2API || strings.TrimSpace(session.AccessToken) == "" {
		return nil, nil, nil, newRequestError(ErrorAuth, PlatformSub2API)
	}
	authOptions := sub2APIUserAuthOptions(session)

	response, err := s.httpClient.requestJSON(session.BaseURL+"/api/v1/groups/available", authOptions)
	if err != nil {
		return nil, nil, nil, err
	}

	rateOverrides := map[string]float64{}
	ratesResponse, ratesErr := s.httpClient.requestJSON(session.BaseURL+"/api/v1/groups/rates", authOptions)
	if ratesErr != nil {
		log.Printf("[sub2api-groups] /api/v1/groups/rates 拉取失败，回退默认倍率 base_url=%s err=%v", safeHost(session.BaseURL), ratesErr)
	} else {
		rateOverrides = sub2APIGroupRateOverrides(ratesResponse.Payload)
	}

	groups := make([]GroupInfo, 0)
	for _, item := range dataArray(response.Payload) {
		id := groupID(item)
		name := defaultDisplay
		if value := firstString(item, []string{"name"}); value != nil {
			name = *value
		}
		if name == defaultDisplay {
			continue
		}
		platform := firstString(item, []string{"platform"})
		defaultRate := firstNumber(item, []string{"rate_multiplier"})

		group := GroupInfo{
			ID:                       id,
			Name:                     name,
			Platform:                 platform,
			Multiplier:               defaultRate,
			MultiplierDisplay:        multiplier(defaultRate),
			DefaultMultiplier:        defaultRate,
			DefaultMultiplierDisplay: multiplier(defaultRate),
		}

		if dedicatedRate, ok := rateOverrides[id]; ok && id != "" {
			rate := dedicatedRate
			group.Multiplier = &rate
			group.MultiplierDisplay = multiplier(&rate)
			group.DedicatedMultiplier = &rate
			group.DedicatedMultiplierDisplay = multiplier(&rate)
			group.HasDedicatedMultiplier = true
		}

		groups = append(groups, group)
	}
	audit := auditSub2APIGroups(response.Payload, ratesResponse.Payload, ratesErr, groups, authOptions)
	observation := observationFromGroupAudit(audit, s.keyUsageNow())
	if ratesErr != nil {
		observation.Confirmed = false
		observation.Reason = safeCostReason("读取专属倍率失败：" + costFailureCause(ratesErr) + "；本次仅沿用默认倍率显示，请重新同步并核查上游倍率接口")
	}
	return groups, audit, observation, nil
}

// sub2APIGroupRateOverrides 将 /api/v1/groups/rates 的响应解析为 "分组 ID -> 专属倍率" 映射。
// 兼容 sub2api 上游包装层可能出现的几种形态：
//   - {"data": {"1": 0.8, "2": 1.2}}                       对象 map，key 为分组 ID
//   - {"data": [{"group_id": 1, "rate_multiplier": 0.8}]}  对象数组，包在 data 里
//   - [{"groupId": "1", "rateMultiplier": "0.8"}]          未包装的对象数组
//
// 缺少 ID 或倍率不是有效数字的条目会被静默忽略，不影响其余覆盖项按 ID 生效。
func sub2APIGroupRateOverrides(payload any) map[string]float64 {
	overrides := map[string]float64{}

	var dataValue any = payload
	if record, ok := payload.(map[string]any); ok {
		if data, exists := record["data"]; exists {
			dataValue = data
		}
	}

	switch typed := dataValue.(type) {
	case map[string]any:
		for id, value := range typed {
			id = strings.TrimSpace(id)
			if id == "" {
				continue
			}
			if rate := readNumber(value); rate != nil {
				overrides[id] = *rate
			}
		}
	case []any:
		for _, item := range typed {
			id := groupID(item)
			if id == "" {
				continue
			}
			rate := firstNumber(item, []string{"rate_multiplier", "rateMultiplier", "multiplier", "rate"})
			if rate == nil {
				continue
			}
			overrides[id] = *rate
		}
	}
	return overrides
}

// AdminGroupInfo 是 /api/v1/admin/groups 返回的完整分组信息，
// 包含 status、is_exclusive、subscription_type 等管理端专有字段。
type AdminGroupInfo struct {
	ID                     string
	Name                   string
	Platform               string
	Status                 string // active / inactive
	IsExclusive            bool   // true = 专属分组
	SubscriptionType       string // standard / subscription
	Multiplier             *float64
	MultiplierDisplay      string
	InventoryResponseTimes []InventoryResponseTime `json:"-"`
	InventoryTimeEvidence  *InventoryTimeEvidence  `json:"-"`
}

// FetchSub2APIAdminAllGroups 通过 /api/v1/admin/groups 获取管理端全量分组列表，
// 包括专属分组、已禁用分组等 /api/v1/groups/available 不返回的条目。
func (s *PlatformService) FetchSub2APIAdminAllGroups(session Session) ([]AdminGroupInfo, error) {
	return s.fetchSub2APIAdminAllGroupsContext(context.Background(), session)
}

func (s *PlatformService) fetchSub2APIAdminAllGroupsContext(ctx context.Context, session Session) ([]AdminGroupInfo, error) {
	if session.Platform != PlatformSub2API || !session.IsAuthenticated() {
		return nil, newRequestError(ErrorAuth, PlatformSub2API)
	}
	authOptions := adminAuthOptions(session)
	authOptions.NoRedirect = true
	const pageSize = 100
	const maxPages = 100
	items := make([]map[string]any, 0)
	seenIDs := make(map[string]struct{})
	expectedTotal := 0
	hasExpectedTotal := false
	complete := false
	responseTimes := make([]InventoryResponseTime, 0)
	for page := 1; page <= maxPages; page++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		pageURL := session.BaseURL + "/api/v1/admin/groups?page=" + strconv.Itoa(page) + "&page_size=" + strconv.Itoa(pageSize)
		pageOptions := optionsWithURLSecrets(authOptions, pageURL)
		response, err := s.httpClient.requestJSONWithContext(ctx, pageURL, pageOptions)
		if err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		responseTimes = append(responseTimes, InventoryResponseTime{HTTPDate: response.Header.Get("Date"), ReceivedAt: response.ReceivedAt})
		// 主站有时用 HTTP 200 加非零的 code 表示业务失败（限流等）：它带的空清单不能当成“分组清单是空的”。
		if failure := groupStatsBusinessFailure(response.Payload, pageOptions); failure != nil {
			return nil, failure
		}
		pageItems, wholeArray, validItems := sub2APIGroupPageItems(response.Payload)
		meta, validMeta := sub2APIInventoryMetadata(response.Payload, page, pageSize)
		if !validItems || !validMeta {
			return nil, newRequestError(ErrorInvalidResponse, PlatformSub2API)
		}
		if hasExpectedTotal {
			if !meta.hasTotal || meta.total != expectedTotal {
				return nil, newRequestError(ErrorInvalidResponse, PlatformSub2API)
			}
		} else if meta.hasTotal {
			expectedTotal, hasExpectedTotal = meta.total, true
		}
		for _, raw := range pageItems {
			item, ok := raw.(map[string]any)
			if !ok {
				return nil, newRequestError(ErrorInvalidResponse, PlatformSub2API)
			}
			id, validID := strictSub2APIInventoryID(item["id"])
			if !validID {
				return nil, newRequestError(ErrorInvalidResponse, PlatformSub2API)
			}
			if _, duplicate := seenIDs[id]; duplicate {
				return nil, newRequestError(ErrorInvalidResponse, PlatformSub2API)
			}
			seenIDs[id] = struct{}{}
			items = append(items, item)
		}
		// Older versions return the entire group inventory as an array, with
		// optional terminal metadata. Preserve that complete-list contract
		// only when the original strict validator proves every item is present.
		if page == 1 && wholeArray {
			if _, completeArray := strictSub2APIGroupItems(response.Payload); completeArray {
				complete = true
				break
			}
		}
		finished, validPage := sub2APIInventoryPageFinished(response.Payload, page, pageSize, len(pageItems), len(items))
		if !validPage {
			return nil, newRequestError(ErrorInvalidResponse, PlatformSub2API)
		}
		if finished {
			complete = true
			break
		}
	}
	if !complete {
		return nil, newRequestError(ErrorInvalidResponse, PlatformSub2API)
	}
	evidence := &InventoryTimeEvidence{responses: responseTimes}
	groups := make([]AdminGroupInfo, 0, len(items))
	for _, item := range items {
		id, _ := strictSub2APIInventoryID(item["id"])
		name := defaultDisplay
		if value := firstString(item, []string{"name"}); value != nil {
			name = *value
		}
		if name == defaultDisplay || strings.TrimSpace(name) == "" {
			name = "未命名分组（" + id + "）"
		}
		platform := ""
		if value := firstString(item, []string{"platform"}); value != nil {
			platform = *value
		}
		// status 为字符串，如 active / inactive
		status := ""
		if value := firstString(item, []string{"status"}); value != nil {
			status = *value
		}
		// is_exclusive 标识专属分组
		isExclusive := false
		if v, ok := item["is_exclusive"].(bool); ok {
			isExclusive = v
		}
		// subscription_type 区分普通分组(standard)和订阅分组(subscription)
		subscriptionType := ""
		if value := firstString(item, []string{"subscription_type"}); value != nil {
			subscriptionType = *value
		}
		rate := firstNumber(item, []string{"rate_multiplier"})
		groups = append(groups, AdminGroupInfo{
			ID:                     id,
			Name:                   name,
			Platform:               platform,
			Status:                 status,
			IsExclusive:            isExclusive,
			SubscriptionType:       subscriptionType,
			Multiplier:             rate,
			MultiplierDisplay:      multiplier(rate),
			InventoryResponseTimes: responseTimes,
			InventoryTimeEvidence:  evidence,
		})
	}
	return groups, nil
}

// balanceAboveConfiguredThreshold 检查余额是否严格高于配置的排除阈值。
func balanceAboveConfiguredThreshold(balance float64, excludes []float64) bool {
	threshold, ok := configuredBalanceThreshold(excludes)
	return ok && balance > threshold
}

// configuredBalanceThreshold 返回排除配置中最小的有限非负值。
func configuredBalanceThreshold(excludes []float64) (float64, bool) {
	var threshold float64
	found := false
	for _, value := range excludes {
		if !isFinite(value) || value < 0 {
			continue
		}
		if !found || value < threshold {
			threshold = value
			found = true
		}
	}
	return threshold, found
}

// balanceExcluded 检查余额值是否在排除列表中（使用 epsilon 比较避免浮点精度问题）。
func balanceExcluded(balance float64, excludes []float64) bool {
	const epsilon = 1e-9
	for _, v := range excludes {
		if math.Abs(balance-v) < epsilon {
			return true
		}
	}
	return false
}

func (s *PlatformService) fetchSub2APIGroupUsageSummaryStats(session Session) ([]GroupDailyStat, error) {
	return s.fetchSub2APIGroupUsageSummaryStatsContext(context.Background(), session)
}

func (s *PlatformService) fetchSub2APIGroupUsageSummaryStatsContext(ctx context.Context, session Session) ([]GroupDailyStat, error) {
	if session.Platform != PlatformSub2API || !session.IsAuthenticated() {
		return nil, newRequestError(ErrorAuth, PlatformSub2API)
	}
	groupNames := map[string]string{}
	if strings.TrimSpace(session.AdminAPIKey) != "" {
		groups, err := s.fetchSub2APIAdminAllGroupsContext(ctx, session)
		if err != nil {
			return nil, err
		}
		for _, group := range groups {
			if group.ID != "" && strings.TrimSpace(group.Name) != "" {
				groupNames[group.ID] = strings.TrimSpace(group.Name)
			}
		}
	} else {
		groupsResponse, err := s.httpClient.requestJSONWithContext(ctx, session.BaseURL+"/api/v1/groups/available", sub2APIUserAuthOptions(session))
		if err != nil {
			return nil, err
		}
		for _, item := range dataArray(groupsResponse.Payload) {
			id := groupID(item)
			name := firstString(item, []string{"name"})
			if id == "" || name == nil || strings.TrimSpace(*name) == "" {
				continue
			}
			groupNames[id] = strings.TrimSpace(*name)
		}
	}
	if len(groupNames) == 0 {
		return nil, newRequestError(ErrorInvalidResponse, PlatformSub2API)
	}
	usageResponse, err := s.httpClient.requestJSONWithContext(ctx, session.BaseURL+"/api/v1/admin/groups/usage-summary", adminAuthOptions(session))
	if err != nil {
		return nil, err
	}
	items := dataArray(usageResponse.Payload)
	if len(items) == 0 {
		return nil, newRequestError(ErrorInvalidResponse, PlatformSub2API)
	}
	stats := make([]GroupDailyStat, 0, len(items))
	for _, item := range items {
		usageGroupID := firstStringy(item, []string{"group_id", "groupId"})
		if usageGroupID == "" {
			continue
		}
		name := groupNames[usageGroupID]
		if name == "" {
			continue
		}
		cost, ok := sub2APIUsageSummaryCostValue(item)
		if !ok {
			continue
		}
		stats = append(stats, GroupDailyStat{GroupID: usageGroupID, GroupName: name, TodayActualCost: cost})
	}
	if len(stats) == 0 {
		return nil, newRequestError(ErrorInvalidResponse, PlatformSub2API)
	}
	return stats, nil
}

func sub2APIUsageSummaryCost(item any) float64 {
	cost, _ := sub2APIUsageSummaryCostValue(item)
	return cost
}

func sub2APIUsageSummaryCostValue(item any) (float64, bool) {
	cost := firstNumber(item, []string{"today_cost", "todayCost", "today_actual_cost", "todayActualCost"})
	if cost == nil || math.IsNaN(*cost) || math.IsInf(*cost, 0) {
		return 0, false
	}
	return *cost, true
}

func (s *PlatformService) fetchSub2APIKeyGroupDailyStatsForDate(session Session, date string) ([]GroupDailyStat, error) {
	if session.Platform != PlatformSub2API || strings.TrimSpace(session.AccessToken) == "" {
		return nil, newRequestError(ErrorAuth, PlatformSub2API)
	}
	authOptions := requestOptions{AccessToken: session.AccessToken, TokenType: session.TokenType}
	keysResponse, err := s.httpClient.requestJSON(session.BaseURL+"/api/v1/keys", authOptions)
	if err != nil {
		return nil, err
	}
	keys := dataArray(keysResponse.Payload)
	if len(keys) == 0 {
		return nil, newRequestError(ErrorInvalidResponse, PlatformSub2API)
	}
	totals := map[string]float64{}
	for _, item := range keys {
		keyID := firstNumber(item, []string{"id"})
		groupName := sub2APIKeyGroupName(item)
		if keyID == nil || strings.TrimSpace(groupName) == "" || groupName == defaultDisplay {
			continue
		}
		// Sub2API exposes reliable per-key daily usage through /usage/stats. Each
		// key carries its group object from /keys, so summing every key's actual cost
		// by group gives a group-level total even when the admin dashboard endpoint is
		// unavailable for ordinary upstream tokens.
		statsURL := session.BaseURL + "/api/v1/usage/stats?start_date=" + date + "&end_date=" + date + "&api_key_id=" + strconvInt(int64(*keyID)) + "&timezone=" + url.QueryEscape(businesstime.Timezone)
		statsResponse, err := s.httpClient.requestJSON(statsURL, authOptions)
		if err != nil {
			return nil, err
		}
		totals[groupName] += sub2APIUsageStatsCost(dataRecord(statsResponse.Payload))
	}
	stats := make([]GroupDailyStat, 0, len(totals))
	for groupName, total := range totals {
		stats = append(stats, GroupDailyStat{GroupName: groupName, TodayActualCost: total})
	}
	return stats, nil
}

func sub2APIKeyGroupName(item any) string {
	record, ok := item.(map[string]any)
	if !ok {
		return ""
	}
	if group, ok := record["group"].(map[string]any); ok {
		if name := firstString(group, []string{"name"}); name != nil {
			return strings.TrimSpace(*name)
		}
	}
	if name := firstString(item, []string{"group_name", "groupName"}); name != nil {
		return strings.TrimSpace(*name)
	}
	return ""
}

// sub2APIUsageStatsCostPtr 返回 nil 表示字段不存在（区分"字段缺失"与"真实零成本"）。
// 调用方收到 nil 时应触发回退路径，而不是把字段缺失误判为零成本。
func sub2APIUsageStatsCostPtr(item any) *float64 {
	return firstNumber(item, []string{"total_actual_cost", "totalActualCost", "actual_cost", "actualCost", "cost"})
}

// sub2APIUsageStatsCost 供 Group/Key 级别统计使用，字段缺失返回 0（该场景无需区分）。
func sub2APIUsageStatsCost(item any) float64 {
	v := sub2APIUsageStatsCostPtr(item)
	if v == nil {
		return 0
	}
	return *v
}

func sub2APIGroupDailyCost(item any) float64 {
	cost := sub2APIGroupDailyCostPtr(item)
	if cost == nil {
		return 0
	}
	return *cost
}

func sub2APIGroupDailyCostPtr(item any) *float64 {
	return firstNumber(item, []string{"today_actual_cost", "todayActualCost", "actual_cost", "actualCost", "cost", "today_cost", "todayCost", "usage", "used"})
}

func (s *PlatformService) FetchNewAPIGroupDailyStats(session Session, groups []GroupInfo) ([]GroupDailyStat, error) {
	return s.FetchNewAPIGroupDailyStatsForDate(session, groups, businesstime.Today())
}

// FetchNewAPIGroupDailyStatsForDate 为所有分组复用同一个新加坡业务日起止时间戳。
func (s *PlatformService) FetchNewAPIGroupDailyStatsForDate(session Session, groups []GroupInfo, date string) ([]GroupDailyStat, error) {
	return s.fetchNewAPIGroupDailyStatsForDate(session, groups, date, false)
}

func (s *PlatformService) fetchNewAPIGroupCostStatsForDate(session Session, groups []GroupInfo, date string) ([]GroupDailyStat, error) {
	return s.fetchNewAPIGroupCostStatsForDateContext(context.Background(), session, groups, date)
}

func (s *PlatformService) fetchNewAPIGroupCostStatsForDateContext(ctx context.Context, session Session, groups []GroupInfo, date string) ([]GroupDailyStat, error) {
	return s.fetchNewAPIGroupDailyStatsForDateContext(ctx, session, groups, date, true)
}

func (s *PlatformService) fetchNewAPIGroupDailyStatsForDate(session Session, groups []GroupInfo, date string, rejectMissingCost bool) ([]GroupDailyStat, error) {
	return s.fetchNewAPIGroupDailyStatsForDateContext(context.Background(), session, groups, date, rejectMissingCost)
}

func (s *PlatformService) fetchNewAPIGroupDailyStatsForDateContext(ctx context.Context, session Session, groups []GroupInfo, date string, rejectMissingCost bool) ([]GroupDailyStat, error) {
	if session.Platform != PlatformNewAPI || !session.IsAuthenticated() {
		return nil, newRequestError(ErrorAuth, PlatformNewAPI)
	}
	start, end, err := businessDayUnixBounds(date)
	if err != nil {
		return nil, err
	}
	cookieOptions := newAPIAuthOptions(session)
	stats := make([]GroupDailyStat, 0, len(groups))
	for _, group := range groups {
		name := strings.TrimSpace(group.Name)
		if name == "" || name == defaultDisplay {
			continue
		}
		statURL := session.BaseURL + "/api/log/self/stat?type=2&start_timestamp=" + strconvInt(start) + "&end_timestamp=" + strconvInt(end) + "&group=" + url.QueryEscape(name)
		payload, err := s.httpClient.requestJSONWithContext(ctx, statURL, cookieOptions)
		if err != nil {
			return nil, err
		}
		quota := firstNumber(dataRecord(payload.Payload), []string{"quota"})
		if rejectMissingCost && (quota == nil || !finiteNonnegative(*quota)) {
			return nil, datedCostError(session.Platform, "metrics", "分组“"+safeCostReason(name)+"”缺少quota实际费用字段或金额无效")
		}
		stats = append(stats, GroupDailyStat{GroupName: name, TodayActualCost: quotaToUSDValueWithUnit(quota, session.QuotaPerUnit)})
	}
	return stats, nil
}

// FetchKeyUsageToday 按平台分发获取上游站点今天各 key 的消费统计。
// 返回值为上游平台原始金额，未乘以站点 rechargeRate；由 upstream.Service 层完成核算金额换算和跨站点聚合。
func (s *PlatformService) FetchKeyUsageToday(session Session, groups []GroupInfo) ([]KeyUsageTodayStat, error) {
	return s.FetchKeyUsageTodayWithContext(context.Background(), session, groups)
}

func (s *PlatformService) FetchKeyUsageTodayWithContext(ctx context.Context, session Session, groups []GroupInfo) ([]KeyUsageTodayStat, error) {
	date := businesstime.Today()
	switch session.Platform {
	case PlatformSub2API:
		return s.fetchSub2APIKeyUsageToday(ctx, session, false, date)
	case PlatformNewAPI:
		return s.fetchNewAPIKeyUsageToday(ctx, session, groups, false, date)
	default:
		return nil, newRequestError(ErrorNotFound, "")
	}
}

// FetchKeyUsageTodayIncludingZero 与 FetchKeyUsageToday 使用同一日期和权限口径，
// 但保留真实存在且当日消费为 0 的 key。真实调度利润必须能区分“零成本”和“Key 缺失”。
func (s *PlatformService) FetchKeyUsageTodayIncludingZero(session Session, groups []GroupInfo, date string) ([]KeyUsageTodayStat, error) {
	return s.FetchKeyUsageTodayIncludingZeroWithContext(context.Background(), session, groups, date)
}

func (s *PlatformService) FetchKeyUsageTodayIncludingZeroWithContext(ctx context.Context, session Session, groups []GroupInfo, date string) ([]KeyUsageTodayStat, error) {
	switch session.Platform {
	case PlatformSub2API:
		return s.fetchSub2APIKeyUsageToday(ctx, session, true, date)
	case PlatformNewAPI:
		return s.fetchNewAPIKeyUsageToday(ctx, session, groups, true, date)
	default:
		return nil, newRequestError(ErrorNotFound, "")
	}
}

// requestKeyUsageJSON 为分组利润所需的 key/token 用量请求提供一次有界重试。
// 瞬时网络、网关和解析异常不应让整张利润图立刻失效；鉴权和普通 4xx 仍直接失败，
// 且重试耗尽后由上层继续按 fail-closed 处理，绝不把未知成本当作零。
func (s *PlatformService) requestKeyUsageJSON(reqURL string, options requestOptions) (jsonResponse, error) {
	return s.requestKeyUsageJSONWithContext(context.Background(), reqURL, options)
}

func (s *PlatformService) requestKeyUsageJSONWithContext(ctx context.Context, reqURL string, options requestOptions) (jsonResponse, error) {
	var lastErr error
	var lastResponse jsonResponse
	siteID := datedUsageSiteID(ctx)
	for attempt := 0; attempt < keyUsageRequestAttempts; attempt++ {
		if s.datedUsagePaused(siteID) {
			return jsonResponse{}, datedUsagePauseError()
		}
		requestCtx, cancel := context.WithTimeout(ctx, keyUsageRequestTimeout)
		response, err := s.httpClient.requestJSONWithContext(requestCtx, reqURL, options)
		cancel()
		if err == nil {
			return response, nil
		}
		lastErr = err
		lastResponse = response
		delay := keyUsageRetryDelay
		var requestErr *RequestError
		rateLimited := errors.As(err, &requestErr) && requestErr.StatusCode == http.StatusTooManyRequests
		if rateLimited {
			if requestErr.UpstreamCode == "API_KEY_QUOTA_EXHAUSTED" || requestErr.UpstreamCode == "INSUFFICIENT_QUOTA" {
				break
			}
			delay = keyUsageRetryAfter(response.Header.Get("Retry-After"), time.Now())
		}
		if (!rateLimited && !retryableKeyUsageError(err)) || attempt+1 == keyUsageRequestAttempts {
			break
		}
		select {
		case <-ctx.Done():
			return jsonResponse{}, ctx.Err()
		case <-time.After(delay):
		}
	}
	s.recordDatedUsageRateLimit(siteID, reqURL, lastResponse, lastErr)
	return jsonResponse{}, lastErr
}

func retryableKeyUsageError(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var requestErr *RequestError
	if !errors.As(err, &requestErr) {
		return false
	}
	switch requestErr.MessageKey {
	case ErrorNetwork, ErrorInvalidResponse:
		return true
	case ErrorRequest:
		return requestErr.StatusCode == 0 ||
			(requestErr.StatusCode >= http.StatusOK && requestErr.StatusCode < http.StatusMultipleChoices) ||
			requestErr.StatusCode >= http.StatusInternalServerError
	default:
		return false
	}
}

// sub2APIKeyRecord 是分页拉取 /api/v1/keys 后缓存的 key 基本信息，供后续并发查询 usage stats 使用。
type sub2APIKeyRecord struct {
	groupID   string
	id        string
	name      string
	groupName string
}

// fetchSub2APIKeyUsageToday 分页拉取 sub2api 站点全部 key（不能只取第一页），
// 再并发查询每个 key 的今日 usage stats（并发上限 maxKeyConcurrency），只保留消费 > 0 的 key。
func (s *PlatformService) fetchSub2APIKeyUsageToday(ctx context.Context, session Session, includeZero bool, date string) ([]KeyUsageTodayStat, error) {
	if strings.TrimSpace(date) == "" {
		date = businesstime.DateAt(s.keyUsageNow())
	}
	return s.fetchSub2APIKeyUsage(ctx, session, includeZero, date, false)
}

// serverToday is fixed by the caller before paging. Historical closing always
// keeps its explicit date even when it happens to equal the current business day.
func (s *PlatformService) fetchSub2APIKeyUsage(ctx context.Context, session Session, includeZero bool, date string, serverToday bool) ([]KeyUsageTodayStat, error) {
	if session.Platform != PlatformSub2API || strings.TrimSpace(session.AccessToken) == "" {
		return nil, newRequestError(ErrorAuth, PlatformSub2API)
	}
	if _, _, err := businessDayUnixBounds(date); err != nil {
		return nil, datedCostError(session.Platform, "metrics", "Key查询日期不正确")
	}
	authOptions := requestOptions{AccessToken: session.AccessToken, TokenType: session.TokenType}

	const pageSize = 100
	const maxPages = 100 // 安全上限，防止上游分页字段异常导致死循环
	records := make([]sub2APIKeyRecord, 0)
	seen := map[string]bool{}
	ended := false
	declaredTotal := -1
	for page := 1; page <= maxPages; page++ {
		pageURL := session.BaseURL + "/api/v1/keys?page=" + strconvInt(int64(page)) + "&page_size=" + strconvInt(pageSize) + "&sort_by=created_at&sort_order=desc"
		response, err := s.requestKeyUsageJSONWithContext(ctx, pageURL, authOptions)
		if err != nil {
			return nil, err
		}
		items, validArray := strictKeyArray(response.Payload)
		if !validArray || len(items) > pageSize {
			return nil, datedCostError(session.Platform, "metrics", "Key列表缺少数组或单页超过100条，未取得完整列表")
		}
		total, hasTotal, totalErr := strictKeyTotal(response.Payload)
		if totalErr != nil {
			return nil, totalErr
		}
		if hasTotal {
			if declaredTotal >= 0 && declaredTotal != total {
				return nil, datedCostError(session.Platform, "metrics", "读取期间Key总数变化，未取得完整列表")
			}
			declaredTotal = total
		}
		for _, item := range items {
			record, ok := item.(map[string]any)
			if !ok {
				return nil, datedCostError(session.Platform, "metrics", "Key列表包含格式不正确的记录")
			}
			id, validID := strictNumericID(record["id"], false)
			if !validID || seen[id] {
				return nil, datedCostError(session.Platform, "metrics", "Key编号缺失、无效或重复，不能确认完整费用")
			}
			seen[id] = true
			records = append(records, sub2APIKeyRecord{
				id:        id,
				name:      safeString(record, "name"),
				groupName: sub2APIKeyGroupName(record), groupID: sub2APIKeyGroupID(record),
			})
		}
		if len(records) > 10000 || declaredTotal >= 0 && len(records) > declaredTotal {
			return nil, datedCostError(session.Platform, "metrics", "Key数量超过总数或10000条上限")
		}
		if declaredTotal >= 0 && len(records) == declaredTotal {
			ended = true
			break
		}
		if len(items) < pageSize {
			if declaredTotal >= 0 && len(records) != declaredTotal {
				return nil, datedCostError(session.Platform, "metrics", "Key列表提前结束，数量少于上游声明的总数")
			}
			ended = true
			break
		}
	}
	if !ended {
		return nil, datedCostError(session.Platform, "metrics", "Key列表达到分页上限仍未结束，不能确认完整费用")
	}
	if len(records) == 0 {
		return nil, nil
	}

	if strings.TrimSpace(date) == "" {
		date = businesstime.Today()
	}

	const maxKeyConcurrency = 4
	sem := make(chan struct{}, maxKeyConcurrency)
	var wg sync.WaitGroup
	var mu sync.Mutex
	stats := make([]KeyUsageTodayStat, 0, len(records))
	var firstErr error

	for _, record := range records {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			wg.Wait()
			return nil, ctx.Err()
		}
		wg.Add(1)
		go func(record sub2APIKeyRecord) {
			defer wg.Done()
			defer func() { <-sem }()

			statsURL := session.BaseURL + "/api/v1/usage/stats?start_date=" + date + "&end_date=" + date + "&api_key_id=" + record.id + "&timezone=Asia%2FSingapore"
			response, err := s.requestKeyUsageJSONWithContext(ctx, statsURL, authOptions)
			if err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				mu.Unlock()
				return
			}
			costPtr := firstNumber(dataRecord(response.Payload), []string{"total_actual_cost"})
			if costPtr == nil || !finiteNonnegative(*costPtr) {
				mu.Lock()
				if firstErr == nil {
					firstErr = datedCostError(session.Platform, "metrics", "Key编号 "+record.id+" 缺少实际费用字段或金额无效")
				}
				mu.Unlock()
				return
			}
			cost := *costPtr
			if cost <= 0 && !includeZero {
				return
			}
			groupName := record.groupName
			mu.Lock()
			stats = append(stats, KeyUsageTodayStat{
				KeyID: record.id, GroupID: record.groupID,
				KeyIDs:      []string{record.id},
				KeyName:     record.name,
				GroupName:   groupName,
				TodayAmount: cost,
			})
			mu.Unlock()
		}(record)
	}
	wg.Wait()

	if firstErr != nil {
		return nil, firstErr
	}
	return stats, nil
}

const newAPIKeyPageSize = 100

type newAPIKeyRecord struct {
	id        string
	ids       []string
	name      string
	groupName string
}

type newAPIKeyDirectory struct {
	records       []newAPIKeyRecord
	seen          map[string]bool
	declaredTotal int
	complete      bool
}

func startNewAPIKeyDirectory() *newAPIKeyDirectory {
	return &newAPIKeyDirectory{seen: map[string]bool{}, declaredTotal: -1}
}

func (d *newAPIKeyDirectory) appendPage(payload any) error {
	items, valid := strictKeyArray(payload)
	if !valid || len(items) > newAPIKeyPageSize {
		return datedCostError(PlatformNewAPI, "metrics", "Token列表缺少数组或单页超过100条，未取得完整列表")
	}
	total, hasTotal, err := strictKeyTotal(payload, PlatformNewAPI)
	if err != nil {
		return err
	}
	if hasTotal {
		if d.declaredTotal >= 0 && d.declaredTotal != total {
			return datedCostError(PlatformNewAPI, "metrics", "读取期间Token总数变化，未取得完整列表")
		}
		d.declaredTotal = total
	}
	for _, item := range items {
		record, ok := item.(map[string]any)
		if !ok {
			return datedCostError(PlatformNewAPI, "metrics", "Token列表包含格式不正确的记录")
		}
		id, validID := strictNumericID(record["id"], false)
		name := safeString(record, "name")
		if !validID || d.seen[id] || strings.TrimSpace(name) == "" {
			return datedCostError(PlatformNewAPI, "metrics", "Token编号缺失、无效、重复或名称为空，不能确认完整费用")
		}
		d.seen[id] = true
		groupName := ""
		if g := firstString(record, []string{"group"}); g != nil {
			groupName = strings.TrimSpace(*g)
		}
		d.records = append(d.records, newAPIKeyRecord{id: id, name: name, groupName: groupName})
	}
	if len(d.records) > 10000 || d.declaredTotal >= 0 && len(d.records) > d.declaredTotal {
		return datedCostError(PlatformNewAPI, "metrics", "Token数量超过声明总数或10000条上限")
	}
	d.complete = d.declaredTotal >= 0 && len(d.records) == d.declaredTotal
	if !d.complete && len(items) < newAPIKeyPageSize {
		if d.declaredTotal >= 0 {
			return datedCostError(PlatformNewAPI, "metrics", "Token列表提前结束，数量少于上游声明的总数")
		}
		d.complete = true
	}
	if d.complete {
		d.records = mergeNewAPIKeyRecords(d.records)
	}
	return nil
}

func mergeNewAPIKeyRecords(records []newAPIKeyRecord) []newAPIKeyRecord {
	// Missing group on any token prevents a reliable per-group split for its name.
	missingGroup := make(map[string]bool)
	for _, record := range records {
		if record.groupName == "" {
			missingGroup[record.name] = true
		}
	}
	merged := make([]newAPIKeyRecord, 0, len(records))
	indexes := make(map[string]int)
	for _, record := range records {
		if missingGroup[record.name] {
			record.groupName = ""
		}
		key := record.name + "\x00" + record.groupName
		if index, ok := indexes[key]; ok {
			merged[index].ids = append(merged[index].ids, record.id)
			continue
		}
		record.ids = []string{record.id}
		indexes[key] = len(merged)
		merged = append(merged, record)
	}
	return merged
}

func (s *PlatformService) fetchNewAPIKeyPage(ctx context.Context, session Session, page int, pilot bool) (jsonResponse, error) {
	pageURL := session.BaseURL + "/api/token/?p=" + strconvInt(int64(page)) + "&page_size=" + strconvInt(newAPIKeyPageSize)
	options := newAPIAuthOptions(session)
	if pilot {
		return s.requestNewAPIKeyPilotJSON(ctx, pageURL, options)
	}
	return s.requestKeyUsageJSONWithContext(ctx, pageURL, options)
}

func (s *PlatformService) fetchNewAPIKeyDirectory(ctx context.Context, session Session, preRead *newAPIKeyDirectory) ([]newAPIKeyRecord, error) {
	page := 1
	directory := preRead
	if directory == nil {
		directory = startNewAPIKeyDirectory()
	} else {
		page = 2
	}
	const maxPages = 100
	for ; !directory.complete && page <= maxPages; page++ {
		response, err := s.fetchNewAPIKeyPage(ctx, session, page, false)
		if err != nil {
			return nil, err
		}
		if err := directory.appendPage(response.Payload); err != nil {
			return nil, err
		}
	}
	if !directory.complete {
		return nil, datedCostError(PlatformNewAPI, "metrics", "Token列表达到分页上限仍未结束，不能确认完整费用")
	}
	return directory.records, nil
}

func (record newAPIKeyRecord) stat(amount float64) KeyUsageTodayStat {
	groupName := record.groupName
	if groupName == "" {
		groupName = "Ungrouped"
	}
	return KeyUsageTodayStat{
		KeyID: record.id, KeyIDs: append([]string(nil), record.ids...), Merged: len(record.ids) > 1,
		KeyName: record.name, GroupName: groupName, TodayAmount: amount,
	}
}

func newAPIStatisticsURL(session Session, start, end int64) string {
	return session.BaseURL + "/api/log/self/stat?type=2&start_timestamp=" + strconvInt(start) + "&end_timestamp=" + strconvInt(end)
}

func (s *PlatformService) fetchNewAPIKeyStat(ctx context.Context, session Session, record newAPIKeyRecord, start, end int64, pilot bool) (KeyUsageTodayStat, error) {
	statURL := newAPIStatisticsURL(session, start, end) + "&token_name=" + url.QueryEscape(record.name)
	if record.groupName != "" {
		statURL += "&group=" + url.QueryEscape(record.groupName)
	}
	options := newAPIAuthOptions(session)
	request := s.requestKeyUsageJSONWithContext
	if pilot {
		request = s.requestNewAPIKeyPilotJSON
	}
	response, err := request(ctx, statURL, options)
	if err != nil {
		return KeyUsageTodayStat{}, err
	}
	quota := firstNumber(dataRecord(response.Payload), []string{"quota"})
	amount := quotaToUSDWithUnit(quota, session.QuotaPerUnit)
	if amount == nil || !finiteNonnegative(*amount) {
		return KeyUsageTodayStat{}, datedCostError(session.Platform, "metrics", "Token编号 "+record.id+" 缺少quota实际费用字段或金额无效")
	}
	return record.stat(*amount), nil
}

func (s *PlatformService) fetchNewAPIKeyUsageToday(ctx context.Context, session Session, _ []GroupInfo, includeZero bool, date string) ([]KeyUsageTodayStat, error) {
	return s.fetchNewAPIKeyUsage(ctx, session, includeZero, date, nil, nil)
}

// Legacy NewAPI usage keeps its bounded concurrency and whole-day query.
func (s *PlatformService) fetchNewAPIKeyUsage(ctx context.Context, session Session, includeZero bool, date string, preRead *newAPIKeyDirectory, fallbackCatalog *[]KeyUsageTodayStat) ([]KeyUsageTodayStat, error) {
	if session.Platform != PlatformNewAPI || !session.IsAuthenticated() {
		return nil, newRequestError(ErrorAuth, PlatformNewAPI)
	}
	if strings.TrimSpace(date) == "" {
		date = businesstime.Today()
	}
	records, err := s.fetchNewAPIKeyDirectory(ctx, session, preRead)
	if err != nil || len(records) == 0 {
		return nil, err
	}
	if fallbackCatalog != nil {
		catalog := make([]KeyUsageTodayStat, 0, len(records))
		for _, record := range records {
			catalog = append(catalog, record.stat(0))
		}
		*fallbackCatalog = catalog
	}
	start, end, err := businessDayUnixBounds(date)
	if err != nil {
		return nil, err
	}

	const maxKeyConcurrency = 4
	sem := make(chan struct{}, maxKeyConcurrency)
	var wg sync.WaitGroup
	var mu sync.Mutex
	stats := make([]KeyUsageTodayStat, 0, len(records))
	var firstErr error

	for _, record := range records {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			wg.Wait()
			return nil, ctx.Err()
		}
		wg.Add(1)
		go func(record newAPIKeyRecord) {
			defer wg.Done()
			defer func() { <-sem }()

			stat, err := s.fetchNewAPIKeyStat(ctx, session, record, start, end, false)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if firstErr == nil || fallbackCatalog != nil && newAPIStatisticsPending(firstErr) && !newAPIStatisticsPending(err) {
					firstErr = err
				}
				return
			}
			if stat.TodayAmount > 0 || includeZero {
				stats = append(stats, stat)
			}
		}(record)
	}
	wg.Wait()

	if firstErr != nil {
		return nil, firstErr
	}
	return stats, nil
}

func (s *PlatformService) loginNewAPI(baseURL string, username string, password string, dates ...string) (LoginResult, error) {
	date := s.metricsDate(dates)
	response, err := s.httpClient.requestJSON(baseURL+"/api/user/login", requestOptions{
		Method: http.MethodPost,
		Body:   map[string]string{"username": username, "password": password},
	})
	if err != nil {
		return LoginResult{}, withFailureStage(err, "login", PlatformNewAPI)
	}
	if record, ok := response.Payload.(map[string]any); ok {
		if success, ok := record["success"].(bool); ok && !success {
			return LoginResult{}, incompleteLogin(PlatformNewAPI, "login", response)
		}
	}
	loginData := dataRecord(response.Payload)
	if value, exists := loginData["require_2fa"]; exists {
		required, ok := value.(bool)
		if !ok {
			return LoginResult{}, incompleteNewAPILogin(response, "上游没有清楚说明是否需要额外验证，本站无法确认登录完成。请联系上游维护人员核查登录接口的额外验证状态后重试；本次没有保存，不会修改主站。")
		}
		if required {
			return LoginResult{}, incompleteNewAPILogin(response, "上游明确要求两步验证，当前连接窗口暂不支持填写验证码。请在上游账号安全设置中核查登录验证方式后重试；本次没有保存，不会修改主站。")
		}
	}
	userID := newAPIUserID(loginData)
	session := Session{AuthMode: AuthModePassword, Platform: PlatformNewAPI, BaseURL: baseURL, Cookie: cookieHeader(response.Header), UserID: userID, UserIDConfirmed: true}
	if strings.TrimSpace(session.Cookie) == "" {
		return LoginResult{}, incompleteNewAPILogin(response, "上游登录响应没有返回登录会话，本站无法继续读取账号。请联系上游维护人员核查登录接口的会话返回后重试；本次没有保存，不会修改主站。")
	}
	if strings.TrimSpace(session.UserID) == "" {
		return LoginResult{}, incompleteNewAPILogin(response, "上游登录响应带有会话，但没有合法的用户编号，无法确认登录账号。请联系上游维护人员核查登录接口返回的账号资料后重试；本次没有保存，不会修改主站。")
	}
	unit, currency := s.loginNewAPIStatus(session)
	session.QuotaPerUnit = unit
	metrics, err := s.fetchNewAPIMetrics(session, loginData, date)
	if err != nil {
		log.Printf("new-api metrics fetch failed base_url=%s err=%v", safeHost(baseURL), err)
		metrics = defaultMetrics()
		metrics.RateNoticeObservation = &RateNoticeObservation{ObservedAt: s.keyUsageNow(), Reason: safeCostReason("登录已成功，但读取网站资料失败：" + costFailureCause(err) + "；本次倍率尚未确认，请重新同步并核查上游网站资料")}
	}
	metrics.DisplayCurrency = currency
	return LoginResult{Platform: PlatformNewAPI, Session: session, Metrics: metrics, MetricsError: err}, nil
}

func incompleteNewAPILogin(response jsonResponse, message string) *RequestError {
	err := incompleteLogin(PlatformNewAPI, "login", response)
	err.UpstreamMessage = message
	return err
}

func (s *PlatformService) loginSub2API(baseURL string, email string, password string, dates ...string) (LoginResult, error) {
	date := s.metricsDate(dates)
	response, err := s.httpClient.requestJSON(baseURL+"/api/v1/auth/login", requestOptions{
		Method: http.MethodPost,
		Body:   map[string]string{"email": email, "password": password},
	})
	if err != nil {
		return LoginResult{}, withFailureStage(err, "login", PlatformSub2API)
	}
	data := dataRecord(response.Payload)
	accessToken := firstString(data, []string{"access_token", "accessToken"})
	if accessToken == nil {
		return LoginResult{}, incompleteLogin(PlatformSub2API, "login", response)
	}
	refreshToken := ""
	if value := firstString(data, []string{"refresh_token", "refreshToken"}); value != nil {
		refreshToken = *value
	}
	tokenType := "Bearer"
	if value := firstString(data, []string{"token_type", "tokenType"}); value != nil {
		tokenType = *value
	}
	var expiresAt *int64
	if expiresIn := firstNumber(data, []string{"expires_in", "expiresIn"}); expiresIn != nil {
		next := time.Now().UnixMilli() + int64(*expiresIn*1000)
		expiresAt = &next
	}
	session := Session{AuthMode: AuthModePassword, Platform: PlatformSub2API, BaseURL: baseURL, AccessToken: *accessToken, RefreshToken: refreshToken, TokenType: tokenType, ExpiresAt: expiresAt}
	metrics, err := s.fetchSub2APIMetrics(session, date)
	if err != nil {
		return LoginResult{}, err
	}
	return LoginResult{Platform: PlatformSub2API, Session: session, Metrics: metrics}, nil
}

func (s *PlatformService) fetchNewAPIMetrics(session Session, loginData map[string]any, dates ...string) (Metrics, error) {
	date := s.metricsDate(dates)
	cookieOptions := newAPIAuthOptions(session)
	self, err := s.httpClient.requestJSON(session.BaseURL+"/api/user/self", cookieOptions)
	if err != nil {
		failure := withFailureStage(err, "verify", PlatformNewAPI)
		var requestErr *RequestError
		// Cookie sessions cannot attribute an authentication failure to a token.
		// Keep their historical authentication guidance, including legacy sessions.
		if strings.TrimSpace(session.Cookie) != "" && errors.As(failure, &requestErr) && requestErr.Reason == ErrorAccessTokenRejected {
			requestErr.Reason = ""
		}
		return Metrics{}, failure
	}
	var costDirect bool
	amount, observedAt, costFailure := s.fetchAccountCostWithOrigin(context.Background(), session, date, &costDirect)
	var todayCost *float64
	if costFailure == nil {
		todayCost = &amount
	}
	groupsPayload, err := s.httpClient.requestJSON(session.BaseURL+"/api/user/self/groups", cookieOptions)
	// A redirect can land on the public group directory instead.
	preferUserRates := err == nil && groupsPayload.Direct
	if err != nil {
		groupsPayload, err = s.httpClient.requestJSON(session.BaseURL+"/api/user/groups", cookieOptions)
		if err != nil {
			log.Printf("new-api groups request failed base_url=%s err=%v", safeHost(session.BaseURL), err)
			groupsPayload = jsonResponse{Payload: map[string]any{}}
		}
	}
	groupsErr := err
	var catalog map[string][]string
	var catalogComplete bool
	pricingOptions := cookieOptions
	pricingOptions.projectJSON = func(raw []byte) {
		catalog, catalogComplete = readNewAPIModelCatalog(raw)
	}
	pricingPayload, err := s.httpClient.requestJSON(session.BaseURL+"/api/pricing", pricingOptions)
	if err != nil {
		log.Printf("new-api pricing request failed base_url=%s err=%v", safeHost(session.BaseURL), err)
		pricingPayload = jsonResponse{Payload: map[string]any{}}
	}

	pricingErr := err
	defaults := defaultMetrics()
	selfData := dataRecord(self.Payload)
	groupName := defaults.Group.Name
	if value := firstString(selfData, []string{"group"}); value != nil {
		groupName = *value
	} else if value := firstString(loginData, []string{"group"}); value != nil {
		groupName = *value
	}
	groupDirectory := readNewAPIGroupDirectory(groupsPayload.Payload)
	var userRates map[string]*float64
	if preferUserRates {
		userRates = groupDirectory.userRates()
	}
	groups := newAPIGroups(groupsPayload.Payload, pricingPayload.Payload, userRates)
	groupRatio := newAPIGroupRatio(groupName, groups)
	quota := firstNumber(selfData, []string{"quota", "balance"})
	// 订阅直接付款购买、不经过钱包，剩余额度和钱包余额合并为上游余额。
	subscription := s.fetchNewAPISubscriptionBalance(session, cookieOptions)
	if quota != nil && subscription.RemainingQuota > 0 {
		total := *quota + subscription.RemainingQuota
		quota = &total
	}
	usedQuota := firstNumber(selfData, []string{"used_quota", "usedQuota", "used"})
	estimatedGranted := quota
	if quota != nil && usedQuota != nil {
		next := *quota + *usedQuota
		estimatedGranted = &next
	}
	group := GroupInfo{ID: groupName, Name: groupName, Platform: nil, Multiplier: groupRatio, MultiplierDisplay: multiplier(groupRatio)}
	if groupRatio == nil && len(groups) > 0 {
		group = groups[0]
	}
	qpu := session.QuotaPerUnit
	metrics := Metrics{
		Balance:              metric(quotaToUSDWithUnit(quota, qpu)),
		TodayConsume:         metric(todayCost),
		todayConsumeDirect:   costDirect,
		TotalConsume:         metric(quotaToUSDWithUnit(usedQuota, qpu)),
		TodayConsumeDate:     date,
		HistoryRecharge:      metric(quotaToUSDWithUnit(estimatedGranted, qpu)),
		SubscriptionExpireAt: subscription.ExpireAt,
		Group:                group,
		Groups:               groups,
		GroupSnapshotAudit:   auditNewAPIGroups(groupDirectory, pricingPayload.Payload, groupsErr, pricingErr, groups, userRates, cookieOptions),
	}
	if catalogComplete && metrics.GroupSnapshotAudit.AllowCleanup {
		selfRecord, _ := self.Payload.(map[string]any)
		selfDetails, _ := selfRecord["data"].(map[string]any)
		selfGroup, _ := selfDetails["group"].(string)
		selfConfirmed := snapshotBusinessOK(selfRecord) == nil && modelcatalog.ValidText(selfGroup)
		for i := range metrics.Groups {
			group := &metrics.Groups[i]
			group.DetectedPlatforms = catalog[group.Name]
			if !selfConfirmed || strings.EqualFold(group.Name, "auto") {
				continue
			}
			if len(group.DetectedPlatforms) != 0 {
				group.ModelAvailability = modelcatalog.Available
			} else if group.Name != selfGroup {
				group.ModelAvailability = modelcatalog.Unavailable
			}
		}
	}
	metrics.RateNoticeObservation = observationFromGroupAudit(metrics.GroupSnapshotAudit, s.keyUsageNow())
	if costFailure != nil {
		metrics = withCostReadFailure(metrics, costFailure, s.keyUsageNow())
	}
	if costFailure == nil {
		metrics.TodayConsumeTimezone = businesstime.Timezone
		metrics.TodayConsumeStatus = "ok"
		metrics.TodayConsumeAt = &observedAt
	}
	return metrics, nil
}

func (s *PlatformService) fetchSub2APIMetrics(session Session, dates ...string) (Metrics, error) {
	date := s.metricsDate(dates)
	options := sub2APIUserAuthOptions(session)
	me, err := s.httpClient.requestJSON(session.BaseURL+"/api/v1/auth/me", options)
	if err != nil {
		log.Printf("[sub2api-metrics] /api/v1/auth/me 失败 base_url=%s category=%s", safeHost(session.BaseURL), siteErrorKey(err))
		return Metrics{}, withFailureStage(err, "verify", PlatformSub2API)
	}
	stats, err := s.httpClient.requestJSON(session.BaseURL+"/api/v1/usage/dashboard/stats", options)
	if err != nil {
		failure := withFailureStage(err, "metrics", PlatformSub2API)
		return withCostReadFailure(Metrics{}, failure, s.keyUsageNow()), failure
	}
	groups, audit, rateObservation, err := s.fetchSub2APIAvailableGroupsWithRatesAudited(session)
	if err != nil {
		return Metrics{}, withFailureStage(err, "metrics", PlatformSub2API)
	}
	meData, statsData := dataRecord(me.Payload), dataRecord(stats.Payload)
	balance := firstNumber(meData, []string{"balance"})
	recharged := firstNumber(meData, []string{"total_recharged"})
	if recharged == nil || *recharged == 0 {
		if total := firstNumber(statsData, []string{"total_actual_cost"}); total != nil && balance != nil {
			value := *total + *balance
			recharged = &value
		}
	}
	group := defaultMetrics().Group
	if len(groups) > 0 {
		group = groups[0]
	}
	amount, observedAt, costErr := s.fetchAccountCostForDateContext(context.Background(), session, date)
	metrics := Metrics{Balance: metric(balance), TodayConsume: metric(nil), TotalConsume: metric(firstNumber(statsData, []string{"total_actual_cost"})), TodayConsumeDate: date, HistoryRecharge: metric(recharged), Group: group, Groups: groups, GroupSnapshotAudit: audit, RateNoticeObservation: rateObservation}
	if costErr != nil {
		metrics = withCostReadFailure(metrics, costErr, s.keyUsageNow())
	} else {
		metrics.TodayConsume = metric(&amount)
		metrics.TodayConsumeTimezone = businesstime.Timezone
		metrics.TodayConsumeStatus = "ok"
		metrics.TodayConsumeAt = &observedAt
	}
	return metrics, nil
}

func cookieHeader(headers http.Header) string {
	cookies := headers.Values("Set-Cookie")
	if len(cookies) == 0 {
		return ""
	}
	parts := make([]string, 0, len(cookies))
	for _, cookie := range cookies {
		parts = append(parts, strings.Split(cookie, ";")[0])
	}
	return strings.Join(parts, "; ")
}

func newAPIUserID(loginData map[string]any) string {
	user, _ := loginData["user"].(map[string]any)
	for _, record := range []map[string]any{loginData, user} {
		for _, key := range []string{"id", "user_id", "userId"} {
			if id, ok := strictNumericID(record[key], false); ok {
				return id
			}
		}
	}
	return ""
}

func businessDayUnixBounds(date string) (int64, int64, error) {
	start, end, err := businesstime.Bounds(date)
	if err != nil {
		return 0, 0, err
	}
	return start.Unix(), end.Unix(), nil
}

func todayStart() int64 {
	now := time.Now()
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	return start.Unix()
}

func todayEnd() int64 {
	now := time.Now()
	end := time.Date(now.Year(), now.Month(), now.Day(), 23, 59, 59, int(time.Second-time.Nanosecond), now.Location())
	return end.Unix()
}

// ListSub2APIKeys 获取上游 Sub2API 站点的完整 API Key 列表。
// 按创建时间倒序分页读取。每条包含 ID、Key 值、名称、所属分组等信息。
func (s *PlatformService) ListSub2APIKeys(session Session) ([]Sub2APIKeyItem, error) {
	return s.ListSub2APIKeysContext(context.Background(), session)
}

func (s *PlatformService) ListSub2APIKeysContext(ctx context.Context, session Session) ([]Sub2APIKeyItem, error) {
	return s.listSub2APIKeysContext(ctx, session, nil)
}

// ListSub2APIKeysUntilContext scans pages only until every requested key ID is
// found. Reaching the real end of the list is still a complete result and lets
// callers distinguish a missing key from a partial response.
func (s *PlatformService) ListSub2APIKeysUntilContext(ctx context.Context, session Session, keyIDs []string) ([]Sub2APIKeyItem, error) {
	return s.listSub2APIKeysContext(ctx, session, stringSet(keyIDs))
}

func (s *PlatformService) listSub2APIKeysContext(ctx context.Context, session Session, remaining map[string]struct{}, importOptions ...ImportCredentialOptions) ([]Sub2APIKeyItem, error) {
	if session.Platform != PlatformSub2API || strings.TrimSpace(session.AccessToken) == "" {
		return nil, newRequestError(ErrorAuth, PlatformSub2API)
	}
	if remaining != nil && len(remaining) == 0 {
		return []Sub2APIKeyItem{}, nil
	}
	const pageSize = 100
	const maxPages = 1000
	keys := make([]Sub2APIKeyItem, 0)
	fetched := 0
	complete := false
	for page := 1; page <= maxPages; page++ {
		response, err := s.httpClient.requestJSONWithContext(ctx,
			session.BaseURL+"/api/v1/keys?page="+strconv.Itoa(page)+"&page_size=100&sort_by=created_at&sort_order=desc",
			requestOptions{AccessToken: session.AccessToken, TokenType: session.TokenType, NoRedirect: len(importOptions) > 0 && importOptions[0].DisableRedirects, ImportDiagnostics: len(importOptions) > 0},
		)
		if err != nil {
			return nil, err
		}
		items := dataArray(response.Payload)
		total, hasTotal := paginationTotal(response.Payload)
		if len(items) == 0 {
			if hasTotal && fetched < total {
				return nil, newRequestError(ErrorInvalidResponse, PlatformSub2API)
			}
			complete = true
			break
		}
		fetched += len(items)
		for _, item := range items {
			record, ok := item.(map[string]any)
			if !ok {
				continue
			}
			key := sub2APIKeyItemFromRecord(record)
			if len(importOptions) > 0 {
				id, valid := strictSub2APIInventoryID(record["id"])
				if !valid {
					continue
				}
				key.ID = id
				key.GroupID = ""
				if gid, ok := strictSub2APIInventoryID(record["group_id"]); ok {
					key.GroupID = gid
				}
			}
			if remaining != nil {
				if _, needed := remaining[key.ID]; needed {
					keys = append(keys, key)
					delete(remaining, key.ID)
				}
			} else {
				keys = append(keys, key)
			}
		}
		if remaining != nil && len(remaining) == 0 {
			complete = true
			break
		}
		if hasTotal {
			if fetched >= total {
				complete = true
				break
			}
			if len(items) < pageSize {
				return nil, newRequestError(ErrorInvalidResponse, PlatformSub2API)
			}
		} else if len(items) < pageSize {
			complete = true
			break
		}
	}
	if !complete {
		return nil, newRequestError(ErrorInvalidResponse, PlatformSub2API)
	}
	return keys, nil
}

func stringSet(values []string) map[string]struct{} {
	set := make(map[string]struct{}, len(values))
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			set[value] = struct{}{}
		}
	}
	return set
}

// GetSub2APIKeyContext reads one Sub2API key by ID. Callers that only need the
// current group must prefer this bounded request over scanning the full key list.
func (s *PlatformService) GetSub2APIKeyContext(ctx context.Context, session Session, keyID string) (Sub2APIKeyItem, error) {
	keyID = strings.TrimSpace(keyID)
	if session.Platform != PlatformSub2API || strings.TrimSpace(session.AccessToken) == "" {
		return Sub2APIKeyItem{}, newRequestError(ErrorAuth, PlatformSub2API)
	}
	if keyID == "" {
		return Sub2APIKeyItem{}, newRequestError(ErrorRequest, PlatformSub2API)
	}
	response, err := s.httpClient.requestJSONWithContext(
		ctx,
		session.BaseURL+"/api/v1/keys/"+url.PathEscape(keyID),
		requestOptions{AccessToken: session.AccessToken, TokenType: session.TokenType},
	)
	if err != nil {
		return Sub2APIKeyItem{}, err
	}
	record := dataRecord(response.Payload)
	item := sub2APIKeyItemFromRecord(record)
	if item.ID == "" || item.ID != keyID {
		return Sub2APIKeyItem{}, newRequestError(ErrorInvalidResponse, PlatformSub2API)
	}
	return item, nil
}

func sub2APIKeyItemFromRecord(record map[string]any) Sub2APIKeyItem {
	item := Sub2APIKeyItem{ID: groupID2(record), Name: safeString(record, "name")}
	if key := firstString(record, []string{"key", "token", "api_key"}); key != nil {
		item.Key = *key
	}
	if status := firstStringy(record, []string{"status"}); status != "" {
		item.Status = status
	}
	if groupID := firstNumber(record, []string{"group_id"}); groupID != nil {
		item.GroupID = strconv.FormatInt(int64(*groupID), 10)
	}
	if group, ok := record["group"].(map[string]any); ok {
		item.GroupName = safeString(group, "name")
	}
	return item
}

// CreateSub2APIKey 在上游 Sub2API 站点创建一个 API Key。
// name 为 key 名称，groupID 为关联分组的数字 ID。
// 返回新建 key 的 ID（字符串）和 key 值；失败时返回 error。
func (s *PlatformService) CreateSub2APIKey(session Session, name string, groupID int) (string, string, error) {
	if session.Platform != PlatformSub2API || strings.TrimSpace(session.AccessToken) == "" {
		return "", "", newRequestError(ErrorAuth, PlatformSub2API)
	}
	response, err := s.httpClient.requestJSON(session.BaseURL+"/api/v1/keys", requestOptions{
		AccessToken: session.AccessToken,
		TokenType:   session.TokenType,
		Method:      http.MethodPost,
		Body: map[string]any{
			"name":     name,
			"group_id": groupID,
		},
	})
	if err != nil {
		return "", "", err
	}
	data := dataRecord(response.Payload)
	keyID := groupID2(data)
	key := firstString(data, []string{"key", "token", "api_key", "apiKey"})
	if key == nil || *key == "" {
		return "", "", newRequestError(ErrorInvalidResponse, PlatformSub2API)
	}
	return keyID, *key, nil
}

// groupID2 从响应记录中提取 ID 并转为字符串，复用 groupID 的逻辑。
func groupID2(record map[string]any) string {
	if id := firstNumber(record, []string{"id"}); id != nil {
		return strconv.FormatInt(int64(*id), 10)
	}
	if id := firstString(record, []string{"id"}); id != nil {
		return *id
	}
	return ""
}

// CreateSub2APIAdminAccount 在 admin 站点通过 /api/v1/admin/accounts 创建转发账号。
// payload 为完整的创建参数（platform、type、credentials、extra 等），由调用方组装。
// 返回新建账号的 ID（字符串）；失败时返回 error。
func (s *PlatformService) CreateSub2APIAdminAccount(session Session, payload map[string]any) (string, error) {
	if session.Platform != PlatformSub2API || !session.IsAuthenticated() {
		return "", localMutationError(ErrorAuth)
	}
	options := adminAuthOptions(session)
	options.Method = http.MethodPost
	options.Body = payload
	response, err := s.httpClient.requestJSON(session.BaseURL+"/api/v1/admin/accounts", options)
	if err != nil {
		return "", classifySub2APIMutationError(err, "create")
	}
	data := dataRecord(response.Payload)
	accountID := groupID2(data)
	return accountID, nil
}

// DeleteSub2APIKey 删除上游 Sub2API 站点的指定 API Key。
func (s *PlatformService) DeleteSub2APIKey(session Session, keyID string) error {
	if session.Platform != PlatformSub2API || strings.TrimSpace(session.AccessToken) == "" {
		return newRequestError(ErrorAuth, PlatformSub2API)
	}
	_, err := s.httpClient.requestJSON(session.BaseURL+"/api/v1/keys/"+keyID, requestOptions{
		AccessToken: session.AccessToken,
		TokenType:   session.TokenType,
		Method:      http.MethodDelete,
	})
	return err
}

// DeleteSub2APIAdminAccount 删除 admin 站点的指定转发账号。
func (s *PlatformService) DeleteSub2APIAdminAccount(session Session, accountID string) error {
	return s.DeleteSub2APIAdminAccountContext(context.Background(), session, accountID)
}

func (s *PlatformService) DeleteSub2APIAdminAccountContext(ctx context.Context, session Session, accountID string) error {
	if session.Platform != PlatformSub2API || !session.IsAuthenticated() {
		return localMutationError(ErrorAuth)
	}
	parsedID, err := strconv.ParseInt(strings.TrimSpace(accountID), 10, 64)
	if err != nil || parsedID <= 0 {
		return localMutationError(ErrorInvalidResponse)
	}
	options := adminAuthOptions(session)
	options.Method = http.MethodDelete
	response, err := s.httpClient.requestJSONWithContext(ctx, session.BaseURL+"/api/v1/admin/accounts/"+strconv.FormatInt(parsedID, 10), options)
	if err != nil {
		return classifySub2APIMutationError(err, "delete")
	}
	data, valid := sub2APIMutationData(response.Payload)
	if !valid || safeString(data, "message") != "Account deleted successfully" {
		return newRequestError(ErrorInvalidResponse, PlatformSub2API)
	}
	return nil
}

// FetchAdminUsageStats 平台中性的管理员今日消费查询。
// sub2api 返回 actual_cost，new-api 返回 quota 并按 quotaPerUnit 换算为 USD。
func (s *PlatformService) FetchAdminUsageStats(session Session, startDate, endDate string) (float64, error) {
	switch session.Platform {
	case PlatformNewAPI:
		return s.fetchNewAPIAdminUsageStats(session, startDate, endDate)
	default:
		return s.FetchSub2APIAdminUsageStats(session, startDate, endDate)
	}
}

// fetchNewAPIAdminUsageStats 调用 new-api /api/log/self/stat 获取指定日期范围内的总消费 quota。
func (s *PlatformService) fetchNewAPIAdminUsageStats(session Session, startDate, endDate string) (float64, error) {
	if !session.IsAuthenticated() {
		return 0, newRequestError(ErrorAuth, PlatformNewAPI)
	}
	start, _, err := businesstime.Bounds(startDate)
	if err != nil {
		return 0, err
	}
	_, end, err := businesstime.Bounds(endDate)
	if err != nil {
		return 0, err
	}
	startTS := start.Unix()
	endTS := end.Unix()
	statURL := session.BaseURL + "/api/log/self/stat?type=2&start_timestamp=" + strconvInt(startTS) + "&end_timestamp=" + strconvInt(endTS)
	cookieOptions := newAPIAuthOptions(session)
	response, err := s.httpClient.requestJSON(statURL, cookieOptions)
	if err != nil {
		return 0, err
	}
	data := dataRecord(response.Payload)
	quota := firstNumber(data, []string{"quota"})
	return quotaToUSDValueWithUnit(quota, session.QuotaPerUnit), nil
}

// FetchAdminSiteBalanceFiltered 平台中性的站点用户总余额统计。
func (s *PlatformService) FetchAdminSiteBalanceFiltered(session Session, filter BalanceFilter) (AdminSiteBalance, error) {
	switch session.Platform {
	case PlatformNewAPI:
		return s.fetchNewAPIAdminSiteBalanceFiltered(session, filter)
	default:
		return s.FetchSub2APIAdminSiteBalanceFiltered(session, filter)
	}
}

// fetchNewAPIAdminSiteBalanceFiltered 通过 new-api /api/user/ 分页获取用户列表，
// 排除 admin/root（role >= 10），汇总 quota 并按 quotaPerUnit 换算。
func (s *PlatformService) fetchNewAPIAdminSiteBalanceFiltered(session Session, filter BalanceFilter) (AdminSiteBalance, error) {
	if !session.IsAuthenticated() {
		return AdminSiteBalance{}, newRequestError(ErrorAuth, PlatformNewAPI)
	}

	const pageSize = 100
	const maxConcurrency = 5
	cookieOptions := newAPIAuthOptions(session)

	firstURL := session.BaseURL + "/api/user/?p=1&page_size=" + strconvInt(int64(pageSize))
	firstResponse, err := s.httpClient.requestJSON(firstURL, cookieOptions)
	if err != nil {
		return AdminSiteBalance{}, err
	}

	firstData := dataRecord(firstResponse.Payload)
	firstItems := newAPIDataItems(firstResponse.Payload)
	if len(firstItems) == 0 {
		return AdminSiteBalance{Balance: 0}, nil
	}
	totalBalance := sumNewAPIFilteredQuotas(firstItems, filter, session.QuotaPerUnit)

	total := 0
	if t := firstNumber(firstData, []string{"total", "count"}); t != nil {
		total = int(*t)
	}
	if total <= pageSize {
		return AdminSiteBalance{Balance: totalBalance}, nil
	}

	totalPages := (total + pageSize - 1) / pageSize
	sem := make(chan struct{}, maxConcurrency)
	var mu sync.Mutex
	var wg sync.WaitGroup
	var fetchErr error

	for page := 2; page <= totalPages; page++ {
		wg.Add(1)
		sem <- struct{}{}
		go func(page int) {
			defer wg.Done()
			defer func() { <-sem }()
			pageURL := session.BaseURL + "/api/user/?p=" + strconvInt(int64(page)) + "&page_size=" + strconvInt(int64(pageSize))
			response, err := s.httpClient.requestJSON(pageURL, cookieOptions)
			if err != nil {
				mu.Lock()
				if fetchErr == nil {
					fetchErr = err
				}
				mu.Unlock()
				return
			}
			items := newAPIDataItems(response.Payload)
			if len(items) == 0 {
				return
			}
			pageBalance := sumNewAPIFilteredQuotas(items, filter, session.QuotaPerUnit)
			mu.Lock()
			totalBalance += pageBalance
			mu.Unlock()
		}(page)
	}
	wg.Wait()
	if fetchErr != nil {
		return AdminSiteBalance{}, fetchErr
	}
	return AdminSiteBalance{Balance: totalBalance}, nil
}

// newAPIDataItems 提取 new-api 分页响应中的 data.items 数组。
func newAPIDataItems(payload any) []any {
	record, ok := payload.(map[string]any)
	if !ok {
		return nil
	}
	data, ok := record["data"].(map[string]any)
	if !ok {
		return nil
	}
	items, ok := data["items"].([]any)
	if !ok {
		return nil
	}
	return items
}

// sumNewAPIFilteredQuotas 对 new-api 用户列表按过滤条件汇总 quota。
// new-api role >= 10 为 admin/root，排除时使用数字比较而非字符串。
func sumNewAPIFilteredQuotas(users []any, filter BalanceFilter, quotaPerUnit float64) float64 {
	var sum float64
	for _, user := range users {
		if filter.ExcludeAdmin {
			role := firstNumber(user, []string{"role"})
			if role != nil && *role >= 10 {
				continue
			}
		}
		quota := firstNumber(user, []string{"quota"})
		if quota == nil {
			continue
		}
		usdBalance := quotaToUSDValueWithUnit(quota, quotaPerUnit)
		if balanceExcluded(usdBalance, filter.ExcludeBalances) {
			continue
		}
		sum += usdBalance
	}
	return sum
}

// FetchAdminGroups 平台中性的分组列表获取（用户可见分组）。
func (s *PlatformService) FetchAdminGroups(session Session) ([]GroupInfo, error) {
	switch session.Platform {
	case PlatformNewAPI:
		return s.fetchNewAPIAdminGroups(session)
	default:
		return s.FetchSub2APIAdminGroups(session)
	}
}

// fetchNewAPIAdminGroups 获取 new-api 的分组列表：合并 /api/user/self/groups 和 /api/pricing 数据。
func (s *PlatformService) fetchNewAPIAdminGroups(session Session) ([]GroupInfo, error) {
	if !session.IsAuthenticated() {
		return nil, newRequestError(ErrorAuth, PlatformNewAPI)
	}
	cookieOptions := newAPIAuthOptions(session)
	groupsPayload, err := s.httpClient.requestJSON(session.BaseURL+"/api/user/self/groups", cookieOptions)
	if err != nil {
		groupsPayload, err = s.httpClient.requestJSON(session.BaseURL+"/api/user/groups", cookieOptions)
		if err != nil {
			return nil, err
		}
	}
	pricingPayload, err := s.httpClient.requestJSON(session.BaseURL+"/api/pricing", cookieOptions)
	if err != nil {
		log.Printf("new-api pricing request failed base_url=%s err=%v", safeHost(session.BaseURL), err)
		pricingPayload = jsonResponse{Payload: map[string]any{}}
	}
	return newAPIGroups(groupsPayload.Payload, pricingPayload.Payload, nil), nil
}

// FetchAdminGroupDailyStats 平台中性的分组今日用量统计。
// sub2api 复用 FetchSub2APIGroupDailyStats 的多级降级策略，new-api 复用 FetchNewAPIGroupDailyStats 的逐组查询。
func (s *PlatformService) FetchAdminGroupDailyStats(session Session, groups []GroupInfo) ([]GroupDailyStat, error) {
	switch session.Platform {
	case PlatformNewAPI:
		return s.FetchNewAPIGroupDailyStats(session, groups)
	default:
		return s.FetchSub2APIGroupDailyStats(session, groups)
	}
}

// FetchAdminGroupDailyStatsForDate 按平台获取指定新加坡业务日的分组用量。
func (s *PlatformService) FetchAdminGroupDailyStatsForDate(session Session, groups []GroupInfo, date string) ([]GroupDailyStat, error) {
	switch session.Platform {
	case PlatformNewAPI:
		return s.FetchNewAPIGroupDailyStatsForDate(session, groups, date)
	default:
		return s.FetchSub2APIGroupDailyStatsForDate(session, date, groups)
	}
}

type GroupCostFetchResult struct {
	Stats                  []GroupDailyStat
	Source                 string
	Complete               bool
	SiteReportedRawCost    *float64
	GroupAttributedRawCost *float64
	UnattributedRawCost    *float64
	// SummaryFailureClass 仅供采样状态机记忆汇总链路的独立退避；不写入分组成本样本。
	SummaryFailureClass string
}

// FetchGroupCostStatsForDate 是后台短期成本采样专用入口。指定日独立总额 A、
// 原生分组费用和独立总额 B 全部核对成功后才返回费用；失败不回退到逐 Key 归组。
func (s *PlatformService) FetchGroupCostStatsForDate(ctx context.Context, session Session, groups []GroupInfo, date string, state GroupCostSamplingState) (GroupCostFetchResult, error) {
	if !state.summaryAllowed(s.keyUsageNow().UTC()) {
		return GroupCostFetchResult{}, groupCostCooldownError{}
	}
	a, _, err := s.fetchAccountCostForDateContext(ctx, session, date)
	if err != nil {
		return GroupCostFetchResult{}, &groupCostFetchError{err: err, path: "summary"}
	}
	var stats []GroupDailyStat
	switch session.Platform {
	case PlatformSub2API:
		stats, err = s.fetchSub2APIUserGroupCostsForDateContext(ctx, session, date)
	case PlatformNewAPI:
		stats, err = s.fetchNewAPIGroupCostStatsForDateContext(ctx, session, groups, date)
	default:
		err = newRequestError(ErrorUnsupported, session.Platform)
	}
	if err != nil {
		if session.Platform == PlatformNewAPI && newAPIStatisticsPending(err) {
			return s.fetchRawLogGroupCosts(ctx, session, groups, date, a, err)
		}
		return GroupCostFetchResult{}, &groupCostFetchError{err: err, path: "summary"}
	}
	b, _, err := s.fetchAccountCostForDateContext(ctx, session, date)
	if err != nil {
		return GroupCostFetchResult{}, &groupCostFetchError{err: err, path: "summary"}
	}
	result, err := reconcileGroupCosts(session.Platform, groups, stats, a, b)
	if err != nil {
		var mismatch *groupCostComparisonError
		if session.Platform == PlatformNewAPI && errors.As(err, &mismatch) {
			return s.fetchRawLogGroupCosts(ctx, session, groups, date, b, err)
		}
		return GroupCostFetchResult{}, &groupCostFetchError{err: err, path: "summary"}
	}
	return result, nil
}

// shouldUseGroupCostKeyFallback 只接受认证、路由或汇总格式/覆盖范围问题。网络、5xx
// 和上下文超时保持未知，避免单个故障站点被放大成全量 Key 请求。
func shouldUseGroupCostKeyFallback(err error) bool {
	var requestErr *RequestError
	if !errors.As(err, &requestErr) {
		return false
	}
	if requestErr.MessageKey == ErrorInvalidResponse {
		return true
	}
	switch requestErr.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusMethodNotAllowed:
		return true
	default:
		return false
	}
}

func completeGroupCostResult(stats []GroupDailyStat, groups []GroupInfo, source string) (GroupCostFetchResult, error) {
	expected := make(map[string]struct{}, len(groups))
	for _, group := range groups {
		key := strings.TrimSpace(group.ID)
		if key == "" {
			key = strings.TrimSpace(group.Name)
		}
		if key == "" {
			continue
		}
		if _, exists := expected[key]; exists {
			return GroupCostFetchResult{}, newRequestError(ErrorInvalidResponse, PlatformSub2API)
		}
		expected[key] = struct{}{}
	}
	if len(expected) == 0 {
		return GroupCostFetchResult{}, newRequestError(ErrorInvalidResponse, PlatformSub2API)
	}
	seen := make(map[string]struct{}, len(stats))
	var total float64
	for _, stat := range stats {
		key := strings.TrimSpace(stat.GroupID)
		if key == "" {
			key = strings.TrimSpace(stat.GroupName)
		}
		if key == "" || math.IsNaN(stat.TodayActualCost) || math.IsInf(stat.TodayActualCost, 0) || stat.TodayActualCost < 0 {
			return GroupCostFetchResult{}, newRequestError(ErrorInvalidResponse, PlatformSub2API)
		}
		if _, ok := expected[key]; !ok {
			return GroupCostFetchResult{}, newRequestError(ErrorInvalidResponse, PlatformSub2API)
		}
		if _, duplicate := seen[key]; duplicate {
			return GroupCostFetchResult{}, newRequestError(ErrorInvalidResponse, PlatformSub2API)
		}
		seen[key] = struct{}{}
		total += stat.TodayActualCost
	}
	if len(seen) != len(expected) {
		return GroupCostFetchResult{}, newRequestError(ErrorInvalidResponse, PlatformSub2API)
	}
	return GroupCostFetchResult{
		Stats:                  stats,
		Source:                 source,
		Complete:               true,
		SiteReportedRawCost:    float64Pointer(total),
		GroupAttributedRawCost: float64Pointer(total),
		UnattributedRawCost:    float64Pointer(0),
	}, nil
}

func (s *PlatformService) fetchSub2APIGroupCostByKeys(ctx context.Context, session Session, groups []GroupInfo, date string) (GroupCostFetchResult, error) {
	if session.Platform != PlatformSub2API || strings.TrimSpace(session.AccessToken) == "" {
		return GroupCostFetchResult{}, newRequestError(ErrorAuth, PlatformSub2API)
	}
	const (
		pageSize         = 100
		maxPages         = 5
		maxKeys          = 120
		maxResponseBytes = 2 * 1024 * 1024
	)
	authOptions := requestOptions{AccessToken: session.AccessToken, TokenType: session.TokenType}
	expected := make(map[string]GroupInfo, len(groups))
	expectedOrder := make([]string, 0, len(groups))
	for _, group := range groups {
		id := strings.TrimSpace(group.ID)
		if id == "" || strings.TrimSpace(group.Name) == "" {
			return GroupCostFetchResult{}, newRequestError(ErrorInvalidResponse, PlatformSub2API)
		}
		if _, exists := expected[id]; exists {
			return GroupCostFetchResult{}, newRequestError(ErrorInvalidResponse, PlatformSub2API)
		}
		expected[id] = group
		expectedOrder = append(expectedOrder, id)
	}
	type keyRecord struct{ id, groupID, groupName string }
	keys := make([]keyRecord, 0, maxKeys)
	complete := false
	for page := 1; page <= maxPages; page++ {
		query := session.BaseURL + "/api/v1/keys?page=" + strconv.Itoa(page) + "&page_size=" + strconv.Itoa(pageSize) + "&sort_by=created_at&sort_order=desc"
		response, err := s.httpClient.requestJSONWithContextLimit(ctx, query, authOptions, maxResponseBytes)
		if err != nil {
			return GroupCostFetchResult{}, err
		}
		items := dataArray(response.Payload)
		total, hasTotal := paginationTotal(response.Payload)
		if len(items) == 0 {
			if hasTotal && len(keys) < total {
				return GroupCostFetchResult{}, newRequestError(ErrorInvalidResponse, PlatformSub2API)
			}
			complete = true
			break
		}
		for _, item := range items {
			record, ok := item.(map[string]any)
			if !ok {
				return GroupCostFetchResult{}, newRequestError(ErrorInvalidResponse, PlatformSub2API)
			}
			id := groupID2(record)
			groupID := sub2APIKeyGroupID(record)
			if id == "" || groupID == "" {
				return GroupCostFetchResult{}, newRequestError(ErrorInvalidResponse, PlatformSub2API)
			}
			if len(keys) >= maxKeys {
				return GroupCostFetchResult{}, newRequestError(ErrorInvalidResponse, PlatformSub2API)
			}
			keys = append(keys, keyRecord{id: id, groupID: groupID, groupName: sub2APIKeyGroupName(record)})
		}
		if hasTotal {
			if total > maxPages*pageSize || total > maxKeys {
				return GroupCostFetchResult{}, newRequestError(ErrorInvalidResponse, PlatformSub2API)
			}
			if len(keys) >= total {
				complete = true
				break
			}
		} else if len(items) < pageSize {
			complete = true
			break
		}
	}
	if !complete {
		return GroupCostFetchResult{}, newRequestError(ErrorInvalidResponse, PlatformSub2API)
	}
	if len(keys) == 0 {
		return zeroGroupCostResult(expected, expectedOrder)
	}
	for _, key := range keys {
		if _, ok := expected[key.groupID]; !ok {
			// Key 的稳定 group_id 无法映射时，整批未知，严禁把总站点成本分摊或当作完整值。
			return GroupCostFetchResult{}, newRequestError(ErrorInvalidResponse, PlatformSub2API)
		}
	}

	totals := make(map[string]float64, len(expected))
	var totalRaw float64
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 2)
	var firstErr error
	for _, key := range keys {
		key := key
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				mu.Lock()
				if firstErr == nil {
					firstErr = ctx.Err()
				}
				mu.Unlock()
				return
			}
			defer func() { <-sem }()
			query := session.BaseURL + "/api/v1/usage/stats?start_date=" + url.QueryEscape(date) + "&end_date=" + url.QueryEscape(date) + "&api_key_id=" + url.QueryEscape(key.id) + "&timezone=" + url.QueryEscape(businesstime.Timezone)
			response, err := s.httpClient.requestJSONWithContextLimit(ctx, query, authOptions, 256*1024)
			if err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				mu.Unlock()
				return
			}
			cost := sub2APIUsageStatsCostPtr(dataRecord(response.Payload))
			if cost == nil || math.IsNaN(*cost) || math.IsInf(*cost, 0) || *cost < 0 {
				mu.Lock()
				if firstErr == nil {
					firstErr = newRequestError(ErrorInvalidResponse, PlatformSub2API)
				}
				mu.Unlock()
				return
			}
			mu.Lock()
			totalRaw += *cost
			totals[key.groupID] += *cost
			mu.Unlock()
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return GroupCostFetchResult{}, firstErr
	}
	stats := make([]GroupDailyStat, 0, len(expectedOrder))
	for _, id := range expectedOrder {
		group := expected[id]
		stats = append(stats, GroupDailyStat{GroupID: id, GroupName: group.Name, TodayActualCost: totals[id]})
	}
	return GroupCostFetchResult{
		Stats:                  stats,
		Source:                 GroupCostSourceKeyFallback,
		Complete:               true,
		SiteReportedRawCost:    float64Pointer(totalRaw),
		GroupAttributedRawCost: float64Pointer(totalRaw),
		UnattributedRawCost:    float64Pointer(0),
	}, nil
}

func zeroGroupCostResult(expected map[string]GroupInfo, expectedOrder []string) (GroupCostFetchResult, error) {
	stats := make([]GroupDailyStat, 0, len(expectedOrder))
	for _, id := range expectedOrder {
		group := expected[id]
		stats = append(stats, GroupDailyStat{GroupID: id, GroupName: group.Name, TodayActualCost: 0})
	}
	return GroupCostFetchResult{
		Stats:                  stats,
		Source:                 GroupCostSourceKeyFallback,
		Complete:               true,
		SiteReportedRawCost:    float64Pointer(0),
		GroupAttributedRawCost: float64Pointer(0),
		UnattributedRawCost:    float64Pointer(0),
	}, nil
}

func sub2APIKeyGroupID(item map[string]any) string {
	if id := strings.TrimSpace(firstStringy(item, []string{"group_id", "groupId"})); id != "" {
		return id
	}
	if group, ok := item["group"].(map[string]any); ok {
		return strings.TrimSpace(firstStringy(group, []string{"id", "group_id", "groupId"}))
	}
	return ""
}

func float64Pointer(value float64) *float64 { return &value }

// FetchAdminAllGroups 平台中性的全量分组列表获取（包含管理端专有字段）。
func (s *PlatformService) FetchAdminAllGroups(session Session) ([]AdminGroupInfo, error) {
	return s.FetchAdminAllGroupsContext(context.Background(), session)
}

func (s *PlatformService) FetchAdminAllGroupsContext(ctx context.Context, session Session) ([]AdminGroupInfo, error) {
	switch session.Platform {
	case PlatformNewAPI:
		return s.fetchNewAPIAdminAllGroupsContext(ctx, session)
	default:
		return s.fetchSub2APIAdminAllGroupsContext(ctx, session)
	}
}

// fetchNewAPIAdminAllGroups 获取 new-api 全量分组列表。
// new-api 的 /api/group/ 返回纯分组名数组，结合 /api/user/self/groups 获取 ratio。
func (s *PlatformService) fetchNewAPIAdminAllGroups(session Session) ([]AdminGroupInfo, error) {
	return s.fetchNewAPIAdminAllGroupsContext(context.Background(), session)
}

func (s *PlatformService) fetchNewAPIAdminAllGroupsContext(ctx context.Context, session Session) ([]AdminGroupInfo, error) {
	if !session.IsAuthenticated() {
		return nil, newRequestError(ErrorAuth, PlatformNewAPI)
	}
	cookieOptions := newAPIAuthOptions(session)
	// 获取分组名列表
	groupListPayload, err := s.httpClient.requestJSONWithContext(ctx, session.BaseURL+"/api/group/", cookieOptions)
	if err != nil {
		return nil, err
	}
	// 获取分组倍率
	groupsPayload, err := s.httpClient.requestJSONWithContext(ctx, session.BaseURL+"/api/user/self/groups", cookieOptions)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		groupsPayload = jsonResponse{Payload: map[string]any{}}
	}
	pricingPayload, err := s.httpClient.requestJSONWithContext(ctx, session.BaseURL+"/api/pricing", cookieOptions)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		pricingPayload = jsonResponse{Payload: map[string]any{}}
	}

	groupInfos := newAPIGroups(groupsPayload.Payload, pricingPayload.Payload, nil)
	ratioMap := make(map[string]*float64, len(groupInfos))
	platformMap := make(map[string]*string, len(groupInfos))
	for _, g := range groupInfos {
		ratioMap[g.Name] = g.Multiplier
		platformMap[g.Name] = g.Platform
	}

	// new-api /api/group/ 返回 data: ["default", "vip", ...]
	var groupNames []string
	groupListData := dataRecord(groupListPayload.Payload)
	if arr, ok := groupListData["data"]; ok {
		if names, ok := arr.([]any); ok {
			for _, name := range names {
				if s, ok := name.(string); ok && strings.TrimSpace(s) != "" {
					groupNames = append(groupNames, s)
				}
			}
		}
	}
	// 回退：如果 /api/group/ 返回的不是直接数组，则使用 groups info
	if len(groupNames) == 0 {
		if rawData, ok := groupListPayload.Payload.(map[string]any); ok {
			if arr, ok := rawData["data"].([]any); ok {
				for _, name := range arr {
					if s, ok := name.(string); ok && strings.TrimSpace(s) != "" {
						groupNames = append(groupNames, s)
					}
				}
			}
		}
	}
	if len(groupNames) == 0 {
		for _, g := range groupInfos {
			groupNames = append(groupNames, g.Name)
		}
	}

	groups := make([]AdminGroupInfo, 0, len(groupNames))
	for _, name := range groupNames {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		rate := ratioMap[name]
		platform := ""
		if p := platformMap[name]; p != nil {
			platform = *p
		}
		groups = append(groups, AdminGroupInfo{
			ID:                name,
			Name:              name,
			Platform:          platform,
			Status:            "active",
			Multiplier:        rate,
			MultiplierDisplay: multiplier(rate),
		})
	}
	return groups, nil
}

func strconvInt(value int64) string {
	return strconv.FormatInt(value, 10)
}

// CreateNewAPIToken 在上游 new-api 站点创建 Token，回查 Token ID，获取完整 Key。
// new-api 创建 token 不返回 ID 和完整 key，因此：
//  1. 使用唯一 name 创建 token；
//  2. 按 name 搜索回查 token ID；
//  3. 调用 /api/token/:id/key 获取完整 key。
func (s *PlatformService) CreateNewAPIToken(session Session, name string, group string) (string, string, error) {
	if session.Platform != PlatformNewAPI {
		return "", "", newRequestError(ErrorAuth, PlatformNewAPI)
	}

	// 步骤 1：创建 token
	_, err := s.httpClient.requestJSON(session.BaseURL+"/api/token/", requestOptions{
		Cookie:      session.Cookie,
		UserID:      session.UserID,
		AccessToken: session.AccessToken,
		TokenType:   session.TokenType,
		Method:      http.MethodPost,
		Body: map[string]any{
			"name":                 name,
			"remain_quota":         0,
			"unlimited_quota":      true,
			"expired_time":         -1,
			"model_limits_enabled": false,
			"model_limits":         "",
			"allow_ips":            "",
			"group":                group,
			"cross_group_retry":    false,
		},
	})
	if err != nil {
		return "", "", err
	}

	// 步骤 2：按 name 搜索回查 token ID
	tokenID, err := s.searchNewAPITokenByName(session, name)
	if err != nil {
		return "", "", err
	}

	// 步骤 3：获取完整 key
	fullKey, err := s.FetchNewAPITokenKey(session, tokenID)
	if err != nil {
		return "", "", err
	}

	return tokenID, fullKey, nil
}

// searchNewAPITokenByName 通过分页查询 token 列表，按 name 精确匹配回查 token ID。
func (s *PlatformService) searchNewAPITokenByName(session Session, name string) (string, error) {
	for page := 1; page <= 10; page++ {
		endpoint := session.BaseURL + "/api/token/?p=" + strconv.Itoa(page) + "&page_size=100"
		response, err := s.httpClient.requestJSON(endpoint, requestOptions{
			Cookie:      session.Cookie,
			UserID:      session.UserID,
			AccessToken: session.AccessToken,
			TokenType:   session.TokenType,
		})
		if err != nil {
			return "", err
		}
		items := dataArray(response.Payload)
		if len(items) == 0 {
			break
		}
		for _, item := range items {
			record, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if safeString(record, "name") == name {
				id := groupID2(record)
				if id != "" {
					return id, nil
				}
			}
		}
		total, ok := paginationTotal(response.Payload)
		if ok && page*100 >= total {
			break
		}
	}
	return "", newRequestError(ErrorInvalidResponse, PlatformNewAPI)
}

// FetchNewAPITokenKey 调用 /api/token/:id/key 获取完整的 token key。
func (s *PlatformService) FetchNewAPITokenKey(session Session, tokenID string) (string, error) {
	response, err := s.httpClient.requestJSON(session.BaseURL+"/api/token/"+tokenID+"/key", requestOptions{
		Cookie:      session.Cookie,
		UserID:      session.UserID,
		AccessToken: session.AccessToken,
		TokenType:   session.TokenType,
		Method:      http.MethodPost,
	})
	if err != nil {
		return "", err
	}
	data := dataRecord(response.Payload)
	if key := firstString(data, []string{"key"}); key != nil && *key != "" {
		return *key, nil
	}
	return "", newRequestError(ErrorInvalidResponse, PlatformNewAPI)
}

// ListNewAPITokens 列出上游 new-api 站点的 token 列表。
// 返回与 Sub2APIKeyItem 相同的结构，便于前端统一使用。
func (s *PlatformService) ListNewAPITokens(session Session) ([]Sub2APIKeyItem, error) {
	return s.ListNewAPITokensContext(context.Background(), session)
}

func (s *PlatformService) ListNewAPITokensContext(ctx context.Context, session Session) ([]Sub2APIKeyItem, error) {
	return s.listNewAPITokensContext(ctx, session, nil)
}

func (s *PlatformService) ListNewAPITokensUntilContext(ctx context.Context, session Session, tokenIDs []string) ([]Sub2APIKeyItem, error) {
	return s.listNewAPITokensContext(ctx, session, stringSet(tokenIDs))
}

// Project only the requested token's identity and registered group. The
// actual credential is fetched separately using the exact-ID import reader.
func (s *PlatformService) ReadFollowNewAPIToken(ctx context.Context, session Session, id string) (Sub2APIKeyItem, error) {
	if _, valid := strictSub2APIInventoryID(id); !valid {
		return Sub2APIKeyItem{}, newRequestError(ErrorInvalidResponse, PlatformNewAPI)
	}
	opts := ImportCredentialOptions{DisableRedirects: true}
	rows, err := s.listNewAPITokensContext(ctx, session, stringSet([]string{id}), opts)
	if err != nil {
		return Sub2APIKeyItem{}, err
	}
	if len(rows) != 1 || rows[0].NewAPIGroup == nil {
		return Sub2APIKeyItem{}, newRequestError(ErrorInvalidResponse, PlatformNewAPI)
	}
	group := *rows[0].NewAPIGroup
	key, err := s.ReadImportUpstreamCredentialContext(ctx, session, id, opts)
	if err != nil {
		return Sub2APIKeyItem{}, err
	}
	return Sub2APIKeyItem{ID: id, GroupID: group, GroupName: group, Key: key}, nil
}
func (s *PlatformService) listNewAPITokensContext(ctx context.Context, session Session, remaining map[string]struct{}, importOptions ...ImportCredentialOptions) ([]Sub2APIKeyItem, error) {
	if session.Platform != PlatformNewAPI {
		return nil, newRequestError(ErrorAuth, PlatformNewAPI)
	}
	if remaining != nil && len(remaining) == 0 {
		return []Sub2APIKeyItem{}, nil
	}
	const pageSize = 100
	const maxPages = 1000
	authOptions := requestOptions{
		Cookie: session.Cookie, UserID: session.UserID,
		AccessToken: session.AccessToken, TokenType: session.TokenType, NoRedirect: len(importOptions) > 0 && importOptions[0].DisableRedirects, ImportDiagnostics: len(importOptions) > 0,
	}
	var observation *newAPITokenGroupObservation
	if remaining != nil {
		observation = newTokenGroupObservation()
		authOptions.projectJSON = observation.project
	}
	tokens := make([]Sub2APIKeyItem, 0)
	fetched := 0
	complete := false
	for page := 1; page <= maxPages; page++ {
		response, err := s.httpClient.requestJSONWithContext(ctx, session.BaseURL+"/api/token/?p="+strconv.Itoa(page)+"&page_size=100", authOptions)
		if err != nil {
			return nil, err
		}
		items := dataArray(response.Payload)
		if observation != nil {
			observation.confirm(items)
		}
		total, hasTotal := paginationTotal(response.Payload)
		if len(items) == 0 {
			if hasTotal && fetched < total {
				return nil, newRequestError(ErrorInvalidResponse, PlatformNewAPI)
			}
			complete = true
			break
		}
		fetched += len(items)
		for _, item := range items {
			record, ok := item.(map[string]any)
			if !ok {
				continue
			}
			token := Sub2APIKeyItem{ID: groupID2(record), Name: safeString(record, "name")}
			if len(importOptions) > 0 {
				id, valid := strictSub2APIInventoryID(record["id"])
				if !valid {
					continue
				}
				token.ID = id
			}
			if remaining == nil || len(importOptions) == 0 {
				if k := firstString(record, []string{"key"}); k != nil {
					token.Key = *k
				}
			}
			if status := firstStringy(record, []string{"status"}); status != "" {
				token.Status = status
			}
			if group := firstString(record, []string{"group"}); group != nil {
				token.GroupID = *group
				token.GroupName = *group
			}
			if remaining != nil {
				if _, needed := remaining[token.ID]; needed {
					tokens = append(tokens, token)
					delete(remaining, token.ID)
				}
			} else {
				tokens = append(tokens, token)
			}
		}
		if remaining != nil && len(remaining) == 0 {
			complete = true
			break
		}
		if hasTotal {
			if fetched >= total {
				complete = true
				break
			}
			if len(items) < pageSize {
				return nil, newRequestError(ErrorInvalidResponse, PlatformNewAPI)
			}
		} else if len(items) < pageSize {
			complete = true
			break
		}
	}
	if !complete {
		return nil, newRequestError(ErrorInvalidResponse, PlatformNewAPI)
	}
	if observation != nil && observation.valid {
		for i := range tokens {
			if group, exists := observation.groups[tokens[i].ID]; exists {
				value := group
				tokens[i].NewAPIGroup = &value
			}
		}
	}
	return tokens, nil
}

// DeleteNewAPIToken 删除上游 new-api 站点的指定 token。
func (s *PlatformService) DeleteNewAPIToken(session Session, tokenID string) error {
	if session.Platform != PlatformNewAPI {
		return newRequestError(ErrorAuth, PlatformNewAPI)
	}
	_, err := s.httpClient.requestJSON(session.BaseURL+"/api/token/"+tokenID, requestOptions{
		Cookie:      session.Cookie,
		UserID:      session.UserID,
		AccessToken: session.AccessToken,
		TokenType:   session.TokenType,
		Method:      http.MethodDelete,
	})
	return err
}

// CreateNewAPIChannel 在 admin new-api 站点创建 channel，回查 channel ID。
// new-api 创建 channel 不返回 ID，因此按唯一 name 搜索回查。
func (s *PlatformService) CreateNewAPIChannel(session Session, name string, baseURL string, key string, channelType int, groupIDs []string) (string, error) {
	if session.Platform != PlatformNewAPI {
		return "", newRequestError(ErrorAuth, PlatformNewAPI)
	}

	groupStr := strings.Join(groupIDs, ",")

	// 步骤 1：创建 channel
	_, err := s.httpClient.requestJSON(session.BaseURL+"/api/channel/", requestOptions{
		Cookie:      session.Cookie,
		UserID:      session.UserID,
		AccessToken: session.AccessToken,
		TokenType:   session.TokenType,
		Method:      http.MethodPost,
		Body: map[string]any{
			"mode":                            "single",
			"multi_key_mode":                  "",
			"batch_add_set_key_prefix_2_name": false,
			"channel": map[string]any{
				"type":            channelType,
				"key":             key,
				"name":            name,
				"base_url":        baseURL,
				"models":          "",
				"group":           groupStr,
				"status":          1,
				"weight":          0,
				"priority":        0,
				"auto_ban":        1,
				"model_mapping":   "",
				"tag":             "",
				"setting":         "",
				"param_override":  "",
				"header_override": "",
			},
		},
	})
	if err != nil {
		return "", err
	}

	// 步骤 2：按 name 搜索回查 channel ID
	channelID, err := s.searchNewAPIChannelByName(session, name)
	if err != nil {
		return "", err
	}
	return channelID, nil
}

// searchNewAPIChannelByName 通过分页查询 channel 列表，按 name 精确匹配回查 channel ID。
func (s *PlatformService) searchNewAPIChannelByName(session Session, name string) (string, error) {
	for page := 1; page <= 10; page++ {
		endpoint := session.BaseURL + "/api/channel/?p=" + strconv.Itoa(page) + "&page_size=100"
		response, err := s.httpClient.requestJSON(endpoint, requestOptions{
			Cookie:      session.Cookie,
			UserID:      session.UserID,
			AccessToken: session.AccessToken,
			TokenType:   session.TokenType,
		})
		if err != nil {
			return "", err
		}
		items := dataArray(response.Payload)
		if len(items) == 0 {
			break
		}
		for _, item := range items {
			record, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if safeString(record, "name") == name {
				id := groupID2(record)
				if id != "" {
					return id, nil
				}
			}
		}
		total, ok := paginationTotal(response.Payload)
		if ok && page*100 >= total {
			break
		}
	}
	return "", newRequestError(ErrorInvalidResponse, PlatformNewAPI)
}

// DeleteNewAPIChannel 删除 admin new-api 站点的指定 channel。
func (s *PlatformService) DeleteNewAPIChannel(session Session, channelID string) error {
	if session.Platform != PlatformNewAPI {
		return newRequestError(ErrorAuth, PlatformNewAPI)
	}
	_, err := s.httpClient.requestJSON(session.BaseURL+"/api/channel/"+channelID, requestOptions{
		Cookie:      session.Cookie,
		UserID:      session.UserID,
		AccessToken: session.AccessToken,
		TokenType:   session.TokenType,
		Method:      http.MethodDelete,
	})
	return err
}

// UpdateAdminGroupMultiplier 平台中性地更新 admin 站点指定分组的倍率。
// sub2api 使用 GET+PUT /api/v1/admin/groups/{id}，new-api 使用 GET+PUT /api/option/ 修改 GroupRatio。
func (s *PlatformService) UpdateAdminGroupMultiplier(session Session, group AdminGroupInfo, multiplier float64) error {
	switch session.Platform {
	case PlatformNewAPI:
		return s.updateNewAPIGroupRatio(session, group.Name, multiplier)
	default:
		return s.updateSub2APIAdminGroupMultiplier(session, group.ID, multiplier)
	}
}

// updateSub2APIAdminGroupMultiplier 通过 GET+PUT /api/v1/admin/groups/{id} 更新 sub2api 分组倍率。
// 先 GET 原始详情，复制必要字段，仅替换 rate_multiplier 后 PUT 回去，避免覆盖其他字段。
func (s *PlatformService) updateSub2APIAdminGroupMultiplier(session Session, groupID string, multiplier float64) error {
	if session.Platform != PlatformSub2API || !session.IsAuthenticated() {
		return newRequestError(ErrorAuth, PlatformSub2API)
	}
	authOptions := adminAuthOptions(session)

	// GET 分组详情
	getURL := session.BaseURL + "/api/v1/admin/groups/" + groupID
	response, err := s.httpClient.requestJSON(getURL, authOptions)
	if err != nil {
		return err
	}
	data := dataRecord(response.Payload)

	// 从原始响应中复制必要字段，仅替换 rate_multiplier
	payload := map[string]any{
		"rate_multiplier": multiplier,
	}
	for _, key := range []string{"name", "description", "platform", "is_exclusive", "status", "subscription_type"} {
		if v, ok := data[key]; ok {
			payload[key] = v
		}
	}

	// PUT 更新
	updateOptions := adminAuthOptions(session)
	updateOptions.Method = http.MethodPut
	updateOptions.Body = payload
	_, err = s.httpClient.requestJSON(getURL, updateOptions)
	return err
}

// updateNewAPIGroupRatio 通过 GET+PUT /api/option/ 更新 new-api 的 GroupRatio。
// GroupRatio 是一个 JSON 字符串形式的 map[string]float64，修改指定分组的倍率后整体 PUT 回去。
// 需要 RootAuth 权限，权限不足时返回错误（调用方应记录并跳过）。
func (s *PlatformService) updateNewAPIGroupRatio(session Session, groupName string, multiplier float64) error {
	if !session.IsAuthenticated() {
		return newRequestError(ErrorAuth, PlatformNewAPI)
	}
	cookieOptions := newAPIAuthOptions(session)

	// GET 当前 options
	response, err := s.httpClient.requestJSON(session.BaseURL+"/api/option/", cookieOptions)
	if err != nil {
		return err
	}
	data := dataRecord(response.Payload)

	// 找到 GroupRatio 的当前值并解析
	ratioMap := map[string]float64{}
	if ratioStr := firstString(data, []string{"GroupRatio"}); ratioStr != nil && *ratioStr != "" {
		if jsonErr := jsonUnmarshalString(*ratioStr, &ratioMap); jsonErr != nil {
			log.Printf("[auto-pricing] new-api GroupRatio parse failed base_url=%s err=%v", safeHost(session.BaseURL), jsonErr)
			return jsonErr
		}
	}

	// 更新目标分组的倍率
	ratioMap[groupName] = multiplier

	// 序列化为 JSON 字符串
	ratioBytes, err := jsonMarshal(ratioMap)
	if err != nil {
		return err
	}

	// PUT 更新 GroupRatio，需要 root option 权限（RootAuth）
	_, err = s.httpClient.requestJSON(session.BaseURL+"/api/option/", requestOptions{
		Cookie:      session.Cookie,
		UserID:      session.UserID,
		AccessToken: session.AccessToken,
		TokenType:   session.TokenType,
		Method:      http.MethodPut,
		Body: map[string]any{
			"key":   "GroupRatio",
			"value": string(ratioBytes),
		},
	})
	if err != nil {
		if reqErr, ok := err.(*RequestError); ok && (reqErr.MessageKey == ErrorAuth || reqErr.MessageKey == ErrorRequest) {
			return fmt.Errorf("new-api requires root option permission to update GroupRatio: %w", err)
		}
		return err
	}
	return nil
}

// UpdateNewAPIChannelWeightStatus 更新 admin new-api 站点指定 channel 的权重和启用状态。
// 供 connection_health 模块的自动降级/恢复动作使用：降级时 weight=0/status=2（禁用），
// 恢复时按策略的 recovery_step_percent 逐步调高 weight 并在权重恢复到位后把 status 设回 1。
// 采用与 updateSub2APIAdminGroupMultiplier 一致的 GET+PUT-merge 手法：先 GET 单个 channel
// 详情复制原始字段，仅替换 weight/status 后整体 PUT 回去，避免覆盖 key/base_url/group 等字段。
// 若 GET 失败（接口不存在、权限不足或 channel 已被删除），直接把错误透传给调用方，
// 调用方应记录为 remote_action=unsupported 并停止后续动作，不做任何猜测性的 PUT 请求。
func (s *PlatformService) UpdateNewAPIChannelWeightStatus(session Session, channelID string, weight int, status int) error {
	return s.UpdateNewAPIChannelWeightStatusContext(context.Background(), session, channelID, weight, status)
}

func (s *PlatformService) UpdateNewAPIChannelWeightStatusContext(ctx context.Context, session Session, channelID string, weight int, status int) error {
	if session.Platform != PlatformNewAPI {
		return newRequestError(ErrorAuth, PlatformNewAPI)
	}
	cookieOptions := newAPIAuthOptions(session)

	getURL := session.BaseURL + "/api/channel/" + channelID
	response, err := s.httpClient.requestJSONWithContext(ctx, getURL, cookieOptions)
	if err != nil {
		return err
	}
	data := dataRecord(response.Payload)
	if len(data) == 0 {
		return newRequestError(ErrorInvalidResponse, PlatformNewAPI)
	}

	channel := map[string]any{
		"weight": weight,
		"status": status,
	}
	for _, key := range []string{"id", "type", "key", "name", "base_url", "models", "group", "priority", "auto_ban", "model_mapping", "tag", "setting", "param_override", "header_override"} {
		if v, ok := data[key]; ok {
			channel[key] = v
		}
	}
	if _, ok := channel["id"]; !ok {
		// GET 响应缺少 id 字段时兜底：new-api channel id 是数值型，按数字解析后回填，
		// 避免把字符串 channelID 直接序列化成 JSON 字符串导致后端 ShouldBindJSON 绑定失败。
		if idNum, err := strconv.ParseInt(channelID, 10, 64); err == nil {
			channel["id"] = idNum
		} else {
			channel["id"] = channelID
		}
	}

	// new-api 的 UpdateChannel 用 ShouldBindJSON(&PatchChannel) 直接绑定请求体，
	// 字段必须在 JSON 顶层，不能像 CreateNewAPIChannel 那样包一层 "channel"。
	_, err = s.httpClient.requestJSONWithContext(ctx, session.BaseURL+"/api/channel/", requestOptions{
		Cookie:      session.Cookie,
		UserID:      session.UserID,
		AccessToken: session.AccessToken,
		TokenType:   session.TokenType,
		Method:      http.MethodPut,
		Body:        channel,
	})
	return err
}

// UpdateAdminTargetPriority 按当前 admin session 平台更新账号/渠道调度优先级。该入口供
// connection_health 的倍率排序策略使用，平台差异和各自安全的更新语义都封装在 upstream
// 模块内部，避免健康模块了解上游请求体细节。
func (s *PlatformService) UpdateAdminTargetPriority(session Session, targetID string, priority int) error {
	return s.UpdateAdminTargetPriorityContext(context.Background(), session, targetID, priority)
}

func (s *PlatformService) UpdateAdminTargetPriorityContext(ctx context.Context, session Session, targetID string, priority int) error {
	switch session.Platform {
	case PlatformNewAPI:
		return s.updateNewAPIChannelPriorityContext(ctx, session, targetID, priority)
	case PlatformSub2API:
		return s.updateSub2APIAdminAccountPriorityContext(ctx, session, targetID, priority)
	default:
		return newRequestError(ErrorAuth, session.Platform)
	}
}

func (s *PlatformService) updateNewAPIChannelPriority(session Session, channelID string, priority int) error {
	return s.updateNewAPIChannelPriorityContext(context.Background(), session, channelID, priority)
}

func (s *PlatformService) updateNewAPIChannelPriorityContext(ctx context.Context, session Session, channelID string, priority int) error {
	if session.Platform != PlatformNewAPI || strings.TrimSpace(channelID) == "" {
		return newRequestError(ErrorAuth, PlatformNewAPI)
	}
	response, err := s.httpClient.requestJSONWithContext(ctx, session.BaseURL+"/api/channel/"+url.PathEscape(channelID), newAPIAuthOptions(session))
	if err != nil {
		return err
	}
	data := dataRecord(response.Payload)
	if len(data) == 0 {
		return newRequestError(ErrorInvalidResponse, PlatformNewAPI)
	}
	payload := map[string]any{"priority": priority}
	for _, key := range []string{
		"id", "type", "key", "name", "base_url", "models", "group", "status", "weight",
		"auto_ban", "model_mapping", "tag", "setting", "param_override", "header_override",
	} {
		if value, ok := data[key]; ok {
			payload[key] = value
		}
	}
	if _, ok := payload["id"]; !ok {
		if idNumber, parseErr := strconv.ParseInt(channelID, 10, 64); parseErr == nil {
			payload["id"] = idNumber
		} else {
			payload["id"] = channelID
		}
	}
	_, err = s.httpClient.requestJSONWithContext(ctx, session.BaseURL+"/api/channel/", requestOptions{
		Cookie: session.Cookie, UserID: session.UserID, AccessToken: session.AccessToken, TokenType: session.TokenType,
		Method: http.MethodPut, Body: payload,
	})
	return err
}

func (s *PlatformService) updateSub2APIAdminAccountPriority(session Session, accountID string, priority int) error {
	return s.updateSub2APIAdminAccountPriorityContext(context.Background(), session, accountID, priority)
}

func (s *PlatformService) updateSub2APIAdminAccountPriorityContext(ctx context.Context, session Session, accountID string, priority int) error {
	return s.bulkUpdateSub2APIAdminAccountContext(ctx, session, accountID, sub2APIAdminAccountBulkUpdate{
		Priority: &priority,
	})
}

// sub2APIAdminAccountBulkUpdate 对应 Sub2API 的账号批量局部更新请求。指针字段配合
// omitempty 保证请求体只包含本次明确要修改的字段，不会把详情接口缺失的 rate_multiplier、
// credentials、group_ids 等字段用零值覆盖。
type sub2APIAdminAccountBulkUpdate struct {
	Credentials map[string]any `json:"credentials,omitempty"`
	AccountIDs  []int64        `json:"account_ids"`
	Priority    *int           `json:"priority,omitempty"`
	Status      *string        `json:"status,omitempty"`
	Concurrency *int           `json:"concurrency,omitempty"`
	LoadFactor  *int           `json:"load_factor,omitempty"`
	GroupIDs    *[]int64       `json:"group_ids,omitempty"`
}

// UpdateSub2APIAdminAccountConcurrencyContext only writes the supplied limits.
// A nil loadFactor preserves the account's existing effective-load setting.
func (s *PlatformService) UpdateSub2APIAdminAccountConcurrencyContext(ctx context.Context, session Session, accountID string, concurrency int, loadFactor *int) error {
	if concurrency < 1 || concurrency > 1000 || (loadFactor != nil && (*loadFactor < 1 || *loadFactor > 1000)) {
		return localMutationError(ErrorInvalidFields)
	}
	return s.bulkUpdateSub2APIAdminAccountContext(ctx, session, accountID, sub2APIAdminAccountBulkUpdate{Concurrency: &concurrency, LoadFactor: loadFactor})
}

// bulkUpdateSub2APIAdminAccount 只调用 Sub2API 的字段级批量更新接口。旧版或第三方分支若以
// 404/405/501 表示没有该能力，则转换为明确的升级错误；其它状态继续保留原始请求错误。
// 这里禁止回退到整对象 PUT，因为详情缺字段时整对象回写可能把倍率等用户配置覆盖成默认值。
func (s *PlatformService) bulkUpdateSub2APIAdminAccount(session Session, accountID string, payload sub2APIAdminAccountBulkUpdate) error {
	return s.bulkUpdateSub2APIAdminAccountContext(context.Background(), session, accountID, payload)
}

func (s *PlatformService) bulkUpdateSub2APIAdminAccountContext(ctx context.Context, session Session, accountID string, payload sub2APIAdminAccountBulkUpdate) error {
	return s.bulkUpdateSub2APIAdminAccountFieldsContext(ctx, session, accountID, payload, false)
}

// UpdateSub2APIAdminAccountGroupsContext replaces only the account's memberships.
func (s *PlatformService) UpdateSub2APIAdminAccountGroupsContext(ctx context.Context, session Session, accountID string, groupIDs []string) error {
	if len(groupIDs) == 0 {
		return localMutationError(ErrorInvalidFields)
	}
	ids := make([]int64, len(groupIDs))
	for i, id := range groupIDs {
		value, err := strconv.ParseInt(id, 10, 64)
		if err != nil || value <= 0 || strconv.FormatInt(value, 10) != id {
			return localMutationError(ErrorInvalidFields)
		}
		ids[i] = value
	}
	return s.bulkUpdateSub2APIAdminAccountFieldsContext(ctx, session, accountID, sub2APIAdminAccountBulkUpdate{GroupIDs: &ids}, true)
}

// UpdateSub2APIAdminAccountCredentialContext updates only the explicitly chosen
// two credential fields. Do not fall back to a whole-object write.
func (s *PlatformService) UpdateSub2APIAdminAccountCredentialContext(ctx context.Context, session Session, accountID, baseURL, key string, originalSecrets ...string) error {
	if _, ok := strictSub2APIInventoryID(accountID); !ok || strings.TrimSpace(baseURL) == "" || !CompleteImportCredential(key) {
		return localMutationError(ErrorInvalidFields)
	}
	secrets := append([]string{key}, originalSecrets...)
	return s.bulkUpdateSub2APIAdminAccountFieldsContext(ctx, session, accountID, sub2APIAdminAccountBulkUpdate{Credentials: map[string]any{"base_url": baseURL, "api_key": key}}, false, secrets...)
}

func (s *PlatformService) bulkUpdateSub2APIAdminAccountFieldsContext(ctx context.Context, session Session, accountID string, payload sub2APIAdminAccountBulkUpdate, includeGroupFailure bool, credentialRedactions ...string) error {
	if session.Platform != PlatformSub2API || !session.IsAuthenticated() {
		return localMutationError(ErrorAuth)
	}
	parsedAccountID, err := strconv.ParseInt(strings.TrimSpace(accountID), 10, 64)
	if err != nil || parsedAccountID <= 0 {
		return localMutationError(ErrorInvalidResponse)
	}
	payload.AccountIDs = []int64{parsedAccountID}
	options := adminAuthOptions(session)
	options.Method, options.Body = http.MethodPost, payload
	_, credentialWrite := payload.Credentials["api_key"]
	if credentialWrite {
		options.ImportDiagnostics = true
		options.NoRedirect = true
		for _, value := range credentialRedactions {
			options.errorRedactions = append(options.errorRedactions, secretVariants(value)...)
		}
	}
	response, err := s.httpClient.requestJSONWithContext(ctx, session.BaseURL+"/api/v1/admin/accounts/bulk-update", options)
	if err != nil {
		err = classifySub2APIMutationError(err, "bulk-update")
		if requestErr, ok := err.(*RequestError); ok {
			switch requestErr.StatusCode {
			case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented:
				// Preserve the evidence while retaining the existing upgrade hint.
				requestErr.MessageKey = ErrorSub2APIBulkUpdateUnsupported
			}
		}
		return err
	}
	data, valid := sub2APIMutationData(response.Payload)
	if !valid {
		return newRequestError(ErrorInvalidResponse, PlatformSub2API)
	}
	results, ok := data["results"].([]any)
	if !ok || len(results) != 1 {
		return newRequestError(ErrorInvalidResponse, PlatformSub2API)
	}
	result, ok := results[0].(map[string]any)
	if !ok {
		return newRequestError(ErrorInvalidResponse, PlatformSub2API)
	}
	resultID, validID := strictSub2APIInventoryID(result["account_id"])
	success, known := result["success"].(bool)
	if !validID || resultID != strconv.FormatInt(parsedAccountID, 10) || !known || !success || !sub2APIBulkSummaryConsistent(data, resultID) {
		// A failed entry can follow writes to other fields, so it is uncertain.
		failure := newRequestError(ErrorInvalidResponse, PlatformSub2API)
		if (includeGroupFailure || credentialWrite) && validID && resultID == strconv.FormatInt(parsedAccountID, 10) && known && !success {
			if message, ok := result["error"].(string); ok {
				message = ImportDiagnosticHint(message)
				if credentialWrite {
					message = safeRequestMessage(message, options)
				}
				for _, secret := range []string{session.AccessToken, session.RefreshToken, session.Cookie, session.AdminAPIKey} {
					if secret != "" {
						message = strings.ReplaceAll(message, secret, "[已遮盖]")
					}
				}
				runes := []rune(message)
				if len(runes) > 300 {
					runes = runes[:300]
				}
				failure.UpstreamMessage = string(runes)
			}
		}
		return failure
	}
	return nil
}

// UpdateSub2APIAdminAccountStatus 通过字段级批量接口更新 sub2api 转发账号的启用状态
// （"active"/"inactive"），供 connection_health 模块的自动降级/恢复动作使用。
func (s *PlatformService) UpdateSub2APIAdminAccountStatus(session Session, accountID string, status string) error {
	return s.UpdateSub2APIAdminAccountStatusContext(context.Background(), session, accountID, status)
}

func (s *PlatformService) UpdateSub2APIAdminAccountStatusContext(ctx context.Context, session Session, accountID string, status string) error {
	return s.bulkUpdateSub2APIAdminAccountContext(ctx, session, accountID, sub2APIAdminAccountBulkUpdate{
		Status: &status,
	})
}

// SetSub2APIAdminAccountSchedulable 使用 Sub2API 的专用字段接口修改业务流量调度开关。
// 请求体只包含 schedulable，不能复用账号详情更新或携带 status/priority 等其它字段。
func (s *PlatformService) SetSub2APIAdminAccountSchedulable(session Session, accountID string, schedulable bool) error {
	_, err := s.SetSub2APIAdminAccountSchedulableContext(context.Background(), session, accountID, schedulable)
	return err
}

func (s *PlatformService) SetSub2APIAdminAccountSchedulableContext(ctx context.Context, session Session, accountID string, schedulable bool) (AdminGroupAccountInfo, error) {
	if session.Platform != PlatformSub2API || !session.IsAuthenticated() {
		return AdminGroupAccountInfo{}, localMutationError(ErrorAuth)
	}
	parsedAccountID, err := strconv.ParseInt(strings.TrimSpace(accountID), 10, 64)
	if err != nil || parsedAccountID <= 0 {
		return AdminGroupAccountInfo{}, localMutationError(ErrorInvalidResponse)
	}
	options := adminAuthOptions(session)
	options.Method = http.MethodPost
	options.Body = map[string]bool{"schedulable": schedulable}
	response, err := s.httpClient.requestJSONWithContext(ctx, session.BaseURL+"/api/v1/admin/accounts/"+strconv.FormatInt(parsedAccountID, 10)+"/schedulable", options)
	if err != nil {
		return AdminGroupAccountInfo{}, classifySub2APIMutationError(err, "schedulable")
	}
	data, valid := sub2APIMutationData(response.Payload)
	if !valid {
		return AdminGroupAccountInfo{}, newRequestError(ErrorInvalidResponse, PlatformSub2API)
	}
	observed := parseSub2APIAccount(data)
	id, validID := strictSub2APIInventoryID(data["id"])
	value, known := data["schedulable"].(bool)
	if !validID || id != strconv.FormatInt(parsedAccountID, 10) || !known || value != schedulable {
		return observed, newRequestError(ErrorInvalidResponse, PlatformSub2API)
	}
	observed.ID, observed.Schedulable = id, &value
	return observed, nil
}

// sub2APIUserIDKeys/sub2APIUserCreatedAtKeys/sub2APIUserLastUsedAtKeys/sub2APIBalanceHistoryTimeKeys
// 是解析 Sub2API admin 用户资料相关字段时兼容的候选 key 列表（snake_case / camelCase）。
var (
	sub2APIUserIDKeys             = []string{"id", "user_id", "userId"}
	sub2APIUserCreatedAtKeys      = []string{"created_at", "createdAt", "registered_at", "registeredAt"}
	sub2APIUserLastUsedAtKeys     = []string{"last_used_at", "lastUsedAt"}
	sub2APIBalanceHistoryTimeKeys = []string{"created_at", "createdAt"}
)

var sub2APIAdminUsersSortKeys = map[string]struct{}{
	"created_at":   {},
	"email":        {},
	"last_used_at": {},
	"username":     {},
	"status":       {},
	"role":         {},
	"total_tokens": {},
}

// FetchSub2APIAdminUserBreakdown reads Sub2API's admin dashboard user breakdown
// endpoint with a narrow query surface. It is intentionally separate from the
// generic admin users list because this endpoint is usage-period based and the
// upstream end_date is exclusive.
func (s *PlatformService) FetchSub2APIAdminUserBreakdown(session Session, query Sub2APIUserBreakdownQuery) (Sub2APIUserBreakdown, error) {
	if session.Platform != PlatformSub2API || !session.IsAuthenticated() {
		return Sub2APIUserBreakdown{}, newRequestError(ErrorAuth, PlatformSub2API)
	}
	query = normalizeSub2APIUserBreakdownQuery(query)
	values := url.Values{}
	values.Set("start_date", query.StartDate)
	values.Set("end_date", query.EndDate)
	values.Set("sort_by", query.SortBy)
	values.Set("limit", strconv.Itoa(query.Limit))
	values.Set("timezone", query.Timezone)
	requestURL := session.BaseURL + "/api/v1/admin/dashboard/user-breakdown?" + values.Encode()
	response, err := s.httpClient.requestJSON(requestURL, adminAuthOptions(session))
	if err != nil {
		return Sub2APIUserBreakdown{}, err
	}
	return parseSub2APIUserBreakdown(response.Payload, query), nil
}

func normalizeSub2APIUserBreakdownQuery(query Sub2APIUserBreakdownQuery) Sub2APIUserBreakdownQuery {
	query.StartDate = strings.TrimSpace(query.StartDate)
	query.EndDate = strings.TrimSpace(query.EndDate)
	query.SortBy = strings.TrimSpace(query.SortBy)
	if query.SortBy != "total_tokens" {
		query.SortBy = "total_tokens"
	}
	if query.Limit < 1 {
		query.Limit = 50
	}
	if query.Limit > 200 {
		query.Limit = 200
	}
	query.Timezone = strings.TrimSpace(query.Timezone)
	if query.Timezone == "" {
		query.Timezone = "Asia/Singapore"
	}
	return query
}

func parseSub2APIUserBreakdown(payload any, fallback Sub2APIUserBreakdownQuery) Sub2APIUserBreakdown {
	data := dataRecord(payload)
	usersRaw, _ := data["users"].([]any)
	if len(usersRaw) == 0 {
		usersRaw = dataArray(payload)
	}
	users := make([]Sub2APIUserBreakdownItem, 0, len(usersRaw))
	for _, raw := range usersRaw {
		record := dataRecord(raw)
		user := Sub2APIUserBreakdownItem{
			UserID:       firstStringy(record, sub2APIUserIDKeys),
			Email:        safeString(record, "email"),
			Requests:     intFromRecord(record, []string{"requests"}, 0),
			InputTokens:  int64FromRecord(record, []string{"input_tokens", "inputTokens"}),
			OutputTokens: int64FromRecord(record, []string{"output_tokens", "outputTokens"}),
			CacheTokens:  int64FromRecord(record, []string{"cache_tokens", "cacheTokens"}),
			TotalTokens:  int64FromRecord(record, []string{"total_tokens", "totalTokens"}),
			Cost:         floatFromRecord(record, []string{"cost"}),
			ActualCost:   floatFromRecord(record, []string{"actual_cost", "actualCost"}),
		}
		if user.UserID != "" {
			users = append(users, user)
		}
	}
	return Sub2APIUserBreakdown{
		Users:     users,
		StartDate: stringFromRecord(data, []string{"start_date", "startDate"}, fallback.StartDate),
		EndDate:   stringFromRecord(data, []string{"end_date", "endDate"}, fallback.EndDate),
	}
}

func int64FromRecord(record map[string]any, keys []string) int64 {
	if number := firstNumber(record, keys); number != nil {
		return int64(*number)
	}
	return 0
}

func floatFromRecord(record map[string]any, keys []string) float64 {
	if number := firstNumber(record, keys); number != nil {
		return *number
	}
	return 0
}

func stringFromRecord(record map[string]any, keys []string, fallback string) string {
	if value := firstString(record, keys); value != nil {
		return *value
	}
	return fallback
}

// FetchSub2APIAdminUsersPage 透传 Sub2API admin 用户列表。查询参数只允许分页、status/role、search、排序和时区，
// 其中 search 会先做空白裁剪并限制为 100 个 Unicode rune，然后再写入 url.Values，避免 handler 直接拼接 URL
// 或把任意客户端参数转发到上游。
func (s *PlatformService) FetchSub2APIAdminUsersPage(session Session, query Sub2APIAdminUsersQuery) (Sub2APIAdminUsersPage, error) {
	return s.FetchSub2APIAdminUsersPageWithContext(context.Background(), session, query)
}

// FetchSub2APIAdminUsersPageWithContext is the cancellation-aware variant used
// by administrator query pages. The compatibility wrapper above remains for
// existing callers that do not own a request context.
func (s *PlatformService) FetchSub2APIAdminUsersPageWithContext(ctx context.Context, session Session, query Sub2APIAdminUsersQuery) (Sub2APIAdminUsersPage, error) {
	if session.Platform != PlatformSub2API || !session.IsAuthenticated() {
		return Sub2APIAdminUsersPage{}, newRequestError(ErrorAuth, PlatformSub2API)
	}
	query = normalizeSub2APIAdminUsersQuery(query)
	values := sanitizeSub2APIAdminUsersValues(query)
	requestURL := session.BaseURL + "/api/v1/admin/users?" + values.Encode()
	response, err := s.httpClient.requestJSONWithContext(ctx, requestURL, adminAuthOptions(session))
	if err != nil {
		return Sub2APIAdminUsersPage{}, err
	}
	if query.StrictPagination {
		if err := validateSignupRiskUsersPage(response.Payload, query); err != nil {
			return Sub2APIAdminUsersPage{}, err
		}
		// Consume exactly the array and metadata validated above. The tolerant
		// parser's root.items fallback remains unchanged for legacy callers.
		return parseSub2APIAdminUsersPage(map[string]any{"data": dataRecord(response.Payload)}, query), nil
	}
	return parseSub2APIAdminUsersPage(response.Payload, query), nil
}

// FetchSub2APIAdminRedeemCodesPage reads a bounded page of redeemed balance
// codes. The caller supplies a request context so cancellation from TransitHub
// closes the active upstream request instead of leaving a detached read alive.
func (s *PlatformService) FetchSub2APIAdminRedeemCodesPage(ctx context.Context, session Session, query Sub2APIAdminRedeemCodesQuery) (Sub2APIAdminRedeemCodesPage, error) {
	if session.Platform != PlatformSub2API || !session.IsAuthenticated() {
		return Sub2APIAdminRedeemCodesPage{}, newRequestError(ErrorAuth, PlatformSub2API)
	}
	query = normalizeSub2APIAdminRedeemCodesQuery(query)
	values := sanitizeSub2APIAdminRedeemCodesValues(query)
	response, err := s.httpClient.requestJSONWithContextLimit(ctx, session.BaseURL+"/api/v1/admin/redeem-codes?"+values.Encode(), adminAuthOptions(session), sub2APIAdminRedeemCodesResponseLimitBytes)
	if err != nil {
		return Sub2APIAdminRedeemCodesPage{}, err
	}
	return parseSub2APIAdminRedeemCodesPage(response.Payload, query), nil
}

func normalizeSub2APIAdminRedeemCodesQuery(query Sub2APIAdminRedeemCodesQuery) Sub2APIAdminRedeemCodesQuery {
	if query.Page < 1 {
		query.Page = 1
	}
	if query.PageSize < 1 || query.PageSize > 100 {
		query.PageSize = 100
	}
	// This endpoint is intentionally not a generic redeem-code browser. Its
	// fixed source contract prevents administrator balance codes entering the
	// self-recharge aggregate.
	query.Type = "balance"
	query.Status = "used"
	query.SortBy = "used_at"
	query.SortOrder = "desc"
	return query
}

func sanitizeSub2APIAdminRedeemCodesValues(query Sub2APIAdminRedeemCodesQuery) url.Values {
	query = normalizeSub2APIAdminRedeemCodesQuery(query)
	values := url.Values{}
	values.Set("page", strconv.Itoa(query.Page))
	values.Set("page_size", strconv.Itoa(query.PageSize))
	values.Set("type", query.Type)
	values.Set("status", query.Status)
	values.Set("sort_by", query.SortBy)
	values.Set("sort_order", query.SortOrder)
	return values
}

func parseSub2APIAdminRedeemCodesPage(payload any, fallback Sub2APIAdminRedeemCodesQuery) Sub2APIAdminRedeemCodesPage {
	itemsRaw := dataArray(payload)
	items := make([]Sub2APIAdminRedeemCode, 0, len(itemsRaw))
	for _, raw := range itemsRaw {
		items = append(items, parseSub2APIAdminRedeemCode(raw))
	}
	data := dataRecord(payload)
	page := intFromRecord(data, []string{"page"}, fallback.Page)
	pageSize := intFromRecord(data, []string{"page_size", "pageSize"}, fallback.PageSize)
	total, totalKnown := intFromRecordOK(data, []string{"total", "count"})
	pages, pagesKnown := intFromRecordOK(data, []string{"pages", "total_pages", "totalPages"})
	if page < 1 {
		page = fallback.Page
	}
	if pageSize < 1 {
		pageSize = fallback.PageSize
	}
	if pages < 1 && pageSize > 0 && totalKnown {
		pages = int(math.Ceil(float64(total) / float64(pageSize)))
	}
	return Sub2APIAdminRedeemCodesPage{Items: items, Total: total, Page: page, PageSize: pageSize, Pages: pages, TotalKnown: totalKnown, PagesKnown: pagesKnown || (totalKnown && pages > 0)}
}

func parseSub2APIAdminRedeemCode(value any) Sub2APIAdminRedeemCode {
	item := Sub2APIAdminRedeemCode{
		ID:     firstStringy(value, []string{"id"}),
		Type:   firstStringy(value, []string{"type"}),
		Status: firstStringy(value, []string{"status"}),
		UsedBy: firstStringy(value, []string{"used_by", "usedBy"}),
		User:   parseSub2APIAdminUser(firstAny(value, []string{"user"})),
		UsedAt: parseFlexibleTime(firstAny(value, []string{"used_at", "usedAt"})),
	}
	if amount := firstNumber(value, []string{"value"}); amount != nil {
		item.Value = *amount
	}
	return item
}

func sanitizeSub2APIAdminUsersValues(query Sub2APIAdminUsersQuery) url.Values {
	query = normalizeSub2APIAdminUsersQuery(query)
	values := url.Values{}
	values.Set("page", strconv.Itoa(query.Page))
	values.Set("page_size", strconv.Itoa(query.PageSize))
	values.Set("sort_by", query.SortBy)
	values.Set("sort_order", query.SortOrder)
	values.Set("include_subscriptions", "true")
	if query.IncludeSubscriptions != nil {
		values.Set("include_subscriptions", strconv.FormatBool(*query.IncludeSubscriptions))
	}
	if query.Status != "" {
		values.Set("status", query.Status)
	}
	if query.Role != "" {
		values.Set("role", query.Role)
	}
	if query.Search != "" {
		values.Set("search", query.Search)
	}
	if query.Timezone != "" {
		values.Set("timezone", query.Timezone)
	}
	return values
}

// normalizeSub2APIAdminUsersQuery creates the exact query contract used both
// for the outbound request and for pagination fallbacks when upstream omits
// metadata. Keeping one normalized value prevents response metadata from
// disagreeing with the page and page_size that were actually requested.
func normalizeSub2APIAdminUsersQuery(query Sub2APIAdminUsersQuery) Sub2APIAdminUsersQuery {
	if query.Page < 1 {
		query.Page = 1
	}
	if query.PageSize < 1 {
		query.PageSize = 20
	}
	if query.PageSize > 100 {
		query.PageSize = 100
	}
	query.Status = strings.TrimSpace(query.Status)
	query.Role = strings.TrimSpace(query.Role)
	query.Search = normalizeSub2APIAdminUsersSearch(query.Search)
	query.SortBy = strings.TrimSpace(query.SortBy)
	if _, ok := sub2APIAdminUsersSortKeys[query.SortBy]; !ok {
		query.SortBy = "created_at"
	}
	query.SortOrder = strings.ToLower(strings.TrimSpace(query.SortOrder))
	if query.SortOrder != "asc" {
		query.SortOrder = "desc"
	}
	query.Timezone = strings.TrimSpace(query.Timezone)
	return query
}

func normalizeSub2APIAdminUsersSearch(value string) string {
	trimmed := strings.TrimSpace(value)
	runes := []rune(trimmed)
	if len(runes) > 100 {
		return string(runes[:100])
	}
	return trimmed
}

func parseSub2APIAdminUsersPage(payload any, fallback Sub2APIAdminUsersQuery) Sub2APIAdminUsersPage {
	itemsRaw := dataArray(payload)
	items := make([]Sub2APIAdminUser, 0, len(itemsRaw))
	for _, raw := range itemsRaw {
		item := parseSub2APIAdminUser(raw)
		if item.ID != "" {
			items = append(items, item)
		}
	}
	data := dataRecord(payload)
	page := intFromRecord(data, []string{"page"}, fallback.Page)
	pageSize := intFromRecord(data, []string{"page_size", "pageSize"}, fallback.PageSize)
	total, totalKnown := intFromRecordOK(data, []string{"total", "count"})
	if !totalKnown {
		total = len(items)
	}
	pages, pagesKnown := intFromRecordOK(data, []string{"pages", "total_pages", "totalPages"})
	if page < 1 {
		page = 1
	}
	if pageSize < 1 {
		pageSize = len(items)
		if pageSize < 1 {
			pageSize = 20
		}
	}
	if pages < 1 && pageSize > 0 && totalKnown {
		pages = int(math.Ceil(float64(total) / float64(pageSize)))
	}
	return Sub2APIAdminUsersPage{Items: items, Total: total, Page: page, PageSize: pageSize, Pages: pages, TotalKnown: totalKnown, PagesKnown: pagesKnown || (totalKnown && pages > 0)}
}

func intFromRecord(record map[string]any, keys []string, fallback int) int {
	if value, ok := intFromRecordOK(record, keys); ok {
		return value
	}
	return fallback
}

func intFromRecordOK(record map[string]any, keys []string) (int, bool) {
	if number := firstNumber(record, keys); number != nil {
		return int(*number), true
	}
	return 0, false
}

// FetchSub2APIAdminUser 通过 GET /api/v1/admin/users/:id 查询指定 Sub2API 用户的只读资料，
// 仅用于工单模块"Sub2API 用户资料"弹窗展示，绝不写入/修改 Sub2API 数据。调用方必须传入
// 当前 TransitHub workspace 的 admin session（已经过 RequireSession 刷新并校验过 admin 身份），
// 不能使用 iframe 用户自己的 token 查询别的用户的资料。
func (s *PlatformService) FetchSub2APIAdminUser(session Session, userID string) (Sub2APIAdminUser, error) {
	if session.Platform != PlatformSub2API || !session.IsAuthenticated() {
		return Sub2APIAdminUser{}, newRequestError(ErrorAuth, PlatformSub2API)
	}
	trimmedID := strings.TrimSpace(userID)
	if trimmedID == "" {
		return Sub2APIAdminUser{}, newRequestError(ErrorInvalidResponse, PlatformSub2API)
	}
	requestURL := session.BaseURL + "/api/v1/admin/users/" + url.PathEscape(trimmedID)
	response, err := s.httpClient.requestJSON(requestURL, adminAuthOptions(session))
	if err != nil {
		return Sub2APIAdminUser{}, err
	}
	return parseSub2APIAdminUser(dataRecord(response.Payload)), nil
}

// FetchSub2APIAdminUserBalanceHistory 通过 GET /api/v1/admin/users/:id/balance-history 查询
// 指定 Sub2API 用户的余额/充值历史。page/pageSize 非法时分别回退到 1/20；codeType 为空时不带
// type 查询参数。
func (s *PlatformService) FetchSub2APIAdminUserBalanceHistory(session Session, userID string, page int, pageSize int, codeType string) (Sub2APIUserBalanceHistory, error) {
	if session.Platform != PlatformSub2API || !session.IsAuthenticated() {
		return Sub2APIUserBalanceHistory{}, newRequestError(ErrorAuth, PlatformSub2API)
	}
	trimmedID := strings.TrimSpace(userID)
	if trimmedID == "" {
		return Sub2APIUserBalanceHistory{}, newRequestError(ErrorInvalidResponse, PlatformSub2API)
	}
	if page < 1 {
		page = 1
	}
	if pageSize < 1 {
		pageSize = 20
	}
	requestURL := session.BaseURL + "/api/v1/admin/users/" + url.PathEscape(trimmedID) +
		"/balance-history?page=" + strconvInt(int64(page)) + "&page_size=" + strconvInt(int64(pageSize))
	if trimmedType := strings.TrimSpace(codeType); trimmedType != "" {
		requestURL += "&type=" + url.QueryEscape(trimmedType)
	}
	response, err := s.httpClient.requestJSON(requestURL, adminAuthOptions(session))
	if err != nil {
		return Sub2APIUserBalanceHistory{}, err
	}
	history := Sub2APIUserBalanceHistory{
		TotalRecharged: firstNumber(dataRecord(response.Payload), []string{"total_recharged", "totalRecharged"}),
	}
	if total, ok := paginationTotal(response.Payload); ok {
		history.Total = total
	}
	for _, item := range dataArray(response.Payload) {
		history.Items = append(history.Items, parseSub2APIBalanceHistoryItem(item))
	}
	return history, nil
}

// parseSub2APIAdminUser 从 GET /api/v1/admin/users/:id 的响应记录中解析只读字段，兼容
// snake_case / camelCase；字段缺失或类型不匹配时保持零值，由调用方按需要降级展示。
func parseSub2APIAdminUser(value any) Sub2APIAdminUser {
	user := Sub2APIAdminUser{ID: firstStringy(value, sub2APIUserIDKeys)}
	if notes := firstString(value, []string{"notes"}); notes != nil {
		user.Notes = *notes
	}
	if email := firstString(value, []string{"email"}); email != nil {
		user.Email = *email
	}
	if username := firstString(value, []string{"username"}); username != nil {
		user.Username = *username
	}
	if role := firstString(value, []string{"role"}); role != nil {
		user.Role = *role
	}
	user.Status = firstStringy(value, []string{"status"})
	user.Balance = firstNumber(value, []string{"balance"})
	user.FrozenBalance = firstNumber(value, []string{"frozen_balance", "frozenBalance"})
	if concurrency := firstNumber(value, []string{"concurrency"}); concurrency != nil {
		v := int(*concurrency)
		user.Concurrency = &v
	}
	if rpmLimit := firstNumber(value, []string{"rpm_limit", "rpmLimit"}); rpmLimit != nil {
		v := int(*rpmLimit)
		user.RPMLimit = &v
	}
	user.CreatedAt = parseFlexibleTime(firstAny(value, sub2APIUserCreatedAtKeys))
	user.LastUsedAt = parseFlexibleTime(firstAny(value, sub2APIUserLastUsedAtKeys))
	return user
}

// parseSub2APIBalanceHistoryItem 解析余额/充值历史单条记录，兼容 snake_case / camelCase。
func parseSub2APIBalanceHistoryItem(value any) Sub2APIBalanceHistoryItem {
	item := Sub2APIBalanceHistoryItem{ID: firstStringy(value, []string{"id"})}
	item.Type = firstStringy(value, []string{"type", "code_type", "codeType"})
	item.Amount = firstNumber(value, []string{"amount", "balance", "value"})
	if note := firstString(value, []string{"notes", "note", "remark"}); note != nil {
		item.Note = *note
	}
	item.CreatedAt = parseFlexibleTime(firstAny(value, sub2APIBalanceHistoryTimeKeys))
	return item
}

// FetchCostForDate 查询上游站点指定新加坡业务日期的原始成本（未乘 rechargeRate）。
// date 格式 "2006-01-02"，由调用方传入；内部禁止调用 time.Now() 推导业务日期。
// sub2api 主路径：账号级汇总接口；回退路径：逐 key 求和（结果标 key_sum_best_effort）。
// new-api 路径：/api/log/self/stat，使用 businessDayUnixBounds(date)。
func (s *PlatformService) FetchCostForDate(session Session, date string) (rawCost float64, meta CostFetchMeta, err error) {
	return s.fetchCostForDateForSite("", session, date)
}

func (s *PlatformService) fetchNewAPICostForDate(session Session, date string) (float64, CostFetchMeta, error) {
	meta := CostFetchMeta{Source: "account_level", ObservedAt: time.Now()}
	startTS, endTS, err := businessDayUnixBounds(date)
	if err != nil {
		return 0, meta, err
	}
	statURL := session.BaseURL + "/api/log/self/stat?type=2&start_timestamp=" + strconvInt(startTS) + "&end_timestamp=" + strconvInt(endTS)
	response, err := s.httpClient.requestJSON(statURL, newAPIAuthOptions(session))
	if err != nil {
		return 0, meta, err
	}
	qpu := session.QuotaPerUnit
	cost := quotaToUSDValueWithUnit(firstNumber(dataRecord(response.Payload), []string{"quota"}), qpu)
	return cost, meta, nil
}

func (s *PlatformService) fetchSub2APICostForDate(siteID string, session Session, date string) (float64, CostFetchMeta, error) {
	meta := CostFetchMeta{Source: "account_level", ObservedAt: time.Now()}
	authOpts := adminAuthOptions(session)
	statsURL := session.BaseURL + "/api/v1/usage/stats?start_date=" + url.QueryEscape(date) + "&end_date=" + url.QueryEscape(date) + "&timezone=Asia%2FSingapore"
	response, err := s.requestUsageJSONOnce(siteID, statsURL, authOpts)
	if err != nil {
		log.Printf("sub2api FetchCostForDate: account-level failed date=%s base_url=%s err=%v", date, safeHost(session.BaseURL), err)
	}
	var requestErr *RequestError
	if errors.As(err, &requestErr) && requestErr.StatusCode == http.StatusTooManyRequests {
		return 0, meta, err
	}
	if err == nil {
		// 用 *float64：nil 表示字段不存在（字段缺失不等于零成本），触发逐 key 回退。
		costPtr := sub2APIUsageStatsCostPtr(dataRecord(response.Payload))
		if costPtr != nil {
			return *costPtr, meta, nil
		}
	}
	meta.Source = "key_sum_best_effort"
	if s.isCostFallbackUnsupported(siteID) {
		return 0, meta, errors.New(ErrorRequest)
	}
	if err == nil {
		log.Printf("sub2api FetchCostForDate: account-level response missing cost field date=%s base_url=%s, falling back to key sum", date, safeHost(session.BaseURL))
	}
	cost, keyCount, keyErr := s.fetchSub2APIKeysCostForDate(session, date)
	if keyErr != nil {
		s.rememberCostFallbackUnsupported(siteID, session.BaseURL, keyErr)
		return 0, meta, errors.New(ErrorRequest)
	}
	meta.KeyCount = keyCount
	return cost, meta, nil
}

// fetchSub2APIKeysCostForDate 通过逐 key 汇总方式查询指定日期成本（回退路径）。
// 返回 (total, keyCount, err)：单个 key 失败不丢弃已成功结果，以 best_effort 方式汇总。
// 仅当所有 key 均失败时才返回 err。
func (s *PlatformService) fetchSub2APIKeysCostForDate(session Session, date string) (float64, int, error) {
	authOptions := adminAuthOptions(session)
	pageSize := 100
	page := 1
	type sub2APIKeyRecord struct {
		groupID   string
		id        string
		name      string
		groupName string
	}
	var records []sub2APIKeyRecord
	var keyListErr error
	for {
		keysURL := session.BaseURL + "/api/v1/admin/keys?page=" + strconv.Itoa(page) + "&page_size=" + strconv.Itoa(pageSize)
		response, err := s.httpClient.requestJSON(keysURL, authOptions)
		if err != nil {
			if len(records) == 0 {
				// 第一页就失败，无任何记录可用，应向上传播错误而非返回零成本。
				keyListErr = err
			}
			break
		}
		items := dataArray(response.Payload)
		if len(items) == 0 {
			break
		}
		for _, item := range items {
			record, ok := item.(map[string]any)
			if !ok {
				continue
			}
			id := groupID2(record)
			if id == "" {
				continue
			}
			records = append(records, sub2APIKeyRecord{
				id:        id,
				name:      safeString(record, "name"),
				groupName: sub2APIKeyGroupName(record), groupID: sub2APIKeyGroupID(record),
			})
		}
		total, hasTotal := paginationTotal(response.Payload)
		if hasTotal && page*pageSize >= total {
			break
		}
		if !hasTotal && len(items) < pageSize {
			break
		}
		page++
	}
	if keyListErr != nil {
		return 0, 0, keyListErr
	}
	if len(records) == 0 {
		return 0, 0, nil
	}

	const maxKeyConcurrency = 4
	sem := make(chan struct{}, maxKeyConcurrency)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var totalCost float64
	var successCount, failCount int

	for _, record := range records {
		wg.Add(1)
		sem <- struct{}{}
		go func(record sub2APIKeyRecord) {
			defer wg.Done()
			defer func() { <-sem }()
			statsURL := session.BaseURL + "/api/v1/usage/stats?start_date=" + url.QueryEscape(date) + "&end_date=" + url.QueryEscape(date) + "&api_key_id=" + record.id + "&timezone=Asia%2FSingapore"
			response, err := s.httpClient.requestJSON(statsURL, authOptions)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				failCount++
				return
			}
			cost := sub2APIUsageStatsCost(dataRecord(response.Payload))
			if cost > 0 {
				totalCost += cost
			}
			successCount++
		}(record)
	}
	wg.Wait()

	// 只有所有 key 均失败时才返回 error；部分失败按 best_effort 汇总已成功结果。
	if successCount == 0 && failCount > 0 {
		return 0, 0, errors.New(ErrorRequest)
	}
	return totalCost, successCount, nil
}
