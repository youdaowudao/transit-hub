package ai_call

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"transithub/backend/internal/modules/upstream"
)

const diagnosticFixturePath = "/api/v1/admin/ops/request-diagnostics"
const diagnosticGrant = `{"workspaceId":"fixture-workspace","mainReadEnabled":true,"mainReadDetailsEnabled":true,"caddyReadEnabled":true,"allowedIp":"192.0.2.10"}`

func diagnosticFixture(id int) mainObject {
	var obj mainObject
	if err := json.Unmarshal([]byte(`{
  "version": 1,
  "anchor": {"kind": "usage", "id": 123,"source_id":"edge-demo","host":"api.example.test", "ws_turn": 2},
  "lookup": {"status": "found", "retryable": false},
  "association": {"kind": "exact", "reason": "trusted_client_id", "candidate_count": 1, "truncated": false},
  "coverage": {"effective_from": "2026-12-30T02:00:00Z", "through": "2026-12-30T03:10:00Z", "gaps": [], "complete": true},
  "items": [{"source_id": "edge-demo", "host": "api.example.test", "source": "caddy_access", "at": "2026-12-30T03:08:00Z", "ids": [{"kind":"client","origin":"gateway_response","value":"synthetic-C"}], "fields": {"protocol":"HTTP/2.0","remote_port":52341,"status":200,"duration_ms":8230,"size":10840}, "missing_fields": [{"field":"bytes_read","reason":"not_recorded"}]}]
}`), &obj); err != nil {
		panic(err)
	}
	obj["anchor"].(mainObject)["id"] = id
	item := obj["items"].([]any)[0].(mainObject)
	item["source"] = "main_usage"
	item["fields"] = mainObject{"user_agent": desktopUA, "body": "synthetic-private-unapproved"}
	return obj
}

func TestAICaddyDiagnosticPointOnly(t *testing.T) {
	service, _, f, mux := mainFixtureService()
	configureCaddyFixture(t, service, `{"ts":1797836700,"request":{"host":"api.example.test","method":"POST","uri":"/v1/responses"},"request_id":"demo-21","status":418}`)
	service.caddy.sources[0].Grants[0].DiagnosticSourceID = "edge-demo"
	service.caddy.sources[0].Grants[0].DiagnosticOrigin = "https://main.example.test"

	mainEnable(t, mux, diagnosticGrant)
	f.responses = map[string]any{diagnosticFixturePath: diagnosticFixture(9)}
	w := request(mux, "POST", "/api/ai/caddy-query", `{"queries":[{"id":"u","view":"request","filters":{"usage_id":9}},{"id":"dup","view":"request","filters":{"usage_id":9}},{"id":"bare","view":"access","filters":{"request_id":"demo-21"}},{"id":"old","view":"request","filters":{"error_id":4 ,"cursor":"bad+snapshot"}}]}`, fixtureIP, false)
	body := w.Body.String()
	if w.Code != 200 || len(f.calls) != 1 || f.calls[0].path != diagnosticFixturePath || f.calls[0].query.Encode() != "id=9&kind=usage" || strings.Count(body, desktopUA) != 2 || strings.Contains(body, "synthetic-private") || !strings.Contains(body, "anchor_required") || strings.Contains(body, `"status":418`) || strings.Contains(body, "physicalScannedBytes") {
		t.Fatalf("point routing or safe projection failed: calls=%d %.460s", len(f.calls), body)
	}
}

