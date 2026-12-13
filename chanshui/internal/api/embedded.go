package api

import (
	"context"
	"database/sql"
	"fmt"
	"slices"

	"github.com/kiss-kedaya/chanshui/internal/fingerprint"
	"github.com/kiss-kedaya/chanshui/internal/gateway"
	"github.com/kiss-kedaya/chanshui/internal/history"
	"github.com/kiss-kedaya/chanshui/internal/iq"
	"github.com/kiss-kedaya/chanshui/internal/thinking"
)

const (
	UpstreamVersion    = "e24ff8b01c1aa16863575766c8fceb5e36c8406e"
	upstreamVersion106 = "5322846049ec9c41f93c42f069223a2b73a85281"
	upstreamVersion100 = "360b505a4f4e35473288371e04592206db391d22"
	upstreamVersion99  = "2023b9ea39b9b10f965d32f236d8a8d461164956"
)

func SingleAskVersions() []string {
	return []string{upstreamVersion99, upstreamVersion100, upstreamVersion106, UpstreamVersion}
}

func SupportsSingleAskVersion(version string) bool {
	return slices.Contains(SingleAskVersions(), version)
}

const (
	DefaultScoringVersion     = "2026-10-02-v6-total"
	HubScoringVersion         = "2026-12-05-v11-hub"
	HubScoringVersionV12      = "2026-12-09-v12-hub"
	HubScoringVersionV13      = "2026-12-09-v13-hub"
	HubScoringVersionV14      = "2026-12-10-v14-hub"
	HubScoringVersionV15      = "2026-12-13-v15-hub"
	HubCachePendingReason     = "缓存尚未确认。可以展开本项查看缺少的回包字段或未完成的轮次，本次报告的总分也暂未确认。"
	HubCacheUnconfirmedReason = "缓存读写尚未确认，总分暂不公布；详情见下方「缓存读写验证」，确认后总分会更新。"
)

func HubScoringVersions() []string {
	return []string{HubScoringVersion, HubScoringVersionV12, HubScoringVersionV13, HubScoringVersionV14, HubScoringVersionV15}
}

func SupportsHubScoringVersion(version string) bool {
	return slices.Contains(HubScoringVersions(), version)
}

func UsesHubV12ProbeRules(version string) bool {
	return version == HubScoringVersionV12 || version == HubScoringVersionV13 || UsesHubV14Scoring(version)
}

// UsesHubV14Scoring includes reports retaining partial points and clearing unfinished scores.
func UsesHubV14Scoring(version string) bool {
	return version == HubScoringVersionV14 || version == HubScoringVersionV15
}

// ProbeRunner exposes the original probes without starting Server's HTTP API,
// worker queue or history cleanup. The caller owns the existing database.
type ProbeRunner struct{ server *Server }

func NewProbeRunner(ctx context.Context, db *sql.DB, autoSync bool) (*ProbeRunner, error) {
	bank, err := fingerprint.LoadBank()
	if err != nil {
		return nil, err
	}
	ctx, stop := context.WithCancel(ctx)
	s := &Server{ctx: ctx, stop: stop, bank: bank, store: history.RuntimeStore(db)}
	s.loadCachedBank()
	if autoSync {
		s.startBankSync()
	}
	return &ProbeRunner{server: s}, nil
}
func (r *ProbeRunner) Close() { r.server.stop(); r.server.wg.Wait() }
func (r *ProbeRunner) Question(ctx context.Context, g gateway.Client, q Request, item iq.Question, scoringVersion string) (QuestionResult, error) {
	return r.server.askQuestion(ctx, g, q, item, SupportsHubScoringVersion(scoringVersion))
}
func (r *ProbeRunner) Numeric(ctx context.Context, g gateway.Client, q Request) (any, []int, error) {
	if !g.UseV12ProbeRules {
		evidence, err := r.server.numeric(ctx, g, q)
		return evidence, nil, err
	}
	// An empty, non-nil list still opts into the V12 rules. These indices
	// belong to the current run and do not appear in the report evidence.
	completeSamples := []int{}
	evidence, err := r.server.numericWithCompleteSamples(ctx, g, q, &completeSamples)
	return evidence, completeSamples, err
}

func completeNumericMessages(m gateway.Metrics, usable bool) bool {
	return usable && m.Err == "" && m.Protocol == "messages" && !m.StreamExpected && m.Status == 200 &&
		m.StopReason == "end_turn" && m.RefusalCategory == "" && !slices.Contains(m.Blocks, "refusal")
}
func (r *ProbeRunner) Thinking(ctx context.Context, g gateway.Client, q Request) (any, error) {
	v, e := thinking.Check(ctx, thinkAdapter{g, q.Timeout}, q.Model)
	if e != nil {
		return map[string]string{"error": e.Error(), "reason": "请求失败，不能据此判定思考被清空"}, e
	}
	return v, nil
}
func VisionResult(item iq.Question, v QuestionResult, err error) map[string]any {
	return visionResult(item, v, err)
}
func AssembleVerdict(v Verdict, paper []iq.Question, answers map[string]QuestionResult, model string, selected map[string]bool) Verdict {
	if v.ScoringVersion == "" {
		v.ScoringVersion = DefaultScoringVersion
	}
	var lines []QuestionResult
	v.IQ, lines = aggregateIQ(paper, answers, SupportsHubScoringVersion(v.ScoringVersion))
	if UsesHubV14Scoring(v.ScoringVersion) {
		// A failed applicable question still occupies its original share of the paper.
		if m, ok := v.IQ.(map[string]any); ok && m["score"] == nil {
			m["score"] = 0
		}
	}
	v.Integrity = buildIntegrity(v, lines, model, selected)
	v.Total = buildTotalFor(v, model, selected)
	return v
}
func aggregateIQ(paper []iq.Question, answers map[string]QuestionResult, countHalf bool) (any, []QuestionResult) {
	items := []iq.QItem{}
	lines := []QuestionResult{}
	complete := true
	answered := 0
	for _, item := range paper {
		if item.ID == "vision" {
			continue
		}
		v := answers[item.ID]
		if v.ID == "" {
			v = QuestionResult{ID: item.ID, Title: item.Title, Max: item.MaxScore, Error: "请求未完成", Tags: []string{}}
		}
		if v.Error != "" && !v.Skipped {
			complete = false
		}
		if v.Error == "" && !v.Skipped {
			answered++
		}
		lines = append(lines, v)
		if v.Skipped {
			continue
		}
		items = append(items, iq.QItem{ID: v.ID, Title: v.Title, Max: v.Max, Earned: v.Earned, Half: v.Half, Tags: v.Tags})
	}
	if len(lines) > 0 {
		var score iq.IQResult
		var note string
		if countHalf {
			score = iq.ScoreEarned(items)
			note = "百分制按各题实际得到的分数计算。逐题可以查看得分、半分和保留的模型回答。"
		} else {
			score = iq.Score(items)
			note = fmt.Sprintf("当前卷面 %d；半分仅在卷面展示，不进入百分制通过分。失败请求标记未完成，但已答题目照常计分，不伪装为模型答错。", score.Max)
		}
		var validScore any
		if answered > 0 {
			validScore = score.Score
		}
		return map[string]any{"score": validScore, "max": 100, "paper_max": score.Max, "complete": complete, "per_question": lines, "note": note}, lines
	}
	return nil, lines
}

func (r *ProbeRunner) BankStats() map[string]any { return r.server.bankStats() }
