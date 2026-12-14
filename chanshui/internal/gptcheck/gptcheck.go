// Package gptcheck checks Responses protocol behavior. The historical status
// strings describe the observed protocol only, never the identity of a model.
package gptcheck

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/kiss-kedaya/chanshui/internal/gateway"
)

type Check struct {
	Name          string `json:"name"`
	Title         string `json:"title"`
	Pass          bool   `json:"pass"`
	Skipped       bool   `json:"skipped,omitempty"`
	NotApplicable bool   `json:"not_applicable,omitempty"`
	Soft          bool   `json:"soft,omitempty"`
	Status        int    `json:"status,omitempty"`
	Detail        string `json:"detail,omitempty"`
}

type Verdict struct {
	Model            string  `json:"model"`
	Status           string  `json:"status"` // "official", "suspicious", "unofficial", "unknown"
	ServiceTier      string  `json:"service_tier,omitempty"`
	SoftlandDetected bool    `json:"softland_detected,omitempty"`
	HardPassed       int     `json:"hard_passed"`
	HardTotal        int     `json:"hard_total"`
	Checks           []Check `json:"checks"`
	Summary          string  `json:"summary"`
	Error            string  `json:"error,omitempty"`
}

var validServiceTiers = map[string]bool{
	"default":  true,
	"priority": true,
	"flex":     true,
	"scale":    true,
	"auto":     true,
}