// Read all cases through the authenticated AI endpoint. A local range
// lookup would consume the known row and populate the range cache.
func TestAICaddyDiagnosticRejectsUntrustedPages(t *testing.T) {
	for _, test := range []string{"wrong_observation_turn", "no_details", "unbound", "wrong_origin", "wrong_source", "wrong_host", "gap_host", "version", "anchor", "too_many", "snapshot", "denied", "unknown", "new_field", "conflict_reason", "unscoped_empty", "permission_revoked", "no_access"} {
		t.Run(test, func(t *testing.T) {
			service, store, f, mux := mainFixtureService()
			configureCaddyFixture(t, service, `{"ts":1797836700,"request":{"host":"api.example.test"},"status":418}`)
			grant := &service.caddy.sources[0].Grants[0]
			grant.DiagnosticSourceID = "edge-demo"
			grant.DiagnosticOrigin = "https://main.example.test"
			mainEnable(t, mux, diagnosticGrant)
			doc := diagnosticFixture(9)
			first := doc["items"].([]any)[0].(mainObject)
			skip := false
			switch test {
			case "wrong_observation_turn":
				first["ws_turn"] = 2
				first["fields"].(mainObject)["request_observation"] = mainObject{"ws_turn": 3}
				doc["next_cursor"] = "syntheticPageCollision"
			case "no_details":
				mainEnable(t, mux, strings.Replace(diagnosticGrant, `"mainReadDetailsEnabled":true`, `"mainReadDetailsEnabled":false`, 1))
				skip = true
			case "unbound":
				grant.DiagnosticSourceID = ""
				skip = true
			case "wrong_origin":
				grant.DiagnosticOrigin = "https://other.example.test"
				skip = true
			case "wrong_source":
				first["source_id"] = "another"
			case "wrong_host":
				first["host"] = "foreign.example.test"
			case "gap_host":
				doc["coverage"].(mainObject)["complete"] = false
				doc["coverage"].(mainObject)["gaps"] = []any{mainObject{"source_id": "edge-demo", "host": "foreign.example.test", "source": "caddy_access", "reason": "rotated", "certainty": "record"}}
			case "version":
				doc["version"] = 2
			case "anchor":
				doc["anchor"].(mainObject)["id"] = 8
			case "too_many":
				doc["items"] = make([]any, 11)
			case "snapshot":
				doc["next_cursor"] = ""
			case "denied", "unknown":
				doc = nil
			case "conflict_reason":
				doc["association"].(mainObject)["reason"] = "id_conflict"
			case "unscoped_empty":
				delete(doc["anchor"].(mainObject), "source_id")
				doc["items"] = []any{}
				doc["lookup"].(mainObject)["status"] = "no_match"
				doc["next_cursor"] = "syntheticNotForAI"
			case "new_field":
				first["fields"].(mainObject)["future_evidence"] = "synthetic-business-text"
			case "permission_revoked":
				service.upstreamRead.platform = &caddyEvidenceFixture{mainFixture: f, afterRead: func() { store.mainAllowed = false }}
			case "no_access":
				store.caddyAllowed = false
				skip = true
			}
			f.responses = map[string]any{diagnosticFixturePath: doc}
			w := request(mux, "POST", "/api/ai/caddy-query", `{"queries":[{"id":"p","view":"request","filters":{"usage_id":9}}]}`, fixtureIP, false)
			body := w.Body.String()
			if test == "new_field" {
				if !strings.Contains(body, "unclassified") || !strings.Contains(body, desktopUA) || strings.Contains(body, "synthetic-business-text") {
					t.Fatalf("unclassified fields must have safe coverage")
				}
			} else if strings.Contains(body, "page-") || strings.Contains(body, "syntheticPageCollision") || strings.Contains(body, desktopUA) || strings.Contains(body, "candidate_count") || strings.Contains(body, "edge-demo") || strings.Contains(body, "foreign.example.test") || strings.Contains(body, "physicalScannedBytes") || strings.Contains(body, `"status":"ok"`) {
				t.Errorf("read despite %s: %.240s", test, body)
			}
			if skip && len(f.calls) != 0 || len(f.calls) > 1 {
				t.Fatal("wrong grant or unexpected extra fetch")
			}
			if len(service.caddy.ranges.files) > 0 {
				t.Fatal("archive read attempted")
			}
		})
	}
}

func TestAICaddyDiagnosticOrdinaryPage(t *testing.T) {
	service, _, f, mux := mainFixtureService()
	configureCaddyFixture(t, service, "")
	grant := &service.caddy.sources[0].Grants[0]
	grant.DiagnosticSourceID = "edge-demo"
	grant.DiagnosticOrigin = "https://main.example.test"
	mainEnable(t, mux, diagnosticGrant)
	for _, kind := range []string{"usage", "error"} {
		t.Run(kind, func(t *testing.T) {
			doc := diagnosticFixture(9)
			doc["anchor"].(mainObject)["kind"] = kind
			event := doc["items"].([]any)[0].(mainObject)
			event["source"] = "main_" + kind
			event["fields"] = mainObject{"request_observation": mainObject{"ws_turn": 2, "bytes_read": 0, "failure_stage": "write_response", "failure_kind": "write_error"}}
			row := mainObject{"source_id": event["source_id"], "host": event["host"], "at": event["at"], "source": "main_summary", "ws_turn": 2, "ids": []any{}, "missing_fields": []any{}}
			fields := mainObject{"entry": mainObject{"subagent": false}, "elapsed_ms": 0, "attempts_incomplete": false}
			row["fields"] = fields
			doc["items"] = []any{event, row}
			f.responses = map[string]any{diagnosticFixturePath: doc}
			fetch := func() string {
				w := request(mux, "POST", "/api/ai/caddy-query", `{"queries":[{"id":"q","view":"request","filters":{"`+kind+`_id":9}}]}`, fixtureIP, false)
				body := w.Body.String()
				for _, name := range []string{"delivery", "first_write_ms", "last_write_ms", "max_gap_ms", "bytes_written", "write_result", "upstream_terminal"} {
					if strings.Contains(body, name) {
						t.Errorf("ordinary %s disclosed %s", kind, name)
					}
				}
				for _, evidence := range []string{`"subagent":false`, `"elapsed_ms":0`, `"attempts_incomplete":false`, `"ws_turn":2`, `"bytes_read":0`, `"failure_stage":"write_response"`, `"failure_kind":"write_error"`} {
					if !strings.Contains(body, evidence) {
						t.Errorf("ordinary %s lost %s", kind, evidence)
					}
				}
				return body
			}
			if !strings.Contains(fetch(), `"status":"ok"`) {
				t.Error("omitted delivery should produce a complete ordinary page")
			}
			fields["delivery"] = mainObject{"first_write_ms": 0, "last_write_ms": 12, "max_gap_ms": 8, "bytes_written": 0, "write_result": "success", "upstream_terminal": "completed"}
			row["missing_fields"] = []any{mainObject{"field": "delivery", "reason": "not_recorded"}, mainObject{"field": "delivery.max_gap_ms", "reason": "not_observed"}}
			fetch()
			fields["delivery"] = nil
			row["missing_fields"] = []any{}
			fetch()
			delete(fields, "delivery")
			row["missing_fields"] = []any{mainObject{"field": "delivery.bytes_written", "reason": "not_recorded"}}
			fetch()
		})
	}
}

