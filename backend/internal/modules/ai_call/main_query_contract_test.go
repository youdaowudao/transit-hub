package ai_call

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// The fixture lists only JSON field names and types from the pinned source
// DTOs, including embeds. It contains no upstream records. Updating source
// contracts makes new fields fail here until classified in the projection.
func TestAIMainSourceDTOContract(t *testing.T) {
	raw, err := os.ReadFile("testdata/sub2api_main_dto_fields.json")
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Contracts map[string]map[string]string `json:"contracts"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	projectors := map[string]mainProjection{
		"user": func(v any) mainObject { return mainUser(v, true) }, "key": mainKey, "group": mainGroup, "account": mainAccount, "usage": mainUsageDetail, "error": mainErrorDetail, "errorRecord": mainErrorRecord, "subscription": mainSubscription, "video": mainVideoTask, "groupPricing": mainPricing, "channelPricing": mainPricing, "channel": mainChannel, "observation": mainRequestObservation,
		"memory": func(v any) mainObject {
			return mainGet(mainRequestObservation(mainObject{"memory_budget": v}), "memory_budget").(mainObject)
		},
		"attempt": mainUpstreamAttempt, "asyncTask": mainAsyncTask, "systemLog": mainSystemLog,
	}
	interval := func(v any) mainObject {
		return mainGet(mainPricing(mainObject{"intervals": []any{v}}), "intervals").([]any)[0].(mainObject)
	}
	projectors["groupPricingInterval"], projectors["channelPricingInterval"] = interval, interval
	for name, fields := range manifest.Contracts {
		t.Run(name, func(t *testing.T) {
			project := projectors[name]
			if project == nil {
				t.Fatal("missing DTO projection")
			}
			input := mainObject{}
			for field, shape := range fields {
				switch shape {
				case "array":
					input[field] = []any{}
				case "object":
					input[field] = mainObject{}
				case "number":
					input[field] = json.Number("1")
				case "bool":
					input[field] = false
				case "string":
					input[field] = "ordinary business value"
				default:
					t.Fatal("unclassified synthetic type")
				}
			}
			for _, field := range []string{"request_id", "client_request_id", "gateway_request_id", "upstream_request_id", "task_id", "upstream_task_id", "observed_request_id", "session_id"} {
				if _, ok := input[field]; ok {
					input[field] = "fixture-identifier"
				}
			}
			for _, field := range []string{"ip_address", "client_ip", "single_client_ip", "last_used_ip"} {
				if _, ok := input[field]; ok {
					input[field] = "192.0.2.17"
				}
			}
			for _, field := range []string{"request_path", "inbound_endpoint", "upstream_endpoint"} {
				if _, ok := input[field]; ok {
					input[field] = "/v1/responses"
				}
			}
			if name == "key" {
				input["assistant_app"] = "codex"
			}
			if name == "user" {
				input["enterprise_daily"] = mainObject{"daily_limit": 1, "daily_used": 1, "held": 0}
				input["enterprise_group_access"] = mainObject{"restricted": true, "member_groups": []any{1}}
			}
			if name == "attempt" {
				input["kind"] = "retry"
				input["stream_output"] = mainObject{"data_index": json.Number("5"), "first_event": "synthetic-private-event", "written": mainObject{"text": true}}
				observed := mainGet(project(input), "stream_output")
				if mainGet(observed, "data_index") == nil || mainGet(mainGet(observed, "written"), "text") != true || mainGet(observed, "first_event") != nil {
					t.Fatal("stream diagnostics must expose counters and flags alone")
				}
			}
			if _, ok := input["upstream_errors"]; ok {
				input["upstream_errors"] = "[]"
			}
			if _, ok := input["api_key_id"]; ok && name == "video" {
				input["api_key_id"] = "17"
			}
			out := project(input)
			if fields := mainGet(out, "unclassified_fields"); fields != nil {
				t.Errorf("unclassified source DTO fields: %v", fields)
			}
			input["new_source_field"] = "synthetic-unclassified-secret"
			out = project(input)
			encoded, _ := json.Marshal(out)
			if !mainHasUnclassified(out) || !strings.Contains(string(encoded), "new_source_field") || strings.Contains(string(encoded), "synthetic-unclassified-secret") {
				t.Fatal("unclassified source field was not detected")
			}
		})
	}
}
