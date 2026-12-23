package chanshui

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"transithub/backend/internal/shared/authctx"
)

func TestAuthorUnitStartAndReadyGate(t *testing.T) {
	for _, tc := range []struct {
		name         string
		unit         fakeManager
		ready        bool
		status       int
		start, reset int
	}{
		{name: "stopping", unit: fakeManager{status: "active", job: unitJob{ID: 42}, stopping: true}, ready: true, status: 503},
		{name: "deactivating", unit: fakeManager{status: "deactivating"}, ready: true, status: 503},
		{name: "active not ready", unit: fakeManager{status: "active"}, status: 503},
		{name: "active adopted", unit: fakeManager{status: "active"}, ready: true, status: 200},
		{name: "pending start adopted", unit: fakeManager{status: "inactive", job: unitJob{ID: 42}}, ready: true, status: 200},
		{name: "missing starts", unit: fakeManager{err: dbus.Error{Name: "org.freedesktop.systemd1.NoSuchUnit"}}, ready: true, status: 200, start: 1},
		{name: "failed starts", unit: fakeManager{status: "failed"}, ready: true, status: 200, start: 1, reset: 1},
		{name: "query error no start", unit: fakeManager{err: errors.New("access denied")}, ready: true, status: 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, _ := fixture(t)
			s.runtime.connect = func(context.Context) (unitManager, error) { return &tc.unit, nil }
			s.runtime.prepare = func() error { return nil }
			s.runtime.readyFor = 30 * time.Millisecond
			forwarded := 0
			s.runtime.client.Transport = testRoundTrip(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/api/ready" {
					if tc.ready {
						return fakeResponse(200, `{}`)
					}
					return fakeResponse(503, `{}`)
				}
				forwarded++
				if r.URL.Path != "/api/test" || r.Host != "hub.test:5444" || r.Header.Get("Origin") != "http://hub.test:5444" || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
					t.Errorf("incorrect forwarding path, host, origin or session stripping")
				}
				return fakeResponse(200, `{"ok":true}`)
			})
			s.proxy = s.newProxy()
			r := loggedPage("http://hub.test:5444/chanshui/api/test")
			r.Header.Set("Origin", "http://hub.test:5444")
			r.Header.Set("Authorization", "Bearer session-fixture")
			w := httptest.NewRecorder()
			s.StaticHandler().ServeHTTP(w, r)
			if w.Code != tc.status || tc.unit.starts != tc.start || tc.unit.resets != tc.reset {
				t.Fatalf("status=%d start=%d reset=%d", w.Code, tc.unit.starts, tc.unit.resets)
			}
			if (forwarded == 1) != (w.Code == 200) {
				t.Fatalf("request forwarded despite not ready: %d", forwarded)
			}
			if (tc.unit.stopping || tc.unit.status == "deactivating") && !strings.Contains(w.Body.String(), closingMessage) {
				t.Fatal("missing closing message")
			}
		})
	}
}

func TestAuthorPageStartFailureRendersHTML(t *testing.T) {
	const internalDetail = "fixture-internal-detail"
	for _, tc := range []struct {
		name, path, file, message string
		connect                   func(context.Context) (unitManager, error)
	}{
		{"closing", "/chanshui/", "index.html", closingMessage, func(context.Context) (unitManager, error) {
			return &fakeManager{status: "deactivating"}, nil
		}},
		{"startup", "/chanshui/history", "history.html", startupMessage, func(context.Context) (unitManager, error) {
			return nil, errors.New(internalDetail)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, _ := fixture(t)
			s.webDir = t.TempDir()
			if err := os.WriteFile(filepath.Join(s.webDir, tc.file), []byte("unreachable fixture page"), 0600); err != nil {
				t.Fatal(err)
			}
			s.runtime.connect = tc.connect
			w := httptest.NewRecorder()
			s.StaticHandler().ServeHTTP(w, loggedPage(tc.path))
			if w.Code != http.StatusServiceUnavailable || w.Header().Get("Content-Type") != "text/html; charset=utf-8" {
				t.Fatalf("page failure = HTTP %d, %q", w.Code, w.Header().Get("Content-Type"))
			}
			body := w.Body.String()
			if !strings.Contains(body, tc.message) || !strings.Contains(body, "请关闭弹窗后重新打开") || strings.Contains(body, internalDetail) {
				t.Fatal("page must give the plain-language recovery step without internal details")
			}
		})
	}
}

