package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kiss-kedaya/chanshui/internal/api"
	"github.com/kiss-kedaya/chanshui/internal/hub/prefixcheck"
	"github.com/kiss-kedaya/chanshui/internal/hub/questions"
	"github.com/kiss-kedaya/chanshui/internal/hub/store"
)

func TestAstraVideoExecutionGuards(t *testing.T) {
	for _, tc := range []struct {
		path  string
		value any
	}{
		{"definition.revision", 2}, {"definition.parameters.clip", "invalid"},
		{"definition.parameters.sha256", ""}, {"definition.parameters.extra", "extra"},
		{"seed", -1}, {"prompt", "changed"}, {"expected", "00 00 00 00"},
		{"protocol", "chat"}, {"model", "gpt-6.3-terra"}, {"version", api.HubScoringVersionV14},
		{"blacklist", "https://sub.jaaak.cc"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			s, o, id, c := astraReport(t, "openai", false, videoItemID)
			query := `UPDATE hub_reports SET snapshot_json=json_set(snapshot_json,'$.questions[0].` + tc.path + `',?) WHERE report_id=?`
			switch tc.path {
			case "protocol":
				query = `UPDATE hub_reports SET snapshot_json=json_set(snapshot_json,'$.settings.protocol',?) WHERE report_id=?`
			case "model":
				query = `UPDATE hub_reports SET model=? WHERE report_id=?`
			case "version":
				query = `UPDATE hub_reports SET summary_json=json_set(summary_json,'$.verdict.scoring_version',?) WHERE report_id=?`
			case "blacklist":
				c.BaseURL = tc.value.(string)
				query = `UPDATE hub_reports SET base_url=? WHERE report_id=?`
			}
			if _, err := s.RuntimeDB().ExecContext(t.Context(), query, tc.value, id); err != nil {
				t.Fatal(err)
			}
			tr := fixtureTransport(func(req *http.Request) (*http.Response, error) {
				t.Error("invalid snapshot or blocked target reached the network")
				return fixtureResponse(req, "OK"), nil
			})
			if err := RunOne(t.Context(), s, o, id, c, Config{DisableBankSync: true, Transport: tr}); err != nil {
				t.Fatal(err)
			}
			report, summary := readScoringReport(t, s, o, id)
			if summary["astraVideo"] != nil || summary["attempts"] != float64(0) {
				t.Fatal("video conclusion or billable attempt without execution")
			}
			if tc.path == "blacklist" {
				if report.Status != "done" || summary["totalScore"] != float64(0) || summary["blacklist"] == nil {
					t.Fatal("lost original blacklist precedence")
				}
				return
			}
			items, err := s.ListItems(t.Context(), o, id, store.Filters{})
			if err != nil || report.Status != "partial" || len(items.Items) != 1 || items.Items[0].Status != "error" || !strings.Contains(string(items.Items[0].Result), "未发送视频") {
				t.Fatalf("expected a retryable local failure, got %s: %v", report.Status, err)
			}
		})
	}
}

func TestAstraVideoUnsupportedAndRetryAccounting(t *testing.T) {
	withRetryClock(testAstraVideoUnsupportedAndRetryAccounting)(t)
}

