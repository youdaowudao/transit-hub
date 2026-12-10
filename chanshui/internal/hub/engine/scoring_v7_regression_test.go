package engine

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kiss-kedaya/chanshui/internal/api"
	"github.com/kiss-kedaya/chanshui/internal/hub/store"
)

func scoringReport(t *testing.T, ids ...string) (*store.Store, store.Owner, store.Report, Credential) {
	t.Helper()
	s, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	owner := store.Owner{UserID: "scoring-user", WorkspaceID: "scoring-scope"}
	settings, err := s.Settings(t.Context(), owner)
	if err != nil {
		t.Fatal(err)
	}
	settings.Protocol, settings.Retries, settings.Concurrency = "chat", 0, 1
	if _, err = s.SaveSettings(t.Context(), owner, settings); err != nil {
		t.Fatal(err)
	}
	cred := Credential{BaseURL: "https://fixture.invalid", Protocol: "chat", Key: "isolated-key"}
	report, err := s.CreateReport(t.Context(), owner, store.CreateRequest{Conversation: boolOption(false),
		ReportID: strings.Repeat("b", 32), TargetID: "1", Model: "fixture", SelectedQuestionIDs: ids,
		Target: store.Target{BaseURL: cred.BaseURL, Protocol: cred.Protocol},
	})
	if err != nil {
		t.Fatal(err)
	}
	return s, owner, report, cred
}

// Explicitly identify historical cases whose original score-withholding rules
// must not be replaced by the current creation version.
func freezeScoringVersion(t *testing.T, s *store.Store, id, version string) {
	t.Helper()
	if _, err := s.RuntimeDB().ExecContext(t.Context(), `UPDATE hub_reports SET summary_json=json_set(summary_json,'$.verdict.scoring_version',?) WHERE report_id=?`, version, id); err != nil {
		t.Fatal(err)
	}
}

func readScoringReport(t *testing.T, s *store.Store, owner store.Owner, id string) (store.Report, map[string]any) {
	t.Helper()
	report, err := s.Report(t.Context(), owner, id)
	if err != nil {
		t.Fatal(err)
	}
	var summary map[string]any
	if err := json.Unmarshal(report.Summary.Summary, &summary); err != nil {
		t.Fatal(err)
	}
	return report, summary
}

func TestReportV7ConfirmedCacheZeroAndMissingEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, usage, reportStatus string
		known                     bool
	}{
		{"explicit-zero", `{"prompt_tokens":200,"completion_tokens":3,"prompt_tokens_details":{"cached_tokens":0,"cache_write_tokens":0}}`, "done", true},
		{"null-is-unknown", `{"prompt_tokens":200,"completion_tokens":3,"prompt_tokens_details":{"cached_tokens":null,"cache_write_tokens":0}}`, "partial", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, owner, report, cred := scoringReport(t, "cache")
			var calls atomic.Int32
			transport := fixtureTransport(func(req *http.Request) (*http.Response, error) {
				calls.Add(1)
				body := fmt.Sprintf(`{"choices":[{"message":{"content":"OK"},"finish_reason":"stop"}],"usage":%s}`, tc.usage)
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
			})
			id := report.Summary.ReportID
			freezeScoringVersion(t, s, id, api.HubScoringVersionV13)
			if err := RunOne(t.Context(), s, owner, id, cred, Config{DisableBankSync: true, Transport: transport}); err != nil {
				t.Fatal(err)
			}
			finished, summary := readScoringReport(t, s, owner, id)
			if calls.Load() != 6 || finished.Status != tc.reportStatus {
				t.Errorf("expected six calls and status %s, got %d and %s", tc.reportStatus, calls.Load(), finished.Status)
			}
			savedVerdict := asMap(summary["verdict"])
			for _, projection := range []map[string]any{asMap(summary["total"]), asMap(savedVerdict["total"]), summary} {
				found := false
				for _, row := range projection["parts"].([]any) {
					part := asMap(row)
					if part["key"] == "cache" {
						found = true
						if part["known"] != tc.known || part["coefficient"] != float64(100) {
							t.Errorf("cache score is inconsistent: %+v", part)
						}
					}
				}
				if !found {
					t.Error("cache part missing from a report projection")
				}
			}
			var score any
			if tc.known {
				score = float64(0)
			}
			if summary["totalScore"] != score || asMap(summary["total"])["score"] != score || asMap(savedVerdict["total"])["score"] != score {
				t.Errorf("expected all official totals to be %v, got %v, %v, %v", score, summary["totalScore"], asMap(summary["total"])["score"], asMap(savedVerdict["total"])["score"])
			}
		})
	}
}

