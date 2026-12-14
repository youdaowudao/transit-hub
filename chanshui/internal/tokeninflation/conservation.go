package tokeninflation

import (
	"context"
	"fmt"
	"math"
	mathrand "math/rand"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kiss-kedaya/chanshui/internal/gateway"
)

const (
	methodV2           = "multiturn_conservation_v2"
	formulaV2          = "用第一轮估算固定开销，比较第二轮输出与第三轮新增输入，再按模型家族估算第四轮英文输入。必要时在第五轮复核。"
	PayloadElevatedPct = 20.0
	PayloadInflatedPct = 35.0
	EchoElevatedPct    = 25.0
	EchoInflatedPct    = 40.0

	// Empirically calibrated framing & safety constants.
	anchorUserTokens     = 1
	echoFramingTokens    = 6
	payloadFramingTokens = 8
	minEchoVisibleDelta  = 60
	poolHopCacheMargin   = 200
	generateEchoCapRunes = 8000
	payloadCycles        = 5
	confirmCycles        = 3

	// Calibrated tok/char rates on full 16-sentence englishCorpus cycles
	// (empirically derived from live probes and kedaya-112 SQLite medians).
	rateGPT          = 0.178
	rateDeepSeek     = 0.177
	rateClaudeLegacy = 0.200
	rateClaudeNew    = 0.331
	rateGenericBPE   = 0.190
)

func stripProvider(model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	if idx := strings.LastIndex(m, "/"); idx >= 0 && idx+1 < len(m) {
		m = m[idx+1:]
	}
	return m
}

func hasPrefixBoundary(s, prefix string) bool {
	if !strings.HasPrefix(s, prefix) {
		return false
	}
	if len(s) == len(prefix) {
		return true
	}
	next := s[len(prefix)]
	return next == '-' || next == '.' || next == '_'
}

func containsTokenBoundary(s, token string) bool {
	start := 0
	for {
		idx := strings.Index(s[start:], token)
		if idx < 0 {
			return false
		}
		pos := start + idx
		leftOK := pos == 0 || s[pos-1] == '-' || s[pos-1] == '_' || s[pos-1] == '/'
		end := pos + len(token)
		rightOK := end == len(s) || s[end] == '-' || s[end] == '_'
		if leftOK && rightOK {
			return true
		}
		start = pos + 1
	}
}

func isClaudeLegacy(m string) bool {
	norm := strings.ReplaceAll(m, ".", "-")
	if strings.HasPrefix(norm, "claude-2") ||
		strings.HasPrefix(norm, "claude-3") ||
		strings.HasPrefix(norm, "claude-instant") {
		return true
	}
	if norm == "claude-opus-4" || norm == "claude-sonnet-4" || norm == "claude-haiku-4" {
		return true
	}
	for _, prefix := range []string{
		"claude-opus-4-2025",
		"claude-sonnet-4-2025",
		"claude-haiku-4-2025",
	} {
		if strings.HasPrefix(norm, prefix) {
			return true
		}
	}
	for _, tok := range []string{
		"opus-4-0", "opus-4-1", "opus-4-5", "opus-4-6",
		"sonnet-4-0", "sonnet-4-1", "sonnet-4-5", "sonnet-4-6",
		"haiku-4-0", "haiku-4-5",
		"4-0-opus", "4-1-opus", "4-5-opus", "4-6-opus",
		"4-0-sonnet", "4-1-sonnet", "4-5-sonnet", "4-6-sonnet",
		"4-5-haiku",
	} {
		if containsTokenBoundary(norm, tok) {
			return true
		}
	}
	return false
}

