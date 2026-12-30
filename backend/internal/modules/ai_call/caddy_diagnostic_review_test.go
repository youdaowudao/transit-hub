package ai_call

import (
	"encoding/json"
	"strings"
	"testing"
)

const sampleReviewID = "rv_00000000000000000000000000000001"
const sampleReviewAnchor = `"version":2,"anchor":{"source_id":"edge-demo","host":"example.invalid","review_id":"rv_00000000000000000000000000000001"},
"window":{"scope":"user","state":"elapsed","started_at":"2026-12-30T03:05:00Z","ends_at":"2026-12-30T03:20:00Z"}`
const sampleReviewRef = `"request_ref":"q_00000000000000000000000000000001","association":{"kind":"exact","reason":"trusted_client_id","candidate_count":1,"truncated":false}`
const sampleReviewEvidence = `"source_id":"edge-demo","host":"example.invalid","source":"main_summary","at":"2026-12-30T03:08:00Z","ids":[{"kind":"client","origin":"main_context","value":"00000000-0000-4000-8000-000000000001"}],
"fields":{"entry":{"source":"ua","relation":"same","protocol":"ws"},"attempts":[{"attempt":1,"transport":"ws","changes":{"user_agent":"changed","session":"same","thread":"unobserved"}}],
"delivery":{"capture":"full","observed_from":"2026-12-30T03:08:00Z","observed_until":"2026-12-30T03:08:08Z","first_write_ms":0,"last_write_ms":8000,"max_gap_ms":6030,"bytes_written":10860,"write_result":"success","upstream_terminal":"completed"}},
"missing_fields":[{"field":"delivery.recipient_confirmed","reason":"not_observed"}],"ws_turn":2`
const sampleReviewFirst = `{` + sampleReviewAnchor + `,
"lookup":{"status":"limit","retryable":true,"retry_when":"next_page"},
"coverage":{"effective_from":"2026-12-30T03:05:00Z","through":"2026-12-30T03:20:00Z","complete":false,"gaps":[]},
"truncated":true,"items":[{` + sampleReviewEvidence + `,` + sampleReviewRef + `,"row":{"kind":"usage","id":123}}],"next_cursor":"synthetic_next_02"}`
const sampleReviewLast = `{` + sampleReviewAnchor + `,
"lookup":{"status":"found","retryable":false},
"coverage":{"effective_from":"2026-12-30T03:05:00Z","through":"2026-12-30T03:20:00Z","complete":true,"gaps":[]},
"truncated":false,"items":[{"source_id":"edge-demo","host":"example.invalid","source":"caddy_access","at":"2026-12-30T03:08:00Z","ids":[{"kind":"client","origin":"gateway_response","value":"00000000-0000-4000-8000-000000000001"}],
"fields":{"protocol":"HTTP/2.0","remote_port":52341,"status":200,"duration_ms":8230,"size":10840},
"missing_fields":[{"field":"ws_turn","reason":"connection_only"},{"field":"bytes_read","reason":"not_recorded"}],` + sampleReviewRef + `,"row":{"kind":"usage","id":123}}]}`

const sampleReviewPartial = `{` + sampleReviewAnchor + `,
"lookup":{"status":"found","retryable":false},
"coverage":{"effective_from":"2026-12-30T03:05:00Z","through":"2026-12-30T03:20:00Z","complete":false,"gaps":[{"source_id":"edge-demo","host":"example.invalid","source":"caddy_access","reason":"rotated","certainty":"record","count":1}]},
"truncated":false,"items":[{"source_id":"edge-demo","host":"example.invalid","source":"main_summary","at":"2026-12-30T03:08:00Z","ids":[{"kind":"client","origin":"main_context","value":"00000000-0000-4000-8000-000000000001"}],
"fields":{"entry":{"source":"ua","relation":"same","protocol":"ws"},"attempts":[{"attempt":1,"transport":"ws","changes":{"user_agent":"changed","session":"same","thread":"unobserved"}}],
"delivery":{"capture":"partial","observed_from":"2026-12-30T03:08:00Z","observed_until":"2026-12-30T03:08:08Z","first_write_ms":0,"last_write_ms":8000,"max_gap_ms":6030,"bytes_written":10860,"write_result":"write_error","upstream_terminal":"unknown"}},
"missing_fields":[{"field":"delivery.recipient_confirmed","reason":"not_observed"},{"field":"delivery.upstream_terminal","reason":"partial_window"}],"ws_turn":2,
"request_ref":"q_00000000000000000000000000000002","association":{"kind":"exact","reason":"trusted_client_id","candidate_count":1,"truncated":false}}]}`

