package api

import "testing"

func TestV13DeepScoringOnlyExcludesExplicitlyUnobservableChecks(t *testing.T) {
	const model = "claude-opus-5-5"
	passed := map[string]any{"name": "structured_output", "status": 200, "pass": true}
	noObservation := map[string]any{"name": "hi_usage", "status": 200, "skipped": true, "not_observable": true}
	bindingNotSent := map[string]any{"name": "thinking_binding", "skipped": true, "detail": "没有可用签名，跳过绑定校验"}
	value := map[string]any{"checks": []any{passed, noObservation, bindingNotSent}}
	if p := checkedPart("deep", "", value, "checks", false); !p.Known || p.Points != 1 || p.MaxPoints != 1 || HubSpecialUnknown("claude_deep", value, model) {
		t.Fatalf("unobservable check entered the deep denominator: %+v", p)
	}
	if p := checkedPart("kimi_kvv", "", value, "checks", true); p.Known {
		t.Fatalf("deep-only marker affected another part: %+v", p)
	}
	value["checks"] = []any{passed, noObservation, map[string]any{"status": 503, "skipped": true, "not_observable": true, "detail": "请求读回失败"}}
	if p := checkedPart("deep", "", value, "checks", false); p.Known || !HubSpecialUnknown("claude_deep", value, model) {
		t.Fatalf("true request failure lost its retest qualification: %+v", p)
	}
	value["checks"] = []any{passed, noObservation, map[string]any{"status": 200, "pass": false, "not_observable": true}}
	if p := checkedPart("deep", "", value, "checks", false); !p.Known || p.Points != 1 || p.MaxPoints != 2 {
		t.Fatalf("valid failure was excluded without skipped status: %+v", p)
	}
	value["checks"] = []any{passed, map[string]any{"status": 200, "skipped": true, "detail": "没有该型号的官方参考值"}}
	if p := checkedPart("deep", "", value, "checks", false); p.Known {
		t.Fatalf("legacy skip text was treated as the V13 marker: %+v", p)
	}
}
