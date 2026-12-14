package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kiss-kedaya/chanshui/internal/api"
	"github.com/kiss-kedaya/chanshui/internal/blacklist"
	"github.com/kiss-kedaya/chanshui/internal/cachecheck"
	"github.com/kiss-kedaya/chanshui/internal/capability"
	"github.com/kiss-kedaya/chanshui/internal/gateway"
	"github.com/kiss-kedaya/chanshui/internal/hub/astravideo"
	"github.com/kiss-kedaya/chanshui/internal/hub/prefixcheck"
	"github.com/kiss-kedaya/chanshui/internal/hub/questions"
	"github.com/kiss-kedaya/chanshui/internal/hub/store"
	"github.com/kiss-kedaya/chanshui/internal/inject"
	"github.com/kiss-kedaya/chanshui/internal/iq"
	"github.com/kiss-kedaya/chanshui/internal/knowledge"
	"github.com/kiss-kedaya/chanshui/internal/thinking"
)

type Config struct {
	DisableBankSync bool
	runner          *api.ProbeRunner
	singleAsk       *api.SingleAskInput
	conversation    *conversationState
	dependencies    *dependencyState
	isRetry         bool
	Deployment      Deployment
	Transport       http.RoundTripper
	Notify          func(string, map[string]any)
}
type itemResult struct {
	AntiCheat              api.HubAntiCheatEvidence `json:"anticheat,omitempty"`
	Recognized             bool                     `json:"recognized,omitempty"`
	Answer                 string                   `json:"answer,omitempty"`
	ThinkingText           string                   `json:"thinkingText,omitempty"`
	Error                  string                   `json:"error,omitempty"`
	Judgment               questions.Judgment       `json:"judgment"`
	ManualJudgment         bool                     `json:"-"`
	Metrics                *gateway.Metrics         `json:"metrics,omitempty"`
	Evidence               any                      `json:"evidence,omitempty"`
	Attempts               int                      `json:"attempts"`
	RunRequests            *int                     `json:"runRequests,omitempty"`
	AutoRetries            *int                     `json:"autoRetries,omitempty"`
	Ms                     int64                    `json:"ms"`
	completeNumericSamples []int
	scoringPending         bool
}

func clean(value any, secrets ...string) any {
	raw, e := json.Marshal(value)
	if e != nil {
		return map[string]any{"error": "结果无法编码，请查看本次检测诊断"}
	}
	var v any
	if e = json.Unmarshal(raw, &v); e != nil {
		return nil
	}
	redact := func(text string) string {
		for _, secret := range secrets {
			text = gateway.RedactSecret(text, secret)
		}
		return text
	}
	var visit func(any, bool) any
	visit = func(v any, dynamicKeys bool) any {
		switch x := v.(type) {
		case string:
			return redact(x)
		case map[string]any:
			out := make(map[string]any, len(x))
			for key, value := range x {
				safeKey := key
				if dynamicKeys {
					safeKey = redact(key)
					if safeKey != key {
						// The replacement must not overwrite another observed field.
						if _, collision := x[safeKey]; collision {
							continue
						}
						if _, collision := out[safeKey]; collision {
							continue
						}
					}
				}
				// Saved evidence uses service-generated field names. A tool's
				// argument object comes from the upstream, including its keys.
				out[safeKey] = visit(value, dynamicKeys || key == "arguments")
			}
			return out
		case []any:
			for i, value := range x {
				x[i] = visit(value, dynamicKeys)
			}
		}
		return v
	}
	return visit(v, false)
}

func cleanRunItem(result itemResult, key, scoringVersion string) any {
	cleaned := clean(result, key)
	restoreStrictnessIdentity(result.Evidence, cleaned, scoringVersion == api.HubScoringVersionV13 || api.UsesHubV14Scoring(scoringVersion))
	if api.UsesHubV14Scoring(scoringVersion) {
		restoreV14LocalCheckIdentity(result.Evidence, cleaned)
	}
	root, _ := cleaned.(map[string]any)
	if scoringVersion == api.HubScoringVersionV15 {
		restoreV15Evidence(result.Evidence, root)
	}
	if api.SupportsHubScoringVersion(scoringVersion) {
		switch result.Judgment.Status {
		case "known", "unknown", "not_applicable", "reference", "unreviewed":
			if judgment, ok := root["judgment"].(map[string]any); ok {
				judgment["status"] = result.Judgment.Status
			}
		}
	}
	if api.UsesHubV12ProbeRules(scoringVersion) && len(result.AntiCheat.Signals) > 0 {
		if signals, ok := root["anticheat"].(map[string]any); ok {
			restoreNumericSignalKeys(result.AntiCheat, signals)
		}
	}
	return cleaned
}

type itemAttemptContextKey struct{}
type itemAttempts struct {
	ID          string
	Count       atomic.Int64
	AutoRetries atomic.Int64
}

func (item *itemAttempts) setCounts(result *itemResult, v15 bool) {
	requests := int(item.Count.Load())
	result.Attempts = requests
	if v15 && (requests > 0 || result.Judgment.Status != "not_applicable" && result.Judgment.Status != "not_asked") {
		retries := int(item.AutoRetries.Load())
		result.RunRequests, result.AutoRetries = &requests, &retries
	}
}

// Keep wait notifications within 256 lines of at most 80 bytes, leaving
// the rest of the 512 KiB budget for normal lifecycle and item events.
type runOutput struct {
	mu    sync.Mutex
	write func(string, map[string]any)
	waits int
}

func (out *runOutput) send(event string, data map[string]any) {
	if out.write == nil {
		return
	}
	out.mu.Lock()
	defer out.mu.Unlock()
	if event == "retry-wait" || event == "retry-limit-wait" {
		if out.waits >= 256 {
			return
		}
		out.waits++
	}
	out.write(event, data)
}

func (out *runOutput) wait(untilMs int64, limited bool) {
	event := "retry-wait"
	if limited {
		event = "retry-limit-wait"
	}
	out.send(event, map[string]any{"untilMs": untilMs})
}

