package engine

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

	"github.com/kiss-kedaya/chanshui/internal/hub/store"
)

const videoItemID = "astra_video"

func videoReference(body []byte) string {
	var request struct {
		Input []struct {
			Content json.RawMessage `json:"content"`
		}
	}
	if json.Unmarshal(body, &request) != nil || len(request.Input) == 0 {
		return ""
	}
	var content []struct {
		Type string
		ID   string `json:"video_id"`
	}
	if json.Unmarshal(request.Input[0].Content, &content) != nil {
		return ""
	}
	for _, part := range content {
		if part.Type == "input_video_reference" {
			return part.ID
		}
	}
	return ""
}

func videoFixtureResponse(req *http.Request, output map[string]any) *http.Response {
	raw, _ := json.Marshal(map[string]any{"status": "completed", "id": "resp_fixture", "object": "response", "output": []any{output}, "usage": map[string]int{"input_tokens": 10, "output_tokens": 5}})
	return upstreamFixtureResponse(req, 200, "application/json", string(raw))
}

func videoToolResponse(req *http.Request, id string, round int, withSound bool) *http.Response {
	modalities := []string{"frames"}
	if withSound {
		modalities = append(modalities, "audio")
	}
	return videoFixtureResponse(req, map[string]any{"type": "video_read_call", "id": fmt.Sprintf("vrc_%d", round), "call_id": fmt.Sprintf("call_%d", round), "status": "completed", "execution": "client", "video_id": id, "start_seconds": 0, "end_seconds": 8, "frames": map[string]int{"fps": 1}, "modalities": modalities, "compression": 0.05})
}

func videoFinalResponse(req *http.Request, answer string) *http.Response {
	return videoFixtureResponse(req, map[string]any{"type": "message", "role": "assistant", "status": "completed", "content": []any{map[string]any{"type": "output_text", "text": answer}}})
}

func TestAstraVideoRoundTripAndRetry(t *testing.T) {
	for _, tc := range []struct {
		name, read, joint string
		reads             int
		sound             bool
		wrong             bool
	}{
		{"guessed", "unknown", "unknown", 0, false, false},
		{"muted", "pass", "unknown", 1, false, false},
		{"wrong", "pass", "fail", 1, true, true},
		{"beyond-old-limits", "pass", "pass", 9, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, o, id, c := astraReport(t, "openai", false, videoItemID)
			_, snap, err := s.LoadRun(t.Context(), o, id)
			if err != nil || len(snap.Questions) != 1 {
				t.Fatalf("want exactly the requested video: %d, %v", len(snap.Questions), err)
			}
			q := snap.Questions[0]
			var firstID string
			total := 0
			run := func(reads int, sound, wrong bool, wantRead, wantJoint string) {
				t.Helper()
				round := 0
				var token string
				tr := fixtureTransport(func(req *http.Request) (*http.Response, error) {
					raw, err := io.ReadAll(req.Body)
					if err != nil {
						return nil, err
					}
					round++
					vid := videoReference(raw)
					if round == 1 {
						token = vid
					}
					if vid == "" || vid != token || vid == firstID || req.URL.Path != "/v1/responses" || strings.Contains(string(raw), q.Expected) || !strings.Contains(string(raw), q.Prompt) || !strings.Contains(string(raw), `"max_output_tokens":8192`) {
						t.Error("missing or stale video reference, prompt, budget, wrong endpoint or answer disclosure")
					}
					if strings.Count(string(raw), `"type":"video_read_call_output"`) != round-1 || strings.Count(string(raw), "data:image/jpeg;base64,") != 8*(round-1) || (strings.Contains(string(raw), "data:audio/wav;base64,") != (sound && round > 1)) {
						t.Error("wrong media on initial request or incomplete replay")
					}
					if round <= reads {
						return videoToolResponse(req, vid, round, sound), nil
					}
					answer := q.Expected
					if wrong {
						answer = "00 00 00 00"
					}
					return videoFinalResponse(req, answer), nil
				})
				if err := RunOne(t.Context(), s, o, id, c, Config{DisableBankSync: true, Transport: tr}); err != nil {
					t.Fatal(err)
				}
				firstID = token
				total += round
				report, summary := readScoringReport(t, s, o, id)
				saved := asMap(summary["astraVideo"])
				usage := asMap(asMap(summary["verdict"])["usage"])
				if round != reads+1 || summary["totalScore"] != nil || saved["read"] != wantRead || saved["joint"] != wantJoint ||
					usage["total_tokens"] != float64(15*total) || usage["requests"] != float64(total) {
					t.Fatalf("rounds=%d score=%v video=%v usage=%v", round, summary["totalScore"], saved, usage)
				}
				items, err := s.ListItems(t.Context(), o, id, store.Filters{})
				if err != nil || len(items.Items) != 1 {
					t.Fatalf("missing video item: %v", err)
				}
				item := items.Items[0]
				var result map[string]any
				if err := json.Unmarshal(item.Result, &result); err != nil {
					t.Fatal(err)
				}
				evidence := asMap(result["evidence"])
				if evidence["read"] != wantRead || evidence["joint"] != wantJoint || item.Attempts != total || strings.Contains(string(item.Result), "base64,") || strings.Contains(string(item.Result), token) || item.Prompt != q.Prompt || item.Expected != q.Expected || item.Seed != q.Seed {
					t.Fatalf("video evidence inconsistent with snapshot or leaked inline data (read=%v joint=%v attempts=%d)", evidence["read"], evidence["joint"], item.Attempts)
				}
				if wantJoint == "unknown" {
					if report.Status != "partial" || item.Status != "error" {
						t.Fatalf("incomplete proof must remain retryable: %s %s", report.Status, item.Status)
					}
				} else if report.Status != "done" || item.Status != "done" || asMap(result["judgment"])["status"] != "reference" {
					t.Fatalf("clear answers are finished reference items: %s %s", report.Status, item.Status)
				}
				history, err := s.ListReports(t.Context(), o, store.Filters{})
				if err != nil || len(history.Items) != 1 || !strings.Contains(string(history.Items[0].Summary), `"astraVideo"`) || strings.Contains(string(history.Items[0].Summary), `"reads"`) {
					t.Fatalf("history must retain the two outcomes without detailed media records: %v", err)
				}
			}
			run(tc.reads, tc.sound, tc.wrong, tc.read, tc.joint)
			if tc.joint == "unknown" {
				if _, err := s.RetryReport(t.Context(), o, store.RetryRequest{ReportID: id, RetryID: strings.Repeat("a", 32), ItemIDs: []string{videoItemID}}); err != nil {
					t.Fatal(err)
				}
				_, pending := readScoringReport(t, s, o, id)
				if pending["astraVideo"] != nil {
					t.Fatal("stale video score during retry")
				}
				run(1, true, false, "pass", "pass")
			}
		})
	}
}