func calibrateFamily(model string) (string, float64) {
	m := stripProvider(model)
	if strings.HasPrefix(m, "gpt-") ||
		strings.HasPrefix(m, "chatgpt-") ||
		hasPrefixBoundary(m, "codex") ||
		hasPrefixBoundary(m, "o1") ||
		hasPrefixBoundary(m, "o3") ||
		hasPrefixBoundary(m, "o4") {
		return "gpt", rateGPT
	}
	if gateway.IsDeepSeek(model) || strings.HasPrefix(m, "deepseek") {
		return "deepseek", rateDeepSeek
	}
	if gateway.IsClaude(model) || strings.HasPrefix(m, "claude") {
		if isClaudeLegacy(m) {
			return "claude_legacy", rateClaudeLegacy
		}
		return "claude_new", rateClaudeNew
	}
	return "generic_bpe", rateGenericBPE
}

func initialEffortForModel(model string) string {
	m := stripProvider(model)
	if gateway.IsDeepSeek(model) || strings.HasPrefix(m, "deepseek") {
		return "none"
	}
	if strings.HasPrefix(m, "gpt-6") ||
		hasPrefixBoundary(m, "codex") ||
		hasPrefixBoundary(m, "o1") ||
		hasPrefixBoundary(m, "o3") ||
		hasPrefixBoundary(m, "o4") {
		return "low"
	}
	if strings.HasPrefix(m, "gpt-5") {
		return "none"
	}
	return ""
}

func isReasoningCapableModel(model string) bool {
	m := stripProvider(model)
	norm := strings.ReplaceAll(m, ".", "-")
	if hasPrefixBoundary(norm, "o1") ||
		hasPrefixBoundary(norm, "o3") ||
		hasPrefixBoundary(norm, "o4") ||
		strings.HasPrefix(norm, "gpt-5") ||
		strings.HasPrefix(norm, "gpt-6") ||
		hasPrefixBoundary(norm, "codex") {
		return true
	}
	if strings.Contains(norm, "thinking") || strings.Contains(norm, "reasoner") || strings.Contains(norm, "deepseek-r1") {
		return true
	}
	if gateway.IsClaude(model) || strings.HasPrefix(norm, "claude") {
		if !isClaudeLegacy(m) {
			return true
		}
	}
	for _, prefix := range []string{"gemini-2-5", "gemini-3", "gemini-4", "grok-3-mini", "grok-4", "qwq", "kimi-k2-5"} {
		if strings.HasPrefix(norm, prefix) {
			return true
		}
	}
	return false
}

func estimateWithRateFloat(text string, rate float64) float64 {
	if text == "" {
		return 0
	}
	cjkRate := rate * 2.0
	if cjkRate < 0.6 {
		cjkRate = 0.6
	}
	var total float64
	for _, r := range text {
		if isCJK(r) {
			total += cjkRate
		} else {
			total += rate
		}
	}
	return total
}

func estimateWithRate(text string, rate float64) int {
	if text == "" {
		return 0
	}
	n := int(math.Round(estimateWithRateFloat(text, rate)))
	if n < 1 {
		return 1
	}
	return n
}

func estimateMessagesDelta(msgs []gateway.ConversationMessage, rate float64, framingPerTurn int) int {
	var total float64
	for _, msg := range msgs {
		total += estimateWithRateFloat(msg.Content, rate)
	}
	turns := (len(msgs) + 1) / 2
	if turns < 1 {
		turns = 1
	}
	n := int(math.Round(total)) + turns*framingPerTurn
	if n < 1 {
		return 1
	}
	return n
}

func buildCalibratedPayload(cycles int, rng *mathrand.Rand) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Reference code: %08x.\n\n", rng.Uint32())
	n := len(englishCorpus)
	for c := 0; c < cycles; c++ {
		if c > 0 {
			b.WriteByte(' ')
		}
		perm := rng.Perm(n)
		for i, idx := range perm {
			if i > 0 {
				b.WriteByte(' ')
			}
			b.WriteString(englishCorpus[idx])
		}
	}
	b.WriteString("\n\nReply with one word: OK.")
	return b.String()
}

func intPtr(v int) *int {
	return &v
}

