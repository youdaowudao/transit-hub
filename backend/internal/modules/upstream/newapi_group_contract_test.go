package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestNewAPIGroupTokenObservationStrictEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		group      *string
		oldGroup   string
	}{
		{"fixed outside directory", `{"success":true,"data":{"items":[{"id":1,"name":"renamed","group":"Unknown-Group"}],"total":1}}`, groupTestString("Unknown-Group"), "Unknown-Group"},
		{"raw whitespace", `{"success":true,"data":{"items":[{"id":1,"group":" Group "}],"total":1}}`, groupTestString(" Group "), " Group "},
		{"explicit empty", `{"success":true,"data":{"items":[{"id":1,"group":""}],"total":1}}`, groupTestString(""), ""},
		{"auto raw", `{"success":true,"data":{"items":[{"id":1,"group":"auto"}],"total":1}}`, groupTestString("auto"), "auto"},
		{"missing", `{"success":true,"data":{"items":[{"id":1}],"total":1}}`, nil, ""},
		{"null", `{"success":true,"data":{"items":[{"id":1,"group":null}],"total":1}}`, nil, ""},
		{"number", `{"success":true,"data":{"items":[{"id":1,"group":2}],"total":1}}`, nil, ""},
		{"whitespace only", `{"success":true,"data":{"items":[{"id":1,"group":" "}],"total":1}}`, nil, " "},
		{"control", `{"success":true,"data":{"items":[{"id":1,"group":"a\u001fb"}],"total":1}}`, nil, "a\x1fb"},
		{"replacement", `{"success":true,"data":{"items":[{"id":1,"group":"\ud800"}],"total":1}}`, nil, "\ufffd"},
		{"invalid UTF8", "{\"success\":true,\"data\":{\"items\":[{\"id\":1,\"group\":\"\xff\"}],\"total\":1}}", nil, "\ufffd"},
		{"missing success", `{"data":{"items":[{"id":1,"group":"g"}],"total":1}}`, nil, "g"},
		{"wrong code", `{"success":true,"code":9,"data":{"items":[{"id":1,"group":"g"}],"total":1}}`, nil, "g"},
		{"duplicate field", `{"success":true,"data":{"items":[{"id":1,"group":"a","group":"g"}],"total":1}}`, nil, "g"},
		{"duplicate nested", `{"success":true,"data":{"items":[{"id":1,"group":"g","unused":{"a":1,"a":1}}],"total":1}}`, nil, "g"},
		{"duplicate id", `{"success":true,"data":{"items":[{"id":1,"group":"g"},{"id":"1","group":"g"}],"total":2}}`, nil, "g"},
		{"fractional id", `{"success":true,"data":{"items":[{"id":1.5,"group":"g"}],"total":1}}`, nil, "g"},
		{"exponent id", `{"success":true,"data":{"items":[{"id":1e0,"group":"g"}],"total":1}}`, nil, "g"},
		{"ambiguous list", `{"success":true,"data":{"items":[{"id":1,"group":"g"}],"list":[{"id":1,"group":"x"}],"total":1}}`, nil, "g"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			s := c5ImportService(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Method != http.MethodGet || r.URL.Path != "/api/token/" || r.URL.RawQuery != "p=1&page_size=100" || r.Header.Get("X-Admin-Account-Contract") != "" {
					t.Fatal("old selective request changed")
				}
				return c5ImportResponse(r, 200, tc.body)
			})
			got, err := s.ListNewAPITokensUntilContext(t.Context(), c5ImportSession(PlatformNewAPI), []string{"1"})
			if err != nil || calls != 1 || len(got) != 1 || got[0].ID != "1" || got[0].GroupID != tc.oldGroup || got[0].GroupName != tc.oldGroup {
				t.Fatal("original key list interpretation changed")
			}
			if (got[0].NewAPIGroup == nil) != (tc.group == nil) || tc.group != nil && *got[0].NewAPIGroup != *tc.group {
				t.Fatal("expected strict group evidence disagrees with raw response")
			}
			if wire, _ := json.Marshal(got[0]); strings.Contains(string(wire), "NewAPIGroup") {
				t.Fatal("internal evidence must not cross the browser boundary")
			}
		})
	}
}