func syntheticReview(data, cursor string) (diagnosticReviewPage, error) {
	return projectDiagnosticReview(200, []byte(`{"code":0,"data":`+data+`}`), sampleReviewID, cursor, map[string]caddyGrant{
		"edge-demo": {Hosts: []string{"example.invalid"}, DiagnosticCursorVerified: true},
	})
}

func TestAICaddyDiagnosticReviewExamples(t *testing.T) {
	first, err := syntheticReview(sampleReviewFirst, "")
	if err != nil || first.cursor != "synthetic_next_02" {
		t.Fatal("first page failed")
	}
	item := first.evidence["items"].([]any)[0].(mainObject)
	raw, _ := json.Marshal(first.evidence)
	if strings.Contains(string(raw), "synthetic_next") || strings.Contains(string(raw), sampleReviewID) || item["ws_turn"] != int64(2) || mainGet(item["row"], "id") != "123" || item["unclassified"] != nil {
		t.Fatal("control values or unclassified published evidence")
	}
	for _, want := range []string{`"first_write_ms":0`, `"max_gap_ms":6030`, `"last_write_ms":8000`, `"bytes_written":10860`, `"write_result":"success"`, `"upstream_terminal":"completed"`, `"field":"delivery.recipient_confirmed","reason":"not_observed"`, `"user_agent":"changed"`, `"thread":"unobserved"`, `"retry_when":"next_page"`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("lost %s", want)
		}
	}
	last, err := syntheticReview(sampleReviewLast, first.cursor)
	if err != nil || last.cursor != "" {
		t.Fatal("last page failed")
	}
	handshake := last.evidence["items"].([]any)[0].(mainObject)
	if handshake["request_ref"] != item["request_ref"] || handshake["scope"] != "connection" || handshake["ws_turn"] != nil || mainGet(handshake["fields"], "delivery") != nil || mainGet(handshake["fields"], "size") != int64(10840) {
		t.Fatal("connection metrics attributed to a turn")
	}
	page, err := syntheticReview(sampleReviewPartial, "")
	if err != nil {
		t.Fatal("partial page rejected")
	}
	raw, _ = json.Marshal(page.evidence)
	for _, want := range []string{`"capture":"partial"`, `"reason":"rotated"`, `"reason":"partial_window"`, `"write_result":"write_error"`, `"upstream_terminal":"unknown"`, `"bytes_written":10860`} {
		if !strings.Contains(string(raw), want) {
			t.Error("lost", want)
		}
	}
	if strings.Contains(string(raw), `"row":`) {
		t.Error("invented business row")
	}
}

