package ai_call

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"transithub/backend/internal/modules/chanshui"
	"transithub/backend/internal/modules/connection_health"
	"transithub/backend/internal/shared/authctx"
)

const fixtureIP = "192.0.2.10"
const wrongIP = "192.0.2.11"

var fixtureOwner = chanshui.Owner{UserID: "fixture-user", WorkspaceID: "fixture-workspace"}

type fixtureWorkspace struct{}

func (fixtureWorkspace) RequireCurrentID(context.Context, string) (string, error) {
	return fixtureOwner.WorkspaceID, nil
}

type memoryStore struct {
	allowed           bool
	readAllowed       bool
	mainAllowed       bool
	caddyAllowed      bool
	caddyConfig       string
	caddyOrigin       string
	caddyLocalAllowed bool
	mainDetailsOrigin string
	ip                string
	mode              string
	items             []task
}

func (m *memoryStore) enabled(_ context.Context, o chanshui.Owner) (bool, error) {
	return m.allowed && m.ip != "" && o == fixtureOwner, nil
}
func (m *memoryStore) settings(_ context.Context, o chanshui.Owner) (permissionSettings, error) {
	if o != fixtureOwner {
		return permissionSettings{Mode: directSource}, nil
	}
	mode := m.mode
	if mode == "" {
		mode = directSource
	}
	return permissionSettings{Enabled: m.allowed, UpstreamReadEnabled: m.readAllowed, MainReadEnabled: m.mainAllowed, MainReadDetailsEnabled: m.mainDetailsOrigin != "", MainDetailsOrigin: m.mainDetailsOrigin, CaddyReadEnabled: m.caddyAllowed, CaddyConfig: m.caddyConfig, CaddyOrigin: m.caddyOrigin, CaddyLocalAllowed: m.caddyLocalAllowed, IP: m.ip, Mode: mode}, nil
}
func (m *memoryStore) workspaces(_ context.Context, ips sourceIPs, workspace string, read ...bool) ([]authorizedWorkspace, error) {
	ip := ips.Direct
	if m.mode == cloudflareSource {
		ip = ips.Cloudflare
	}
	allowed := m.allowed
	if len(read) > 0 && read[0] {
		allowed = m.readAllowed
	}
	if allowed && ip == m.ip && ip != "" && (workspace == "" || workspace == fixtureOwner.WorkspaceID) {
		return []authorizedWorkspace{{Owner: fixtureOwner, WorkspaceID: fixtureOwner.WorkspaceID, Name: "fixture"}}, nil
	}
	return nil, nil
}
func (m *memoryStore) mainWorkspaces(_ context.Context, ips sourceIPs, workspace string) ([]authorizedWorkspace, error) {
	ip := ips.Direct
	if m.mode == cloudflareSource {
		ip = ips.Cloudflare
	}
	if m.mainAllowed && ip != "" && ip == m.ip && (workspace == "" || workspace == fixtureOwner.WorkspaceID) {
		return []authorizedWorkspace{{Owner: fixtureOwner, WorkspaceID: fixtureOwner.WorkspaceID, Name: "fixture", MainDetailsOrigin: m.mainDetailsOrigin}}, nil
	}
	return nil, nil
}
func (m *memoryStore) caddyWorkspaces(_ context.Context, ips sourceIPs, workspace string) ([]authorizedWorkspace, error) {
	ip := ips.Direct
	if m.mode == cloudflareSource {
		ip = ips.Cloudflare
	}
	if m.caddyAllowed && ip != "" && ip == m.ip && (workspace == "" || workspace == fixtureOwner.WorkspaceID) {
		return []authorizedWorkspace{{Owner: fixtureOwner, WorkspaceID: fixtureOwner.WorkspaceID, Name: "fixture", CaddyConfig: m.caddyConfig, CaddyOrigin: m.caddyOrigin, CaddyLocalAllowed: m.caddyLocalAllowed}}, nil
	}
	return nil, nil
}
func (m *memoryStore) updatePermissions(_ context.Context, o chanshui.Owner, enabled, read *bool, ip, mode string, main ...readPermissionUpdate) error {
	if o != fixtureOwner {
		return errDisabled
	}
	detection, reading := m.allowed, m.readAllowed
	if enabled != nil {
		detection = *enabled
	}
	if read != nil {
		reading = *read
	}
	mainAllowed, origin, caddy := m.mainAllowed, m.mainDetailsOrigin, m.caddyAllowed
	caddyConfig := m.caddyConfig
	if len(main) > 0 {
		u := main[0]
		if u.Enabled != nil {
			mainAllowed = *u.Enabled
		}
		if u.Details != nil {
			if *u.Details && (!mainAllowed || u.Origin == "") {
				return errInvalidMainDetails
			}
			if *u.Details {
				origin = u.Origin
			} else {
				origin = ""
			}
		}
		if u.CaddyEnabled != nil {
			caddy = *u.CaddyEnabled
		}
		if u.CaddyConfig != nil {
			caddyConfig = *u.CaddyConfig
			if enabled == nil && read == nil && u.Enabled == nil && u.Details == nil && u.CaddyEnabled == nil {
				ip, mode = m.ip, m.mode
				if mode == "" {
					mode = directSource
				}
			}
		}
	}
	if !mainAllowed {
		origin = ""
	}
	if (detection || reading || mainAllowed || caddy && (m.ip != "" || len(main) > 0 && main[0].CaddyEnabled != nil)) && ip == "" {
		return errInvalidPermissionIP
	}
	m.allowed, m.readAllowed, m.ip, m.mode = detection, reading, ip, mode
	m.mainAllowed, m.mainDetailsOrigin = mainAllowed, origin
	m.caddyAllowed = caddy
	m.caddyConfig = caddyConfig
	return nil
}
func (m *memoryStore) enqueue(_ context.Context, t task, ips sourceIPs) (task, error) {
	ip := ips.Direct
	if m.mode == cloudflareSource {
		ip = ips.Cloudflare
	}
	if !m.allowed || ip != m.ip {
		return task{}, errDisabled
	}
	for _, item := range m.items {
		if item.Owner == t.Owner && item.RequestID == t.RequestID {
			if !item.matchesRequest(t) {
				return task{}, errConflict
			}
			return item, nil
		}
	}
	if t.Preset == "" {
		t.Preset = chanshui.DefaultDetectionPreset
	}
	t.Status = "queued"
	m.items = append(m.items, t)
	return t, nil
}
func (m *memoryStore) get(_ context.Context, o chanshui.Owner, id string) (task, error) {
	for _, item := range m.items {
		if item.Owner == o && item.RequestID == id {
			return item, nil
		}
	}
	return task{}, pgx.ErrNoRows
}
func (m *memoryStore) recover(context.Context) error { return nil }
func (m *memoryStore) next(context.Context) (task, error) {
	for i, item := range m.items {
		if item.Status == "queued" {
			item.Status = "submitting"
			m.items[i] = item
			return item, nil
		}
	}
	return task{}, pgx.ErrNoRows
}
func (m *memoryStore) update(_ context.Context, t task) error {
	for i, item := range m.items {
		if item.RequestID == t.RequestID && item.Owner == t.Owner {
			m.items[i] = t
		}
	}
	return nil
}