func TestDetectionDoesNotStartDuringMaintenance(t *testing.T) {
	s, _, _ := fixture(t)
	unit := &fakeManager{status: "inactive"}
	s.runtime.connect = func(context.Context) (unitManager, error) { return unit, nil }
	s.runtime.prepare = func() error { return nil }
	s.SetMaintenanceGuard(func(context.Context, func()) error { return errors.New("系统升级正在执行") })
	w := httptest.NewRecorder()
	s.StaticHandler().ServeHTTP(w, loggedPage("/chanshui/api/test"))
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), maintenanceMessage) || unit.starts != 0 {
		t.Fatalf("status=%d starts=%d body=%s", w.Code, unit.starts, w.Body.String())
	}
}

func TestAuthorIdleChecksNeverCountAsAccess(t *testing.T) {
	s, _, _ := fixture(t)
	m := &fakeManager{}
	s.runtime.connect = func(context.Context) (unitManager, error) { return m, nil }
	base := time.Now()
	s.runtime.lastAccess = base
	health := `{"queued_jobs":1,"active_jobs":0}`
	reads := 0
	s.runtime.client.Transport = testRoundTrip(func(r *http.Request) (*http.Response, error) {
		reads++
		if r.URL.Path != "/api/health" {
			t.Error("idle check used non-health endpoint")
		}
		return fakeResponse(200, health)
	})
	check := func(min int, want int) {
		t.Helper()
		if err := s.runtime.stopIfIdle(t.Context(), base.Add(time.Duration(min)*time.Minute)); err != nil || m.stops != want || !s.runtime.lastAccess.Equal(base) {
			t.Fatalf("idle check at %dm: stops=%d err=%v", min, m.stops, err)
		}
	}
	check(10, 0)
	health = `{"queued_jobs":0,"active_jobs":1}`
	check(11, 0)
	health = `{"queued_jobs":0,"active_jobs":0}`
	check(1, 0)
	check(9, 0)
	check(10, 1)
	if reads != 5 {
		t.Fatalf("expected health checks, got %d", reads)
	}
}

func TestAuthorPrivatePathsAndSessionLifecycle(t *testing.T) {
	s, f, _ := fixture(t)
	f.fn = func(r *http.Request) (*http.Response, error) {
		t.Fatalf("private request reached author: %s", r.URL.Path)
		return nil, nil
	}
	for _, path := range []string{"/api/v1", "/api/v1/audits", "/docs", "/docs.html", "/docs.txt", "/admin", "/admin.html"} {
		w := httptest.NewRecorder()
		s.StaticHandler().ServeHTTP(w, loggedPage("/chanshui"+path))
		if w.Code != 404 {
			t.Fatalf("private path %s: %d", path, w.Code)
		}
	}
	s.workspace = nil
	for _, tc := range []struct {
		suffix, forwarded string
		clear             bool
	}{{"", "https", false}, {"/clear", "http", true}} {
		r := httptest.NewRequest("POST", "/api/chanshui/session"+tc.suffix, nil)
		r = r.WithContext(authctx.WithUserID(r.Context(), testOwner.UserID))
		r.Header.Set("Authorization", "Bearer session-fixture")
		r.Header.Set("X-Forwarded-Proto", tc.forwarded)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		cookies := w.Result().Cookies()
		if w.Code != 204 || len(cookies) != 1 {
			t.Fatalf("session response = %d", w.Code)
		}
		c := cookies[0]
		if c.Name != sessionCookie || c.Path != "/chanshui" || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Secure != (tc.forwarded == "https") || (c.MaxAge < 0) != tc.clear || (!tc.clear && c.Value != "session-fixture") {
			t.Fatal("incorrect session cookie attributes")
		}
	}
	if f.availableCalls.Load() != 0 {
		t.Fatalf("private paths or cookie changes started the service")
	}
}
