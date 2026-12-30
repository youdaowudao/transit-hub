package upstream

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// AIReadContext restricts the existing group/account reads and price reads to
// the configured origin and fixed GET endpoints. The caller supplies the same
// authorization check and shared concurrency gate for every outgoing request.
type aiReadContextKey struct{}
type aiReadScope struct {
	diagnostic         bool
	diagnosticCursor   string
	base               *url.URL
	paths              map[string]bool
	allowed            func(context.Context) bool
	slots              *AIReadSlots
	main               bool
	held               bool
	allowRefresh       bool
	stationDiagnostics bool
	mainQuery          bool
	billingRead        bool
}

// AIReadSlots shares the four HTTP request slots across all workspaces.
// Upstream reads may occupy at most three, leaving one for the main site.
type AIReadSlots struct {
	total    chan struct{}
	upstream chan struct{}
}

func NewAIReadSlots() *AIReadSlots {
	return &AIReadSlots{total: make(chan struct{}, 4), upstream: make(chan struct{}, 3)}
}

func (s *AIReadSlots) acquire(ctx context.Context, main bool) (func(), error) {
	if s == nil {
		return nil, errors.New("缺少 AI 读取资源控制")
	}
	if !main {
		select {
		case s.upstream <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	select {
	case s.total <- struct{}{}:
		return func() {
			<-s.total
			if !main {
				<-s.upstream
			}
		}, nil
	case <-ctx.Done():
		if !main {
			<-s.upstream
		}
		return nil, ctx.Err()
	}
}

func WithAIRead(ctx context.Context, baseURL string, main bool, allowed func(context.Context) bool, slots *AIReadSlots) (context.Context, error) {
	base, err := url.Parse(strings.TrimRight(baseURL, "/"))
	if err != nil || base.User != nil || base.Host == "" || (base.Scheme != "https" && base.Scheme != "http") || base.RawQuery != "" || base.Fragment != "" || base.RawPath != "" {
		return ctx, errors.New("站点地址无效，请在站点设置中检查 API 地址")
	}
	paths := map[string]bool{}
	if main {
		paths["/api/v1/admin/groups"] = true
		paths["/api/v1/admin/accounts"] = true
	} else {
		for _, path := range []string{"/api/pricing", "/api/user/self/groups", "/api/status", "/api/v1/model-plaza", "/api/v1/groups/available", "/api/v1/groups/rates", "/api/v1/channels/available", "/api/v1/usage", "/api/log/self"} {
			paths[path] = true
		}
	}
	return context.WithValue(ctx, aiReadContextKey{}, aiReadScope{base: base, paths: paths, allowed: allowed, slots: slots, main: main}), nil
}

// aiReadFailure contains only fixed diagnostic text from the restricted reader.
type aiReadFailure struct {
	status     string
	message    string
	httpStatus int
}

func (e *aiReadFailure) Error() string        { return e.message }
func (e *aiReadFailure) AIReadStatus() string { return e.status }

func (c *HTTPClient) restrictedRead(ctx context.Context, req *http.Request, scope aiReadScope) (jsonResponse, error) {
	path := strings.TrimPrefix(req.URL.Path, scope.base.Path)
	readAllowed := req.Method == http.MethodGet && req.Body == nil && path != "/api/v1/auth/refresh"
	refreshAllowed := scope.allowRefresh && req.Method == http.MethodPost && path == "/api/v1/auth/refresh" && req.Body != nil && req.URL.RawQuery == ""
	routeAllowed := scope.paths[path] && (readAllowed || refreshAllowed)
	if scope.mainQuery {
		routeAllowed = (readAllowed && mainReadGETPath(path) && mainReadQueryAllowed(path, req.URL.Query())) || (req.Method == http.MethodPost && req.Body != nil && req.URL.RawQuery == "" && mainBatchField(path) != "")
	}
	if (path == RequestDiagnosticPath) != scope.diagnostic {
		routeAllowed = false
	}
	if !routeAllowed || req.URL.Scheme != scope.base.Scheme || req.URL.Host != scope.base.Host || req.URL.User != nil || req.URL.RawPath != "" || req.URL.Path != scope.base.Path+path {
		return jsonResponse{}, &aiReadFailure{status: "not_supported", message: "请求地址超出已授权的只读接口范围"}
	}
	if !scope.held {
		release, err := scope.slots.acquire(ctx, scope.main)
		if err != nil {
			return jsonResponse{}, err
		}
		defer release()
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return jsonResponse{}, err
	}
	if !scope.allowed(ctx) {
		return jsonResponse{}, &aiReadFailure{status: "not_authorized", message: "AI 读取许可已关闭或无法确认"}
	}
	if scope.diagnostic {
		req.Header.Set("Cache-Control", "no-store")
		req.Header.Del("X-Request-Diagnostics-Cursor")
		if scope.diagnosticCursor != "" {
			req.Header.Set("X-Request-Diagnostics-Cursor", scope.diagnosticCursor)
		}
	}
	client := *c.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client.Jar = nil
	resp, err := client.Do(req.WithContext(ctx))
	if err != nil {
		if ctx.Err() != nil {
			return jsonResponse{}, ctx.Err()
		}
		if refreshAllowed {
			return jsonResponse{}, &RequestError{MessageKey: ErrorNetwork, MutationOutcome: MutationUncertain}
		}
		return jsonResponse{}, &aiReadFailure{status: "network_error", message: "连接上游失败，请检查站点地址、网络和证书后重试"}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		messageKey := ErrorRequest
		if scope.allowRefresh && req.Method == http.MethodPost && path == "/api/v1/auth/refresh" && resp.StatusCode == http.StatusUnauthorized {
			messageKey = ErrorAuth
		}
		failure := &RequestError{StatusCode: resp.StatusCode, MessageKey: messageKey}
		if scope.mainQuery && path == "/api/v1/admin/usage/cache-hit-rate" && req.URL.Query().Get("dimension") == "account_group" {
			failure = newRequestErrorWithStatus(ErrorRequest, PlatformSub2API, resp.StatusCode)
			raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
			if readErr == nil {
				var body map[string]any
				if json.Unmarshal(raw, &body) == nil {
					if message, ok := responseMessage(body); ok {
						failure.UpstreamMessage = SafeAIDiagnosticText(message)
					}
				}
			}
			return jsonResponse{}, failure
		}
		if scope.stationDiagnostics && readAllowed {
			readStationFailureMetadata(resp, failure, path == "/api/v1/usage/stats" || scope.billingRead)
		}
		return jsonResponse{}, failure
	}
	limit := int64(8 << 20)
	if path == "/api/v1/settings/public" {
		limit = 2 << 20
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		if refreshAllowed {
			return jsonResponse{}, &RequestError{MessageKey: ErrorInvalidResponse, StatusCode: resp.StatusCode, MutationOutcome: MutationUncertain}
		}
		return jsonResponse{}, &aiReadFailure{status: "network_error", message: "读取上游响应失败，请检查网络后重试", httpStatus: resp.StatusCode}
	}
	if int64(len(raw)) > limit {
		if refreshAllowed {
			return jsonResponse{}, &RequestError{MessageKey: ErrorInvalidResponse, StatusCode: resp.StatusCode, MutationOutcome: MutationUncertain}
		}
		message := "上游目录超过 8 MiB，请检查站点返回内容"
		if path == "/api/v1/settings/public" {
			message = "上游公开设置超过 2 MiB，请检查站点返回内容"
		}
		return jsonResponse{}, &aiReadFailure{status: "partial", message: message, httpStatus: resp.StatusCode}
	}
	var payload map[string]any
	var decodeErr error
	if scope.mainQuery || scope.billingRead {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		if scope.mainQuery && mainRawArrayPath(path) {
			var value any
			decodeErr = decoder.Decode(&value)
			switch data := value.(type) {
			case []any:
				payload = map[string]any{"code": json.Number("0"), "data": data}
			case map[string]any:
				payload = data
			default:
				decodeErr = errors.New("invalid array response")
			}
		} else {
			decodeErr = decoder.Decode(&payload)
			if decodeErr == nil && scope.mainQuery && mainRawWhitelistPath(path) {
				if _, wrapped := payload["code"]; !wrapped && payload["success"] != false {
					if _, valid := payload["applicable"].(bool); valid {
						payload = map[string]any{"code": json.Number("0"), "data": payload}
					}
				}
			}
		}
		var extra any
		if decodeErr == nil && decoder.Decode(&extra) != io.EOF {
			decodeErr = errors.New("invalid JSON")
		}
	} else {
		decodeErr = json.Unmarshal(raw, &payload)
	}
	if decodeErr != nil || payload == nil {
		if refreshAllowed {
			return jsonResponse{}, &RequestError{MessageKey: ErrorInvalidResponse, StatusCode: resp.StatusCode, MutationOutcome: MutationUncertain}
		}
		return jsonResponse{}, &aiReadFailure{status: "shape_changed", message: "上游没有返回有效 JSON，请核对接口版本", httpStatus: resp.StatusCode}
	}
	if payload["success"] == false || businessFailureCode(payload["code"]) {
		if scope.mainQuery && path == "/api/v1/admin/usage/cache-hit-rate" && req.URL.Query().Get("dimension") == "account_group" {
			failure := newRequestErrorWithStatus(ErrorRequest, PlatformSub2API, resp.StatusCode)
			if message, ok := responseMessage(payload); ok {
				failure.UpstreamMessage = SafeAIDiagnosticText(message)
			}
			return jsonResponse{}, failure
		}
		if scope.billingRead {
			return jsonResponse{}, billingStatFailure(payload, resp.StatusCode)
		}
		return jsonResponse{}, &aiReadFailure{status: "not_authorized", message: "上游拒绝读取（业务状态失败），请在本站核对登录及读取权限", httpStatus: resp.StatusCode}
	}
	return jsonResponse{Payload: payload, StatusCode: resp.StatusCode, ReceivedAt: time.Now().UTC(), Header: resp.Header, Direct: true}, nil
}

// Preserve only documented rejection identifiers. An error body may contain
// private upstream details, so neither arbitrary fields nor messages escape.
func readStationFailureMetadata(resp *http.Response, failure *RequestError, usageStats bool) {
	mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	switch {
	case mediaType == "application/json" || strings.HasSuffix(mediaType, "+json"):
		failure.RemoteResponseType = "json"
	case mediaType == "text/html":
		failure.RemoteResponseType = "html"
	default:
		failure.RemoteResponseType = "other"
	}
	failure.RemoteChallenge = strings.EqualFold(strings.TrimSpace(resp.Header.Get("cf-mitigated")), "challenge")
	const limit = 8 << 10
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(raw) > limit {
		return
	}
	var body struct {
		Reason  json.RawMessage `json:"reason"`
		Code    json.RawMessage `json:"code"`
		Message json.RawMessage `json:"message"`
	}
	if json.Unmarshal(raw, &body) != nil {
		return
	}
	failure.RemoteResponseType = "json"
	var reason, code, message string
	_ = json.Unmarshal(body.Reason, &reason)
	_ = json.Unmarshal(body.Code, &code)
	_ = json.Unmarshal(body.Message, &message)
	if usageStats {
		if resp.StatusCode == http.StatusForbidden && message == "Error requests view is disabled" {
			failure.RemoteReason = "USER_ERROR_VIEW_DISABLED"
			return
		}
		// These are fixed SUB ordinary-user usage filters' rejection
		// reasons, not arbitrary upstream error messages.
		if resp.StatusCode == http.StatusNotFound &&
			(reason == "API_KEY_NOT_FOUND" || code == "API_KEY_NOT_FOUND" || message == "api key not found") {
			failure.RemoteReason = "API_KEY_NOT_FOUND"
			return
		}
		if resp.StatusCode == http.StatusForbidden && message == "Not authorized to access this API key's usage records" {
			failure.RemoteReason = "API_KEY_USAGE_FORBIDDEN"
			return
		}
	}
	for _, value := range []string{reason, code} {
		if knownStationRemoteReason(value) {
			failure.RemoteReason = value
			return
		}
	}
	if message == "Backend mode is active. User self-service is disabled." {
		failure.RemoteReason = "BACKEND_MODE_ACTIVE"
	}
}

func knownStationRemoteReason(value string) bool {
	switch value {
	case "CHANNEL_MONITOR_DISABLED", "CHANNEL_MONITOR_MODE_MISMATCH", "GLOBAL_ACCESS_IP_BLOCKED",
		"FORBIDDEN", "RATE_LIMITED", "UNAUTHORIZED", "TOKEN_EXPIRED", "INVALID_TOKEN",
		"USER_NOT_FOUND", "USER_INACTIVE", "TOKEN_REVOKED", "SESSION_BINDING_MISMATCH", "BACKEND_MODE_ACTIVE":
		return true
	}
	return false
}

// AIReadGET is used only with the restricted context. It must never use an
// admin key against ordinary user endpoints or refresh a stored session.
func (s *PlatformService) AIReadGET(ctx context.Context, site *Site, path string, query url.Values, user bool) (map[string]any, error) {
	if _, ok := ctx.Value(aiReadContextKey{}).(aiReadScope); !ok {
		return nil, errors.New("缺少限定读取范围")
	}
	options := requestOptions{}
	if user {
		scope := ctx.Value(aiReadContextKey{}).(aiReadScope)
		if scope.base.Scheme != "https" {
			return nil, errors.New("普通用户读取需要 HTTPS 地址")
		}
		if !AIReadUserSession(site) {
			return nil, errors.New("本站无可用普通用户登录，请在上游站点编辑中重新登录")
		}
		if site.Platform == PlatformNewAPI {
			options = newAPIAuthOptions(*site.Session)
		} else {
			options = sub2APIUserAuthOptions(*site.Session)
		}
	}
	endpoint := strings.TrimRight(site.BaseURL, "/") + path
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}
	response, err := s.httpClient.requestJSONWithContext(ctx, endpoint, options)
	if err != nil {
		return nil, err
	}
	result, ok := response.Payload.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("上游响应形态未确认")
	}
	return result, nil
}

