package upstream

import (
	"slices"
	"time"
)

// SUB V3 exposes a configured status page. Its featured card is a selected
// component, not a site-wide aggregate. Component availability may include
// both actual requests and idle probes, over a separately configured range.
func projectSubV3Status(out *StationPerformance, payload map[string]any) []StationPerformance {
	data := stationObject(payload["data"])
	window := stationObject(data["window"])
	start, startOK := stationTimestamp(window["start"])
	end, endOK := stationTimestamp(window["end"])
	categories, valid := stationList(data, "categories")
	if !valid || !startOK || !endOK || !end.After(start) {
		out.Status, out.Reason = "shape_changed", "站方V3状态页缺少有效时间窗口或分类数组"
		return []StationPerformance{*out}
	}

	out.Window["basis"] = "站方配置的状态页时间桶及可用率窗口，可能包含空闲探测"
	out.Window["actualFrom"], out.Window["actualTo"] = start, end
	out.Window["timelineEnd"] = end
	stationWindow(out.Window, data, map[string]string{
		"generated_at": "generatedAt", "data_through": "dataThrough", "availability_since": "availabilitySince",
	})
	if generatedAt, ok := out.Window["generatedAt"].(time.Time); ok {
		if generatedAt.Before(end) && !generatedAt.Before(start) {
			out.Window["actualTo"] = generatedAt
		}
		out.Window["availabilityTo"] = generatedAt
	}
	switch value := stationString(data, "availability_range"); value {
	case "24h", "7d", "30d":
		out.Window["availabilityRange"] = value
	}
	for source, target := range map[string]string{"interval_minutes": "intervalMinutes", "cells": "cellCount", "min_requests": "minimumRequests"} {
		if metric := stationMetric(data[source], "count", false); metric.Value != nil {
			out.Window[target] = *metric.Value
		}
	}
	for _, name := range []string{"latest", "has_older"} {
		if value, ok := window[name].(bool); ok {
			out.Window[name] = value
		}
	}
	if idleProbe, ok := data["idle_probe"].(bool); ok {
		out.Window["idleProbe"] = idleProbe
	}
	out.Health = map[string]any{}
	for name, unit := range map[string]string{
		"open_incidents": "count", "down_error_rate": "ratio",
		"degraded_error_rate": "ratio", "degraded_ttft_ms": "ms",
	} {
		if metric := stationMetric(data[name], unit, false); metric.Value != nil {
			out.Health[name] = metric
		}
	}

	var rows []StationPerformance
	featured := stationObject(data["featured"])
	featuredID, _ := stationPositiveID(featured["id"])
	featuredSeen := false
	for _, value := range categories {
		category := stationObject(value)
		if category == nil {
			continue
		}
		name := stationString(category, "name")
		categoryRow := stationRow(*out)
		categoryRow.Scope, categoryRow.MonitorName = "status_category", name
		categoryRow.MonitorID, _ = stationPositiveID(category["id"])
		categoryRow.Metrics = stationV3SummaryMetrics(category)
		if metric := categoryRow.Metrics["availability"]; metric.Value != nil {
			metric.Reason = "站方分类内有统计的组件可用率等权平均"
			categoryRow.Metrics["availability"] = metric
		}
		stationV3Complete(&categoryRow)
		rows = append(rows, categoryRow)

		for _, value := range stationRows(category["components"]) {
			component := stationObject(value)
			if component == nil {
				continue
			}
			part := projectSubV3Component(*out, component, name)
			if featuredID != "" && part.MonitorID == featuredID {
				part.Featured, featuredSeen = true, true
			}
			rows = append(rows, part)
		}
	}
	if featured != nil && !featuredSeen {
		part := projectSubV3Component(*out, featured, "")
		part.Featured = true
		rows = append(rows, part)
	}
	if len(rows) == 0 {
		out.Status, out.Reason = "no_data", "站方状态页对当前用户没有可见监控项目"
		return []StationPerformance{*out}
	}
	return rows
}

func stationV3SummaryMetrics(record map[string]any) map[string]StationMetric {
	metrics := stationFields(record, map[string]string{
		"availability": "percent", "requests": "requests", "probes": "probes",
	}, false)
	for _, key := range []string{"requests", "probes"} {
		if metric := metrics[key]; metric.Value == nil {
			metric.Reason = "普通用户接口未公开此样本量"
			metrics[key] = metric
		}
	}
	metrics["cache_rate"] = StationMetric{Unit: "ratio", Reason: "站方V3状态页未提供缓存率"}
	if metric := stationMetric(record["multiplier"], "multiplier", false); metric.Value != nil {
		metrics["multiplier"] = metric
	}
	return metrics
}

