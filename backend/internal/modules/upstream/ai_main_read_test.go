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
	ctx, err := WithAIMainRead(t.Context(), session.BaseURL, func(context.Context) bool { return allowed }, make(chan struct{}, 4))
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
