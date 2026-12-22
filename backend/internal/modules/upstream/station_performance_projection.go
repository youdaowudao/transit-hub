package upstream

import (
	"fmt"
	"maps"
	"math"
	"sort"
	"strconv"
	"time"
)

// StationMetric keeps the upstream value and unit. A hidden or invalid sample
// has a nil value, and can retain a station's reported zero with its reason.
type StationMetric struct {
	Value      *float64 `json:"value"`
	Unit       string   `json:"unit"`
	Reported   *float64 `json:"reported,omitempty"`
	Percentage *float64 `json:"percentage,omitempty"`
	Reason     string   `json:"reason,omitempty"`
}

type StationPerformancePoint struct {
	Time    time.Time                `json:"time"`
	Metrics map[string]StationMetric `json:"metrics"`
	Status  string                   `json:"status,omitempty"`
	Health  map[string]any           `json:"health,omitempty"`
}

type StationErrorCategory struct {
	Category string        `json:"category"`
	Rate     StationMetric `json:"rate"`
	Count    StationMetric `json:"count"`
	Ignored  *bool         `json:"ignored"`
}

type StationPerformance struct {
	SiteName                 string                    `json:"siteName,omitempty"`
	SiteOrigin               string                    `json:"siteOrigin,omitempty"`
	Step                     string                    `json:"step,omitempty"`
	ElapsedMS                *int64                    `json:"elapsedMs,omitempty"`
	RemoteReason             string                    `json:"remoteReason,omitempty"`
	ResponseType             string                    `json:"responseType,omitempty"`
	Challenge                *bool                     `json:"challenge,omitempty"`
	SelectedModels           []string                  `json:"selectedModels,omitempty"`
	MonitorID                string                    `json:"monitorId,omitempty"`
	MonitorName              string                    `json:"monitorName,omitempty"`
	MonitorProvider          string                    `json:"monitorProvider,omitempty"`
	CategoryName             string                    `json:"categoryName,omitempty"`
	MonitoredModels          []string                  `json:"monitoredModels,omitempty"`
	Featured                 bool                      `json:"featured,omitempty"`
	ModelRole                string                    `json:"modelRole,omitempty"`
	SiteID                   string                    `json:"siteId"`
	UpstreamGroupID          string                    `json:"upstreamGroupId,omitempty"`
	GroupName                string                    `json:"upstreamGroupName,omitempty"`
	Platform                 string                    `json:"upstreamPlatform,omitempty"`
	Model                    string                    `json:"upstreamModel"`
	Adapter                  string                    `json:"adapter,omitempty"`
	Shape                    string                    `json:"shape,omitempty"`
	Source                   string                    `json:"source"`
	Scope                    string                    `json:"scope"`
	Visibility               string                    `json:"visibility"`
	ObservedAt               time.Time                 `json:"observedAt"`
	Window                   map[string]any            `json:"window"`
	Metrics                  map[string]StationMetric  `json:"metrics"`
	Summary                  map[string]StationMetric  `json:"summary,omitempty"`
	SeriesSchemaPresent      bool                      `json:"seriesSchemaPresent"`
	SummarySeriesPresent     bool                      `json:"summarySeriesPresent"`
	SummarySeries            []StationPerformancePoint `json:"summarySeries,omitempty"`
	AdditionalKnownFields    []string                  `json:"additionalKnownFields,omitempty"`
	Series                   []StationPerformancePoint `json:"series"`
	Health                   map[string]any            `json:"health,omitempty"`
	LatestStatus             string                    `json:"latestStatus,omitempty"`
	Status                   string                    `json:"status"`
	Reason                   string                    `json:"reason,omitempty"`
	Retryable                bool                      `json:"retryable"`
	HTTPStatus               int                       `json:"httpStatus,omitempty"`
	ErrorBreakdown           []StationErrorCategory    `json:"errorBreakdown,omitempty"`
	ErrorWindow              map[string]any            `json:"errorWindow,omitempty"`
	ErrorBreakdownReason     string                    `json:"errorBreakdownReason,omitempty"`
	ErrorBreakdownStatus     string                    `json:"errorBreakdownStatus,omitempty"`
	ErrorBreakdownHTTPStatus int                       `json:"errorBreakdownHttpStatus,omitempty"`
	PlatformResults          []StationPerformance      `json:"-"`
}