func projectSubV3Component(base StationPerformance, component map[string]any, category string) StationPerformance {
	part := stationRow(base)
	part.Scope, part.CategoryName = "status_component", category
	part.MonitorID, _ = stationPositiveID(component["id"])
	part.MonitorName = stationString(component, "name")
	for _, item := range stationRows(component["models"]) {
		if model, ok := item.(string); ok && SafeAIBusinessLabel(model) && !UnsafeAIQueryText(model) && !slices.Contains(part.MonitoredModels, model) {
			part.MonitoredModels = append(part.MonitoredModels, model)
		}
	}
	if len(part.MonitoredModels) == 0 {
		if model := stationString(component, "model"); model != "" {
			part.MonitoredModels = []string{model}
		}
	}
	if len(part.MonitoredModels) == 1 {
		part.Model = part.MonitoredModels[0]
	}
	part.LatestStatus = stationV3Status(component["status"])
	part.Metrics = stationV3SummaryMetrics(component)
	stationWindow(part.Window, component, map[string]string{"last_data_at": "lastDataAt"})
	for _, value := range stationRows(component["cells"]) {
		cell := stationObject(value)
		if at, ok := stationTimestamp(cell["start"]); ok {
			part.Series = append(part.Series, stationV3Point(cell, at))
		}
	}
	stationSortSeries(&part)
	stationV3Complete(&part)
	return part
}

func stationV3Status(value any) string {
	if value == "insufficient" {
		return "insufficient"
	}
	return stationProbeStatus(value)
}

func stationV3Complete(out *StationPerformance) {
	out.Status = "ok"
	if out.Metrics["availability"].Value != nil {
		return
	}
	for _, point := range out.Series {
		for _, name := range []string{"success_rate", "probe_success_rate", "ttft_p50_ms", "probe_latency_ms"} {
			if point.Metrics[name].Value != nil {
				return
			}
		}
		for _, name := range []string{"requests", "probes"} {
			if count := point.Metrics[name].Value; count != nil && *count > 0 {
				return
			}
		}
	}
	out.Status, out.Reason = "no_data", "站方当前项目没有可确认的统计样本"
}

func stationV3Point(cell map[string]any, at time.Time) StationPerformancePoint {
	metrics := stationFields(cell, map[string]string{
		"requests": "requests", "errors": "requests", "ignored_errors": "requests",
		"probes": "probes", "probe_errors": "probes", "ttft_p50_ms": "ms", "probe_latency_ms": "ms",
	}, false)
	for _, key := range []string{"requests", "errors", "ignored_errors", "probes", "probe_errors"} {
		if metric := metrics[key]; metric.Value == nil {
			metric.Reason = "普通用户接口未公开此样本量"
			metrics[key] = metric
		}
	}
	health := map[string]any{}
	probed, _ := cell["probed"].(bool)
	health["probed"] = probed
	if category := stationString(cell, "top_error"); stationKnownErrorCategory(category) || category == "wrong_answer" {
		health["topError"] = category
	}
	rate := stationMetric(cell["success_rate"], "ratio", false)
	count, rateKey := metrics["requests"], "success_rate"
	if probed {
		count, rateKey = metrics["probes"], "probe_success_rate"
		metrics["success_rate"] = StationMetric{Unit: "ratio", Reason: "此时间桶由站方空闲探测判定"}
	}
	if count.Value != nil && *count.Value == 0 && rate.Value != nil {
		rate.Reported, rate.Value, rate.Percentage = rate.Value, nil, nil
		rate.Reason = "站方返回的统计分母为0"
	} else if count.Value == nil && rate.Value != nil {
		rate.Reason = "站方自报比例，样本量未公开"
	}
	metrics[rateKey] = rate
	if metric := metrics["ttft_p50_ms"]; metric.Value != nil {
		metric.Reason = "站方首Token分位延迟为直方图中位数所在桶上界"
		metrics["ttft_p50_ms"] = metric
	}
	if metric := metrics["probe_latency_ms"]; metric.Value != nil {
		metric.Reason = "站方成功探测延迟的加权中位数"
		metrics["probe_latency_ms"] = metric
	}
	return StationPerformancePoint{Time: at, Metrics: metrics, Status: stationV3Status(cell["status"]), Health: health}
}
