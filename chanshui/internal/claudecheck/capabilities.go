package claudecheck

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/kiss-kedaya/chanshui/internal/gateway"
)

const (
	pdfMinPageTokens    = 800
	effortMinTokenDelta = 20
	effortMinRatio      = 1.15
)

const structuredFormatField = `(?:body\.)?(?:output_config(?:\.format(?:\.\w+)*)?|output_format|structured[ _]output)`
const optionalFieldQuote = `[\x22\x27\x60]?`

var structuredRejectionBeforeField = regexp.MustCompile(
	`\b(?:unknown|unrecognized|unsupported|does not support|doesn't support)(?:\s+(?:field|parameter|option))?(?:\s*:\s*|\s+)` +
		optionalFieldQuote + structuredFormatField + optionalFieldQuote + `(?:$|[^\w.\[\x22\x27\x60])`)
var structuredRejectionAfterField = regexp.MustCompile(
	`(?:^|[^\w.])` + optionalFieldQuote + structuredFormatField + optionalFieldQuote +
		`(?:\s*:\s*extra inputs\b|\s+(?:was rejected|(?:is\s+)?(?:not (?:supported|allowed|permitted|available)|unsupported))\b)`)

// structuredOutput verifies Anthropic JSON-schema structured output support
// (structured-outputs-2025-11-13). Tries output_config.format first and falls
// back once to top-level output_format for older beta implementations.
func structuredOutput(ctx context.Context, c Caller, model string, timeoutSeconds int, useV12Rules bool) Check {
	check := Check{Name: "structured_output", Title: "结构化输出"}
	v13 := gateway.UsesLogicalRetryPolicy(ctx)
	ctx = gateway.WithLogicalRequest(ctx)
	schema := map[string]any{
		"type": "json_schema",
		"schema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"status": map[string]any{"type": "string", "enum": []string{"ok"}},
				"sum":    map[string]any{"type": "integer"},
			},
			"required":             []string{"status", "sum"},
			"additionalProperties": false,
		},
	}
	msgs := []any{map[string]any{"role": "user", "content": "Compute 17 + 25 and respond strictly matching the JSON schema."}}
	first := gateway.WithRetryFallback(ctx, func(_ int, reason string) bool { return structuredFormatRejected(reason) })
	res, err := postWithCompletionValidation(first, c, map[string]any{
		"model": model, "max_tokens": 64,
		"output_config": map[string]any{"format": schema},
		"messages":      msgs,
	}, structuredBeta, timeoutSeconds, func(res Result) error { return res.completionError(64) })
	if err != nil {
		check.Skipped = true
		check.Detail = err.Error()
		if v13 {
			check.Detail = fmt.Sprintf("结构化请求失败（已尝试 %d 次）：%s。请核查该接口后补测。", gateway.LogicalRequestAttempts(ctx), err)
		}
		return check
	}
	fallback := false
	if v13 && (res.Status == 400 || res.Status == 422) {
		fallback = structuredFormatRejected(res.Err)
	} else if !v13 && res.Status == 400 {
		lower := strings.ToLower(res.Err)
		fallback = strings.Contains(lower, "output_config") || strings.Contains(lower, "extra inputs") || strings.Contains(lower, "format")
	}
	if fallback && gateway.LogicalRequestAllowed(ctx) {
		gateway.RecordLogicalFailure(ctx, res.httpFailure())
		res2, err2 := postWithCompletionValidation(ctx, c, map[string]any{
			"model": model, "max_tokens": 64,
			"output_format": schema,
			"messages":      msgs,
		}, structuredBeta, timeoutSeconds, func(res Result) error { return res.completionError(64) })
		if err2 == nil {
			res = res2
		} else if v13 {
			check.Status = res2.Status
			check.Skipped = true
			check.Detail = fmt.Sprintf("结构化旧格式补试失败（已尝试 %d 次）：%s。请核查该接口的回包后补测。", gateway.LogicalRequestAttempts(ctx), err2)
			return check
		}
	}
	check.Status = res.Status
	switch {
	case v13 && res.Status != 200:
		check.Skipped = unstable(ctx, res.Status)
		detail := res.httpFailure()
		if gateway.UsesHubV14RetryPolicy(ctx) {
			detail = gateway.LogicalFailureDetail(ctx, detail, "")
		}
		check.Detail = fmt.Sprintf("结构化请求失败（已尝试 %d 次）：%s。请核查该接口的回包后补测。", gateway.LogicalRequestAttempts(ctx), detail)
		return check
	case res.Status != 200:
		check.rejectHTTP(ctx, res)
		return check
	}
	raw := strings.TrimSpace(res.Answer)
	if v13 {
		if reason := res.interruption(); reason != "" {
			check.Skipped = true
			check.Detail = "本次结构化输出未能验证：" + reason + "。请核查上游回包后补测。"
		} else {
			check.Pass = matchesStructuredSchema(raw)
			if check.Pass {
				check.Detail = "严格 JSON 解析通过：" + clip(raw, 80)
			} else {
				check.Detail = "JSON 正文须仅包含独立的 status 和 sum 字段，值分别为 ok 和整数 42。实际正文：" + clip(raw, 100)
			}
		}
		return check
	}

	var out struct {
		Status string `json:"status"`
		Sum    int    `json:"sum"`
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		check.Detail = "返回非严格 JSON：" + clip(raw, 100)
		return check
	}
	statusOK := out.Status == "ok" || (useV12Rules && strings.EqualFold(out.Status, "ok"))
	if !statusOK || out.Sum != 42 {
		check.Detail = "JSON 内容不符合 schema：" + clip(raw, 100)
		return check
	}
	check.Pass = true
	check.Detail = "严格 JSON 解析通过：" + clip(raw, 80)
	return check
}