func stationMetric(value any, unit string, hiddenZero bool) StationMetric {
	out := StationMetric{Unit: unit}
	n := readNumber(value)
	// Counts and rates are accepted only from their documented fields.
	if n == nil || *n < 0 || (unit == "percent" && *n > 100) || (unit == "ratio" && *n > 1) {
		out.Reason = "站方未返回有效数值"
		return out
	}
	if hiddenZero && *n == 0 {
		out.Reported = n
		out.Reason = "普通用户接口可能隐藏该数值"
		return out
	}
	out.Value = n
	if unit == "ratio" {
		percent := *n * 100
		out.Percentage = &percent
	}
	return out
}

func stationFields(record map[string]any, names map[string]string, hiddenZero bool) map[string]StationMetric {
	out := make(map[string]StationMetric, len(names))
	for name, unit := range names {
		out[name] = stationMetric(record[name], unit, hiddenZero)
	}
	return out
}

func stationObject(value any) map[string]any {
	object, _ := value.(map[string]any)
	return object
}

func stationRows(value any) []any {
	rows, _ := value.([]any)
	return rows
}

func stationList(record map[string]any, key string) ([]any, bool) {
	value, exists := record[key]
	if !exists {
		return nil, false
	}
	if value == nil {
		return nil, true
	}
	rows, ok := value.([]any)
	return rows, ok
}

func stationString(record map[string]any, key string) string {
	value, _ := record[key].(string)
	if !SafeAIBusinessLabel(value) || UnsafeAIQueryText(value) {
		return ""
	}
	return value
}

func stationTimestamp(value any) (time.Time, bool) {
	if raw, ok := value.(string); ok {
		if parsed, err := time.Parse(time.RFC3339Nano, raw); err == nil && !parsed.IsZero() {
			return parsed.UTC(), true
		}
	}
	n := readNumber(value)
	if n != nil && *n >= 1_000_000_000 && *n < 10_000_000_000 && math.Trunc(*n) == *n {
		return time.Unix(int64(*n), 0).UTC(), true
	}
	return time.Time{}, false
}

func stationWindow(window map[string]any, record map[string]any, keys map[string]string) {
	for source, target := range keys {
		if value, ok := stationTimestamp(record[source]); ok {
			window[target] = value
		}
	}
}

func stationSortSeries(out *StationPerformance) {
	sort.SliceStable(out.Series, func(i, j int) bool {
		return out.Series[i].Time.Before(out.Series[j].Time)
	})
	if len(out.Series) > 0 {
		out.Window["observedFirst"] = out.Series[0].Time
		out.Window["observedLast"] = out.Series[len(out.Series)-1].Time
	}
}

var newAPIStationFields = map[string]string{
	"avg_ttft_ms": "ms", "avg_latency_ms": "ms", "success_rate": "percent", "avg_tps": "tokens/second",
}

func stationRow(out StationPerformance) StationPerformance {
	out.PlatformResults = nil
	out.Window = maps.Clone(out.Window)
	out.Metrics = map[string]StationMetric{}
	out.Series = []StationPerformancePoint{}
	return out
}

func stationFinish(out *StationPerformance, rows []StationPerformance) {
	if len(rows) == 0 {
		out.Status, out.Reason = "no_data", "站方未返回当前窗口的统计"
		return
	}
	if len(rows) == 1 {
		*out = rows[0]
		return
	}
	out.PlatformResults = rows
	out.Status = rows[0].Status
	for _, row := range rows {
		if row.Status == "ok" {
			out.Status = "ok"
			return
		}
	}
}

func projectNewAPIWindow(out *StationPerformance, data map[string]any) {
	out.Adapter, out.HTTPStatus = "newapi_perf", 200
	stationWindow(out.Window, data, map[string]string{"window_start": "actualFrom", "window_end": "actualTo"})
	out.Shape = "group_series"
	_, out.SeriesSchemaPresent = data["series_schema"]
	_, out.SummarySeriesPresent = data["series"]
	if _, ok := data["summary"]; ok {
		out.Shape = "summary_window_group_series"
	}
}

