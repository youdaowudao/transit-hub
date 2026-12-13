package engine

import (
	"context"
	"github.com/kiss-kedaya/chanshui/internal/api"
	"github.com/kiss-kedaya/chanshui/internal/blacklist"
	"github.com/kiss-kedaya/chanshui/internal/gateway"
	"github.com/kiss-kedaya/chanshui/internal/hub/questions"
	"github.com/kiss-kedaya/chanshui/internal/hub/store"
)

func blockedRun(ctx context.Context, s *store.Store, o store.Owner, id, model string, snap store.Snapshot, entry blacklist.Entry, scoringVersion string) error {
	if err := s.BeginRun(ctx, o, id); err != nil {
		return err
	}
	results := map[string]itemResult{}
	cursor := ""
	for {
		page, err := s.ListItems(ctx, o, id, store.Filters{Cursor: cursor, Limit: 5})
		if err != nil {
			return err
		}
		for _, item := range page.Items {
			if item.Status != "queued" {
				continue
			}
			if err = s.BeginItem(ctx, o, id, item.ItemID); err != nil {
				return err
			}
			r := itemResult{Judgment: questions.Judgment{Status: "reference", Reason: "命中上游作假名单，本次没有向该地址发送检测请求。"}, Evidence: map[string]any{"status": "blocked", "domain": entry.Domain, "source": "kiss-kedaya/chanshui v0.1.99", "reason": entry.Reason}}
			if err = s.SaveItem(ctx, o, id, item.ItemID, "done", r, 0); err != nil {
				return err
			}
			results[item.ItemID] = r
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	summary := summarizeForVersion(snap.Questions, results, model, scoringVersion, true)
	summary["complete"], summary["totalScore"], summary["blacklist"], summary["upstreamVersion"] = true, 0, entry, snap.UpstreamVersion
	total := asMap(summary["total"])
	total["score"], total["complete"], total["reason"] = 0, true, "名单判零、未发检测请求。名单来自上游调查，并非本次模型实测。"
	parts := slice(total["parts"])
	for i, raw := range parts {
		p := asMap(raw)
		p["points"], p["contribution"], p["known"] = 0, 0, true
		parts[i] = p
	}
	total["parts"], summary["parts"] = parts, parts
	summary["total"] = total
	v := asMap(summary["verdict"])
	delete(v, "channel")
	delete(v, "capability")
	v["total"], v["usage"], v["blacklist"] = total, gateway.UsageSnapshot{}, entry
	v["anticheat"] = api.AntiCheatVerdict{Detected: true, ConfirmedCount: 1, Summary: "名单判零、未发检测请求", Signals: []api.AntiCheatSignal{{Code: "domain_blocked_zero_score", Section: "all", Title: "命中上游作假名单", Detail: entry.Domain + "：" + entry.Reason}}}
	summary["verdict"] = v
	return s.Finish(ctx, o, id, "done", summary, map[string]any{})
}
func slice(v any) []any { a, _ := v.([]any); return a }