func TestAICaddyDiagnosticReviewEmptyAndLimited(t *testing.T) {
	empty := `{` + sampleReviewAnchor + `,"lookup":{"status":"candidate","retryable":false},"coverage":{"effective_from":"2026-12-30T03:05:00Z","complete":false,"gaps":[]},"truncated":false,"items":[]}`
	for _, state := range []string{"candidate", "conflict", "no_match", "pending", "not_covered", "expired", "unknown", "rotated", "gap", "unavailable", "timeout", "connection_open"} {
		body := strings.Replace(empty, "candidate", state, 1)
		if state == "pending" {
			body = strings.Replace(body, "elapsed", "active", 1)
			body = strings.Replace(body, `"retryable":false`, `"retryable":true,"retry_when":"after_flush"`, 1)
		}
		page, err := syntheticReview(body, "")
		if err != nil || mainGet(page.evidence["lookup"], "status") != state || len(page.evidence["items"].([]any)) != 0 || page.cursor != "" {
			t.Error("empty status lost", state)
		}
	}
	bounded := strings.Replace(sampleReviewFirst, `true,"retry_when":"next_page"`, "false", 1)
	bounded = strings.Replace(bounded, `,"next_cursor":"synthetic_next_02"`, "", 1)
	page, err := syntheticReview(bounded, "")
	if err != nil || page.cursor != "" || page.evidence["truncated"] != true || mainGet(page.evidence["lookup"], "retryable") != false {
		t.Fatal("bounded first page")
	}
	for _, broken := range []string{
		strings.Replace(empty, `"retryable":false`, `"retryable":false,"candidate_count":1`, 1),
		strings.Replace(empty, `"complete":false`, `"complete":true`, 1),
		strings.Replace(empty, `"items":[]`, `"items":[{`+sampleReviewEvidence+`,`+sampleReviewRef+`}]`, 1),
		strings.Replace(empty, `"truncated":false`, `"truncated":true`, 1),
	} {
		if _, err := syntheticReview(broken, ""); err == nil {
			t.Error("unconfirmed page included a count, evidence or a false completion")
		}
	}
	for _, reason := range []string{"ambiguous", "id_conflict"} {
		body := strings.Replace(sampleReviewLast, `"complete":true,"gaps":[]`, `"complete":false,"gaps":[{"source_id":"edge-demo","host":"example.invalid","source":"main_summary","reason":"`+reason+`","certainty":"interval"}]`, 1)
		page, err := syntheticReview(body, "")
		if err != nil || mainGet(page.evidence["coverage"], "gaps").([]any)[0].(mainObject)["reason"] != reason {
			t.Error("ambiguous part lost", reason)
		}
	}
}

func TestAICaddyDiagnosticReviewRejectsUnboundEvidence(t *testing.T) {
	for _, tc := range []struct{ name, old, replacement string }{
		{"version", `"version":2`, `"version":1`},
		{"anchor", sampleReviewID, "rv_00000000000000000000000000000002"},
		{"source", `"source_id":"edge-demo","host":"example.invalid","source":"main_summary"`, `"source_id":"other","host":"example.invalid","source":"main_summary"`},
		{"gap", `"gaps":[]`, `"gaps":[{"source_id":"edge-demo","host":"outside.invalid","source":"caddy_access","reason":"ambiguous","certainty":"interval"}]`},
		{"candidate", `"kind":"exact"`, `"kind":"candidate"`},
		{"partial_association", `"candidate_count":1`, `"candidate_count":2`},
		{"cross_window", `"state":"elapsed"`, `"state":"stopped","stopped_at":"2026-12-30T03:08:01Z"`},
		{"late_stop", `"state":"elapsed"`, `"state":"stopped","stopped_at":"2026-12-30T03:21:00Z"`},
		{"no_stop", `"state":"elapsed"`, `"state":"stopped"`},
		{"bad_time", `"observed_until":"2026-12-30T03:08:08Z"`, `"observed_until":"2026-12-30T03:07:58Z"`},
		{"missing_turn", `"ws_turn":2,`, ``},
		{"missing_recipient", `"field":"delivery.recipient_confirmed"`, `"field":"other"`},
		{"no_auth_by_ref", `"request_ref":"q_`, `"request_ref":"rv_`},
		{"wrong_source", `"source":"main_summary"`, `"source":"caddy_access"`},
		{"wrong_key", `"id":123`, `"id":9223372036854775808`},
		{"string_id", `"id":123`, `"id":"123"`},
		{"zero_id", `"id":123`, `"id":0`},
		{"zero_turn", `"ws_turn":2`, `"ws_turn":0`},
		{"wrong_domain", `"host":"example.invalid","source":"main_summary"`, `"host":"outside.invalid","source":"main_summary"`},
		{"not_exact_empty", `"status":"limit"`, `"status":"candidate"`},
		{"no_cursor", `,"next_cursor":"synthetic_next_02"`, ``},
		{"contradictory_limit", `"truncated":true`, `"truncated":false`},
		{"selector_as_cursor", "synthetic_next_02", sampleReviewID},
		{"bad_cursor", "synthetic_next_02", "plain+bad"},
		{"complete_limit", `"complete":false`, `"complete":true`},
		{"negative", `"bytes_written":10860`, `"bytes_written":-1`},
		{"too_many", `"items":[`, `"items":[` + strings.Repeat("null,", 10)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := strings.Replace(sampleReviewFirst, tc.old, tc.replacement, 1)
			if body == sampleReviewFirst || !json.Valid([]byte(body)) {
				t.Fatal("invalid mutation")
			}
			page, err := syntheticReview(body, "")
			if err == nil || page.evidence != nil || page.cursor != "" {
				t.Error("untrusted evidence passed")
			}
		})
	}
	if _, err := syntheticReview(sampleReviewFirst, "synthetic_next_02"); err == nil {
		t.Error("replayed cursor")
	}
}