func projectNewAPIMetrics(out *StationPerformance, record map[string]any, series []any) {
	out.Metrics = stationFields(record, newAPIStationFields, false)
	out.Metrics["request_count"] = StationMetric{Unit: "requests", Reason: "标准性能接口未公开请求样本量"}
	out.Metrics["cache_rate"] = StationMetric{Unit: "ratio", Reason: "标准性能接口未公开缓存率"}
	for _, field := range []string{"request_count", "requests", "total_requests", "success_count", "success_requests", "error_count", "error_requests", "cache_rate", "cache_hit_rate", "cache_read_tokens", "cache_creation_tokens", "cache_rate_numerator", "cache_rate_denominator"} {
		if raw, ok := record[field]; ok {
			out.AdditionalKnownFields = append(out.AdditionalKnownFields, field)
			if n := readNumber(raw); n != nil && *n >= 0 {
				unit := "unknown"
				if existing, ok := out.Metrics[field]; ok {
					unit = existing.Unit
				}
				out.Metrics[field] = StationMetric{Unit: unit, Reported: n, Reason: "站方自报数值，定制字段口径待核实"}
			}
		}
	}
	for _, value := range series {
		row := stationObject(value)
		if at, ok := stationTimestamp(row["ts"]); ok {
			out.Series = append(out.Series, StationPerformancePoint{Time: at, Metrics: stationFields(row, newAPIStationFields, false)})
		}
	}
	stationSortSeries(out)
	out.Status = "ok"
	hasMetric := len(out.Series) > 0
	for _, value := range out.Metrics {
		hasMetric = hasMetric || value.Value != nil || value.Reported != nil
	}
	if !hasMetric {
		out.Status, out.Reason = "no_data", "站方未返回有效的统计指标"
	}
}

func projectNewAPIStationPerformance(out *StationPerformance, payload map[string]any) {
	data := stationObject(payload["data"])
	projectNewAPIWindow(out, data)
	if stationString(data, "model_name") != out.Model {
		out.Status, out.Reason = "shape_changed", "站方返回的模型不匹配"
		return
	}
	groups, valid := stationList(data, "groups")
	if !valid {
		out.Status, out.Reason = "shape_changed", "站方没有返回有效的分组统计数组"
		return
	}
	var rows []StationPerformance
	if summary := stationObject(data["summary"]); summary != nil || len(stationRows(data["series"])) > 0 {
		part := stationRow(*out)
		part.Scope, part.GroupName, part.UpstreamGroupID = "model", "", ""
		projectNewAPIMetrics(&part, summary, stationRows(data["series"]))
		rows = append(rows, part)
	}
	for _, value := range groups {
		row := stationObject(value)
		if row == nil {
			continue
		}
		part := stationRow(*out)
		part.Scope, part.GroupName, part.UpstreamGroupID = "group_model", stationString(row, "group"), ""
		projectNewAPIMetrics(&part, row, stationRows(row["series"]))
		rows = append(rows, part)
	}
	stationFinish(out, rows)
}

func projectNewAPISummary(out *StationPerformance, payload map[string]any) {
	data := stationObject(payload["data"])
	projectNewAPIWindow(out, data)
	out.Shape = "site_model_summary"
	models, valid := stationList(data, "models")
	if !valid {
		out.Status, out.Reason = "shape_changed", "站方没有返回有效的全部模型汇总"
		return
	}
	var rows []StationPerformance
	if summary := stationObject(data["summary"]); summary != nil {
		part := stationRow(*out)
		part.Scope = "site"
		projectNewAPIMetrics(&part, summary, nil)
		rows = append(rows, part)
	}
	recent := stationObject(data["recent_success_series"])
	seen := map[string]bool{}
	for _, value := range models {
		row := stationObject(value)
		model := stationString(row, "model_name")
		if model == "" {
			continue
		}
		seen[model] = true
		part := stationRow(*out)
		part.Scope, part.Model = "model", model
		series := stationRows(row["recent_success_series"])
		if len(series) == 0 {
			series = stationRows(recent[model])
		}
		projectNewAPIMetrics(&part, row, nil)
		// The recent series may cover a longer interval than the summary.
		for _, value := range series {
			point := stationObject(value)
			if at, ok := stationTimestamp(point["ts"]); ok {
				part.SummarySeries = append(part.SummarySeries, StationPerformancePoint{Time: at, Metrics: stationFields(point, map[string]string{"success_rate": "percent"}, false)})
			}
		}
		if len(part.SummarySeries) > 0 {
			part.SummarySeriesPresent = true
			sort.SliceStable(part.SummarySeries, func(i, j int) bool { return part.SummarySeries[i].Time.Before(part.SummarySeries[j].Time) })
			part.Window["recentObservedFirst"] = part.SummarySeries[0].Time
			part.Window["recentObservedLast"] = part.SummarySeries[len(part.SummarySeries)-1].Time
			part.Window["recentBasis"] = "站方近期有记录的成功率时间点，完整近期窗口未公开"
			if part.Status == "no_data" {
				part.Status, part.Reason = "partial", "站方提供近期趋势，查询窗口内模型汇总未知"
			}
		}
		rows = append(rows, part)
	}
	var names []string
	for model := range recent {
		if model != "" && !seen[model] {
			names = append(names, model)
		}
	}
	sort.Strings(names)
	for _, model := range names {
		part := stationRow(*out)
		part.Scope, part.Model, part.Shape = "model", model, "recent_success_series"
		delete(part.Window, "actualFrom")
		delete(part.Window, "actualTo")
		projectNewAPIMetrics(&part, nil, stationRows(recent[model]))
		rows = append(rows, part)
	}
	stationFinish(out, rows)
}