func RunOne(ctx context.Context, s *store.Store, o store.Owner, id string, c Credential, cfg Config) error {
	if e := validateCredential(c); e != nil {
		return e
	}
	report, snap, e := s.LoadRun(ctx, o, id)
	if e != nil {
		return e
	}
	if report.BaseURL != "" && (c.BaseURL != report.BaseURL || c.Protocol != report.Protocol) {
		return store.Fail(409, "账号上游地址或协议与报告创建时不一致，未发送检测请求", "context")
	}
	if report.Status != "queued" {
		return store.Fail(409, "本次报告已受理或结束，不会重复调用模型", "run")
	}
	cfg.singleAsk = snap.SingleAsk
	cfg.isRetry = snap.Retry != nil
	if cfg.singleAsk != nil && (len(snap.Questions) != 1 || snap.Questions[0].Definition.ID != "custom:"+id) {
		return fmt.Errorf("单问单答快照不完整，未发送请求，请核查此记录")
	}
	if err := snap.Settings.Validate(); err != nil {
		return fmt.Errorf("本次报告的运行设置无效，未发送检测请求：%w", err)
	}
	var version struct {
		Verdict struct {
			Version string `json:"scoring_version"`
		} `json:"verdict"`
	}
	_ = json.Unmarshal(report.Summary.Summary, &version)
	scoringVersion := version.Verdict.Version
	current := api.SupportsHubScoringVersion(scoringVersion)
	if snap.SingleAsk != nil {
		current = api.SupportsSingleAskVersion(snap.UpstreamVersion)
	}
	if !current {
		return s.FinishInterrupted(ctx, o, id, map[string]any{"message": "这是升级前排队的报告，已保留原题和原分数并停止执行；请新建新版检测。", "step": "run", "operationResult": "not_started"})
	}
	if snap.SingleAsk == nil {
		if entry, blocked := blacklist.MatchHost(c.BaseURL); blocked {
			return blockedRun(ctx, s, o, id, report.Model, snap, entry, scoringVersion)
		}
	}
	runStarted := time.Now()
	ctx, cancel := context.WithTimeout(ctx, time.Duration(snap.Settings.TotalTimeoutSeconds)*time.Second)
	defer cancel()
	output := runOutput{write: cfg.Notify}
	retries := snap.Settings.Retries
	if cfg.singleAsk == nil {
		switch scoringVersion {
		case api.HubScoringVersionV13:
			retries = min(retries, 1)
			ctx = gateway.WithLogicalRetryPolicy(ctx, retries)
		case api.HubScoringVersionV14:
			retries = min(retries, 1)
			ctx = gateway.WithHubV14RetryPolicy(ctx, retries)
		case api.HubScoringVersionV15:
			retries = max(1, min(retries, 3))
			ctx = gateway.WithHubV15RetryPolicy(ctx, retries, output.wait)
		}
	}
	if e = s.BeginRun(ctx, o, id); e != nil {
		return e
	}
	var publishProgress func() error
	var progressFailure func(error)
	notify := func(event string, data map[string]any) {
		if event == "item-saved" && publishProgress != nil {
			if err := publishProgress(); err != nil {
				progressFailure(err)
				return
			}
		}
		output.send(event, data)
	}
	notify("accepted", map[string]any{"reportId": id})
	t, tr := NewTransport(snap.Settings.Concurrency, snap.Settings.MaxAttempts, cfg.Deployment.AllowPrivateTargets, cfg.Transport)
	defer tr.CloseIdleConnections()
	g := client(c, t, retries)
	g.UseV12ProbeRules = cfg.singleAsk == nil && api.UsesHubV12ProbeRules(scoringVersion)
	g.UseV15ProbeRules = cfg.singleAsk == nil && scoringVersion == api.HubScoringVersionV15
	g.Usage = &gateway.UsageTracker{}
	if snap.Settings.Protocol != "" {
		g.Mode = snap.Settings.Protocol
	}
	cfg.runner, e = api.NewProbeRunner(ctx, s.RuntimeDB(), !cfg.DisableBankSync && !cfg.Deployment.DisableBankSync)
	if e != nil {
		return e
	}
	defer cfg.runner.Close()
	var resultMu sync.Mutex
	var saveMu sync.Mutex
	itemResults := map[string]itemResult{}
	allowed := map[string]bool{}
	previousSummary := map[string]any{}
	_ = json.Unmarshal(report.Summary.Summary, &previousSummary)
	previousVerdict := asMap(previousSummary["verdict"])
	baseUsage := savedUsage(previousSummary)
	if scoringVersion == "" {
		scoringVersion = api.DefaultScoringVersion
	}
	cleanSummary := func(summary map[string]any) any {
		cleaned := clean(summary, c.Key)
		root, _ := cleaned.(map[string]any)
		if api.SupportsSingleAskVersion(snap.UpstreamVersion) {
			root["upstreamVersion"] = snap.UpstreamVersion
		}
		if cfg.singleAsk == nil && (api.SupportsHubScoringVersion(scoringVersion) || scoringVersion == api.DefaultScoringVersion) {
			restoreModelSummary(summary, root)
			if verdict, ok := root["verdict"].(map[string]any); ok {
				// Public rule identifiers are generated by this service, and must
				// survive even if a short credential happens to match part of one.
				verdict["scoring_version"] = scoringVersion
			}
			if api.SupportsHubScoringVersion(scoringVersion) {
				restoreScorePartKeys(summary, root)
			}
			if video, ok := summary["astraVideo"].(map[string]string); ok {
				root["astraVideo"] = video
			}
			if api.UsesHubV12ProbeRules(scoringVersion) {
				restoreSummaryNumericSignalKeys(summary, root)
			}
		}
		return cleaned
	}
	if _, ok := previousSummary["knowledge"].(map[string]any); !ok {
		previousSummary["knowledge"] = previousVerdict["knowledge"]
	}
	previousKnowledge := asMap(previousSummary["knowledge"])
	crossYear := hasCrossYearMethod(previousKnowledge)
	previousCrossYear := false
	if crossYear && !questions.MatchesCurrentKnowledge(snap.Questions) && !questions.MatchesModelKnowledge(snap.Questions) {
		previousCrossYear = questions.MatchesPreviousKnowledge(snap.Questions)
		crossYear = previousCrossYear
	}
	crossYearFirst := crossYear && snap.Retry == nil
	modelGroup := asMap(previousKnowledge["boundary_review"])["method"] == knowledge.ModelGroupMethod
	modelGroupFirst := modelGroup && snap.Retry == nil
	previousTiming := asMap(previousVerdict["timing"])
	number := func(v any) int64 {
		if f, ok := v.(float64); ok {
			return int64(f)
		}
		return 0
	}
	timing := func(done bool) *api.Timing {
		v := &api.Timing{StartedAt: runStarted.UTC().Format(time.RFC3339Nano), TotalMs: number(previousTiming["total_ms"]), Runs: int(number(previousTiming["runs"])) + 1}
		if done {
			v.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)
			v.LastRunMs = time.Since(runStarted).Milliseconds()
			v.TotalMs += v.LastRunMs
		}
		return v
	}
	cfg.dependencies = &dependencyState{answers: map[string]api.QuestionResult{}}
	if snap.Retry != nil {
		for _, itemID := range snap.Retry.ItemIDs {
			allowed[itemID] = true
		}
		cursor := ""
		for {
			page, err := s.ListItems(ctx, o, id, store.Filters{Cursor: cursor, Limit: 5})
			if err != nil {
				return err
			}
			for _, item := range page.Items {
				result, err := savedResult(item.Result)
				if err != nil {
					return fmt.Errorf("原报告题目%s的结果无法读取，未开始补测：%w", item.ItemID, err)
				}
				if item.Status != "done" {
					result.Judgment.Status = "unknown"
					result.scoringPending = !api.UsesHubV14Scoring(scoringVersion) || item.Status != "error"
				}
				if (crossYear || modelGroup) && item.Definition.Kind == "knowledge" && (item.Status == "queued" || item.Status == "running") {
					result.Answer, result.Error, result.Evidence = "", "", nil
				}
				result.Attempts = item.Attempts
				if item.Status == "done" && !allowed[item.ItemID] {
					cfg.dependencies.observe(questions.Generated{Definition: item.Definition, Prompt: item.Prompt, Expected: item.Expected, Seed: item.Seed}, result)
				}
				itemResults[item.ItemID] = compactResult(item.Definition.Kind, result)
			}
			if page.NextCursor == "" {
				break
			}
			cursor = page.NextCursor
		}
	}
	knowledgeSummary := map[string]any{"status": "not_selected"}
	if crossYearFirst || modelGroupFirst || (snap.Retry != nil && previousKnowledge != nil) {
		knowledgeSummary = previousKnowledge
	}
	pendingKnowledge := knowledgeSummary
	pendingBoundary := asMap(pendingKnowledge["boundary_review"])["reason"] == "retry_pending"
	fatalStorage := error(nil)
	failStorage := func(err error) {
		resultMu.Lock()
		if fatalStorage == nil {
			fatalStorage = err
		}
		resultMu.Unlock()
		cancel()
	}
	progressFailure = failStorage
	var progressMu sync.Mutex
	publishProgress = func() error {
		progressMu.Lock()
		defer progressMu.Unlock()
		resultMu.Lock()
		summary := summarizeForVersion(snap.Questions, itemResults, report.Model, scoringVersion, false)
		if cfg.singleAsk != nil {
			summary["singleAsk"] = true
			summary["verdict"] = map[string]any{}
			summary["totalScore"] = nil
			summary["iqScore"] = nil
			summary["total"] = nil
		}
		attachUsage(summary, addUsage(baseUsage, g.Usage.Snapshot(), int(t.Attempts.Load())), cfg.singleAsk != nil)
		summary["upstreamVersion"] = snap.UpstreamVersion
		summary["attempts"] = t.Attempts.Load()
		if snap.Retry != nil {
			summary["attempts"] = t.Attempts.Load() + int64(snap.Retry.AttemptsBefore)
		}
		publishedKnowledge := knowledgeSummary
		if pendingBoundary || crossYearFirst || modelGroupFirst {
			publishedKnowledge = pendingKnowledge
		}
		if cfg.singleAsk == nil && publishedKnowledge["boundary_review"] != nil {
			summary["knowledge"] = publishedKnowledge
		}
		if v, ok := summary["verdict"].(map[string]any); ok {
			v["protocol"] = g.Mode
			v["timing"] = timing(false)
			if publishedKnowledge["status"] != "not_selected" {
				v["knowledge"] = publishedKnowledge
			}
		}
		resultMu.Unlock()
		saveCtx, saveCancel := context.WithTimeout(context.WithoutCancel(ctx), 11*time.Second)
		defer saveCancel()
		return s.SaveProgress(saveCtx, o, id, cleanSummary(summary))
	}
	// The same client and endpoint are shared by the whole run. A confirmed
	// client restriction can arrive after the preflight, e.g. on a conversation
	// opener. Reject subsequent admissions before charging an attempt.
	var clientGate atomic.Pointer[string]
	if g.UseV15ProbeRules {
		g.AfterCall = func(_ context.Context, _ gateway.CallRequest, m gateway.Metrics, _ error) error {
			if m.Err != "" && (gateway.IsClientGateReply(m.Answer) || gateway.IsClaudeCodeClientGateText(m.Err) || gateway.IsCodexClientGateText(m.Err)) {
				reason := m.Err
				clientGate.CompareAndSwap(nil, &reason)
			}
			return nil
		}
	}
	t.BeforeAttempt = func(callCtx context.Context) error {
		if reason := clientGate.Load(); reason != nil {
			return fmt.Errorf("上游已明确限制客户端，本次请求未发送。%s", *reason)
		}
		item, ok := callCtx.Value(itemAttemptContextKey{}).(*itemAttempts)
		if !ok {
			return fmt.Errorf("检测请求没有对应题目，未发送上游请求")
		}
		if err := s.RecordAttempt(callCtx, o, id, item.ID); err != nil {
			if ctx.Err() == nil {
				failStorage(err)
			}
			return err
		}
		item.Count.Add(1)
		if g.UseV15ProbeRules && gateway.LogicalRequestAttempts(callCtx) > 0 {
			item.AutoRetries.Add(1)
		}
		return nil
	}
	var preflightOnce sync.Once
	preflightError, preflightNote := "", ""
	kinds := map[string]bool{}
	applicable := func(q questions.Generated) bool {
		needsResponses := q.Definition.Kind == "gpt_official" || q.Definition.Kind == questions.AstraVideo
		return questions.AppliesToModel(q.Definition, report.Model) && (!needsResponses || g.ProtocolFor(report.Model) == "responses")
	}
	for _, q := range snap.Questions {
		if applicable(q) {
			kinds[q.Definition.Kind] = true
		}
	}
	preflight := func(itemCtx context.Context, itemGateway gateway.Client) error {
		if snap.Retry != nil || cfg.singleAsk != nil || len(kinds) < 2 {
			return nil
		}
		preflightOnce.Do(func() {
			preflightError, preflightNote = cfg.runner.Preflight(itemCtx, itemGateway, api.Request{Model: report.Model, Timeout: snap.Settings.TimeoutSeconds})
		})
		if preflightError != "" {
			return fmt.Errorf("%s", preflightError)
		}
		return nil
	}
	if snap.Conversation {
		cfg.conversation = &conversationState{valid: true, runID: "initial"}
		if snap.Retry != nil {
			cfg.conversation.runID = snap.Retry.ID
		}
		for _, q := range snap.Questions {
			if isConversationQuestion(q.Definition, report.Model) && (snap.Retry == nil || allowed[q.Definition.ID]) {
				cfg.conversation.expected = append(cfg.conversation.expected, q.Definition.ID)
			}
		}
		if len(cfg.conversation.expected) == 0 {
			cfg.conversation = nil
		}
	}
	var itemSaved chan string
	if snap.Settings.MaxAttempts == 0 {
		itemSaved = make(chan string, len(snap.Questions))
	}
	execute := func(q questions.Generated) (itemResult, error) {
		if err := ctx.Err(); err != nil {
			return itemResult{}, err
		}
		item := &itemAttempts{ID: q.Definition.ID}
		itemCtx := context.WithValue(ctx, itemAttemptContextKey{}, item)
		if err := s.BeginItem(itemCtx, o, id, q.Definition.ID); err != nil {
			if ctx.Err() == nil {
				failStorage(err)
			}
			return itemResult{}, err
		}
		started := time.Now()
		itemGateway := g
		if modelGroup && q.Definition.Kind == "knowledge" && !gateway.UsesLogicalRetryPolicy(itemCtx) {
			noRetries := 0
			itemGateway.RetryLimit = &noRetries
		}
		var result itemResult
		var err error
		if applicable(q) && (q.Definition.Kind != "iq" || isConversationQuestion(q.Definition, report.Model)) {
			err = preflight(itemCtx, itemGateway)
		}
		if err == nil && q.Definition.Kind == questions.AstraVideo {
			result, err = runAstraVideo(itemCtx, itemGateway, report.Model, q, snap.Settings)
		} else if err == nil {
			result, err = runItem(itemCtx, s, o, id, report.Model, q, itemGateway, cfg, scoringVersion, modelGroup)
		}
		if err := func() error {
			saveMu.Lock()
			defer saveMu.Unlock()
			result.Ms = time.Since(started).Milliseconds()
			item.setCounts(&result, g.UseV15ProbeRules)
			resultMu.Lock()
			result.Attempts += itemResults[q.Definition.ID].Attempts
			resultMu.Unlock()
			if err != nil {
				result.Error = err.Error()
				if q.Definition.Kind != questions.AstraVideo {
					ev := asMap(result.Evidence)
					if ev == nil {
						ev = map[string]any{}
					}
					ev["error"] = result.Error
					result.Evidence = ev
				}
				result.Judgment = questions.Judgment{Status: "unknown", Max: q.Definition.MaxScore, Reason: "本项未完成，请人工查看已保存的错误"}
				if api.UsesHubV14Scoring(scoringVersion) {
					result.Judgment.Reason = "本项验证失败，具体原因见已保存的错误。可选择补测。"
				}
			}
			if q.Definition.Kind != questions.AstraVideo && (result.Error == "" || (g.UseV15ProbeRules && q.Definition.Kind == "fingerprint_numeric" && result.Evidence != nil)) {
				answer, thought, signature := result.Answer, result.ThinkingText, ""
				metrics := result.Metrics
				if questions.IsOriginalQuestion(q.Definition) {
					raw, _ := json.Marshal(result.Evidence)
					var native api.QuestionResult
					_ = json.Unmarshal(raw, &native)
					answer, thought, signature, metrics = native.Answer, native.ThinkingText, native.Signature, &native.Metrics
				}
				result.AntiCheat = api.ObserveHubAntiCheat(q.Definition.Kind, result.Evidence, answer, thought, signature, metrics, report.Model, result.completeNumericSamples, scoringVersion)
				result.completeNumericSamples = nil
			}
			if questions.IsOriginalQuestion(q.Definition) {
				// The complete original QuestionResult already owns these bodies.
				// Do not duplicate multi-megabyte answers in the Hub projection.
				result.Answer = ""
				result.ThinkingText = ""
				result.Metrics = nil
			}
			result.Metrics = trimMetrics(result.Metrics)
			cleaned := cleanRunItem(result, c.Key, scoringVersion)
			if modelGroup && q.Definition.Kind == "knowledge" {
				restoreModelEvidence(result, cleaned, q.Definition.ID)
			}
			raw, _ := json.Marshal(cleaned)
			if len(raw) > store.MaxItemBytes {
				result = itemResult{Error: "本题完整结果超过12MiB保存上限，本题未完成；已保存的其他回答保留，请降低输出预算后补测此项", Judgment: questions.Judgment{Status: "unknown", Max: q.Definition.MaxScore}, Attempts: result.Attempts, RunRequests: result.RunRequests, AutoRetries: result.AutoRetries, Ms: result.Ms}
				cleaned = cleanRunItem(result, c.Key, scoringVersion)
			}
			status := "done"
			if result.Error != "" {
				status = "error"
			}
			saveCtx, saveCancel := context.WithTimeout(context.WithoutCancel(itemCtx), 11*time.Second)
			defer saveCancel()
			if err := s.SaveItem(saveCtx, o, id, q.Definition.ID, status, cleaned, result.Attempts); err != nil {
				failStorage(err)
				return err
			}
			cfg.dependencies.observe(q, result)
			compact := compactResult(q.Definition.Kind, result)
			resultMu.Lock()
			itemResults[q.Definition.ID] = compact
			resultMu.Unlock()
			return nil
		}(); err != nil {
			return result, err
		}
		notify("item-saved", map[string]any{"reportId": id, "itemId": q.Definition.ID})
		if itemSaved != nil && ctx.Err() == nil {
			select {
			case itemSaved <- q.Definition.ID:
			case <-ctx.Done():
			}
		}
		return result, nil
	}
	if snap.Retry == nil {
		initial := map[string]any{"verdict": api.Verdict{Timing: timing(false), Protocol: g.Mode, ScoringVersion: scoringVersion}, "upstreamVersion": snap.UpstreamVersion}
		if crossYearFirst || modelGroupFirst {
			v := initial["verdict"].(api.Verdict)
			v.Knowledge = previousKnowledge
			initial["verdict"], initial["knowledge"] = v, previousKnowledge
		}
		if cfg.singleAsk != nil {
			initial["singleAsk"] = true
			initial["verdict"] = map[string]any{"timing": timing(false), "protocol": g.Mode}
		}
		store.ClearV14FinalScore(initial)
		if err := s.SaveProgress(ctx, o, id, cleanSummary(initial)); err != nil {
			return err
		}
	}
	knowledgeDefs := []questions.Generated{}
	work := []probeJob{}
	dependent := []probeJob{}
	finalWork := []probeJob{}
	conversationWork := []questions.Generated{}
	for _, q := range snap.Questions {
		if snap.Retry != nil && !allowed[q.Definition.ID] {
			continue
		}
		if q.Definition.Kind == "knowledge" {
			knowledgeDefs = append(knowledgeDefs, q)
			continue
		}
		if snap.Retry == nil && q.Definition.Kind == "fingerprint_behavior" && questions.Compatible(q.Definition) {
			hasNumeric := false
			for _, other := range snap.Questions {
				if other.Definition.Kind == "fingerprint_numeric" && questions.Compatible(other.Definition) {
					hasNumeric = true
					break
				}
			}
			if hasNumeric {
				if e = s.SaveItem(ctx, o, id, q.Definition.ID, "done", map[string]any{"judgment": map[string]any{"status": "not_asked", "reason": "原版行为探针由模型指纹按需要调用，不额外重复提问"}}, 0); e != nil {
					return e
				}
				continue
			}
		}
		job := probeJob{definition: q.Definition, run: func() error { _, err := execute(q); return err }}
		switch q.Definition.Kind {
		case "iq":
			if cfg.conversation != nil && isConversationQuestion(q.Definition, report.Model) {
				conversationWork = append(conversationWork, q)
			} else {
				work = append(work, job)
			}
		case "thinking", "deepseek_official":
			dependent = append(dependent, job)
		case "claude_deep", "cache":
			finalWork = append(finalWork, job)
		default:
			work = append(work, job)
		}
	}

	if len(conversationWork) > 0 {
		work = append([]probeJob{{conversation: true, run: func() error {
			for _, q := range conversationWork {
				if _, err := execute(q); err != nil {
					return err
				}
			}
			return nil
		}}}, work...)
	}
	if len(knowledgeDefs) > 0 {
		work = append(work, probeJob{run: func() error {
			value, err := originalKnowledge(ctx, s, o, id, knowledgeDefs, snap.Questions, previousKnowledge, crossYear, previousCrossYear, g, snap.Settings.TimeoutSeconds, snap.Settings.Concurrency, report.Model, snap.Retry, preflight, execute, itemResults, &resultMu, failStorage, notify)
			if value != nil {
				resultMu.Lock()
				knowledgeSummary = value
				resultMu.Unlock()
				if progressErr := publishProgress(); progressErr != nil {
					return progressErr
				}
			}
			return err
		}})
	}
	if itemSaved != nil {
		runReadyProbes(ctx, snap.Settings.Concurrency, report.Model, cfg, conversationWork, itemSaved, failStorage, work, dependent, finalWork)
	} else {
		runProbeBatches(ctx, snap.Settings.Concurrency, failStorage, work, dependent, finalWork)
	}
	var pa prefixcheck.Analysis
	if cfg.singleAsk == nil {
		pa = prefixSummary(ctx, s, o, id)
	}
	attempts := t.Attempts.Load()
	if snap.Retry != nil {
		attempts += int64(snap.Retry.AttemptsBefore)
	}
	if pendingBoundary && !crossYear && ctx.Err() != nil {
		knowledgeSummary = pendingKnowledge
	}
	buildFinalSummary := func(normalFinish bool) map[string]any {
		summary := finishedScores(snap.Questions, itemResults, report.Model, scoringVersion, normalFinish)
		summary["attempts"], summary["knowledge"], summary["upstreamVersion"] = attempts, knowledgeSummary, snap.UpstreamVersion
		if cfg.singleAsk != nil {
			summary["singleAsk"] = true
			summary["verdict"] = map[string]any{}
			delete(summary, "knowledge")
			delete(summary, "parts")
			delete(summary, "iqMax")
			summary["totalScore"] = nil
			summary["iqScore"] = nil
			summary["total"] = nil
		}
		if v, ok := summary["verdict"].(map[string]any); ok {
			v["protocol"] = g.Mode
			v["timing"] = timing(true)
			if cfg.singleAsk == nil {
				v["knowledge"] = knowledgeSummary
			}
		}
		if snap.Retry != nil && cfg.singleAsk == nil {
			addBehaviorSummary(summary, snap.Questions, itemResults)
		}
		attachUsage(summary, addUsage(baseUsage, g.Usage.Snapshot(), int(t.Attempts.Load())), cfg.singleAsk != nil)
		return summary
	}
	normalFinish := ctx.Err() == nil
	summary := buildFinalSummary(normalFinish)
	if fatalStorage != nil {
		return fmt.Errorf("部分结果保存失败，已停止新模型请求：%w；已保存范围可按报告编号查询", fatalStorage)
	}
	status := "done"
	detail := map[string]any{}
	if ctx.Err() != nil {
		if normalFinish && (scoringVersion == api.HubScoringVersionV13 || api.UsesHubV14Scoring(scoringVersion)) {
			summary = buildFinalSummary(false)
		}
		summary["complete"] = false
		store.ClearV14FinalScore(summary)
		status = "cancelled"
		detail = map[string]any{"message": "检测已停止或达到本次总时长；已发出的请求可能已计费，未自动重试", "step": "run", "operationResult": "unknown"}
		if g.UseV15ProbeRules {
			reason := "检测已停止"
			if ctx.Err() == context.DeadlineExceeded {
				reason = "已达到本次总时长"
			}
			detail["message"] = reason + "，不再发送后续请求。已发送的请求可能计费，已保存的结果仍可查看。"
		}
		if crossYear {
			summary["complete"] = false
			if pendingBoundary {
				knowledgeSummary = pendingKnowledge
			} else if crossYearFirst {
				var v knowledge.Verdict
				raw, _ := json.Marshal(knowledgeSummary)
				_ = json.Unmarshal(raw, &v)
				knowledgeSummary = asMap(knowledge.InterruptCrossYear(v))
			}
			summary["knowledge"] = knowledgeSummary
			if v, ok := summary["verdict"].(map[string]any); ok {
				v["knowledge"] = knowledgeSummary
			}
		}
	} else {
		if summary["complete"] == false {
			status = "partial"
		}
		if preflightNote != "" {
			detail = map[string]any{"message": preflightNote, "step": "preflight"}
		}
	}
	finishCtx, finishCancel := context.WithTimeout(context.Background(), 11*time.Second)
	defer finishCancel()
	finalSummary := cleanSummary(summary)
	if cfg.singleAsk == nil {
		if root, ok := finalSummary.(map[string]any); ok {
			if reason, ok := clean(pa.Reason, c.Key).(string); ok {
				pa.Reason = reason
			}
			pa.Reason = prefixcheck.LimitReason(pa.Reason)
			root["prefix"] = pa
		}
	}
	if e = s.Finish(finishCtx, o, id, status, finalSummary, clean(detail, c.Key)); e != nil {
		return fmt.Errorf("结果结束状态保存失败：%w", e)
	}
	notify("persisted", map[string]any{"reportId": id, "status": status})
	return nil
}
func trimMetrics(m *gateway.Metrics) *gateway.Metrics {
	if m != nil {
		m.Answer = ""
		m.ThinkingText = ""
		m.SSEFrames = nil
	}
	return m
}
func emptyItemAnswer(m gateway.Metrics) error {
	stop := m.StopReason
	if stop == "" {
		stop = "未提供"
	}
	usage := "未报告输出用量"
	if m.OutputReported {
		usage = fmt.Sprintf("输出用量%d token", m.OutputTokens)
	}
	return fmt.Errorf("上游返回HTTP %d但正文答案为空（结束标记：%s；%s）；本题未判分，请展开响应记录核对上游返回后补测此项", m.Status, stop, usage)
}