func TestAICaddyDiagnosticReviewDisclosures(t *testing.T) {
	body := strings.Replace(sampleReviewFirst, `"id":123`, `"id":9223372036854775807`, 1)
	body = strings.Replace(body, `"capture":"full"`, `"recipient_confirmed":true,"raw":"synthetic-private","capture":"full"`, 1)
	body = strings.Replace(body, `"source":"ua"`, `"subagent":false,"source":"ua"`, 1)
	page, err := syntheticReview(body, "")
	if err != nil {
		t.Fatal("valid observations lost")
	}
	encoded, _ := json.Marshal(page.evidence)
	if strings.Contains(string(encoded), "synthetic-private") || strings.Contains(string(encoded), `"recipient_confirmed":`) || !strings.Contains(string(encoded), `"id":"9223372036854775807"`) || !strings.Contains(string(encoded), `"subagent":false`) {
		t.Fatal("unobserved receipt asserted, private value present or exact business id lost")
	}
}

func TestAICaddyDiagnosticReviewPageBoundary(t *testing.T) {
	replace := func(in, old, value string) string {
		t.Helper()
		s := strings.Replace(in, old, value, 1)
		if s == in || !json.Valid([]byte(s)) {
			t.Fatal("invalid page mutation")
		}
		return s
	}
	usage := `{"source_id":"edge-demo","host":"example.invalid","source":"main_usage","at":"2026-12-30T03:08:00Z","ids":[],"fields":{"first_token_ms":0,"request_observation":{"ws_turn":2,"input_items":0,"history_replay":false}},"missing_fields":[],"ws_turn":2,` + sampleReviewRef + `,"row":{"kind":"usage","id":123}}`
	failure := replace(usage, "main_usage", "main_error")
	failure = replace(failure, `"kind":"usage","id":123`, `"kind":"error","id":128`)
	failure = replace(failure, `"input_items":0`, `"failure_stage":"ws_write","failure_kind":"write_error"`)
	mixed := replace(sampleReviewFirst, `"items":[`, `"items":[`+usage+","+failure+",")
	page, err := syntheticReview(mixed, "")
	if err != nil || len(page.evidence["items"].([]any)) != 3 {
		t.Fatal("usage/error mixed evidence was lost")
	}
	raw, _ := json.Marshal(page.evidence)
	if !strings.Contains(string(raw), `"failure_stage":"ws_write"`) || !strings.Contains(string(raw), `"history_replay":false`) || !strings.Contains(string(raw), `"first_token_ms":0`) {
		t.Fatal("streaming evidence was lost")
	}
	crossTurn := strings.ReplaceAll(usage, `"ws_turn":2`, `"ws_turn":3`)
	separate, err := syntheticReview(replace(sampleReviewFirst, `"items":[`, `"items":[`+crossTurn+","), "")
	if err != nil || mainGet(separate.evidence["items"].([]any)[0], "ws_turn") != int64(3) || mainGet(separate.evidence["items"].([]any)[1], "ws_turn") != int64(2) {
		t.Fatal("distinct valid turns were lost")
	}
	for _, body := range []string{

		replace(mixed, `"source":"main_error"`, `"source":"main_usage"`),
		replace(mixed, `"host":"example.invalid","source":"main_error"`, `"host":"unauthorized.invalid","source":"main_error"`),
		replace(mixed, `"request_ref":"q_00000000000000000000000000000001"`, `"request_ref":"bad"`),
	} {
		if got, err := syntheticReview(body, ""); err == nil || got.evidence != nil || got.cursor != "" {
			t.Error("inconsistent page returned evidence")
		}
	}
	ten := replace(sampleReviewFirst, `"items":[`, `"items":[`+strings.Repeat(usage+",", 9))
	if _, err := syntheticReview(ten, ""); err != nil {
		t.Error("ten-item page rejected")
	}
	oversize := replace(ten, `"items":[`, `"items":[`+usage+",")
	if _, err := syntheticReview(oversize, ""); err == nil {
		t.Error("eleven-item page accepted")
	}
	if _, err := syntheticReview(sampleReviewFirst+strings.Repeat(" ", 1<<20), ""); err == nil {
		t.Error("exceeded page byte budget")
	}
}