type fakeDetector struct {
	submitted       []string
	lastInput       chanshui.AIDetectionInput
	status          string
	reject          *chanshui.Problem
	from, to        time.Time
	historicalOwner chanshui.Owner
}

func (f *fakeDetector) SubmitAI(_ context.Context, o chanshui.Owner, i chanshui.AIDetectionInput, begin func() bool) (chanshui.AIDetectionReceipt, error) {
	if o != fixtureOwner || !begin() {
		return chanshui.AIDetectionReceipt{}, makeProblem("permission", "denied", "not_started", false)
	}
	f.submitted = append(f.submitted, i.AccountID)
	f.lastInput = i
	if f.reject != nil {
		return chanshui.AIDetectionReceipt{}, f.reject
	}
	return chanshui.AIDetectionReceipt{ReportID: strings.Repeat("a", 32)}, nil
}
func (f *fakeDetector) ReadAIReport(_ context.Context, _ string) (json.RawMessage, error) {
	return json.RawMessage(`{"status":"` + f.status + `","probes":[{"id":"iq","error":"fixture upstream rate limit"}],"verdict":{"iq":{"answers":[{"answer":"full evidence"}]},"cache":{"samples":[1,2]}}}`), nil
}
func (f *fakeDetector) AICatalog(_ context.Context, owner chanshui.Owner) (connection_health.AuditCatalog, error) {
	return connection_health.AuditCatalog{WorkspaceID: owner.WorkspaceID}, nil
}
func (f *fakeDetector) AIHistory(_ context.Context, o chanshui.Owner, from, to time.Time) ([]chanshui.Report, error) {
	f.from = from
	f.to = to
	f.historicalOwner = o
	return []chanshui.Report{{ReportID: "old-report", Model: "model-a"}}, nil
}
func (f *fakeDetector) AIHistoryReport(ctx context.Context, o chanshui.Owner, id string) (json.RawMessage, error) {
	f.historicalOwner = o
	if id != "old-report" {
		return nil, &chanshui.Problem{Status: 404, Message: "没有找到此工作区的报告"}
	}
	return f.ReadAIReport(ctx, id)
}