func groupTestString(s string) *string { return &s }

func TestNewAPIGroupTokenObservationUsesOriginalPagination(t *testing.T) {
	for _, duplicate := range []bool{false, true} {
		t.Run(fmt.Sprint(duplicate), func(t *testing.T) {
			calls := 0
			s := c5ImportService(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.URL.Query().Get("p") != fmt.Sprint(calls) {
					t.Fatal("pagination changed")
				}
				var rows []map[string]any
				if calls == 1 {
					for id := 1; id <= 100; id++ {
						rows = append(rows, map[string]any{"id": id, "group": "old"})
					}
				} else {
					if duplicate {
						rows = append(rows, map[string]any{"id": 1, "group": "conflicting"})
					}
					rows = append(rows, map[string]any{"id": 101, "group": ""})
				}
				return c5ImportResponse(r, 200, map[string]any{"success": true, "data": map[string]any{"items": rows, "total": 150}})
			})
			got, err := s.ListNewAPITokensUntilContext(t.Context(), c5ImportSession(PlatformNewAPI), []string{"1", "101"})
			if err != nil || len(got) != 2 || calls != 2 || got[0].GroupID != "old" || got[1].GroupID != "" {
				t.Fatal("existing selective pagination or token values changed")
			}
			if duplicate {
				if got[0].NewAPIGroup != nil || got[1].NewAPIGroup != nil {
					t.Fatal("cross-page duplicate ID must discard group evidence")
				}
			} else if got[0].NewAPIGroup == nil || *got[0].NewAPIGroup != "old" || got[1].NewAPIGroup == nil || *got[1].NewAPIGroup != "" {
				t.Fatal("strict evidence not projected from both pages")
			}
		})
	}
}

