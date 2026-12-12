package settings

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"transithub/backend/internal/shared/authctx"
	"transithub/backend/internal/shared/workspacescope"
)

func registrationRequest(mux http.Handler, method, user, query, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/api/settings/newapi-group-registration"+query, strings.NewReader(body))
	if user != "" {
		req = req.WithContext(authctx.WithUserID(req.Context(), user))
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestNewAPIGroupScheduleValidation(t *testing.T) {
	mux := http.NewServeMux()
	RegisterNewAPIGroupRegistrationRoutes(mux, nil, nil)
	for _, raw := range []string{`{}`, `{"enabled":true}`, `{"time":"05:30"}`, `{"enabled":true,"time":"5:30"}`, `{"enabled":false,"time":"01:60"}`, `{"enabled":null,"time":"05:30"}`, `{"enabled":true,"time":"05:30","unknown":1}`, `{"enabled":true,"time":"05:30"}{}`} {
		cfg, problem := decodeNewAPIGroupRegistrationConfig([]byte(raw))
		if cfg.Enabled || problem == "" {
			t.Errorf("bad field ran: %s", raw)
		}
		if rec := registrationRequest(mux, "PUT", "u", "", raw); rec.Code != 400 {
			t.Errorf("bad field saved: %s", raw)
		}
	}
	for _, method := range []string{"GET", "PUT"} {
		if rec := registrationRequest(mux, method, "", "", ""); rec.Code != 401 {
			t.Error("missing authentication accepted")
		}
	}
	if rec := registrationRequest(mux, "GET", "u", "?workspaceAdminAccountId=w&workspaceCreatedAt=t&run=1", ""); rec.Code != 400 {
		t.Error("unexpected field accepted")
	}
	rec := httptest.NewRecorder()
	writeRegistrationSettingsError(rec, &workspacescope.CommitError{Cause: context.DeadlineExceeded}, true)
	if rec.Code != 503 || !strings.Contains(rec.Body.String(), "重新读取") {
		t.Error("unknown commit reported as safe to retry")
	}
}

func TestNewAPIGroupScheduleReadError(t *testing.T) {
	rec := httptest.NewRecorder()
	writeRegistrationSettingsError(rec, errors.New("synthetic private details"), false)
	if rec.Code != 500 || strings.Contains(rec.Body.String(), "synthetic") || !strings.Contains(rec.Body.String(), "数据库连接") {
		t.Fatal("read failure exposed storage data or omitted troubleshooting instructions")
	}
}

type registrationRecentFake struct{ calls int }

func (f *registrationRecentFake) RecentNewAPIGroupRegistration(context.Context, workspacescope.Scope) (*NewAPIGroupRegistrationRecord, error) {
	f.calls++
	return nil, errors.New("private connection details")
}

func TestNewAPIGroupScheduleSettingsPostgres(t *testing.T) {
	pool, scope, _ := absorbStrategyStore(t)
	ctx := t.Context()
	_, err := pool.Exec(ctx, `ALTER TABLE admin_accounts ADD COLUMN platform text NOT NULL DEFAULT 'sub2api';
	CREATE TABLE real_connections(user_id text,workspace_admin_account_id text,admin_platform text,status text,admin_account_id text,upstream_platform text);
	INSERT INTO real_connections VALUES('fixture-user','fixture-workspace','sub2api','active','42','newapi');`)
	if err != nil {
		t.Fatal(err)
	}
	svc := absorbStrategyService(pool)
	mux := http.NewServeMux()
	recent := &registrationRecentFake{}
	RegisterNewAPIGroupRegistrationRoutes(mux, svc, recent)
	query := "?workspaceAdminAccountId=" + url.QueryEscape(scope.AdminAccountID) + "&workspaceCreatedAt=" + url.QueryEscape(scope.CreatedAt)
	data, _ := json.Marshal(map[string]any{"workspaceAdminAccountId": scope.AdminAccountID, "workspaceCreatedAt": scope.CreatedAt, "enabled": false, "time": "23:59"})
	body := string(data)
	get := func() *httptest.ResponseRecorder { return registrationRequest(mux, "GET", scope.UserID, query, "") }
	put := func() *httptest.ResponseRecorder { return registrationRequest(mux, "PUT", scope.UserID, "", body) }
	if rec := get(); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"time":"05:30"`) || !strings.Contains(rec.Body.String(), `"enabled":true`) || !strings.Contains(rec.Body.String(), "recentReadError") || strings.Contains(rec.Body.String(), "private") {
		t.Fatal("invalid default or unsafe record error")
	}
	absorbSaveRoot(t, pool, `{"newAPIGroupRegistrationSchedule":null,"unknown":{"keep":true}}`)
	if rec := get(); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"enabled":false`) || !strings.Contains(rec.Body.String(), "定时登记已暂停") {
		t.Fatal("invalid schedule enabled")
	}
	if rec := put(); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"time":"23:59"`) || !strings.Contains(rec.Body.String(), `"enabled":false`) || recent.calls != 2 {
		t.Fatal("save incorrectly ran or read the schedule")
	}
	errs := make(chan error, 3)
	go func() {
		errs <- svc.SaveNewAPIGroupRegistrationConfig(ctx, scope, NewAPIGroupRegistrationConfig{Enabled: true, Time: "01:00"})
	}()
	go func() {
		errs <- svc.SaveMainAccountCheckConfig(ctx, scope, MainAccountCheckConfig{Enabled: false, Times: []string{"01:00", "02:00", "03:00", "04:00"}})
	}()
	go func() {
		_, e := svc.repository.SaveStrategyPreservingReport(ctx, scope.UserID, scope.AdminAccountID, StrategySettings{RefreshInterval: 180})
		errs <- e
	}()
	for i := 0; i < 3; i++ {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	root := absorbReadRoot(t, pool)
	if len(root["unknown"]) == 0 || string(root["refreshInterval"]) != "180" {
		t.Fatal("settings overwritten")
	}
	for _, tc := range []struct {
		platform, status string
		want             bool
	}{{"newapi", "active", true}, {"newapi", "missing", false}, {"", "", true}, {"sub2api", "active", false}} {
		if _, err := pool.Exec(ctx, "UPDATE real_connections SET upstream_platform=$1, status=$2", tc.platform, tc.status); err != nil {
			t.Fatal(err)
		}
		items, err := svc.ListMainAccountCheckWorkspaces(ctx)
		if err != nil || len(items) != 1 || items[0].HasRegistrationCandidates != tc.want || items[0].Config.Enabled || !items[0].Registration.Enabled || items[0].Registration.Time != "01:00" {
			t.Fatalf("schedule isolation %+v %v", items, err)
		}
	}
	if rec := registrationRequest(mux, "PUT", "other", "", body); rec.Code != 409 {
		t.Fatal("foreign user accepted")
	}
	if _, err := pool.Exec(ctx, "UPDATE admin_accounts SET platform='newapi'"); err != nil {
		t.Fatal(err)
	}
	if get().Code != 400 || put().Code != 400 {
		t.Fatal("unsupported platform accepted")
	}
	if _, err := pool.Exec(ctx, "UPDATE admin_accounts SET platform='sub2api',created_at=created_at+interval '1 second'"); err != nil {
		t.Fatal(err)
	}
	if get().Code != 409 || put().Code != 409 {
		t.Fatal("stale workspace accepted")
	}
}
