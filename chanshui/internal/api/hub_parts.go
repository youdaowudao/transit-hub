package api

// HubItemParts is the shared item -> verdict -> total dependency map.
func HubItemParts(kind string) []string {
	switch kind {
	case "fingerprint_numeric":
		return []string{"fingerprint"}
	case "thinking":
		return []string{"thinking", "strictness"}
	case "claude_deep":
		return []string{"claude_deep", "deep"}
	case "cache_force":
		return []string{"cache_force", "force_cache", "forcecache"}
	case "knowledge", "fingerprint_behavior", "token_inflation", "astra_video":
		return nil
	default:
		return []string{kind}
	}
}