func TestNewAPIGroupAccountInventoryPreservesOrdinaryRead(t *testing.T) {
	const record = `{"id":1,"type":"apikey","platform":"openai","name":"renamed","credentials":{"base_url":" https://source.invalid/v1/ "},"extra":{}}`
	for _, tc := range []struct {
		name, body                       string
		pageValid, accountValid, present bool
		group                            string
	}{
		{"unregistered", `{"code":0,"data":{"items":[` + record + `],"total":1}}`, true, true, false, ""},
		{"registered empty", `{"code":0,"data":{"items":[` + strings.Replace(record, `"extra":{}`, `"extra":{"upstream_newapi_group":""}`, 1) + `],"total":1}}`, true, true, true, ""},
		{"registered fixed", `{"code":0,"data":{"items":[` + strings.Replace(record, `"extra":{}`, `"extra":{"upstream_newapi_group":"old"}`, 1) + `],"total":1}}`, true, true, true, "old"},
		{"null extra", `{"code":0,"data":{"items":[` + strings.Replace(record, `"extra":{}`, `"extra":null`, 1) + `],"total":1}}`, true, true, false, ""},
		{"bad extra", `{"code":0,"data":{"items":[` + strings.Replace(record, `"extra":{}`, `"extra":[]`, 1) + `],"total":1}}`, true, false, false, ""},
		{"bad group type", `{"code":0,"data":{"items":[` + strings.Replace(record, `"extra":{}`, `"extra":{"upstream_newapi_group":null}`, 1) + `],"total":1}}`, true, false, false, ""},
		{"invalid group text", `{"code":0,"data":{"items":[` + strings.Replace(record, `"extra":{}`, `"extra":{"upstream_newapi_group":"\ud800"}`, 1) + `],"total":1}}`, true, false, false, ""},
		{"bad base URL", `{"code":0,"data":{"items":[` + strings.Replace(record, `" https://source.invalid/v1/ "`, `null`, 1) + `],"total":1}}`, true, false, false, ""},
		{"OAuth", `{"code":0,"data":{"items":[` + strings.Replace(record, `"apikey"`, `"oauth"`, 1) + `],"total":1}}`, true, false, false, ""},
		{"unsupported platform", `{"code":0,"data":{"items":[` + strings.Replace(record, `"openai"`, `"unknown"`, 1) + `],"total":1}}`, true, false, false, ""},
		{"duplicate extra field", `{"code":0,"data":{"items":[` + strings.Replace(record, `"extra":{}`, `"extra":{"upstream_newapi_group":"a","upstream_newapi_group":""}`, 1) + `],"total":1}}`, false, false, false, ""},
		{"exponent id", `{"code":0,"data":{"items":[` + strings.Replace(record, `"id":1`, `"id":1e0`, 1) + `],"total":1}}`, false, false, false, ""},
		{"exponent total", `{"code":0,"data":{"items":[` + record + `],"total":1e0}}`, false, false, false, ""},
		{"exponent code", `{"code":0e0,"data":{"items":[` + record + `],"total":1}}`, false, false, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, groupRead := range []bool{true, false} {
				calls := 0
				s := c5ImportService(func(r *http.Request) (*http.Response, error) {
					calls++
					if r.URL.Path != "/api/v1/admin/accounts" || r.Method != http.MethodGet || (r.URL.Query().Get("group") != "") != groupRead || r.Header.Get("X-Admin-Account-Contract") != "" {
						t.Fatal("original inventory route changed")
					}
					return c5ImportResponse(r, 200, tc.body)
				})
				var obs map[string]Sub2APIAccountGroupObservation
				var err error
				var present bool
				if groupRead {
					var accounts []AdminGroupAccountInfo
					accounts, obs, err = s.ListAdminGroupAccountsContextWithGroupObservation(t.Context(), c5ImportSession(PlatformSub2API), AdminGroupInfo{ID: "7"})
					present = len(accounts) == 1 && accounts[0].ID == "1" && accounts[0].Name == "renamed"
				} else {
					var ids map[string]struct{}
					ids, obs, err = s.ListSub2APIAdminAccountsGroupObservationStrictContext(t.Context(), c5ImportSession(PlatformSub2API))
					_, present = ids["1"]
				}
				if calls != 1 || err != nil || !present {
					t.Fatal("old inventory read must remain successful")
				}
				if (obs != nil) != tc.pageValid {
					t.Fatal("metadata evidence accepted invalid raw page or lost valid page")
				}
				got, valid := obs["1"]
				if valid != tc.accountValid || valid && (got.AccountID != "1" || got.Platform != "openai" || got.BaseURL != " https://source.invalid/v1/ " || got.GroupPresent != tc.present || got.Group != tc.group) {
					t.Fatal("wrong group presence or original URL observation")
				}
			}
		})
	}
}

