package knowledge

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/kiss-kedaya/chanshui/internal/gateway"
)

type v14KnowledgeTransport func(*http.Request) (*http.Response, error)

func (f v14KnowledgeTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestV14KnowledgeSerialUsesSameBudgetAndOneObserver(t *testing.T) {
	for _, path := range []struct {
		name  string
		check func(context.Context, gateway.Client, string, int) (Verdict, error)
	}{
		{"original", Check},
		{"current", CheckCurrentReviewed},
		{"cross-year", CheckCrossYear},
	} {
		for _, failTwice := range []bool{false, true} {
			t.Run(path.name+map[bool]string{false: "/recover", true: "/exhaust"}[failTwice], func(t *testing.T) {
				ctx, cancel := context.WithCancel(gateway.WithHubV14RetryPolicy(t.Context(), 1))
				defer cancel()
				before, after, calls := 0, 0, 0
				c := gateway.Client{BaseURL: "https://fixture.invalid", Mode: "chat", RetryDelay: time.Millisecond,
					HTTP: &http.Client{Transport: v14KnowledgeTransport(func(r *http.Request) (*http.Response, error) {
						gateway.RecordLogicalAttempt(r.Context())
						calls++
						var body map[string]any
						if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
							t.Fatal(err)
						}
						if body["max_tokens"] != float64(gateway.HubV14AnswerBudget) {
							t.Fatalf("budget=%v", body["max_tokens"])
						}
						stop := "stop"
						if calls == 1 || failTwice {
							stop = "length"
						}
						raw := `{"choices":[{"message":{"content":"不知道"},"finish_reason":"` + stop + `"}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`
						return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(raw)), Request: r}, nil
					})},
					BeforeCall: func(ctx context.Context, q gateway.CallRequest) (context.Context, error) { before++; return ctx, nil },
					AfterCall: func(ctx context.Context, q gateway.CallRequest, m gateway.Metrics, err error) error {
						after++
						if m.Attempts != 2 {
							t.Fatalf("observer attempts=%d", m.Attempts)
						}
						cancel()
						return nil
					},
				}
				v, _ := path.check(ctx, c, "fixture", 10)
				if before != 1 || after != 1 || calls != 2 || v.Attempts != 2 || len(v.Rows) != 1 {
					t.Fatalf("observer before=%d after=%d calls=%d verdict=%+v", before, after, calls, v)
				}
				if failTwice {
					if v.Rows[0].Kind != kindError || !strings.Contains(v.Rows[0].Error, "第1次") || !strings.Contains(v.Rows[0].Error, "第2次") {
						t.Fatalf("wrong final evidence %+v", v.Rows[0])
					}
				} else if v.Rows[0].Kind != kindUnknown || v.Rows[0].Error != "" {
					t.Fatalf("recovered response was not classified %+v", v.Rows[0])
				}
			})
		}
	}
}