func TestAICaddyDiagnosticReviewGrantAndEnvelope(t *testing.T) {
	response := []byte(`{"code":0,"data":` + sampleReviewFirst + `}`)
	grant := map[string]caddyGrant{"edge-demo": {Hosts: []string{"example.invalid"}, DiagnosticCursorVerified: true}}
	for _, id := range []string{"", sampleReviewID + "\n", strings.ToUpper(sampleReviewID), sampleReviewID + " ", sampleReviewID[1:], sampleReviewID + "0"} {
		raw := strings.ReplaceAll(string(response), sampleReviewID, strings.TrimSpace(id))
		if _, err := projectDiagnosticReview(200, []byte(raw), id, "", grant); err == nil {
			t.Error("bad locator accepted")
		}
	}
	if _, err := projectDiagnosticReview(200, response, "rv_00000000000000000000000000000002", "", grant); err == nil {
		t.Error("response for a different, well-formed locator was accepted")
	}
	for status, hint := range map[int]string{302: "", 400: "复查号", 401: "身份", 403: "未授权", 404: "未授权", 409: "第一页", 503: "稍后"} {
		page, err := projectDiagnosticReview(status, response, sampleReviewID, "", grant)
		if err == nil || !strings.Contains(err.Error(), hint) || page.cursor != "" || page.evidence != nil {
			t.Error("HTTP error exposed evidence or lost fixed reason", status)
		}
	}
	for _, status := range []string{"400", "401", "403", "404", "409", "503"} {
		body := `{"code":` + status + `,"message":"synthetic-private","data":` + sampleReviewFirst + `}`
		page, err := projectDiagnosticReview(200, []byte(body), sampleReviewID, "", grant)
		if err == nil || strings.Contains(err.Error(), "synthetic-private") || page.evidence != nil || page.cursor != "" {
			t.Error("business denial returned evidence", status)
		}
	}
	for _, bad := range []string{
		`{"code":0,"data":` + sampleReviewFirst + `}{ }`,
		`{"code":"0","data":` + sampleReviewFirst + `}`,
		`{"code":0,"data":` + strings.Replace(sampleReviewFirst, `"first_write_ms":0`, `"first_write_ms":8001`, 1) + `}`,
		`{"code":0,"data":` + strings.Replace(sampleReviewFirst, `"ws_turn":2`, `"ws_turn":2,"attempt":0`, 1) + `}`,
	} {
		if page, err := projectDiagnosticReview(200, []byte(bad), sampleReviewID, "", grant); err == nil || page.evidence != nil {
			t.Error("malformed page accepted")
		}
	}
	for _, restricted := range []map[string]caddyGrant{nil, {"edge-demo": {Hosts: []string{"outside.invalid"}}}, {"edge-demo": {Hosts: []string{"example.invalid"}}}} {
		if page, err := projectDiagnosticReview(200, response, sampleReviewID, "", restricted); err == nil || page.cursor != "" || page.evidence != nil {
			t.Error("unverified grant or cursor returned evidence")
		}
	}
}