func TestNewAPIGroupUpdateFrozenWireAndReceipt(t *testing.T) {
	const base = " https://source.invalid/v1/?a=b&x=z "
	digest := strings.Repeat("f", 64)
	for _, tc := range []struct {
		name, body string
		status     int
		changed    bool
		outcome    string
	}{
		{"changed", `{"code":0,"data":{"account_id":22,"upstream_newapi_group":"","changed":true}}`, 200, true, MutationConfirmedApplied},
		{"unchanged", `{"code":0,"success":true,"data":{"account_id":"22","upstream_newapi_group":"","changed":false}}`, 200, false, MutationConfirmedApplied},
		{"old success shape", `{"code":0,"data":{"id":22,"enabled":false}}`, 200, false, MutationUncertain},
		{"mismatch id", `{"code":0,"data":{"account_id":21,"upstream_newapi_group":"","changed":true}}`, 200, false, MutationUncertain},
		{"exponent id", `{"code":0,"data":{"account_id":22e0,"upstream_newapi_group":"","changed":true}}`, 200, false, MutationUncertain},
		{"mismatch group", `{"code":0,"data":{"account_id":22,"upstream_newapi_group":"other","changed":true}}`, 200, false, MutationUncertain},
		{"absent group", `{"code":0,"data":{"account_id":22,"changed":true}}`, 200, false, MutationUncertain},
		{"wrong changed", `{"code":0,"data":{"account_id":22,"upstream_newapi_group":"","changed":1}}`, 200, false, MutationUncertain},
		{"wrong code", `{"code":1,"data":{"account_id":22,"upstream_newapi_group":"","changed":true}}`, 200, false, MutationUncertain},
		{"missing code", `{"data":{"account_id":22,"upstream_newapi_group":"","changed":true}}`, 200, false, MutationUncertain},
		{"wrong success type", `{"code":0,"success":"true","data":{"account_id":22,"upstream_newapi_group":"","changed":true}}`, 200, false, MutationUncertain},
		{"duplicate changed", `{"code":0,"data":{"account_id":22,"upstream_newapi_group":"","changed":false,"changed":true}}`, 200, false, MutationUncertain},
		{"invalid UTF8", "{\"code\":0,\"data\":{\"account_id\":22,\"upstream_newapi_group\":\"\",\"changed\":true,\"ignored\":\"\xff\"}}", 200, false, MutationUncertain},
		{"conflict", `{"code":409,"message":"identity does not match"}`, 409, false, MutationConfirmedRejected},
		{"old version reject", `{"code":400,"message":"Invalid request: enabled is required"}`, 400, false, MutationConfirmedRejected},
		{"auth reject", `{"code":401,"reason":"INVALID_ADMIN_KEY","message":"admin verification failed"}`, 401, false, MutationConfirmedRejected},
		{"server uncertainty", `{"code":500,"message":"unavailable"}`, 500, false, MutationUncertain},
		{"redirect", `{}`, 307, false, MutationUncertain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			s := c5ImportService(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Method != http.MethodPut || r.URL.Path != "/api/v1/admin/accounts/22/upstream-billing-probe" || r.Header.Get("X-Admin-Account-Contract") != "standard" || r.Header.Get("x-api-key") != "synthetic-admin" || r.Header.Get("Authorization") != "" {
					t.Fatal("new metadata write request/auth changed")
				}
				deadline, ok := r.Context().Deadline()
				if !ok || time.Until(deadline) > 5*time.Second {
					t.Fatal("write timeout exceeds five seconds")
				}
				var body map[string]any
				err := json.NewDecoder(r.Body).Decode(&body)
				if err != nil || len(body) != 1 {
					t.Fatal("unexpected metadata write body")
				}
				update, ok := body["newapi_group_update"].(map[string]any)
				if !ok || len(update) != 4 || update["group"] != "" || update["expected_group"] != "old" || update["expected_base_url"] != base || update["expected_api_key_sha256"] != digest {
					t.Fatal("new metadata write altered comparison values or old settings")
				}
				response, err := c5ImportResponse(r, tc.status, tc.body)
				if tc.status == 307 {
					response.Header.Set("Location", "https://redirect.invalid/")
				}
				return response, err
			})
			session := c5ImportSession(PlatformSub2API)
			session.AdminAPIKey = "synthetic-admin"
			changed, err := s.UpdateSub2APINewAPIGroupContext(t.Context(), session, "22", "", "old", base, digest, "synthetic-associated-key")
			if calls != 1 || changed != tc.changed || RemoteMutationOutcome(err) != tc.outcome {
				t.Fatalf("wrong mutation result: calls=%d, changed=%v, outcome=%s", calls, changed, RemoteMutationOutcome(err))
			}
		})
	}
}