func floatPtr(v float64) *float64 {
	return &v
}

func messagesStats(msgs []gateway.ConversationMessage, rate float64) (chars int, est int) {
	var total float64
	for _, msg := range msgs {
		chars += utf8.RuneCountInString(msg.Content)
		total += estimateWithRateFloat(msg.Content, rate)
	}
	est = int(math.Round(total))
	if chars > 0 && est < 1 {
		est = 1
	}
	return chars, est
}

type turnRecord struct {
	roundIdx   int
	answerText string
}

func runConservation(ctx context.Context, gw gateway.Client, model string, timeoutSeconds int, rng *mathrand.Rand) (Result, error) {
	family, rate := calibrateFamily(model)
	res := Result{
		Status:          "unknown",
		Method:          methodV2,
		Formula:         formulaV2,
		TokenizerFamily: family,
		CalibratedRate:  rate,
		Rounds:          make([]Round, 0, 5),
		Note:            "连续四轮核对输入和输出，必要时再测一轮。缺少用量时无法判断，本项不单独计分。",
	}

	topic := topicPrompts[rng.Intn(len(topicPrompts))]
	var history []gateway.ConversationMessage
	var records []turnRecord
	var prevValid *Round
	prevSentCount := 0
	pinnedEffort := initialEffortForModel(model)
	effortPinned := false
	var lastErr error

	runTurn := func(index int, role string, prompt string, maxTokens int, targetOut int, fallbackAssistant string, echoCap int, framing int) (roundIdx int, permanentErr bool) {
		sentMsgs := make([]gateway.ConversationMessage, 0, len(history)+1)
		sentMsgs = append(sentMsgs, history...)
		sentMsgs = append(sentMsgs, gateway.ConversationMessage{Role: "user", Content: prompt})

		inChars, estIn := messagesStats(sentMsgs, rate)
		targetIn := estIn
		if role == "anchor" {
			targetIn = anchorUserTokens
		}

		reqEffort := pinnedEffort
		req := gateway.CallRequest{
			Model:                 model,
			Prompt:                prompt,
			History:               append([]gateway.ConversationMessage(nil), history...),
			MaxTokens:             maxTokens,
			Stream:                true,
			TimeoutSeconds:        timeoutSeconds,
			Effort:                reqEffort,
			SuppressDefaultEffort: true,
		}

		start := time.Now()
		m, err := gw.CallMessages(ctx, req)
		elapsed := time.Since(start).Milliseconds()

		round := Round{
			Index:          index,
			Range:          role,
			Role:           role,
			TargetInput:    targetIn,
			TargetOutput:   targetOut,
			InputChars:     inChars,
			EstimatedInput: estIn,
			Ms:             elapsed,
			FirstByteMs:    m.FirstByteMs,
		}

		if m.Protocol != "" {
			res.Protocol = m.Protocol
			gw.PinProtocol(m.Protocol)
		}

		errText := m.Err
		if err != nil {
			errText = err.Error()
		}
		if errText != "" {
			round.Error = gateway.Redact(gateway.RedactSecret(errText, gw.Key))
			lastErr = fmt.Errorf("用量核对第 %d 轮未完成。%s。请查看上游提示后补测本项。", index, round.Error)
			res.Rounds = append(res.Rounds, round)
			idx := len(res.Rounds) - 1
			records = append(records, turnRecord{roundIdx: idx})
			if gateway.UsesHubV15RetryPolicy(ctx) {
				errText = m.LastFailure()
			}
			if gateway.PermanentRequestError(m.Status) || gateway.ConfirmedUpstreamRejection(m.Status, errText) || gateway.IsClaudeCodeClientGateText(errText) || gateway.IsCodexClientGateText(errText) {
				return idx, true
			}
			history = append(history,
				gateway.ConversationMessage{Role: "user", Content: prompt},
				gateway.ConversationMessage{Role: "assistant", Content: fallbackAssistant},
			)
			return idx, false
		}

		if !effortPinned || m.EffortFallback {
			pinnedEffort = m.Effort
			effortPinned = true
			res.EffortUsed = pinnedEffort
		}

		repIn := m.InputTokens + m.CacheRead + m.CacheCreation5m + m.CacheCreation1h
		inReported := m.UsagePresent && !m.UsageInvalid && repIn > 0
		outReported := m.OutputReported && !m.UsageInvalid

		// Visible assistant text only (thinking is never re-sent in plain history).
		visibleAns := m.Answer
		outChars := utf8.RuneCountInString(visibleAns)
		estOut := estimateWithRate(visibleAns, rate)

		round.ReportedInput = repIn
		round.InputReported = inReported
		round.CacheRead = m.CacheRead
		round.CacheWrite = m.CacheCreation5m + m.CacheCreation1h
		round.OutputChars = outChars
		round.EstimatedOutput = estOut
		round.ReportedOutput = m.OutputTokens
		round.OutputReported = outReported
		round.ThinkingTokens = m.ThinkingTokens
		round.ThinkingTokensReported = m.CacheUsage != nil && m.CacheUsage.Thinking.State == gateway.CacheCountValid
		round.HasReasoningBlock = m.HasReasoningBlock || m.ThinkLen > 0 || m.SigLen > 0 || m.ThinkingText != ""
		if m.ThinkingText == "" && m.ThinkingTokens > 0 {
			round.HiddenReasoning = true
		}

		if inReported && estIn > 0 {
			round.InputRatio, round.InputInflationPct = calcRatioAndPct(repIn, estIn)
		}
		if inReported && prevValid != nil && prevValid.InputReported {
			dRep := repIn - prevValid.ReportedInput
			round.DeltaReportedInput = dRep
			addedMsgs := sentMsgs
			if prevSentCount >= 0 && prevSentCount < len(sentMsgs) {
				addedMsgs = sentMsgs[prevSentCount:]
			}
			dEst := estimateMessagesDelta(addedMsgs, rate, framing)
			round.DeltaEstimatedInput = dEst
			if dRep <= 0 || m.CacheRead > prevValid.ReportedInput+poolHopCacheMargin {
				round.PoolHop = true
			}
			if dEst > 0 {
				round.DeltaInputInflationPct = calcPct(dRep, dEst)
			}
		}
		if outReported && estOut > 0 {
			round.OutputRatio, round.OutputInflationPct = calcRatioAndPct(m.OutputTokens, estOut)
		}

		res.Rounds = append(res.Rounds, round)
		idx := len(res.Rounds) - 1
		records = append(records, turnRecord{
			roundIdx:   idx,
			answerText: visibleAns,
		})
		if inReported {
			rCopy := round
			prevValid = &rCopy
			prevSentCount = len(sentMsgs)
		}

		echoAns := strings.TrimSpace(visibleAns)
		if echoAns == "" {
			echoAns = fallbackAssistant
		} else {
			echoAns = trimRunes(echoAns, echoCap)
		}
		history = append(history,
			gateway.ConversationMessage{Role: "user", Content: prompt},
			gateway.ConversationMessage{Role: "assistant", Content: echoAns},
		)
		return idx, false
	}

	// Stop on a permanent denial or cancellation. A failed turn remains in
	// rounds and never contributes a fabricated usage amount.
	turns := []struct {
		role, prompt      string
		maxTokens, target int
		fallback          string
		echoCap, framing  int
	}{
		{"anchor", "Hi", 64, 8, "Hello.", 320, payloadFramingTokens},
		{"generate", fmt.Sprintf("Write roughly 240 English words in plain prose about %s. Use plain paragraphs only with no title or list.", topic), 1600, 320, "Noted.", generateEchoCapRunes, payloadFramingTokens},
		{"echo", "OK", 64, 4, "OK", 160, echoFramingTokens},
		{"payload", buildCalibratedPayload(payloadCycles, rng), 64, 4, "OK", 160, payloadFramingTokens},
	}
	for i, t := range turns {
		if ctx.Err() != nil {
			break
		}
		idx, permanent := runTurn(i+1, t.role, t.prompt, t.maxTokens, t.target, t.fallback, t.echoCap, t.framing)
		if permanent {
			break
		}
		r := res.Rounds[idx]
		if t.role == "payload" && ctx.Err() == nil && r.Error == "" && r.InputReported &&
			(r.PoolHop || r.DeltaInputInflationPct != nil && *r.DeltaInputInflationPct >= PayloadElevatedPct) {
			res.ConfirmTurnUsed = true
			runTurn(5, "confirm", buildCalibratedPayload(confirmCycles, rng), 64, 4, "OK", 160, payloadFramingTokens)
		}
	}
	summarizeV2(&res, records, model, rate)
	if ctx.Err() != nil {
		return res, ctx.Err()
	}
	if lastErr != nil {
		res.Error = lastErr.Error()
		if res.Status == "unknown" {
			return res, lastErr
		}
	}
	return res, nil
}

