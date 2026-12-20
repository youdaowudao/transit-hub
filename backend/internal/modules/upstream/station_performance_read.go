package upstream

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// StationPerformanceTarget comes from the authorized workspace's resolved
// binding, not from a caller-provided origin or a free-form path.
type StationPerformanceTarget struct {
	SiteID, GroupID, GroupName, Platform, Model, Range string
	ExpectedBaseURL                                    string
	ExpectedSitePlatform                               Platform
	IncludeErrorBreakdown                              bool
}

func stationPerformanceResult(target StationPerformanceTarget) StationPerformance {
	return StationPerformance{
		SiteID: target.SiteID, UpstreamGroupID: target.GroupID, GroupName: target.GroupName,
		Platform: target.Platform, Model: target.Model, Source: "station_reported",
		Scope: "group_model", ObservedAt: time.Now().UTC(), Window: map[string]any{"requestedRange": target.Range},
		Metrics: map[string]StationMetric{}, Series: []StationPerformancePoint{}, Status: "partial",
	}
}

// Upstream failure text must never reach an AI response or log.
func stationPerformanceFailure(out *StationPerformance, err error) {
	out.Retryable = true
	out.HTTPStatus = 0
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		out.Status, out.Reason = "network_error", "读取时间已到，请减少站点或模型数量后重试"
		return
	}
	var restricted *aiReadFailure
	if errors.As(err, &restricted) {
		out.Status, out.Reason, out.HTTPStatus = restricted.status, restricted.message, restricted.httpStatus
		out.Retryable = restricted.status != "not_authorized"
		return
	}
	var response *RequestError
	if errors.As(err, &response) {
		out.HTTPStatus = response.StatusCode
		if response.Stage == "refresh" && response.Reason == ErrorRefreshTokenRejected {
			out.Status, out.Reason, out.Retryable = "not_authorized", "站方拒绝原登录续期，需要在本站重新登录", false
			return
		}
		switch response.StatusCode {
		case 401, 403:
			out.Status, out.Reason, out.Retryable = "not_authorized", "站方未接受当前登录或读取权限，请核对本站登录", false
			return
		case 404:
			out.Status, out.Reason = "not_supported", "站方没有返回该统计接口，请核对站点版本"
			return
		case 429:
			out.Status, out.Reason = "network_error", "站方限制查询频率，请稍后重试"
			return
		default:
			if response.StatusCode >= 300 && response.StatusCode < 400 {
				out.Status, out.Reason = "not_supported", "站方要求跳转，请核对本站配置地址"
				return
			}
			if response.StatusCode >= 500 {
				out.Status, out.Reason = "network_error", "站方服务返回错误，请稍后重试或查看本站服务状态"
				return
			}
		}
	}
	out.Status, out.Reason = "partial", "站方统计读取未成功，请核对站点登录、网络和接口"
}

func withAIStationRead(ctx context.Context, site *Site, allowed func(context.Context) bool, slots chan struct{}) (context.Context, error) {
	ctx, err := WithAIRead(ctx, site.BaseURL, false, allowed, slots)
	if err != nil {
		return ctx, err
	}
	scope := ctx.Value(aiReadContextKey{}).(aiReadScope)
	if scope.base.Scheme != "https" {
		return ctx, errors.New("站点需使用HTTPS安全地址后才能读取用户统计")
	}
	// The statistics reader inherits no price or broad account routes.
	scope.paths = map[string]bool{}
	switch site.Platform {
	case PlatformNewAPI:
		scope.paths["/api/perf-metrics"] = true
	case PlatformSub2API:
		scope.paths["/api/v1/settings/public"] = true
		scope.paths["/api/v1/channel-monitor-v2/matrix"] = true
		scope.paths["/api/v1/channel-monitor-v2/errors"] = true
		scope.paths["/api/v1/channel-monitors"] = true
		scope.paths["/api/v1/auth/refresh"] = true
		scope.allowRefresh = true
	default:
		return ctx, errors.New("未知上游平台")
	}
	return context.WithValue(ctx, aiReadContextKey{}, scope), nil
}