func setupFixture() (*Service, *memoryStore, *fakeDetector, *http.ServeMux) {
	store := &memoryStore{}
	d := &fakeDetector{status: "running"}
	service := &Service{store: store, workspace: fixtureWorkspace{}, detector: d, available: true, wake: make(chan struct{}, 1)}
	mux := http.NewServeMux()
	RegisterRoutes(mux, service)
	return service, store, d, mux
}
func request(mux *http.ServeMux, method, path, body, ip string, human bool) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	if ip != "" {
		r.RemoteAddr = ip + ":12345"
	}
	if human {
		r = r.WithContext(authctx.WithUserID(r.Context(), fixtureOwner.UserID))
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w
}
func TestAIIndependentPermissionQueueIdempotencyAndReport(t *testing.T) {
	service, store, d, mux := setupFixture()
	body := `{"requestId":"first","accountId":"637","groupId":"61","model":"gpt-6.2-sol","preset":"deep"}`
	if w := request(mux, "POST", "/api/ai/detections", body, wrongIP, true); w.Code != 403 {
		t.Fatal(w.Code)
	}
	if w := request(mux, "POST", "/api/ai/detections", body, fixtureIP, false); w.Code != 403 {
		t.Fatal(w.Code)
	}
	if w := request(mux, "PUT", "/api/settings/ai-call", `{"workspaceId":"fixture-workspace","enabled":true,"allowedIp":"192.0.2.10"}`, fixtureIP, false); w.Code != 401 {
		t.Fatal(w.Code)
	}
	if w := request(mux, "PUT", "/api/settings/ai-call", `{"workspaceId":"fixture-workspace","enabled":true,"allowedIp":"192.0.2.10"}`, "", true); w.Code != 200 || !strings.Contains(w.Body.String(), `"enabled":true`) {
		t.Fatal(w.Code, w.Body)
	}
	if w := request(mux, "GET", "/api/ai/workspaces", "", wrongIP, false); w.Code != 403 {
		t.Fatal(w.Code, w.Body)
	}
	if w := request(mux, "GET", "/api/ai/workspaces", "", fixtureIP, false); w.Code != 200 || !strings.Contains(w.Body.String(), fixtureOwner.WorkspaceID) {
		t.Fatal(w.Code, w.Body)
	}
	if w := request(mux, "POST", "/api/ai/detections", body, wrongIP, false); w.Code != 403 {
		t.Fatal(w.Code, w.Body)
	}
	for i := 0; i < 2; i++ {
		if w := request(mux, "POST", "/api/ai/detections", body, fixtureIP, false); w.Code != 202 || !strings.Contains(w.Body.String(), `"status":"queued"`) {
			t.Fatal(w.Code, w.Body)
		}
	}
	if len(store.items) != 1 {
		t.Fatal("duplicate queue item")
	}
	if w := request(mux, "POST", "/api/ai/detections", strings.Replace(body, "637", "638", 1), fixtureIP, false); w.Code != 409 {
		t.Fatal(w.Code)
	}
	if w := request(mux, "POST", "/api/ai/detections", strings.Replace(body, `"preset":"deep"`, `"preset":"deep","key":"injected"`, 1), fixtureIP, false); w.Code != 422 {
		t.Fatal(w.Code)
	}
	second := strings.Replace(strings.Replace(body, "first", "second", 1), "637", "638", 1)
	if w := request(mux, "POST", "/api/ai/detections", second, fixtureIP, false); w.Code != 202 {
		t.Fatal(w.Code)
	}
	item, _ := store.next(t.Context())
	if item.RequestID != "first" || !service.submit(t.Context(), &item) || item.Status != "running" {
		t.Fatal(item)
	}
	path := "/api/ai/detections/first?workspaceId=fixture-workspace"
	for _, status := range []string{"running", "partial"} {
		d.status = status
		w := request(mux, "GET", path, "", fixtureIP, false)
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"status":"`+status+`"`) || !strings.Contains(w.Body.String(), "full evidence") || !strings.Contains(w.Body.String(), "fixture upstream rate limit") {
			t.Fatal(w.Code, w.Body)
		}
	}
	if len(d.submitted) != 1 {
		t.Fatal(d.submitted)
	}
	service.waitForReport(t.Context(), &item)
	next, _ := store.next(t.Context())
	if next.RequestID != "second" {
		t.Fatal(next)
	}
	d.reject = makeProblem("submission", "上游返回限流，请联系管理员检查额度", "not_started", true)
	service.submit(t.Context(), &next)
	w := request(mux, "GET", "/api/ai/detections/second?workspaceId=fixture-workspace", "", fixtureIP, false)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "上游返回限流") || !strings.Contains(w.Body.String(), `"status":"failed"`) {
		t.Fatal(w.Code, w.Body)
	}
	if w := request(mux, "GET", strings.Replace(path, "fixture-workspace", "other", 1), "", fixtureIP, false); w.Code != 403 {
		t.Fatal(w.Code)
	}
	if w := request(mux, "GET", "/api/ai/reports?workspaceId=fixture-workspace&from=2026-12-19T00:00:00Z&to=2026-12-20T00:00:00Z", "", fixtureIP, false); w.Code != 200 || !strings.Contains(w.Body.String(), "old-report") || d.from.Day() != 19 || d.to.Day() != 20 || d.historicalOwner != fixtureOwner {
		t.Fatal(w.Code, w.Body)
	}
	if w := request(mux, "GET", "/api/ai/reports/old-report?workspaceId=fixture-workspace", "", fixtureIP, false); w.Code != 200 || !strings.Contains(w.Body.String(), "full evidence") {
		t.Fatal(w.Code, w.Body)
	}
	if w := request(mux, "GET", "/api/ai/reports/old-report/vision.png?workspaceId=fixture-workspace", "", fixtureIP, false); w.Code != 200 || w.Header().Get("Content-Type") != "image/png" || w.Body.String() != "fixture PNG" {
		t.Fatal(w.Code, w.Body)
	}
	if w := request(mux, "GET", "/api/ai/reports/old-report/vision.png?workspaceId=other", "", fixtureIP, false); w.Code != 403 {
		t.Fatal(w.Code)
	}
	if w := request(mux, "GET", "/api/ai/reports/other?workspaceId=fixture-workspace", "", fixtureIP, false); w.Code != 404 {
		t.Fatal(w.Code)
	}
	if w := request(mux, "GET", "/api/ai/reports?workspaceId=fixture-workspace&from=bad", "", fixtureIP, false); w.Code != 422 {
		t.Fatal(w.Code)
	}
	if w := request(mux, "PUT", "/api/settings/ai-call", `{"workspaceId":"fixture-workspace","enabled":false,"allowedIp":"192.0.2.10"}`, "", true); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if w := request(mux, "GET", path, "", fixtureIP, false); w.Code != 403 {
		t.Fatal(w.Code)
	}
}

func TestUnknownSubmissionNeverRetries(t *testing.T) {
	service, store, d, mux := setupFixture()
	store.allowed = true
	store.ip = fixtureIP
	body := `{"workspaceId":"fixture-workspace","requestId":"lost","accountId":"637","groupId":"61","model":"gpt-6.2-sol","preset":"deep"}`
	request(mux, "POST", "/api/ai/detections", body, fixtureIP, false)
	item, _ := store.next(t.Context())
	d.reject = makeProblem("submission", "受理响应丢失", "unknown", false)
	service.submit(t.Context(), &item)
	if item.Status != "unknown" {
		t.Fatal(item)
	}
	if w := request(mux, "POST", "/api/ai/detections", body, fixtureIP, false); w.Code != 202 || !strings.Contains(w.Body.String(), `"status":"unknown"`) {
		t.Fatal(w.Code, w.Body)
	}
	if _, err := store.next(t.Context()); err != pgx.ErrNoRows || len(d.submitted) != 1 {
		t.Fatal(err, d.submitted)
	}
}

func TestKnownQueueRejectionWaitsWithoutTreatingItAsAccepted(t *testing.T) {
	service, store, detector, mux := setupFixture()
	store.allowed = true
	store.ip = fixtureIP
	body := `{"workspaceId":"fixture-workspace","requestId":"wait","accountId":"637","groupId":"61","model":"gpt-6.2-sol","preset":"deep"}`
	request(mux, "POST", "/api/ai/detections", body, fixtureIP, false)
	item, _ := store.next(t.Context())
	detector.reject = &chanshui.Problem{Status: 429, Step: "submission", Message: "检测队列已满", OperationResult: "not_started", Retryable: true}
	service.submit(t.Context(), &item)
	if item.Status != "queued" || item.ReportID != "" {
		t.Fatal(item)
	}
	item, _ = store.next(t.Context())
	detector.reject = nil
	service.submit(t.Context(), &item)
	if item.Status != "running" || item.Problem != nil || item.ReportID == "" {
		t.Fatal(item)
	}
}

func (f *fakeDetector) AIHistoryImage(_ context.Context, o chanshui.Owner, id string) ([]byte, error) {
	f.historicalOwner = o
	if id != "old-report" {
		return nil, &chanshui.Problem{Status: 404, Message: "没有找到此工作区的报告"}
	}
	return []byte("fixture PNG"), nil
}

func TestIPChangeRevokesOldCallerAndAllowsNewCaller(t *testing.T) {
	_, store, _, mux := setupFixture()
	store.allowed = true // Previously enabled row has no IP after migration.
	if w := request(mux, "GET", "/api/ai/workspaces", "", fixtureIP, false); w.Code != 403 {
		t.Fatal(w.Code)
	}
	save := func(ip string) {
		body := `{"workspaceId":"fixture-workspace","enabled":true,"allowedIp":"` + ip + `"}`
		if w := request(mux, "PUT", "/api/settings/ai-call", body, "", true); w.Code != 200 {
			t.Fatal(w.Code, w.Body)
		}
	}
	save(fixtureIP)
	if w := request(mux, "GET", "/api/ai/detection-targets", "", fixtureIP, false); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	save(wrongIP)
	if w := request(mux, "GET", "/api/ai/detection-targets", "", fixtureIP, false); w.Code != 403 {
		t.Fatal(w.Code, w.Body)
	}
	if w := request(mux, "GET", "/api/ai/detection-targets", "", wrongIP, false); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
}

func TestCloudflareModeRejectsDirectAndForgedHeaders(t *testing.T) {
	_, _, _, mux := setupFixture()
	save := func(mode string) {
		body := `{"workspaceId":"fixture-workspace","enabled":true,"allowedIp":"192.0.2.10","ipSource":"` + mode + `"}`
		if w := request(mux, "PUT", "/api/settings/ai-call", body, "", true); w.Code != 200 {
			t.Fatal(w.Code, w.Body)
		}
	}
	invoke := func(peer, cf, xff string) int {
		r := httptest.NewRequest("GET", "/api/ai/workspaces", nil)
		r.RemoteAddr = peer
		if cf != "" {
			r.Header.Set("CF-Connecting-IP", cf)
		}
		if xff != "" {
			r.Header.Set("X-Forwarded-For", xff)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w.Code
	}
	save(cloudflareSource)
	if got := invoke("127.0.0.1:1234", fixtureIP, wrongIP); got != 200 {
		t.Fatal(got)
	}
	for _, peer := range []string{fixtureIP + ":1234", wrongIP + ":1234"} {
		if got := invoke(peer, fixtureIP, fixtureIP); got != 403 {
			t.Fatal(got)
		}
	}
	if got := invoke("127.0.0.1:1234", "", fixtureIP); got != 403 {
		t.Fatal(got)
	}
	if got := invoke("127.0.0.1:1234", wrongIP, fixtureIP); got != 403 {
		t.Fatal(got)
	}
	save(directSource)
	if got := invoke("127.0.0.1:1234", fixtureIP, ""); got != 403 {
		t.Fatal(got)
	}
	if got := invoke(fixtureIP+":1234", wrongIP, wrongIP); got != 200 {
		t.Fatal(got)
	}
}

func TestDetectionQueueKeepsAdvancedOptionsAndRejectsChangedRequest(t *testing.T) {
	service, store, detector, mux := setupFixture()
	store.allowed, store.ip = true, "192.0.2.10"
	body := `{"requestId":"options","accountId":"637","groupId":"61","model":"gpt-6.2-sol","preset":"standard","protocol":"openai","conversation":true,"force_cache":true,"concurrency":8,"timeout":120}`
	for i := 0; i < 2; i++ {
		if w := request(mux, "POST", "/api/ai/detections", body, fixtureIP, false); w.Code != 202 {
			t.Fatal(w.Code, w.Body)
		}
	}
	if w := request(mux, "POST", "/api/ai/detections", strings.Replace(body, `"concurrency":8`, `"concurrency":9`, 1), fixtureIP, false); w.Code != 409 {
		t.Fatal("altered options accepted with same request ID", w.Code)
	}
	if w := request(mux, "POST", "/api/ai/detections", strings.Replace(body, `"concurrency":8`, `"concurrency":65`, 1), fixtureIP, false); w.Code != 422 {
		t.Fatal("invalid concurrency queued", w.Code)
	}
	item, err := store.next(t.Context())
	if err != nil || !service.submit(t.Context(), &item) || len(store.items) != 1 {
		t.Fatal(item, err)
	}
	want := chanshui.DetectionOptions{Protocol: "openai", Conversation: true, ForceCache: true, Concurrency: 8, Timeout: 120}
	if detector.lastInput.DetectionOptions != want {
		t.Fatalf("queue lost options: %+v", detector.lastInput.DetectionOptions)
	}
}

func TestExistingTaskWithoutPresetRemainsIdempotentAfterDefaultChange(t *testing.T) {
	_, store, _, mux := setupFixture()
	store.allowed, store.ip = true, fixtureIP
	store.items = []task{{Owner: fixtureOwner, RequestID: "old", Status: "done", AIDetectionInput: chanshui.AIDetectionInput{AccountID: "637", GroupID: "61", Model: "gpt-6.2-sol", Preset: "fast", DetectionOptions: chanshui.DetectionOptions{Protocol: chanshui.LegacyGroupProtocol}}}}
	body := `{"requestId":"old","accountId":"637","groupId":"61","model":"gpt-6.2-sol"}`
	if w := request(mux, "POST", "/api/ai/detections", body, fixtureIP, false); w.Code != 202 || !strings.Contains(w.Body.String(), `"preset":"fast"`) {
		t.Fatal("old task not returned", w.Code)
	}
	if w := request(mux, "POST", "/api/ai/detections", strings.TrimSuffix(body, "}")+`,"preset":"deep"}`, fixtureIP, false); w.Code != 409 {
		t.Fatal("explicit change accepted", w.Code)
	}
	if w := request(mux, "POST", "/api/ai/detections", strings.Replace(body, `"old"`, `"new"`, 1), fixtureIP, false); w.Code != 202 || !strings.Contains(w.Body.String(), `"preset":"deep"`) {
		t.Fatal("new default incorrect", w.Code)
	}
}