func runAstraVideo(ctx context.Context, g gateway.Client, model string, q questions.Generated, settings store.Settings) (itemResult, error) {
	def := q.Definition
	if !g.UseV15ProbeRules {
		return itemResult{}, fmt.Errorf("这份报告使用的旧版检测规则不支持视频专项，未发送视频。请在新版常规检测中新建报告。")
	}
	if !questions.AppliesToModel(def, model) {
		return itemResult{}, fmt.Errorf("这份报告的型号不是 GPT-6.3 Astra，未发送视频。请核对型号后新建报告。")
	}
	if g.ProtocolFor(model) != "responses" {
		return itemResult{}, fmt.Errorf("这份报告没有使用视频专项所需的 Responses 接口，未发送视频。请核对检测设置后新建报告。")
	}
	ch := astravideo.Challenge{
		Clip: questions.Text(def.Parameters, "clip"), SHA256: questions.Text(def.Parameters, "sha256"),
		Prompt: q.Prompt, Expected: q.Expected,
	}
	if def.ID != questions.AstraVideo || def.Revision != questions.AstraVideoRevision || def.Judge.Type != questions.AstraVideo ||
		len(def.Parameters) != 2 || ch.Clip == "" || ch != astravideo.Generate(q.Seed) {
		return itemResult{}, fmt.Errorf("原短片缺失或版本不符，未发送视频。请恢复原版本后补测或新建报告。")
	}
	answer, evidence, err := astravideo.Run(ctx, g, model, ch, settings.TimeoutSeconds, settings.MaxOutputTokens, settings.MemoryLimitMiB)
	return itemResult{Answer: answer, Evidence: evidence, Judgment: questions.Judgment{Status: "reference"}}, err
}

