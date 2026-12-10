package api

import "testing"

func TestV14ApplicableChecksIncludeFailuresAndExcludeReferences(t *testing.T) {
	checks := []any{
		map[string]any{"status": 200, "pass": true},
		map[string]any{"status": 400, "pass": false},
		map[string]any{"status": 404, "pass": false, "skipped": true},
		map[string]any{"status": 503, "pass": false},
		map[string]any{"status": 401, "pass": true}, // authentication is not a tested pass
		map[string]any{"status": 0, "skipped": true, "detail": "没有可用签名"},
		map[string]any{"status": 0, "skipped": true, "not_applicable": true},
		map[string]any{"status": 200, "not_observable": true, "skipped": true},
		map[string]any{"status": 200, "soft": true, "pass": true},
	}
	evidence := map[string]any{"checks": checks}
	part := v14CheckedPart("deep", "", evidence, "checks")
	if !part.Applicable || part.Known || part.Points != 1 || part.MaxPoints != 6 || !HubSpecialUnknownForVersion("claude_deep", evidence, "claude-sonnet-5-5", HubScoringVersionV14) {
		t.Fatalf("incorrect independent scoring: %+v", part)
	}
	refs := map[string]any{"checks": checks[6:]}
	part = v14CheckedPart("deep", "", refs, "checks")
	if part.Applicable || HubSpecialUnknownForVersion("claude_deep", refs, "claude-sonnet-5-5", HubScoringVersionV14) {
		t.Fatalf("all explicitly excluded checks became missing evidence: %+v", part)
	}
	part = v14CheckedPart("deep", "", nil, "checks")
	if !part.Applicable || part.Known || part.Points != 0 || part.MaxPoints != 1 {
		t.Fatalf("missing group lost its original applicable weight: %+v", part)
	}
}

func TestV14DeepSeekLocalFingerprintEvidenceIsNotHTTPFailure(t *testing.T) {
	for _, tc := range []struct {
		name   string
		check  map[string]any
		points int
		known  bool
	}{
		{"valid negative", map[string]any{"name": "system_fingerprint", "status": 0, "pass": false}, 0, true},
		{"valid positive", map[string]any{"name": "system_fingerprint", "pass": true}, 1, true},
		{"missing evidence", map[string]any{"name": "system_fingerprint", "skipped": true}, 0, false},
		{"network failure", map[string]any{"name": "separate_http_check", "status": 0, "pass": false}, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			part := v14CheckedPart("deepseek_official", "", map[string]any{"checks": []any{tc.check}}, "checks")
			if !part.Applicable || part.MaxPoints != 1 || part.Points != tc.points || part.Known != tc.known {
				t.Fatalf("invalid local/network distinction: %+v", part)
			}
		})
	}
}

func TestV14ForceCacheIndependentPartialPoints(t *testing.T) {
	for _, tc := range []struct {
		evidence map[string]any
		points   int
		known    bool
	}{
		{map[string]any{"forced": false, "tier_5m": true}, 2, false},
		{map[string]any{"tier_1h": true}, 1, false},
		{map[string]any{"forced": true, "tier_5m": true}, 0, true},
		{map[string]any{"forced": false, "tier_5m": true, "tier_1h": false}, 2, true},
	} {
		points, max, known := forceCachePointsV14(tc.evidence)
		if points != tc.points || max != 3 || known != tc.known {
			t.Fatalf("force cache %v => %d/%d complete=%v", tc.evidence, points, max, known)
		}
	}
}