func structuredFormatRejected(reason string) bool {
	return gateway.MatchesRejectedRequestOption(reason, func(clause string) bool {
		return structuredRejectionBeforeField.MatchString(clause) || structuredRejectionAfterField.MatchString(clause)
	})
}

func matchesStructuredSchema(raw string) bool {
	decoder := json.NewDecoder(strings.NewReader(raw))
	open, err := decoder.Token()
	if err != nil || open != json.Delim('{') {
		return false
	}
	var statusOK, sumOK bool
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return false
		}
		switch key {
		case "status":
			var status string
			if statusOK || decoder.Decode(&status) != nil || !strings.EqualFold(status, "ok") {
				return false
			}
			statusOK = true
		case "sum":
			var sum int
			if sumOK || decoder.Decode(&sum) != nil || sum != 42 {
				return false
			}
			sumOK = true
		default:
			return false
		}
	}
	close, err := decoder.Token()
	if err != nil || close != json.Delim('}') {
		return false
	}
	_, err = decoder.Token()
	return statusOK && sumOK && err == io.EOF
}

// effortScaling compares reasoning volume on the same short-answer prompt.
func effortScaling(ctx context.Context, c Caller, model string, timeoutSeconds, outputLimit int) Check {
	check := Check{Name: "effort_scaling", Title: "effort 实效校验"}
	prompt := "Find the smallest positive integer n such that n ≡ 3 (mod 7), n ≡ 5 (mod 11), and n ≡ 8 (mod 13), then compute the sum of digits of n^2. Reply with ONLY the final integer and no explanation."
	budget := 4096
	if outputLimit > 0 {
		budget = min(budget, outputLimit)
	}
	ask := func(level string) (Result, error) {
		return c.PostMessagesRaw(ctx, map[string]any{
			"model": model, "max_tokens": budget,
			"thinking":      map[string]any{"type": "adaptive"},
			"output_config": map[string]string{"effort": level},
			"messages":      []any{map[string]any{"role": "user", "content": prompt}},
		}, effortBeta, timeoutSeconds)
	}
	low, err := ask("low")
	if err != nil {
		check.Skipped = true
		check.Detail = err.Error()
		return check
	}
	if low.Status != 200 {
		check.rejectHTTP(ctx, low)
		if effortUnsupported(ctx, low.Status, low.Err) {
			check.Skipped = true
			check.Detail = "该型号不支持 effort 参数，跳过"
		}
		return check
	}
	high, err := ask("high")
	if err != nil {
		check.Skipped = true
		check.Detail = err.Error()
		return check
	}
	check.Status = high.Status
	if high.Status != 200 {
		check.rejectHTTP(ctx, high)
		if effortUnsupported(ctx, high.Status, high.Err) {
			check.Skipped = true
			check.Detail = "该型号不支持 effort 参数，跳过"
		}
		return check
	}
	lowCapped, highCapped := low.StopReason == "max_tokens", high.StopReason == "max_tokens"
	if lowCapped {
		check.Skipped = true
		check.Detail = "低档达到输出上限，暂时无法确认档位是否生效。请核查输出预算后补测。"
		if highCapped {
			check.Detail = "高低档都达到输出上限，暂时无法确认档位是否生效。请核查输出预算后补测。"
		}
		return check
	}
	if low.OutputTokens <= 0 || high.OutputTokens <= 0 {
		check.Skipped = true
		check.Detail = "缺少有效 output_tokens，按不定处理"
		return check
	}
	if low.ThinkingTokens > 0 && effortIncrease(low.ThinkingTokens, high.ThinkingTokens, effortMinTokenDelta) {
		check.Pass = true
		check.Detail = fmt.Sprintf("thinking low=%d high=%d（总输出 %d→%d）tokens，effort 档位生效", low.ThinkingTokens, high.ThinkingTokens, low.OutputTokens, high.OutputTokens)
		return check
	}
	if (low.ThinkingLen == 0 && high.ThinkingLen >= 40) ||
		(low.ThinkingLen > 0 && effortIncrease(low.ThinkingLen, high.ThinkingLen, 80)) {
		check.Pass = true
		check.Detail = fmt.Sprintf("low=%d high=%d tokens（思考 %d→%d 字），effort 档位生效", low.OutputTokens, high.OutputTokens, low.ThinkingLen, high.ThinkingLen)
		return check
	}
	if effortIncrease(low.OutputTokens, high.OutputTokens, effortMinTokenDelta) {
		check.Pass = true
		check.Detail = fmt.Sprintf("low=%d high=%d tokens，effort 档位生效", low.OutputTokens, high.OutputTokens)
		return check
	}
	if highCapped {
		check.Skipped = true
		check.Detail = "高档达到输出上限，暂时无法确认档位是否生效。请核查输出预算后补测。"
		return check
	}
	if gateway.UsesLogicalRetryPolicy(ctx) {
		check.Detail = fmt.Sprintf("本次低档和高档的输出分别为 %d 和 %d tokens，未观察到思考或输出用量有明显差异。", low.OutputTokens, high.OutputTokens)
		return check
	}
	check.Detail = fmt.Sprintf("low=%d high=%d tokens，高档未显著增加思考/输出", low.OutputTokens, high.OutputTokens)
	return check
}

