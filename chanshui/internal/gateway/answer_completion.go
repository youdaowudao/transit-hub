package gateway

import (
	"fmt"
	"slices"
	"strings"
)

// HubV14AnswerBudget is the shared limit for knowledge answers and auxiliary
// conversation turns; ordinary questions retain their configured limit.
const HubV14AnswerBudget = 8192

// IncompleteAnswerError interprets the end state only for callers requiring
// a complete answer, not deliberately short measurement/status-only requests.
func IncompleteAnswerError(m Metrics, actualBudget int) error {
	stop := strings.ToLower(strings.TrimSpace(m.StopReason))
	reason := ""
	terminal := false
	switch {
	case stop == "refusal" || m.RefusalCategory != "" || slices.Contains(m.Blocks, "refusal"):
		reason, terminal = "模型拒绝生成回答", true
	case stop == "content_filter" || m.incompleteReason == "content_filter":
		reason, terminal = "上游因内容过滤结束回答", true
	case stop == "max_tokens" || stop == "length":
		reason = "上游输出被长度预算截断，未取得完整回答"
	case stop == "incomplete":
		detail := m.incompleteReason
		if detail == "" {
			detail = "未提供"
		}
		reason = "上游标记回答未完成（原因：" + detail + "）"
	}
	if reason == "" {
		return nil
	}
	err := answerDeliveryDetail(m, actualBudget, reason)
	if terminal {
		return NoAutomaticRetry(err)
	}
	return err
}

func answerDeliveryDetail(m Metrics, actualBudget int, reason string) error {
	stop := strings.TrimSpace(m.StopReason)
	if stop == "" {
		stop = "未提供"
	}
	output, thinking := "未提供", "未提供"
	if m.OutputReported {
		output = fmt.Sprintf("%d", m.OutputTokens)
	}
	if m.CacheUsage != nil && m.CacheUsage.Thinking.State == CacheCountValid {
		thinking = fmt.Sprintf("%d", m.CacheUsage.Thinking.Value)
	}
	return fmt.Errorf("%s；结束标记：%s，本步骤实际允许输出%d Token，上游报告输出%s、思考%s；未判分，请查看响应记录", reason, stop, actualBudget, output, thinking)
}

// RequiredAnswerError validates delivery, not correctness or model identity.
func RequiredAnswerError(m Metrics, actualBudget int) error {
	if err := IncompleteAnswerError(m, actualBudget); err != nil {
		return err
	}
	if strings.TrimSpace(m.Answer) == "" {
		return answerDeliveryDetail(m, actualBudget, "上游返回空正文，本次未取得完整回答")
	}
	return nil
}
