package upstream

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestAIMainReadFixedMethodOriginAndBatchBody(t *testing.T) {
	calls := 0
	client := &http.Client{Transport: aiReadTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.URL.Host != "fixture.example.test" || req.Header.Get("x-api-key") != "synthetic-admin" {
			t.Fatal("unexpected authorized origin or auth")
		}
		if req.Method == http.MethodPost {
			var body map[string][]int64
			if req.URL.Path != "/api/v1/admin/dashboard/users-usage" || json.NewDecoder(req.Body).Decode(&body) != nil || len(body) != 1 || len(body["user_ids"]) != 2 {
				t.Fatal("unsafe batch body")
			}
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"code":0,"data":{"id":9007199254740993}}`)), Request: req}, nil
	})}
	service := NewPlatformService(NewHTTPClient(client))
	session := Session{BaseURL: "https://fixture.example.test", Platform: PlatformSub2API, AdminAPIKey: "synthetic-admin"}
	allowed := true
	ctx, err := WithAIMainRead(t.Context(), session.BaseURL, func(context.Context) bool { return allowed }, NewAIReadSlots())
	if err != nil {
		t.Fatal(err)
	}
	res, err := service.AIMainRead(ctx, session, "/api/v1/admin/usage/stats", url.Values{"account_id": {"637"}, "group_id": {"61"}}, nil)
	if err != nil || res["data"].(map[string]any)["id"] != json.Number("9007199254740993") {
		t.Fatal("lost precise numeric ID")
	}
	if _, err = service.AIMainRead(ctx, session, "/api/v1/admin/dashboard/users-usage", nil, []int64{1, 2}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/v1/admin/accounts/data", "/api/v1/admin/accounts/1/test", "/api/v1/admin/users/1/balance", "/api/v1/admin/users/%31", "/api/v1/keys", "/api/v1/admin/ops/system-logs/cleanup"} {
		if _, err = service.AIMainRead(ctx, session, path, nil, nil); err == nil {
			t.Fatal("unapproved path")
		}
	}
	if _, err = service.AIMainRead(ctx, session, "/api/v1/admin/usage/stats", nil, []int64{1}); err == nil {
		t.Fatal("unapproved POST")
	}
	other := session
	other.BaseURL = "https://elsewhere.example.test"
	if _, err = service.AIMainRead(ctx, other, "/api/v1/admin/usage/stats", nil, nil); err == nil {
		t.Fatal("origin escaped")
	}
	allowed = false
	if _, err = service.AIMainRead(ctx, session, "/api/v1/admin/usage/stats", nil, nil); err == nil || calls != 2 {
		t.Fatalf("permission or scope bypass: %d", calls)
	}
}

func TestAIMainReadExpandedRoutesAndPassiveGuard(t *testing.T) {
	var paths []string
	client := &http.Client{Transport: aiReadTransport(func(req *http.Request) (*http.Response, error) {
		paths = append(paths, req.URL.Path)
		body := `{"code":0,"data":{"items":[]}}`
		if strings.HasSuffix(req.URL.Path, "/whitelist-test-run") {
			body = `{"plan":null,"result":null,"applicable":false,"supports_draft_models":true}`
		}
		if strings.HasSuffix(req.URL.Path, "/scheduled-test-plans") {
			body = `[{"id":9007199254740993,"account_id":637}]`
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	})}
	s := NewPlatformService(NewHTTPClient(client))
	session := Session{BaseURL: "https://fixture.example.test", Platform: PlatformSub2API, AdminAPIKey: "synthetic-admin"}
	ctx, err := WithAIMainRead(t.Context(), session.BaseURL, func(context.Context) bool { return true }, NewAIReadSlots())
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/v1/admin/users", "/api/v1/admin/groups/61/api-keys", "/api/v1/admin/subscriptions/33/progress", "/api/v1/admin/accounts/637/scheduled-test-plans", "/api/v1/admin/accounts/637/whitelist-test-run", "/api/v1/admin/ops/ingress-rejections/health", "/api/v1/admin/dashboard/ws-ingress-runtime", "/api/v1/admin/audit-logs/42"} {
		result, err := s.AIMainRead(ctx, session, path, nil, nil)
		if err != nil {
			t.Fatal("approved route failed", path, err)
		}
		if strings.HasSuffix(path, "/whitelist-test-run") {
			if data, ok := result["data"].(map[string]any); !ok || data["supports_draft_models"] != true {
				t.Fatal("raw whitelist object unavailable")
			}
		}
		if strings.HasSuffix(path, "/scheduled-test-plans") && result["data"].([]any)[0].(map[string]any)["id"] != json.Number("9007199254740993") {
			t.Fatal("raw array numeric ID lost")
		}
	}
	if _, err = s.AIMainRead(ctx, session, "/api/v1/admin/accounts/637/usage", url.Values{"source": {"passive"}}, nil); err != nil {
		t.Fatal("passive source failed", err)
	}
	for _, q := range []url.Values{nil, {"source": {"active"}}, {"source": {"passive"}, "force": {"true"}}} {
		if _, err = s.AIMainRead(ctx, session, "/api/v1/admin/accounts/637/usage", q, nil); err == nil {
			t.Fatal("active account query escaped")
		}
	}
	for _, path := range []string{"/api/v1/admin/system/version", "/api/v1/admin/accounts/637/models", "/api/v1/admin/groups/61/test-models", "/api/v1/admin/proxies/data", "/api/v1/admin/settings/admin-api-key", "/api/v1/admin/video-tasks/1/check-upstream-charge"} {
		if _, err = s.AIMainRead(ctx, session, path, nil, nil); err == nil {
			t.Fatal("active or credential route escaped")
		}
	}
	if len(paths) != 9 {
		t.Fatalf("unexpected requests %d", len(paths))
	}
}

func TestAIMainDiagnosticTextRetainsSafeBusinessContext(t *testing.T) {
	message := "Timed out reading request body after 30 seconds"
	if got := SafeAIDiagnosticText(message); got != message {
		t.Fatalf("safe business context lost: %q", got)
	}
	for _, raw := range []string{
		"Timed out reading request body Authorization: Bearer synthetic-short-secret",
		"Timed out reading request body sk-synthetic-short-secret",
		"Timed out reading request body https://user:synthetic-short-secret@example.test/path?credential=synthetic-short-secret",
		"Timed out reading request body synthetic-short-secret",
	} {
		got := SafeAIDiagnosticText(raw)
		if !strings.Contains(got, "Timed out reading request body") || strings.Contains(got, "synthetic-short-secret") {
			t.Fatal("unsafe or lost business context")
		}
	}
}

func TestAIMainReviewShortOpaqueDiagnostic(t *testing.T) {
	for _, synthetic := range []string{"aB3c4D5e6F7g", "a1b2c3d4e5f6"} {
		if got := SafeAIDiagnosticText("Failed reading request body " + synthetic); strings.Contains(got, synthetic) || !strings.Contains(got, "Failed reading request body") {
			t.Fatal("unmarked opaque diagnostic leaked or lost safe context")
		}
	}
}

func TestAIMainDiagnosticChannel(t *testing.T) {
	const marker = "synthetic_opaque-page-01"
	calls := 0
	service := NewPlatformService(NewHTTPClient(&http.Client{Transport: aiReadTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		values := r.Header.Values("X-Request-Diagnostics-Cursor")
		if r.Header.Values("X-Request-Diagnostics-Review") != nil {
			t.Fatal("ordinary request carried a review selector")
		}
		if r.URL.RawQuery != "id=9007199254740993&kind=usage" || r.URL.Path != RequestDiagnosticPath || r.Method != "GET" || r.Body != nil || r.Header.Get("Cache-Control") != "no-store" || calls == 1 && len(values) != 0 || calls == 2 && (len(values) != 1 || values[0] != marker) {
			t.Error("fixed path, exact integer and private header required")
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"code":0,"data":{"version":1}}`)), Request: r}, nil
	})}))
	session := Session{BaseURL: "https://fixture.example.test", Platform: PlatformSub2API, AdminAPIKey: "synthetic-admin"}
	allowed := true
	ctx, err := WithAIMainRead(t.Context(), session.BaseURL, func(context.Context) bool { return allowed }, NewAIReadSlots())
	if err != nil {
		t.Fatal(err)
	}
	q := url.Values{"kind": {"usage"}, "id": {"9007199254740993"}}
	if _, err = service.AIMainRead(ctx, session, RequestDiagnosticPath, q, nil); err == nil {
		t.Error("general read permitted diagnostics")
	}
	const reviewPath = RequestDiagnosticPath + "/review"
	if _, err = service.AIMainRead(ctx, session, reviewPath, nil, nil); err == nil {
		t.Fatal("ordinary administrator session permitted review")
	}
	for _, token := range []string{"", marker} {
		scope, e := WithRequestDiagnostic(ctx, token)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = service.AIMainRead(scope, session, RequestDiagnosticPath, q, nil); e != nil {
			t.Fatal(e)
		}
		if _, e = service.AIMainRead(scope, session, mainAdminPrefix+"usage", nil, nil); e == nil {
			t.Fatal("diagnostic scope reached other reads")
		}
		if _, e = service.AIMainRead(scope, session, reviewPath, nil, nil); e == nil {
			t.Fatal("ordinary point lookup permitted review")
		}
	}
	for _, token := range []string{"a=", "b+c", "a,b", "a/b", "a.b", "a~b", strings.Repeat("b", 513), "bad\nmore"} {
		if _, e := WithRequestDiagnostic(ctx, token); e == nil {
			t.Error("invalid cursor accepted")
		}
	}
	for _, raw := range []string{"id=9&kind=usage&cursor=abc", "kind=usage&id=1&id=2", "kind=error&id=0", "kind=usage&id=-3", "kind=log&id=4", "kind=usage&id=4&host=other.invalid", "kind=usage&id=1&kind=error"} {
		params, _ := url.ParseQuery(raw)
		if mainReadQueryAllowed(RequestDiagnosticPath, params) {
			t.Error("invalid diagnostic query accepted")
		}
	}
	if calls != 2 {
		t.Fatalf("unexpected calls %d", calls)
	}
}