func TestAICaddyDiagnosticTurnAndToolProvenance(t *testing.T) {
	service, _, f, mux := mainFixtureService()
	configureCaddyFixture(t, service, "")
	grant := &service.caddy.sources[0].Grants[0]
	grant.DiagnosticSourceID = "edge-demo"
	grant.DiagnosticOrigin = "https://main.example.test"
	mainEnable(t, mux, diagnosticGrant)
	doc := diagnosticFixture(9)
	row := doc["items"].([]any)[0].(mainObject)
	row["source"] = "main_summary"
	row["fields"] = mainObject{"entry": mainObject{"source": "ua", "client_name": "codex_cli_rs", "declared_version": "0.185.0", "engine_version": "0.180.0", "relation": "conflict", "protocol": "ws", "repeated": false}, "attempts": []any{mainObject{"attempt": 1, "transport": "http", "changes": mainObject{"user_agent": "changed", "session": "both_absent", "thread": "unobserved", "body": "synthetic-private"}}}}
	row["ids"] = []any{mainObject{"kind": "inbound_client", "origin": "ingress_header", "value": "synthetic-inbound"}, mainObject{"kind": "client", "origin": "gateway_response", "value": "station-11"}}
	doc["lookup"] = mainObject{"status": "connection_open", "retryable": true, "retry_when": "after_close"}
	doc["coverage"].(mainObject)["complete"] = false
	doc["association"] = mainObject{"kind": "conflict", "reason": "id_conflict", "candidate_count": 2, "truncated": false}
	doc["next_cursor"] = "syntheticOpaquePageMarker"
	f.responses = map[string]any{diagnosticFixturePath: doc}
	w := request(mux, "POST", "/api/ai/caddy-query", `{"queries":[{"id":"q","view":"request","filters":{"usage_id":9}}]}`, fixtureIP, false)
	body := w.Body.String()
	for _, k := range []string{"after_close", "connection_open", "station-11", "conflict", "codex_cli_rs", "0.185.0", "0.180.0", "both_absent", "unobserved", `"repeated":false`, `"ws_turn":2`, `"attempt":1`, `"has_more":true`} {
		if !strings.Contains(body, k) {
			t.Errorf("lost %s: %.280s", k, body)
		}
	}
	if strings.Contains(body, "synthetic") || strings.Contains(body, "next_cursor") || strings.Contains(body, "recheck") {
		t.Error("untrusted value or unverified continuation")
	}
}

