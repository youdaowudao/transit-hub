package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/kiss-kedaya/chanshui/internal/api"
	"github.com/kiss-kedaya/chanshui/internal/hub/questions"
)

// absorbDefaultsV9 replaces only the explicitly authorized built-ins, once.
// Revision is kept outside definition_json, just as SaveQuestion stores it.
func absorbDefaultsV9(ctx context.Context, conn *sql.Conn) error {
	for _, q := range questions.Presets() {
		if !(q.Kind == "iq" && q.ID != "Q10") && q.ID != "cache" && q.Kind != "claude_deep" && q.Kind != "cache_force" && q.Kind != "token_inflation" && q.Kind != "deepseek_official" && q.Kind != "kimi_kvv" {
			continue
		}
		raw, err := json.Marshal(q)
		if err != nil {
			return err
		}
		_, err = conn.ExecContext(ctx, `INSERT INTO hub_questions(user_id,workspace_id,question_id,definition_json,revision)
   SELECT user_id,workspace_id,?,?,1 FROM hub_settings WHERE true
   ON CONFLICT(user_id,workspace_id,question_id) DO UPDATE SET definition_json=excluded.definition_json,revision=hub_questions.revision+1`, q.ID, string(raw))
		if err != nil {
			return err
		}
	}
	rows, err := conn.QueryContext(ctx, `SELECT user_id,workspace_id,definition_json FROM hub_questions ORDER BY user_id,workspace_id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	scopes := map[Owner][]questions.Definition{}
	for rows.Next() {
		var o Owner
		var raw string
		if err = rows.Scan(&o.UserID, &o.WorkspaceID, &raw); err != nil {
			return err
		}
		var q questions.Definition
		if err = json.Unmarshal([]byte(raw), &q); err != nil {
			return err
		}
		if q.Enabled {
			scopes[o] = append(scopes[o], q)
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	for o, defs := range scopes {
		iqCount, total := 0, len(defs)
		full := questions.MatchesModelDefinitions(defs)
		for _, q := range defs {
			if q.Kind == "iq" {
				iqCount++
			}
			if full && questions.IsModelAddition(q.ID) {
				total--
			}
		}
		if iqCount > 32 || total > 128 {
			return fmt.Errorf("工作区 %s/%s 更新后启用推理题%d道（上限32），普通检测项%d项（上限128），请先减少独立启用项后重试", o.UserID, o.WorkspaceID, iqCount, total)
		}
	}
	return nil
}

const legacyReadOnlyMessage = "这是升级前的报告，保留原题和原分数；如需新版检测，请新建一份。原报告没有改动，未发送请求。"

func writableReportVersion(snapshotRaw, summaryRaw string) bool {
	var snap Snapshot
	if json.Unmarshal([]byte(snapshotRaw), &snap) != nil {
		return false
	}
	if snap.SingleAsk != nil {
		return api.SupportsSingleAskVersion(snap.UpstreamVersion)
	}
	var v struct {
		Verdict struct {
			Version string `json:"scoring_version"`
		} `json:"verdict"`
		Blocked any `json:"blacklist"`
	}
	if json.Unmarshal([]byte(summaryRaw), &v) != nil || v.Blocked != nil {
		return false
	}
	return api.SupportsHubScoringVersion(v.Verdict.Version)
}

// ClearV14FinalScore hides the final number before a new execution finishes
// normally. It intentionally retains the actually saved section points and
// leaves every earlier scoring version on its original persistence path.
func ClearV14FinalScore(summary map[string]any) {
	clearTotal := func(value any) map[string]any {
		total, _ := value.(map[string]any)
		if total == nil {
			total = map[string]any{"max": 100, "parts": []any{}}
		}
		total["score"], total["complete"] = nil, false
		total["reason"] = "本轮未正常结束，已保存的子项结果保留。"
		return total
	}
	switch verdict := summary["verdict"].(type) {
	case api.Verdict:
		if !api.UsesHubV14Scoring(verdict.ScoringVersion) {
			return
		}
		verdict.Total = clearTotal(verdict.Total)
		summary["verdict"] = verdict
	case map[string]any:
		version, _ := verdict["scoring_version"].(string)
		if !api.UsesHubV14Scoring(version) {
			return
		}
		verdict["total"] = clearTotal(verdict["total"])
		if version == api.HubScoringVersionV15 {
			delete(verdict, "channel")
			delete(verdict, "capability")
		}
	default:
		return
	}
	delete(summary, "astraVideo")
	summary["total"] = clearTotal(summary["total"])
	summary["totalScore"], summary["complete"] = nil, false
}

func clearRetryScoreParts(summary map[string]any, kinds map[string]bool) {
	verdict, _ := summary["verdict"].(map[string]any)
	for _, parent := range []map[string]any{summary, verdict} {
		if parent == nil {
			continue
		}
		total, _ := parent["total"].(map[string]any)
		groups := []any{parent["parts"]}
		if total != nil {
			groups = append(groups, total["parts"])
		}
		for _, list := range groups {
			parts, _ := list.([]any)
			for _, raw := range parts {
				p, _ := raw.(map[string]any)
				key, _ := p["key"].(string)
				if kinds[key] {
					p["known"], p["points"], p["contribution"] = false, 0, 0
					if total != nil {
						total["complete"], total["score"] = false, nil
					}
					summary["totalScore"] = nil
				}
			}
		}
	}
	for key := range kinds {
		delete(verdict, key)
	}
	if ac, ok := verdict["anticheat"].(map[string]any); ok {
		signals, _ := ac["signals"].([]any)
		kept := []any{}
		parts := map[string]bool{}
		for _, raw := range signals {
			sig, _ := raw.(map[string]any)
			section, _ := sig["section"].(string)
			if !kinds[section] {
				kept = append(kept, raw)
				parts[section] = true
			}
		}
		names := []string{}
		for part := range parts {
			names = append(names, part)
		}
		ac["signals"], ac["confirmed_count"], ac["detected"], ac["penalized_parts"] = kept, len(kept), len(kept) > 0, names
	}
}

func readOnlyReportMessage(summary string) string {
	var saved map[string]any
	if json.Unmarshal([]byte(summary), &saved) == nil && saved["blacklist"] != nil {
		return "此报告命中上游作假名单，按名单规则判0分且未发送检测请求；不能补测或人工改判，原报告没有改动。"
	}
	return legacyReadOnlyMessage
}
