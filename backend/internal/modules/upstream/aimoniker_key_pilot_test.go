package upstream

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestAimOnikerBackgroundCollectionUsesOneCutoffAndNoRawLog(t *testing.T) {
	now := time.Date(2031, 2, 3, 4, 5, 6, 0, time.UTC)
	cutoff := strconv.FormatInt(now.Add(-time.Minute).Unix(), 10)
	for _, mode := range []string{"open total changed", "statistics pending", "statistics pending missing", "closed total changed"} {
		t.Run(mode, func(t *testing.T) {
			pending := strings.HasPrefix(mode, "statistics pending")
			var mu sync.Mutex
			var calls []string
			var keyStarts []time.Time
			totals := 0
			openRanges := 0
			platform := singaporeCostPlatform(t, now, func(req *http.Request) (int, any) {
				mu.Lock()
				defer mu.Unlock()
				switch req.URL.Path {
				case "/api/token/":
					calls = append(calls, "directory")
					return 200, map[string]any{"data": map[string]any{"total": 2, "items": []any{
						map[string]any{"id": 1, "name": "one", "group": "stable"},
						map[string]any{"id": 2, "name": "two", "group": "stable"},
					}}}
				case "/api/log/self/stat":
					q := req.URL.Query()
					isFixed := q.Get("end_timestamp") == cutoff
					if !isFixed {
						openRanges++
					}
					name := q.Get("token_name")
					if name != "" {
						calls = append(calls, name)
						keyStarts = append(keyStarts, time.Now())
						if pending {
							return 200, map[string]any{"success": false, "message": "Statistics are still being calculated. Try again later."}
						}
						quota := 0
						if name == "one" {
							quota = 100
						}
						return 200, map[string]any{"data": map[string]any{"quota": quota}}
					}
					calls = append(calls, "total")
					totals++
					quota := 100
					if !isFixed {
						if totals > 1 {
							quota = 101
						}
					} else if mode == "closed total changed" && totals > 1 {
						quota = 101
					}
					return 200, map[string]any{"data": map[string]any{"quota": quota}}
				default:
					calls = append(calls, req.URL.Path)
					return 404, nil
				}
			})
			session := &Session{Platform: PlatformNewAPI, BaseURL: "https://aimoniker.top", UserID: "1", Cookie: "fixture", QuotaPerUnit: 100}
			site := newTestSite("pilot", "user", "workspace", 1, session)
			site.Platform = PlatformNewAPI
			cache := newKeySnapshotTestCache(site)
			if mode != "open total changed" && mode != "statistics pending missing" {
				if _, err := cache.SaveKeyUsageSnapshot(t.Context(), site.ID, fixtureKeySnapshot(now.Add(-time.Hour), 4)); err != nil {
					t.Fatal(err)
				}
			}
			svc := NewService(platform, nil, nil, cache)
			svc.now = func() time.Time { return now }
			svc.collectKeyUsageSnapshot(*site)

			got, err := cache.GetKeyUsageSnapshot(context.Background(), site.ID)
			if err != nil || got == nil {
				t.Fatalf("snapshot=%+v err=%v", got, err)
			}
			wantCalls := []string{"directory", "total", "one", "two", "total"}
			if pending {
				wantCalls = []string{"directory", "total", "one"}
			}
			if !reflect.DeepEqual(calls, wantCalls) || openRanges != 0 {
				t.Errorf("calls=%v, want=%v, open query ranges=%d", calls, wantCalls, openRanges)
			}
			if len(keyStarts) == 2 && keyStarts[1].Sub(keyStarts[0]) < 3500*time.Millisecond {
				t.Errorf("Key starts did not respect 3.5s: %v", keyStarts[1].Sub(keyStarts[0]))
			}
			if mode == "open total changed" {
				if !got.Complete || got.CollectedRawCost == nil || *got.CollectedRawCost != 1 || len(got.Items) != 2 || got.FailureAt != nil {
					t.Fatalf("fixed-scope collection not published: %+v", got)
				}
			} else if mode == "statistics pending missing" {
				if got.Complete || got.CollectedRawCost != nil || got.FailureAt == nil {
					t.Fatalf("first failed read must have no verified amounts: %+v", got)
				}
			} else if !got.Complete || got.CollectedRawCost == nil || *got.CollectedRawCost != 4 || got.FailureAt == nil || !got.CollectedAt.Equal(now.Add(-time.Hour+time.Second)) {
				t.Fatalf("failed read replaced the old verified values: %+v", got)
			}
			if pending {
				result, err := svc.CachedKeyUsageForDate(t.Context(), "user", "workspace", got.BusinessDate)
				if err != nil || len(result.Sites) != 1 || result.Sites[0].Error != "上游还在统计今天各 Key 的费用" {
					t.Fatalf("cached result must provide the same reason the page recognizes: %+v err=%v", result.Sites, err)
				}
			}
		})
	}
}