func effortIncrease(low, high, minDelta int) bool {
	return low > 0 && high > low && (high-low >= minDelta || float64(high)/float64(low) >= effortMinRatio)
}

func effortUnsupported(ctx context.Context, status int, errText string) bool {
	if gateway.UsesLogicalRetryPolicy(ctx) {
		return (status == 400 || status == 422) && gateway.RejectsRequestOption(errText, "effort", "output_config", "adaptive")
	}
	if status != 400 {
		return false
	}
	lower := strings.ToLower(errText)
	return strings.Contains(lower, "not supported") ||
		strings.Contains(lower, "effort") ||
		strings.Contains(lower, "output_config") ||
		strings.Contains(lower, "adaptive")
}

// contextManagement verifies server-side context-management-2025-06-27
// (clear_tool_uses_20250919) actually runs and reports applied_edits >= 1
// instead of silently returning 200 with empty applied_edits.
func contextManagement(ctx context.Context, c Caller, model string, timeoutSeconds int) Check {
	check := Check{Name: "context_management", Title: "上下文清理"}
	body := map[string]any{
		"model":      model,
		"max_tokens": 32,
		"tools": []any{map[string]any{
			"name":        "fetch_log",
			"description": "Fetch a server log segment by ID.",
			"input_schema": map[string]any{
				"type":       "object",
				"properties": map[string]any{"id": map[string]string{"type": "string"}},
				"required":   []string{"id"},
			},
		}},
		"messages": []any{
			map[string]any{"role": "user", "content": "Fetch log segment seg-1."},
			map[string]any{"role": "assistant", "content": []any{
				map[string]any{"type": "tool_use", "id": "toolu_01ChanshuiCtxMgmt01", "name": "fetch_log", "input": map[string]string{"id": "seg-1"}},
			}},
			map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "tool_result", "tool_use_id": "toolu_01ChanshuiCtxMgmt01", "content": compactCorpus(3600)},
			}},
			map[string]any{"role": "assistant", "content": "Fetched log seg-1."},
			map[string]any{"role": "user", "content": "Reply OK."},
		},
		"context_management": map[string]any{
			"edits": []any{map[string]any{
				"type":           "clear_tool_uses_20250919",
				"trigger":        map[string]any{"type": "input_tokens", "value": 1000},
				"keep":           map[string]any{"type": "tool_uses", "value": 0},
				"clear_at_least": map[string]any{"type": "input_tokens", "value": 500},
			}},
		},
	}
	res, err := c.PostMessagesRaw(ctx, body, contextMgmtBeta, timeoutSeconds)
	if err != nil {
		check.Skipped = true
		check.Detail = err.Error()
		return check
	}
	check.Status = res.Status
	switch {
	case res.Status != 200:
		check.rejectHTTP(ctx, res)
	case res.AppliedEdits >= 1:
		check.Pass = true
		if res.ClearedInputTokens > 0 {
			check.Detail = fmt.Sprintf("applied_edits=%d，清理 %d tokens（输入 %d）", res.AppliedEdits, res.ClearedInputTokens, res.InputTokens)
		} else {
			check.Detail = fmt.Sprintf("applied_edits=%d（输入 %d tokens）", res.AppliedEdits, res.InputTokens)
		}
	case gateway.UsesLogicalRetryPolicy(ctx):
		check.Skipped = true
		check.Detail = "本次未观察到上下文清理事件。请核查上游回包后补测。"
	default:
		check.Detail = fmt.Sprintf("HTTP 200 但 applied_edits=0（输入 %d tokens），疑似静默失效", res.InputTokens)
	}
	return check
}

