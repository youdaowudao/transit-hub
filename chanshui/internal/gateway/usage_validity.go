package gateway

import "encoding/json"

// markUsageValidity retains malformed-field evidence across streaming deltas.
// Missing fields remain missing; an explicit zero is a valid observation.
func markUsageValidity(m *Metrics, u map[string]json.RawMessage) {
	for _, key := range []string{"input_tokens", "prompt_tokens", "output_tokens", "completion_tokens", "thinking_tokens", "total_tokens", "cache_read_input_tokens", "cache_read_tokens", "cached_tokens", "prompt_cache_hit_tokens", "cache_write_tokens", "cache_creation_input_tokens", "cache_write_input_tokens", "cache_creation_tokens", "prompt_cache_miss_tokens"} {
		count := cacheCount(u[key])
		if count.State == CacheCountInvalid {
			m.UsageInvalid = true
		}
		if key == "total_tokens" && count.Value > 0 {
			m.reportedThinkingOrTotal = true
		}
	}
	for _, key := range []string{"input_tokens_details", "prompt_tokens_details", "output_tokens_details", "completion_tokens_details", "cache_creation"} {
		raw := u[key]
		if raw == nil {
			continue
		}
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) != nil || fields == nil {
			m.UsageInvalid = true
			continue
		}
		for _, key := range []string{"cached_tokens", "cache_write_tokens", "cache_creation_tokens", "cached_creation_tokens", "thinking_tokens", "reasoning_tokens", "ephemeral_5m_input_tokens", "ephemeral_1h_input_tokens"} {
			if cacheCount(fields[key]).State == CacheCountInvalid {
				m.UsageInvalid = true
			}
		}
	}
}

// hasReportedUsage recognizes partial and explicit zero counts independently
// of the stricter checks for complete accounting.
func (m *Metrics) hasReportedUsage(raw map[string]json.RawMessage) bool {
	return m.UsagePresent || m.OutputReported || m.CacheReadReported || m.CacheWriteReported ||
		m.CacheUsage != nil && m.CacheUsage.Thinking.State == CacheCountValid ||
		cacheCount(raw["total_tokens"]).State == CacheCountValid
}