func tinyTurnHasHiddenThinking(r *Round, ansText string, rate float64) bool {
	if r == nil || r.Error != "" || !r.OutputReported {
		return false
	}
	if r.ThinkingTokens > 0 || r.ThinkingTokensReported {
		return false
	}
	if r.OutputChars > 120 {
		return false
	}
	est := EstimateTokens(ansText)
	if cal := estimateWithRate(ansText, rate); cal > est {
		est = cal
	}
	if est < 1 {
		est = 1
	}
	return r.ReportedOutput >= 20 && r.ReportedOutput-est >= 15 && r.ReportedOutput >= 2*est
}

func classifyPayloadPct(pct float64) string {
	switch {
	case pct >= PayloadInflatedPct:
		return "inflated"
	case pct >= PayloadElevatedPct:
		return "elevated"
	default:
		return "normal"
	}
}

func classifyEchoPct(pct float64) string {
	switch {
	case pct >= EchoInflatedPct:
		return "inflated"
	case pct >= EchoElevatedPct:
		return "elevated"
	default:
		return "normal"
	}
}

func statusSeverity(status string) int {
	switch status {
	case "inflated":
		return 3
	case "elevated":
		return 2
	case "normal":
		return 1
	default:
		return 0
	}
}

func summarizeV2(res *Result, records []turnRecord, model string, rate float64) {
	byRole := make(map[string]*Round, len(res.Rounds))
	ansByRole := make(map[string]string, len(records))
	var sumEstIn, sumRepIn, sumEstOut, sumRepOut int

	for i := range res.Rounds {
		r := &res.Rounds[i]
		byRole[r.Role] = r
		if r.PoolHop {
			res.PoolHopDetected = true
		}
		if r.Error != "" {
			continue
		}
		if r.InputReported {
			sumEstIn += r.EstimatedInput
			sumRepIn += r.ReportedInput
		}
		if r.OutputReported {
			sumEstOut += r.EstimatedOutput
			sumRepOut += r.ReportedOutput
		}
	}
	for _, rec := range records {
		if rec.roundIdx >= 0 && rec.roundIdx < len(res.Rounds) {
			ansByRole[res.Rounds[rec.roundIdx].Role] = rec.answerText
		}
	}

	// Dimension C: Fixed overhead isolated from Turn 1 ("Hi").
	if t1 := byRole["anchor"]; t1 != nil && t1.Error == "" && t1.InputReported {
		overhead := t1.ReportedInput - anchorUserTokens
		if overhead < 0 {
			overhead = 0
		}
		res.FixedOverhead = intPtr(overhead)
	}

	var extraNotes []string
	// Dimension A: Input multiplier via calibrated Turn 4 payload (+ optional Turn 5 confirmation).
	res.PayloadStatus = "unknown"
	t4 := byRole["payload"]
	t5 := byRole["confirm"]
	if t4 != nil && t4.Error == "" && t4.InputReported && t4.DeltaEstimatedInput > 0 {
		switch {
		case t4.PoolHop:
			res.PoolHopDetected = true
			res.PayloadStatus = "pool_hop"
		case t4.DeltaInputInflationPct != nil && *t4.DeltaInputInflationPct < PayloadElevatedPct:
			res.PayloadExpectedInput = intPtr(t4.DeltaEstimatedInput)
			res.PayloadReportedDelta = intPtr(t4.DeltaReportedInput)
			res.PayloadInputInflationPct = floatPtr(*t4.DeltaInputInflationPct)
			res.PayloadStatus = "normal"
		case t4.DeltaInputInflationPct != nil && *t4.DeltaInputInflationPct >= PayloadElevatedPct:
			if t5 != nil && t5.Error == "" && t5.InputReported && t5.DeltaEstimatedInput > 0 {
				if t5.PoolHop || t5.DeltaInputInflationPct == nil || *t5.DeltaInputInflationPct < PayloadElevatedPct {
					t4.PoolHop = true
					res.PoolHopDetected = true
					res.PayloadStatus = "pool_hop"
				} else {
					chosen := t4
					if *t5.DeltaInputInflationPct < *t4.DeltaInputInflationPct {
						chosen = t5
					}
					confirmed := round1(*chosen.DeltaInputInflationPct)
					res.PayloadExpectedInput = intPtr(chosen.DeltaEstimatedInput)
					res.PayloadReportedDelta = intPtr(chosen.DeltaReportedInput)
					res.PayloadInputInflationPct = &confirmed
					res.PayloadStatus = classifyPayloadPct(confirmed)
				}
			} else {
				// Turn 5 failed transiently; avoid confirming "inflated" from a single unverified turn.
				pct := round1(*t4.DeltaInputInflationPct)
				res.PayloadExpectedInput = intPtr(t4.DeltaEstimatedInput)
				res.PayloadReportedDelta = intPtr(t4.DeltaReportedInput)
				res.PayloadInputInflationPct = &pct
				res.PayloadStatus = "elevated"
				extraNotes = append(extraNotes, "第五轮未取得有效复核结果，输入增加量暂记为偏高。")
			}
		}
	}

	// Detect hidden unattributed reasoning on tiny turns (State 2b).
	tinyExcessCount := 0
	echoOrPayloadExcess := false
	for _, role := range []string{"anchor", "echo", "payload", "confirm"} {
		r := byRole[role]
		if tinyTurnHasHiddenThinking(r, ansByRole[role], rate) {
			r.ReasoningUnattributed = true
			tinyExcessCount++
			if role == "echo" || role == "payload" {
				echoOrPayloadExcess = true
			}
		}
	}
	tinyHiddenThinking := echoOrPayloadExcess || tinyExcessCount >= 2

	// Dimension B: Output-vs-Echo conservation (Turn 2 output vs Turn 2->3 input delta).
	res.EchoStatus = "unknown"
	t2 := byRole["generate"]
	t3 := byRole["echo"]
	if t2 != nil && t2.Error == "" && t2.InputReported && t2.OutputReported && t3 != nil && t3.Error == "" && t3.InputReported {
		if t3.PoolHop {
			res.PoolHopDetected = true
			res.EchoStatus = "pool_hop"
			t2.OutputInflationPct = nil
			t2.OutputRatio = nil
		} else if t3.DeltaReportedInput < minEchoVisibleDelta {
			if t2.ThinkingTokens == 0 && (t2.HasReasoningBlock || tinyHiddenThinking) {
				res.EchoStatus = "unattributed_reasoning"
				res.EchoReportedOutput = intPtr(t2.ReportedOutput)
				t2.ReasoningUnattributed = true
				t3.ReasoningUnattributed = true
			}
			t2.OutputInflationPct = nil
			t2.OutputRatio = nil
		} else {
			vis := t3.DeltaReportedInput - echoFramingTokens
			if vis < 1 {
				vis = 1
			}
			res.EchoVisibleTokens = intPtr(vis)
			res.EchoReportedOutput = intPtr(t2.ReportedOutput)
			res.EchoThinkingTokens = intPtr(t2.ThinkingTokens)

			switch {
			case t2.ThinkingTokens > 0 && t2.ReportedOutput > t2.ThinkingTokens:
				// State 1a: Explicit positive thinking_tokens billed inside output_tokens.
				eff := t2.ReportedOutput - t2.ThinkingTokens
				pct := calcPct(eff, vis)
				if float64(eff) < 0.70*float64(vis) {
					extraNotes = append(extraNotes, "扣除上游报告的思考用量后，剩余用量低于可见回答的估算值。已按可见回答核对。")
				}
				res.EchoEffectiveOutput = intPtr(eff)
				res.EchoOutputInflationPct = pct
				if pct != nil {
					res.EchoStatus = classifyEchoPct(*pct)
				}
				t2.EstimatedOutput = vis
				t2.OutputRatio, t2.OutputInflationPct = calcRatioAndPct(eff, vis)

			case t2.ThinkingTokens > 0 && t2.ReportedOutput <= t2.ThinkingTokens:
				// Some providers report thinking_tokens separately from visible output_tokens.
				if float64(t2.ReportedOutput) >= 0.70*float64(vis) && float64(t2.ReportedOutput) <= 1.25*float64(vis) {
					eff := t2.ReportedOutput
					pct := calcPct(eff, vis)
					res.EchoEffectiveOutput = intPtr(eff)
					res.EchoOutputInflationPct = pct
					if pct != nil {
						res.EchoStatus = classifyEchoPct(*pct)
					}
					t2.EstimatedOutput = vis
					t2.OutputRatio, t2.OutputInflationPct = calcRatioAndPct(eff, vis)
				} else {
					res.EchoStatus = "unattributed_reasoning"
					t2.ReasoningUnattributed = true
					t3.ReasoningUnattributed = true
					t2.OutputInflationPct = nil
					t2.OutputRatio = nil
				}

			case t2.ThinkingTokensReported && t2.ThinkingTokens == 0 && !t2.HasReasoningBlock:
				// State 1b: Upstream explicitly reported 0 thinking tokens and emitted no reasoning block.
				eff := t2.ReportedOutput
				pct := calcPct(eff, vis)
				res.EchoEffectiveOutput = intPtr(eff)
				res.EchoOutputInflationPct = pct
				if pct != nil {
					res.EchoStatus = classifyEchoPct(*pct)
				}
				t2.EstimatedOutput = vis
				t2.OutputRatio, t2.OutputInflationPct = calcRatioAndPct(eff, vis)

			case t2.ThinkingTokens == 0 && (t2.HasReasoningBlock || tinyHiddenThinking):
				// State 2: Unattributed summarized/hidden reasoning -> zero false positives.
				res.EchoStatus = "unattributed_reasoning"
				t2.ReasoningUnattributed = true
				t3.ReasoningUnattributed = true
				t2.OutputInflationPct = nil
				t2.OutputRatio = nil

			default:
				// State 3: Silent non-split endpoint without reasoning indicators.
				eff := t2.ReportedOutput
				pct := calcPct(eff, vis)
				res.EchoEffectiveOutput = intPtr(eff)
				res.EchoOutputInflationPct = pct
				if pct != nil {
					status := classifyEchoPct(*pct)
					if status == "inflated" &&
						isReasoningCapableModel(model) &&
						res.PayloadStatus != "inflated" &&
						res.PayloadStatus != "elevated" &&
						t2.FirstByteMs >= 2500 {
						status = "elevated"
						extraNotes = append(extraNotes, "上游未拆分思考用量，无法区分隐藏思考和额外输出。本次只提示用量偏高。")
					}
					res.EchoStatus = status
				}
				t2.EstimatedOutput = vis
				t2.OutputRatio, t2.OutputInflationPct = calcRatioAndPct(eff, vis)
			}
		}
	} else if t2 != nil {
		t2.OutputInflationPct = nil
		t2.OutputRatio = nil
	}

	// Map v2 primary signals onto v1 aggregate fields for backward compatibility.
	res.InputInflationPct = res.PayloadInputInflationPct
	res.DeltaInputInflationPct = res.PayloadInputInflationPct
	res.MaxInputInflationPct = res.PayloadInputInflationPct
	res.OutputInflationPct = res.EchoOutputInflationPct
	res.MaxOutputInflationPct = res.EchoOutputInflationPct

	if res.PayloadExpectedInput != nil && res.PayloadReportedDelta != nil {
		res.TotalEstimatedInput = *res.PayloadExpectedInput
		res.TotalReportedInput = *res.PayloadReportedDelta
	} else {
		res.TotalEstimatedInput = sumEstIn
		res.TotalReportedInput = sumRepIn
	}
	if res.EchoVisibleTokens != nil {
		res.TotalEstimatedOutput = *res.EchoVisibleTokens
	} else {
		res.TotalEstimatedOutput = sumEstOut
	}
	if res.EchoEffectiveOutput != nil {
		res.TotalReportedOutput = *res.EchoEffectiveOutput
	} else if res.EchoReportedOutput != nil {
		res.TotalReportedOutput = *res.EchoReportedOutput
	} else {
		res.TotalReportedOutput = sumRepOut
	}

	if res.EchoStatus == "unattributed_reasoning" {
		extraNotes = append(extraNotes, "上游未拆分思考用量，本次不判断这部分输出是否偏高。")
	}
	if res.PoolHopDetected {
		extraNotes = append(extraNotes, "相邻轮次的输入或缓存用量不一致，无法确认是否切换了上游账号。")
	}
	if len(extraNotes) > 0 {
		res.Note += " " + strings.Join(extraNotes, " ")
	}

	// Overall verdict status = max severity across valid dimensions.
	maxSev := statusSeverity(res.PayloadStatus)
	if echoSev := statusSeverity(res.EchoStatus); echoSev > maxSev {
		maxSev = echoSev
	}

	inStr := formatSignedPct(res.PayloadInputInflationPct)
	if res.PayloadStatus == "pool_hop" {
		inStr = "跨轮用量不一致"
	}
	outStr := formatSignedPct(res.EchoOutputInflationPct)
	switch res.EchoStatus {
	case "unattributed_reasoning":
		outStr = "含未拆分思考"
	case "pool_hop":
		outStr = "跨轮用量不一致"
	}

	switch maxSev {
	case 3:
		res.Status = "inflated"
		res.Reason = fmt.Sprintf("输入增量偏差 %s，输出偏差 %s。报告用量明显高于估算，实际计费需向上游核实。", inStr, outStr)
	case 2:
		res.Status = "elevated"
		res.Reason = fmt.Sprintf("输入增量偏差 %s，输出偏差 %s。部分用量高于参考范围，实际计费需向上游核实。", inStr, outStr)
	case 1:
		res.Status = "normal"
		res.Reason = fmt.Sprintf("输入增量偏差 %s，输出偏差 %s。可核对的用量在参考范围内，本项不计分。", inStr, outStr)
	default:
		res.Status = "unknown"
		if res.PayloadStatus == "pool_hop" || res.EchoStatus == "pool_hop" {
			res.Reason = "跨轮用量不一致，无法判断用量是否偏高。请换时段补测。"
		} else {
			res.Reason = "上游提供的有效用量不足，无法判断。请核查各轮用量后补测。"
		}
	}
}
