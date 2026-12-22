package upstream

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"time"
)

// StationMonitorMatch preserves the old unique monitor detail lookup alongside
// the complete directory. It never identifies or filters the station's data.
type StationMonitorMatch struct {
	GroupName string
	Model     string
}

// StationPerformanceTarget contains only the authorized station and optional
// model/detail selection. The configured origin is never supplied by the AI.
type StationPerformanceTarget struct {
	SiteID, Range        string
	Models               []string
	MonitorMatches       []StationMonitorMatch
	MonitorID            string
	ExpectedBaseURL      string
	ExpectedSitePlatform Platform
	Views                []string
	GroupIDs             []string
	Platforms            []string
}

func StationSiteOrigin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	return (&url.URL{Scheme: u.Scheme, Host: u.Host}).String()
}

func stationPerformanceResult(target StationPerformanceTarget) StationPerformance {
	return StationPerformance{
		SiteID: target.SiteID, Source: "station_reported",
		Scope: "site", ObservedAt: time.Now().UTC(), Window: map[string]any{"requestedRange": target.Range},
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
		if knownStationRemoteReason(response.RemoteReason) {
			out.RemoteReason = response.RemoteReason
		}
		switch response.RemoteResponseType {
		case "json", "html", "other":
			out.ResponseType = response.RemoteResponseType
			challenge := response.RemoteChallenge
			out.Challenge = &challenge
		}
		if response.Stage == "refresh" && response.Reason == ErrorRefreshTokenRejected {
			out.Status, out.Reason, out.Retryable = "not_authorized", "站方拒绝原登录续期，需要在本站重新登录", false
			return
		}
		switch response.StatusCode {
		case 401:
			out.Status, out.Reason, out.Retryable = "not_authorized", "站方拒绝当前登录，请在本站重新登录", false
			return
		case 403:
			out.Status, out.Reason, out.Retryable = "not_authorized", "站方拒绝此统计接口，当前登录是否失效未确认", false
			switch response.RemoteReason {
			case "CHANNEL_MONITOR_DISABLED":
				out.Status, out.Reason = "disabled", "站方统计接口报告监控已关闭"
			case "CHANNEL_MONITOR_MODE_MISMATCH":
				out.Status, out.Reason = "not_supported", "站方统计接口报告监控版本不匹配"
			case "GLOBAL_ACCESS_IP_BLOCKED":
				out.Reason = "站方报告访问来源 IP 被封禁，请联系站点管理员核对"
			case "BACKEND_MODE_ACTIVE":
				out.Reason = "站方后台模式限制普通用户访问此接口"
			}
			if response.RemoteChallenge {
				out.Reason = "站方返回访问防护挑战，请核对本站允许的正常访问方式"
			}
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

func withAIStationRead(ctx context.Context, site *Site, allowed func(context.Context) bool, slots *AIReadSlots) (context.Context, error) {
	ctx, err := WithAIRead(ctx, site.BaseURL, false, allowed, slots)
	if err != nil {
		return ctx, err
	}
	scope := ctx.Value(aiReadContextKey{}).(aiReadScope)
	if scope.base.Scheme != "https" {
		return ctx, errors.New("站点需使用HTTPS安全地址后才能读取用户统计")
	}
	scope.stationDiagnostics = true
	scope.paths = map[string]bool{}
	switch site.Platform {
	case PlatformNewAPI:
		scope.paths["/api/perf-metrics"] = true
		scope.paths["/api/perf-metrics/summary"] = true
	case PlatformSub2API:
		scope.paths["/api/v1/settings/public"] = true
		scope.paths["/api/v1/channel-monitor-v2/snapshot"] = true
		scope.paths["/api/v1/channel-monitor-v2/matrix"] = true
		scope.paths["/api/v1/channel-monitor-v2/models"] = true
		scope.paths["/api/v1/channel-monitor-v2/errors"] = true
		scope.paths["/api/v1/channel-monitor-v3/status"] = true
		scope.paths["/api/v1/channel-monitors"] = true
	default:
		return ctx, errors.New("未知上游平台")
	}
	return context.WithValue(ctx, aiReadContextKey{}, scope), nil
}

// ReadAIStationPerformance reads a station once using its service-managed
// session. Independent station views retain their own successful or failed rows.
func (s *Service) ReadAIStationPerformance(ctx context.Context, user, workspace string, target StationPerformanceTarget, allowed func(context.Context) bool, slots *AIReadSlots) StationPerformance {
	out := stationPerformanceResult(target)
	hours := map[string]string{"90m": "2", "24h": "24", "7d": "168", "30d": "720"}[target.Range]
	if hours == "" || !allowed(ctx) {
		out.Status, out.Reason = "not_mapped", "目标站点、时间范围或权限无法确认"
		return out
	}
	site, err := s.GetAIReadSite(ctx, user, workspace, target.SiteID)
	if err != nil || site == nil {
		out.Status, out.Reason = "not_mapped", "当前工作区内的站点不存在或读取失败"
		return out
	}
	out.SiteOrigin = StationSiteOrigin(site.BaseURL)
	if SafeAIBusinessLabel(site.Name) {
		out.SiteName = site.Name
	}
	if target.ExpectedBaseURL != "" && (site.BaseURL != target.ExpectedBaseURL || site.Platform != target.ExpectedSitePlatform) {
		out.Status, out.Reason = "partial", "站点配置已变化，请重新读取目标"
		return out
	}
	if !site.IsEnabled() {
		out.Status, out.Reason = "disabled", "站点已停用"
		return out
	}
	if err := SiteReadAuthError(site); err != nil {
		out.Status, out.Reason = "not_authorized", "本站上次登录已被拒绝或尚未验证，请在上游站点编辑中重新登录"
		return out
	}
	ctx, err = withAIStationRead(ctx, site, allowed, slots)
	if err != nil {
		out.Status, out.Reason = "not_supported", err.Error()
		return out
	}
	original := site
	site, err = s.PrepareAIReadSession(ctx, site, allowed, slots)
	if err != nil {
		stationPerformanceFailure(&out, err)
		return out
	}
	userSession := AIReadUserSession(site)
	out.Visibility = "public"
	if userSession {
		out.Visibility = "user"
	}
	var rows []StationPerformance
	if site.Platform == PlatformNewAPI {
		if target.MonitorID != "" {
			out.Status, out.Reason = "not_supported", "本站不提供 SUB V1 监控详情"
			return out
		}
		rows = s.readNewStationPerformance(ctx, site, target, out, hours, userSession)
	} else {
		if !userSession {
			out.Status, out.Reason = "not_authorized", "本站没有可用普通用户登录，请重新登录"
			return out
		}
		rows = s.readSubStationPerformance(ctx, site, target, out)
	}
	// A concurrent reconfiguration or logout makes the captured data stale.
	checkCtx := ctx
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		// The outbound budget has expired; permit only the final bounded local
		// state check so earlier successful views can still be returned safely.
		var cancel context.CancelFunc
		checkCtx, cancel = context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
	}
	current, currentErr := s.GetAIReadSite(checkCtx, user, workspace, target.SiteID)
	if currentErr != nil || current == nil || !current.IsEnabled() || current.BaseURL != original.BaseURL || current.Platform != original.Platform ||
		(userSession && (site.Session == nil || s.validateSiteReadResult(checkCtx, *original, *site.Session) != nil)) {
		out.Status, out.Reason, out.Retryable = "partial", "查询期间本站登录或配置已变化，请重新查询", true
		return out
	}
	stationFinish(&out, rows)
	return out
}

func stationParts(out StationPerformance) []StationPerformance {
	if len(out.PlatformResults) != 0 {
		return out.PlatformResults
	}
	return []StationPerformance{out}
}

func (s *Service) stationGET(ctx context.Context, site *Site, out *StationPerformance, path string, query url.Values, user bool) (map[string]any, error) {
	started := time.Now()
	payload, err := s.platformService.AIReadGET(ctx, site, path, query, user)
	elapsed := time.Since(started).Milliseconds()
	out.ElapsedMS, out.ObservedAt = &elapsed, time.Now().UTC()
	if err != nil {
		stationPerformanceFailure(out, err)
	} else {
		out.HTTPStatus = 200
	}
	return payload, err
}

func (s *Service) readNewStationPerformance(ctx context.Context, site *Site, target StationPerformanceTarget, base StationPerformance, hours string, user bool) []StationPerformance {
	var rows []StationPerformance
	if len(target.Platforms) > 0 || len(target.GroupIDs) > 0 && len(target.Models) == 0 {
		base.Status, base.Reason = "not_supported", "NewAPI 性能接口按模型提供分组明细，按平台筛选或无模型的分组汇总暂无已核实接口"
		return []StationPerformance{base}
	}
	if len(target.Models) == 0 {
		part := stationRow(base)
		part.Adapter, part.Step = "newapi_perf", "summary"
		payload, err := s.stationGET(ctx, site, &part, "/api/perf-metrics/summary", url.Values{"hours": {hours}}, user)
		if err == nil {
			projectNewAPISummary(&part, payload)
		}
		if part.Status == "not_supported" || part.Status == "shape_changed" {
			part.Reason += "；请指定模型查询本站可用的模型详情"
		}
		return stationParts(part)
	}
	for _, model := range target.Models {
		part := stationRow(base)
		part.Adapter, part.Step, part.Model, part.Scope = "newapi_perf", "model", model, "model"
		payload, err := s.stationGET(ctx, site, &part, "/api/perf-metrics", url.Values{"model": {model}, "hours": {hours}}, user)
		if err == nil {
			projectNewAPIStationPerformance(&part, payload)
		}
		parts := stationParts(part)
		if len(target.GroupIDs) > 0 && err == nil {
			parts = slices.DeleteFunc(parts, func(row StationPerformance) bool {
				return row.Scope != "group_model" || !slices.Contains(target.GroupIDs, row.GroupName)
			})
			if len(parts) == 0 {
				missing := stationRow(base)
				missing.Model, missing.Status, missing.Reason = model, "no_data", "本站未返回匹配分组的模型统计"
				parts = []StationPerformance{missing}
			}
		}
		rows = append(rows, parts...)
	}
	return rows
}

func stationCanTryAnotherVersion(rows []StationPerformance, unknownMode bool) bool {
	if len(rows) == 0 {
		return false
	}
	for _, row := range rows {
		switch row.Status {
		case "not_supported", "shape_changed":
		case "no_data":
			if !unknownMode {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func (s *Service) readSubStationPerformance(ctx context.Context, site *Site, target StationPerformanceTarget, base StationPerformance) []StationPerformance {
	settings := stationRow(base)
	settings.Step = "settings"
	payload, err := s.stationGET(ctx, site, &settings, "/api/v1/settings/public", nil, true)
	config := stationObject(payload["data"])
	enabled, enabledKnown := config["channel_monitor_enabled"].(bool)
	if enabledKnown && !enabled {
		settings.Status, settings.Reason = "disabled", "站方没有开启监控"
		return []StationPerformance{settings}
	}
	if err != nil && !stationCanTryAnotherVersion([]StationPerformance{settings}, false) {
		return []StationPerformance{settings}
	}
	mode := stationString(config, "channel_monitor_mode")
	quotaVisible, _ := config["channel_monitor_show_quota"].(bool)
	switch mode {
	case "v1":
		return s.readSubV1(ctx, site, target, base, quotaVisible)
	case "v2":
		return s.readSubV2(ctx, site, target, base)
	case "v3":
		return s.readSubV3(ctx, site, target, base)
	}
	var rows []StationPerformance
	for _, version := range []string{"v1", "v2", "v3"} {
		var result []StationPerformance
		switch version {
		case "v1":
			result = s.readSubV1(ctx, site, target, base, quotaVisible)
		case "v2":
			result = s.readSubV2(ctx, site, target, base)
		case "v3":
			result = s.readSubV3(ctx, site, target, base)
		}
		rows = append(rows, result...)
		if target.MonitorID != "" || !stationCanTryAnotherVersion(result, true) {
			break
		}
	}
	return rows
}

func (s *Service) readSubV3(ctx context.Context, site *Site, target StationPerformanceTarget, base StationPerformance) []StationPerformance {
	part := stationRow(base)
	part.Adapter, part.Step, part.Shape = "sub_v3", "status", "status_page"
	if target.MonitorID != "" || len(target.GroupIDs) > 0 || len(target.Platforms) > 0 {
		part.Status, part.Reason = "not_supported", "V3 状态页没有可确认的分组、平台或 V1 监控编号筛选"
		return []StationPerformance{part}
	}
	payload, err := s.stationGET(ctx, site, &part, "/api/v1/channel-monitor-v3/status", nil, true)
	if err != nil {
		return []StationPerformance{part}
	}
	if len(target.Models) > 0 {
		part.Window["selectionNote"] = "V3 原生状态页按站方配置组件呈现，没有模型查询条件；各组件指标反映其整组监控模型"
	}
	return projectSubV3Status(&part, payload)
}

func (s *Service) readSubV2(ctx context.Context, site *Site, target StationPerformanceTarget, base StationPerformance) []StationPerformance {
	if target.MonitorID != "" {
		part := stationRow(base)
		part.Adapter, part.Step = "sub_v2", "monitor"
		part.Status, part.Reason = "not_supported", "V2 不提供 V1 监控编号详情"
		return []StationPerformance{part}
	}
	var rows []StationPerformance
	type step struct {
		path, name, scope string
		project           func(*StationPerformance, map[string]any)
	}
	steps := []step{
		{"/api/v1/channel-monitor-v2/matrix", "platform_group", "platform_group", projectSubV2StationPerformance},
		{"/api/v1/channel-monitor-v2/snapshot", "snapshot", "site", projectSubV2Snapshot},
		{"/api/v1/channel-monitor-v2/matrix", "platform_group_model", "platform_group_model", projectSubV2StationPerformance},
		{"/api/v1/channel-monitor-v2/models", "models", "platform_model", projectSubV2Models},
		{"/api/v1/channel-monitor-v2/matrix", "platform", "platform", projectSubV2StationPerformance},
		{"/api/v1/channel-monitor-v2/matrix", "platform_model", "platform_model", projectSubV2StationPerformance},
	}
	views := target.Views
	if len(views) == 0 {
		if len(target.Models) > 0 {
			views = []string{"group_models"}
		} else {
			views = []string{"groups"}
		}
	}
	viewNames := map[string]string{"platform_group": "groups", "snapshot": "overview", "platform_group_model": "group_models", "models": "models", "platform": "platforms", "platform_model": "platform_models"}
	for _, entry := range steps {
		if !slices.Contains(views, viewNames[entry.name]) {
			continue
		}
		part := stationRow(base)
		part.Adapter, part.Step, part.Scope, part.Shape = "sub_v2", entry.name, entry.scope, entry.name
		query := url.Values{"range": {target.Range}}
		if len(target.GroupIDs) > 0 {
			query["group_id"] = target.GroupIDs
		}
		if len(target.Platforms) > 0 {
			query["platform"] = target.Platforms
		}
		if entry.path == "/api/v1/channel-monitor-v2/matrix" {
			query.Set("group_by", entry.name)
		}
		if len(target.Models) > 0 {
			query["model"] = target.Models
			part.SelectedModels = target.Models
		}
		payload, err := s.stationGET(ctx, site, &part, entry.path, query, true)
		if err == nil {
			entry.project(&part, payload)
		}
		rows = append(rows, stationParts(part)...)
		if part.RemoteReason == "CHANNEL_MONITOR_MODE_MISMATCH" {
			return rows
		}
	}
	if slices.Contains(views, "errors") {
		part := stationRow(base)
		part.Adapter, part.Step, part.Shape = "sub_v2", "errors", "error_breakdown"
		query := url.Values{"range": {target.Range}}
		if len(target.GroupIDs) > 0 {
			query["group_id"] = target.GroupIDs
		}
		if len(target.Platforms) > 0 {
			query["platform"] = target.Platforms
		}
		if len(target.Models) > 0 {
			query["model"] = target.Models
			part.SelectedModels = target.Models
		}
		payload, err := s.stationGET(ctx, site, &part, "/api/v1/channel-monitor-v2/errors", query, true)
		if err == nil {
			projectSubV2Errors(&part, payload)
			part.Status, part.Reason = part.ErrorBreakdownStatus, part.ErrorBreakdownReason
			if part.Status == "ok" && len(part.ErrorBreakdown) == 0 {
				part.Status, part.Reason = "no_data", "站方未返回当前窗口的错误分类"
			}
		}
		rows = append(rows, part)
	}
	return rows
}

func (s *Service) readSubV1(ctx context.Context, site *Site, target StationPerformanceTarget, base StationPerformance, quotaVisible bool) []StationPerformance {
	part := stationRow(base)
	part.Adapter, part.Step = "sub_v1", "monitor_list"
	if len(target.GroupIDs) > 0 || len(target.Platforms) > 0 {
		part.Status, part.Reason = "not_supported", "V1 只提供监控名称和模型，未公开可确认的计费分组编号或平台筛选"
		return []StationPerformance{part}
	}
	list, err := s.stationGET(ctx, site, &part, "/api/v1/channel-monitors", nil, true)
	if err != nil {
		return []StationPerformance{part}
	}
	rows := projectSubV1Directory(&part, list)
	if quotaVisible {
		addStationQuota(rows, list)
	}
	items, valid := stationList(stationObject(list["data"]), "items")
	if !valid {
		return rows
	}
	if len(items) > 0 && (target.MonitorID != "" || len(target.MonitorMatches) == 0 && len(target.Models) > 0) {
		rows = slices.DeleteFunc(rows, func(row StationPerformance) bool {
			return target.MonitorID != "" && row.MonitorID != target.MonitorID || len(target.Models) > 0 && !slices.Contains(target.Models, row.Model)
		})
	}
	// Retain the previous uniquely matched monitor's richer detail, while
	// treating its label only as a label. Explicit IDs come from this list.
	details := map[string]map[string]any{}
	if target.MonitorID != "" {
		for _, value := range items {
			row := stationObject(value)
			if id, ok := stationPositiveID(row["id"]); ok && id == target.MonitorID {
				details[id] = row
				break
			}
		}
		if len(details) == 0 {
			fail := stationRow(base)
			fail.Adapter, fail.Step, fail.MonitorID = "sub_v1", "monitor_detail", target.MonitorID
			fail.Status, fail.Reason = "not_mapped", "该监控编号未出现在本站当前用户可见目录"
			rows = append(rows, fail)
		}
	} else {
		if len(target.MonitorMatches) == 0 && len(target.Models) > 0 {
			selectedIDs := map[string]bool{}
			for _, row := range rows {
				selectedIDs[row.MonitorID] = true
			}
			for _, value := range items {
				item := stationObject(value)
				if id, ok := stationPositiveID(item["id"]); ok && selectedIDs[id] {
					details[id] = item
				}
			}
		}
		for _, match := range target.MonitorMatches {
			if id, row := selectSubV1Monitor(list, match.GroupName, match.Model); id != "" {
				details[id] = row
			}
		}
	}
	// Visit IDs in the station's original directory order.
	for _, value := range items {
		row := stationObject(value)
		id, ok := stationPositiveID(row["id"])
		if !ok || details[id] == nil {
			continue
		}
		delete(details, id)
		detail := stationRow(base)
		detail.Adapter, detail.Step, detail.MonitorID = "sub_v1", "monitor_detail", id
		detail.MonitorName, detail.MonitorProvider = stationString(row, "name"), stationString(row, "provider")
		detail.GroupName, detail.Scope = stationString(row, "group_name"), "monitor_model"
		path := "/api/v1/channel-monitors/" + id + "/status"
		scope := ctx.Value(aiReadContextKey{}).(aiReadScope)
		scope.paths[path] = true
		payload, err := s.stationGET(context.WithValue(ctx, aiReadContextKey{}, scope), site, &detail, path, nil, true)
		if err != nil {
			rows = append(rows, detail)
			continue
		}
		data := stationObject(payload["data"])
		models, valid := stationList(data, "models")
		if !valid || len(models) == 0 {
			detail.Status, detail.Reason = "no_data", "站方未返回监控详情模型"
			if !valid {
				detail.Status, detail.Reason = "shape_changed", "站方监控详情没有有效模型数组"
			}
			rows = append(rows, detail)
			continue
		}
		before := len(rows)
		for _, value := range models {
			model := stationString(stationObject(value), "model")
			if model == "" || len(target.MonitorMatches) == 0 && len(target.Models) > 0 && !slices.Contains(target.Models, model) {
				continue
			}
			record := stationRow(detail)
			record.Model, record.ModelRole = model, "extra"
			if stationString(row, "primary_model") == model {
				record.ModelRole = "primary"
			}
			projectSubV1StationPerformance(&record, payload, row, id)
			rows = append(rows, record)
		}
		if len(rows) == before {
			detail.Status, detail.Reason = "shape_changed", "站方监控详情缺少有效模型名称"
			if len(target.Models) > 0 {
				detail.Status, detail.Reason = "no_data", "所选监控未返回匹配模型的统计"
			}
			rows = append(rows, detail)
		}
	}
	return rows
}