func testAstraVideoUnsupportedAndRetryAccounting(t *testing.T) {
	s, o, id, c := astraReport(t, "openai", false, videoItemID)
	_, original, err := s.LoadRun(t.Context(), o, id)
	if err != nil {
		t.Fatal(err)
	}
	q := original.Questions[0]
	var calls int
	c.Key = "pass" // A short synthetic credential collides with the public result code.
	tr := fixtureTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		raw, _ := io.ReadAll(req.Body)
		if calls <= 2 {
			return upstreamFixtureResponse(req, 400, "application/json", `{"error":{"message":"unsupported video_read; data:image/jpeg;base64,fixture-encoded"}}`), nil
		}
		if req.URL.Path != "/v1/responses" || !strings.Contains(string(raw), `"max_output_tokens":128`) || !strings.Contains(string(raw), q.Prompt) {
			t.Error("new budget or original question/protocol lost on retry")
		}
		if calls == 3 {
			return videoToolResponse(req, videoReference(raw), 1, true), nil
		}
		return videoFinalResponse(req, q.Expected), nil
	})
	cfg := Config{DisableBankSync: true, Transport: tr}
	if err := RunOne(t.Context(), s, o, id, c, cfg); err != nil {
		t.Fatal(err)
	}
	report, summary := readScoringReport(t, s, o, id)
	if report.Status != "partial" || calls != 2 || asMap(summary["astraVideo"])["read"] != "unsupported" || summary["totalScore"] != nil {
		t.Fatalf("wrong unsupported status: %v", summary["astraVideo"])
	}
	items, err := s.ListItems(t.Context(), o, id, store.Filters{})
	if err != nil || len(items.Items) != 1 || strings.Contains(string(items.Items[0].Result), "fixture-encoded") || !strings.Contains(string(items.Items[0].Result), "unsupported video_read") {
		t.Fatalf("missing rejection or unredacted media echo: %v", err)
	}
	settings := original.Settings
	settings.Protocol, settings.MaxOutputTokens = "chat", 128
	if _, err := s.SaveSettings(t.Context(), o, settings); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RetryReport(t.Context(), o, store.RetryRequest{ReportID: id, RetryID: strings.Repeat("a", 32), ItemIDs: []string{videoItemID}}); err != nil {
		t.Fatal(err)
	}
	_, pending := readScoringReport(t, s, o, id)
	if pending["astraVideo"] != nil {
		t.Fatal("stale result on pending retry")
	}
	if err := RunOne(t.Context(), s, o, id, c, cfg); err != nil {
		t.Fatal(err)
	}
	report, summary = readScoringReport(t, s, o, id)
	usage := asMap(asMap(summary["verdict"])["usage"])
	video := asMap(summary["astraVideo"])
	if report.Status != "done" || calls != 4 || usage["known_requests"] != float64(2) || usage["requests"] != float64(4) || usage["total_tokens"] != float64(30) || video["read"] != "pass" || video["joint"] != "pass" {
		t.Fatalf("usage=%v, video=%v, calls=%d", usage, video, calls)
	}
	items, err = s.ListItems(t.Context(), o, id, store.Filters{})
	if err != nil || len(items.Items) != 1 || items.Items[0].Attempts != 4 || items.Items[0].Seed != q.Seed || !strings.Contains(string(items.Items[0].Result), `"joint":"pass"`) {
		t.Fatalf("wrong saved retry: %v", err)
	}
}