func runItem(ctx context.Context, s *store.Store, o store.Owner, id, model string, q questions.Generated, g gateway.Client, cfg Config, scoringVersion string, modelGroup bool) (itemResult, error) {
	out := itemResult{Judgment: questions.Judgment{Status: "unreviewed", Max: q.Definition.MaxScore}}
	def := q.Definition
	timeout := 120
	report, e := s.Report(ctx, o, id)
	if e != nil {
		return out, e
	}
	timeout = report.Settings.TimeoutSeconds
	reqOriginal := api.Request{Model: model, Key: g.Key, BaseURL: g.BaseURL, Protocol: g.Mode, Timeout: timeout, OutputTokens: report.Settings.MaxOutputTokens}
	if cfg.singleAsk != nil {
		m, err := api.SingleAsk(ctx, g, reqOriginal, *cfg.singleAsk)
		out.Evidence = map[string]any{"single_ask": m}
		out.Judgment = questions.Judgment{Status: "unreviewed"}
		if err == nil && m.Err != "" {
			err = fmt.Errorf("%s", m.Err)
		}
		return out, err
	}

	if def.Kind == "gpt_official" && (!g.UseV15ProbeRules || !gateway.IsGPTCacheModel(model) || g.ProtocolFor(model) != "responses") {
		out.Judgment = questions.Judgment{Status: "not_applicable", Reason: "当前型号或协议不适用，没有发送这项请求。"}
		out.Evidence = map[string]any{"status": "not_applicable", "summary": out.Judgment.Reason}
		return out, nil
	}
	if !questions.AppliesToModel(def, model) {
		out.Judgment = questions.Judgment{Status: "not_applicable"}
		switch {
		case def.Judge.Type == questions.ModelIdentityJudge:
			out.Judgment.Reason = "本题只检查选测GPT-6系列时的自报矛盾；当前模型不适用，未发送请求，不计入卷面。"
		case def.Kind == "thinking":
			out.Judgment.Reason = "此项仅适用于Claude思维摘要，不发送额外请求"
		default:
			out.Judgment.Reason = "当前模型不适用此系列专项检查，未发送专项请求。"
			out.Evidence = map[string]any{"status": "not_applicable", "reason": out.Judgment.Reason}
		}
		return out, nil
	}
	if def.Kind == "iq" && cfg.conversation != nil {
		return cfg.conversation.question(ctx, g, reqOriginal, q, cfg)
	}
	if questions.IsOriginalQuestion(def) {
		item := q.IQ()
		if def.Kind == "vision" {
			var err error
			item.ImagePNG, err = s.Image(ctx, o, id, def.ID)
			if err != nil {
				return out, err
			}
		}
		v, err := cfg.runner.Question(ctx, g, reqOriginal, item, scoringVersion)
		out.Answer, out.ThinkingText, out.Metrics = v.Answer, v.ThinkingText, &v.Metrics
		out.Evidence = v
		out.Judgment = questions.Judgment{Status: "known", Max: v.Max, Earned: &v.Earned, Half: v.Half, Tags: v.Tags}
		if def.Kind == "vision" {
			vision := api.VisionResult(item, v, err)
			out.Evidence = vision
			out.Recognized = vision["recognized"] == true
			if g.UseV15ProbeRules {
				vision["plausible"] = out.Recognized && iq.PlausibleChartReading(item, v.Answer)
			}
		}
		if v.Skipped {
			out.Judgment.Status = "not_applicable"
			return out, nil
		}
		return out, err
	}
	if def.Kind == "fingerprint_numeric" && questions.Compatible(def) {
		probe := cfg.runner.Numeric
		if g.UseV15ProbeRules {
			probe = cfg.runner.NumericV15
		}
		v, completeSamples, err := probe(ctx, g, reqOriginal)
		out.Evidence = v
		out.completeNumericSamples = completeSamples
		out.Judgment.Status = "reference"
		if g.UseV15ProbeRules {
			evidence, _ := v.(map[string]any)
			state, _ := evidence["match_state"].(string)
			if state == "unconfirmed" || state == "" {
				out.Judgment.Status = "unknown"
				out.Judgment.Reason = "本轮数字样本未能确认型号，本项暂计 0 分。请查看样本和分组结果，可换时段补测。"
			}
		}
		return out, err
	}
	switch def.Kind {
	case "iq", "vision", "fingerprint_behavior", "knowledge":
		req := gateway.CallRequest{Model: model, Prompt: q.Prompt, MaxTokens: report.Settings.MaxOutputTokens, Stream: true, TimeoutSeconds: timeout, SuppressDefaultEffort: true}
		if def.Kind == "vision" {
			image, e := s.Image(ctx, o, id, def.ID)
			if e != nil {
				return out, e
			}
			req.Prompt = ""
			req.Images = []gateway.Image{{MIME: "image/png", Data: image}}
		}
		if def.Kind == "fingerprint_behavior" {
			req.MaxTokens = 2048
		}
		if def.Kind == "knowledge" {
			req.MaxTokens = 512
			if gateway.UsesHubV14RetryPolicy(ctx) {
				req.MaxTokens = gateway.HubV14AnswerBudget
			}
			req.Stream = false
			req.SuppressDefaultEffort = false
			if p, ok := questions.OriginalKnowledge(def); ok {
				req.Prompt = p.Prompt()
			}
		}
		if gateway.UsesHubV14RetryPolicy(ctx) {
			req.Validate = func(m gateway.Metrics) error {
				return gateway.RequiredAnswerError(m, req.MaxTokens)
			}
		} else if gateway.UsesLogicalRetryPolicy(ctx) && def.Kind != "fingerprint_behavior" {
			req.Validate = func(m gateway.Metrics) error {
				if strings.TrimSpace(m.Answer) == "" && m.StopReason != "refusal" && m.StopReason != "length" && m.StopReason != "max_tokens" {
					return emptyItemAnswer(m)
				}
				return nil
			}
		}
		m, e := g.CallMessages(ctx, req)
		out.Metrics = &m
		out.Answer = m.Answer
		out.ThinkingText = m.ThinkingText
		if e != nil {
			return out, e
		}
		if m.Err != "" {
			return out, fmt.Errorf("%s", m.Err)
		}
		if m.StopReason == "length" || m.StopReason == "max_tokens" {
			return out, fmt.Errorf("上游输出被长度预算截断，本题未完成，不使用截断答案判分")
		}
		if strings.TrimSpace(m.Answer) == "" {
			return out, emptyItemAnswer(m)
		}
		if def.Kind == "fingerprint_behavior" {
			out.Judgment = questions.Judgment{Status: "reference", Max: 0}
			if !questions.Compatible(def) {
				out.Judgment.Reason = "提示模板已修改，仅保留行为样本，不作旧参考库比对"
			}
		} else if def.Kind == "knowledge" {
			kind, reason := questions.GradeKnowledge(def, m.Answer)
			if p, ok := questions.OriginalKnowledge(def); ok {
				row := knowledge.Observe(p, m.Answer, "")
				if modelGroup {
					row = knowledge.ObserveModel(p, m.Answer, "", m.WebSearchInvoked || m.WebSearchCompleted || len(m.SearchURLs) > 0 || len(m.ToolCalls) > 0)
				}
				kind, reason = row.Kind, row.Answer
				out.Evidence = map[string]any{"row": row, "prompt": p.Prompt()}
			}
			out.Judgment = questions.Judgment{Status: "reference", Reason: reason}
			if kind == "invalid" {
				out.Judgment.Status = "unknown"
				if modelGroup {
					out.Judgment.Reason = "回答无有效选项或含联网证据，请查看原回答和响应记录后补测此项。"
				}
			}
			if out.Evidence == nil {
				out.Evidence = map[string]any{"kind": kind, "reason": reason}
			}
		} else {
			out.Judgment = questions.Grade(q, m.Answer, api.SupportsHubScoringVersion(scoringVersion) && def.ID == "Q4")
			if def.Kind == "vision" {
				out.Recognized = iq.NumericAnswer(m.Answer)
				if g.UseV15ProbeRules && out.Judgment.Earned != nil {
					item := q.IQ()
					vision := api.VisionResult(item, api.QuestionResult{Answer: m.Answer, Max: item.MaxScore, Earned: *out.Judgment.Earned}, nil)
					delete(vision, "question")
					vision["plausible"] = out.Recognized && iq.PlausibleChartReading(item, m.Answer)
					out.Evidence = vision
				}
			}
		}
		return out, nil
	case "tools":
		if questions.Compatible(def) {
			v, e := capability.Tools(ctx, g, model, timeout)
			out.Evidence = v
			out.Judgment = boolJudgment(v.Pass, v.Reason)
			return out, e
		}
		v, e := capability.ToolsWithTemplate(ctx, g, model, timeout, def.Template, questions.Int(def.Parameters, "lhs"), questions.Int(def.Parameters, "rhs"))
		out.Evidence = v
		out.Attempts = v.Attempts
		out.Judgment = boolJudgment(v.Pass, v.Reason)
		return out, e
	case "cache":
		if cfg.conversation != nil && !cfg.isRetry {
			return cfg.conversation.cache(g.ProtocolFor(model)), nil
		}
		var templates *cachecheck.HubTemplates
		if !questions.Compatible(def) {
			templates = &cachecheck.HubTemplates{Heading: questions.Text(def.Parameters, "prefixHeading"), Line: questions.Text(def.Parameters, "prefixLineTemplate"), Turn: questions.Text(def.Parameters, "turnTemplate")}
		}
		if api.SupportsHubScoringVersion(scoringVersion) {
			v, e := cachecheck.MeasureVerified(ctx, g, model, timeout, templates)
			out.Evidence = v.ReportEvidence()
			out.Judgment = boolJudgment(v.Pass, v.Reason)
			return out, e
		}
		if templates == nil {
			v, e := cachecheck.Measure(ctx, g, model, timeout)
			out.Evidence = v
			out.Judgment = boolJudgment(v.Pass, v.Reason)
			return out, e
		}
		col, e := cachecheck.CollectWithTemplates(ctx, g, model, timeout, templates)
		out.Evidence = col.Result
		out.Judgment = boolJudgment(col.Result.Pass, col.Result.Reason)
		return out, e
	case "injection":
		template := def.Template
		if questions.Compatible(def) {
			template = "{{sample}}"
		}
		v, e := inject.MeasureWithTemplate(ctx, g, model, template, timeout)
		out.Evidence = v
		out.Judgment = questions.Judgment{Status: "unknown", Max: 10, Reason: v.Note}
		if v.Reliable && v.Score != nil {
			out.Judgment.Status = "known"
			out.Judgment.Earned = v.Score
		}
		return out, e
	case "web":
		var v capability.Result
		var e error
		if questions.Compatible(def) {
			if gateway.IsDeepSeek(model) {
				v, e = capability.DeepSeekSearch(ctx, g, timeout)
			} else {
				v, e = capability.Web(ctx, g, model, timeout)
			}
		} else if gateway.IsDeepSeek(model) {
			v, e = capability.DeepSeekSearchWithQuery(ctx, g, timeout, questions.Text(def.Parameters, "deepSeekQuery"))
		} else {
			v, e = capability.WebWithPrompt(ctx, g, model, timeout, questions.Expand(def.Template, map[string]string{"today": time.Now().UTC().Format("2006-01-02")}))
		}
		out.Evidence = v
		out.Judgment = boolJudgment(v.Pass, v.Reason)
		if v.Pass == nil && (v.Status == "unsupported" || v.Protocol == "chat") && (!api.UsesHubV14Scoring(scoringVersion) || e == nil) {
			out.Judgment.Status = "not_applicable"
		}
		return out, e
	case "thinking":
		if questions.Compatible(def) {
			v, e := cfg.runner.ThinkingWithSeed(ctx, g, reqOriginal, cfg.dependencies.seed())
			out.Evidence = v
			out.Judgment.Status = "reference"
			if api.HubSpecialUnknownForVersion("thinking", v, model, scoringVersion) {
				out.Judgment.Status = "unknown"
			}
			return out, e
		}
		g.Mode = "anthropic"
		v, e := thinking.CheckHubWithPrompt(ctx, thinkAdapter{g: g, timeout: timeout}, model, def.Template)
		out.Evidence = v
		out.Judgment = questions.Judgment{Status: "known", Max: 5, Earned: &v.Score, Reason: v.Reason}
		if e == nil && api.UsesHubV14Scoring(scoringVersion) && api.HubSpecialUnknownForVersion("thinking", v, model, scoringVersion) {
			out.Judgment.Status, out.Judgment.Earned = "unknown", nil
		}
		if e == nil && scoringVersion == api.HubScoringVersionV13 {
			if _, _, reason := api.HubCountTokens404Score(asMap(v)); reason != "" {
				out.Judgment.Status, out.Judgment.Earned = "unknown", nil
			}
		}
		return out, e
	case "claude_deep", "cache_force", "deepseek_official", "kimi_kvv", "gpt_official", "token_inflation":
		deep, ds := cfg.dependencies.options()
		v, err := cfg.runner.Special(ctx, g, reqOriginal, def.Kind, deep, ds)
		out.Evidence = v
		out.Judgment = questions.Judgment{Status: "reference", Reason: "检查结果保存在本项明细中；暂时失败或证据不足时总分未确认，可补测此项。"}
		if api.UsesHubV14Scoring(scoringVersion) && def.Kind != "token_inflation" {
			out.Judgment.Reason = "检查结果保存在本项明细中；验证失败的适用检查本次计0，可选择补测。"
		}
		if g.UseV15ProbeRules && def.Kind == "token_inflation" {
			ev := asMap(v)
			out.Judgment.Reason = "只比较上游报告的用量与估算结果，本项不计分。"
			if ev["status"] == "unknown" || ev["error"] != nil {
				out.Judgment.Status = "unknown"
				out.Judgment.Reason = "部分用量未取得，无法完整判断。请查看各轮记录，可补测本项。"
			}
		}
		if def.Kind == "gpt_official" {
			ev := asMap(v)
			out.Judgment.Reason, _ = ev["summary"].(string)
			if ev["hard_total"] == float64(0) && ev["error"] == nil {
				out.Judgment.Status = "not_applicable"
			}
			// A failed optional request can be retried without reducing the
			// independently measured hard score.
			for _, raw := range slice(ev["checks"]) {
				check, _ := raw.(map[string]any)
				if check["soft"] == true && check["skipped"] == true && check["not_applicable"] != true {
					out.Judgment.Status = "unknown"
					out.Judgment.Reason = "已保留核心检查得分。部分附加请求未完成，请查看各项提示，可补测本项。"
				}
			}
		}
		if api.HubSpecialUnknownForVersion(def.Kind, v, model, scoringVersion) {
			out.Judgment.Status = "unknown"
		}
		return out, err
	case "fingerprint_numeric":
		return numeric(ctx, g, model, timeout, q)
	}
	return out, fmt.Errorf("不支持的检测类型%s，未发送请求", def.Kind)
}

