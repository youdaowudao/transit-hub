package upstream

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

type aiReadTransport func(*http.Request) (*http.Response, error)

func (f aiReadTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestAIReadRestrictionNeverFollowsRedirectOrSendsAdminKeyToUserRoute(t *testing.T) {
	calls := 0
	client := &http.Client{Transport: aiReadTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.URL.Host != "fixture.example.test" || req.Method != "GET" || req.Header.Get("x-api-key") != "" {
			t.Fatal("request escaped fixed user read contract")
		}
		header := http.Header{"Location": {"https://different.example.test/private"}}
		return &http.Response{StatusCode: 302, Header: header, Body: io.NopCloser(strings.NewReader("secret-fixture")), Request: req}, nil
	})}
	platform := NewPlatformService(NewHTTPClient(client))
	site := &Site{BaseURL: "https://fixture.example.test", Platform: PlatformSub2API, Session: &Session{Platform: PlatformSub2API, BaseURL: "https://fixture.example.test", AccessToken: "synthetic-user", AdminAPIKey: "synthetic-admin"}}
	allowed := true
	ctx, err := WithAIRead(t.Context(), site.BaseURL, false, func(context.Context) bool { return allowed }, make(chan struct{}, 4))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := platform.AIReadGET(ctx, site, "/api/v1/model-plaza", nil, true); err == nil || calls != 1 {
		t.Fatalf("redirect followed: %d", calls)
	}
	if _, err := platform.AIReadGET(ctx, site, "/api/v1/keys", nil, true); err == nil || calls != 1 {
		t.Fatal("unapproved endpoint")
	}
	other := *site
	other.BaseURL = "https://different.example.test"
	if _, err := platform.AIReadGET(ctx, &other, "/api/v1/model-plaza", nil, false); err == nil || calls != 1 {
		t.Fatal("unapproved origin")
	}
	allowed = false
	if _, err := platform.AIReadGET(ctx, site, "/api/v1/model-plaza", nil, true); err == nil || calls != 1 {
		t.Fatal("revoked authorization used")
	}
	allowed = true
	keyOnly := *site.Session
	keyOnly.AccessToken = ""
	site.Session = &keyOnly
	if _, err := platform.AIReadGET(ctx, site, "/api/v1/usage", url.Values{"model": {"fixture"}}, true); err == nil || calls != 1 {
		t.Fatal("admin key was treated as user session")
	}
}

func TestAIReadResponseLimitAndBusinessError(t *testing.T) {
	reply := `{"success":false,"message":"secret-fixture"}`
	client := &http.Client{Transport: aiReadTransport(func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(reply)), Request: req}, nil
	})}
	platform := NewPlatformService(NewHTTPClient(client))
	site := &Site{BaseURL: "https://fixture.example.test", Platform: PlatformNewAPI}
	ctx, err := WithAIRead(t.Context(), site.BaseURL, false, func(context.Context) bool { return true }, make(chan struct{}, 4))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := platform.AIReadGET(ctx, site, "/api/pricing", nil, false); err == nil || strings.Contains(err.Error(), "secret-fixture") {
		t.Fatal("raw business refusal leaked")
	}
	reply = strings.Repeat("x", 8<<20+1)
	if _, err := platform.AIReadGET(ctx, site, "/api/pricing", nil, false); err == nil || !strings.Contains(err.Error(), "8 MiB") {
		t.Fatal("oversized directory was accepted")
	}
}