var subV2Rates = map[string]string{"success_rate": "ratio", "error_rate": "ratio", "cache_rate": "ratio"}
var subV2Volumes = map[string]string{
	"request_count": "requests", "success_requests": "requests", "error_requests": "requests",
	"input_tokens": "tokens", "output_tokens": "tokens", "cache_creation_tokens": "tokens", "cache_read_tokens": "tokens",
	"token_count": "tokens", "cache_rate_numerator": "tokens", "cache_rate_denominator": "tokens",
	"upstream_affected_requests": "requests", "upstream_attempt_count": "requests",
	"rpm": "requests/minute", "tpm": "tokens/minute",
}
var subV2LatencyFields = map[string]string{
	"avg_ms": "ms", "p50_ms": "ms", "p90_ms": "ms", "p95_ms": "ms", "sample_count": "requests",
}

// Sub2API's ordinary-viewer contract redacts absolute volumes. Unexpected
// nonzero values are retained as reported evidence, pending the station's
// confirmed custom contract; they do not establish a verified denominator.
func stationV2HiddenMetric(value any, unit string) StationMetric {
	out := stationMetric(value, unit, false)
	if out.Value != nil {
		out.Reported, out.Value = out.Value, nil
		out.Reason = "普通用户标准接口隐藏绝对量，本站自报值的有效口径待核实"
	}
	return out
}

func stationV2Metrics(record map[string]any) map[string]StationMetric {
	out := stationFields(record, subV2Rates, false)
	for key, unit := range subV2Volumes {
		if key == "rpm" || key == "tpm" {
			out[key] = stationMetric(record[key], unit, true)
		} else {
			out[key] = stationV2HiddenMetric(record[key], unit)
		}
	}
	for _, name := range []string{"ttft", "duration"} {
		part := stationObject(record[name])
		for key, unit := range subV2LatencyFields {
			if key == "sample_count" {
				out[name+"."+key] = stationV2HiddenMetric(part[key], unit)
			} else {
				out[name+"."+key] = stationMetric(part[key], unit, false)
			}
		}
	}
	for _, key := range []string{"success_rate", "error_rate", "cache_rate"} {
		value := out[key]
		if value.Value != nil && *value.Value == 0 {
			value.Reported, value.Value, value.Percentage = value.Value, nil, nil
			value.Reason = "站方自报为0，尚未取得已核实的有效分母"
		}
		out[key] = value
	}
	return out
}

func stationHealth(record map[string]any) map[string]any {
	if record == nil {
		return nil
	}
	out := map[string]any{}
	for _, key := range []string{"overall", "error_rate", "ttft", "cache"} {
		switch value := stationString(record, key); value {
		case "healthy", "warning", "critical", "unknown":
			out[key] = value
		}
	}
	for _, key := range []string{"score", "error_rate_score", "ttft_score", "cache_score", "minimum_sample"} {
		if n := readNumber(record[key]); n != nil && *n >= 0 {
			out[key] = *n
		}
	}
	if thresholds := stationObject(record["thresholds"]); thresholds != nil {
		values := map[string]float64{}
		for _, key := range []string{"minimum_sample", "warning_error_rate", "critical_error_rate", "target_ttft_ms", "warning_ttft_ms", "critical_ttft_ms", "warning_cache_rate", "critical_cache_rate", "error_weight", "ttft_weight", "cache_weight"} {
			if n := readNumber(thresholds[key]); n != nil && *n >= 0 {
				values[key] = *n
			}
		}
		out["thresholds"] = values
	}
	return out
}

