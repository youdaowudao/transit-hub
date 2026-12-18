package knowledge

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type marketTestTransport func(*http.Request) (*http.Response, error)

func (f marketTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestTransitHubMarketStorageAfterRestart(t *testing.T) {
	now := time.Date(2026, 12, 12, 1, 0, 0, 0, time.UTC)
	var raw json.RawMessage
	writes := 0
	reader := func(context.Context) (json.RawMessage, error) { return raw, nil }
	writer := func(_ context.Context, next json.RawMessage) error {
		raw = next
		writes++
		return nil
	}
	var calls atomic.Int32
	previous := marketHTTPClient
	t.Cleanup(func() { marketHTTPClient = previous })
	marketHTTPClient = &http.Client{Transport: marketTestTransport(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		if r.URL.Hostname() != "data-api.binance.vision" {
			return &http.Response{StatusCode: 503, Body: io.NopCloser(strings.NewReader(""))}, nil
		}
		start := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
		high, low := "48000", "47000"
		if r.URL.Query().Get("symbol") == "ETHUSDT" {
			high, low = "1500", "1450"
		}
		body := fmt.Sprintf(`[[%d,"1","%s","%s","1","1",%d]]`, start.UnixMilli(), high, low, start.Add(24*time.Hour-time.Millisecond).UnixMilli())
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	first := (&marketFeed{loadState: reader, saveState: writer}).Fetch(t.Context(), now)
	if !first.valid() || first.Date != "2026-12-11" || writes != 1 || calls.Load() == 0 {
		t.Fatal("first valid snapshot not saved")
	}
	before := calls.Load()
	restarted := &marketFeed{loadState: reader, saveState: writer}
	cached := restarted.Fetch(t.Context(), now.Add(12*time.Hour))
	if !cached.valid() || cached.Date != first.Date || *cached.UTC != *first.UTC || writes != 1 || calls.Load() != before {
		t.Fatal("same-day restart did not reuse persisted snapshot without HTTP")
	}
	if got := restarted.Fetch(t.Context(), now.Add(24*time.Hour)); got != nil || writes != 1 || calls.Load() <= before {
		t.Fatal("next day reused stale rows or saved failed fetch")
	}
}
