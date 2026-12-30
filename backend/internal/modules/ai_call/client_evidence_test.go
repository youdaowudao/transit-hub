package ai_call

import (
	"encoding/json"
	"strings"
	"testing"
)

const desktopUA = "Codex Desktop/0.180.0-alpha.5.1 (Mac OS 27.3.0; arm64) unknown (Codex Desktop; 26.1218.102019)"

func TestAIClientIdentityViews(t *testing.T) {
	for _, ua := range []string{desktopUA, "Go-http-client/1.1", "Go-http-client/2.0", "python-requests/2.32.5", "codex_cli_rs/0.180.0 (Windows 11.0; x86_64) WindowsTerminal/1.21.10351.0", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 Chrome/131.0.6778.85 Safari/537.36 Edg/131.0.6778.85"} {
		in := mainObject{"user_agent": ua, "single_user_agent": ua}
		for view, row := range map[string]mainObject{"usage": mainUsageDetail(in), "error": mainErrorDetail(in), "audit": mainAuditLog(in), "caddy": mainCaddyEvidence(in, "caddyUsage"), "record": mainErrorRecord(in)} {
			if row["user_agent"] != ua || view == "record" && row["single_user_agent"] != ua {
				t.Errorf("%s lost client %s", view, ua)
			}
		}
		if mainSettings(mainObject{"openai_codex_user_agent": ua})["openai_codex_user_agent"] != ua {
			t.Errorf("settings lost client %s", ua)
		}
	}
	for _, ua := range []string{"Go-http-client/1.1 synthetic-private-value", "curl/8.0.0 (Mac OS 16.2; synthetic-private-value)", "Codex Desktop/0.180.0 Authorization: Bearer synthetic-private-value", "curl/8.0.1 https://example.test/synthetic-private-value", "Go-http-client/1.1 (Linux; arm64) sk-synthetic-private-value", "Go-http-client/1.1 (Linux; arm64) [synthetic-private-value]"} {
		row := mainUsageDetail(mainObject{"user_agent": ua})
		if v, ok := row["user_agent"].(string); !ok || !strings.Contains(v, "/") || strings.Contains(v, "private") || row["user_agent_state"] != "filtered" {
			t.Errorf("unsafe or lost client prefix for %q", ua)
		}
	}
}
func TestAIClientUsageStates(t *testing.T) {
	for _, v := range []any{nil, mainObject{}, mainObject{"2K": json.Number("2")}} {
		row := mainUsageDetail(mainObject{"user_agent": nil, "image_size_breakdown": v})
		if _, exists := row["image_size_breakdown"]; !exists || mainHasUnclassified(row) || row["user_agent_state"] != "null" {
			t.Errorf("map or client state: %v", row)
		}
	}
	bad := mainUsageDetail(mainObject{"user_agent": "  ", "image_size_breakdown": mainObject{"2K": 2, "4K": "3"}})
	if bad["user_agent_state"] != "empty" || !mainHasUnclassified(bad) || mainGet(bad["image_size_breakdown"], "2K") != 2 {
		t.Errorf("invalid count lost: %v", bad)
	}
	if mainUsageDetail(mainObject{})["user_agent_state"] != "not_provided" {
		t.Error("absent client not distinguished")
	}
	if mainUsageDetail(mainObject{"user_agent": 42})["user_agent_state"] != "invalid_type" {
		t.Error("wrong client type")
	}
	if mainKey(mainObject{"assistant_app": "codex"})["assistant_app"] != "codex" {
		t.Error("missing application binding")
	}
}
func TestAIClientDiagnostics(t *testing.T) {
	row := mainErrorDetail(mainObject{"request_path": "/v1/messages/count_tokens", "message": "[gateway] rate_limit_exceeded", "upstream_errors": `[{"stream_output":{"first_event":"text_delta","reason":"nonempty_text","write":"written","subtype":"synthetic-private-value"}}]`})
	b, _ := json.Marshal(row)
	for _, v := range []string{"/v1/messages/count_tokens", "rate_limit_exceeded", "text_delta", "nonempty_text", "written"} {
		if !strings.Contains(string(b), v) {
			t.Errorf("missing %s", v)
		}
	}
	if strings.Contains(string(b), "private") {
		t.Fatal("unexpected arbitrary stream data")
	}
	if mainGet(mainErrorDetail(mainObject{"request_path": "/v1/models/private?test=value"}), "request_path") != nil {
		t.Error("raw path")
	}
	log := mainSystemLog(mainObject{"extra": mainObject{"latency_ms": 5, "method": "POST", "path": "/v1/models", "request_user_agent": desktopUA, "headers": mainObject{"raw": "synthetic-private-value"}}})
	if mainGet(log["extra"], "request_user_agent") != desktopUA || mainGet(log["extra"], "latency_ms") != 5 || mainGet(log["extra"], "path") != "/v1/models" || mainGet(log["extra"], "headers") != nil {
		t.Error("log projection incomplete")
	}
}
func TestAIClientCaddyOrigin(t *testing.T) {
	data := mainObject{}
	projectCaddyRequest(data, mainObject{"uri": "/v1/models?client_version=0.180.0&other=synthetic-private-value", "headers": mainObject{"originator": []any{"codex_cli_rs"}, "User-Agent": []any{desktopUA}, "X-Stainless-Package-Version": []any{"5.3.0"}, "session-id": []any{"demo-17"}, "session_id": []any{"demo-17"}, "thread-id": []any{"thread-17"}, "X-Client-Request-ID": []any{"thread-17"}, "X-Codex-Turn-Metadata": []any{"synthetic-private-value"}, "X-Stainless-Other": []any{"synthetic-private-value"}, "Authorization": []any{"synthetic-private-value"}}}, caddyGrant{})
	b, _ := json.Marshal(data)
	for _, s := range []string{desktopUA, "codex_cli_rs", "5.3.0", "client_version", "session-id", "session_id", "thread-id", "same_value"} {
		if !strings.Contains(string(b), s) {
			t.Errorf("lost %s", s)
		}
	}
	if strings.Contains(string(b), "private") || strings.Contains(string(b), "authorization") {
		t.Fatal("unapproved value")
	}
	if mainGet(projectCaddyURI("/v1/responses?client_version=0.180.0"), "query") != nil {
		t.Error("version outside models")
	}
}
func TestAIClientCaddyAssociation(t *testing.T) {
	a := caddyAssociation{Complete: true}
	for i := 1; i <= 3; i++ {
		row := mainCaddyEvidence(mainObject{"id": i, "created_at": "2026-12-01T11:00:00Z", "request_id": "ws-billing-7", "session_id": "conversation-17", "request_observation": mainObject{"gateway_request_id": "gateway-1", "client_transport": "ws", "ws_turn": i}}, "caddyUsage")
		if !a.add("usage", row, caddyFilters{}) {
			t.Error("gateway id lost")
		}
	}
	a.index()
	result, ok := a.associate(caddyRecord{RequestID: "gateway-1"}, caddyFilters{}, true)
	if !ok || result["kind"] != "exact_id" || result["evidence_count"] != 3 {
		t.Fatalf("association: %v", result)
	}
	b, _ := json.Marshal(result)
	if strings.Contains(string(b), "conversation-17") || !strings.Contains(string(b), `"ws_turn":3`) {
		t.Error("turns or session missing")
	}
	if !a.add("system", mainObject{"request_id": "gateway-1", "client_request_id": "client-7", "created_at": "2026-12-01T11:00:00Z"}, caddyFilters{}) {
		t.Fatal("log")
	}
	a.index()
	result, _ = a.associate(caddyRecord{RequestID: "gateway-1", ClientRequestID: "client-8"}, caddyFilters{}, true)
	if result["kind"] != "conflict" || result["evidence"] != nil {
		t.Error("mismatched client id")
	}
}
func TestAIClientSettingsAndScope(t *testing.T) {
	input := mainObject{
		"openai_codex_user_agent": desktopUA, "openai_codex_client_version": "0.180.0-alpha.5.1", "openai_codex_cli_only_allow_app_server_clients": true,
		"codex_cli_only_whitelist":                  `[{"originator":"codex_cli_rs","ua_contains":["Codex Desktop/0.180.0","opaque-private-value"],"skip_engine_fingerprint":true,"raw":"synthetic-private"}]`,
		"codex_cli_only_blacklist":                  `[]`,
		"codex_cli_only_engine_fingerprint_signals": `[{"type":"header_exact","match":["session-id","authorization"],"required":true},{"type":"body_path","match":["client_metadata.thread_id","arbitrary.path"],"required":false}]`,
		"openai_stream_diagnostics_until":           128, "openai_responses_history_failover_enabled": false,
		"auth_source_default_email_concurrency": 4, "unmapped_business_kind": "synthetic-private",
	}
	out := mainSettings(input)
	encoded, _ := json.Marshal(out)
	for _, s := range []string{"codex_cli_rs", "Codex Desktop/0.180.0", "header_exact", "session-id", "client_metadata.thread_id", "skip_engine_fingerprint", "openai_stream_diagnostics_until", "auth_source_default_email_concurrency"} {
		if !strings.Contains(string(encoded), s) {
			t.Errorf("missing %s", s)
		}
	}
	for _, s := range []string{"private", "authorization", "arbitrary.path"} {
		if strings.Contains(string(encoded), s) {
			t.Errorf("unsafe setting %s", s)
		}
	}
	if out["openai_responses_history_failover_enabled"] != false {
		t.Error("lost disabled setting")
	}
	bad := mainObject{"codex_cli_only_whitelist": "{unverified", "default_concurrency": 1}
	unknown := mainSettings(bad)
	mainNativeUnknown(unknown, bad, knownExcludedSettings)
	if unknown["codex_cli_only_whitelist"] != nil || !mainHasUnclassified(unknown) {
		t.Error("invalid rules")
	}
}
func TestAIClientIDScopes(t *testing.T) {
	id := "9a216713-362a-48a4-8a3d-e6df19f76e32"
	data := mainObject{}
	projectCaddyRequest(data, mainObject{"headers": mainObject{"Session-id": []any{id}, "SESSION-ID": []any{"other-1"}, "Session_id": []any{id}, "thread-id": []any{id}, "X-Client-Request-Id": []any{id}, "X-Session-ID": []any{"synthetic-private-value"}, "unknown": []any{"synthetic-private-value"}}}, caddyGrant{})
	info := mainGet(data, "client_headers")
	if mainGet(mainGet(info, "session-id"), "count") != 2 || mainGet(info, "session-id_vs_session_id") != nil || mainGet(mainGet(info, "thread-id_vs_x-client-request-id"), "same_value") != true {
		t.Error("duplicated or independent IDs merged")
	}
	blob, _ := json.Marshal(data)
	if strings.Contains(string(blob), "private") {
		t.Fatal("unverified header value escaped")
	}
}

func TestAIClientCaddyAssociationSource(t *testing.T) {
	a := caddyAssociation{Complete: true}
	at := "2026-12-01T00:00:00Z"
	for _, id := range []string{"client:bill-3", "local:g-3", "ws-3"} {
		a.add("usage", mainObject{"created_at": at, "request_id": id, "request_observation": mainObject{"client_transport": "ws"}}, caddyFilters{})
	}
	a.index()
	if a.hasEvidence() {
		t.Fatal("WS billing id assumed to identify handshake")
	}
	if !a.add("usage", mainObject{"created_at": at, "request_id": "client:bill-4", "request_observation": mainObject{"client_transport": "http", "gateway_request_id": "g-4"}}, caddyFilters{}) {
		t.Fatal("http billing id")
	}
	a.index()
	if result, ok := a.associate(caddyRecord{ResponseRequestID: true, RequestID: "g-4"}, caddyFilters{}, true); ok || result != nil {
		t.Fatal("response-only gateway id matched")
	}
	if result, ok := a.associate(caddyRecord{RequestID: "g-4", ClientRequestID: "bill-4"}, caddyFilters{}, true); !ok || result["evidence_count"] != 1 {
		t.Fatal("row in both indexes counted twice")
	}
}