// One streaming request supplies both wire and service-tier evidence. The
// remaining three independent checks share the Hub transport's request limits.
func Run(ctx context.Context, c gateway.Client, model string, timeoutSeconds int) Verdict {
	model = strings.TrimSpace(model)
	v := Verdict{Model: model, Status: "unknown", Checks: []Check{
		{Name: "responses_wire", Title: "Responses 原生协议"},
		{Name: "param_strictness", Title: "参数边界校验"},
		{Name: "reasoning_effort", Title: "推理参数支持"},
		{Name: "service_tier", Title: "服务档位回显", Soft: true},
		{Name: "encrypted_reasoning", Title: "加密推理块支持", Soft: true},
	}}
	c.Mode = strings.ToLower(strings.TrimSpace(c.Mode))
	c.UseV15ProbeRules = true
	if !gateway.IsGPTCacheModel(model) || c.Mode == "chat" || c.Mode == "anthropic" || c.Mode == "messages" {
		v.Summary = "当前型号或协议不适用，没有发送这项请求。"
		for i := range v.Checks {
			v.Checks[i].skip(v.Summary, true)
		}
		return v
	}
	if strings.TrimSpace(c.BaseURL) == "" {
		v.Error = "所选账号缺少上游地址，未发送 GPT 协议核对请求。请补全地址后补测本项。"
		v.Summary = v.Error
		for i := range v.Checks {
			v.Checks[i].skip(v.Error, false)
		}
		return v
	}
	wire, strict, effort, tier, enc := &v.Checks[0], &v.Checks[1], &v.Checks[2], &v.Checks[3], &v.Checks[4]
	res, err := c.PostChatRaw(ctx, "/responses", map[string]any{
		"model": model, "input": "Reply OK", "max_output_tokens": 16, "stream": true,
	}, probeTimeout(timeoutSeconds, 35))
	wire.Status, tier.Status = res.Status, res.Status
	if res.Status == http.StatusNotFound || res.Status == http.StatusMethodNotAllowed {
		v.Summary = "所选 Responses 接口未开放，主检查失败，其余依赖项未发送。请核对账号接口。"
		wire.Detail = v.Summary + " " + responseDetail(res, err, c.Key)
		if c.Mode != "openai" {
			v.Summary = "上游没有开放 Responses 接口，已跳过本项。请核对账号接口。"
			wire.skip(v.Summary+" "+responseDetail(res, err, c.Key), true)
		} else {
			v.Status, v.HardTotal = "unofficial", 1
		}
		for i := 1; i < len(v.Checks); i++ {
			v.Checks[i].skip("上游未开放 Responses 接口，未执行这项检查。", true)
		}
		return v
	}
	if wire.unavailable(res, err, c.Key) || res.Status != http.StatusOK {
		if !wire.Skipped {
			wire.Detail = "上游没有接受 Responses 请求。" + responseDetail(res, err, c.Key)
		}
		tier.skip("未取得服务档位，详见主检查。", true)
	} else {
		data := inspectResponse(res)
		data.checkWire(wire)
		v.ServiceTier = data.checkTier(tier, c.Key)
	}
	if !isReasoningModel(model) {
		effort.skip("当前型号不适用推理档位检查。", true)
		enc.skip("当前型号不适用加密推理检查。", true)
	} else if !wire.Pass {
		enc.skip("主检查未通过，未发送加密推理请求。", true)
	}
	// Never send dependent probes once the upstream explicitly denies
	// access. Other checks retain the results of their own logical requests.
	wireReason := wire.Detail
	if gateway.UsesHubV15RetryPolicy(ctx) {
		wireReason = res.Err
	}
	if ctx.Err() != nil || res.Status == 401 || res.Status == 403 || gateway.RejectsCredentialsOrModel(wireReason) || gateway.IsClaudeCodeClientGateText(wireReason) || gateway.IsCodexClientGateText(wireReason) {
		for _, chk := range []*Check{strict, effort} {
			if !chk.NotApplicable {
				chk.skip("主检查请求未完成，已停止后续请求。请核对上游提示后补测本项。", false)
			}
		}
	} else {
		var wg sync.WaitGroup
		for _, chk := range []*Check{strict, effort, enc} {
			if chk.NotApplicable {
				continue
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				chk.probe(ctx, c, model, timeoutSeconds)
			}()
		}
		wg.Wait()
	}
	unfinished := false
	for _, chk := range v.Checks {
		if chk.NotApplicable || chk.Soft {
			continue
		}
		v.HardTotal++
		switch {
		case chk.Skipped:
			unfinished = true
		case chk.Pass:
			v.HardPassed++
		case chk.Status == http.StatusOK && (chk.Name == "param_strictness" || chk.Name == "reasoning_effort"):
			v.SoftlandDetected = true
		}
	}
	v.Summary = fmt.Sprintf("核心协议检查通过 %d/%d。", v.HardPassed, v.HardTotal)
	switch {
	case v.SoftlandDetected:
		v.Status = "unofficial"
		v.Summary += "上游接受了非法参数，本项计零分。"
	case unfinished:
		v.Summary += "部分检查未完成，已保留通过项。请核对各项提示，可补测本项。"
	case v.HardPassed == v.HardTotal:
		v.Status = "official"
		v.Summary += "符合 Responses 协议特征，通过也不能验明型号。"
	case v.HardPassed == 0:
		v.Status = "unofficial"
		v.Summary += "与 Responses 协议特征不符，请核对账号接口。"
	default:
		v.Status = "suspicious"
		v.Summary += "部分协议特征不符，请核对各项提示。"
	}
	return v
}

