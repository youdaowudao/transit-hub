package dashboard

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"transithub/backend/internal/modules/my_sites"
	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/authctx"
)

func TestAdminLoginUpstreamHTTP(t *testing.T) {
	for _, tc := range []struct {
		status int
		want   string
	}{
		{404, "admin.dashboard.adminAuth.errors.endpointNotFound"},
		{403, "admin.dashboard.adminAuth.errors.accessDenied"},
		{401, ErrorAdminOnly},
		{429, "admin.dashboard.adminAuth.errors.rateLimited"},
		{503, "admin.dashboard.adminAuth.errors.siteUnavailable"},
		{200, ""},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			var calls atomic.Int32
			site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				local := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
				if r.Method != http.MethodGet || r.URL.RequestURI() != "/api/v1/admin/groups?page=1&page_size=1" ||
					r.Header.Get("X-API-Key") != "synthetic-key" || r.Host != local.String() {
					t.Error("unexpected verification request")
				}
				for name := range r.Header {
					switch strings.ToLower(name) {
					case "origin", "referer", "forwarded", "via", "x-real-ip", "x-forwarded-host", "x-forwarded-for", "x-forwarded-proto":
						t.Error("unexpected proxy or browser headers")
					}
				}
				w.WriteHeader(tc.status)
				if tc.status == 200 {
					_, _ = w.Write([]byte(`{"code":0,"data":{"items":[]}}`))
				} else if tc.status != 404 {
					_, _ = w.Write([]byte(`{"message":"synthetic-private-detail"}`))
				}
			}))
			defer site.Close()
			store := newFakeSessionStore()
			accounts := &fakeAdminAccounts{current: map[string]string{"user": "original"}}
			svc := NewService(store, upstream.NewPlatformService(upstream.NewHTTPClient(site.Client())))
			svc.SetAdminAccountService(accounts)
			mux := http.NewServeMux()
			RegisterRoutes(mux, svc, nil)
			body := `{"platform":"sub2api","siteUrl":"` + site.URL + `","authMethod":"admin_key","adminKey":"synthetic-key"}`
			req := httptest.NewRequest(http.MethodPost, "/api/dashboard/admin/login", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			mux.ServeHTTP(response, req.WithContext(authctx.WithUserID(req.Context(), "user")))
			if calls.Load() != 1 {
				t.Fatalf("verification calls = %d, want 1", calls.Load())
			}
			if tc.status == 200 {
				var result StatusResponse
				if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &result) != nil || !result.Authenticated ||
					accounts.upsertInput.BaseURL != site.URL || len(store.records) != 1 {
					t.Fatal("successful verification did not save the original address and session")
				}
				return
			}
			if len(store.records) != 0 || accounts.upsertInput.BaseURL != "" {
				t.Fatal("failed verification changed workspace or persisted a session")
			}
			var result map[string]string
			if response.Code < 400 || json.Unmarshal(response.Body.Bytes(), &result) != nil || len(result) != 1 || result["message"] != tc.want {
				t.Fatalf("upstream %d returned HTTP %d, message %q, want %q", tc.status, response.Code, result["message"], tc.want)
			}
		})
	}
}

func TestAdminLoginExistingWorkspaceNotFound(t *testing.T) {
	store := newFakeSessionStore()
	store.set("user-1", "account-1", AdminSession{
		Platform: PlatformSub2API, BaseURL: "http://127.0.0.1:8080", AuthMethod: AuthMethodAdminKey,
		Session: upstream.Session{Platform: upstream.PlatformSub2API, AdminAPIKey: "synthetic-key"},
	})
	platform := &fakePlatformClient{verifyAdminErr: &upstream.RequestError{MessageKey: upstream.ErrorRequest, StatusCode: 404}}
	svc := newRefreshTestService(store, platform, nil)
	status, err := svc.Status(t.Context(), "user-1")
	data, _ := json.Marshal(status)
	var output map[string]any
	const want = "admin.dashboard.adminAuth.errors.endpointNotFound"
	if err != nil || status.Authenticated || status.BaseURL != "http://127.0.0.1:8080" ||
		json.Unmarshal(data, &output) != nil || output["errorKey"] != want {
		t.Errorf("existing workspace lost its address or 404 reason: %s, %v", data, err)
	}
	if _, err := svc.RefreshAdminSession(t.Context(), "user-1"); err == nil || err.Error() != want {
		t.Errorf("manual verification error = %v, want %s", err, want)
	}
	original, _ := store.Get(t.Context(), "user-1", "account-1")
	if original == nil || original.LastRefreshedAt != 0 {
		t.Fatal("failed verification deleted or replaced the saved session")
	}
}

type existingLoginState struct {
	state my_sites.State
}

func (repo *existingLoginState) Get(context.Context, string, string) (*my_sites.State, error) {
	state := repo.state
	return &state, nil
}

func (repo *existingLoginState) Save(context.Context, my_sites.State) error {
	panic("verification must not overwrite the existing workspace")
}

func TestAdminLoginSyncedWorkspaceNotFound(t *testing.T) {
	var calls atomic.Int32
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer site.Close()
	platform := upstream.NewPlatformService(upstream.NewHTTPClient(site.Client()))
	session := upstream.Session{Platform: upstream.PlatformSub2API, BaseURL: site.URL, AdminAPIKey: "synthetic-key"}
	repo := &existingLoginState{state: my_sites.State{
		UserID: "user-1", AdminAccountID: "account-1", BaseURL: site.URL, Session: session,
	}}
	store := newFakeSessionStore()
	store.set("user-1", "account-1", AdminSession{
		Platform: PlatformSub2API, BaseURL: site.URL, AuthMethod: AuthMethodAdminKey, Session: session,
	})
	service := NewService(store, platform)
	service.SetAdminAccountService(&fakeAdminAccounts{current: map[string]string{"user-1": "account-1"}})
	service.SetMySiteSync(my_sites.NewService(repo, platform, nil))
	status, err := service.Status(t.Context(), "user-1")
	data, _ := json.Marshal(status)
	var output map[string]any
	if err != nil || status.Authenticated || status.BaseURL != site.URL || status.AuthMethod != AuthMethodAdminKey ||
		json.Unmarshal(data, &output) != nil || output["errorKey"] != "admin.dashboard.adminAuth.errors.endpointNotFound" {
		t.Errorf("synced workspace lost the first verification reason: %s, %v", data, err)
	}
	original, _ := store.Get(t.Context(), "user-1", "account-1")
	if calls.Load() != 1 || original == nil || original.BaseURL != site.URL || original.LastRefreshedAt != 0 {
		t.Fatal("unexpected retry or change to saved session")
	}
}