func TestAstraVideoOverlapsIndependentQuestion(t *testing.T) {
	for _, limit := range []int{0, 16} {
		t.Run(fmt.Sprint(limit), func(t *testing.T) {
			s, err := store.Open(":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			o := store.Owner{UserID: "fixture", WorkspaceID: "video-overlap"}
			settings, err := s.Settings(t.Context(), o)
			if err != nil {
				t.Fatal(err)
			}
			settings.MaxAttempts, settings.Concurrency, settings.Protocol, settings.Retries = limit, 2, "openai", 0
			if _, err = s.SaveSettings(t.Context(), o, settings); err != nil {
				t.Fatal(err)
			}
			id := strings.Repeat("d", 32)
			c := Credential{BaseURL: "https://fixture.invalid", Key: "synthetic-video-fixture", Protocol: settings.Protocol}
			if _, err = s.CreateReport(t.Context(), o, store.CreateRequest{Conversation: boolOption(false), ReportID: id, TargetID: "1", Model: astraModel, SelectedQuestionIDs: []string{"Q2", videoItemID}, Target: store.Target{AccountID: "1", BaseURL: c.BaseURL, Protocol: c.Protocol}}); err != nil {
				t.Fatal(err)
			}
			_, snap, err := s.LoadRun(t.Context(), o, id)
			if err != nil || len(snap.Questions) != 2 {
				t.Fatalf("expected ordinary and video side by side: %v (%d)", err, len(snap.Questions))
			}
			var correct string
			for _, q := range snap.Questions {
				if q.Definition.ID == videoItemID {
					correct = q.Expected
				}
			}
			ordinary, video := make(chan struct{}), make(chan struct{})
			var iqCalls, videoCalls atomic.Int32
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			tr := fixtureTransport(func(req *http.Request) (*http.Response, error) {
				b, _ := io.ReadAll(req.Body)
				if strings.Contains(string(b), `"hi"`) {
					return fixtureResponse(req, "OK"), nil
				}
				if vid := videoReference(b); vid != "" {
					if videoCalls.Add(1) == 1 {
						close(video)
						select {
						case <-ordinary:
						case <-ctx.Done():
							return nil, ctx.Err()
						}
						return videoToolResponse(req, vid, 1, true), nil
					}
					return videoFinalResponse(req, correct), nil
				}
				if iqCalls.Add(1) == 1 {
					close(ordinary)
				}
				select {
				case <-video:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				return fixtureResponse(req, "最终答案: 不知道"), nil
			})
			if err := RunOne(ctx, s, o, id, c, Config{DisableBankSync: true, Transport: tr}); err != nil {
				t.Fatal(err)
			}
			_, summary := readScoringReport(t, s, o, id)
			if ctx.Err() != nil || iqCalls.Load() != 1 || videoCalls.Load() != 2 || summary["totalScore"] != float64(0) || asMap(summary["astraVideo"])["joint"] != "pass" {
				t.Fatalf("expected overlap with unchanged ordinary zero, IQ=%d video=%d score=%v result=%v timeout=%v", iqCalls.Load(), videoCalls.Load(), summary["totalScore"], summary["astraVideo"], ctx.Err())
			}
		})
	}
}
