package gateway

import (
	"encoding/json"
	"math"
)

// CacheCountLimit keeps verified evidence exact in both Go and browser JSON.
const CacheCountLimit = min(math.MaxInt, 1<<53-1)

type CacheCountState uint8

const (
	CacheCountMissing CacheCountState = iota
	CacheCountInvalid
	CacheCountValid
)

type CacheCount struct {
	Value int
	State CacheCountState
}

// CacheUsage is per-attempt evidence for Hub cache checks. Input includes
// cache for compatible protocols and excludes it for Messages.
type CacheUsage struct {
	Read, Write, Input, Output, Thinking CacheCount
}

func AddCacheCounts(left, right int) (int, bool) {
	if left < 0 || right < 0 || right > CacheCountLimit || left > CacheCountLimit-right {
		return 0, false
	}
	return left + right, true
}

func cacheCount(raw json.RawMessage) CacheCount {
	if raw == nil {
		return CacheCount{}
	}
	var n *int
	if err := json.Unmarshal(raw, &n); err != nil || n == nil || *n < 0 || *n > CacheCountLimit {
		return CacheCount{State: CacheCountInvalid}
	}
	return CacheCount{Value: *n, State: CacheCountValid}
}

func firstCacheCount(fields ...json.RawMessage) CacheCount {
	for _, raw := range fields {
		if raw != nil {
			return cacheCount(raw)
		}
	}
	return CacheCount{}
}

func cacheCreationCount(aggregate CacheCount, raw json.RawMessage) CacheCount {
	if raw == nil {
		return aggregate
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return CacheCount{State: CacheCountInvalid}
	}
	five, hour := writeCounts(fields)
	if aggregate.State == CacheCountInvalid || five.State == CacheCountInvalid || hour.State == CacheCountInvalid {
		return CacheCount{State: CacheCountInvalid}
	}
	if five.State == CacheCountMissing && hour.State == CacheCountMissing {
		return aggregate
	}
	sum, ok := AddCacheCounts(five.Value, hour.Value)
	if !ok {
		return CacheCount{State: CacheCountInvalid}
	}
	return CacheCount{Value: max(aggregate.Value, sum), State: CacheCountValid}
}

func compatibleCacheUsage(usage, inputDetails, promptDetails map[string]json.RawMessage) CacheUsage {
	read := firstCacheCount(inputDetails["cached_tokens"], promptDetails["cached_tokens"],
		usage["cache_read_input_tokens"], usage["cache_read_tokens"], usage["cached_tokens"], usage["prompt_cache_hit_tokens"])
	write := compatibleNestedWrite(inputDetails, promptDetails)
	if write.State == CacheCountMissing {
		for _, key := range [...]string{"cache_write_tokens", "cache_creation_input_tokens", "cache_write_input_tokens", "cache_creation_tokens"} {
			next := cacheCount(usage[key])
			if next.State == CacheCountValid && next.Value > 0 {
				write = next
				break
			}
			if write.State == CacheCountMissing {
				write = next
			}
		}
		write = cacheCreationCount(write, usage["cache_creation"])
		if write.State == CacheCountMissing {
			write = cacheCount(usage["prompt_cache_miss_tokens"])
		}
	}
	return CacheUsage{Read: read, Write: write, Input: firstCacheCount(usage["prompt_tokens"], usage["input_tokens"]), Output: firstCacheCount(usage["completion_tokens"], usage["output_tokens"]), Thinking: thinkingCount(usage)}
}

func compatibleNestedWrite(inputDetails, promptDetails map[string]json.RawMessage) CacheCount {
	return firstCacheCount(inputDetails["cache_write_tokens"], promptDetails["cache_write_tokens"],
		inputDetails["cache_creation_tokens"], promptDetails["cache_creation_tokens"],
		inputDetails["cached_creation_tokens"], promptDetails["cached_creation_tokens"])
}

func thinkingCount(usage map[string]json.RawMessage) CacheCount {
	var thinking CacheCount
	for _, key := range [...]string{"", "output_tokens_details", "completion_tokens_details"} {
		details := usage
		if key != "" {
			if usage[key] == nil {
				continue
			}
			details = nil
			json.Unmarshal(usage[key], &details)
		}
		for _, name := range [...]string{"thinking_tokens", "reasoning_tokens", "thoughtsTokenCount", "thoughts_token_count"} {
			count := cacheCount(details[name])
			if count.State == CacheCountInvalid {
				return count
			}
			if count.State == CacheCountValid && (thinking.State == CacheCountMissing || count.Value > thinking.Value) {
				thinking = count
			}
		}
	}
	return thinking
}

func messagesUsage(usage map[string]json.RawMessage, m *Metrics, delta bool) {
	applyMessagesUsage(usage, m, delta, false)
}

func applyMessagesUsage(usage map[string]json.RawMessage, m *Metrics, delta, keepValid bool) {
	if len(usage) == 0 {
		return
	}
	next := CacheUsage{
		Read:  cacheCount(usage["cache_read_input_tokens"]),
		Write: cacheCreationCount(cacheCount(usage["cache_creation_input_tokens"]), usage["cache_creation"]),
		Input: cacheCount(usage["input_tokens"]), Output: cacheCount(usage["output_tokens"]),
		Thinking: thinkingCount(usage),
	}
	m.applyUsage(usage, next, usage["cache_creation"], false, delta, keepValid)
}