func AIReadUserSession(site *Site) bool {
	if site == nil || site.Session == nil || SiteReadAuthError(site) != nil {
		return false
	}
	session := site.Session
	if session.BaseURL != site.BaseURL || session.Platform != site.Platform || !session.IsAuthenticated() {
		return false
	}
	if session.ExpiresAt != nil && *session.ExpiresAt <= time.Now().UnixMilli() {
		return false
	}
	switch site.Platform {
	case PlatformNewAPI:
		return session.AuthMode != AuthModeToken
	case PlatformSub2API:
		return session.AccessToken != ""
	default:
		return false
	}
}

// AIReadCanUseUserSession includes renewable ordinary-user sessions for lazy price reads.
func AIReadCanUseUserSession(site *Site) bool {
	if AIReadUserSession(site) {
		return true
	}
	return site != nil && site.IsEnabled() && SiteReadAuthError(site) == nil && site.Platform == PlatformSub2API &&
		site.Session != nil && site.Session.Platform == site.Platform && site.Session.BaseURL == site.BaseURL && site.Session.RefreshToken != ""
}

type aiReadBatchRefreshKey struct{}
type aiReadBatchRefresh struct {
	mu       sync.Mutex
	failures map[string]*aiReadFailure
}

// WithAIReadBatch keeps only safe failure outcomes for this request. A later
// view in the same batch must not repeat an uncertain refresh POST.
func WithAIReadBatch(ctx context.Context) context.Context {
	return context.WithValue(ctx, aiReadBatchRefreshKey{}, &aiReadBatchRefresh{failures: map[string]*aiReadFailure{}})
}

