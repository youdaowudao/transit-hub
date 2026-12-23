package ai_call

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"transithub/backend/internal/modules/upstream"
)

const caddyFixtureWindow = `"start_time":"2026-12-21T07:00:00Z","end_time":"2026-12-21T07:30:00Z"`

type caddyTestPage struct {
	Cursor  string `json:"next_cursor"`
	HasMore bool   `json:"has_more"`
}

type caddyTestAggregate struct {
	Total  int            `json:"total"`
	Status map[string]int `json:"status_counts"`
	P50    float64        `json:"p50_ms"`
	P95    float64        `json:"p95_ms"`
}

func caddyAggregate(t *testing.T, payload []byte) caddyTestAggregate {
	t.Helper()
	var response struct {
		Results []struct {
			Aggregate caddyTestAggregate `json:"aggregate"`
		} `json:"results"`
	}
	if err := json.Unmarshal(payload, &response); err != nil || len(response.Results) != 1 {
		t.Fatalf("aggregate missing: %v %s", err, payload)
	}
	return response.Results[0].Aggregate
}

func caddyPage(t *testing.T, payload []byte) caddyTestPage {
	t.Helper()
	var response struct {
		Results []struct {
			Page caddyTestPage `json:"page"`
		} `json:"results"`
	}
	if err := json.Unmarshal(payload, &response); err != nil || len(response.Results) != 1 || !response.Results[0].Page.HasMore || response.Results[0].Page.Cursor == "" {
		t.Fatalf("pagination missing: %v %s", err, payload)
	}
	return response.Results[0].Page
}