func stationV2Coverage(window map[string]any, coverage map[string]any) {
	stationWindow(window, coverage, map[string]string{"requested_start": "requestedFrom", "requested_end": "requestedTo", "coverage_start": "coverageStart", "data_through": "dataThrough", "computed_at": "computedAt"})
	start, hasStart := window["coverageStart"].(time.Time)
	end, hasEnd := window["dataThrough"].(time.Time)
	if requested, ok := window["requestedFrom"].(time.Time); ok && requested.After(start) {
		start = requested
	}
	if requested, ok := window["requestedTo"].(time.Time); ok && requested.Before(end) {
		end = requested
	}
	if hasStart && hasEnd && start.Before(end) {
		window["actualFrom"], window["actualTo"] = start, end
	} else {
		window["coverageReason"] = "站方尚未返回有效的实际覆盖区间"
	}
	for _, key := range []string{"aggregation_lag_seconds", "bucket_seconds"} {
		if n := readNumber(coverage[key]); n != nil && *n >= 0 {
			window[key] = *n
		}
	}
	if complete, ok := coverage["coverage_complete"].(bool); ok {
		window["coverageComplete"] = complete
	}
	if boot := stationObject(coverage["bootstrap"]); boot != nil {
		progress := map[string]any{}
		if active, ok := boot["active"].(bool); ok {
			progress["active"] = active
		}
		if n := readNumber(boot["progress_percent"]); n != nil && *n >= 0 && *n <= 100 {
			progress["progressPercent"] = *n
		}
		stationWindow(progress, boot, map[string]string{"covered_from": "coveredFrom", "target_start": "targetStart"})
		window["bootstrap"] = progress
	}
}

func stationPositiveID(value any) (string, bool) {
	n := readNumber(value)
	if n == nil || *n <= 0 || *n > 9_007_199_254_740_991 || math.Trunc(*n) != *n {
		return "", false
	}
	return strconv.FormatInt(int64(*n), 10), true
}

func projectSubV2StationPerformance(out *StationPerformance, payload map[string]any) {
	out.Adapter, out.HTTPStatus = "sub_v2", 200
	if out.Shape == "" {
		out.Shape = "platform_group_model"
	}
	data := stationObject(payload["data"])
	if stationString(data, "group_by") != out.Shape {
		out.Status, out.Reason = "shape_changed", "站方返回的统计维度与请求不符"
		return
	}
	stationV2Coverage(out.Window, stationObject(data["coverage"]))
	items, valid := stationList(data, "items")
	if !valid {
		out.Status, out.Reason = "shape_changed", "站方未返回有效的统计数组"
		return
	}
	var rows []StationPerformance
	for _, value := range items {
		row := stationObject(value)
		platform := stationString(row, "platform")
		if platform == "" {
			continue
		}
		part := stationRow(*out)
		part.Platform, part.Scope = platform, out.Shape
		if out.Shape == "platform_group" || out.Shape == "platform_group_model" {
			id, ok := stationPositiveID(row["group_id"])
			if !ok {
				continue
			}
			part.UpstreamGroupID, part.GroupName = id, stationString(row, "group_name")
		}
		if out.Shape == "platform_model" || out.Shape == "platform_group_model" {
			part.Model = stationString(row, "model")
		}
		projectSubV2Row(&part, row, "buckets")
		if (out.Shape == "platform_model" || out.Shape == "platform_group_model") && part.Model == "" && part.Status == "ok" {
			part.Status, part.Reason = "partial", "站方未提供模型标识，指标不能归属具体模型"
		}
		rows = append(rows, part)
	}
	if len(items) > 0 && len(rows) == 0 {
		out.Status, out.Reason = "shape_changed", "站方统计行缺少身份字段"
		return
	}
	stationFinish(out, rows)
}

func projectSubV2Snapshot(out *StationPerformance, payload map[string]any) {
	out.Adapter, out.Shape, out.HTTPStatus = "sub_v2", "snapshot", 200
	data := stationObject(payload["data"])
	if stationObject(data["metrics"]) == nil {
		out.Status, out.Reason = "shape_changed", "站方未返回整体统计指标"
		return
	}
	stationV2Coverage(out.Window, stationObject(data["coverage"]))
	projectSubV2Row(out, data, "trend")
}