func TestAICaddyDiagnosticReviewUnobservedValues(t *testing.T) {
	single := strings.Replace(sampleReviewFirst, `"max_gap_ms":6030,`, "", 1)
	single = strings.Replace(single, `"last_write_ms":8000`, `"last_write_ms":0`, 1)
	single = strings.Replace(single, `"missing_fields":[`, `"missing_fields":[{"field":"delivery.max_gap_ms","reason":"not_observed"},`, 1)
	page, err := syntheticReview(single, "")
	if err != nil {
		t.Fatal("single successful write")
	}
	raw, _ := json.Marshal(page.evidence)
	if strings.Contains(string(raw), `"max_gap_ms":`) || !strings.Contains(string(raw), `"field":"delivery.max_gap_ms","reason":"not_observed"`) {
		t.Error("invented an interval between writes")
	}
	for _, reason := range []string{"not_enabled", "not_observed", "not_recorded", "not_applicable", "invalid", "truncated", "expired", "partial_window", "filtered"} {
		src := strings.Replace(sampleReviewLast, `"source":"caddy_access"`, `"source":"main_summary"`, 1)
		src = strings.Replace(src, `"fields":{"protocol":"HTTP/2.0","remote_port":52341,"status":200,"duration_ms":8230,"size":10840}`, `"fields":{"gateway_status":200,"elapsed_ms":null}`, 1)
		src = strings.Replace(src, `{"field":"ws_turn","reason":"connection_only"},{"field":"bytes_read","reason":"not_recorded"}`, `{"field":"delivery","reason":"`+reason+`"}`, 1)
		page, err := syntheticReview(src, "")
		if err != nil {
			t.Error("missing delivery rejected", reason)
			continue
		}
		item := page.evidence["items"].([]any)[0].(mainObject)
		projected := item["fields"].(mainObject)
		v, provided := projected["elapsed_ms"]
		if v != nil || !provided || len(projected) != 2 || mainGet(item["missing_fields"].([]mainObject)[0], "reason") != reason {
			t.Error("unobserved metrics filled", reason)
		}
	}
}

func TestAICaddyDiagnosticReviewFrozenBlockers(t *testing.T) {
	usage := `{"source_id":"edge-demo","host":"example.invalid","source":"main_usage","at":"2026-12-30T03:08:00Z","ids":[],"fields":{"request_observation":{"ws_turn":3}},"missing_fields":[],` + sampleReviewRef + `}`
	t.Run("nested_turn", func(t *testing.T) {
		body := strings.Replace(sampleReviewFirst, `"items":[`, `"items":[`+usage+",", 1)
		page, err := syntheticReview(body, "")
		if err != nil || mainGet(page.evidence["items"].([]any)[0], "ws_turn") != int64(3) || mainGet(page.evidence["items"].([]any)[1], "ws_turn") != int64(2) {
			t.Error("nested observations must be grouped by their own turn")
		}
		bad := strings.Replace(body, `"missing_fields":[]`, `"missing_fields":[],"ws_turn":2`, 1)
		page, err = syntheticReview(bad, "")
		if err != nil || len(page.evidence["items"].([]any)) != 1 || mainGet(page.evidence["coverage"], "complete") != false || mainGet(page.evidence["items"].([]any)[0], "source") != "main_summary" {
			t.Error("conflicting row must be excluded, keeping the authorized turn")
		}
	})
	for _, control := range []string{sampleReviewID, "synthetic_next_02", "synthetic_previous"} {
		body := strings.Replace(sampleReviewFirst, "00000000-0000-4000-8000-000000000001", control, 1)
		if page, err := syntheticReview(body, "synthetic_previous"); err == nil || page.evidence != nil || page.cursor != "" {
			t.Error("control value collision survived")
		}
	}
	for _, reason := range []string{"ambiguous", "id_conflict", "rotated"} {
		body := strings.Replace(sampleReviewPartial, `"reason":"rotated","certainty":"record","count":1`, `"reason":"`+reason+`","certainty":"record","count":0`, 1)
		page, err := syntheticReview(body, "")
		if err != nil {
			t.Fatal("gap projection failed")
		}
		gap := mainGet(page.evidence["coverage"], "gaps").([]any)[0].(mainObject)
		_, count := gap["count"]
		if count != (reason == "rotated") || count && gap["count"] != int64(0) {
			t.Error("gap count disclosure", reason)
		}
	}
}