func (m *Metrics) applyUsage(raw map[string]json.RawMessage, next CacheUsage, split json.RawMessage, inclusive, messageDelta, keepValid bool) {
	markUsageValidity(m, raw)
	m.reportedThinkingOrTotal = m.reportedThinkingOrTotal || next.Thinking.Value > 0
	if m.CacheUsage == nil {
		m.CacheUsage = &CacheUsage{}
	}
	usage := m.CacheUsage
	previousFive, previousHour := m.cacheWriteFive, m.cacheWriteHour
	placeholder := messageDelta && usage.Read.State == CacheCountValid && usage.Read.Value > 0 &&
		next.Read.State == CacheCountValid && next.Read.Value == 0
	if !placeholder && next.Write.State == CacheCountValid {
		five, hour := cacheWriteTiers(split)
		aggregate := raw["cache_creation_input_tokens"] != nil
		if inclusive {
			aggregate = raw["cache_write_tokens"] != nil || raw["cache_creation_input_tokens"] != nil ||
				raw["cache_write_input_tokens"] != nil || raw["cache_creation_tokens"] != nil
		}
		if aggregate || five.State == CacheCountMissing && hour.State == CacheCountMissing {
			// A fresh aggregate supersedes the old tier breakdown.
			m.cacheWriteFive, m.cacheWriteHour = CacheCount{}, CacheCount{}
		}
		if five.State != CacheCountMissing || hour.State != CacheCountMissing {
			if five.State != CacheCountMissing {
				m.cacheWriteFive = five
			}
			if hour.State != CacheCountMissing {
				m.cacheWriteHour = hour
			}
			sum, ok := AddCacheCounts(m.cacheWriteFive.Value, m.cacheWriteHour.Value)
			if !ok {
				next.Write = CacheCount{State: CacheCountInvalid}
			} else {
				next.Write.Value = max(next.Write.Value, sum)
			}
		}
	}
	if next.Write.State == CacheCountInvalid || next.Thinking.State == CacheCountInvalid {
		m.UsageInvalid = true
	}
	if keepValid {
		if usage.Write.State == CacheCountValid && next.Write.State == CacheCountInvalid {
			m.cacheWriteFive, m.cacheWriteHour = previousFive, previousHour
		}
		next.Read = keepValidCount(usage.Read, next.Read)
		next.Write = keepValidCount(usage.Write, next.Write)
		next.Input = keepValidCount(usage.Input, next.Input)
		next.Output = keepValidCount(usage.Output, next.Output)
		next.Thinking = keepValidCount(usage.Thinking, next.Thinking)
	}
	usage.merge(next, placeholder)
	m.projectUsage(inclusive)
}

func cacheWriteTiers(split json.RawMessage) (CacheCount, CacheCount) {
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(split, &fields)
	return writeCounts(fields)
}

func writeCounts(fields map[string]json.RawMessage) (CacheCount, CacheCount) {
	return firstCacheCount(fields["ephemeral_5m_input_tokens"], fields["ttl_30m_tokens"]),
		firstCacheCount(fields["ephemeral_1h_input_tokens"], fields["ttl_12h_tokens"])
}

func (m *Metrics) projectUsage(inclusive bool) {
	// Both verification and token accounting project the same observations.
	usage := m.CacheUsage
	m.UsagePresent = usage.Input.State == CacheCountValid
	m.OutputReported = usage.Output.State == CacheCountValid
	m.CacheReadReported = usage.Read.State == CacheCountValid
	m.CacheWriteReported = usage.Write.State == CacheCountValid
	m.CacheRead = usage.Read.Value
	m.CacheCreation1h = min(usage.Write.Value, m.cacheWriteHour.Value)
	m.CacheCreation5m = usage.Write.Value - m.CacheCreation1h
	m.OutputTokens = usage.Output.Value
	m.ThinkingTokens = usage.Thinking.Value
	m.InputTokens = usage.Input.Value
	if inclusive && m.UsagePresent {
		if cache, valid := usage.inclusiveCacheCounts(); valid {
			m.InputTokens -= cache
		} else {
			m.CacheRead, m.CacheCreation5m, m.CacheCreation1h = 0, 0, 0
			m.CacheReadReported, m.CacheWriteReported = false, false
		}
	}
}

// An invalid observation still flags the response, but cannot erase a count
// already read from the same failed request. A valid zero remains authoritative.
func keepValidCount(previous, next CacheCount) CacheCount {
	if previous.State == CacheCountValid && next.State == CacheCountInvalid {
		return CacheCount{}
	}
	return next
}

// The raw fields stay available while subsequent usage frames are merged.
func (usage *CacheUsage) inclusiveCacheCounts() (int, bool) {
	cache, ok := AddCacheCounts(usage.Read.Value, usage.Write.Value)
	return cache, ok && cache <= usage.Input.Value
}

func (usage *CacheUsage) merge(next CacheUsage, placeholder bool) {
	if next.Output.State != CacheCountMissing {
		usage.Output = next.Output
	}
	if next.Thinking.State != CacheCountMissing {
		usage.Thinking = next.Thinking
	}

	if next.Read.State != CacheCountMissing && !placeholder {
		usage.Read = next.Read
	}
	if next.Write.State != CacheCountMissing && (!placeholder || next.Write.State == CacheCountInvalid) {
		usage.Write = next.Write
	}
	if next.Input.State != CacheCountMissing {
		usage.Input = next.Input
	}
}
