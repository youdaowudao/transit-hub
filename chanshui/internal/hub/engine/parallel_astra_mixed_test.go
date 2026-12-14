package engine

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Keep the ordinary reasoning and GPT protocol replies in flight. Both the
// video tool round trip and the one cache conversation must finish meanwhile.
func TestAstraIndependentChecksFinishWhileIQAndProtocolWait(t *testing.T) {
	withRetryClock(testAstraIndependentChecksFinishWhileIQAndProtocolWait)(t)
}

func testAstraIndependentChecksFinishWhileIQAndProtocolWait(t *testing.T) {
	s, o, id, cred := astraReport(t, "openai", false, "Q2", "gpt_official", videoItemID, "cache")
	_, snap, err := s.LoadRun(t.Context(), o, id)
	if err != nil {
		t.Fatal(err)
	}
	var answer string
	for _, q := range snap.Questions {
		if q.Definition.ID == videoItemID {
			answer = q.Expected
		}
	}
	if answer == "" {
		t.Fatal("missing video question")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	iqReady, gptReady, videoSaved, cacheSaved := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	wait := func(a, b <-chan struct{}) error {
		for _, signal := range []<-chan struct{}{a, b} {
			select {
			case <-signal:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}
	var preflight, iq, gpt, video, cache atomic.Int32
	tr := fixtureTransport(func(req *http.Request) (*http.Response, error) {
		raw, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		if strings.Contains(string(raw), `"hi"`) {
			preflight.Add(1)
			return fixtureResponse(req, "OK"), nil
		}
		item, _ := req.Context().Value(itemAttemptContextKey{}).(*itemAttempts)
		if item == nil {
			return nil, fmt.Errorf("unassigned request")
		}
		switch item.ID {
		case "Q2":
			if iq.Add(1) == 1 {
				close(iqReady)
			}
			if err = wait(videoSaved, cacheSaved); err != nil {
				return nil, err
			}
			return fixtureResponse(req, "最终答案: 不知道"), nil
		case "gpt_official":
			if gpt.Add(1) == 1 {
				close(gptReady)
			}
			if err = wait(videoSaved, cacheSaved); err != nil {
				return nil, err
			}
			// A failed protocol check must not suppress the separate video result.
			return upstreamFixtureResponse(req, 404, "application/json", `{"error":{"message":"fixture endpoint not available"}}`), nil
		case videoItemID:
			round := video.Add(1)
			if err = wait(iqReady, gptReady); err != nil {
				return nil, err
			}
			vid := videoReference(raw)
			if vid == "" || strings.Count(string(raw), `"type":"video_read_call_output"`) != int(round)-1 {
				t.Error("missing video reference or tool reply sent before the request")
			}
			if round == 1 {
				return videoToolResponse(req, vid, 1, true), nil
			}
			return videoFinalResponse(req, answer), nil
		case "cache":
			turn := cache.Add(1)
			if err = wait(iqReady, gptReady); err != nil {
				return nil, err
			}
			if turn > 1 && !strings.Contains(string(raw), fmt.Sprintf("cache-reply-%d", turn-1)) {
				t.Errorf("cache turn %d did not carry the preceding reply", turn)
			}
			return fixtureResponse(req, fmt.Sprintf("cache-reply-%d", turn)), nil
		default:
			return nil, fmt.Errorf("unexpected item %s", item.ID)
		}
	})
	notify := func(event string, data map[string]any) {
		if event != "item-saved" {
			return
		}
		switch data["itemId"] {
		case videoItemID:
			close(videoSaved)
		case "cache":
			close(cacheSaved)
		}
	}
	if err = RunOne(ctx, s, o, id, cred, Config{DisableBankSync: true, Transport: tr, Notify: notify}); err != nil {
		t.Fatal(err)
	}
	_, summary := readScoringReport(t, s, o, id)
	results := asMap(summary["astraVideo"])
	if ctx.Err() != nil || preflight.Load() != 1 || iq.Load() != 1 || gpt.Load() != 2 || video.Load() != 2 || cache.Load() != 6 || results["read"] != "pass" || results["joint"] != "pass" || partOf(t, summary, "gpt_official")["points"] != float64(0) {
		t.Fatalf("preflight=%d iq=%d protocol=%d video=%d cache=%d results=%v context=%v", preflight.Load(), iq.Load(), gpt.Load(), video.Load(), cache.Load(), results, ctx.Err())
	}
}