func projectSubV2Models(out *StationPerformance, payload map[string]any) {
	out.Adapter, out.Shape, out.HTTPStatus = "sub_v2", "models", 200
	data := stationObject(payload["data"])
	items, valid := stationList(data, "items")
	if !valid {
		out.Status, out.Reason = "shape_changed", "站方未返回有效的模型汇总数组"
		return
	}
	stationV2Coverage(out.Window, stationObject(data["coverage"]))
	var rows []StationPerformance
	for _, value := range items {
		row := stationObject(value)
		platform, model := stationString(row, "platform"), stationString(row, "model")
		if platform == "" {
			continue
		}
		part := stationRow(*out)
		part.Scope, part.Platform, part.Model = "platform_model", platform, model
		projectSubV2Row(&part, row, "")
		if model == "" && part.Status == "ok" {
			part.Status, part.Reason = "partial", "站方未提供模型标识，指标不能归属具体模型"
		}
		rows = append(rows, part)
	}
	if len(items) > 0 && len(rows) == 0 {
		out.Status, out.Reason = "shape_changed", "站方模型汇总缺少模型或平台身份"
		return
	}
	stationFinish(out, rows)
}

func projectSubV2Row(out *StationPerformance, row map[string]any, trendKey string) {
	out.HTTPStatus = 200
	out.Metrics = stationV2Metrics(stationObject(row["metrics"]))
	out.Health = stationHealth(stationObject(row["health"]))
	for _, value := range stationRows(row[trendKey]) {
		point := stationObject(value)
		if at, ok := stationTimestamp(point["bucket_start"]); ok {
			out.Series = append(out.Series, StationPerformancePoint{Time: at, Metrics: stationV2Metrics(stationObject(point["metrics"])), Health: stationHealth(stationObject(point["health"]))})
		}
	}
	stationSortSeries(out)
	out.Status = "ok"
	hasData := len(out.Series) > 0
	for _, metric := range out.Metrics {
		if (metric.Value != nil && *metric.Value > 0) || (metric.Reported != nil && *metric.Reported > 0) {
			hasData = true
			break
		}
	}
	if !hasData {
		stationMarkNoData(out, "站方未返回可确认的实际统计样本")
	}
}

func stationMarkNoData(out *StationPerformance, reason string) {
	out.Status, out.Reason = "no_data", reason
	for key, metric := range out.Metrics {
		if metric.Value != nil {
			metric.Reported, metric.Value, metric.Percentage = metric.Value, nil, nil
		}
		metric.Reason = reason
		out.Metrics[key] = metric
	}
}

func projectSubV2Errors(out *StationPerformance, payload map[string]any) {
	data := stationObject(payload["data"])
	out.ErrorBreakdownHTTPStatus = 200
	items, valid := stationList(data, "items")
	if !valid {
		out.ErrorBreakdownStatus, out.ErrorBreakdownReason = "shape_changed", "站方未返回有效的错误分类数组"
		return
	}
	out.ErrorBreakdownStatus = "ok"
	out.ErrorBreakdown = []StationErrorCategory{}
	out.ErrorWindow = map[string]any{}
	stationV2Coverage(out.ErrorWindow, stationObject(data["coverage"]))
	for _, value := range items {
		row := stationObject(value)
		category := stationString(row, "category")
		if !stationKnownErrorCategory(category) {
			continue
		}
		item := StationErrorCategory{Category: category, Rate: stationMetric(row["rate"], "ratio", false), Count: stationV2HiddenMetric(row["count"], "requests")}
		if ignored, ok := row["ignored"].(bool); ok {
			item.Ignored = &ignored
		}
		out.ErrorBreakdown = append(out.ErrorBreakdown, item)
	}
}

func stationKnownErrorCategory(category string) bool {
	switch category {
	case "content_policy", "authentication", "context_limit", "invalid_request", "model_unsupported", "group_access", "quota_or_balance", "account_pool_unavailable", "rate_or_capacity", "timeout", "transport_or_stream", "upstream_forbidden", "not_found", "client_cancelled", "upstream_5xx", "internal", "other":
		return true
	}
	return false
}

