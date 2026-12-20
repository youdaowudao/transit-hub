package ai_call

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"transithub/backend/internal/modules/upstream"
)

type stationPerformanceReader interface {
	ReadAIStationPerformance(context.Context, string, string, upstream.StationPerformanceTarget, func(context.Context) bool, chan struct{}) upstream.StationPerformance
}

// upstreamPerformance selects stations using the existing workspace permission.
// A main-site group selects the stations, never a station's statistics rows.
func (s *Service) upstreamPerformance(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	models, siteIDs := uniqueReadList(query["model"]), uniqueReadList(query["siteId"])
	groupID, window := query.Get("groupId"), query.Get("range")
	errorBreakdown, monitorID := query.Get("includeErrorBreakdown"), query.Get("monitorId")
	monitor, monitorErr := strconv.ParseInt(monitorID, 10, 64)
	if (groupID == "" && len(siteIDs) == 0) || (groupID != "" && !validReadText(groupID, 128)) ||
		!validReadList(models, 20) || !validReadList(siteIDs, 1000) ||
		(window != "90m" && window != "24h" && window != "7d" && window != "30d") ||
		(errorBreakdown != "" && errorBreakdown != "0" && errorBreakdown != "1") ||
		(monitorID != "" && (len(siteIDs) != 1 || monitorErr != nil || monitor <= 0 || strconv.FormatInt(monitor, 10) != monitorID)) {
		fail(w, 422, makeProblem("input", "请选择当前工作区站点或主站分组及支持的统计时间范围；查询监控详情时请选择单个站点和有效监控编号；未读取上游", "not_started", true))
		return
	}
	owner, ctx, allowed, done, ok := s.readContext(w, r)
	if !ok {
		return
	}
	defer done()
	reader, ok := s.upstreamRead.sites.(stationPerformanceReader)
	if !ok {
		fail(w, 503, makeProblem("configuration", "当前 Hub 实例未提供站方统计读取能力", "not_started", true))
		return
	}
	var targets []readTarget
	selected := map[string]selectedSite{}
	if groupID != "" {
		var err error
		targets, selected, err = s.upstreamRead.targets(ctx, owner, groupID, models, siteIDs, allowed, true)
		if err != nil {
			readFailure(w, err)
			return
		}
	} else {
		for _, id := range siteIDs {
			site, err := s.upstreamRead.sites.GetAIReadSite(ctx, owner.UserID, owner.WorkspaceID, id)
			if err != nil || site == nil || site.UserID != owner.UserID || site.AdminAccountID != owner.WorkspaceID {
				fail(w, 422, makeProblem("site", "所选站点不存在或不属于当前工作区，请核对上游站点编号；未读取上游", "not_started", true))
				return
			}
			selected[id] = selectedSite{site: site}
			candidate := readTarget{SiteID: id, SiteName: site.Name, SitePlatform: site.Platform, Status: "ok"}
			switch {
			case !site.IsEnabled():
				candidate.Status, candidate.Reason = "disabled", "本站已停用"
			case upstream.SiteReadAuthError(site) != nil:
				candidate.Status, candidate.Reason = "not_authorized", "本站上次登录已被拒绝或尚未验证，请重新登录"
			}
			targets = append(targets, candidate)
		}
	}
	bySite := map[string][]readTarget{}
	var order []string
	for _, target := range targets {
		if target.SiteID == "" {
			continue
		}
		if _, exists := bySite[target.SiteID]; !exists {
			order = append(order, target.SiteID)
		}
		bySite[target.SiteID] = append(bySite[target.SiteID], target)
	}
	for _, id := range siteIDs {
		if len(bySite[id]) == 0 {
			fail(w, 422, makeProblem("site", "所选站点未绑定当前主站分组的账号，请先查询该组上游目标目录", "not_started", true))
			return
		}
	}
	type job struct {
		target upstream.StationPerformanceTarget
		index  int
	}
	jobs := make(chan job, len(order))
	results := make([]upstream.StationPerformance, 0, len(order))
	for _, id := range order {
		rows := bySite[id]
		item := selected[id]
		result := upstream.StationPerformance{
			SiteID: id, SiteName: rows[0].SiteName, Scope: "site", Source: "station_reported",
			Status: rows[0].Status, Reason: rows[0].Reason, Retryable: rows[0].Retryable,
			ObservedAt: time.Now().UTC(), Window: map[string]any{"requestedRange": window},
			Metrics: map[string]upstream.StationMetric{}, Series: []upstream.StationPerformancePoint{},
		}
		target := upstream.StationPerformanceTarget{
			SiteID: id, Range: window, MonitorID: monitorID, IncludeErrorBreakdown: errorBreakdown == "1",
		}
		eligible := false
		for _, row := range rows {
			if row.Status != "ok" {
				continue
			}
			eligible = true
			if row.UpstreamModel != "" {
				target.Models = append(target.Models, row.UpstreamModel)
				if row.UpstreamGroupName != "" {
					target.MonitorMatches = append(target.MonitorMatches, upstream.StationMonitorMatch{GroupName: row.UpstreamGroupName, Model: row.UpstreamModel})
				}
			}
		}
		if groupID == "" {
			target.Models = models
		}
		target.Models = uniqueReadList(target.Models)
		if item.site != nil {
			result.SiteName = item.site.Name
			result.SiteOrigin = upstream.StationSiteOrigin(item.site.BaseURL)
			target.ExpectedBaseURL, target.ExpectedSitePlatform = item.site.BaseURL, item.site.Platform
			if address, err := url.Parse(item.site.BaseURL); err == nil {
				switch strings.ToLower(address.Hostname()) {
				case "cdn.nicolessss.com", "www.plinero.com":
					if eligible {
						eligible = false
						result.Status, result.Reason, result.Retryable = "disabled", "此前已暂停本站经营统计核验", false
					}
				}
			}
		}
		if eligible && item.site != nil {
			result.Status, result.Reason, result.Retryable = "partial", "本次查询尚未取得结果", true
			jobs <- job{target: target, index: len(results)}
		}
		results = append(results, result)
	}
	close(jobs)
	var wg sync.WaitGroup
	for worker := 0; worker < min(4, len(order)); worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for job := range jobs {
				if ctx.Err() != nil {
					return
				}
				results[job.index] = reader.ReadAIStationPerformance(ctx, owner.UserID, owner.WorkspaceID, job.target, allowed, s.upstreamRead.slots)
			}
		}()
	}
	wg.Wait()
	projected := make([]upstream.StationPerformance, 0, len(results))
	for _, result := range results {
		if len(result.PlatformResults) > 0 {
			projected = append(projected, result.PlatformResults...)
		} else {
			projected = append(projected, result)
		}
	}
	if groupID == "" {
		targets = []readTarget{}
	}
	readReply(w, r, allowed, map[string]any{
		"workspaceId": owner.WorkspaceID, "groupId": groupID, "requestedModels": models, "requestedSiteIds": siteIDs,
		"range": window, "queriedAt": time.Now().UTC(), "targets": targets, "upstream": projected,
		"main": map[string]string{"status": "not_requested"}, "ownUpstream": map[string]string{"status": "not_requested"},
	})
}
