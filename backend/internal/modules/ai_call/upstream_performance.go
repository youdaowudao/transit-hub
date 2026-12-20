package ai_call

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"transithub/backend/internal/modules/upstream"
)

type stationPerformanceReader interface {
	ReadAIStationPerformance(context.Context, string, string, upstream.StationPerformanceTarget, func(context.Context) bool, chan struct{}) upstream.StationPerformance
}

// upstreamPerformance is the initial upstream-reported part of the comparison
// API. It uses the same scoped authorization and target resolver as model prices.
func (s *Service) upstreamPerformance(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	models, siteIDs := uniqueReadList(query["model"]), uniqueReadList(query["siteId"])
	groupID, window := query.Get("groupId"), query.Get("range")
	errorBreakdown := query.Get("includeErrorBreakdown")
	if !validReadText(groupID, 128) || len(models) == 0 || !validReadList(models, 20) || !validReadList(siteIDs, 1000) ||
		(window != "90m" && window != "24h" && window != "7d" && window != "30d") ||
		(errorBreakdown != "" && errorBreakdown != "0" && errorBreakdown != "1") {
		fail(w, 422, makeProblem("input", "请选择当前主站分组、1至20个明确模型和支持的统计时间范围；未读取上游", "not_started", true))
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
	targets, selected, err := s.upstreamRead.targets(ctx, owner, groupID, models, siteIDs, allowed, true)
	if err != nil {
		readFailure(w, err)
		return
	}
	for _, siteID := range siteIDs {
		found := false
		for _, target := range targets {
			if target.SiteID == siteID {
				found = true
				break
			}
		}
		if !found {
			fail(w, 422, makeProblem("site", "所选站点未绑定当前主站分组的账号，请先查询该组上游目标目录", "not_started", true))
			return
		}
	}
	type job struct {
		target upstream.StationPerformanceTarget
		index  int
	}
	jobsBySite := map[string][]job{}
	validKeys := map[string]bool{}
	for _, target := range targets {
		if target.Status == "ok" && selected[target.SiteID].site != nil {
			validKeys[priceKey(target.SiteID, target.UpstreamGroupID, target.UpstreamGroupName, target.UpstreamPlatform, target.UpstreamModel)] = true
		}
	}
	seen := map[string]bool{}
	results := []upstream.StationPerformance{}
	for _, target := range targets {
		if target.SiteID == "" {
			continue
		}
		key := priceKey(target.SiteID, target.UpstreamGroupID, target.UpstreamGroupName, target.UpstreamPlatform, target.UpstreamModel)
		if seen[key] || (target.Status != "ok" && validKeys[key]) {
			continue
		}
		seen[key] = true
		result := upstream.StationPerformance{
			SiteID: target.SiteID, UpstreamGroupID: target.UpstreamGroupID, GroupName: target.UpstreamGroupName,
			Platform: target.UpstreamPlatform, Model: target.UpstreamModel,
			Source: "station_reported", Scope: "group_model", Status: target.Status, Reason: target.Reason, Retryable: target.Retryable,
			ObservedAt: time.Now().UTC(), Window: map[string]any{"requestedRange": window},
			Metrics: map[string]upstream.StationMetric{}, Series: []upstream.StationPerformancePoint{},
		}
		item := selected[target.SiteID]
		if target.Status != "ok" || item.site == nil {
			results = append(results, result)
			continue
		}
		if address, err := url.Parse(item.site.BaseURL); err == nil {
			switch strings.ToLower(address.Hostname()) {
			case "cdn.nicolessss.com", "www.plinero.com":
				result.Status, result.Reason, result.Retryable = "disabled", "此前已暂停本站经营统计核验", false
				results = append(results, result)
				continue
			}
		}
		result.Status, result.Reason, result.Retryable = "partial", "本次查询尚未取得结果", true
		index := len(results)
		results = append(results, result)
		jobsBySite[target.SiteID] = append(jobsBySite[target.SiteID], job{
			target: upstream.StationPerformanceTarget{
				SiteID: target.SiteID, GroupID: target.UpstreamGroupID, GroupName: target.UpstreamGroupName,
				Platform: target.UpstreamPlatform, Model: target.UpstreamModel, Range: window,
				ExpectedBaseURL: item.site.BaseURL, ExpectedSitePlatform: item.site.Platform, IncludeErrorBreakdown: errorBreakdown == "1",
			}, index: index,
		})
	}
	// Serial reads within a site reuse the existing single-flight session refresh;
	// the shared transport semaphore limits concurrent requests across sites.
	queue := make(chan []job, len(jobsBySite))
	for _, jobs := range jobsBySite {
		queue <- jobs
	}
	close(queue)
	var wg sync.WaitGroup
	for worker := 0; worker < min(4, len(jobsBySite)); worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for jobs := range queue {
				for _, job := range jobs {
					if ctx.Err() != nil {
						return
					}
					results[job.index] = reader.ReadAIStationPerformance(ctx, owner.UserID, owner.WorkspaceID, job.target, allowed, s.upstreamRead.slots)
				}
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
	readReply(w, r, allowed, map[string]any{
		"workspaceId": owner.WorkspaceID, "groupId": groupID, "requestedModels": models, "requestedSiteIds": siteIDs,
		"range": window, "queriedAt": time.Now().UTC(), "targets": targets, "upstream": projected,
		"main": map[string]string{"status": "not_requested"}, "ownUpstream": map[string]string{"status": "not_requested"},
	})
}