type thinkAdapter struct {
	g       gateway.Client
	timeout int
}

func (a thinkAdapter) UseV12SignatureRules() bool { return a.g.UseV12ProbeRules }
func (a thinkAdapter) UseV15SignatureRules() bool { return a.g.UseV15ProbeRules }

func (a thinkAdapter) CallMessages(ctx context.Context, q thinking.CallRequest) (thinking.Metrics, error) {
	req := gateway.CallRequest{Model: q.Model, MaxTokens: q.MaxTokens, Stream: true, TimeoutSeconds: a.timeout, SuppressDefaultEffort: true}
	if len(q.Messages) > 0 {
		req.Prompt = q.Messages[0].Content
	}
	if q.Thinking != nil {
		req.Thinking = &gateway.ThinkingConfig{Type: q.Thinking.Type, Display: q.Thinking.Display}
	}
	m, e := a.g.CallMessages(ctx, req)
	return thinking.Metrics{ReceivedAtMs: m.ReceivedAtMs, Status: m.Status, Ms: m.Ms, Err: m.Err, Answer: m.Answer, ThinkingText: m.ThinkingText, Signature: m.Signature, ThinkLen: len(m.ThinkingText), SigLen: len(m.Signature), ThinkingTokens: m.ThinkingTokens}, e
}

