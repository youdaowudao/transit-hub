package ai_call

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"transithub/backend/internal/modules/upstream"
)

// Use the native billing planner, reader and record projector. Only the remote
// station and account directory are synthetic.
type followUsageSite struct {
	*priceFixture
	*upstream.Service
}

func (s followUsageSite) GetAIReadSite(ctx context.Context, user, ws, id string) (*upstream.Site, error) {
	return s.Service.GetAIReadSite(ctx, user, ws, id)
}
func (s followUsageSite) AISiteCatalog(ctx context.Context, user, ws string) ([]upstream.AISiteCatalogItem, error) {
	return s.priceFixture.AISiteCatalog(ctx, user, ws)
}

type followTransport func(*http.Request) (*http.Response, error)

func (f followTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type followCache struct {
	upstream.SiteCache
	site *upstream.Site
}

func (c followCache) Get(context.Context, string) (*upstream.Site, error) {
	v := *c.site
	return &v, nil
}

func TestAIConnectionFollowR4AccountUsage(t *testing.T) {
	f := &billingFixture{priceFixture: newPriceFixture(upstream.PlatformSub2API)}
	site := f.sites["site"]
	site.Status = upstream.StatusConnected
	client := &http.Client{Transport: followTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" || (r.URL.Path != "/api/v1/usage" && r.URL.Path != "/api/v1/usage/stats") {
			return nil, fmt.Errorf("unexpected billing endpoint")
		}
		q := r.URL.Query()
		var rows []map[string]any
		for i := 1; i <= 7; i++ {
			key, group := "22", "125"
			if i > 2 {
				group = "126"
			}
			if i > 5 {
				key = "23"
			}
			if q.Get("api_key_id") != "" && q.Get("api_key_id") != key || q.Get("group_id") != "" && q.Get("group_id") != group {
				continue
			}
			rows = append(rows, map[string]any{"id": i, "request_id": fmt.Sprintf("fixture-request-%d", i), "api_key_id": json.Number(key), "group_id": json.Number(group), "created_at": "2026-12-20T02:30:00Z", "actual_cost": 1})
		}
		data := map[string]any{"total": len(rows), "items": rows}
		if r.URL.Path == "/api/v1/usage/stats" {
			data = map[string]any{"total_requests": len(rows), "total_input_tokens": 5, "total_output_tokens": 0, "total_cache_tokens": 0, "total_cache_creation_tokens": 0, "total_cache_read_tokens": 0, "total_tokens": 5, "total_actual_cost": len(rows), "total_cost": len(rows), "average_duration_ms": 1}
		}
		body, _ := json.Marshal(map[string]any{"code": 0, "data": data})
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Request: r, Body: io.NopCloser(strings.NewReader(string(body)))}, nil
	})}
	svc := upstream.NewService(upstream.NewPlatformService(upstream.NewHTTPClient(client)), nil, nil, followCache{site: site})
	s, _, mux := fixturePriceService(f.priceFixture)
	s.upstreamRead.bindings, s.upstreamRead.sites = f, followUsageSite{f.priceFixture, svc}
	priceEnable(t, mux)
	for _, group := range []string{"", "126"} {
		for _, view := range []string{"summary", "records", "request"} {
			t.Run(view+"/group="+group, func(t *testing.T) {
				var targets []map[string]any
				for i := 1; i <= 5; i++ {
					target := map[string]any{"accountId": "637", "types": []string{"consumption"}, "startDate": "2026-12-20", "endDate": "2026-12-20"}
					if group != "" {
						target["groupId"] = group
					}
					if view == "request" {
						target["requestId"] = fmt.Sprintf("fixture-request-%d", i)
					}
					targets = append(targets, target)
					if view != "request" {
						break
					}
				}
				w := queryUpstream(mux, "usage", view, map[string]any{"targets": targets}, fixtureIP)
				raw, status := queryValue(w)
				var got []billingResult
				if w.Code != 200 || json.Unmarshal(raw, &got) != nil || len(got) != len(targets) {
					t.Fatalf("usage/%s HTTP=%d status=%s expected %d results, got %d", view, w.Code, status, len(targets), len(got))
				}
				var count int
				seen := map[string]bool{}
				for _, result := range got {
					if result.Status != "ok" && result.Status != "no_data" {
						t.Errorf("usage/%s target %d got %s want complete", view, result.Index, result.Status)
					}
					if view == "summary" {
						count += int(result.Metrics["total_requests"])
						if result.PageTotals != nil {
							n, _ := strconv.Atoi(fmt.Sprint(result.PageTotals["matched_records"]))
							count = n
						}
						continue
					}
					if result.Records != nil {
						for _, row := range *result.Records {
							id := fmt.Sprint(row["record_id"])
							if seen[id] || fmt.Sprint(row["api_key_id"]) != "22" || group != "" && fmt.Sprint(row["group_id"]) != group {
								t.Errorf("repeated or unrelated row %s", id)
							}
							seen[id] = true
							count++
						}
					}
				}
				want := 5
				if group != "" {
					want = 3
				}
				if count != want {
					t.Errorf("usage/%s group=%q matched %d want %d", view, group, count, want)
				}
			})
		}
	}
}
