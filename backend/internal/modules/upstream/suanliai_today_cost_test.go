package upstream

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

func TestSuanliaiTodayCostSync(t *testing.T) {
	const (
		start = "1796659200"
		end   = "1796745599"
	)
	now := time.Unix(1796660900, 0)
	charge := map[string]any{"created_at": 1796659532, "type": 2, "quota": 1980000, "request_id": "charge-a", "other": `{"task_id":"task-1"}`}
	refund := map[string]any{"created_at": 1796660838, "type": 6, "quota": 1980000, "other": `{"task_id":"task-1"}`}
	unrelated := map[string]any{"created_at": 1796659600, "type": 2, "quota": 1000000, "request_id": "charge-b"}
	unmatched := map[string]any{"created_at": 1796660900, "type": 6, "quota": 1500000, "other": map[string]any{"task_id": "prior-day"}}
	for _, tc := range []struct {
		name       string
		baseURL    string
		charges    []map[string]any
		refunds    []map[string]any
		incomplete bool
		want       float64
	}{
		{name: "full refund", baseURL: "https://suanliai.top", charges: []map[string]any{charge}, refunds: []map[string]any{refund}},
		{name: "other costs and earlier tasks", baseURL: "https://suanliai.top", charges: []map[string]any{charge, unrelated}, refunds: []map[string]any{refund, unmatched}, want: 2},
		{name: "incomplete refund", baseURL: "https://suanliai.top", charges: []map[string]any{charge}, refunds: []map[string]any{refund}, incomplete: true},
		{name: "duplicate refund", baseURL: "https://suanliai.top", charges: []map[string]any{charge}, refunds: []map[string]any{refund, refund}, incomplete: true},
		{name: "another site", baseURL: "https://suanliai.top.fixture.invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logRequests := 0
			p := singaporeCostPlatform(t, now, func(r *http.Request) (int, any) {
				switch r.URL.Path {
				case "/api/user/self":
					return 200, map[string]any{"success": true, "data": map[string]any{"id": 42, "quota": 5000000}}
				case "/api/log/self/stat":
					return 200, map[string]any{"success": true, "data": map[string]any{"quota": 1980000}}
				case "/api/log/self":
					logRequests++
					query := r.URL.Query()
					if query.Get("start_timestamp") != start || query.Get("end_timestamp") != end || query.Get("p") != "1" {
						t.Errorf("wrong business-day request: %v", query)
					}
					rows := tc.charges
					if query.Get("type") == "6" {
						rows = tc.refunds
					} else if query.Get("type") != "2" {
						t.Errorf("unexpected type: %v", query)
					}
					total := len(rows)
					if tc.incomplete && len(rows) == 1 && query.Get("type") == "6" {
						total++
					}
					return 200, map[string]any{"success": true, "data": map[string]any{"items": rows, "total": total}}
				default:
					return 404, map[string]any{"success": false, "message": "fixture endpoint unavailable"}
				}
			})
			session := &Session{Platform: PlatformNewAPI, BaseURL: tc.baseURL, UserID: "42", QuotaPerUnit: 500000, AccessToken: "synthetic"}
			site := newTestSite("site", "user", "workspace", 1, session)
			site.BaseURL, site.Platform = tc.baseURL, PlatformNewAPI
			cache := newSyncTestCache(site)
			service := NewService(p, nil, nil, cache)
			service.now = func() time.Time { return now }
			service.SetAdminAccountResolver(&fakeAccountResolver{current: map[string]string{"user": "workspace"}})
			service.SetBackgroundTasksDisabled(true)

			response, err := service.Sync(t.Context(), "user", "site")
			if err != nil || response.Status != StatusConnected {
				t.Fatalf("sync failed: status=%s err=%v", response.Status, err)
			}
			if value := response.Metrics.TodayConsume.Value; value == nil || *value != 3.96 {
				t.Fatalf("the original cost input must remain 3.96: %v", value)
			}
			wire, err := json.Marshal(response.Metrics)
			if err != nil {
				t.Fatal(err)
			}
			var view struct {
				Net *struct {
					Date  string
					Value *float64
					Error string
				} `json:"todayNetConsume"`
			}
			if err := json.Unmarshal(wire, &view); err != nil {
				t.Fatal(err)
			}
			if tc.baseURL != "https://suanliai.top" {
				if logRequests != 0 || view.Net != nil {
					t.Fatalf("other sites must keep the original query and result: requests=%d", logRequests)
				}
				return
			}
			if logRequests != 2 || view.Net == nil || view.Net.Date != "2026-12-08" {
				t.Fatalf("same-day net result missing: requests=%d wire=%s", logRequests, wire)
			}
			if tc.incomplete {
				if view.Net.Value != nil || view.Net.Error == "" {
					t.Fatalf("incomplete or duplicate refund must be unavailable: %s", wire)
				}
			} else if view.Net.Value == nil || *view.Net.Value != tc.want || view.Net.Error != "" {
				t.Fatalf("unexpected net result, want %v: %s", tc.want, wire)
			}
		})
	}
}
