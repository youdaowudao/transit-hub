package upstream

import (
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

type reuseCredentialRoundTripper func(*http.Request) (*http.Response, error)

func (f reuseCredentialRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func reuseCredentialReply(r *http.Request, status int, raw string) *http.Response {
	return &http.Response{Request: r, StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(raw))}
}

func TestReadImportExistingCredentialRejectsMaskedOrWrongIdentity(t *testing.T) {
	for _, tc := range []struct {
		name     string
		platform Platform
		body     string
		want     bool
	}{
		{"sub2 positive", PlatformSub2API, `{"code":0,"data":{"id":11,"key":"synthetic-full","group_id":70}}`, true},
		{"sub2 wrong id", PlatformSub2API, `{"code":0,"data":{"id":12,"key":"synthetic-full"}}`, false},
		{"sub2 masked", PlatformSub2API, `{"code":0,"data":{"id":11,"key":"synthetic****"}}`, false},
		{"newapi positive", PlatformNewAPI, `{"success":true,"data":{"key":"synthetic-full"}}`, true},
		{"newapi masked", PlatformNewAPI, `{"success":true,"data":{"key":"synthetic...tail"}}`, false},
		{"newapi wrong id", PlatformNewAPI, `{"success":true,"data":{"id":12,"key":"synthetic-full"}}`, false},
		{"newapi invalid success", PlatformNewAPI, `{"success":false,"data":{"key":"synthetic-full"}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			p := NewPlatformService(NewHTTPClient(&http.Client{Transport: reuseCredentialRoundTripper(func(r *http.Request) (*http.Response, error) {
				calls++
				if tc.platform == PlatformSub2API && (r.Method != http.MethodGet || r.URL.Path != "/api/v1/keys/11") {
					t.Fatal("wrong Sub2API credential read")
				}
				if tc.platform == PlatformNewAPI && (r.Method != http.MethodPost || r.URL.Path != "/api/token/11/key") {
					t.Fatal("wrong NewAPI credential read")
				}
				return reuseCredentialReply(r, 200, tc.body), nil
			})}))
			got, err := p.ReadImportUpstreamCredentialContext(t.Context(), c5ImportSession(tc.platform), "11", ImportCredentialOptions{DisableRedirects: true})
			if (err == nil) != tc.want || calls != 1 || tc.want && got != "synthetic-full" || !tc.want && got != "" {
				t.Fatal("credential identity/mask validation failed")
			}
		})
	}
}

func TestCredentialBulkUpdateSendsOnlyTwoFields(t *testing.T) {
	calls := 0
	p := NewPlatformService(NewHTTPClient(&http.Client{Transport: reuseCredentialRoundTripper(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/admin/accounts/bulk-update" {
			t.Fatal("credential update did not use field-level endpoint")
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		expected := map[string]any{"account_ids": []any{float64(22)}, "credentials": map[string]any{"base_url": "https://source.invalid", "api_key": "synthetic-full"}}
		if !reflect.DeepEqual(body, expected) {
			t.Fatal("credential write unexpectedly included other account fields")
		}
		return reuseCredentialReply(r, 200, `{"code":0,"data":{"results":[{"account_id":22,"success":true}]}}`), nil
	})}))
	err := p.UpdateSub2APIAdminAccountCredentialContext(t.Context(), c5ImportSession(PlatformSub2API), "22", "https://source.invalid", "synthetic-full", "synthetic-old")
	if err != nil || calls != 1 {
		t.Fatalf("strict credential patch failed: %v (%d)", err, calls)
	}
}
