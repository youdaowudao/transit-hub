package chanshui

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"transithub/backend/internal/config"
	"transithub/backend/internal/modules/auth"
	"transithub/backend/internal/modules/connection_health"
	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/authctx"
)

const testReportID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const testKey = "server-only-fixture-secret"

var testOwner = Owner{"user-a", "workspace-a"}

type fakeWorkspace struct{}

func (fakeWorkspace) RequireCurrentID(context.Context, string) (string, error) {
	return "workspace-a", nil
}

type fakeTargets struct {
	calls                        atomic.Int32
	protocol, auth, address, key string
}

func (f *fakeTargets) ListAuditTargets(context.Context, string) ([]connection_health.AuditTarget, error) {
	return []connection_health.AuditTarget{{TargetID: "account-a", AccountName: "账号A"}}, nil
}
func (f *fakeTargets) ResolveAuditContext(context.Context, string, string, string, bool) (connection_health.AuditContext, error) {
	f.calls.Add(1)
	protocol, address, key := f.protocol, f.address, f.key
	if protocol == "" {
		protocol = "chat"
	}
	if address == "" {
		address = "https://fixture.invalid"
	}
	if key == "" {
		key = testKey
	}
	return connection_health.AuditContext{WorkspaceID: "workspace-a", TargetID: "account-a", AccountID: "a", AccountName: "账号A", GroupID: "group-a", GroupName: "分组A", BaseURL: address, Protocol: protocol, CanRun: true, Credential: upstream.ProbeCredential{BaseURL: address, Key: key, AnthropicAuth: f.auth}}, nil
}

type testRoundTrip func(*http.Request) (*http.Response, error)

func (f testRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func fakeResponse(status int, body string) (*http.Response, error) {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

type fakeAuthor struct {
	fn             testRoundTrip
	starts         atomic.Int32
	availableCalls atomic.Int32
}

type fakeManager struct {
	status      string
	job         unitJob
	stopping    bool
	err         error
	starts      int
	stops       int
	resets      int
	connections int
}

func (m *fakeManager) state(context.Context) (string, unitJob, bool, error) {
	return m.status, m.job, m.stopping, m.err
}
func (m *fakeManager) reset(context.Context)                      { m.resets++ }
func (m *fakeManager) start(context.Context, RuntimeConfig) error { m.starts++; return nil }
func (m *fakeManager) stop(context.Context) error                 { m.stops++; return nil }
func (m *fakeManager) close()                                     {}

type fakeAuth struct{}

func (fakeAuth) CurrentUser(_ context.Context, token string) (auth.CurrentUser, error) {
	if token != "session-fixture" {
		return auth.CurrentUser{}, fmt.Errorf("invalid fixture session")
	}
	return auth.CurrentUser{ID: "user-a"}, nil
}

func fixture(t *testing.T) (*Service, *fakeAuthor, *fakeTargets) {
	t.Helper()
	author, targets := &fakeAuthor{}, &fakeTargets{}
	s := NewService(config.Config{ChanshuiEnabled: true}, fakeWorkspace{}, targets)
	s.auth = fakeAuth{}
	s.reports = &fakeReports{}
	manager := &fakeManager{status: "active"}
	s.runtime.connect = func(context.Context) (unitManager, error) {
		author.availableCalls.Add(1)
		return manager, nil
	}
	s.runtime.client.Transport = testRoundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/api/ready" {
			return fakeResponse(200, `{"status":"ready"}`)
		}
		if r.URL.Path == "/api/detect" && r.Method == http.MethodPost {
			author.starts.Add(1)
		}
		if author.fn != nil {
			return author.fn(r)
		}
		return nil, fmt.Errorf("unexpected author request: %s", r.URL.Path)
	})
	s.proxy = s.newProxy()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = s.Shutdown(ctx)
	})
	return s, author, targets
}

func startInput() DetectInput {
	return DetectInput{TargetID: "account-a", GroupID: "group-a", Model: "model-a", ExpectedContext: ExpectedContext{"workspace-a", "account-a", "group-a", "https://fixture.invalid", "chat"}}
}

func TestServiceMapsConfiguredAnthropicAuthentication(t *testing.T) {
	for _, item := range []struct {
		name, source, want string
		reject             bool
	}{{"bearer", "authorization_bearer", "bearer", false}, {"api-key", "x_api_key", "x_api_key", false}, {"unknown", "unsupported", "", true}, {"missing", "", "", true}} {
		t.Run(item.name, func(t *testing.T) {
			s, f, targets := fixture(t)
			targets.protocol, targets.auth = "anthropic", item.source
			input := startInput()
			input.ExpectedContext.Protocol = "anthropic"
			var body map[string]string
			f.fn = func(r *http.Request) (*http.Response, error) {
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
				return fakeResponse(202, `{"report_id":"`+testReportID+`"}`)
			}
			_, err := s.detect(t.Context(), testOwner, input)
			if item.reject {
				if err == nil || f.starts.Load() != 0 {
					t.Fatal("unknown or missing Messages authentication accepted")
				}
				return
			}
			if err != nil || f.starts.Load() != 1 || body["anthropic_auth"] != item.want || body["protocol"] != "anthropic" {
				t.Fatalf("configured authentication mapping failed: source=%s received=%s err=%v", item.source, body["anthropic_auth"], err)
			}
		})
	}
}