// Compact aggregation retains original scoring fields, never duplicated bodies.
func compactResult(kind string, r itemResult) itemResult {
	out := r
	out.Metrics = nil
	if kind != "knowledge" && kind != "fingerprint_behavior" {
		out.Answer = ""
		out.ThinkingText = ""
	}
	if r.Evidence != nil {
		raw, _ := json.Marshal(r.Evidence)
		var ev map[string]any
		_ = json.Unmarshal(raw, &ev)
		if kind == "iq" {
			for _, k := range []string{"prompt", "expected", "answer", "thinking_text", "signature", "image"} {
				delete(ev, k)
			}
		}
		if kind == "vision" {
			delete(ev, "question")
		}
		if kind == "fingerprint_numeric" {
			delete(ev, "evidence")
			delete(ev, "behavioral_top3")
		}
		if kind == "cache" {
			delete(ev, "samples")
		}
		if kind == "injection" {
			delete(ev, "points")
		}
		if kind == questions.AstraVideo {
			delete(ev, "reads")
		}
		out.Evidence = ev
	}
	return out
}

// Read old string judgments and current structured judgments alike. Ignore
// large evidence bodies here; aggregation only needs these persisted fields.
func savedResult(raw json.RawMessage) (itemResult, error) {
	var saved struct {
		AntiCheat  api.HubAntiCheatEvidence `json:"anticheat"`
		Answer     string                   `json:"answer"`
		Error      string                   `json:"error"`
		Recognized bool                     `json:"recognized"`
		Evidence   json.RawMessage          `json:"evidence"`
		Judgment   json.RawMessage          `json:"judgment"`
	}
	if e := json.Unmarshal(raw, &saved); e != nil {
		return itemResult{}, e
	}
	out := itemResult{AntiCheat: saved.AntiCheat, Answer: saved.Answer, Error: saved.Error, Recognized: saved.Recognized}
	if len(saved.Evidence) > 0 {
		_ = json.Unmarshal(saved.Evidence, &out.Evidence)
	}
	if len(saved.Judgment) > 0 {
		var status string
		if json.Unmarshal(saved.Judgment, &status) == nil {
			out.Judgment.Status = status
		} else {
			if e := json.Unmarshal(saved.Judgment, &out.Judgment); e != nil {
				return itemResult{}, e
			}
			var judgment struct {
				Source string `json:"source"`
			}
			if json.Unmarshal(saved.Judgment, &judgment) == nil {
				out.ManualJudgment = judgment.Source == "manual"
			}
		}
	}
	return out, nil
}

func (a thinkAdapter) ProbeStrictness(ctx context.Context, model string) []thinking.StrictnessCheck {
	checks := a.g.ProbeStrictness(ctx, model, a.timeout)
	out := make([]thinking.StrictnessCheck, 0, len(checks))
	for _, check := range checks {
		out = append(out, thinking.StrictnessCheck{Name: check.Name, Title: check.Title, Status: check.Status, Pass: check.Pass, Skipped: check.Skipped, NotApplicable: check.NotApplicable, Detail: check.Detail})
	}
	return out
}