func TestReportV7PublicCacheFieldsSurviveShortKey(t *testing.T) {
	for _, key := range []string{"cache", "known"} {
		t.Run(key, func(t *testing.T) {
			s, owner, report, cred := scoringReport(t, "cache")
			id := report.Summary.ReportID
			cred.Key = key
			transport := fixtureTransport(func(req *http.Request) (*http.Response, error) {
				const body = `{"choices":[{"message":{"content":"OK"},"finish_reason":"stop"}],"usage":{"prompt_tokens":200,"completion_tokens":3,"prompt_tokens_details":{"cached_tokens":0,"cache_write_tokens":0}}}`
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
			})
			if err := RunOne(t.Context(), s, owner, id, cred, Config{DisableBankSync: true, Transport: transport}); err != nil {
				t.Fatal(err)
			}
			_, summary := readScoringReport(t, s, owner, id)
			for _, projection := range []map[string]any{asMap(summary["total"]), asMap(asMap(summary["verdict"])["total"]), summary} {
				confirmed := false
				for _, row := range projection["parts"].([]any) {
					part := asMap(row)
					confirmed = confirmed || part["key"] == "cache" && part["known"] == true
				}
				if !confirmed {
					t.Error("a public cache part identifier was lost")
				}
			}
			page, err := s.ListItems(t.Context(), owner, id, store.Filters{})
			if err != nil || len(page.Items) != 1 {
				t.Fatal("unable to read saved cache item", err)
			}
			var saved itemResult
			if err = json.Unmarshal(page.Items[0].Result, &saved); err != nil || saved.Judgment.Status != "known" {
				t.Fatal("saved cache judgment lost its public status", saved.Judgment.Status, err)
			}
		})
	}
}

func TestReportV11GradesNewQ4AndQ5Locally(t *testing.T) {
	s, o, report, c := scoringReport(t, "Q4", "Q5")
	_, snap, err := s.LoadRun(t.Context(), o, report.ReportID)
	if err != nil {
		t.Fatal(err)
	}
	selfGrades := 0
	tr := fixtureTransport(func(req *http.Request) (*http.Response, error) {
		raw, _ := io.ReadAll(req.Body)
		if strings.Contains(string(raw), "评分开始") {
			selfGrades++
			return fixtureResponse(req, "0"), nil
		}
		var body struct {
			Messages []struct {
				Role    string `json:"role"`
				Content any    `json:"content"`
			} `json:"messages"`
		}
		_ = json.Unmarshal(raw, &body)
		for _, m := range body.Messages {
			for _, q := range snap.Questions {
				if m.Content == q.Prompt {
					return fixtureResponse(req, "最终答案: "+q.Expected), nil
				}
			}
		}
		return fixtureResponse(req, "OK"), nil
	})
	if err = RunOne(t.Context(), s, o, report.ReportID, c, Config{DisableBankSync: true, Transport: tr}); err != nil {
		t.Fatal(err)
	}
	_, summary := readScoringReport(t, s, o, report.ReportID)
	if selfGrades != 0 || summary["iqMax"] != float64(22) || summary["iqScore"] != float64(100) {
		t.Fatalf("new exact answers were not graded locally: self=%d summary=%v", selfGrades, summary)
	}
}