func request(t *testing.T, s *Service, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	raw, _ := json.Marshal(body)
	r := httptest.NewRequest(method, "/api/chanshui"+path, strings.NewReader(string(raw)))
	r = r.WithContext(authctx.WithUserID(r.Context(), testOwner.UserID))
	r.Header.Set(WorkspaceHeader, testOwner.WorkspaceID)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func TestContextNeverSerializesServerCredential(t *testing.T) {
	s, _, _ := fixture(t)
	w := request(t, s, "GET", "/targets/account-a/context?groupId=group-a", nil)
	if w.Code != 200 || strings.Contains(w.Body.String(), testKey) || !strings.Contains(w.Body.String(), "expectedContext") {
		t.Fatalf("unsafe context: %d", w.Code)
	}
}

func TestUnauthenticatedAPIAndDisabledFeatureDoNotExecute(t *testing.T) {
	s, f, _ := fixture(t)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest("GET", "/api/chanshui/settings", nil))
	if w.Code != 401 {
		t.Fatalf("unauthorized=%d", w.Code)
	}
	s.cfg.ChanshuiEnabled = false
	w = request(t, s, "GET", "/settings", nil)
	if w.Code != 503 || f.availableCalls.Load() != 0 {
		t.Fatal("disabled feature executed")
	}
}

func loggedPage(path string) *http.Request {
	r := httptest.NewRequest("GET", path, nil)
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: "session-fixture"})
	return r
}

func TestStaticMissingAssetNeverFallsBackToVue(t *testing.T) {
	s, _, _ := fixture(t)
	s.webDir = t.TempDir()
	if err := os.WriteFile(filepath.Join(s.webDir, "index.html"), []byte("detector"), 0600); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	s.StaticHandler().ServeHTTP(w, httptest.NewRequest("GET", "/chanshui/", nil))
	if w.Code != 401 {
		t.Fatalf("unauthenticated page = %d", w.Code)
	}
	for _, item := range []struct {
		path   string
		status int
	}{{"/chanshui/", 200}, {"/chanshui/_next/missing.js", 404}, {"/chanshui/settings", 404}, {"/chanshui/../private", 404}} {
		w := httptest.NewRecorder()
		s.StaticHandler().ServeHTTP(w, loggedPage(item.path))
		if w.Code != item.status {
			t.Fatalf("%s = %d", item.path, w.Code)
		}
	}
}

func TestModelsUseResolvedCredentialAndPreserveUpstreamOrder(t *testing.T) {
	s, f, _ := fixture(t)
	f.fn = func(r *http.Request) (*http.Response, error) {
		var body map[string]string
		if r.URL.Path != "/api/models" || json.NewDecoder(r.Body).Decode(&body) != nil || body["key"] != testKey || body["base_url"] != "https://fixture.invalid" {
			t.Fatal("model read used wrong endpoint or credential")
		}
		return fakeResponse(200, `{"models":["a-model","Bearer synthetic-model-fixture","gpt-6.1-sol","z-model"]}`)
	}
	w := request(t, s, "POST", "/targets/account-a/models", map[string]any{"groupId": "group-a", "expectedContext": startInput().ExpectedContext})
	if w.Code != 200 || !strings.Contains(w.Body.String(), `[{"id":"a-model"},{"id":"gpt-6.1-sol"},{"id":"z-model"}]`) || strings.Contains(w.Body.String(), testKey) || f.starts.Load() != 0 {
		t.Fatalf("model list changed, exposed a key or started a task: %d", w.Code)
	}
}

func TestModelsSpecificErrorIsRedactedAndDoesNotStartDetection(t *testing.T) {
	s, f, _ := fixture(t)
	f.fn = func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/api/models" {
			t.Fatal("unexpected endpoint")
		}
		return fakeResponse(502, `{"error":"上游要求请求头 anthropic-version，已拒绝 `+testKey+`"}`)
	}
	w := request(t, s, "POST", "/targets/account-a/models", map[string]any{"groupId": "group-a", "expectedContext": startInput().ExpectedContext})
	if w.Code != 502 || !strings.Contains(w.Body.String(), "上游要求请求头 anthropic-version") || strings.Contains(w.Body.String(), testKey) || f.starts.Load() != 0 {
		t.Fatalf("upstream error lost cause or leaked credentials: %d", w.Code)
	}
}