func TestAimonikerPilotDoesNotReplayWrittenStatistics(t *testing.T) {
	now := time.Date(2031, 2, 3, 4, 5, 6, 0, time.UTC)
	var wireKeyRequests atomic.Int32
	var servers sync.WaitGroup
	transport := &http.Transport{
		DialTLSContext: func(_ context.Context, _, _ string) (net.Conn, error) {
			client, server := net.Pipe()
			servers.Add(1)
			go func() {
				defer servers.Done()
				defer server.Close()
				reader := bufio.NewReader(server)
				for {
					req, err := http.ReadRequest(reader)
					if err != nil {
						return
					}
					body := `{"data":{"quota":100}}`
					if req.URL.Path == "/api/token/" {
						body = `{"data":{"total":1,"items":[{"id":1,"name":"one","group":"g"}]}}`
					} else if req.URL.Query().Get("token_name") != "" && wireKeyRequests.Add(1) == 1 {
						// The upstream has consumed the full request headers and drops the
						// connection before sending a response. A second wire request succeeds.
						return
					}
					if _, err := fmt.Fprintf(server, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", len(body), body); err != nil {
						return
					}
				}
			}()
			return client, nil
		},
	}
	t.Cleanup(func() {
		transport.CloseIdleConnections()
		servers.Wait()
	})
	session := &Session{Platform: PlatformNewAPI, BaseURL: "https://aimoniker.top", UserID: "1", Cookie: "fixture", QuotaPerUnit: 100}
	site := newTestSite("pilot", "user", "workspace", 1, session)
	site.Platform = PlatformNewAPI
	cache := newKeySnapshotTestCache(site)
	previous := fixtureKeySnapshot(now.Add(-time.Hour), 4)
	if _, err := cache.SaveKeyUsageSnapshot(t.Context(), site.ID, previous); err != nil {
		t.Fatal(err)
	}
	platform := NewPlatformService(NewHTTPClient(&http.Client{Transport: transport}))
	platform.now = func() time.Time { return now }
	svc := NewService(platform, nil, nil, cache)
	svc.now = func() time.Time { return now }
	svc.collectKeyUsageSnapshot(*site)
	value, err := cache.GetKeyUsageSnapshot(t.Context(), site.ID)
	if count := wireKeyRequests.Load(); count != 1 {
		t.Errorf("server received the same Key statistics request %d times", count)
	}
	if err != nil || value == nil || !value.Complete || value.FailureAt == nil || value.CollectedRawCost == nil || *value.CollectedRawCost != 4 {
		t.Fatalf("disconnect must retain prior verified amount: %+v err=%v", value, err)
	}
}

func TestAimonikerPilotConnectionPolicyDoesNotChangeSharedTransport(t *testing.T) {
	shared := &http.Transport{
		ForceAttemptHTTP2: true,
		TLSClientConfig:   &tls.Config{NextProtos: []string{"h2", "http/1.1"}},
	}
	shared.Clone() // Let the shared transport initialize its HTTP/2 setup first.
	sharedALPN := append([]string(nil), shared.TLSClientConfig.NextProtos...)
	pilot := freshHTTP1Transport(shared).(*http.Transport)
	if pilot == shared || !pilot.DisableKeepAlives || !pilot.Protocols.HTTP1() || pilot.Protocols.HTTP2() ||
		!reflect.DeepEqual(pilot.TLSClientConfig.NextProtos, []string{"http/1.1"}) || pilot.TLSNextProto != nil {
		t.Fatalf("pilot transport must restrict connections and TLS negotiation to HTTP/1.1: %+v", pilot)
	}
	if shared.DisableKeepAlives || shared.TLSNextProto["h2"] == nil || !reflect.DeepEqual(shared.TLSClientConfig.NextProtos, sharedALPN) {
		t.Fatal("pilot connection policy changed the shared transport")
	}
}