func selectSubV1Monitor(payload map[string]any, group, model string) (string, map[string]any) {
	var id string
	var selected map[string]any
	for _, value := range stationRows(stationObject(payload["data"])["items"]) {
		row := stationObject(value)
		if stationString(row, "group_name") != group {
			continue
		}
		matches := stationString(row, "primary_model") == model
		for _, extra := range stationRows(row["extra_models"]) {
			if stationString(stationObject(extra), "model") == model {
				matches = true
			}
		}
		if !matches {
			continue
		}
		next, ok := stationPositiveID(row["id"])
		if !ok || selected != nil {
			return "", nil
		}
		id, selected = next, row
	}
	return id, selected
}

func stationProbeStatus(value any) string {
	text, _ := value.(string)
	switch text {
	case "operational", "degraded", "failed", "error", "down", "unknown":
		return text
	default:
		return ""
	}
}

func projectSubV1StationPerformance(out *StationPerformance, payload, listRow map[string]any, id string) {
	out.Adapter, out.Source = "sub_v1", "station_probe"
	out.HTTPStatus = 200
	out.Shape = "monitor_status"
	data := stationObject(payload["data"])
	actual, ok := stationPositiveID(data["id"])
	if !ok || actual != id || stationString(data, "group_name") != out.GroupName {
		out.Status, out.Reason = "shape_changed", "站方监控详情分组或编号不匹配"
		return
	}
	models, valid := stationList(data, "models")
	if !valid {
		out.Status, out.Reason = "shape_changed", "站方监控详情没有有效模型数组"
		return
	}
	for _, value := range models {
		row := stationObject(value)
		if stationString(row, "model") != out.Model {
			continue
		}
		out.HTTPStatus = 200
		out.Metrics = stationFields(row, map[string]string{"latest_latency_ms": "ms", "availability_7d": "percent", "availability_15d": "percent", "availability_30d": "percent", "avg_latency_7d_ms": "ms"}, false)
		out.Metrics["request_count"] = StationMetric{Unit: "requests", Reason: "本站主动探测未公开真实请求样本量"}
		out.LatestStatus = stationProbeStatus(row["latest_status"])
		out.Window["basis"] = "站方最近7/15/30天既有探测"
		if stationString(listRow, "primary_model") == out.Model {
			out.Metrics["primary_ping_latency_ms"] = stationMetric(listRow["primary_ping_latency_ms"], "ms", false)
			for _, item := range stationRows(listRow["timeline"]) {
				point := stationObject(item)
				if at, ok := stationTimestamp(point["checked_at"]); ok {
					out.Series = append(out.Series, StationPerformancePoint{Time: at, Metrics: stationFields(point, map[string]string{"latency_ms": "ms", "ping_latency_ms": "ms"}, false), Status: stationProbeStatus(point["status"])})
				}
			}
		}
		stationSortSeries(out)
		completeMonitorProbeRow(out)
		return
	}
	out.Status, out.Reason = "no_data", "监控详情未返回所选模型"
}

func completeMonitorProbeRow(out *StationPerformance) {
	out.Status = "ok"
	if out.LatestStatus != "" && out.LatestStatus != "unknown" || len(out.Series) > 0 {
		return
	}
	for _, metric := range out.Metrics {
		if metric.Value != nil && *metric.Value > 0 {
			return
		}
	}
	// Standard V1 initializes availability to zero before any probe has
	// happened. Keep the reported value without suggesting a real 0% sample.
	stationMarkNoData(out, "站方未返回可确认的既有探测统计")
}

