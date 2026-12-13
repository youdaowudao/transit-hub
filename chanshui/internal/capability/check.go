package capability

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/kiss-kedaya/chanshui/internal/gateway"
)

type Result struct {
	Status   string `json:"status"`
	Pass     *bool  `json:"pass"`
	Reason   string `json:"reason"`
	Protocol string `json:"protocol"`
	Evidence any    `json:"evidence,omitempty"`
	Attempts int    `json:"attempts"`
}

func Tools(ctx context.Context, c gateway.Client, model string, timeout int) (Result, error) {
	return ToolsWithTemplate(ctx, c, model, timeout, "", 17, 25)
}

func ToolsWithTemplate(ctx context.Context, c gateway.Client, model string, timeout int, template string, lhs, rhs int) (Result, error) {
	var nonceBytes [8]byte
	if _, e := rand.Read(nonceBytes[:]); e != nil {
		return Result{}, e
	}
	nonce := hex.EncodeToString(nonceBytes[:])
	toolName := "audit_echo"
	if c.UseV15ProbeRules {
		var extra [5]byte
		if _, err := rand.Read(extra[:]); err != nil {
			return Result{}, err
		}
		prefixes := [...]string{"check_val", "verify_op", "lookup_ref", "compute_val"}
		toolName = fmt.Sprintf("%s_%x", prefixes[int(extra[0])%len(prefixes)], extra[3:])
		if template == "" {
			lhs, rhs = 11+int(extra[1])%39, 11+int(extra[2])%39
		}
	}
	r := Result{Status: "fail", Protocol: c.ProtocolFor(model)}
	schema := map[string]any{"type": "object", "properties": map[string]any{"nonce": map[string]string{"type": "string"}, "sum": map[string]string{"type": "integer"}}, "required": []string{"nonce", "sum"}, "additionalProperties": false}
	if template == "" {
		template = "Call {{tool_name}} exactly once with nonce {{nonce}} and sum equal to {{lhs}}+{{rhs}}. Do not print the arguments as prose. After the tool result arrives, reply only with the exact confirmation token from its result."
	}
	q := gateway.CallRequest{
		Model: model, MaxTokens: 512, TimeoutSeconds: timeout, ForceTool: toolName,
		Tools:  []gateway.ToolDefinition{{Name: toolName, Description: "Return diagnostic values without side effects.", Parameters: schema}},
		Prompt: strings.NewReplacer("{{tool_name}}", toolName, "{{nonce}}", nonce, "{{lhs}}", fmt.Sprint(lhs), "{{rhs}}", fmt.Sprint(rhs)).Replace(template),
	}
	m, e := c.CallMessages(ctx, q)
	r.Attempts = m.Attempts
	if e != nil {
		return r, e
	}
	if m.Err != "" {
		return r, fmt.Errorf("%s", m.Err)
	}
	pass := false
	for _, call := range m.ToolCalls {
		var args struct {
			Nonce string
			Sum   int
		}
		if len(m.ToolCalls) == 1 && call.Name == toolName && call.ID != "" && decodeToolArgs(call.Arguments, &args) == nil && args.Nonce == nonce && args.Sum == lhs+rhs {
			pass = true
		}
	}
	r.Pass = &pass
	r.Evidence = m.ToolCalls
	r.Reason = "未收到名称、参数均正确的结构化工具调用；普通文本不算工具调用。"
	if pass {
		confirmation := make([]byte, 13)
		if _, err := rand.Read(confirmation); err != nil {
			return r, err
		}
		prefix := "tool-confirm"
		if c.UseV15ProbeRules {
			prefixes := [...]string{"ack", "ref", "tok", "res", "val", "ok"}
			prefix = prefixes[int(confirmation[0])%len(prefixes)]
		}
		token := prefix + "-" + hex.EncodeToString(confirmation[1:])
		c.PinProtocol(m.Protocol)
		q.ForceTool = ""
		q.ToolReply = &gateway.ToolReply{Call: m.ToolCalls[0], Output: token}
		if gateway.UsesHubV14RetryPolicy(ctx) {
			q.Validate = func(m gateway.Metrics) error { return gateway.RequiredAnswerError(m, q.MaxTokens) }
		}
		follow, err := c.CallMessages(ctx, q)
		r.Attempts += follow.Attempts
		v13 := gateway.UsesLogicalRetryPolicy(ctx)
		answer := strings.TrimSpace(follow.Answer)
		if err == nil && follow.Err != "" {
			err = fmt.Errorf("%s", follow.Err)
		}
		if v13 && err == nil && follow.Status == http.StatusOK {
			switch {
			case follow.StopReason == "refusal" || follow.RefusalCategory != "" || slices.Contains(follow.Blocks, "refusal"):
				err = errors.New("模型拒绝生成确认符")
			case follow.StopReason == "max_tokens" || follow.StopReason == "length":
				err = errors.New("确认符回答达到输出上限")
			case answer == "":
				err = errors.New("上游没有返回确认符正文")
			}
		}
		if err != nil {
			if v13 {
				r.Pass = nil
				r.Status = "unknown"
				err = fmt.Errorf("工具结果回传失败：%w", err)
				r.Reason = fmt.Sprintf("%s。首轮工具调用已保留，请核查上游接口后补测此项。", err)
			}
			return r, err
		}
		roundtrip := answer == token && len(follow.ToolCalls) == 0
		r.Pass = &roundtrip
		r.Evidence = map[string]any{"calls": m.ToolCalls, "roundtrip": roundtrip, "confirmation_received": follow.Answer}
		if roundtrip {
			r.Status = "pass"
			r.Reason = "工具名称、随机参数、调用ID与结果回传均验证通过。"
		} else {
			r.Status = "fail"
			r.Reason = "工具调用格式正确，但对应结果回传未完成，不能算完整通过。"
		}
	}
	return r, nil
}
func Web(ctx context.Context, c gateway.Client, model string, timeout int) (Result, error) {
	return WebWithPrompt(ctx, c, model, timeout, "")
}
func WebWithPrompt(ctx context.Context, c gateway.Client, model string, timeout int, prompt string) (Result, error) {
	r := Result{Status: "unknown", Protocol: c.ProtocolFor(model)}
	if r.Protocol == "chat" {
		r.Reason = "Chat Completions没有统一的服务端联网工具协议；不根据模型自述判断联网。"
		return r, nil
	}
	q := gateway.CallRequest{Model: model, Prompt: fmt.Sprintf("Use web search once to find the current latest release on github.com/golang/go/releases as of %s. Include the release tag and cite the source. Do not answer from memory.", time.Now().UTC().Format("2006-01-02")), WebSearch: true, MaxTokens: 1024, TimeoutSeconds: timeout}
	if prompt != "" {
		q.Prompt = prompt
	}
	m, e := c.CallMessages(ctx, q)
	r.Attempts = m.Attempts
	if e != nil {
		return r, e
	}
	if m.Err != "" {
		return r, fmt.Errorf("%s", m.Err)
	}
	r.Evidence = map[string]any{"search_completed": m.WebSearchCompleted, "sources": m.SearchURLs}
	if m.WebSearchCompleted && len(m.SearchURLs) > 0 {
		pass := true
		r.Pass = &pass
		r.Status = "pass"
		r.Reason = "响应包含已执行搜索工具和来源证据；不是仅凭模型声称能联网。"
	} else {
		r.Reason = "未收到完整搜索工具与来源证据，联网能力未经验证。"
	}
	return r, nil
}

func decodeToolArgs(raw json.RawMessage, out any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if e := d.Decode(out); e != nil {
		return e
	}
	if d.Decode(new(any)) != io.EOF {
		return fmt.Errorf("extra tool data")
	}
	return nil
}