func TestAICaddyDiagnosticContinuation(t *testing.T) {
	service, _, f, mux := mainFixtureService()
	configureCaddyFixture(t, service, "")
	grant := &service.caddy.sources[0].Grants[0]
	grant.DiagnosticSourceID = "edge-demo"
	grant.DiagnosticOrigin = "https://main.example.test"
	grant.DiagnosticCursorVerified = true
	mainEnable(t, mux, diagnosticGrant)
	doc := diagnosticFixture(9)
	doc["next_cursor"] = "syntheticOpaquePageMarker"
	f.responses = map[string]any{diagnosticFixturePath: doc}
	fetch := func(filter string) caddyQueryResult {
		w := request(mux, "POST", "/api/ai/caddy-query", `{"queries":[{"id":"u","view":"request","filters":{`+filter+`}}]}`, fixtureIP, false)
		var reply struct {
			Results []caddyQueryResult `json:"results"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &reply) != nil || len(reply.Results) != 1 || strings.Contains(w.Body.String(), "syntheticOpaquePageMarker") {
			t.Fatal("pagination boundary")
		}
		return reply.Results[0]
	}
	first := fetch(`"usage_id":9`)
	if !first.Page.HasMore || first.Page.NextCursor != "" || !validPageRef(first.Page.Recheck) {
		t.Fatalf("local reference not returned: status=%s", first.Status)
	}
	suffix := `,"recheck":"` + first.Page.Recheck + `"`
	if v := fetch(`"error_id":9` + suffix); v.Diagnostic != nil || len(f.calls) != 1 {
		t.Fatal("anchor scope bypass")
	}
	delete(doc, "next_cursor")
	if v := fetch(`"usage_id":9` + suffix); v.Diagnostic == nil || v.Page.HasMore || len(f.calls) != 2 || len(f.calls[1].query) != 2 {
		t.Fatal("lost same-anchor page or cursor in URL")
	}

	// Recheck the original source even if the synthetic grant store allows
	// both IPs. The lookup must be rejected before it reaches the main reader.
	other := request(mux, "POST", "/api/ai/caddy-query", `{"queries":[{"id":"probe","view":"request","filters":{"usage_id":9`+suffix+`}}]}`, wrongIP, false)
	if strings.Contains(other.Body.String(), desktopUA) || len(f.calls) != 2 {
		t.Fatal("recheck switched source IP")
	}
	mainEnable(t, mux, strings.Replace(diagnosticGrant, `"mainReadDetailsEnabled":true`, `"mainReadDetailsEnabled":false`, 1))
	mainEnable(t, mux, diagnosticGrant)
	if v := fetch(`"usage_id":9` + suffix); v.Diagnostic != nil || len(f.calls) != 2 || len(service.caddy.pages.pages) != 0 {
		t.Fatal("recheck survived a new approval")
	}
}
func TestAICaddyDiagnosticNoFileOnFailure(t *testing.T) {
	t.Parallel()
	service, _, f, mux := mainFixtureService()
	configureCaddyFixture(t, service, `{"ts":1797836700,"request":{"host":"api.example.test","method":"POST","uri":"/v1/responses"},"request_id":"demo-21","status":418}`)
	grant := &service.caddy.sources[0].Grants[0]
	grant.DiagnosticSourceID = "edge-demo"
	grant.DiagnosticOrigin = "https://main.example.test"
	mainEnable(t, mux, diagnosticGrant)
	calls := 0
	service.caddy.journalReader = func(context.Context, time.Time, time.Time) (io.ReadCloser, func() error, error) {
		calls++
		return nil, nil, errors.New("unexpected journal read")
	}
	grant.Runtime = true
	// The old access path would open the stable rotated fixture even for an
	// initial ten-second batched window. Its range cache records a physical read.
	data := []byte(`{"ts":1797836700,"request":{"host":"api.example.test"},"status":418}` + "\n")
	archive := filepath.Join(filepath.Dir(service.caddy.sources[0].AccessFile), "api-access-previous.log.gz")
	file, e := os.Create(archive)
	if e != nil {
		t.Fatal(e)
	}
	zipped := gzip.NewWriter(file)
	if _, e = zipped.Write(data); e != nil {
		t.Fatal(e)
	}
	if e = zipped.Close(); e != nil {
		t.Fatal(e)
	}
	if e = file.Close(); e != nil {
		t.Fatal(e)
	}
	service.caddy.sources[0].RotationGlob = filepath.Join(filepath.Dir(archive), "api-access-*.log.gz")
	// unchangedArchive excludes rotations within two seconds of ctime.
	time.Sleep(2 * time.Second)
	f.responses = map[string]any{diagnosticFixturePath: mainObject{"version": 99}}
	filter := `"start_time":"2026-12-21T06:04:55Z","end_time":"2026-12-21T06:05:05Z","error_id":10`
	w := request(mux, "POST", "/api/ai/caddy-query", `{"queries":[{"id":"a","view":"request","filters":{`+filter+`}},{"id":"b","view":"request","filters":{`+filter+`}},{"id":"c","view":"request","filters":{"error_id":10}},{"id":"d","view":"runtime","filters":{"client_request_id":"demo-21"}},{"id":"e","view":"user","filters":{"request_id":"demo-21","user_id":18}},{"id":"f","view":"request","filters":{"usage_id":8,"request_id":"demo-21"}},{"id":"g","view":"request","filters":{"error_id":10,"cursor":"legacyArchiveSnapshot"}}]}`, fixtureIP, false)
	if len(service.caddy.ranges.files) != 0 || w.Code != 200 || calls != 0 || len(f.calls) != 1 || f.calls[0].path != diagnosticFixturePath || f.calls[0].query.Encode() != "id=10&kind=error" || strings.Contains(w.Body.String(), "418") || strings.Contains(w.Body.String(), "physicalScannedBytes") {
		t.Fatalf("unexpected read on invalid, failed or mixed items, upstream calls=%d journal=%d", len(f.calls), calls)
	}
	// Positive control: the independently requested range can reach the
	// synthetic log and populates the same physical-read sentinel.
	rangeRead := request(mux, "POST", "/api/ai/caddy-query", `{"queries":[{"id":"range","view":"access","filters":{`+caddyFixtureWindow+`}}]}`, fixtureIP, false)
	if rangeRead.Code != 200 || len(service.caddy.ranges.files) == 0 {
		t.Fatalf("archive sentinel ineffective: %.380s", rangeRead.Body.String())
	}
}

func TestAICaddyDiagnosticBusinessSelectors(t *testing.T) {
	for _, input := range []string{"0", "-4", "null", "1.3", "true", "1e3", "9223372036854775808", `"12-34"`, `" 21"`, `"001"`} {
		var id int64
		if parseBusinessRow(json.RawMessage(input), &id) {
			t.Errorf("accepted %s", input)
		}
	}
	for _, input := range []string{"9223372036854775807", `"9223372036854775807"`} {
		var id int64
		if !parseBusinessRow(json.RawMessage(input), &id) || id != 9223372036854775807 {
			t.Fatal("lost exact row id")
		}
	}
}

type diagnosticPolicyRejected struct{}

func (diagnosticPolicyRejected) Error() string        { return "synthetic response code" }
func (diagnosticPolicyRejected) AIReadStatus() string { return "not_authorized" }

type diagnosticSecondDenied struct {
	mode  string
	cycle func()
	*mainFixture
	count int
}

func (s *diagnosticSecondDenied) AIMainRead(_ context.Context, _ upstream.Session, path string, query url.Values, _ []int64) (map[string]any, error) {
	s.count++
	if s.count == 2 {
		switch s.mode {
		case "business":
			return nil, diagnosticPolicyRejected{}
		case "cycle":
			s.cycle()
		}
	}
	if s.mode == "http" && s.count == 2 {
		return nil, &upstream.RequestError{StatusCode: 403}
	}
	doc := diagnosticFixture(s.count)
	if s.count > 1 && s.mode == "scope" {
		doc["items"].([]any)[0].(mainObject)["host"] = "wrong.example.test"
	}
	doc["next_cursor"] = "syntheticPageMarker"
	return mainObject{"code": 0, "data": doc}, nil
}

func TestAICaddyDiagnosticRechecksWholeBatch(t *testing.T) {
	for _, reason := range []string{"http", "scope", "business", "cycle"} {
		service, _, f, mux := mainFixtureService()
		configureCaddyFixture(t, service, "")
		grant := &service.caddy.sources[0].Grants[0]
		grant.DiagnosticSourceID = "edge-demo"
		grant.DiagnosticOrigin = "https://main.example.test"
		grant.DiagnosticCursorVerified = true
		mainEnable(t, mux, diagnosticGrant)
		platform := &diagnosticSecondDenied{mainFixture: f, mode: reason, cycle: func() {
			mainEnable(t, mux, strings.Replace(diagnosticGrant, `"mainReadDetailsEnabled":true`, `"mainReadDetailsEnabled":false`, 1))
			mainEnable(t, mux, diagnosticGrant)
		}}
		service.upstreamRead.platform = platform
		w := request(mux, "POST", "/api/ai/caddy-query", `{"queries":[{"id":"first","view":"request","filters":{"usage_id":1}},{"id":"denied","view":"request","filters":{"usage_id":2}},{"id":"retry","view":"request","filters":{"usage_id":1}}]}`, fixtureIP, false)
		if (reason != "cycle" && platform.count != 2) || reason == "cycle" && w.Code != 403 || strings.Contains(w.Body.String(), desktopUA) || strings.Contains(w.Body.String(), "candidate_count") || strings.Contains(w.Body.String(), "page-") || len(service.caddy.pages.pages) != 0 {
			t.Error("a denied page failed to clear other derived results and continuations", reason)
		}
	}
}
func TestAIClientObservationStates(t *testing.T) {
	sample := "synthetic unapproved prose"
	for _, id := range []string{sample, "free-field", "/private/value", "url.invalid/session", "plainvalue", "x+arbitrary"} {
		if mainSessionID(id) {
			t.Error("not a business correlation identifier")
		}
	}
	for _, id := range []string{"conversation-17", "thread-19", "74ff7910-44ce-4071-8ea0-c21cda7e6c3a"} {
		if !mainSessionID(id) {
			t.Error("business row rejected")
		}
	}
	raw := mainObject{}
	for _, key := range strings.Fields(observationStrings) {
		raw[key] = sample
	}
	logFields := mainGet(mainSystemLog(mainObject{"extra": raw}), "extra")
	for _, key := range strings.Fields(observationStrings) {
		if mainGet(logFields, key) == sample {
			t.Errorf("system log exposed observation %s", key)
		}
	}
	safe := mainRequestObservation(raw)
	for _, k := range strings.Fields(observationStrings) {
		if safe[k] != nil {
			t.Errorf("diagnostic prose exposed via %s", k)
		}
	}
	for _, pair := range []struct {
		raw      any
		expected string
	}{{nil, "null"}, {"", "empty"}, {1, "invalid_type"}, {sample, "filtered"}} {
		log := mainSystemLog(mainObject{"extra": mainObject{"request_user_agent": pair.raw}})
		if mainGet(log["extra"], "request_user_agent_state") != pair.expected {
			t.Errorf("log state %s", pair.expected)
		}
		out := mainObject{}
		caddyClientSignals(out, mainObject{"User-Agent": []any{pair.raw}})
		if mainGet(mainGet(out["client_headers"], "user-agent"), "state") != pair.expected {
			t.Errorf("Caddy state %s", pair.expected)
		}
	}
}

func TestAICaddyDiagnosticFailureIsIndependentOfRange(t *testing.T) {
	for _, reason := range []string{"unmapped", "permission", "unchecked"} {
		service, _, f, mux := mainFixtureService()
		configureCaddyFixture(t, service, `{"ts":1797836700,"request":{"host":"api.example.test","method":"POST","uri":"/v1/responses"},"status":418}`+"\n")
		grant := &service.caddy.sources[0].Grants[0]
		grant.DiagnosticSourceID = "edge-demo"
		grant.DiagnosticOrigin = "https://main.example.test"
		mainEnable(t, mux, diagnosticGrant)
		tail := ""
		step := "source"
		if reason == "unmapped" {
			grant.DiagnosticSourceID = ""
		}
		if reason == "permission" {
			step = "permission"
			service.upstreamRead.platform = &diagnosticSecondDenied{mainFixture: f, count: 1, mode: "business"}
		}
		if reason == "unchecked" {
			step = "pagination"
			tail = `,"recheck":"page-aaaaaaaaaaaaaaaaaaaaaaaaaa"`
		}
		w := request(mux, "POST", "/api/ai/caddy-query", `{"queries":[{"id":"range","view":"access","filters":{`+caddyFixtureWindow+`}},{"id":"p","view":"request","filters":{"usage_id":9`+tail+`}}]}`, fixtureIP, false)
		var reply struct {
			Results []caddyQueryResult `json:"results"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &reply) != nil || len(reply.Results) != 2 || len(reply.Results[0].Data) != 1 || reply.Results[1].Error == nil || reply.Results[1].Error.Step != step || reply.Results[1].Diagnostic != nil {
			t.Errorf("%s hid the reason or discarded an independent range (HTTP %d)", reason, w.Code)
		}
	}
}