// ReadAIStationPerformance uses the original service-managed user session.
// Only the typed performance projection leaves the upstream module.
func (s *Service) ReadAIStationPerformance(ctx context.Context, user, workspace string, target StationPerformanceTarget, allowed func(context.Context) bool, slots chan struct{}) StationPerformance {
	out := stationPerformanceResult(target)
	hours := map[string]string{"90m": "2", "24h": "24", "7d": "168", "30d": "720"}[target.Range]
	if hours == "" || target.Model == "" || !allowed(ctx) {
		out.Status, out.Reason = "not_mapped", "目标分组、模型、时间范围或权限无法确认"
		return out
	}
	site, err := s.GetAIReadSite(ctx, user, workspace, target.SiteID)
	if err != nil || site == nil {
		out.Status, out.Reason = "not_mapped", "当前工作区内的站点不存在或读取失败"
		return out
	}
	if target.ExpectedBaseURL != "" && (site.BaseURL != target.ExpectedBaseURL || site.Platform != target.ExpectedSitePlatform) {
		out.Status, out.Reason = "partial", "站点配置已变化，请重新读取目标"
		return out
	}
	if !site.IsEnabled() {
		out.Status, out.Reason = "disabled", "站点已停用"
		return out
	}
	ctx, err = withAIStationRead(ctx, site, allowed, slots)
	if err != nil {
		out.Status, out.Reason = "not_supported", "站点地址或平台无法确认"
		return out
	}
	userSession := AIReadUserSession(site)
	original := site
	if site.Platform == PlatformSub2API && site.Session != nil && site.Session.Platform == site.Platform && site.Session.BaseURL == site.BaseURL &&
		(site.Session.AccessToken != "" || site.Session.RefreshToken != "") {
		prepared, prepareErr := s.prepareSiteReadSession(ctx, *site, time.Duration(refreshSkewMS)*time.Millisecond, true)
		if prepareErr != nil {
			stationPerformanceFailure(&out, prepareErr)
			return out
		}
		copy := *site
		copy.Session = &prepared.Session
		site = &copy
		userSession = AIReadUserSession(site)
	}
	out.Visibility = "public"
	if userSession {
		out.Visibility = "user"
	}
	if site.Platform == PlatformNewAPI {
		if target.GroupName == "" {
			out.Status, out.Reason = "not_mapped", "站方实际分组名称无法确认"
			return out
		}
		body, err := s.platformService.AIReadGET(ctx, site, "/api/perf-metrics", url.Values{
			"model": {target.Model}, "group": {target.GroupName}, "hours": {hours},
		}, userSession)
		if err != nil {
			stationPerformanceFailure(&out, err)
			return out
		}
		projectNewAPIStationPerformance(&out, body)
	} else {
		if !userSession {
			out.Status, out.Reason = "not_authorized", "本站没有可用普通用户登录，请重新登录"
			return out
		}
		s.readSubStationPerformance(ctx, site, target, &out)
	}
	// A concurrent reconfiguration or logout makes the captured data stale.
	current, currentErr := s.GetAIReadSite(ctx, user, workspace, target.SiteID)
	if currentErr != nil || current == nil || !current.IsEnabled() || current.BaseURL != original.BaseURL || current.Platform != original.Platform ||
		(userSession && (site.Session == nil || s.validateSiteReadResult(ctx, *original, *site.Session) != nil)) {
		out = stationPerformanceResult(target)
		out.Status, out.Reason, out.Retryable = "partial", "查询期间本站登录或配置已变化，请重新查询", true
	}
	out.ObservedAt = time.Now().UTC()
	for i := range out.PlatformResults {
		out.PlatformResults[i].ObservedAt = out.ObservedAt
	}
	return out
}

