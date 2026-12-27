package chanshui

import (
	"strings"

	"transithub/backend/internal/modules/connection_health"
)

// LegacyGroupProtocol marks AI tasks queued by versions before per-task protocol selection.
// It is stored by the migration and is not accepted as an API protocol value.
const LegacyGroupProtocol = "group"

// DetectionOptions mirrors the author's existing non-credential request fields.
// Keep this value comparable so identical AI request IDs cannot change options.
type DetectionOptions struct {
	Protocol     string `json:"protocol,omitempty"`
	IQVisionOnly bool   `json:"iq_vision_only,omitempty"`
	Cache        bool   `json:"cache,omitempty"`
	Conversation bool   `json:"conversation,omitempty"`
	ClaudeDeep   bool   `json:"claude_deep,omitempty"`
	ForceCache   bool   `json:"force_cache,omitempty"`
	Pelican      bool   `json:"pelican,omitempty"`
	Concurrency  int    `json:"concurrency,omitempty"`
	Timeout      int    `json:"timeout,omitempty"`
}

func (o *DetectionOptions) normalize() error {
	o.Protocol = strings.ToLower(strings.TrimSpace(o.Protocol))
	switch o.Protocol {
	case "", "auto", "chat", "anthropic", "openai":
	default:
		return problem(422, "protocol", "接口格式无效，请选择 OpenAI 原生、Anthropic 原生、Chat 或自适应；尚未提交检测")
	}
	if o.Concurrency < 0 || o.Concurrency > 64 {
		return problem(422, "concurrency", "并发应在 0～64，请调整后重试；尚未提交检测")
	}
	if o.Timeout != 0 && (o.Timeout < 10 || o.Timeout > 600) {
		return problem(422, "timeout", "单请求超时应在 10～600 秒，请调整后重试；尚未提交检测")
	}
	return nil
}

func stripRelayTags(m string) string {
	for strings.HasPrefix(m, "[") {
		end := strings.IndexByte(m, ']')
		if end <= 0 || end+1 >= len(m) {
			break
		}
		m = strings.TrimSpace(m[end+1:])
	}
	return m
}

func defaultAuthorProtocol(model string) (protocol string, knownNative bool) {
	// Mirror integrity.StripModelPrefixes in the standalone detector. Tags can
	// precede the provider path, the model name, or both.
	m := stripRelayTags(strings.ToLower(strings.TrimSpace(model)))
	if i := strings.LastIndexByte(m, '/'); i >= 0 {
		m = stripRelayTags(strings.TrimSpace(m[i+1:]))
	}
	switch {
	case strings.HasPrefix(m, "claude-"):
		return "anthropic", true
	case strings.HasPrefix(m, "gpt-"), strings.HasPrefix(m, "o1"), strings.HasPrefix(m, "o3"), strings.HasPrefix(m, "o4"), strings.HasPrefix(m, "codex-"), m == "codex":
		return "openai", true
	case strings.HasPrefix(m, "gemini-"), strings.HasPrefix(m, "deepseek-"), strings.HasPrefix(m, "grok-"), strings.HasPrefix(m, "glm-"), strings.HasPrefix(m, "kimi"), strings.HasPrefix(m, "moonshot-"), strings.HasPrefix(m, "moonshot."):
		return "chat", false
	default:
		return "anthropic", false
	}
}

func (o DetectionOptions) protocolFor(model string, audit connection_health.AuditContext) string {
	if o.Protocol != "" {
		return o.Protocol
	}
	if protocol, knownNative := defaultAuthorProtocol(model); knownNative {
		return protocol
	}
	return audit.Protocol
}

func detectionCredential(audit connection_health.AuditContext, model string) (Credential, error) {
	protocol := audit.Protocol
	// Adaptive mode can start with Messages for Claude and custom model names.
	// Check the actual initial protocol before using the account credential.
	if initial, _ := defaultAuthorProtocol(model); protocol == "auto" && initial == "anthropic" {
		audit.Protocol = "anthropic"
	}
	cred, err := checkedCredential(audit)
	cred.Protocol = protocol
	return cred, err
}
