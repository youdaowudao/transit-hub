package upstream

import (
	"net/http"
	"testing"
	"time"
)

func TestNewAPIMetricsAddSubscriptionRemainingToBalance(t *testing.T) {
	now := time.Date(2031, 1, 1, 4, 0, 0, 0, time.UTC)
	soon, later := now.Add(10*24*time.Hour).Unix(), now.Add(20*24*time.Hour).Unix()
	cases := map[string]struct {
		status       int
		body         map[string]any
		wantBalance  float64
		wantRecharge float64
		wantExpireAt *time.Time
	}{
		"有效订阅计入余额": {200, map[string]any{"data": map[string]any{"subscriptions": []any{
			map[string]any{"subscription": map[string]any{"status": "active", "amount_total": 50000000, "amount_used": 10000000, "end_time": later}},
			map[string]any{"subscription": map[string]any{"status": "active", "amount_total": 5000000, "amount_used": 0, "end_time": soon}},
			map[string]any{"subscription": map[string]any{"status": "active", "amount_total": 0, "amount_used": 0, "end_time": later}},
			map[string]any{"subscription": map[string]any{"status": "expired", "amount_total": 9000000, "amount_used": 0, "end_time": later}},
			map[string]any{"subscription": map[string]any{"status": "active", "amount_total": 9000000, "amount_used": 0, "end_time": now.Unix()}},
		}}}, 10 + 80 + 10, 10 + 80 + 10 + 7, timePointer(time.Unix(soon, 0).UTC())},
		"上游没有订阅功能": {404, map[string]any{"success": false}, 10, 17, nil},
		"没有订阅":     {200, map[string]any{"data": map[string]any{"subscriptions": []any{}}}, 10, 17, nil},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			p := singaporeCostPlatform(t, now, func(r *http.Request) (int, any) {
				switch r.URL.Path {
				case "/api/user/self":
					return 200, map[string]any{"data": map[string]any{"quota": 5000000, "used_quota": 3500000, "group": "a"}}
				case "/api/subscription/self":
					return tc.status, tc.body
				case "/api/log/self/stat":
					return 200, map[string]any{"data": map[string]any{"quota": 0}}
				case "/api/user/self/groups":
					return 200, map[string]any{"data": map[string]any{"a": 1}}
				case "/api/pricing":
					return 200, map[string]any{"data": []any{}}
				}
				t.Errorf("unexpected request: %s", r.URL.Path)
				return 500, map[string]any{}
			})
			metrics, err := p.FetchMetricsForDate(Session{Platform: PlatformNewAPI, BaseURL: "http://fixture.invalid", Cookie: "fixture-only", UserID: "42", QuotaPerUnit: 500000}, "2031-01-01")
			if err != nil {
				t.Fatal(err)
			}
			if metrics.Balance.Value == nil || *metrics.Balance.Value != tc.wantBalance {
				t.Fatalf("balance want=%v got=%v", tc.wantBalance, metrics.Balance.Value)
			}
			if metrics.HistoryRecharge.Value == nil || *metrics.HistoryRecharge.Value != tc.wantRecharge {
				t.Fatalf("history recharge want=%v got=%v", tc.wantRecharge, metrics.HistoryRecharge.Value)
			}
			if (tc.wantExpireAt == nil) != (metrics.SubscriptionExpireAt == nil) || tc.wantExpireAt != nil && !tc.wantExpireAt.Equal(*metrics.SubscriptionExpireAt) {
				t.Fatalf("expire at want=%v got=%v", tc.wantExpireAt, metrics.SubscriptionExpireAt)
			}
		})
	}
}

func timePointer(value time.Time) *time.Time { return &value }