// The V1 directory is already the ordinary-user monitor view; all labels and
// models are retained without treating free-form labels as billing group IDs.
func projectSubV1Directory(out *StationPerformance, payload map[string]any) []StationPerformance {
	out.Adapter, out.Shape, out.Source, out.HTTPStatus = "sub_v1", "monitor_list", "station_probe", 200
	items, valid := stationList(stationObject(payload["data"]), "items")
	if !valid {
		out.Status, out.Reason = "shape_changed", "站方未返回有效的监控目录数组"
		return []StationPerformance{*out}
	}
	var rows []StationPerformance
	for _, value := range items {
		monitor := stationObject(value)
		id, _ := stationPositiveID(monitor["id"])
		part := stationRow(*out)
		part.Scope, part.MonitorID, part.MonitorName, part.MonitorProvider = "monitor_model", id, stationString(monitor, "name"), stationString(monitor, "provider")
		part.GroupName = stationString(monitor, "group_name")
		part.Model, part.ModelRole = stationString(monitor, "primary_model"), "primary"
		if part.Model != "" {
			part.LatestStatus = stationProbeStatus(monitor["primary_status"])
			part.Metrics = stationFields(monitor, map[string]string{"primary_latency_ms": "ms", "primary_ping_latency_ms": "ms", "availability_7d": "percent"}, false)
			part.Window["basis"] = "站方最近7天既有探测"
			for _, value := range stationRows(monitor["timeline"]) {
				point := stationObject(value)
				if at, ok := stationTimestamp(point["checked_at"]); ok {
					part.Series = append(part.Series, StationPerformancePoint{Time: at, Metrics: stationFields(point, map[string]string{"latency_ms": "ms", "ping_latency_ms": "ms"}, false), Status: stationProbeStatus(point["status"])})
				}
			}
			stationSortSeries(&part)
			part.Metrics["request_count"] = StationMetric{Unit: "requests", Reason: "本站主动探测未公开真实请求样本量"}
			completeMonitorProbeRow(&part)
			rows = append(rows, part)
		}
		for _, value := range stationRows(monitor["extra_models"]) {
			extra := stationObject(value)
			model := stationString(extra, "model")
			if model == "" {
				continue
			}
			additional := stationRow(*out)
			additional.Scope, additional.MonitorID, additional.MonitorName, additional.MonitorProvider = "monitor_model", id, stationString(monitor, "name"), stationString(monitor, "provider")
			additional.GroupName, additional.Model, additional.ModelRole = stationString(monitor, "group_name"), model, "extra"
			additional.LatestStatus = stationProbeStatus(extra["status"])
			additional.Window["basis"] = "站方最近一次既有探测"
			additional.Metrics = stationFields(extra, map[string]string{"latency_ms": "ms"}, false)
			additional.Metrics["availability_7d"] = StationMetric{Unit: "percent", Reason: "目录未返回附模型可用率，可请求该监控详情"}
			additional.Metrics["request_count"] = StationMetric{Unit: "requests", Reason: "本站主动探测未公开真实请求样本量"}
			completeMonitorProbeRow(&additional)
			rows = append(rows, additional)
		}
	}
	if len(rows) == 0 {
		if len(items) == 0 {
			out.Status, out.Reason = "no_data", "站方监控目录为空（0个项目）"
		} else {
			out.Status, out.Reason = "shape_changed", fmt.Sprintf("站方返回%d个监控项目，但缺少可识别的主模型或附模型名称", len(items))
		}
		return []StationPerformance{*out}
	}
	return rows
}

// addStationQuota copies only defined ordinary-user quota fields.
func addStationQuota(rows []StationPerformance, payload map[string]any) {
	for _, value := range stationRows(stationObject(payload["data"])["items"]) {
		monitor := stationObject(value)
		id, _ := stationPositiveID(monitor["id"])
		quota := stationObject(monitor["latest_quota"])
		if quota == nil || id == "" {
			continue
		}
		safe := map[string]any{}
		for _, key := range []string{"source", "currency", "plan_level", "fetched_at"} {
			if v, ok := quota[key].(string); ok && SafeAIBusinessLabel(v) {
				safe[key] = v
			}
		}
		for _, key := range []string{"success", "balance_low", "credential_invalid"} {
			if v, ok := quota[key].(bool); ok {
				safe[key] = v
			}
		}
		if n := readNumber(quota["balance"]); n != nil {
			safe["balance"] = *n
		}
		var tiers []map[string]any
		for _, raw := range stationRows(quota["tiers"]) {
			tier := stationObject(raw)
			projected := map[string]any{}
			for _, key := range []string{"window", "label", "reset_at"} {
				if v, ok := tier[key].(string); ok && SafeAIBusinessLabel(v) {
					projected[key] = v
				}
			}
			for _, key := range []string{"used_percent", "used", "limit"} {
				if n := readNumber(tier[key]); n != nil {
					projected[key] = *n
				}
			}
			if len(projected) > 0 {
				tiers = append(tiers, projected)
			}
		}
		if len(tiers) > 0 {
			safe["tiers"] = tiers
		}
		for i := range rows {
			if rows[i].MonitorID == id && rows[i].ModelRole == "primary" {
				if rows[i].Health == nil {
					rows[i].Health = map[string]any{}
				}
				rows[i].Health["quota"] = safe
			}
		}
	}
}
