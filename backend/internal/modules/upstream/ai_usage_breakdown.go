package upstream

import (
	"context"
	"slices"
	"time"

	"transithub/backend/internal/shared/businesstime"
)

type AIUsageBreakdown struct {
	AIBillingSummary
	Trend  []map[string]any `json:"trend,omitempty"`
	Models []map[string]any `json:"models,omitempty"`
	Groups []map[string]any `json:"groups,omitempty"`
}

// ReadAIUsageBreakdown selects only the requested native aggregation views.
func (s *Service) ReadAIUsageBreakdown(ctx context.Context, user, workspace, siteID string, window AIQueryWindow, views []string, model, group, keyID string, allowed func(context.Context) bool, slots *AIReadSlots) AIUsageBreakdown {
	out := AIUsageBreakdown{AIBillingSummary: AIBillingSummary{Status: "not_mapped", RequestedWindow: &window}}
	site := s.billingSite(ctx, user, workspace, siteID, allowed, slots, &out.AIBillingSummary)
	if site == nil {
		return out
	}
	if site.Platform != PlatformSub2API {
		billingFailure(&out.AIBillingSummary, "not_supported", "本站未提供已确认的普通用户用量分解接口", false)
		return out
	}
	if window.StartDate == "" || window.EndDate == "" || len(views) == 0 {
		billingFailure(&out.AIBillingSummary, "not_supported", "请指定新加坡业务日期及所需统计维度", false)
		return out
	}
	for _, view := range views {
		if !slices.Contains([]string{"trend", "models", "groups"}, view) {
			billingFailure(&out.AIBillingSummary, "not_supported", "用量分解仅支持趋势、模型和分组", false)
			return out
		}
	}
	_, params, _, err := billingSummaryParams(site, AIBillingSummaryQuery{Window: window, Model: model, Group: group}, time.Now())
	if err != nil {
		billingFailure(&out.AIBillingSummary, "not_supported", err.Error(), false)
		return out
	}
	params.Del("include_cache_hit_rate")
	if keyID != "" {
		if billingPositiveID(keyID) != keyID {
			billingFailure(&out.AIBillingSummary, "not_supported", "请指定 Key 业务编号", false)
			return out
		}
		params.Set("api_key_id", keyID)
	}
	for _, pair := range []struct{ view, param string }{{"trend", "include_trend"}, {"models", "include_model_stats"}, {"groups", "include_group_stats"}} {
		if slices.Contains(views, pair.view) {
			params.Set(pair.param, "true")
		} else {
			params.Set(pair.param, "false")
		}
	}
	params.Set("timezone", businesstime.Timezone)
	ctx, err = WithAIRead(ctx, site.BaseURL, false, allowed, slots)
	if err != nil {
		billingFailure(&out.AIBillingSummary, "not_supported", "站点地址不可用于查询", false)
		return out
	}
	scope := ctx.Value(aiReadContextKey{}).(aiReadScope)
	if scope.base.Scheme != "https" {
		billingFailure(&out.AIBillingSummary, "not_supported", "本站需要 HTTPS 地址", false)
		return out
	}
	path := "/api/v1/usage/dashboard/snapshot-v2"
	scope.paths = map[string]bool{path: true}
	scope.billingRead = true
	scope.stationDiagnostics = true
	ctx = context.WithValue(ctx, aiReadContextKey{}, scope)
	raw, err := s.platformService.AIReadGET(ctx, site, path, params, true)
	if err != nil {
		billingNetworkFailure(&out.AIBillingSummary, err)
		return out
	}
	data, ok := raw["data"].(map[string]any)
	if !ok || data["start_date"] != window.StartDate || data["end_date"] != window.EndDate {
		billingFailure(&out.AIBillingSummary, "shape_changed", "站方未返回可核对的用量统计窗口", true)
		return out
	}
	out.Source, out.SourcePath, out.Window = "own_upstream_usage", path, &window
	out.Status = "ok"
	now := time.Now().UTC()
	out.ObservedAt = &now
	for _, view := range views {
		values, ok := data[view].([]any)
		if !ok {
			billingFailure(&out.AIBillingSummary, "partial", "站方未返回所选用量维度", true)
			continue
		}
		projected := []map[string]any{}
		for _, value := range values {
			row, ok := value.(map[string]any)
			if !ok {
				continue
			}
			safe := map[string]any{}
			billingRecordFields(row, safe, "group_id requests input_tokens output_tokens cache_creation_tokens cache_read_tokens total_tokens", "cost actual_cost", "model group_name date bucket", "")
			if len(safe) > 0 {
				projected = append(projected, safe)
			}
		}
		switch view {
		case "trend":
			out.Trend = projected
		case "models":
			out.Models = projected
		case "groups":
			out.Groups = projected
		}
	}
	if !allowed(ctx) || !s.billingSiteUnchanged(ctx, user, workspace, site) {
		out.Trend, out.Models, out.Groups = nil, nil, nil
		billingFailure(&out.AIBillingSummary, "partial", "查询期间资料或授权已变化", true)
	}
	return out
}
