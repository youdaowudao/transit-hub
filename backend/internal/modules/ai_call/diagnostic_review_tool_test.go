package ai_call

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"transithub/backend/internal/modules/upstream"
)

const reviewEndpoint = "/api/ai/request-review"
const reviewQuery = `{"workspaceId":"fixture-workspace","review_id":"` + sampleReviewID + `"}`

type reviewFixture struct {
	calls int
	read  func(*http.Request) (*http.Response, error)
}

func (fixture *reviewFixture) RoundTrip(req *http.Request) (*http.Response, error) {
	fixture.calls++
	return fixture.read(req)
}

func reviewReply(status int, data string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Cache-Control": {"no-store"}, "Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"code":0,"data":` + data + `}`))}
}

func reviewSetup(t *testing.T) (*Service, *memoryStore, *reviewFixture, *http.ServeMux) {
	t.Helper()
	s, store, _, mux := mainFixtureService()
	configureCaddyFixture(t, s, "")
	g := &s.caddy.sources[0].Grants[0]
	g.DiagnosticSourceID = "edge-demo"
	g.Hosts = []string{"example.invalid"}
	g.DiagnosticOrigin = "https://main.example.test"
	g.DiagnosticCursorVerified = true
	g.DiagnosticReviewEnabled = true
	f := &reviewFixture{}
	s.reviewTransport = func(workspace string) (http.RoundTripper, error) {
		if workspace != fixtureOwner.WorkspaceID {
			t.Fatal("unbound workspace")
		}
		return f, nil
	}
	mainEnable(t, mux, diagnosticGrant)
	return s, store, f, mux
}

func TestAIReviewToolPages(t *testing.T) {
	service, _, fixture, mux := reviewSetup(t)
	fixture.read = func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != "https://main.example.test"+upstream.RequestDiagnosticPath+"/review" || r.Method != "GET" || r.Body != nil || r.Header.Get("Cache-Control") != "no-store" || len(r.Header.Values("X-Request-Diagnostics-Review")) != 1 || r.Header.Get("X-Request-Diagnostics-Review") != sampleReviewID || r.Header.Get("Authorization") != "Bearer synthetic-user" {
			t.Fatal("fixed route, no-store, selector or original subject lost")
		}
		cursor := r.Header.Values("X-Request-Diagnostics-Cursor")
		if fixture.calls == 1 && len(cursor) == 0 {
			return reviewReply(200, sampleReviewFirst), nil
		}
		if fixture.calls == 2 && len(cursor) == 1 && cursor[0] == "synthetic_next_02" {
			return reviewReply(200, sampleReviewLast), nil
		}
		t.Fatal("unexpected extra fetch or wrong page")
		return nil, nil
	}
	get := func(body string) mainObject {
		w := request(mux, "POST", reviewEndpoint, body, fixtureIP, false)
		if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || strings.Contains(w.Body.String(), "synthetic_next") || strings.Contains(w.Body.String(), sampleReviewID) || strings.Contains(w.Body.String(), "synthetic-user") {
			t.Fatalf("bad AI review response, status %d", w.Code)
		}
		var result mainObject
		if json.Unmarshal(w.Body.Bytes(), &result) != nil {
			t.Fatal("response format")
		}
		return result
	}
	first := get(reviewQuery)
	ref := caddyString(mainGet(first["page"], "recheck"))
	if !validPageRef(ref) || mainGet(mainGet(first["diagnostic"], "lookup"), "status") != "limit" || mainGet(mainGet(first["data"].([]any)[0], "fields"), "delivery") == nil {
		t.Fatal("lost evidence or continuation")
	}
	next := strings.TrimSuffix(reviewQuery, "}") + `,"recheck":"` + ref + `"}`
	wrong := strings.Replace(next, sampleReviewID, "rv_00000000000000000000000000000003", 1)
	if w := request(mux, "POST", reviewEndpoint, wrong, fixtureIP, false); w.Code != 409 || fixture.calls != 1 {
		t.Error("cross-review page admitted")
	}
	last := get(next)
	if mainGet(last["page"], "has_more") != false || mainGet(last["data"].([]any)[0], "scope") != "connection" || len(service.caddy.ranges.files) != 0 || fixture.calls != 2 {
		t.Error("connection or private pagination broken")
	}
}

func TestAIReviewToolGate(t *testing.T) {
	s, _, f, mux := reviewSetup(t)
	f.read = func(*http.Request) (*http.Response, error) { return reviewReply(200, sampleReviewFirst), nil }
	for _, bad := range []string{`,"user_id":1`, `,"error_id":1`, `,"start_time":123`, `,"host":"example.invalid"`, `,"cursor":"X"`, `,"review_id":"` + sampleReviewID + `"`} {
		body := strings.TrimSuffix(reviewQuery, "}") + bad + "}"
		if w := request(mux, "POST", reviewEndpoint, body, fixtureIP, false); w.Code < 400 {
			t.Error("untrusted selector accepted")
		}
	}
	for _, tc := range []struct {
		ip    string
		admin bool
	}{{wrongIP, false}, {fixtureIP, true}} {
		if w := request(mux, "POST", reviewEndpoint, reviewQuery, tc.ip, tc.admin); w.Code != 403 {
			t.Error("unauthorized caller", w.Code)
		}
	}
	g := &s.caddy.sources[0].Grants[0]
	g.DiagnosticReviewEnabled = false
	if w := request(mux, "POST", reviewEndpoint, reviewQuery, fixtureIP, false); w.Code != 503 {
		t.Error("switch disabled", w.Code)
	}
	g.DiagnosticReviewEnabled = true
	s.reviewTransport = nil
	if w := request(mux, "POST", reviewEndpoint, reviewQuery, fixtureIP, false); w.Code != 503 {
		t.Error("missing identity", w.Code)
	}
	if f.calls != 0 {
		t.Fatal("unapproved read")
	}

}

func TestAIReviewToolFailClosed(t *testing.T) {
	for _, gate := range []string{"ordinary-session", "details", "main", "caddy", "channel", "multi-host", "unbound", "identity", "source", "subject", "host", "revoked", "controller", "no-store", "redirect", "oversize", "raw", "snapshot", "forbidden", "not-visible", "no-continuation"} {
		t.Run(gate, func(t *testing.T) {
			service, store, f, mux := reviewSetup(t)
			grant := &service.caddy.sources[0].Grants[0]
			before := true
			switch gate {
			case "details":
				store.mainDetailsOrigin = ""
			case "main":
				store.mainAllowed = false
			case "caddy":
				store.caddyAllowed = false
			case "multi-host":
				grant.Hosts = append(grant.Hosts, "other.invalid")
			case "unbound":
				grant.DiagnosticSourceID = ""
			case "channel":
				grant.DiagnosticReviewEnabled = false
			case "identity":
				service.reviewTransport = nil
			case "source":
				grant.DiagnosticOrigin = "https://outside.example.test"
			case "subject":
				service.upstreamRead.platform.(*mainFixture).origin = "https://outside.example.test"
			case "no-continuation":
				grant.DiagnosticCursorVerified = false
				before = false
			case "ordinary-session":
			default:
				before = false
			}
			f.read = func(r *http.Request) (*http.Response, error) {
				switch gate {
				case "host":
					return reviewReply(200, strings.ReplaceAll(sampleReviewFirst, "example.invalid", "outside.invalid")), nil
				case "revoked":
					store.mainAllowed = false
				case "controller":
					service.caddy.pages.grantChanged(fixtureOwner.UserID, fixtureOwner.WorkspaceID)
				case "no-store":
					v := reviewReply(200, sampleReviewFirst)
					v.Header.Del("Cache-Control")
					return v, nil
				case "redirect":
					v := reviewReply(302, sampleReviewFirst)
					v.Header.Set("Location", "https://other.invalid")
					return v, nil
				case "oversize":
					return reviewReply(200, sampleReviewFirst+strings.Repeat(" ", 1<<20)), nil
				case "raw":
					return reviewReply(200, strings.Replace(sampleReviewFirst, "00000000-0000-4000-8000-000000000001", sampleReviewID, 1)), nil
				case "snapshot":
					return reviewReply(409, "synthetic-private"), nil
				case "forbidden":
					return reviewReply(403, "synthetic-private"), nil
				case "not-visible":
					return reviewReply(404, "synthetic-private"), nil
				}
				return reviewReply(200, sampleReviewFirst), nil
			}
			result := request(mux, "POST", reviewEndpoint, reviewQuery, fixtureIP, gate == "ordinary-session")
			if result.Code < 400 || before && f.calls != 0 || !before && f.calls != 1 || !strings.Contains(result.Header().Get("Cache-Control"), "no-store") || len(service.caddy.pages.pages) != 0 {
				t.Fatalf("gate status=%d reads=%d or page leaked", result.Code, f.calls)
			}
			for _, field := range []string{"synthetic", "candidate_count", "main_summary", "gateway_response", "bytes_written", "review_id", "page-", "request_ref", sampleReviewID} {
				if strings.Contains(result.Body.String(), field) {
					t.Error("evidence or private detail in denial")
				}
			}
		})
	}
}

func TestAIReviewToolDenialClearsContinuation(t *testing.T) {
	for _, which := range []string{"main", "generation", "expired", "denied", "timeout", "business_denied", "business_expired", "business_outage", "complete"} {
		t.Run(which, func(t *testing.T) {
			s, store, f, mux := reviewSetup(t)
			f.read = func(r *http.Request) (*http.Response, error) {
				if f.calls == 1 {
					return reviewReply(200, sampleReviewFirst), nil
				}
				switch which {
				case "business_denied", "business_expired", "business_outage":
					reply := reviewReply(200, sampleReviewLast)
					code := map[string]string{"business_denied": "403", "business_expired": "409", "business_outage": "503"}[which]
					reply.Body = io.NopCloser(strings.NewReader(`{"code":` + code + `,"message":"synthetic-private","data":` + sampleReviewLast + `}`))
					return reply, nil
				case "denied":
					return reviewReply(403, "synthetic-private"), nil
				case "expired":
					return reviewReply(409, "synthetic-private"), nil
				case "timeout":
					return reviewReply(503, "synthetic-private"), nil
				}
				return reviewReply(200, sampleReviewLast), nil
			}
			w := request(mux, "POST", reviewEndpoint, reviewQuery, fixtureIP, false)
			var first mainObject
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &first) != nil {
				t.Fatal("first page")
			}
			next := strings.TrimSuffix(reviewQuery, "}") + `,"recheck":"` + caddyString(mainGet(first["page"], "recheck")) + `"}`
			switch which {
			case "main":
				store.mainAllowed = false
			case "generation":
				s.caddy.pages.grantChanged(fixtureOwner.UserID, fixtureOwner.WorkspaceID)
			}
			w = request(mux, "POST", reviewEndpoint, next, fixtureIP, false)
			if which == "business_expired" && w.Code != 409 || which == "business_denied" && w.Code != 403 || strings.Contains(w.Body.String(), "synthetic-private") {
				t.Error("business denial lost its safe HTTP equivalent", w.Code)
			}
			if which == "timeout" || which == "business_outage" {
				if w.Code != 503 || len(s.caddy.pages.pages) != 1 {
					t.Error("legitimate retry lost")
				}
				return
			}
			if which == "complete" && w.Code != 200 || which != "complete" && w.Code < 400 || len(s.caddy.pages.pages) != 0 {
				t.Error("retained denied, stale or exhausted continuation", w.Code)
			}
			if (which == "main" || which == "generation") && f.calls != 1 {
				t.Error("unnecessary network read")
			}
		})
	}
}

func TestAIReviewToolNoOrdinaryRoute(t *testing.T) {
	_, _, f, mux := reviewSetup(t)
	for _, entry := range []struct{ path, body string }{
		{"/api/ai/caddy-query", `{"queries":[{"id":"q","view":"request","filters":{"review_id":"` + sampleReviewID + `"}}]}`},
		{"/api/ai/main-query", `{"queries":[{"id":"q","type":"ops","view":"review","filters":{"review_id":"` + sampleReviewID + `"}}]}`},
		{reviewEndpoint + "?review_id=" + sampleReviewID, reviewQuery},
	} {
		w := request(mux, "POST", entry.path, entry.body, fixtureIP, false)
		if f.calls != 0 || strings.Contains(w.Body.String(), sampleReviewID) || strings.Contains(w.Body.String(), "bytes_written") {
			t.Error("ordinary tool or query-string selected review")
		}
	}
}

// Actual response.Success envelopes supplied by the main site's synthetic
// TestPublishedReviewPages run. No external checkout or server is necessary.
func TestAIReviewToolPublishedPages(t *testing.T) {
	raw, err := os.ReadFile("testdata/diagnostic_review_samples.json")
	if err != nil || fmt.Sprintf("%x", sha256.Sum256(raw)) != "1a079b8feb846905170c15439f49022c42e669a92aa2eb119a162705082d4d05" {
		t.Fatal("frozen review fixture digest")
	}
	var bodies []json.RawMessage
	if json.Unmarshal(raw, &bodies) != nil || len(bodies) != 5 {
		t.Fatal("five published examples required")
	}
	service, _, f, mux := reviewSetup(t)
	service.caddy.sources[0].Grants[0].DiagnosticSourceID = "edge"
	const locator = "rv_00000000000000000000000000000001"
	body := strings.Replace(reviewQuery, sampleReviewID, locator, 1)
	var cursor, ref string
	var decoded mainObject
	if json.Unmarshal(bodies[1], &decoded) != nil {
		t.Fatal("first data")
	}
	cursor = caddyString(mainGet(decoded["data"], "next_cursor"))
	f.read = func(r *http.Request) (*http.Response, error) {
		idx := f.calls - 1
		if idx >= len(bodies) || r.Method != http.MethodGet || r.Body != nil || r.URL.Path != "/api/v1/admin/ops/request-diagnostics/review" || r.URL.RawQuery != "" || len(r.Header.Values("X-Request-Diagnostics-Review")) != 1 || r.Header.Get("X-Request-Diagnostics-Review") != locator {
			t.Fatal("unexpected method, route or selector")
		}
		markers := r.Header.Values("X-Request-Diagnostics-Cursor")
		if idx == 2 && (len(markers) != 1 || markers[0] != cursor) || idx != 2 && len(markers) > 0 {
			t.Fatal("continuation must use exactly the server page boundary")
		}
		out := reviewReply(200, "")
		out.Header.Set("Content-Type", "application/json; charset=utf-8")
		out.Body = io.NopCloser(bytes.NewReader(bodies[idx]))
		return out, nil
	}
	reqRefs := map[string]bool{}
	for i, want := range []struct {
		status    string
		count     int
		more, cut bool
	}{
		{"pending", 0, false, false}, {"limit", 3, true, true}, {"found", 1, false, false}, {"limit", 3, false, true}, {"limit", 3, true, true},
	} {
		input := body
		if i == 2 {
			input = strings.TrimSuffix(body, "}") + `,"recheck":"` + ref + `"}`
		}
		w := request(mux, "POST", reviewEndpoint, input, fixtureIP, false)
		if w.Code != 200 {
			var problem mainObject
			_ = json.Unmarshal(w.Body.Bytes(), &problem)
			t.Fatalf("first refused page %d HTTP=%d stage=%v", i+1, w.Code, problem["step"])
		}
		var answer mainObject
		d := json.NewDecoder(w.Body)
		d.UseNumber()
		if d.Decode(&answer) != nil {
			t.Fatal("undecodable reply")
		}
		evidence := answer["diagnostic"].(mainObject)
		items := answer["data"].([]any)
		lookup := evidence["lookup"]
		paging := answer["page"]
		hasPage := mainGet(paging, "has_more") == true
		if f.calls != i+1 || mainGet(lookup, "status") != want.status || len(items) != want.count || hasPage != want.more || evidence["truncated"] != want.cut || mainGet(evidence["coverage"], "complete") != false {
			t.Fatalf("page %d wrong state/continuation/coverage", i+1)
		}
		if i == 0 && (mainGet(lookup, "retry_when") != "after_flush" || mainGet(lookup, "retryable") != true) || i == 3 && mainGet(lookup, "retryable") != false {
			t.Fatal("pending or non-continuable limit lost")
		}
		if i == 1 {
			ref = caddyString(mainGet(paging, "recheck"))
			if !validPageRef(ref) {
				t.Fatal("no local reference")
			}
		}
		for j, item := range items {
			key := caddyString(mainGet(item, "request_ref"))
			if i == 1 || i == 2 {
				if reqRefs[key] || !reviewRequestPattern.MatchString(key) {
					t.Error("page overlap or missing request_ref")
				}
				reqRefs[key] = true
			}
			delivery := mainGet(mainGet(item, "fields"), "delivery")
			if mainGet(delivery, "first_write_ms") != json.Number("0") || mainGet(delivery, "bytes_written") != json.Number("32") || mainGet(delivery, "write_result") != "success" || mainGet(delivery, "upstream_terminal") != "completed" || mainGet(delivery, "max_gap_ms") != nil || mainGet(delivery, "recipient_confirmed") != nil {
				t.Errorf("page %d item %d lost measured or unobserved value", i+1, j+1)
			}
			if i == 4 && j == 0 {
				if mainGet(mainGet(item, "row"), "id") != "123" || mainGet(mainGet(item, "row"), "kind") != "usage" {
					t.Error("authorized row lost")
				}
			} else if mainGet(item, "row") != nil {
				t.Error("invented business row")
			}
		}
		out, _ := json.Marshal(answer)
		if bytes.Contains(out, []byte(locator)) || bytes.Contains(out, []byte(cursor)) || bytes.Contains(out, []byte("next_cursor")) || bytes.Contains(out, []byte("review_id")) || bytes.Contains(out, []byte("unclassified")) {
			t.Error("control echo or a published field dropped", i+1)
		}
	}
	if len(reqRefs) != 4 || f.calls != 5 {
		t.Error("snapshot page boundary or GET count")
	}
}

func TestAIReviewToolCursorPrivateOnTransport(t *testing.T) {
	_, _, f, mux := reviewSetup(t)
	f.read = func(r *http.Request) (*http.Response, error) {
		if f.calls == 1 {
			return reviewReply(200, sampleReviewFirst), nil
		}
		business := strings.Replace(sampleReviewLast, "00000000-0000-4000-8000-000000000001", "synthetic_next_02", 1)
		return reviewReply(200, business), nil
	}
	w := request(mux, "POST", reviewEndpoint, reviewQuery, fixtureIP, false)
	var first mainObject
	if json.Unmarshal(w.Body.Bytes(), &first) != nil {
		t.Fatal("fixture first page")
	}
	ref := caddyString(mainGet(first["page"], "recheck"))
	next := strings.TrimSuffix(reviewQuery, "}") + `,"recheck":"` + ref + `"}`
	w = request(mux, "POST", reviewEndpoint, next, fixtureIP, false)
	if w.Code != 502 || strings.Contains(w.Body.String(), "synthetic_next") || strings.Contains(w.Body.String(), "client") || f.calls != 2 {
		t.Fatal("collision entered the tool response")
	}
	w = request(mux, "POST", reviewEndpoint, next, fixtureIP, false)
	if w.Code != 409 || f.calls != 2 {
		t.Fatal("collision page was cached")
	}
}
