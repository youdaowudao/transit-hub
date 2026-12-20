package modelcatalog

import (
	"encoding/json"
	"slices"
	"strings"
	"unicode"
)

const (
	Available   = "available"
	Unavailable = "unavailable"
)

func ValidText(value string) bool {
	return value != "" && strings.TrimSpace(value) == value && !strings.ContainsFunc(value, unicode.IsControl)
}

func ValidCategory(value string) bool {
	return ValidText(value) && !strings.Contains(value, ",")
}

func NormalizeCategories(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	for _, value := range values {
		if !ValidCategory(value) {
			return nil
		}
	}
	names := slices.Clone(values)
	slices.Sort(names)
	return slices.Compact(names)
}

func NormalizeAvailability(value string) string {
	if value == Available || value == Unavailable {
		return value
	}
	return ""
}

func DecodeCategories(raw json.RawMessage) []string {
	var values []string
	if json.Unmarshal(raw, &values) != nil {
		return nil
	}
	return NormalizeCategories(values)
}

func DecodeAvailability(raw json.RawMessage) string {
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return ""
	}
	return NormalizeAvailability(value)
}

func MappedModel(mapping map[string]string, key string) string {
	if value, ok := mapping[key]; ok {
		return value
	}
	best := ""
	value := key
	for pattern, mapped := range mapping {
		if strings.HasSuffix(pattern, "*") && strings.HasPrefix(key, strings.TrimSuffix(pattern, "*")) && (len(pattern) > len(best) || len(pattern) == len(best) && pattern < best) {
			best = pattern
			value = mapped
		}
	}
	return value
}