func TestAstraVideoKeepsOrdinaryScoringAndRetry(t *testing.T) {
	if len(api.HubItemParts(videoItemID)) != 0 {
		t.Fatal("video creates a total-score dependency")
	}
	testItem := prefixcheck.StoredItem{Kind: videoItemID, Prompt: "fixture", Result: json.RawMessage(`{"metrics":{"UsagePresent":true,"Status":200,"InputTokens":6}}`)}
	if candidate, injection, skipped := prefixcheck.Extract(testItem); candidate != nil || injection != nil || !skipped {
		t.Fatal("video used for prefix check")
	}
	s, o, id, c := astraReport(t, "openai", false, "Q10", videoItemID)
	var videoCalls, total atomic.Int32
	tr := fixtureTransport(func(req *http.Request) (*http.Response, error) {
		total.Add(1)
		raw, _ := io.ReadAll(req.Body)
		if vid := videoReference(raw); vid != "" {
			if videoCalls.Add(1) == 1 {
				return videoToolResponse(req, vid, 1, true), nil
			}
			return videoFinalResponse(req, "00 00 00 00"), nil
		}
		if strings.Contains(string(raw), `"hi"`) {
			return fixtureResponse(req, "OK"), nil
		}
		return fixtureResponse(req, "这是合成的模型自报"), nil
	})
	cfg := Config{DisableBankSync: true, Transport: tr}
	if err := RunOne(t.Context(), s, o, id, c, cfg); err != nil {
		t.Fatal(err)
	}
	check := func(score float64, wantCalls int32) {
		t.Helper()
		_, summary := readScoringReport(t, s, o, id)
		video := asMap(summary["astraVideo"])
		usage := asMap(asMap(summary["verdict"])["usage"])
		if video["read"] != "pass" || video["joint"] != "fail" || summary["totalScore"] != score || total.Load() != wantCalls || videoCalls.Load() != 2 || usage["total_tokens"] != float64(15*wantCalls) {
			t.Errorf("total=%v video=%v calls=%d/%d usage=%v", summary["totalScore"], video, total.Load(), videoCalls.Load(), usage)
		}
		page, err := s.ListItems(t.Context(), o, id, store.Filters{})
		if err != nil || len(page.Items) != 2 {
			t.Fatal("missing mixed results", err)
		}
		for _, item := range page.Items {
			// The shared preflight belongs to whichever item entered first.
			// Neither it nor sending the media in round two is a retry.
			wantRun := item.Attempts
			if wantCalls == 5 && item.ItemID == "Q10" {
				wantRun = 1
			}
			res := asMapValue(item.Result)
			if res["runRequests"] != float64(wantRun) || res["autoRetries"] != float64(0) {
				t.Errorf("unexpected mixed counts for %s: %v/%v, want %d/0", item.ItemID, res["runRequests"], res["autoRetries"], wantRun)
			}
		}
	}
	check(0, 4)
	retry := store.RetryRequest{ReportID: id, RetryID: strings.Repeat("b", 32), ItemIDs: []string{videoItemID}}
	if _, err := s.RetryReport(t.Context(), o, retry); err == nil {
		t.Fatal("completed wrong answer wrongly retryable")
	}
	retry.ItemIDs = []string{"Q10"}
	if _, err := s.RetryReport(t.Context(), o, retry); err != nil {
		t.Fatal(err)
	}
	if err := RunOne(t.Context(), s, o, id, c, cfg); err != nil {
		t.Fatal(err)
	}
	check(0, 5)
	judge := store.JudgeRequest{ReportID: id, ItemID: videoItemID, Verdict: "pass"}
	if _, err := s.JudgeItem(t.Context(), o, judge, RescoreSummary); err == nil {
		t.Fatal("video was manually editable")
	}
	judge.ItemID = "Q10"
	if _, err := s.JudgeItem(t.Context(), o, judge, RescoreSummary); err != nil {
		t.Fatal(err)
	}
	check(100, 5)
}

func TestAstraVideoLeavesWholeOrdinaryVerdictUnchanged(t *testing.T) {
	iq, _ := questions.Preset("Q2")
	tools, _ := questions.Preset("tools")
	defs := []questions.Generated{{Definition: iq}, {Definition: tools}}
	results := map[string]itemResult{
		iq.ID:    {Judgment: questions.Judgment{Status: "known", Earned: points(iq.MaxScore)}},
		tools.ID: {Judgment: questions.Judgment{Status: "known"}, Evidence: map[string]any{"pass": true}},
	}
	before := finishedScores(defs, results, astraModel, astraV15, true)
	v := asMap(before["verdict"])
	if before["astraVideo"] != nil || before["totalScore"] == nil || v["channel"] == nil || v["capability"] == nil {
		t.Fatal("missing ordinary score fixture")
	}
	defs = append(defs, questions.Generated{Definition: questions.Definition{ID: videoItemID, Kind: videoItemID}})
	for _, joint := range []string{"pass", "fail", "unknown"} {
		item := itemResult{Judgment: questions.Judgment{Status: "reference"}, Evidence: map[string]any{"read": "pass", "joint": joint}}
		if joint == "unknown" {
			item.Error = "缺少完整声音"
			item.Judgment.Status = "unknown"
		}
		results[videoItemID] = item
		after := finishedScores(defs, results, astraModel, astraV15, true)
		if !reflect.DeepEqual(after["verdict"], before["verdict"]) || after["totalScore"] != before["totalScore"] || asMap(after["astraVideo"])["joint"] != joint || after["complete"] != (joint != "unknown") {
			t.Errorf("video outcome %s changed ordinary scoring or report completion", joint)
		}
	}
}

func TestAstraVideoCancellationHidesResult(t *testing.T) {
	s, o, id, c := astraReport(t, "openai", false, videoItemID)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var calls int
	tr := fixtureTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		raw, _ := io.ReadAll(req.Body)
		cancel()
		return videoToolResponse(req, videoReference(raw), 1, true), nil
	})
	if err := RunOne(ctx, s, o, id, c, Config{DisableBankSync: true, Transport: tr}); err != nil {
		t.Fatal(err)
	}
	report, summary := readScoringReport(t, s, o, id)
	if calls != 1 || report.Status != "cancelled" || summary["astraVideo"] != nil || summary["totalScore"] != nil {
		t.Fatalf("cancelled with %d calls, status=%s, video=%v", calls, report.Status, summary["astraVideo"])
	}
}