func configureCaddyFixture(t *testing.T, service *Service, rows string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "api-access.log")
	if err := os.WriteFile(path, []byte(rows), 0600); err != nil {
		t.Fatal(err)
	}
	config, err := json.Marshal([]any{map[string]any{
		"id": "edge", "name": "Fixture edge", "accessFile": path,
		"grants": []any{map[string]any{"workspaceId": fixtureOwner.WorkspaceID, "hosts": []string{"api.example.test"}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	// Call the public configuration entry when the feature is present, so the
	// same test shows the missing business behavior on the pre-feature baseline.
	service.SetCaddySources(string(config))
	return path
}

func TestAICaddyRotationPaginationAndPermissionIndependence(t *testing.T) {
	service, store, _, mux := mainFixtureService()
	path := configureCaddyFixture(t, service, `{"ts":1797836700,"request":{"host":"api.example.test","method":"POST","uri":"/v1/messages","remote_ip":"192.0.2.30"},"status":200,"duration":2,"size":10}
`)
	archived, err := os.Create(filepath.Join(filepath.Dir(path), "api-access-previous.log.gz"))
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(archived)
	if _, err := gz.Write([]byte(`{"ts":1797836600,"request":{"host":"api.example.test","method":"GET","uri":"/v1/models","remote_ip":"192.0.2.31"},"status":404,"duration":0.5,"size":12}
`)); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := archived.Close(); err != nil {
		t.Fatal(err)
	}
	config, _ := json.Marshal([]any{map[string]any{
		"id": "edge", "name": "Fixture edge", "accessFile": path, "rotationGlob": "api-access-*.log.gz",
		"grants": []any{map[string]any{"workspaceId": fixtureOwner.WorkspaceID, "hosts": []string{"api.example.test"}}},
	}})
	service.SetCaddySources(string(config))
	mainEnable(t, mux, `{"workspaceId":"fixture-workspace","caddyReadEnabled":true,"allowedIp":"192.0.2.10"}`)
	if store.mainAllowed || store.allowed || store.readAllowed {
		t.Fatal("Caddy log permission enabled a different feature")
	}
	body := func(cursor string) string {
		token := ""
		if cursor != "" {
			x, _ := json.Marshal(cursor)
			token = ",\"cursor\":" + string(x)
		}
		return `{"queries":[{"id":"access","view":"access","filters":{` + caddyFixtureWindow + `,"page_size":1` + token + `}}]}`
	}
	w := request(mux, "POST", "/api/ai/caddy-query", body(""), fixtureIP, false)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "/v1/messages") || strings.Contains(w.Body.String(), "192.0.2.31") {
		t.Fatalf("first page: %d %s", w.Code, w.Body)
	}
	cursor := caddyPage(t, w.Body.Bytes()).Cursor
	w = request(mux, "POST", "/api/ai/caddy-query", body(cursor), fixtureIP, false)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "/v1/models") || strings.Contains(w.Body.String(), "192.0.2.30") {
		t.Fatalf("rotation second page: %d %s", w.Code, w.Body)
	}
	if err := os.Rename(path, filepath.Join(filepath.Dir(path), "api-access-rotated.log")); err != nil {
		t.Fatal(err)
	}
	w = request(mux, "POST", "/api/ai/caddy-query", body(""), fixtureIP, false)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "/v1/models") || !strings.Contains(w.Body.String(), `"status":"partial"`) {
		t.Fatalf("history should remain queryable while active file is absent: %d %s", w.Code, w.Body)
	}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	w = request(mux, "POST", "/api/ai/caddy-query", body(cursor), fixtureIP, false)
	if strings.Contains(w.Body.String(), "192.0.2.31") || !strings.Contains(w.Body.String(), "第一页") {
		t.Fatalf("rotation did not invalidate pagination: %d %s", w.Code, w.Body)
	}
	mainEnable(t, mux, `{"workspaceId":"fixture-workspace","caddyReadEnabled":false,"allowedIp":"192.0.2.10"}`)
	if w := request(mux, "POST", "/api/ai/caddy-query", body(""), fixtureIP, false); w.Code != 403 {
		t.Fatalf("revoked Caddy permission: %d", w.Code)
	}
}

func TestAICaddyHistoricalRangeReusePreservesCoverageAndPages(t *testing.T) {
	service, _, _, mux := mainFixtureService()
	row := func(stamp int64, status int, host string) string {
		return fmt.Sprintf(`{"ts":%d,"request":{"host":%q,"method":"POST","uri":"/v1/messages"},"status":%d,"duration":0.5,"size":12}`+"\n", stamp, host, status)
	}
	const host = "api.example.test"
	// The old rotation's filename is later than its real records. The other
	// rotation is out of timestamp order, including a matching middle line.
	current := row(1797836700, 200, host)
	path := configureCaddyFixture(t, service, current)
	historical := filepath.Join(filepath.Dir(path), "api-access-2026-12-21T06-00-00.000.log.gz")
	archive := func(path, content string) {
		t.Helper()
		file, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		zip := gzip.NewWriter(file)
		if _, err := zip.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
		if err := zip.Close(); err != nil {
			t.Fatal(err)
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
	}
	past := strings.Repeat(row(1797830000, 400, host), 2000)
	archive(historical, past+row(1797836750, 503, "other.example.test"))
	rotated := filepath.Join(filepath.Dir(path), "api-access-2026-12-21T06-30-00.000.log")
	rotation := row(1797830050, 400, host) + row(1797836600, 502, host) + row(1797830100, 400, host)
	if err := os.WriteFile(rotated, []byte(rotation), 0600); err != nil {
		t.Fatal(err)
	}
	config, _ := json.Marshal([]any{map[string]any{
		"id": "edge", "name": "Fixture edge", "accessFile": path, "rotationGlob": "api-access-*.log*",
		"grants": []any{map[string]any{"workspaceId": fixtureOwner.WorkspaceID, "hosts": []string{host}}},
	}})
	service.SetCaddySources(string(config))
	mainEnable(t, mux, `{"workspaceId":"fixture-workspace","caddyReadEnabled":true,"allowedIp":"192.0.2.10"}`)
	// Only archives older than the filesystem timestamp tick are reusable.
	time.Sleep(2 * time.Second)
	query := func(cursor string) caddyQueryResult {
		t.Helper()
		body := `{"queries":[{"id":"range","view":"access","filters":{` + caddyFixtureWindow + `,"group_by":"status","page_size":1`
		if cursor != "" {
			body += `,"cursor":` + strconv.Quote(cursor)
		}
		w := request(mux, "POST", "/api/ai/caddy-query", body+`}}]}`, fixtureIP, false)
		var response struct {
			Results []caddyQueryResult `json:"results"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil || len(response.Results) != 1 {
			t.Fatalf("query failed: HTTP %d", w.Code)
		}
		return response.Results[0]
	}
	coldAt := time.Now()
	cold := query("")
	coldElapsed := time.Since(coldAt)
	if cold.Status != "ok" || cold.Aggregate["total"] != float64(2) || !cold.Page.HasMore || cold.Page.NextCursor == "" || cold.Data[0]["status"] != float64(200) {
		t.Fatalf("cold scan: %+v", cold)
	}
	// A new active-file append must remain outside the already issued snapshot.
	appendFile, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := appendFile.WriteString(row(1797840000, 200, host)); err != nil {
		t.Fatal(err)
	}
	if err := appendFile.Close(); err != nil {
		t.Fatal(err)
	}
	warmAt := time.Now()
	warm := query(cold.Page.NextCursor)
	warmElapsed := time.Since(warmAt)
	if warm.Status != "ok" || warm.Aggregate["total"] != float64(2) || warm.Page.HasMore || warm.Data[0]["status"] != float64(502) {
		t.Fatalf("warm page: %+v", warm)
	}
	before, after := cold.Coverage[0], warm.Coverage[0]
	if !before.Start.Equal(*after.Start) || !before.End.Equal(*after.End) || after.Lines != 4 || after.Bytes != int64(len(current)+len(rotation)) || before.Lines <= after.Lines || before.Bytes <= after.Bytes {
		t.Fatalf("history scan was not avoided with unchanged authorized bounds: cold=%+v warm=%+v", before, after)
	}
	t.Logf("cold: %d lines %d physical bytes %s; warm continuation: %d lines %d physical bytes %s", before.Lines, before.Bytes, coldElapsed, after.Lines, after.Bytes, warmElapsed)
	// Rewriting the archive requires a new scan even when its name survives.
	archive(historical, past+row(1797836650, 503, host))
	changed := query("")
	if changed.Status != "ok" || changed.Aggregate["total"] != float64(3) || changed.Coverage[0].Lines <= after.Lines {
		t.Fatalf("changed archive was not read: %+v", changed)
	}
	// Malformed records cannot be remembered as a complete historical range.
	archive(historical, past+"broken line\n")
	for i := 0; i < 2; i++ {
		partial := query("")
		if partial.Status != "partial" || partial.Coverage[0].Complete || partial.Coverage[0].Lines <= after.Lines || partial.Page.NextCursor != "" {
			t.Fatalf("bad archive hidden: %+v", partial)
		}
	}
}

func TestAICaddyRangeInvalidatesRewrittenFileAndPreservesPartialRead(t *testing.T) {
	service, _, _, mux := mainFixtureService()
	path := configureCaddyFixture(t, service, "")
	rotated := filepath.Join(filepath.Dir(path), "api-access-2026-12-21T06-30-00.000.log")
	old := `{"ts":1797830050,"request":{"host":"api.example.test","method":"POST"},"status":200}` + "\n"
	if err := os.WriteFile(rotated, []byte(old), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(rotated)
	if err != nil {
		t.Fatal(err)
	}
	config, _ := json.Marshal([]any{map[string]any{
		"id": "edge", "name": "Fixture edge", "accessFile": path, "rotationGlob": "api-access-*.log*",
		"grants": []any{map[string]any{"workspaceId": fixtureOwner.WorkspaceID, "hosts": []string{"api.example.test"}}},
	}})
	service.SetCaddySources(string(config))
	mainEnable(t, mux, `{"workspaceId":"fixture-workspace","caddyReadEnabled":true,"allowedIp":"192.0.2.10"}`)
	query := func() caddyQueryResult {
		t.Helper()
		w := request(mux, "POST", "/api/ai/caddy-query", `{"queries":[{"id":"range","view":"access","filters":{`+caddyFixtureWindow+`}}]}`, fixtureIP, false)
		var response struct {
			Results []caddyQueryResult `json:"results"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil || len(response.Results) != 1 {
			t.Fatalf("query failed: HTTP %d", w.Code)
		}
		return response.Results[0]
	}
	for i := 0; i < 2; i++ {
		if fresh := query(); fresh.Status != "ok" || fresh.Coverage[0].Lines != 1 {
			t.Fatal("fresh archive should be scanned until its metadata settles")
		}
	}
	time.Sleep(2 * time.Second)
	if cold := query(); cold.Status != "ok" || cold.Coverage[0].Lines != 1 || cold.Aggregate["total"] != float64(0) {
		t.Fatalf("cold: %+v", cold)
	}
	if warm := query(); warm.Status != "ok" || warm.Coverage[0].Lines != 0 || warm.Aggregate["total"] != float64(0) {
		t.Fatalf("warm: %+v", warm)
	}
	if err := os.Rename(path, path+".missing"); err != nil {
		t.Fatal(err)
	}
	if partial := query(); partial.Status != "partial" || partial.Coverage[0].Complete || partial.Aggregate["total"] != float64(0) {
		t.Fatalf("known archive coverage lost when current file missing: %+v", partial)
	}
	if err := os.Rename(path+".missing", path); err != nil {
		t.Fatal(err)
	}
	updated := strings.Replace(old, "1797830050", "1797836600", 1)
	if err := os.WriteFile(rotated, []byte(updated), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(rotated, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if changed := query(); changed.Status != "ok" || changed.Aggregate["total"] != float64(1) || changed.Coverage[0].Lines != 1 {
		t.Fatalf("same-size rewritten archive incorrectly skipped: %+v", changed)
	}
}

// Check the reduced scan against the original decoder's authorization and
// timestamp semantics for ordinary and unusual JSON records.
func TestAICaddyAccessScopeMatchesFullDecode(t *testing.T) {
	for _, line := range []string{
		`{"ts":1797836700.12345,"request":{"host":"API.example.test:443"},"status":200}`,
		`{"request":{"host":"first.test"},"ts":0,"request":{"host":"second.test"},"ts":1797836700}`,
		`{"request":{"host":"first.test"},"request":{"method":"POST"},"ts":1797836700}`,
		`{"request":{"host":null},"ts":1797836700}`,
		`{"request":{"Host":"other.test","host":"api.example.test"},"TS":1797836700,"ts":1797836750}`,
		`{"request":{"hoſt":"other.test"},"ts":1797836700}`,
		`{"request":{"host":"api.example.test"},"tſ":1797836700}`,
		`{"request":{"host":"api.example.test"},"ts":1797836700,"ts":null}`,
		`{"request":{"host":"api.example.test"},"request":null,"ts":1797836700}`,
		`{"request":{"h\u006fst":"api.example.test"},"t\u0073":1797836700}`,
		`{"request":{"host":"api.example.test"},"ts":"1797836700"}`,
		`{"request":{"host":"api.example.test"},"ts":1e999}`,
		`{"request":{"host":1},"ts":1797836700}`,
		`{"request":[],"ts":1797836700}`,
		`{"request":{"host":"api.example.test"},"ts":1797836700} {}`,
		`{"request":{"host":"api.example.test"},"ts":1797836700`,
		`null`, `[]`, `true`,
	} {
		raw, valid := caddyDecode([]byte(line))
		wantHost := caddyHost(mainGet(raw["request"], "host"))
		wantTime, wantValidTime := caddyTime(raw["ts"])
		host, stamp, validTime, validJSON, _ := caddyAccessScope([]byte(line))
		if validJSON != valid || host != wantHost || host != "" && (validTime != wantValidTime || !stamp.Equal(wantTime)) {
			t.Errorf("scope differs for synthetic case %q: got %q %v %t %t, want %q %v %t %t", line, host, stamp, validTime, validJSON, wantHost, wantTime, wantValidTime, valid)
		}
	}
}

func BenchmarkCaddyAccessScope(b *testing.B) {
	line := []byte(`{"level":"info","ts":1797836700.12345,"logger":"http.log.access.log0","msg":"handled request","request":{"remote_ip":"192.0.2.1","remote_port":"12345","client_ip":"192.0.2.1","proto":"HTTP/2.0","method":"POST","host":"api.example.test","uri":"/v1/messages?stream=true","headers":{"Authorization":["synthetic-only"],"Content-Type":["application/json"]},"tls":{"resumed":true,"version":772,"cipher_suite":4865,"proto":"h2","server_name":"api.example.test"}},"bytes_read":80,"user_id":"","duration":0.0315,"size":120,"status":200,"resp_headers":{"Content-Type":["application/json"]}}`)
	b.Run("full", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			raw, _ := caddyDecode(line)
			_ = caddyHost(mainGet(raw["request"], "host"))
			_, _ = caddyTime(raw["ts"])
		}
	})
	b.Run("scope", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_, _, _, _, _ = caddyAccessScope(line)
		}
	})
}

func TestAICaddySourceConfigurationPreventsDuplicateCounting(t *testing.T) {
	service, _, _, mux := mainFixtureService()
	path := configureCaddyFixture(t, service, "")
	other := filepath.Join(filepath.Dir(path), "another-access.log")
	if err := os.WriteFile(other, nil, 0600); err != nil {
		t.Fatal(err)
	}
	source := func(id, file string, runtime bool) map[string]any {
		return map[string]any{"id": id, "name": "Fixture edge", "accessFile": file,
			"grants": []any{map[string]any{"workspaceId": fixtureOwner.WorkspaceID, "hosts": []string{"api.example.test"}, "runtime": runtime}}}
	}
	for _, sources := range [][]any{{source("edge", path, false), source("alias", path, false)}, {source("edge", path, true), source("other", other, true)}} {
		config, _ := json.Marshal(sources)
		service.SetCaddySources(string(config))
		w := request(mux, "GET", "/api/settings/ai-call", "", fixtureIP, true)
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"caddyReadAvailable":false`) || strings.Contains(w.Body.String(), path) {
			t.Fatalf("duplicate source config should fail safely: %d %s", w.Code, w.Body)
		}
	}
}

func TestAICaddyLocalConfigurationUsesExistingPermission(t *testing.T) {
	service, store, _, mux := mainFixtureService()
	service.SetCaddySources("")
	store.caddyAllowed = true
	store.caddyLocalAllowed = true
	store.caddyOrigin = "http://127.0.0.1:8080"
	store.ip = fixtureIP
	w := request(mux, "GET", "/api/settings/ai-call", "", fixtureIP, true)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"caddyReadEnabled":true`) || !strings.Contains(w.Body.String(), `"accessFile":"/var/log/caddy/api-access.log"`) || !strings.Contains(w.Body.String(), `"caddyConfigEditable":true`) {
		t.Fatalf("default local configuration: %d %s", w.Code, w.Body)
	}
	if config := defaultLocalCaddyConfig("https://api.example.test:443"); len(config.Hosts) != 1 || config.Hosts[0] != "api.example.test" {
		t.Fatal("main public domain should be supplied by default")
	}
	for _, file := range []string{"/etc/passwd", "/var/log/caddy/../other.log", "/var/log/caddy/*.log"} {
		body := fmt.Sprintf(`{"workspaceId":"fixture-workspace","allowedIp":"192.0.2.10","caddyConfig":{"accessFile":%q,"hosts":["api.example.test"],"runtime":true}}`, file)
		if w := request(mux, "PUT", "/api/settings/ai-call", body, fixtureIP, true); w.Code != 422 || store.caddyConfig != "" {
			t.Fatalf("invalid path accepted: %d", w.Code)
		}
	}
	mainEnable(t, mux, `{"workspaceId":"fixture-workspace","caddyConfig":{"accessFile":"/var/log/caddy/custom.log","hosts":["api.example.test"],"runtime":true}}`)
	if !store.caddyAllowed || store.mainAllowed || store.readAllowed || store.allowed {
		t.Fatal("saving log configuration changed permissions")
	}
	service.caddy.journalReader = func(context.Context, time.Time, time.Time) (io.ReadCloser, func() error, error) {
		return io.NopCloser(strings.NewReader(`{"__CURSOR":"s=earlier","__REALTIME_TIMESTAMP":"1797836600000000","MESSAGE":"{\"level\":\"error\",\"msg\":\"i/o timeout\"}"}` + "\n" + `{"__CURSOR":"s=fixture","__REALTIME_TIMESTAMP":"1797836700000000","MESSAGE":"{\"level\":\"error\",\"msg\":\"context canceled\"}"}` + "\n")), func() error { return nil }, nil
	}
	body := `{"queries":[{"id":"runtime","view":"runtime","filters":{` + caddyFixtureWindow + `,"page_size":1}}]}`
	w = request(mux, "POST", "/api/ai/caddy-query", body, fixtureIP, false)
	if w.Code != 200 || caddyAggregate(t, w.Body.Bytes()).Total != 2 || !strings.Contains(w.Body.String(), "context canceled") || !strings.Contains(w.Body.String(), `"accessAvailable":false`) || !strings.Contains(w.Body.String(), `"runtimeEntryAvailable":true`) {
		t.Fatalf("saved source not used by query: %d %s", w.Code, w.Body)
	}
	cursor := caddyPage(t, w.Body.Bytes()).Cursor
	mainEnable(t, mux, `{"workspaceId":"fixture-workspace","caddyConfig":{"accessFile":"/var/log/caddy/custom.log","hosts":["alias.example.test"],"runtime":true}}`)
	next, _ := json.Marshal(cursor)
	w = request(mux, "POST", "/api/ai/caddy-query", strings.Replace(body, `"page_size":1`, `"page_size":1,"cursor":`+string(next), 1), fixtureIP, false)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"status":"invalid"`) || !strings.Contains(w.Body.String(), "第一页") || strings.Contains(w.Body.String(), "i/o timeout") {
		t.Fatalf("source grant change did not invalidate cursor: %d %s", w.Code, w.Body)
	}
	if w := request(mux, "POST", "/api/ai/caddy-query", body, wrongIP, false); w.Code != 403 {
		t.Fatal("configured source bypassed IP authorization")
	}
	store.caddyLocalAllowed = false
	if w := request(mux, "POST", "/api/ai/caddy-query", body, fixtureIP, false); w.Code != 503 {
		t.Fatal("workspace source remained accessible without instance-owner authorization")
	}
	store.caddyLocalAllowed = true
	mainEnable(t, mux, `{"workspaceId":"fixture-workspace","allowedIp":"192.0.2.10","caddyReadEnabled":false}`)
	if w := request(mux, "POST", "/api/ai/caddy-query", body, fixtureIP, false); w.Code != 403 {
		t.Fatal("configured source bypassed revocation")
	}
}

// 真实工作区编号是 adminacct_ 加 64 位十六进制，保存、重新读取和查询都要能用。
func TestAICaddyAcceptsRealWorkspaceIDFormat(t *testing.T) {
	previous := fixtureOwner
	fixtureOwner.WorkspaceID = "adminacct_" + strings.Repeat("0123456789abcdef", 4)
	t.Cleanup(func() { fixtureOwner = previous })
	service, store, _, mux := mainFixtureService()
	service.SetCaddySources("")
	store.caddyAllowed, store.caddyLocalAllowed, store.ip = true, true, fixtureIP
	service.caddy.journalReader = func(context.Context, time.Time, time.Time) (io.ReadCloser, func() error, error) {
		return io.NopCloser(strings.NewReader(`{"__CURSOR":"s=fixture","__REALTIME_TIMESTAMP":"1797836700000000","MESSAGE":"{\"level\":\"error\",\"msg\":\"context canceled\"}"}` + "\n")), func() error { return nil }, nil
	}
	mainEnable(t, mux, fmt.Sprintf(`{"workspaceId":%q,"caddyConfig":{"accessFile":"/var/log/caddy/api-access.log","hosts":["www.example.test","api.example.test"],"runtime":true}}`, fixtureOwner.WorkspaceID))
	w := request(mux, "GET", "/api/settings/ai-call", "", fixtureIP, true)
	if w.Code != 200 || strings.Contains(w.Body.String(), "请在本页填写") || !strings.Contains(w.Body.String(), `"hosts":["www.example.test","api.example.test"]`) || !strings.Contains(w.Body.String(), `"id":"local-caddy"`) {
		t.Fatalf("saved configuration unusable after reload: %d %s", w.Code, w.Body)
	}
	w = request(mux, "POST", "/api/ai/caddy-query", `{"queries":[{"id":"runtime","view":"runtime","filters":{`+caddyFixtureWindow+`}}]}`, fixtureIP, false)
	if w.Code != 200 || caddyAggregate(t, w.Body.Bytes()).Total != 1 || !strings.Contains(w.Body.String(), "context canceled") {
		t.Fatalf("saved source not used by query: %d %s", w.Code, w.Body)
	}
	config, _ := json.Marshal([]any{map[string]any{"id": "edge", "name": "Fixture Caddy", "accessFile": "/var/log/caddy/api-access.log", "grants": []any{map[string]any{"workspaceId": fixtureOwner.WorkspaceID, "hosts": []string{"api.example.test"}}}}})
	service.SetCaddySources(string(config))
	if service.caddy.reason != "" || len(service.caddy.sources) != 1 {
		t.Fatalf("deployment source rejected: %s", service.caddy.reason)
	}
	for _, id := range []string{"", "has space", "quote\"id", strings.Repeat("a", 129)} {
		if _, valid := (localCaddyConfig{AccessFile: defaultCaddyAccessFile, Hosts: []string{"api.example.test"}}).source(id); valid {
			t.Errorf("accepted invalid workspace id %q", id)
		}
	}
}

func TestAICaddyKeepsOrdinaryFiltersAndHeaders(t *testing.T) {
	task, opaque := strings.Repeat("0123456789abcdef", 2), strings.Repeat("fedcba9876543210", 2)
	parse := func(name, value string) error {
		raw, _ := json.Marshal(value)
		_, _, err := caddyParse(caddyQueryItem{View: "access", Filters: map[string]json.RawMessage{name: raw}}, time.Now())
		return err
	}
	for _, value := range []string{"/v1/images/tasks/imgtask_" + task, "/v1/videos/video_" + task} {
		if err := parse("path", value); err != nil {
			t.Errorf("rejected task path: %v", err)
		}
	}
	if err := parse("keyword", "status=408"); err != nil {
		t.Errorf("rejected keyword: %v", err)
	}
	if parse("keyword", "sk-synthetic0123456789abcdefghijkl") == nil {
		t.Error("credential-shaped keyword accepted")
	}
	grant := caddyGrant{WorkspaceID: "fixture", Hosts: []string{"api.example.test"}}
	headers, _ := json.Marshal(projectCaddyHeaders(map[string]any{
		"Content-Type":  []any{"application/json; charset=utf-8"},
		"Accept":        []any{"text/event-stream", "application/" + opaque},
		"Cache-Control": []any{"max-age=0"},
		"X-Request-Id":  []any{task},
		"Referer":       []any{"https://www.example.test/v1/models?view=usage&token=synthetic-private-value"},
		"User-Agent":    []any{"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/143.0.0.0 Safari/537.36 Edg/143.0.0.0"},
		"Authorization": []any{"Bearer synthetic-private-value"},
	}, grant))
	if caddyQueryValue("view", task) || caddyQueryValue("model", task) || !caddyQueryValue("sort_by", "today_account_cost") || !caddyQueryValue("model", "gpt-6.2-sol") {
		t.Error("query parameter rule mismatch")
	}
	if validCaddySource(caddySourceConfig{ID: "edge", Name: task, AccessFile: defaultCaddyAccessFile, Grants: []caddyGrant{grant}}) {
		t.Error("opaque source name accepted")
	}
	for _, want := range []string{`"application/json"`, `"text/event-stream"`, `"max-age=0"`, task, `"/v1/models"`, `"view":["usage"]`, "Windows NT 10.0"} {
		if !strings.Contains(string(headers), want) {
			t.Errorf("missing header evidence %s in %s", want, headers)
		}
	}
	if strings.Contains(string(headers), "synthetic-private-value") || strings.Contains(string(headers), opaque) {
		t.Fatal("unsafe header value exposed")
	}
}

// 除请求编号外，任何请求头、参数或路径位置误填的长串凭据都不能返回。
func TestAICaddyHeadersNeverReturnOpaqueValues(t *testing.T) {
	grant := caddyGrant{WorkspaceID: "fixture", Hosts: []string{"api.example.test"}}
	names := strings.Fields("host content-type accept accept-encoding content-encoding transfer-encoding content-length cache-control range content-range retry-after server user-agent forwarded x-forwarded-for referer location")
	params := strings.Fields("alt stream model page page_size limit offset format view duration duration_ms user_id group_id account_id api_key_id status min_duration_ms max_duration_ms exact_total include_stats include_performance resolved risk_only start_time end_time start_date end_date display scope finance sort_order sort_by period model_source endpoint_type kind platform")
	for _, opaque := range []string{strings.Repeat("fedcba9876543210", 2), strings.Repeat("Ab3dEf7h", 4), strings.Repeat("9876543210", 4)[:32]} {
		values := []string{opaque, "application/" + opaque, opaque + "/json", "bytes=" + opaque + "-", "bytes 0-1/" + opaque, "bytes=0-1," + opaque + "-", "max-age=" + opaque, "for=" + opaque, "Client/" + opaque, "https://" + opaque + ".example.test/"}
		for _, path := range []string{"/", "/v1/models/", "/v1/videos/", "/v1/images/tasks/", "/api/v1/admin/users/", "/v1beta/models/", "/antigravity/v1beta/models/"} {
			values = append(values, path+opaque, "https://www.example.test"+path+opaque+":generateContent")
		}
		for _, param := range params {
			values = append(values, "/v1/models?"+param+"="+opaque)
		}
		for _, name := range names {
			for _, value := range values {
				if raw, _ := json.Marshal(projectCaddyHeaders(map[string]any{name: []any{value}}, grant)); strings.Contains(string(raw), opaque) {
					t.Errorf("%s returned an opaque value: %s", name, raw)
				}
			}
		}
	}
	for name, values := range map[string][]string{
		"range":         {"bytes=0-1023", "bytes=100-", "bytes=-500", "bytes=0-1,5-9"},
		"content-range": {"bytes 0-1023/2048", "bytes 0-1023/*", "bytes */2048"},
		"referer":       {"/v1beta/models/gemini-3-pro:generateContent"},
	} {
		for _, value := range values {
			if raw, _ := json.Marshal(projectCaddyHeaders(map[string]any{name: []any{value}}, grant)); !strings.Contains(string(raw), value) {
				t.Errorf("dropped ordinary %s %q: %s", name, value, raw)
			}
		}
	}
}

func TestAICaddyRotationDuringSnapshotCaptureIsPartial(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "api-access.log")
	if err := os.WriteFile(path, []byte("old log\n"), 0600); err != nil {
		t.Fatal(err)
	}
	source := caddySource{caddySourceConfig: caddySourceConfig{
		ID: "edge", AccessFile: path, RotationGlob: filepath.Join(dir, "api-access-*.log.gz"),
	}}
	plan, err := captureCaddySnapshotPlan(source)
	if err != nil || len(plan.rotations) != 0 {
		t.Fatalf("initial snapshot plan: %v", err)
	}
	if err := os.Rename(path, filepath.Join(dir, "api-access-rotated.log.gz")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("new log\n"), 0600); err != nil {
		t.Fatal(err)
	}
	coverage := caddyCoverage{Complete: true}
	files, err := openCaddySnapshot(source, plan, nil, &coverage)
	if err != nil {
		t.Fatal(err)
	}
	defer closeCaddyFiles(files)
	if coverage.Complete || len(coverage.Reasons) == 0 || !strings.Contains(strings.Join(coverage.Reasons, " "), "轮转") {
		t.Fatal("initial rotation left an incomplete snapshot marked complete")
	}
}

func TestAICaddyRuntimePositionsAndSafeErrors(t *testing.T) {
	service, _, _, mux := mainFixtureService()
	path := configureCaddyFixture(t, service, "")
	mainEnable(t, mux, `{"workspaceId":"fixture-workspace","caddyReadEnabled":true,"allowedIp":"192.0.2.10"}`)
	body := func(cursor string) string {
		next := ""
		if cursor != "" {
			data, _ := json.Marshal(cursor)
			next = ",\"cursor\":" + string(data)
		}
		return `{"queries":[{"id":"runtime","view":"runtime","filters":{` + caddyFixtureWindow + `,"page_size":1` + next + `}}]}`
	}
	w := request(mux, "POST", "/api/ai/caddy-query", body(""), fixtureIP, false)
	if w.Code == 200 && strings.Contains(w.Body.String(), `"status":"ok"`) {
		t.Fatalf("global runtime must be separately granted: %s", w.Body)
	}
	config, _ := json.Marshal([]any{map[string]any{
		"id": "edge", "name": "Fixture edge", "accessFile": path,
		"grants": []any{map[string]any{"workspaceId": fixtureOwner.WorkspaceID, "hosts": []string{"api.example.test"}, "runtime": true}},
	}})
	service.SetCaddySources(string(config))
	journalLine := func(cursor, stamp, msg string) string {
		event, _ := json.Marshal(map[string]any{"level": "error", "logger": "http.log.error", "msg": msg})
		raw, _ := json.Marshal(map[string]any{"__CURSOR": cursor, "__REALTIME_TIMESTAMP": stamp, "MESSAGE": string(event)})
		return string(raw) + "\n"
	}
	journal := journalLine("s=earlier", "1797836600000000", "context canceled") +
		journalLine("s=later", "1797836700000000", "dial tcp 127.0.0.1:8080: connection refused; token=synthetic-secret-runtime")
	service.caddy.journalReader = func(context.Context, time.Time, time.Time) (io.ReadCloser, func() error, error) {
		return io.NopCloser(strings.NewReader(journal)), func() error { return nil }, nil
	}
	w = request(mux, "POST", "/api/ai/caddy-query", body(""), fixtureIP, false)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "connection refused") || !strings.Contains(w.Body.String(), "127.0.0.1:8080") || strings.Contains(w.Body.String(), "synthetic-secret-runtime") {
		t.Fatalf("runtime projection: %d %s", w.Code, w.Body)
	}
	cursor := caddyPage(t, w.Body.Bytes()).Cursor
	w = request(mux, "POST", "/api/ai/caddy-query", body(cursor), fixtureIP, false)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "context canceled") {
		t.Fatalf("runtime page: %d %s", w.Code, w.Body)
	}
	journal += journalLine("s=new", "1797836650000000", "i/o timeout")
	w = request(mux, "POST", "/api/ai/caddy-query", body(cursor), fixtureIP, false)
	if !strings.Contains(w.Body.String(), "第一页") || strings.Contains(w.Body.String(), "context canceled") {
		t.Fatalf("journal coverage changed: %d %s", w.Code, w.Body)
	}
}

type caddyEvidenceFixture struct {
	*mainFixture
	usageRead   bool
	errorRead   bool
	addLateUser bool
	afterRead   func()
}

func (f *caddyEvidenceFixture) AIMainRead(_ context.Context, _ upstream.Session, path string, query url.Values, _ []int64) (map[string]any, error) {
	if f.afterRead != nil {
		defer f.afterRead()
	}
	items := []any{}
	switch path {
	case "/api/v1/admin/usage":
		f.usageRead = true
		user := query.Get("user_id")
		if user == "1273" {
			for i := 0; i < 21; i++ {
				items = append(items, map[string]any{
					"id": i + 1, "user_id": 1273, "request_id": fmt.Sprintf("no-edge-%d", i),
					"created_at": time.Unix(1797836660+int64(i), 0).UTC().Format(time.RFC3339),
					"ip_address": "192.0.2.100", "inbound_endpoint": "/v1/chat/completions",
				})
			}
			break
		}
		if user != "18" {
			return nil, fmt.Errorf("usage lookup not scoped")
		}
		for i := 0; i < 222; i++ {
			items = append(items, map[string]any{
				"id": i + 1, "user_id": 18, "request_id": fmt.Sprintf("main-%d", i),
				"created_at": time.Unix(1797836660+int64(i), 0).UTC().Format(time.RFC3339),
				"ip_address": "192.0.2.17", "inbound_endpoint": "/v1/chat/completions",
				"duration_ms": 6925, "api_key": map[string]any{"key": "synthetic-secret-main"},
			})
		}
		if f.addLateUser {
			items = append(items, map[string]any{
				"id": 223, "user_id": 18, "request_id": "late-usage",
				"created_at": "2026-12-21T07:08:00Z", "ip_address": "192.0.2.19", "inbound_endpoint": "/v1/chat/completions",
			})
		}
	case "/api/v1/admin/ops/error-records":
		f.errorRead = true
		if query.Get("user_id") == "1273" && query.Get("display") == "raw" {
			break
		}
		if query.Get("user_id") != "18" || query.Get("display") != "raw" {
			return nil, fmt.Errorf("error lookup not scoped")
		}
		items = append(items, map[string]any{
			"id": 332068, "user_id": 18, "request_id": "main-long", "client_request_id": "client-long",
			"created_at": "2026-12-21T07:05:06.218Z", "client_ip": "192.0.2.17",
			"request_path": "/v1/chat/completions", "status_code": 499, "upstream_status_code": 524,
		})
	case "/api/v1/admin/ops/errors/332068":
		return map[string]any{"code": 0, "data": map[string]any{
			"id": 332068, "user_id": 18, "request_id": "main-long", "created_at": "2026-12-21T07:05:06.218Z",
			"client_ip": "192.0.2.17", "request_path": "/v1/chat/completions", "status_code": 499,
		}}, nil
	default:
		return nil, fmt.Errorf("unexpected Caddy association request")
	}
	total := len(items)
	page, _ := strconv.Atoi(query.Get("page"))
	size, _ := strconv.Atoi(query.Get("page_size"))
	if page < 1 {
		page = 1
	}
	if size < 1 {
		size = 100
	}
	start := min(total, (page-1)*size)
	end := min(total, start+size)
	return map[string]any{"code": 0, "data": map[string]any{"items": items[start:end], "total": total, "page": page, "page_size": size}}, nil
}

func TestAICaddyUserSearchUsesExistingPermissionAndCandidateEvidence(t *testing.T) {
	service, _, original, mux := mainFixtureService()
	fixture := &caddyEvidenceFixture{mainFixture: original}
	service.upstreamRead.platform = fixture
	var logs strings.Builder
	// Replay the incident counts with synthetic addresses and times. Other
	// visitors in the same window must stay out of the user's candidates.
	appendLog := func(ip string, ts float64, status int, duration float64) {
		row := map[string]any{"ts": ts, "request": map[string]any{"host": "api.example.test", "method": "POST", "uri": "/v1/chat/completions", "remote_ip": ip}, "status": status, "duration": duration, "size": 0}
		b, _ := json.Marshal(row)
		logs.Write(b)
		logs.WriteByte('\n')
	}
	for i := 0; i < 222; i++ {
		duration := 7.08501
		if i < 110 {
			duration = 5
		} else if i >= 211 {
			duration = 22.29126
		}
		appendLog("192.0.2.17", 1797836660+float64(i), 200, duration)
	}
	appendLog("192.0.2.17", 1797836700.987, 0, 119.91784)
	for i := 0; i < 345; i++ {
		appendLog("192.0.2.19", 1797836660+float64(i), 200, 1)
	}
	for status, count := range map[int]int{401: 7, 0: 5, 404: 2, 403: 1} {
		for i := 0; i < count; i++ {
			appendLog("192.0.2.19", 1797836660+float64(i), status, 1)
		}
	}
	// Match the real handoff window's 11,707 allowed-host entries and
	// one other host. These non-generation records must not inflate the
	// five-route generation counts or identify the subject user.
	for i := 0; i < 11125; i++ {
		host := "api.example.test"
		if i == 11124 {
			host = "other.example.test"
		}
		row := map[string]any{"ts": 1797836660 + float64(i%900), "request": map[string]any{
			"host": host, "method": "GET", "uri": "/v1/models", "remote_ip": "192.0.2.20"}, "status": 200, "duration": 0.002, "size": 128}
		b, _ := json.Marshal(row)
		logs.Write(b)
		logs.WriteByte('\n')
	}
	configureCaddyFixture(t, service, logs.String())
	mainEnable(t, mux, `{"workspaceId":"fixture-workspace","caddyReadEnabled":true,"mainReadEnabled":true,"allowedIp":"192.0.2.10"}`)
	all := `{"queries":[{"id":"all","view":"access","filters":{` + caddyFixtureWindow + `,"method":"POST","path":"/v1/chat/completions","page_size":1}}]}`
	started := time.Now()
	w := request(mux, "POST", "/api/ai/caddy-query", all, fixtureIP, false)
	aggregate := caddyAggregate(t, w.Body.Bytes())
	if w.Code != 200 || aggregate.Total != 583 || aggregate.Status["200"] != 567 || aggregate.Status["401"] != 7 || aggregate.Status["0"] != 6 || aggregate.Status["404"] != 2 || aggregate.Status["403"] != 1 {
		t.Fatalf("incident status counts: %+v", aggregate)
	}
	t.Logf("synthetic incident scan: 11708 lines, %d input bytes, %d response bytes, %s, 583 matching records", logs.Len(), w.Body.Len(), time.Since(started))
	if fixture.errorRead || fixture.usageRead {
		t.Fatal("direct Caddy query unexpectedly called the main site")
	}
	body := `{"queries":[{"id":"user","view":"user","filters":{` + caddyFixtureWindow + `,"user_id":18,"status":0}}]}`
	w = request(mux, "POST", "/api/ai/caddy-query", body, fixtureIP, false)
	if w.Code != 200 || !fixture.errorRead || fixture.usageRead {
		t.Fatalf("unconfirmed usage must not be called: %d %s", w.Code, w.Body)
	}
	if !strings.Contains(w.Body.String(), "332068") || !strings.Contains(w.Body.String(), "119917") || strings.Contains(w.Body.String(), "192.0.2.19") {
		t.Fatalf("long request candidate missing or wrong address: %s", w.Body)
	}
	mainEnable(t, mux, `{"workspaceId":"fixture-workspace","mainReadDetailsEnabled":true,"allowedIp":"192.0.2.10"}`)
	w = request(mux, "POST", "/api/ai/caddy-query", body, fixtureIP, false)
	if w.Code != 200 || !fixture.usageRead || strings.Contains(w.Body.String(), "synthetic-secret-main") || strings.Contains(w.Body.String(), "192.0.2.19") {
		t.Fatalf("authorized association: %d %s", w.Code, w.Body)
	}
	noMatch := `{"queries":[{"id":"no-edge","view":"user","filters":{` + caddyFixtureWindow + `,"user_id":1273}}]}`
	w = request(mux, "POST", "/api/ai/caddy-query", noMatch, fixtureIP, false)
	if w.Code != 200 || caddyAggregate(t, w.Body.Bytes()).Total != 0 || !strings.Contains(w.Body.String(), `"address_candidate_count":0`) || !strings.Contains(w.Body.String(), "no-edge-20") {
		t.Fatalf("21 known main requests without a Caddy source-address candidate: %d %s", w.Code, w.Body)
	}
	body = `{"queries":[{"id":"user","view":"user","filters":{` + caddyFixtureWindow + `,"user_id":18,"page_size":1}}]}`
	w = request(mux, "POST", "/api/ai/caddy-query", body, fixtureIP, false)
	if w.Code != 200 {
		t.Fatalf("candidate first page: %d %s", w.Code, w.Body)
	}
	aggregate = caddyAggregate(t, w.Body.Bytes())
	if aggregate.Total != 223 || aggregate.Status["200"] != 222 || aggregate.Status["0"] != 1 ||
		aggregate.P50 < 7085 || aggregate.P50 > 7085.02 || aggregate.P95 < 22291.25 || aggregate.P95 > 22291.27 {
		t.Fatalf("user candidate stats: %+v", aggregate)
	}
	cursor := caddyPage(t, w.Body.Bytes()).Cursor
	cursorJSON, _ := json.Marshal(cursor)
	next := `{"queries":[{"id":"user","view":"user","filters":{` + caddyFixtureWindow + `,"user_id":18,"page_size":1,"cursor":` + string(cursorJSON) + `}}]}`
	fixture.addLateUser = true
	w = request(mux, "POST", "/api/ai/caddy-query", next, fixtureIP, false)
	if !strings.Contains(w.Body.String(), "第一页") {
		t.Fatalf("late usage evidence must invalidate continuation: %d %s", w.Code, w.Body)
	}
}

func TestAICaddyAccessAuthorizedBusinessFieldsAndCredentialBoundary(t *testing.T) {
	service, _, _, mux := mainFixtureService()
	configureCaddyFixture(t, service, `{"ts":1797836700,"request":{"host":"api.example.test","method":"POST","uri":"/v1/chat/completions?alt=sse&key=synthetic-secret-query&stream=true","proto":"HTTP/2.0","remote_ip":"192.0.2.17","headers":{"Content-Type":["application/json"],"Authorization":["synthetic-secret-auth"],"Cookie":["synthetic-secret-cookie"]}},"resp_headers":{"Retry-After":["10"],"Set-Cookie":["synthetic-secret-cookie"]},"status":0,"duration":119.91784,"size":0,"extra":"synthetic-secret-extra"}
{"ts":1797836701,"request":{"host":"other.example.test","method":"POST","uri":"/v1/messages","remote_ip":"192.0.2.18"},"status":200,"duration":1,"size":1}
`)
	body := `{"queries":[{"id":"incident","view":"access","filters":{` + caddyFixtureWindow + `,"status":0,"remote_ip":"192.0.2.17"}}]}`
	if w := request(mux, "POST", "/api/ai/caddy-query", body, fixtureIP, false); w.Code != http.StatusForbidden {
		t.Fatalf("ungranted Caddy read: got %d", w.Code)
	}
	mainEnable(t, mux, `{"workspaceId":"fixture-workspace","caddyReadEnabled":true,"allowedIp":"192.0.2.10","ipSource":"direct"}`)
	if w := request(mux, "PUT", "/api/settings/ai-call", `{"workspaceId":"fixture-workspace","enabled":false,"allowedIp":""}`, fixtureIP, true); w.Code != 422 {
		t.Fatalf("legacy save cleared the IP needed by a Caddy-only grant: %d", w.Code)
	}
	if w := request(mux, "GET", "/api/ai/workspaces?feature=caddy-read", "", fixtureIP, false); w.Code != 200 || !strings.Contains(w.Body.String(), fixtureOwner.WorkspaceID) {
		t.Fatalf("Caddy workspaces discovery: %d %s", w.Code, w.Body)
	}
	if w := request(mux, "POST", "/api/ai/caddy-query", body, wrongIP, false); w.Code != http.StatusForbidden {
		t.Fatalf("wrong source IP: got %d", w.Code)
	}
	w := request(mux, "POST", "/api/ai/caddy-query", body, fixtureIP, false)
	if w.Code != http.StatusOK {
		t.Fatalf("authorized read: got %d %s", w.Code, w.Body)
	}
	response := w.Body.String()
	for _, value := range []string{"/v1/chat/completions", "sse", "stream", "192.0.2.17", "application/json", "119917", "10"} {
		if !strings.Contains(response, value) {
			t.Errorf("missing diagnostic value %q: %s", value, response)
		}
	}
	for _, value := range []string{"synthetic-secret", "other.example.test", "192.0.2.18", "api-access.log"} {
		if strings.Contains(response, value) {
			t.Errorf("forbidden value %q in response", value)
		}
	}
}

func TestAICaddyUploadBytesAndConnectionEvidence(t *testing.T) {
	service, _, _, mux := mainFixtureService()
	configureCaddyFixture(t, service, `{"ts":1797836700,"request":{"host":"api.example.test","method":"POST","uri":"/v1/responses","remote_ip":"192.0.2.17","remote_port":"12345","proto":"HTTP/2.0","headers":{"Content-Length":["1000"],"Content-Encoding":["gzip"]}},"status":408,"bytes_read":80,"size":120,"duration":30}
{"ts":1797836701,"request":{"host":"api.example.test","method":"POST","uri":"/v1/responses"},"status":499,"bytes_read":0,"size":0,"duration":1}
{"ts":1797836702,"request":{"host":"api.example.test","method":"POST","uri":"/v1/responses"},"status":499,"size":0,"duration":1}
`)
	mainEnable(t, mux, `{"workspaceId":"fixture-workspace","caddyReadEnabled":true,"allowedIp":"192.0.2.10"}`)
	w := request(mux, "POST", "/api/ai/caddy-query", `{"queries":[{"id":"access","view":"access","filters":{`+caddyFixtureWindow+`}}]}`, fixtureIP, false)
	for _, want := range []string{`"bytes_read":80`, `"bytes_read":0`, `"size":120`, `"remote_port":12345`, `"content-length":[1000]`} {
		if w.Code != 200 || !strings.Contains(w.Body.String(), want) {
			t.Errorf("Caddy upload evidence missing %s (status %d)", want, w.Code)
		}
	}
	var response struct {
		Results []caddyQueryResult `json:"results"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || len(response.Results) != 1 || len(response.Results[0].Data) != 3 {
		t.Fatal("Caddy result shape", err)
	}
	counts := 0
	for _, row := range response.Results[0].Data {
		if _, exists := row["bytes_read"]; exists {
			counts++
		}
	}
	if counts != 2 {
		t.Fatal("missing upload count was incorrectly filled")
	}
	w = request(mux, "POST", "/api/ai/caddy-query", `{"queries":[{"id":"upload","view":"access","filters":{`+caddyFixtureWindow+`,"min_bytes_read":0,"max_bytes_read":0}}]}`, fixtureIP, false)
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || len(response.Results[0].Data) != 1 || response.Results[0].Data[0]["bytes_read"] != float64(0) {
		t.Fatal("zero upload filter matched missing record", err)
	}
}

func TestAICaddyDirectRequestIDWorksWithoutMainPermission(t *testing.T) {
	service, _, main, mux := mainFixtureService()
	configureCaddyFixture(t, service, `{"ts":1797836700,"request":{"host":"api.example.test","method":"POST","uri":"/v1/chat/completions","remote_ip":"192.0.2.17"},"resp_headers":{"X-Client-Request-ID":["11111111-1111-4111-8111-111111111111"]},"status":200,"duration":1,"size":1}
{"ts":1797836701,"request":{"host":"api.example.test","method":"POST","uri":"/v1/messages","remote_ip":"192.0.2.17"},"resp_headers":{"X-Client-Request-ID":["22222222-2222-4222-8222-222222222222"]},"status":500,"duration":2,"size":2}
{"ts":1797836702,"request":{"host":"api.example.test","method":"POST","uri":"/v1/messages","remote_ip":"192.0.2.17"},"resp_headers":{"X-Request-ID":["provider-request"]},"status":502,"duration":3,"size":3}
`)
	mainEnable(t, mux, `{"workspaceId":"fixture-workspace","caddyReadEnabled":true,"allowedIp":"192.0.2.10"}`)
	body := `{"queries":[{"id":"req","view":"request","filters":{` + caddyFixtureWindow + `,"client_request_id":"11111111-1111-4111-8111-111111111111"}}]}`
	w := request(mux, "POST", "/api/ai/caddy-query", body, fixtureIP, false)
	aggregate := caddyAggregate(t, w.Body.Bytes())
	if w.Code != 200 || aggregate.Total != 1 || !strings.Contains(w.Body.String(), "exact_id") || strings.Contains(w.Body.String(), "22222222-2222-4222-8222-222222222222") {
		t.Fatalf("direct client request ID: %d %s", w.Code, w.Body)
	}
	if len(main.calls) != 0 {
		t.Fatal("lookup without a main-site grant contacted the main site")
	}
	body = `{"queries":[{"id":"req","view":"request","filters":{` + caddyFixtureWindow + `,"request_id":"provider-request"}}]}`
	w = request(mux, "POST", "/api/ai/caddy-query", body, fixtureIP, false)
	aggregate = caddyAggregate(t, w.Body.Bytes())
	if w.Code != 200 || aggregate.Total != 1 || !strings.Contains(w.Body.String(), `"recorded_id_match":true`) || strings.Contains(w.Body.String(), `"kind":"exact_id"`) {
		t.Fatalf("upstream-overwritable response ID must remain searchable without a false main join: %d %s", w.Code, w.Body)
	}
	user := `{"queries":[{"id":"user","view":"user","filters":{` + caddyFixtureWindow + `,"user_id":18}}]}`
	w = request(mux, "POST", "/api/ai/caddy-query", user, fixtureIP, false)
	if !strings.Contains(w.Body.String(), `"status":"unavailable"`) || strings.Contains(w.Body.String(), "192.0.2.17") {
		t.Fatalf("user-only lookup without evidence: %d %s", w.Code, w.Body)
	}
	for _, filter := range []string{`"file":"/var/log/caddy/other.log"`, `"command":"journalctl"`, `"host":"other.example.test"`} {
		w = request(mux, "POST", "/api/ai/caddy-query", `{"queries":[{"id":"invalid","view":"access","filters":{`+caddyFixtureWindow+","+filter+`}}]}`, fixtureIP, false)
		if strings.Contains(w.Body.String(), `"status":"ok"`) || strings.Contains(w.Body.String(), "192.0.2.17") {
			t.Fatalf("unauthorized filter: %s %d %s", filter, w.Code, w.Body)
		}
	}
}

func TestAICaddyRevocationRemovesDerivedEvidenceAndPreservesDirectRead(t *testing.T) {
	for _, revokeAll := range []bool{false, true} {
		service, store, original, mux := mainFixtureService()
		fixture := &caddyEvidenceFixture{mainFixture: original, afterRead: func() {
			if revokeAll {
				store.caddyAllowed = false
			} else {
				store.mainAllowed = false
			}
		}}
		service.upstreamRead.platform = fixture
		configureCaddyFixture(t, service, `{"ts":1797836700,"request":{"host":"api.example.test","method":"POST","uri":"/v1/chat/completions","remote_ip":"192.0.2.17"},"status":0,"duration":119.91784,"size":0}
`)
		mainEnable(t, mux, `{"workspaceId":"fixture-workspace","caddyReadEnabled":true,"mainReadEnabled":true,"allowedIp":"192.0.2.10"}`)
		body := `{"queries":[{"id":"user","view":"user","filters":{` + caddyFixtureWindow + `,"user_id":18}},{"id":"direct","view":"access","filters":{` + caddyFixtureWindow + `,"status":0}}]}`
		w := request(mux, "POST", "/api/ai/caddy-query", body, fixtureIP, false)
		if revokeAll {
			if w.Code != 403 || strings.Contains(w.Body.String(), "192.0.2.17") || strings.Contains(w.Body.String(), "332068") {
				t.Fatalf("revoked Caddy permission exposed data: %d %s", w.Code, w.Body)
			}
			continue
		}
		var response struct {
			Results []struct {
				Status      string          `json:"status"`
				Data        json.RawMessage `json:"data"`
				Association json.RawMessage `json:"association"`
			} `json:"results"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || w.Code != 200 || len(response.Results) != 2 {
			t.Fatalf("mixed query: %d %v %s", w.Code, err, w.Body)
		}
		if response.Results[0].Status != "unavailable" || len(response.Results[0].Association) != 0 || string(response.Results[0].Data) != "[]" ||
			!strings.Contains(string(response.Results[1].Data), "192.0.2.17") || strings.Contains(w.Body.String(), "332068") {
			t.Fatalf("main revoke leaked association or blocked independent access: %s", w.Body)
		}
	}
}

func TestAICaddyRevocationAndRestartDiscardDerivedErrorWindow(t *testing.T) {
	service, store, original, mux := mainFixtureService()
	fixture := &caddyEvidenceFixture{mainFixture: original, afterRead: func() { store.mainAllowed = false }}
	service.upstreamRead.platform = fixture
	configureCaddyFixture(t, service, `{"ts":1797836700,"request":{"host":"api.example.test","method":"POST","uri":"/v1/chat/completions","remote_ip":"192.0.2.17"},"status":0,"duration":119.91784,"size":0}
`)
	mainEnable(t, mux, `{"workspaceId":"fixture-workspace","caddyReadEnabled":true,"mainReadEnabled":true,"allowedIp":"192.0.2.10"}`)
	w := request(mux, "POST", "/api/ai/caddy-query", `{"queries":[{"id":"error","view":"request","filters":{"error_id":332068}}]}`, fixtureIP, false)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"status":"unavailable"`) || strings.Contains(w.Body.String(), `"window"`) ||
		strings.Contains(w.Body.String(), "07:05:06") || strings.Contains(w.Body.String(), "192.0.2.17") {
		t.Fatalf("revoked error lookup retained derived window/evidence: %d %s", w.Code, w.Body)
	}
	result := caddyQueryResult{Window: map[string]time.Time{"start_time": time.Unix(1797836700, 0)}, Association: &caddyAssociation{}, Missing: []string{"derived"}}
	restarted := caddyRestart(result, caddySnapshotChanged)
	if restarted.Window != nil || restarted.Association != nil || restarted.Missing != nil {
		t.Fatal("cursor rejection retained error-derived fields")
	}
}

func TestAICaddyReviewQueryLabelsDoNotReflectCredentials(t *testing.T) {
	service, _, _, mux := mainFixtureService()
	configureCaddyFixture(t, service, `{"ts":1797836700,"request":{"host":"api.example.test","method":"POST","uri":"/v1/responses"},"status":408}`)
	mainEnable(t, mux, `{"workspaceId":"fixture-workspace","caddyReadEnabled":true,"allowedIp":"192.0.2.10"}`)
	w := request(mux, "POST", "/api/ai/caddy-query", `{"queries":[{"id":"sk-synthetic-canary","view":"access","filters":{`+caddyFixtureWindow+`}},{"id":"ordinary","view":"sk-synthetic-other","filters":{}}]}`, fixtureIP, false)
	if w.Code != 200 || strings.Contains(w.Body.String(), "sk-synthetic-") {
		t.Fatal("Caddy unsafe label reflected")
	}
}

func TestAICaddyNarrowRequestBatchSharesPhysicalRead(t *testing.T) {
	service, _, f, mux := mainFixtureService()
	f.responses = map[string]any{}
	for i := 0; i < 3; i++ {
		f.responses[fmt.Sprintf("/api/v1/admin/ops/errors/%d", i+1)] = mainObject{"id": i + 1, "request_id": fmt.Sprintf("fixture-%d", i+1), "created_at": time.Unix(1797836700+int64(i*20), 0).UTC().Format(time.RFC3339), "client_ip": "192.0.2.17"}
	}
	rows := ""
	for i := 0; i < 3; i++ {
		rows += fmt.Sprintf(`{"ts":%d,"request":{"host":"api.example.test","method":"POST","uri":"/v1/responses","remote_ip":"192.0.2.17"},"request_id":"fixture-%d","status":408,"duration":1}`+"\n", 1797836700+i*20, i+1)
	}
	rows += `{"ts":1797836710,"request":{"host":"other.example.test","method":"POST","uri":"/v1/responses"},"status":408,"bytes_read":999}` + "\n"
	configureCaddyFixture(t, service, rows)
	mainEnable(t, mux, `{"workspaceId":"fixture-workspace","mainReadEnabled":true,"caddyReadEnabled":true,"allowedIp":"192.0.2.10"}`)
	var queries []any
	for i := 0; i < 3; i++ {
		stamp := time.Unix(1797836700+int64(i*20), 0).UTC()
		queries = append(queries, mainObject{"id": fmt.Sprintf("q%d", i), "view": "request", "filters": mainObject{"error_id": i + 1, "method": "POST", "start_time": stamp.Add(-4 * time.Second).Format(time.RFC3339), "end_time": stamp.Add(4 * time.Second).Format(time.RFC3339), "page_size": 10}})
	}
	raw, _ := json.Marshal(mainObject{"queries": queries})
	w := request(mux, "POST", "/api/ai/caddy-query", string(raw), fixtureIP, false)
	var r struct {
		Results []struct {
			Status   string       `json:"status"`
			Data     []mainObject `json:"data"`
			Coverage []struct {
				PhysicalBytes int64 `json:"physicalScannedBytes"`
				PhysicalLines int64 `json:"physicalScannedLines"`
				Shared        bool  `json:"sharedScan"`
				Complete      bool  `json:"complete"`
			} `json:"coverage"`
		} `json:"results"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &r) != nil || len(r.Results) != 3 {
		t.Fatal("batch shape")
	}
	var bytes, lines int64
	for i, result := range r.Results {
		if result.Status != "ok" || len(result.Data) != 1 || result.Data[0]["request_id"] != fmt.Sprintf("fixture-%d", i+1) || result.Data[0]["bytes_read_state"] != "not_recorded" || len(result.Coverage) != 1 || !result.Coverage[0].Complete || !result.Coverage[0].Shared {
			t.Errorf("batch result %d not correct/shared", i)
			continue
		}
		bytes += result.Coverage[0].PhysicalBytes
		lines += result.Coverage[0].PhysicalLines
	}
	if bytes != int64(len(rows)) || lines != 4 {
		t.Errorf("actual physical reads bytes=%d lines=%d want %d/4", bytes, lines, len(rows))
	}
}

func TestAICaddySharedRequestOverlapAndContinuation(t *testing.T) {
	service, _, f, mux := mainFixtureService()
	stamp := time.Unix(1797836700, 0).UTC()
	f.responses = map[string]any{
		"/api/v1/admin/ops/errors/1": mainObject{"id": 1, "request_id": "fixture-first", "created_at": stamp.Format(time.RFC3339), "client_ip": "192.0.2.17"},
		"/api/v1/admin/ops/errors/2": mainObject{"id": 2, "request_id": "fixture-second", "created_at": stamp.Add(time.Second).Format(time.RFC3339), "client_ip": "192.0.2.17"},
	}
	configureCaddyFixture(t, service, `{"ts":1797836700,"request":{"host":"api.example.test","method":"POST","uri":"/v1/responses","remote_ip":"192.0.2.17"},"status":408,"duration":1,"bytes_read":0}
{"ts":1797836701,"request":{"host":"api.example.test","method":"POST","uri":"/v1/responses","remote_ip":"192.0.2.17"},"status":499,"duration":2,"bytes_read":"invalid"}
`)
	mainEnable(t, mux, `{"workspaceId":"fixture-workspace","mainReadEnabled":true,"caddyReadEnabled":true,"allowedIp":"192.0.2.10"}`)
	selector := func(id int, cursor string) mainObject {
		filter := mainObject{"error_id": id, "start_time": stamp.Add(-4 * time.Second).Format(time.RFC3339), "end_time": stamp.Add(4 * time.Second).Format(time.RFC3339), "page_size": 1}
		if cursor != "" {
			filter["cursor"] = cursor
		}
		return mainObject{"id": fmt.Sprintf("q%d", id), "view": "request", "filters": filter}
	}
	read := func(queries ...mainObject) []caddyQueryResult {
		t.Helper()
		raw, _ := json.Marshal(mainObject{"queries": queries})
		w := request(mux, "POST", "/api/ai/caddy-query", string(raw), fixtureIP, false)
		var r struct {
			Results []caddyQueryResult `json:"results"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &r) != nil || len(r.Results) != len(queries) {
			t.Fatal("query failed")
		}
		return r.Results
	}
	shared := read(selector(1, ""), selector(2, ""))
	for i, r := range shared {
		if r.Status != "ok" || len(r.Data) != 1 || r.Aggregate["total"] != float64(2) || !r.Page.HasMore || r.Page.NextCursor == "" || r.Data[0]["bytes_read_state"] != "invalid" {
			t.Fatal("incomplete shared result", i)
		}
		evidence := mainGet(r.Data[0]["association"], "evidence").([]any)
		if mainGet(evidence[0], "id") != float64(i+1) {
			t.Fatal("cross-query association leaked")
		}
		// A shared cursor keeps the same source snapshot when consumed through
		// the ordinary independent query path.
		next := read(selector(i+1, r.Page.NextCursor))[0]
		if next.Status != "ok" || next.Page.HasMore || len(next.Data) != 1 || next.Data[0]["bytes_read"] != float64(0) {
			t.Fatal("shared cursor continuation changed", i)
		}
	}
}

func BenchmarkCaddyNarrowRequestReads(b *testing.B) {
	path := filepath.Join(b.TempDir(), "api-access.log")
	row := `{"ts":1797830000,"request":{"host":"api.example.test","method":"POST","uri":"/v1/responses","headers":{"User-Agent":["synthetic-agent"],"Content-Length":["1024"],"Content-Type":["application/json"]}},"status":200,"duration":2,"size":10}` + "\n"
	file, err := os.Create(path)
	if err != nil {
		b.Fatal(err)
	}
	const size = 64 << 20
	block := strings.Repeat(row, 256)
	for count := 0; count < size; count += len(block) {
		if _, err := file.WriteString(block); err != nil {
			b.Fatal(err)
		}
	}
	if err := file.Close(); err != nil {
		b.Fatal(err)
	}
	grant := caddyGrant{WorkspaceID: "fixture", Hosts: []string{"api.example.test"}}
	source := caddySource{caddySourceConfig: caddySourceConfig{ID: "fixture", Name: "fixture", AccessFile: path, Grants: []caddyGrant{grant}}}
	bench := func(b *testing.B, shared bool) {
		var physical int64
		for k := 0; k < b.N; k++ {
			coverages := make([]caddyCoverage, 3)
			windows := make([]caddyAccessScan, 3)
			for i := range windows {
				coverages[i].Complete = true
				stamp := time.Unix(1797836700+int64(i*20), 0)
				windows[i] = caddyAccessScan{start: stamp.Add(-4 * time.Second), end: stamp.Add(4 * time.Second), coverage: &coverages[i], visit: func(caddyRecord) {}}
			}
			read := func(windows []caddyAccessScan) {
				coverage := caddyCoverage{Complete: true}
				files, err := openSnapshot(source, nil, &coverage)
				if err != nil {
					b.Fatal(err)
				}
				scanAccessWindows(context.Background(), source, grant, files, &caddyRangeCache{}, windows)
				closeCaddyFiles(files)
			}
			if shared {
				read(windows)
			} else {
				for i := range windows {
					read(windows[i : i+1])
				}
			}
			for _, coverage := range coverages {
				if !coverage.Complete {
					b.Fatal("incomplete benchmark")
				}
				physical += coverage.PhysicalBytes
			}
		}
		b.ReportMetric(float64(physical)/float64(b.N)/(1<<20), "physical-MiB/op")
	}
	b.Run("three-independent", func(b *testing.B) { bench(b, false) })
	b.Run("shared", func(b *testing.B) { bench(b, true) })
}
