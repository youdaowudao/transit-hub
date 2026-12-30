package chanshui

import "strings"

// Keep these three functions in sync with chanshui/internal/api/handlers.go.
// The author and Hub are separate Go modules. Hub also queues batches and
// serves its own report associations before any request reaches the author.
// Copyright (c) 2026 Chanshui contributors. See chanshui/LICENSE.
func isOpaqueKeyBody(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

// looksLikeAPIKey detects API keys or auth headers accidentally pasted into the
// model field so they are rejected before reaching the public history list and
// redacted defensively if already present in legacy rows.
func looksLikeAPIKey(model string) bool {
	raw := strings.TrimSpace(model)
	if raw == "" {
		return false
	}
	lower := strings.ToLower(raw)
	if strings.HasPrefix(lower, "bearer ") || strings.HasPrefix(lower, "authorization:") || strings.HasPrefix(lower, "x-api-key:") {
		return true
	}
	if strings.ContainsAny(raw, " \t\r\n/") {
		return false
	}
	switch {
	case strings.HasPrefix(lower, "sk-") && len(raw) >= 24 && isOpaqueKeyBody(raw[3:]):
		return true
	case strings.HasPrefix(raw, "AIza") && len(raw) >= 30 && isOpaqueKeyBody(raw[4:]):
		return true
	case strings.HasPrefix(raw, "gsk_") && len(raw) >= 24 && isOpaqueKeyBody(raw[4:]):
		return true
	case strings.HasPrefix(lower, "xai-") && len(raw) >= 24 && isOpaqueKeyBody(raw[4:]):
		return true
	case strings.HasPrefix(raw, "cr_") && len(raw) >= 24 && isOpaqueKeyBody(raw[3:]):
		return true
	case strings.HasPrefix(raw, "csk-") && len(raw) >= 24 && isOpaqueKeyBody(raw[4:]):
		return true
	case strings.HasPrefix(lower, "nvapi-") && len(raw) >= 24 && isOpaqueKeyBody(raw[6:]):
		return true
	case strings.HasPrefix(raw, "hf_") && len(raw) >= 24 && isOpaqueKeyBody(raw[3:]):
		return true
	case (strings.HasPrefix(raw, "ghp_") || strings.HasPrefix(raw, "github_pat_")) && len(raw) >= 24 && isOpaqueKeyBody(raw):
		return true
	}
	return false
}

func sanitizePublicModel(model string) string {
	if looksLikeAPIKey(model) {
		return "[redacted-api-key]"
	}
	return model
}

func sanitizeReportModels(reports []Report) {
	for i := range reports {
		reports[i].Model = sanitizePublicModel(reports[i].Model)
	}
}
