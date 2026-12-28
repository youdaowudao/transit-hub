package upstream

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestConnectionFollowVerifyUsageReference(t *testing.T) {
	ref := MainUsageReference{ID: "fixture-request", CreatedAt: time.Date(2026, 12, 20, 2, 30, 0, 0, time.UTC)}
	const row = `{"id":9,"request_id":"fixture-request","api_key_id":22,"group_id":125,"model":"fixture-model","created_at":"2026-12-20T02:30:00Z","actual_cost":0.125,"api_key":{"id":22,"key":"synthetic-canary-0123456789-ABCDEFG","name":"fixture"}}`
	for _, tc := range []struct {
		name, items   string
		status, total int
		want          string
		bad           bool
	}{
		{"unique", row, 200, 1, "22", false},
		{"mismatch", strings.Replace(row, "fixture-request", "other-request", 1), 200, 1, "", false},
		{"clientPrefix", strings.Replace(row, "fixture-request", "client:fixture-request", 1), 200, 1, "22", false},
		{"ambiguousPrefix", row + "," + strings.Replace(strings.Replace(row, "fixture-request", "client:fixture-request", 1), "22", "33", 1), 200, 2, "", true},
		{"doublePrefix", strings.Replace(row, "fixture-request", "client:client:fixture-request", 1), 200, 1, "", false},
		{"ambiguous", row + "," + strings.Replace(row, "22", "25", 1), 200, 2, "", true},
		{"missingPage", row, 200, 2, "", true},
		{"serverError", row, 500, 1, "", true},
		{"loginExpired", row, 401, 1, "", true},
		{"negativeID", strings.ReplaceAll(row, "22", "-1"), 200, 1, "", true},
		{"empty", "", 200, 0, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := billingRecordFixture(PlatformSub2API, func(req *http.Request) (int, string) {
				if req.Method != "GET" || req.URL.Path != "/api/v1/usage" {
					t.Errorf("unexpected operation %s %s", req.Method, req.URL.Path)
					return 403, "{}"
				}
				return tc.status, fmt.Sprintf(`{"code":0,"data":{"page":1,"page_size":100,"total":%d,"items":[%s]}}`, tc.total, tc.items)
			})
			key, err := s.VerifyUsageReference(t.Context(), "user", "workspace", "site", ref)
			if key != tc.want || (err != nil) != tc.bad {
				t.Fatalf("got id=%q err=%v, want id=%q error=%v", key, err, tc.want, tc.bad)
			}
			if err != nil && strings.Contains(err.Error(), "01234567") {
				t.Fatal("credential fragment in error")
			}
		})
	}
	t.Run("busy-site-window", func(t *testing.T) {
		calls := 0
		service := billingRecordFixture(PlatformSub2API, func(req *http.Request) (int, string) {
			calls++
			if req.URL.Query().Get("sort_order") != "desc" || req.URL.Query().Get("page") != fmt.Sprint(calls) {
				t.Fatal("wrong cursor or sort order")
			}
			items := make([]string, 0, 100)
			for i := 0; i < 100; i++ {
				n := 100*(calls-1) + i
				id := "other"
				if n == 505 {
					id = "client:fixture-request"
				}
				stamp := ref.CreatedAt.Add(time.Duration(1-n) * time.Second)
				items = append(items, fmt.Sprintf(`{"id":%d,"request_id":"%s","api_key_id":22,"created_at":"%s"}`, 99000-n, id, stamp.Format(time.RFC3339)))
			}
			return 200, fmt.Sprintf(`{"code":0,"data":{"page":%d,"page_size":100,"total":16453,"items":[%s]}}`, calls, strings.Join(items, ","))
		})
		id, err := service.VerifyUsageReference(t.Context(), "user", "workspace", "site", ref)
		if err != nil || id != "22" || calls != 7 {
			t.Fatalf("wrong result or incomplete window: pages=%d err=%v", calls, err)
		}
	})
	t.Run("newapi", func(t *testing.T) {
		s := billingRecordFixture(PlatformNewAPI, func(req *http.Request) (int, string) {
			if req.Method != "GET" {
				t.Error("unexpected write")
				return 403, "{}"
			}
			if req.URL.Path == "/api/status" {
				return 200, `{"success":true,"data":{"quota_per_unit":500000,"quota_display_type":"USD"}}`
			}
			if req.URL.Path != "/api/log/self" || req.URL.Query().Get("request_id") != ref.ID {
				t.Fatal("unexpected request")
			}
			return 200, fmt.Sprintf(`{"success":true,"data":{"page":1,"page_size":100,"total":1,"items":[{"id":2,"type":2,"token_id":44,"request_id":"fixture-request","group":"vip","model_name":"fixture-model","created_at":%d,"quota":10000}]}}`, ref.CreatedAt.Unix())
		})
		key, err := s.VerifyUsageReference(t.Context(), "user", "workspace", "site", ref)
		if err != nil || key != "44" {
			t.Fatalf("NewAPI reference: id=%q err=%v", key, err)
		}
	})
}
