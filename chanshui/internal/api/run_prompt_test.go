package api

import "testing"

func TestIQSystemPromptAllowsToolFreeDecodingAndPreservesAnswerFormat(t *testing.T) {
	const expected = "禁止使用任何工具。如题面包含简单编码（URL、十六进制 ASCII 或 Base64），请直接心算解码理解后再作答；可简要写出解码与推导，回答最后单独一行：最终答案: <短结论>。"
	if IQSystemPrompt != expected {
		t.Errorf("system prompt = %q; want %q", IQSystemPrompt, expected)
	}
}
