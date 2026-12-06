package engine

import (
	"encoding/json"
	"github.com/kiss-kedaya/chanshui/internal/gateway"
)

func savedUsage(summary map[string]any) gateway.UsageSnapshot {
	v := asMap(summary["verdict"])["usage"]
	if summary["singleAsk"] == true {
		v = summary["usage"]
	}
	raw, _ := json.Marshal(v)
	var u gateway.UsageSnapshot
	_ = json.Unmarshal(raw, &u)
	if n, ok := summary["attempts"].(float64); ok && int(n) > u.Requests {
		u.Requests = int(n)
	}
	return u
}
func addUsage(base, cur gateway.UsageSnapshot, requests int) gateway.UsageSnapshot {
	cur.InputTokens += base.InputTokens
	cur.OutputTokens += base.OutputTokens
	cur.CacheReadTokens += base.CacheReadTokens
	cur.CacheWriteTokens += base.CacheWriteTokens
	cur.TotalTokens = cur.InputTokens + cur.OutputTokens + cur.CacheReadTokens + cur.CacheWriteTokens
	cur.KnownRequests += base.KnownRequests
	cur.Requests = base.Requests + requests
	return cur
}
func attachUsage(summary map[string]any, u gateway.UsageSnapshot, single bool) {
	if single {
		summary["usage"] = u
		return
	}
	v := asMap(summary["verdict"])
	if v == nil {
		v = map[string]any{}
		summary["verdict"] = v
	}
	v["usage"] = u
	summary["verdict"] = v
}
