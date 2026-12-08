package my_sites

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"transithub/backend/internal/modules/upstream"
)

func TestNewAPIImportUsesConfiguredKeyEndpoint(t *testing.T) {
	const savedAPI = "https://c5-api.invalid"
	cases := []struct {
		name, api, businessCode, failAt, outcome string
		status                                   int
		wantSteps                                []string
	}{
		{"cookie and decimal zero", savedAPI, "0.0", "", "", 0, []string{"create", "find", "read"}},
		{"token and exponent zero", savedAPI, "0e0", "", "", 0, []string{"create", "find", "read"}},
		{"fallback without explicit API", "", "0", "", "", 0, []string{"create", "find", "read"}},
		{"different HTTP address", "http://c5-api.invalid", "0", "", "not_needed", 0, nil},
		{"empty query marker", savedAPI + "?", "0", "create", "pending", 502, []string{"create"}},
		{"same HTTP address blocks redirect", "http://c5-source.invalid", "0", "create", "pending", 307, []string{"create"}},
		{"second inventory page blocks redirect", savedAPI, "0", "find-page-two", "retained", 307, []string{"create", "find", "find-page-two"}},
		{"changed effective API before save", savedAPI, "0", "move-before-save", "retained", 0, []string{"create", "find", "read"}},
		{"same effective API before save", "https://c5-source.invalid", "0", "clear-before-save", "", 0, []string{"create", "find", "read"}},
		{"failed create has no fallback", savedAPI, "0", "create", "pending", 502, []string{"create"}},
		{"cleanup retains initial API", savedAPI, "0.0", "read", "confirmed", 502, []string{"create", "find", "read", "delete"}},
		{"cleanup accepts exponent zero", savedAPI, "0e0", "read", "confirmed", 502, []string{"create", "find", "read", "delete"}},
	}
	for _, status := range []int{301, 302, 303, 307, 308} {
		for _, step := range []string{"create", "find", "read", "delete"} {
			outcomes := map[string]string{"create": "pending", "find": "retained", "read": "confirmed", "delete": "pending"}
			steps := map[string][]string{
				"create": {"create"}, "find": {"create", "find"},
				"read": {"create", "find", "read", "delete"}, "delete": {"create", "find", "read", "delete"},
			}
			cases = append(cases, struct {
				name, api, businessCode, failAt, outcome string
				status                                   int
				wantSteps                                []string
			}{fmt.Sprintf("%s redirect %d", step, status), savedAPI, "0", step, outcomes[step], status, steps[step]})
		}
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			remote := &c5RedTransport{platform: "openai", previewBaseURL: tc.api}
			s, repo := c5RedService(t, remote)
			lookup := s.upstreamLookup.(testUpstreamLookup)
			site := lookup.sites["site-1"]
			if tc.api == "http://c5-source.invalid" {
				site.BaseURL = tc.api
			}
			original := platformTestSession(upstream.PlatformNewAPI, site.BaseURL)
			if tc.businessCode == "0e0" {
				original.Cookie = ""
				original.AccessToken = "fixture-system-token"
			}
			captured := original
			site.Platform, site.Session, site.APIURL = upstream.PlatformNewAPI, &original, tc.api
			wantHost := strings.TrimSuffix(tc.api, "?")
			_, wantHost, _ = strings.Cut(wantHost, "://")
			if tc.api == "" {
				wantHost = "c5-source.invalid"
			}
			var steps []string
			var name string
			redirects := 0
			success := func(r *http.Request, data string) *http.Response {
				return c5SafeResponse(r, 200, json.RawMessage(fmt.Sprintf(`{"success":true,"code":%s,"data":%s}`, tc.businessCode, data)))
			}
			c5UseOverride(s, remote, func(r *http.Request) (*http.Response, error, bool) {
				if r.URL.Host == "redirect.invalid" {
					redirects++
					return c5SafeResponse(r, 502, nil), nil, true
				}
				var step string
				switch {
				case r.URL.Path == "/api/v1/admin/accounts/22" && r.Method == http.MethodGet:
					if tc.failAt == "move-before-save" || tc.failAt == "clear-before-save" {
						edited := *site
						edited.APIURL = ""
						lookup.sites[site.ID] = &edited
					}
					return nil, nil, false
				case r.URL.Path == "/api/token/" && r.Method == http.MethodPost:
					step = "create"
				case r.URL.Path == "/api/token/" && r.Method == http.MethodGet && r.URL.Query().Get("p") == "2":
					step = "find-page-two"
				case r.URL.Path == "/api/token/" && r.Method == http.MethodGet:
					step = "find"
				case r.URL.Path == "/api/token/11/key" && r.Method == http.MethodPost:
					step = "read"
				case r.URL.Path == "/api/token/11" && r.Method == http.MethodDelete:
					step = "delete"
				default:
					return nil, nil, false
				}
				steps = append(steps, step)
				if r.URL.Host != wantHost {
					t.Errorf("%s contacted %s, want %s", step, r.URL.Host, wantHost)
				}
				if r.Header.Get("Cookie") != captured.Cookie || r.Header.Get("New-Api-User") != captured.UserID || captured.AccessToken != "" && r.Header.Get("Authorization") != "Bearer "+captured.AccessToken {
					t.Error("captured authentication was not forwarded to the selected API")
				}
				if step == tc.failAt {
					if step == "read" && tc.status == 502 {
						edited := *site
						edited.APIURL = "https://edited.invalid"
						lookup.sites[site.ID] = &edited
					}
					response := c5SafeResponse(r, tc.status, map[string]any{"message": "管理端暂不可用 https://redirect.invalid/management"})
					response.Header.Set("Location", "https://redirect.invalid/management")
					return response, nil, true
				}
				if tc.failAt == "delete" && step == "read" {
					return c5SafeResponse(r, 502, nil), nil, true
				}
				switch step {
				case "create":
					var body struct{ Name string }
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Fatal(err)
					}
					name = body.Name
					return success(r, "null"), nil, true
				case "find":
					if tc.failAt == "find-page-two" {
						items := make([]map[string]any, 100)
						for i := range items {
							items[i] = map[string]any{"id": i + 1, "name": fmt.Sprintf("fixture-key-%d", i+1)}
						}
						data := map[string]any{"page": 1, "page_size": 100, "total": 101, "items": items}
						return c5SafeResponse(r, 200, map[string]any{"success": true, "code": 0, "data": data}), nil, true
					}
					return success(r, fmt.Sprintf(`{"page":1,"page_size":100,"total":1,"items":[{"id":11,"name":%q}]}`, name)), nil, true
				case "read":
					return success(r, `{"key":"synthetic-c5-key"}`), nil, true
				default:
					return success(r, "null"), nil, true
				}
			})
			_, err := s.RealConnect(t.Context(), "user-1", c5RedRequest(t, ""))
			if tc.outcome == "" {
				if err != nil || repo.saveCalls != 1 {
					t.Fatalf("expected a successful import, saves=%d err=%v", repo.saveCalls, err)
				}
			} else if tc.failAt == "move-before-save" {
				var failure *ImportFailure
				if !errors.As(err, &failure) || failure.Stage != "persistence" || failure.Message != ErrorImportSourceGroupUnavailable ||
					failure.Cleanup != "retained" || failure.RetryAllowed || repo.saveCalls != 0 || remote.accountCreates != 1 || remote.protectedDeletes != 0 {
					t.Fatalf("changed API source should retain resources without saving the connection: %v", err)
				}
			} else {
				var failure *ImportFailure
				if !errors.As(err, &failure) || failure.Cleanup != tc.outcome || failure.RetryAllowed != (tc.outcome == "confirmed" || tc.outcome == "not_needed") || remote.accountCreates != 0 || repo.saveCalls != 0 {
					t.Fatalf("unexpected outcome: %v, account creates=%d, saves=%d", failure, remote.accountCreates, repo.saveCalls)
				}
				if tc.status >= 300 && tc.status < 400 {
					target := "upstream_key"
					if tc.failAt == "delete" {
						target = "key_cleanup"
					}
					found := false
					for _, detail := range failure.Diagnostics {
						if detail.Stage == target && detail.HTTPStatus == tc.status && strings.Contains(detail.Detail, "上游要求跳转") && strings.Contains(detail.Detail, "管理端暂不可用") && !strings.Contains(detail.Detail, "redirect.invalid") {
							found = true
						}
					}
					if !found {
						t.Errorf("did not preserve a safe redirect diagnostic for %s", tc.failAt)
					}
				}
			}
			if redirects != 0 || !reflect.DeepEqual(steps, tc.wantSteps) || !reflect.DeepEqual(site.Session, &captured) || site.APIURL != tc.api {
				t.Fatalf("import changed the request sequence or captured source: %v, redirected=%d", steps, redirects)
			}
		})
	}
}