func (s *Service) readSubStationPerformance(ctx context.Context, site *Site, target StationPerformanceTarget, out *StationPerformance) {
	settings, err := s.platformService.AIReadGET(ctx, site, "/api/v1/settings/public", nil, true)
	if err != nil {
		stationPerformanceFailure(out, err)
		return
	}
	config := stationObject(settings["data"])
	enabled, ok := config["channel_monitor_enabled"].(bool)
	if !ok {
		out.HTTPStatus = 200
		out.Status, out.Reason = "shape_changed", "站方未提供可信的监控启用状态"
		return
	}
	if !enabled {
		out.HTTPStatus = 200
		out.Status, out.Reason = "disabled", "站方没有开启监控"
		return
	}
	switch stationString(config, "channel_monitor_mode") {
	case "v2":
		out.Adapter = "sub_v2"
		groupID, err := strconv.ParseInt(target.GroupID, 10, 64)
		if err != nil || groupID <= 0 || strings.Contains(target.Model, ",") || strings.Contains(target.Platform, ",") {
			out.Status, out.Reason = "not_mapped", "无法确定站方统计所需的实际分组编号、平台或模型"
			return
		}
		query := url.Values{"range": {target.Range}, "model": {target.Model}, "group_id": {strconv.FormatInt(groupID, 10)}}
		if target.Platform != "" {
			query.Set("platform", target.Platform)
		}
		query.Set("group_by", "platform_group_model")
		body, err := s.platformService.AIReadGET(ctx, site, "/api/v1/channel-monitor-v2/matrix", query, true)
		if err != nil {
			stationPerformanceFailure(out, err)
			return
		}
		projectSubV2StationPerformance(out, body)
		if target.IncludeErrorBreakdown && out.Status == "ok" {
			query.Del("group_by")
			if len(out.PlatformResults) == 0 {
				s.readStationErrorBreakdown(ctx, site, query, out)
			} else {
				for index := range out.PlatformResults {
					s.readStationErrorBreakdown(ctx, site, query, &out.PlatformResults[index])
				}
			}
		}
	case "v1":
		out.Adapter = "sub_v1"
		if target.GroupName == "" {
			out.Status, out.Reason = "not_mapped", "站方实际分组名称无法确认"
			return
		}
		quotaVisible, known := config["channel_monitor_show_quota"].(bool)
		if !known || quotaVisible {
			out.Status, out.Reason = "not_supported", "站方未明确关闭配额展示，尚无已确认监控编号"
			return
		}
		list, err := s.platformService.AIReadGET(ctx, site, "/api/v1/channel-monitors", nil, true)
		if err != nil {
			stationPerformanceFailure(out, err)
			return
		}
		if _, valid := stationList(stationObject(list["data"]), "items"); !valid {
			out.Status, out.Reason, out.HTTPStatus = "shape_changed", "站方未返回有效的监控目录数组", 200
			return
		}
		id, row := selectSubV1Monitor(list, target.GroupName, target.Model)
		if id == "" {
			out.Status, out.Reason, out.HTTPStatus = "not_mapped", "站方没有唯一对应当前分组和模型的监控项目", 200
			return
		}
		path := "/api/v1/channel-monitors/" + id + "/status"
		scope := ctx.Value(aiReadContextKey{}).(aiReadScope)
		scope.paths[path] = true
		detail, err := s.platformService.AIReadGET(context.WithValue(ctx, aiReadContextKey{}, scope), site, path, nil, true)
		if err != nil {
			stationPerformanceFailure(out, err)
			return
		}
		projectSubV1StationPerformance(out, detail, row, id)
	default:
		out.Status, out.Reason = "not_supported", "站方监控方式尚未确认"
	}
}

func (s *Service) readStationErrorBreakdown(ctx context.Context, site *Site, query url.Values, out *StationPerformance) {
	query.Set("platform", out.Platform)
	payload, err := s.platformService.AIReadGET(ctx, site, "/api/v1/channel-monitor-v2/errors", query, true)
	if err != nil {
		failure := StationPerformance{}
		stationPerformanceFailure(&failure, err)
		out.ErrorBreakdownReason, out.ErrorBreakdownStatus, out.ErrorBreakdownHTTPStatus = failure.Reason, failure.Status, failure.HTTPStatus
		return
	}
	projectSubV2Errors(out, payload)
}