func TestAICaddyDiagnosticScopedEmptyAndSummary(t *testing.T) {
	service, _, f, mux := mainFixtureService()
	configureCaddyFixture(t, service, "")
	grant := &service.caddy.sources[0].Grants[0]
	grant.DiagnosticSourceID = "edge-demo"
	grant.DiagnosticOrigin = "https://main.example.test"
	mainEnable(t, mux, diagnosticGrant)
	check := func(doc mainObject) string {
		f.responses = map[string]any{diagnosticFixturePath: doc}
		w := request(mux, "POST", "/api/ai/caddy-query", `{"queries":[{"id":"u","view":"request","filters":{"usage_id":126}}]}`, fixtureIP, false)
		if w.Code != 200 {
			t.Fatalf("HTTP %d", w.Code)
		}
		return w.Body.String()
	}
	for _, tc := range []struct {
		status, kind, reason string
		n                    int
	}{
		{"found", "candidate", "shared_gateway_id", 3},
		{"not_covered", "none", "outside_coverage", 0},
		{"unknown", "conflict", "id_conflict", 0},
		{"limit", "none", "unconfirmed_candidates", 0},
	} {
		value := diagnosticFixture(126)
		delete(value["anchor"].(mainObject), "ws_turn")
		value["items"] = []any{}
		value["coverage"].(mainObject)["complete"] = false
		value["lookup"] = mainObject{"status": tc.status, "retryable": false}
		value["association"] = mainObject{"kind": tc.kind, "reason": tc.reason, "candidate_count": tc.n, "truncated": tc.status == "limit"}
		got := check(value)
		if !strings.Contains(got, `"status":"partial"`) || !strings.Contains(got, `"candidate_count":`+strconv.Itoa(tc.n)) || !strings.Contains(got, `"reason":"`+tc.reason+`"`) || !strings.Contains(got, `"data":[]`) {
			t.Errorf("lost authorized empty page %s/%s", tc.status, tc.kind)
		}
		for _, key := range []string{"host", "source_id"} {
			prior := value["anchor"].(mainObject)[key]
			delete(value["anchor"].(mainObject), key)
			if body := check(value); strings.Contains(body, "candidate_count") || strings.Contains(body, "effective_from") {
				t.Error("no source binding on empty page")
			}
			value["anchor"].(mainObject)[key] = prior
		}
	}
	summary := diagnosticFixture(126)
	row := summary["items"].([]any)[0].(mainObject)
	row["source"] = "main_summary"
	row["fields"] = mainObject{
		"entry":          mainObject{"thread_source": "header", "window_source": "header", "session_thread": "different", "subagent": true, "protocol": "ws", "repeated": false, "client_name": "codex_cli_rs", "source": "multiple", "relation": "same"},
		"attempts":       []any{mainObject{"attempt": 1, "transport": "http", "changes": mainObject{"session": "same"}}},
		"attempts_total": 1, "elapsed_ms": 0, "gateway_status": 200, "attempts_incomplete": false,
	}
	row["missing_fields"] = []any{mainObject{"field": "ws_turn", "reason": "connection_only"}}
	body := check(summary)
	for _, s := range []string{`"thread_source":"header"`, `"window_source":"header"`, `"session_thread":"different"`, `"subagent":true`, `"gateway_status":200`, `"elapsed_ms":0`, `"attempts_incomplete":false`, `"attempts_total":1`, `"reason":"connection_only"`, `"scope":"connection"`} {
		if !strings.Contains(body, s) {
			t.Error("absent on main summary", s)
		}
	}
	if strings.Contains(body, `"unclassified":true`) {
		t.Error("contracted fields unclassified")
	}
	row["ws_turn"] = 2
	if strings.Contains(check(summary), "candidate_count") {
		t.Error("contradictory turn and handshake")
	}
	delete(row, "ws_turn")
	row["fields"].(mainObject)["entry"].(mainObject)["thread_source"] = "synthetic-private"
	if strings.Contains(check(summary), "synthetic-private") {
		t.Error("unexpected header evidence")
	}
	summary["anchor"].(mainObject)["host"] = "other.example.test"
	if strings.Contains(check(summary), "candidate_count") {
		t.Error("scope switch between anchor and summary")
	}
}