// PrepareAIReadSession completes a dispatched token rotation even if the AI
// disconnects. Waiting for an HTTP slot does not register a rotation flight.
func (s *Service) PrepareAIReadSession(ctx context.Context, site *Site, allowed func(context.Context) bool, slots *AIReadSlots) (*Site, error) {
	if site == nil || !site.IsEnabled() || SiteReadAuthError(site) != nil {
		return nil, errors.New("本站已停用或登录不可用")
	}
	batch, _ := ctx.Value(aiReadBatchRefreshKey{}).(*aiReadBatchRefresh)
	if batch != nil {
		batch.mu.Lock()
		failure := batch.failures[site.ID]
		batch.mu.Unlock()
		if failure != nil {
			return nil, failure
		}
	}
	rememberFailure := func(err error) error {
		if batch != nil {
			var diagnostic StationPerformance
			stationPerformanceFailure(&diagnostic, err)
			batch.mu.Lock()
			batch.failures[site.ID] = &aiReadFailure{status: diagnostic.Status, message: diagnostic.Reason, httpStatus: diagnostic.HTTPStatus}
			batch.mu.Unlock()
		}
		return err
	}
	window := time.Duration(refreshSkewMS) * time.Millisecond
	if site.Platform != PlatformSub2API || site.Session == nil || site.Session.BaseURL != site.BaseURL ||
		site.Session.Platform != site.Platform || !s.platformService.sessionNeedsRefresh(*site.Session, window, true) {
		return site, nil
	}
	configured, err := WithAIRead(ctx, site.BaseURL, false, allowed, slots)
	if err != nil {
		return nil, err
	}
	scope := configured.Value(aiReadContextKey{}).(aiReadScope)
	if scope.base.Scheme != "https" {
		return nil, errors.New("本站 API 地址需要使用 HTTPS 才能续期")
	}
	release, err := slots.acquire(ctx, false)
	if err != nil {
		return nil, err
	}
	defer release()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !allowed(ctx) {
		return nil, &aiReadFailure{status: "not_authorized", message: "AI 读取许可已关闭或无法确认"}
	}
	scope.paths = map[string]bool{"/api/v1/auth/refresh": true}
	scope.allowRefresh, scope.held, scope.stationDiagnostics = true, true, true
	refreshCtx, cancel := context.WithTimeout(context.WithoutCancel(configured), 15*time.Second)
	defer cancel()
	refreshCtx = context.WithValue(refreshCtx, aiReadContextKey{}, scope)
	prepared, err := s.prepareSiteReadSession(refreshCtx, *site, window, true)
	if err != nil {
		// A background sync may have rotated the same session while this read
		// was waiting for a slot. Reuse the saved session, never retry rotation.
		current, readErr := s.GetAIReadSite(refreshCtx, site.UserID, site.AdminAccountID, site.ID)
		if readErr == nil && current != nil && current.BaseURL == site.BaseURL && current.Platform == site.Platform &&
			current.IsEnabled() && AIReadUserSession(current) && !s.platformService.sessionNeedsRefresh(*current.Session, window, true) {
			return current, ctx.Err()
		}
		var remote *RequestError
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) ||
			errors.As(err, &remote) && (remote.MutationOutcome == MutationUncertain || remote.Stage == "refresh" && (remote.Reason == ErrorLoginIncomplete || remote.StatusCode >= 500)) {
			return nil, rememberFailure(&aiReadFailure{status: "partial", message: "本站登录续期结果未确认，请核对保存的登录状态后再查询"})
		}
		return nil, rememberFailure(err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	copy := *site
	copy.Session = &prepared.Session
	return &copy, nil
}

func AIReadGroupRate(name string, userRate, pricingRate *float64) *float64 {
	return selectNewAPIGroupRate(name, userRate, pricingRate)
}

func AIReadAccountingAmount(amount *float64, rate float64) *float64 {
	return convertedGroupCost(amount, rate)
}

// GetAIReadSite uses the existing site's runtime cache while holding the
// publication lock. Only a site belonging to the authorized workspace may be
// used as a stored user-session source.
func (s *Service) GetAIReadSite(ctx context.Context, user, workspace, id string) (*Site, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, deleted := s.deletedSites[id]; deleted {
		return nil, nil
	}
	site, err := s.readCurrentSite(ctx, id)
	if err != nil || site == nil {
		return nil, err
	}
	if site.UserID != user || site.AdminAccountID != workspace {
		return nil, nil
	}
	return site, nil
}