func TestAstraVideoSharesAttemptAndStorageGuards(t *testing.T) {
	for _, failWrite := range []bool{false, true} {
		t.Run(fmt.Sprintf("failWrite=%t", failWrite), func(t *testing.T) {
			s, o, id, c := astraReport(t, "openai", false, videoItemID)
			if _, err := s.RuntimeDB().Exec(`UPDATE hub_reports SET snapshot_json=json_set(snapshot_json,'$.settings.maxAttempts',16)`); err != nil {
				t.Fatal(err)
			}
			if failWrite {
				if _, err := s.RuntimeDB().Exec(`CREATE TRIGGER block_video_attempt BEFORE UPDATE OF attempts ON hub_items WHEN NEW.attempts=2 BEGIN SELECT RAISE(ABORT,'video attempt storage failed'); END`); err != nil {
					t.Fatal(err)
				}
			}
			calls := 0
			tr := fixtureTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				if calls > 16 {
					t.Error("exceeded report budget")
					return videoFinalResponse(req, ""), nil
				}
				raw, _ := io.ReadAll(req.Body)
				return videoFixtureResponse(req, map[string]any{"type": "video_metadata_call", "execution": "client", "video_id": videoReference(raw), "call_id": fmt.Sprintf("meta_%d", calls)}), nil
			})
			err := RunOne(t.Context(), s, o, id, c, Config{DisableBankSync: true, Transport: tr})
			report, summary := readScoringReport(t, s, o, id)
			if failWrite {
				if err == nil || !strings.Contains(err.Error(), "video attempt storage failed") || calls != 1 || report.Status != "running" || summary["astraVideo"] != nil {
					t.Fatalf("storage failure triggered another request or false completion: calls=%d status=%s err=%v", calls, report.Status, err)
				}
				return
			}
			usage := asMap(asMap(summary["verdict"])["usage"])
			if err != nil || calls != 16 || report.Status != "partial" || usage["requests"] != float64(16) || asMap(summary["astraVideo"])["read"] != "unknown" {
				t.Fatalf("metadata retrieval exceeded shared budget or counted as reading: calls=%d status=%s usage=%v err=%v", calls, report.Status, usage, err)
			}
		})
	}
}

func TestAstraVideoClientGateStopsNextQuestionWithoutEcho(t *testing.T) {
	s, o, id, c := astraReport(t, "openai", false, questions.ModelKnowledge()[0].ID, videoItemID)
	if _, err := s.RuntimeDB().Exec(`UPDATE hub_reports SET snapshot_json=json_set(snapshot_json,'$.settings.concurrency',1)`); err != nil {
		t.Fatal(err)
	}
	calls := 0
	tr := fixtureTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		raw, _ := io.ReadAll(req.Body)
		if calls == 1 && strings.Contains(string(raw), `"hi"`) {
			return fixtureResponse(req, "OK"), nil
		}
		if calls != 2 || videoReference(raw) == "" {
			t.Error("unexpected request before or after client rejection")
		}
		return upstreamFixtureResponse(req, 403, "application/json", `{"error":{"message":"Please use the official Codex client; data:image/jpeg;base64,fixture-media"}}`), nil
	})
	if err := RunOne(t.Context(), s, o, id, c, Config{DisableBankSync: true, Transport: tr}); err != nil {
		t.Fatal(err)
	}
	items, err := s.ListItems(t.Context(), o, id, store.Filters{})
	if err != nil || calls != 2 || len(items.Items) != 2 {
		t.Fatalf("requests=%d items=%d err=%v", calls, len(items.Items), err)
	}
	for _, item := range items.Items {
		if item.Status != "error" || !strings.Contains(string(item.Result), "official Codex client") || strings.Contains(string(item.Result), "fixture-media") {
			t.Fatalf("client restriction lost or media persisted on %s", item.ItemID)
		}
	}
}