// Frozen, synthetic v1 examples from the main-site §5 contract. The tests
// run entirely inside Hub, including a normal authorization check per page.
func TestAICaddyDiagnosticV1PublishedExamples(t *testing.T) {
	examples := []string{`{
  "version":1,
  "anchor":{
    "source_id":"edge-demo",
    "host":"example.invalid",
    "kind":"usage",
    "id":123,
    "ws_turn":2
  },
  "lookup":{
    "status":"found",
    "retryable":false
  },
  "association":{
    "kind":"exact",
    "reason":"trusted_client_id",
    "candidate_count":1,
    "truncated":false
  },
  "coverage":{
    "effective_from":"2026-12-30T02:00:00Z",
    "through":"2026-12-30T03:10:00Z",
    "gaps":[],
    "complete":true
  },
  "items":[
    {
      "source_id":"edge-demo",
      "host":"example.invalid",
      "source":"caddy_access",
      "at":"2026-12-30T03:08:00Z",
      "ids":[
        {
          "kind":"client",
          "origin":"gateway_response",
          "value":"00000000-0000-4000-8000-000000000001"
        }
      ],
      "fields":{
        "protocol":"HTTP/2.0",
        "remote_port":52341,
        "status":200,
        "duration_ms":8230,
        "size":10840
      },
      "missing_fields":[
        {
          "field":"ws_turn",
          "reason":"connection_only"
        },
        {
          "field":"bytes_read",
          "reason":"not_recorded"
        }
      ]
    },
    {
      "source_id":"edge-demo",
      "host":"example.invalid",
      "source":"main_summary",
      "at":"2026-12-30T03:08:00Z",
      "ids":[
        {
          "kind":"client",
          "origin":"main_context",
          "value":"00000000-0000-4000-8000-000000000001"
        }
      ],
      "fields":{
        "entry":{
          "source":"ua",
          "relation":"same",
          "protocol":"ws"
        },
        "attempts":[
          {
            "attempt":1,
            "transport":"ws",
            "changes":{
              "user_agent":"changed",
              "session":"same",
              "thread":"unobserved"
            }
          }
        ]
      },
      "missing_fields":[],
      "ws_turn":2
    }
  ]
}`,
		`{
  "version":1,
  "anchor":{
    "source_id":"edge-demo",
    "host":"example.invalid",
    "kind":"usage",
    "id":126
  },
  "lookup":{
    "status":"found",
    "retryable":false
  },
  "association":{
    "kind":"candidate",
    "reason":"shared_gateway_id",
    "candidate_count":3,
    "truncated":false
  },
  "coverage":{
    "effective_from":"2026-12-30T02:00:00Z",
    "complete":false,
    "gaps":[]
  },
  "items":[]
}`}
	for _, sample := range examples {
		var raw mainObject
		decoder := json.NewDecoder(strings.NewReader(sample))
		decoder.UseNumber()
		if decoder.Decode(&raw) != nil {
			t.Fatal("fixture")
		}
		id, _ := diagnosticInt(mainGet(raw["anchor"], "id"), 1)
		call := mainReadCall{Query: url.Values{"id": {strconv.FormatInt(id, 10)}, "kind": {"usage"}}, Path: diagnosticPath, Projection: "requestDiagnostic", Details: true}
		value, err := projectDiagnostic(call, raw)
		if err != nil {
			t.Fatalf("contract sample %d rejected", id)
		}
		doc := value.(mainObject)
		if !diagnosticScope(doc, map[string]caddyGrant{"edge-demo": {Hosts: []string{"example.invalid"}}}) {
			t.Fatal("approved source mismatch")
		}
		if diagnosticScope(doc, map[string]caddyGrant{"edge-demo": {Hosts: []string{"another.invalid"}}}) {
			t.Fatal("trusted source but wrong host")
		}
		rows := doc["items"].([]any)
		if id == 123 {
			if len(rows) != 2 || mainGet(rows[0], "scope") != "connection" || mainGet(rows[0], "ws_turn") != nil || mainGet(rows[1], "ws_turn") != int64(2) {
				t.Fatal("handshake mixed with turn")
			}
		} else if id != 126 || len(rows) != 0 || mainGet(doc["association"], "candidate_count") != int64(3) || mainGet(doc["association"], "kind") != "candidate" {
			t.Fatal("gateway-only count or attribution")
		}
	}
}