func TestNewAPIImportRejectsConfirmedEmptyGroupBeforeResources(t *testing.T) {
	remote := &c5RedTransport{platform: "openai"}
	s, repo := c5RedService(t, remote)
	site := s.upstreamLookup.(testUpstreamLookup).sites["site-1"]
	session := platformTestSession(upstream.PlatformNewAPI, site.BaseURL)
	site.Platform, site.Session = upstream.PlatformNewAPI, &session
	if err := json.Unmarshal([]byte(`{"modelAvailability":"unavailable"}`), &site.Metrics.Groups[0]); err != nil {
		t.Fatal(err)
	}
	keyCalls := 0
	c5UseOverride(s, remote, func(r *http.Request) (*http.Response, error, bool) {
		if strings.HasPrefix(r.URL.Path, "/api/token/") {
			keyCalls++
			return c5SafeResponse(r, 502, nil), nil, true
		}
		return nil, nil, false
	})
	_, err := s.RealConnect(t.Context(), "user-1", c5RedRequest(t, ""))
	var failure *ImportFailure
	if !errors.As(err, &failure) || failure.Stage != "validation" || failure.Cleanup != "not_needed" || !failure.RetryAllowed || keyCalls != 0 || remote.accountCreates != 0 || repo.saveCalls != 0 {
		t.Fatalf("model-less group reached resource creation: failure=%v key calls=%d", failure, keyCalls)
	}
	if len(failure.Diagnostics) == 0 || !strings.Contains(failure.Diagnostics[0].Detail, "没有列出所选分组的模型") {
		t.Fatal("validation did not give the model catalog reason")
	}
}