func TestNewAPIGroupUpdateLocalRejectionAndCancellation(t *testing.T) {
	calls := 0
	s := c5ImportService(func(r *http.Request) (*http.Response, error) { calls++; return nil, context.DeadlineExceeded })
	digest := strings.Repeat("f", 64)
	for _, tc := range []struct{ id, group, old, base, digest string }{
		{"22e0", "g", "old", "https://source.invalid", digest},
		{"22", "auto", "old", "https://source.invalid", digest},
		{"22", " ", "old", "https://source.invalid", digest},
		{"22", "g", "\x00", "https://source.invalid", digest},
		{"22", "g", "auto", "https://source.invalid", digest},
		{"22", "g", "old", " ", digest},
		{"22", "g", "old", "https://source.invalid", "bad"},
		{"22", "g", "old", "https://source.invalid", strings.ToUpper(digest)},
	} {
		if _, err := s.UpdateSub2APINewAPIGroupContext(t.Context(), c5ImportSession(PlatformSub2API), tc.id, tc.group, tc.old, tc.base, tc.digest, "synthetic-associated-key"); RemoteMutationOutcome(err) != MutationNotSent {
			t.Fatal("invalid request sent or not classified")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.UpdateSub2APINewAPIGroupContext(ctx, c5ImportSession(PlatformSub2API), "22", "g", "old", "https://source.invalid", digest, "synthetic-associated-key"); RemoteMutationOutcome(err) != MutationNotSent || calls != 0 || !errors.Is(err, context.Canceled) {
		t.Fatal("pre-dispatch cancellation was sent")
	}
	if _, err := s.UpdateSub2APINewAPIGroupContext(t.Context(), c5ImportSession(PlatformSub2API), "22", "g", "old", "https://source.invalid", digest, "synthetic-associated-key"); RemoteMutationOutcome(err) != MutationUncertain || calls != 1 || !requestTimedOut(err) {
		t.Fatal("post-dispatch timeout did not remain uncertain")
	}
}

func TestNewAPIGroupUpdateRedactsComparisonValues(t *testing.T) {
	base := " https://synthetic.invalid/v1/?foo=bar&x=1 "
	digest := strings.Repeat("a", 64)
	jsonForm, _ := json.Marshal(base)
	for _, raw := range []string{base, strings.TrimSpace(base), string(jsonForm[1 : len(jsonForm)-1]), url.QueryEscape(base), url.PathEscape(base), strings.ReplaceAll(base, "/", "\\/"), digest} {
		for _, status := range []int{409, 200} {
			t.Run(fmt.Sprintf("status-%d", status), func(t *testing.T) {
				s := c5ImportService(func(r *http.Request) (*http.Response, error) {
					return c5ImportResponse(r, status, map[string]any{"code": digest, "message": "身份需要核对 " + raw})
				})
				_, err := s.UpdateSub2APINewAPIGroupContext(t.Context(), c5ImportSession(PlatformSub2API), "22", "g", "old", base, digest, "synthetic-associated-key")
				var remote *RequestError
				if !errors.As(err, &remote) || !strings.Contains(remote.UpstreamMessage, "身份需要核对") || strings.Contains(remote.UpstreamMessage, raw) || strings.Contains(remote.UpstreamMessage, "synthetic.invalid") || remote.UpstreamCode != "" {
					t.Fatal("redaction removed safe reason or leaked comparison values")
				}
			})
		}
	}
}

func TestNewAPIGroupImportReadbackSeparatesNewMetadataFromOldConfiguration(t *testing.T) {
	const config = `"name":"safe-account","platform":"openai","type":"apikey","priority":100,"concurrency":50,"credentials":{"base_url":"https://source.invalid","pool_mode":true},"group_ids":[7],"groups":[{"id":7,"name":"readback"}]`
	for _, tc := range []struct {
		name, id, extra string
		want            *string
	}{
		{"group registered", "22", `{"upstream_billing_probe_enabled":true,"upstream_newapi_group":"fixed"}`, groupTestString("fixed")},
		{"empty registered", "22", `{"upstream_billing_probe_enabled":true,"upstream_newapi_group":""}`, groupTestString("")},
		{"group missing", "22", `{"upstream_billing_probe_enabled":true}`, nil},
		{"group wrong type", "22", `{"upstream_billing_probe_enabled":true,"upstream_newapi_group":null}`, nil},
		{"group duplicate", "22", `{"upstream_billing_probe_enabled":true,"upstream_newapi_group":"fixed","upstream_newapi_group":"fixed"}`, nil},
		{"raw ID ambiguous", "22e0", `{"upstream_billing_probe_enabled":true,"upstream_newapi_group":"fixed"}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			s := c5ImportService(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Method != http.MethodGet || r.URL.Path != "/api/v1/admin/accounts/22" || r.Header.Get("X-Admin-Account-Contract") != "" {
					t.Fatal("extra read or unexpected readback request")
				}
				return c5ImportResponse(r, 200, `{"code":0,"data":{"id":`+tc.id+`,`+config+`,"extra":`+tc.extra+`}}`)
			})
			got, err := s.ReadSub2APIImportConfigurationContextWithGroupObservation(t.Context(), c5ImportSession(PlatformSub2API), "22")
			if err != nil || calls != 1 || got.ID != "22" || got.Name != "safe-account" || got.Platform != "openai" || got.Type != "apikey" || !got.UpstreamBillingProbeEnabled || len(got.Groups) != 1 {
				t.Fatal("original configuration read changed")
			}
			if (got.NewAPIGroup == nil) != (tc.want == nil) || tc.want != nil && *got.NewAPIGroup != *tc.want {
				t.Fatal("malformed new metadata was accepted or valid group lost")
			}
			got, err = s.ReadSub2APIImportConfigurationContext(t.Context(), c5ImportSession(PlatformSub2API), "22")
			if err != nil || calls != 2 || got.NewAPIGroup != nil {
				t.Fatal("ordinary readback must not enable new observation")
			}
		})
	}
}

func TestNewAPIGroupImportHeaderOnlyForNewCreate(t *testing.T) {
	for _, groupField := range []bool{false, true} {
		t.Run(fmt.Sprint(groupField), func(t *testing.T) {
			calls := 0
			s := c5ImportService(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Method != http.MethodPost || r.URL.Path != "/api/v1/admin/accounts" || (r.Header.Get("X-Admin-Account-Contract") == "standard") != groupField {
					t.Fatal("creation contract header applied to wrong request")
				}
				return c5ImportResponse(r, 200, `{"code":0,"data":{"id":22}}`)
			})
			payload := map[string]any{"name": "synthetic-account"}
			if groupField {
				payload["upstream_newapi_group"] = "fixed"
			}
			id, err := s.CreateSub2APIImportAccountContext(t.Context(), c5ImportSession(PlatformSub2API), payload)
			if calls != 1 || id != "22" || err != nil {
				t.Fatal("existing create request did not succeed")
			}
		})
	}
}

// The receiving main station has more concrete API Key platforms than the
// Hub's existing account creation UI. Metadata for an already-linked account
// is platform-independent; this must not expand the original import options.
func TestNewAPIGroupInventoryConcretePlatformCompatibility(t *testing.T) {
	for _, platform := range []string{"openai", "anthropic", "gemini", "antigravity", "grok", "kimi", "zhipu", "deepseek", "minimax", "opencode_go", "typesafe", "command_code", "cline", "composite", "unknown"} {
		record := map[string]any{"type": "apikey", "platform": platform, "credentials": map[string]any{"base_url": "https://fixture.invalid"}, "extra": map[string]any{"upstream_newapi_group": "fixed"}}
		observed, ok := parseSub2APIAccountGroupObservation(record, "22")
		allowed := platform != "composite" && platform != "unknown"
		if ok != allowed || (ok && (observed.Platform != platform || observed.Group != "fixed")) {
			t.Errorf("unexpected concrete platform observation for %s", platform)
		}
		record["extra"] = map[string]any{"upstream_newapi_group": "auto"}
		if _, ok := parseSub2APIAccountGroupObservation(record, "22"); ok {
			t.Errorf("invalid stored auto value cannot be used as expected group for %s", platform)
		}
	}
}