func TestAICaddyDiagnosticTurnAgreement(t *testing.T) {
	for _, tc := range []struct {
		name         string
		outer, inner any
		valid        bool
	}{
		{"same_int64", int64(2), json.Number("2"), true},
		{"same_number", json.Number("2"), float64(2), true},
		{"nested_only", nil, json.Number("2"), true},
		{"nested_conflict", nil, 3, false},
		{"item_conflict", 2, 3, false},
		{"shape", 2, "2", false},
		{"zero", 2, 0, false},
		{"handshake", nil, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			anchor := mainObject{"ws_turn": int64(2)}
			row := mainObject{"source": "main_usage", "fields": mainObject{"request_observation": mainObject{"ws_turn": tc.inner}}}
			if !diagnosticTurns(row, mainObject{"ws_turn": tc.outer}, "ws_turn") {
				t.Fatal("invalid outer test integer")
			}
			if validDiagnosticTurn(anchor, row, "exact") != tc.valid {
				t.Fatal("turn binding")
			}
		})
	}
}

func TestAICaddyDiagnosticControlValueCollision(t *testing.T) {
	const marker = "syntheticOpaquePageMarker"
	for _, mode := range []string{"blocked_first", "verified_first", "verified_next", "different", "exhaust"} {
		t.Run(mode, func(t *testing.T) {
			s, _, f, mux := mainFixtureService()
			configureCaddyFixture(t, s, "")
			g := &s.caddy.sources[0].Grants[0]
			g.DiagnosticSourceID = "edge-demo"
			g.DiagnosticOrigin = "https://main.example.test"
			g.DiagnosticCursorVerified = mode != "blocked_first"
			mainEnable(t, mux, diagnosticGrant)
			doc := diagnosticFixture(9)
			doc["next_cursor"] = marker
			f.responses = map[string]any{diagnosticFixturePath: doc}
			fetch := func(ref string) mainObject {
				w := request(mux, "POST", "/api/ai/caddy-query", `{"queries":[{"id":"a","view":"request","filters":{"usage_id":9`+ref+`}}]}`, fixtureIP, false)
				var result struct {
					Results []mainObject `json:"results"`
				}
				if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || len(result.Results) != 1 {
					t.Fatal("query shape")
				}
				if strings.Contains(w.Body.String(), marker) {
					t.Error("opaque selector disclosed in row")
				}
				return result.Results[0]
			}
			var filter string
			if mode == "verified_next" || mode == "exhaust" {
				ref := caddyString(mainGet(fetch("")["page"], "recheck"))
				if !validPageRef(ref) {
					t.Fatal("lost first page")
				}
				filter = `,"recheck":"` + ref + `"`
				delete(doc, "next_cursor")
			}
			item := doc["items"].([]any)[0].(mainObject)
			if mode != "exhaust" && mode != "different" {
				item["ids"] = []any{mainObject{"kind": "client", "origin": "gateway_response", "value": marker}}
			}
			if mode == "exhaust" {
				one := `"view":"request","filters":{"usage_id":9` + filter + `}`
				w := request(mux, "POST", "/api/ai/caddy-query", `{"queries":[{"id":"one",`+one+`},{"id":"two",`+one+`}]}`, fixtureIP, false)
				if strings.Count(w.Body.String(), `"diagnostic":{`) != 2 || len(f.calls) != 2 || strings.Contains(w.Body.String(), marker) {
					t.Error("second use of a continuation within an authorized batch lost the final page")
				}
				if fetch(filter)["diagnostic"] != nil || len(f.calls) != 2 {
					t.Error("replayed last page across batches")
				}
				return
			}
			result := fetch(filter)
			switch mode {
			case "different":
				if result["diagnostic"] == nil {
					t.Error("valid business ids lost")
				}
			default:
				if result["diagnostic"] != nil || len(s.caddy.pages.pages) > 0 {
					t.Error("collision admitted into evidence or page table")
				}
			}
		})
	}
}