// pdfBilling sends a minimal spec-compliant 1-page PDF document block. Native
// Anthropic Claude bills PDF pages by page rendering (~1,350+ input tokens per
// page), whereas relays that extract PDFs to plain text bill <150 tokens.
func pdfBilling(ctx context.Context, c Caller, model string, timeoutSeconds int) Check {
	check := Check{Name: "pdf_billing", Title: "PDF 按页计费"}
	res, err := c.PostMessagesRaw(ctx, map[string]any{
		"model": model, "max_tokens": 16,
		"messages": []any{map[string]any{
			"role": "user",
			"content": []any{
				map[string]any{
					"type": "document",
					"source": map[string]any{
						"type":       "base64",
						"media_type": "application/pdf",
						"data":       minimalSinglePagePDFBase64(),
					},
				},
				map[string]any{"type": "text", "text": "Reply OK."},
			},
		}},
	}, "", timeoutSeconds)
	if err != nil {
		check.Skipped = true
		check.Detail = err.Error()
		return check
	}
	check.Status = res.Status
	switch {
	case res.Status != 200:
		check.rejectHTTP(ctx, res)
	case gateway.UsesLogicalRetryPolicy(ctx):
		total, valid := res.totalInput()
		switch {
		case valid && total >= pdfMinPageTokens:
			check.Pass = true
			if res.CacheUsageValid {
				check.Detail = fmt.Sprintf("总输入 %d tokens（未缓存 %d、缓存读取 %d、缓存写入 %d），达到单页用量门槛 %d tokens。", total, res.InputTokens, res.CacheRead, res.CacheCreation5m+res.CacheCreation1h, pdfMinPageTokens)
			} else {
				check.Detail = fmt.Sprintf("完整输入用量无法核实，已报告的输入至少 %d tokens，足以达到单页用量门槛 %d tokens。", total, pdfMinPageTokens)
			}
		case !valid || !res.CacheUsageValid:
			check.Skipped = true
			check.Detail = "回包缺少可核实的完整输入用量。请核查上游用量后补测。"
			if valid && total > 0 {
				check.Detail = fmt.Sprintf("已报告的输入至少 %d tokens，完整输入用量无法核实，暂时无法判断是否达到单页用量门槛 %d tokens。请核查上游用量后补测。", total, pdfMinPageTokens)
			}
		default:
			check.Detail = fmt.Sprintf("总输入 %d tokens，低于单页用量门槛 %d tokens。", total, pdfMinPageTokens)
		}
	case res.InputTokens <= 0:
		check.Skipped = true
		check.Detail = "缺少 input_tokens，按不定处理"
	case res.InputTokens >= pdfMinPageTokens:
		check.Pass = true
		check.Detail = fmt.Sprintf("input_tokens=%d（按页计费，符合官方基线）", res.InputTokens)
	default:
		check.Detail = fmt.Sprintf("input_tokens=%d 远低于单页基线，疑似 PDF 被抽成纯文本", res.InputTokens)
	}
	return check
}

// minimalSinglePagePDF generates a valid 1-page PDF 1.4 with exact xref offsets.
func minimalSinglePagePDF() []byte {
	stream := "BT /F1 18 Tf 72 720 Td (Chanshui PDF page billing probe.) Tj ET\n"
	objects := []string{
		"1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n",
		"2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count 1 >>\nendobj\n",
		"3 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 4 0 R >> >> /Contents 5 0 R >>\nendobj\n",
		"4 0 obj\n<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>\nendobj\n",
		fmt.Sprintf("5 0 obj\n<< /Length %d >>\nstream\n%sendstream\nendobj\n", len(stream), stream),
	}
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objects))
	for i, obj := range objects {
		offsets[i] = buf.Len()
		buf.WriteString(obj)
	}
	xrefStart := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n0000000000 65535 f \n", len(objects)+1)
	for _, off := range offsets {
		fmt.Fprintf(&buf, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objects)+1, xrefStart)
	return buf.Bytes()
}

func minimalSinglePagePDFBase64() string {
	return base64.StdEncoding.EncodeToString(minimalSinglePagePDF())
}