func (chk *Check) skip(reason string, notApplicable bool) {
	chk.Skipped, chk.NotApplicable, chk.Detail = true, notApplicable, reason
}
func responseDetail(res gateway.ChatRawResult, err error, key string) string {
	if err != nil {
		return gateway.Redact(gateway.RedactSecret(err.Error(), key))
	}
	return fmt.Sprintf("HTTP %d，%s", res.Status, gateway.UpstreamResponseDetail(res.Body, key))
}
func (chk *Check) unavailable(res gateway.ChatRawResult, err error, key string) bool {
	chk.Status = res.Status
	if err == nil && !shouldSkipStrictProbe(res.Status, res.Body, res.Err) && !gateway.RejectsCredentialsOrModel(res.Err) {
		return false
	}
	chk.skip(chk.Title+"未完成。"+responseDetail(res, err, key)+"。请核对上游提示，可补测本项。", false)
	return true
}
func (chk *Check) probe(ctx context.Context, c gateway.Client, model string, timeoutSeconds int) {
	body := map[string]any{"model": model, "input": "hi", "max_output_tokens": 16, "stream": true}
	limit := 25
	switch chk.Name {
	case "param_strictness":
		body["temperature"], body["top_p"] = 99, 5
	case "reasoning_effort":
		body["reasoning"] = map[string]string{"effort": "ultra_invalid_tier"}
	case "encrypted_reasoning":
		limit = 45
		body["input"], body["store"], body["include"] = "What is 19*23?", false, []string{"reasoning.encrypted_content"}
		body["reasoning"], body["max_output_tokens"] = map[string]string{"effort": "low"}, 64
	}
	if chk.Name == "param_strictness" || chk.Name == "reasoning_effort" {
		ctx = gateway.WithExpectedRejection(ctx, func(status int, reason string) bool {
			return gateway.ParameterRejection(status, reason) && !isRateLimit400(status, nil, reason)
		})
	}
	res, err := c.PostChatRaw(ctx, "/responses", body, probeTimeout(timeoutSeconds, limit))
	if chk.unavailable(res, err, c.Key) {
		return
	}
	if chk.Name == "encrypted_reasoning" {
		if res.Status != http.StatusOK {
			chk.Detail = "加密推理检查未通过。" + responseDetail(res, err, c.Key)
			return
		}
		data := inspectResponse(res)
		switch {
		case data.encryptedLen > 0:
			chk.Pass = true
			chk.Detail = fmt.Sprintf("返回加密推理内容，共 %d 字符。", data.encryptedLen)
		case data.reasoning > 0:
			chk.Pass = true
			chk.Detail = fmt.Sprintf("没有返回加密推理内容，已报告 %d 个推理 Token。", data.reasoning)
		default:
			chk.Detail = "未取得加密推理内容或正数推理用量，不影响核心检查得分。"
		}
		return
	}
	switch res.Status {
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		chk.Pass = true
		chk.Detail = "上游拒绝了非法参数。" + responseDetail(res, err, c.Key)
	case http.StatusOK:
		chk.Detail = "上游接受了非法参数，返回 HTTP 200。请核对参数是否被忽略。"
	default:
		chk.Detail = "非法参数未收到预期拒绝。" + responseDetail(res, err, c.Key)
	}
}

func isReasoningModel(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	if i := strings.LastIndexByte(m, '/'); i >= 0 {
		m = m[i+1:]
	}
	if m == "codex" {
		return true
	}
	for _, prefix := range []string{"gpt-5", "gpt-6", "o1", "o3", "o4", "codex-"} {
		if strings.HasPrefix(m, prefix) {
			return true
		}
	}
	return false
}

func probeTimeout(timeoutSeconds, capSeconds int) int {
	if timeoutSeconds <= 0 || timeoutSeconds > capSeconds {
		return capSeconds
	}
	return timeoutSeconds
}

func isTransientStatus(status int) bool {
	return status == 0 || status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= 500
}

func shouldSkipStrictProbe(status int, body []byte, errText string) bool {
	if isTransientStatus(status) || isRateLimit400(status, body, errText) {
		return true
	}
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusMethodNotAllowed, 470:
		return true
	default:
		return false
	}
}