func TestReportV7CacheRetryKeepsOriginalIQAndLegacyVersion(t *testing.T) {
	for _, tc := range []struct {
		name, version string
		iqScore       float64
	}{
		{"v13", api.HubScoringVersionV13, 100},
		{"v14", api.HubScoringVersionV14, 100},
		{"v11", api.HubScoringVersion, 100},
		{"old", "2026-10-02-v6-total", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, owner, report, cred := scoringReport(t, "cache", "Q5")
			id := report.Summary.ReportID
			if tc.name == "old" {
				if err := s.BeginRun(t.Context(), owner, id); err != nil {
					t.Fatal(err)
				}
				old := map[string]any{"iqScore": 0, "totalScore": 0, "verdict": map[string]any{"scoring_version": tc.version}}
				if err := s.Finish(t.Context(), owner, id, "partial", old, nil); err != nil {
					t.Fatal(err)
				}
				_, before := readScoringReport(t, s, owner, id)
				if _, err := s.RetryReport(t.Context(), owner, store.RetryRequest{ReportID: id, RetryID: strings.Repeat("c", 32), ItemIDs: []string{"cache"}}); err == nil {
					t.Fatal("old report retry accepted")
				}
				_, after := readScoringReport(t, s, owner, id)
				left, _ := json.Marshal(before)
				right, _ := json.Marshal(after)
				if string(left) != string(right) {
					t.Fatal("old report changed")
				}
				return
			}
			freezeScoringVersion(t, s, id, tc.version)
			_, snapshot, _ := s.LoadRun(t.Context(), owner, id)
			expected := ""
			for _, q := range snapshot.Questions {
				if q.Definition.ID == "Q5" {
					expected = q.Expected
				}
			}

			var iqCalls, cacheCalls atomic.Int32
			read := "null"
			transport := fixtureTransport(func(req *http.Request) (*http.Response, error) {
				bodyRaw, _ := io.ReadAll(req.Body)
				if strings.Contains(string(bodyRaw), `"content":"hi"`) {
					return fixtureResponse(req, "OK"), nil
				}
				if strings.Contains(string(bodyRaw), "最终答案") {
					iqCalls.Add(1)
					return fixtureResponse(req, "最终答案: "+expected), nil
				}
				cacheCalls.Add(1)
				body := fmt.Sprintf(`{"choices":[{"message":{"content":"OK"},"finish_reason":"stop"}],"usage":{"prompt_tokens":200,"completion_tokens":3,"prompt_tokens_details":{"cached_tokens":%s,"cache_write_tokens":0}}}`, read)
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
			})
			run := func() (store.Report, map[string]any) {
				t.Helper()
				if err := RunOne(t.Context(), s, owner, id, cred, Config{DisableBankSync: true, Transport: transport}); err != nil {
					t.Fatal(err)
				}
				return readScoringReport(t, s, owner, id)
			}
			_, before := run()
			var expectedInitial any
			if tc.version == api.HubScoringVersionV14 {
				expectedInitial = float64(83) // IQ 24/29 weight; failed cache remains applicable.
			}
			if before["iqScore"] != tc.iqScore || before["totalScore"] != expectedInitial {
				t.Errorf("unexpected initial IQ=%v total=%v, calls iq=%d cache=%d", before["iqScore"], before["totalScore"], iqCalls.Load(), cacheCalls.Load())
			}
			if _, err := s.RetryReport(t.Context(), owner, store.RetryRequest{ReportID: id, RetryID: strings.Repeat("c", 32), ItemIDs: []string{"cache"}}); err != nil {
				t.Fatal(err)
			}
			queued, carry := readScoringReport(t, s, owner, id)
			if queued.Status != "queued" || asMap(carry["verdict"])["scoring_version"] != tc.version || carry["iqScore"] != tc.iqScore {
				t.Fatalf("cache retry changed original score or rule: %v", carry)
			}
			if asMap(asMap(carry["verdict"])["total"])["score"] != nil {
				t.Fatal("queued retry showed a formal total", carry)
			}
			read = "0"
			finished, after := run()
			if iqCalls.Load() != 1 || cacheCalls.Load() != 12 || asMap(after["verdict"])["scoring_version"] != tc.version || after["iqScore"] != tc.iqScore {
				t.Fatalf("cache-only retry modified the previous IQ: status=%s calls=%d/%d summary=%v", finished.Status, iqCalls.Load(), cacheCalls.Load(), after)
			}
			if finished.Status != "done" || after["totalScore"] == nil {
				t.Fatal("complete cache result did not restore the total", after)
			}
		})
	}
}

func TestReportV7KeepsRuleWhenCredentialOverlapsMarker(t *testing.T) {
	s, owner, report, cred := scoringReport(t, "Q2")
	cred.Key = "v14"
	id := report.Summary.ReportID
	checkVersion := func(stage string) {
		current, err := s.Report(t.Context(), owner, id)
		if err != nil {
			t.Errorf("%s: %v", stage, err)
			return
		}
		if version := asMap(asMap(current.Summary.Summary)["verdict"])["scoring_version"]; version != api.HubScoringVersionV14 {
			t.Errorf("%s scoring version changed: %v", stage, version)
		}
	}
	transport := fixtureTransport(func(req *http.Request) (*http.Response, error) {
		checkVersion("initial run")
		return fixtureResponse(req, "最终答案: 开车。"+cred.Key), nil
	})
	if err := RunOne(t.Context(), s, owner, id, cred, Config{DisableBankSync: true, Transport: transport, Notify: func(event string, _ map[string]any) {
		if event == "item-saved" {
			checkVersion("progress")
		}
	}}); err != nil {
		t.Fatal(err)
	}
	checkVersion("finished")
	items, err := s.ListItems(t.Context(), owner, id, store.Filters{Limit: 5})
	if err != nil || len(items.Items) != 1 {
		t.Fatalf("read saved answer: %v, %d items", err, len(items.Items))
	}
	answer, _ := asMap(asMap(items.Items[0].Result)["evidence"])["answer"].(string)
	if strings.Contains(answer, cred.Key) || !strings.Contains(answer, "[密钥已隐藏]") {
		t.Error("expected the returned credential text to be redacted in the saved answer")
	}
}
