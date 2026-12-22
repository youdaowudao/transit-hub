package ai_call

import (
	"encoding/json"
	"math/big"
	"strings"
	"time"
)

// Both source counts must share the same explicit time interval. This keeps
// relative and calendar queries comparable even when source calls finish at
// different times, and permits identical queries in a batch to reuse them.
func planMainSuccessRate(item mainQueryItem, now time.Time) (mainQueryPlan, error) {
	p := mainQueryPlan{}
	values, err := mainFilterValues(item, "account_id group_id platform model "+mainOpsWindow+" "+mainDateFilters, 0)
	if err != nil {
		return p, err
	}
	if err = mainRequired(values, "account_id"); err != nil {
		return p, err
	}
	window, err := mainWindow(values, "ops", "ops", now)
	if err != nil {
		return p, err
	}
	if values.Has("start_date") {
		loc, _ := time.LoadLocation(values.Get("timezone"))
		start, _ := time.ParseInLocation(time.DateOnly, values.Get("start_date"), loc)
		end, _ := time.ParseInLocation(time.DateOnly, values.Get("end_date"), loc)
		end = end.AddDate(0, 0, 1)
		if end.After(now) {
			end = now.In(loc)
		}
		values.Set("start_time", start.Format(time.RFC3339Nano))
		values.Set("end_time", end.Format(time.RFC3339Nano))
		values.Del("start_date")
		values.Del("end_date")
	} else if values.Has("time_range") {
		durationText := values.Get("time_range")
		switch durationText {
		case "7d":
			durationText = "168h"
		case "30d":
			durationText = "720h"
		}
		duration, _ := time.ParseDuration(durationText) // mainWindow verified the source enum.
		values.Set("start_time", now.Add(-duration).Format(time.RFC3339Nano))
		values.Set("end_time", now.Format(time.RFC3339Nano))
		values.Del("time_range")
	}
	start, end, err := mainExactWindow(values, "ops", now)
	if err != nil {
		return p, err
	}
	window["start_time"], window["end_time"] = start.Format(time.RFC3339Nano), end.Format(time.RFC3339Nano)
	p.Window = window
	values.Del("timezone") // the source now receives exact, offset-aware times.
	values.Set("page", "1")
	values.Set("page_size", "1")
	for _, kind := range strings.Fields("success error") {
		values.Set("kind", kind)
		p.add("/ops/requests", "requestCount", values)
	}
	return p, nil
}

func aggregateMainSuccessRate(parts []mainQueryPart) mainObject {
	out := mainObject{"success_count": nil, "failure_count": nil, "total_count": nil, "success_rate": nil, "success_rate_unit": "percent", "basis": "主站终态请求记录：成功用量行与最终HTTP/流式错误行；排除恢复后的2xx上游错误记录", "model_filter_source": "主站请求记录 model 字段"}
	var success, failure *big.Int
	for _, part := range parts {
		count, ok := mainInteger(mainGet(part.Value, "total"))
		if !ok || count.Sign() < 0 {
			continue
		}
		switch mainGet(part.Value, "kind") {
		case "success":
			success = count
			out["success_count"] = json.Number(count.String())
		case "error":
			failure = count
			out["failure_count"] = json.Number(count.String())
		}
	}
	if success == nil || failure == nil {
		return out
	}
	total := new(big.Int).Add(success, failure)
	out["total_count"] = json.Number(total.String())
	if total.Sign() > 0 {
		percentage := new(big.Rat).SetFrac(new(big.Int).Mul(success, big.NewInt(100)), total)
		out["success_rate"] = json.Number(percentage.FloatString(8))
	}
	return out
}