func isRateLimit400(status int, body []byte, errText string) bool {
	if status != http.StatusBadRequest && status != http.StatusForbidden && status != http.StatusUnprocessableEntity {
		return false
	}
	lower := strings.ToLower(string(body) + " " + errText)
	for _, kw := range []string{
		"rate limit", "rate_limit", "too many requests", "concurrency",
		"concurrent", "quota", "overloaded", "server is busy",
		"限流", "并发", "请求过于频繁", "配额",
	} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

// Inspect only protocol fields. The gateway has already parsed usage for
// accounting, including error attempts. No response IDs or encrypted content
// are copied to the persisted checks.
type wireContent struct {
	Type      string
	Encrypted string `json:"encrypted_content"`
}
type wireResponse struct {
	ID     string
	Object string
	Tier   string `json:"service_tier"`
	Output []wireContent
	Usage  struct {
		Input   *int `json:"input_tokens"`
		Output  *int `json:"output_tokens"`
		Details struct {
			Reasoning int `json:"reasoning_tokens"`
		} `json:"output_tokens_details"`
	}
}
type wireEvidence struct {
	stream, created, completed, incomplete bool
	id, object, tier                       string
	input, output                          *int
	encryptedLen, reasoning                int
}

func inspectResponse(res gateway.ChatRawResult) wireEvidence {
	d := wireEvidence{stream: len(res.SSEData) > 0}
	content := func(item wireContent) {
		if item.Type == "reasoning" {
			d.encryptedLen = max(d.encryptedLen, len(strings.TrimSpace(item.Encrypted)))
		}
	}
	apply := func(r wireResponse) {
		if r.ID != "" {
			d.id = r.ID
		}
		if r.Object != "" {
			d.object = r.Object
		}
		if r.Tier != "" {
			d.tier = r.Tier
		}
		if r.Usage.Input != nil {
			d.input = r.Usage.Input
		}
		if r.Usage.Output != nil {
			d.output = r.Usage.Output
		}
		d.reasoning = max(d.reasoning, r.Usage.Details.Reasoning)
		for _, item := range r.Output {
			content(item)
		}
	}
	if !d.stream {
		var r wireResponse
		if json.Unmarshal(res.Body, &r) == nil {
			apply(r)
		}
		return d
	}
	for _, frame := range res.SSEData {
		var event struct {
			Type     string
			Response wireResponse
			Item     wireContent
		}
		if json.Unmarshal([]byte(frame), &event) != nil {
			continue
		}
		switch event.Type {
		case "response.created":
			d.created = true
		case "response.completed":
			d.completed = true
		case "response.incomplete":
			d.incomplete = true
		}
		content(event.Item)
		apply(event.Response)
	}
	return d
}
func (d wireEvidence) checkWire(chk *Check) {
	var missing []string
	if !d.stream {
		missing = append(missing, "非 SSE 流式响应")
	}
	if !d.created {
		missing = append(missing, "缺少 response.created 事件")
	}
	if !d.completed && !d.incomplete {
		missing = append(missing, "缺少终态事件")
	}
	if !strings.HasPrefix(d.id, "resp_") {
		missing = append(missing, "响应 ID 缺少 resp_ 前缀")
	}
	if d.object != "response" {
		missing = append(missing, "响应对象类型不符")
	}
	if d.input == nil || d.output == nil || *d.input <= 0 || *d.output < 0 {
		missing = append(missing, "未取得有效输入或输出用量")
	}
	if len(missing) > 0 {
		chk.Detail = "Responses 协议特征不完整。" + strings.Join(missing, "，") + "。请核对账号接口。"
		return
	}
	chk.Pass = true
	terminal := "response.completed"
	if d.incomplete {
		terminal = "response.incomplete"
	}
	chk.Detail = fmt.Sprintf("已收到 SSE 创建和结束事件（%s），输入 %d、输出 %d Token。", terminal, *d.input, *d.output)
}
func (d wireEvidence) checkTier(chk *Check, key string) string {
	tier := strings.ToLower(strings.TrimSpace(d.tier))
	switch {
	case validServiceTiers[tier]:
		chk.Pass, chk.Detail = true, "服务档位为 "+tier+"。"
	case tier == "":
		chk.Detail = "没有返回服务档位，不影响核心检查得分。"
	default:
		chk.Detail = "上游返回了非标准服务档位，不影响核心检查得分。"
		return gateway.UpstreamErrorDetail(d.tier, key)
	}
	return tier
}
