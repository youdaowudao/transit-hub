package chanshui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"transithub/backend/internal/modules/connection_health"
)

type fakeReports struct {
	mu      sync.Mutex
	items   []Report
	saveErr error
}

func (f *fakeReports) save(_ context.Context, r Report) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.saveErr != nil {
		return f.saveErr
	}
	f.items = append([]Report{r}, f.items...)
	return nil
}
func (f *fakeReports) list(_ context.Context, user string) ([]Report, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []Report{}
	for _, r := range f.items {
		if r.Owner.UserID == user {
			out = append(out, r)
		}
	}
	return out, nil
}
func (f *fakeReports) get(_ context.Context, user, id string) (Report, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.items {
		if r.Owner.UserID == user && id == r.ReportID {
			return r, nil
		}
	}
	return Report{}, pgx.ErrNoRows
}

func TestTransitHubRefusesChangedAccountBeforeAuthor(t *testing.T) {
	s, f, targets := fixture(t)
	targets.address = "https://changed.invalid"
	w := request(t, s, "POST", "/detect", startInput())
	if w.Code != 409 || f.starts.Load() != 0 || f.availableCalls.Load() != 0 {
		t.Fatal("changed account reached the author")
	}
}

func TestTransitHubAcceptedButMissingMyReport(t *testing.T) {
	s, f, _ := fixture(t)
	s.reports = &fakeReports{saveErr: errors.New("synthetic insert error")}
	f.fn = func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("X-Visitor-ID") != hubVisitorID {
			t.Fatal("missing Hub visitor")
		}
		return fakeResponse(202, `{"report_id":"`+testReportID+`","control_token":"must-not-appear"}`)
	}
	w := request(t, s, "POST", "/detect", startInput())
	if w.Code != 202 || f.starts.Load() != 1 || !strings.Contains(w.Body.String(), `"reportId":"`+testReportID+`"`) || !strings.Contains(w.Body.String(), `"saved":false`) || !strings.Contains(w.Body.String(), "请不要重复提交") || strings.Contains(w.Body.String(), "must-not-appear") {
		t.Fatalf("lost accepted ID or leaked token: %d", w.Code)
	}
	w = request(t, s, "GET", "/reports", nil)
	if w.Code != 200 || strings.Contains(w.Body.String(), testReportID) {
		t.Fatal("unsaved report appeared in my reports")
	}
}

func TestTransitHubRetryChecksUserAndOriginalAccount(t *testing.T) {
	s, f, targets := fixture(t)
	stored := Report{ReportID: testReportID, Owner: Owner{"someone-else", testOwner.WorkspaceID}, TargetID: "account-a", AccountID: "a", GroupID: "group-a", BaseURL: "https://fixture.invalid", Protocol: "chat"}
	repo := s.reports.(*fakeReports)
	repo.items = []Report{stored}
	path := "/reports/" + testReportID + "/retry"
	if w := request(t, s, "POST", path, nil); w.Code != 404 || f.availableCalls.Load() != 0 {
		t.Fatalf("another user's retry: %d", w.Code)
	}
	repo.items[0].Owner = testOwner
	targets.address = "https://changed.invalid"
	if w := request(t, s, "POST", path, nil); w.Code != 409 || f.availableCalls.Load() != 0 || !strings.Contains(w.Body.String(), retryContextMessage) {
		t.Fatalf("changed account retry: %d", w.Code)
	}
	targets.address = ""
	f.fn = func(r *http.Request) (*http.Response, error) {
		var body map[string]string
		if r.URL.Path != "/api/detect/"+testReportID+"/retry" || r.Header.Get("X-Visitor-ID") != hubVisitorID || json.NewDecoder(r.Body).Decode(&body) != nil || body["key"] != testKey || len(body) != 2 {
			t.Fatal("retry must send original account key, not override the report")
		}
		return fakeResponse(202, `{"task_id":"`+testReportID+`"}`)
	}
	if w := request(t, s, "POST", path, nil); w.Code != 202 || strings.Contains(w.Body.String(), testKey) {
		t.Fatalf("retry: %d", w.Code)
	}
}

type batchTargets struct {
	*fakeTargets
	reads chan string
}

func (f *batchTargets) ResolveAuditContextInWorkspace(ctx context.Context, user, workspace, target, group string, cred bool) (connection_health.AuditContext, error) {
	f.reads <- user + ":" + workspace + ":" + target + ":" + group
	out, err := f.fakeTargets.ResolveAuditContext(ctx, user, target, group, cred)
	out.TargetID, out.AccountName, out.AccountID = target, target, target
	return out, err
}

func TestTransitHubBatchOnlyAdvancesOnTerminalOrRejection(t *testing.T) {
	for _, mode := range []string{"partial", "rejected", "unknown", "stopped"} {
		t.Run(mode, func(t *testing.T) {
			s, f, targets := fixture(t)
			batchTargets := &batchTargets{fakeTargets: targets, reads: make(chan string, 2)}
			s.targets = batchTargets
			batch := &Batch{ID: "test-batch", owner: testOwner, GroupID: "group-a", Model: "model-a", Preset: "fast", Items: []BatchItem{{TargetID: "A", State: "waiting"}, {TargetID: "B", State: "waiting"}}}
			s.batches[batch.ID] = batch
			var reads int
			f.fn = func(r *http.Request) (*http.Response, error) {
				switch {
				case r.URL.Path == "/api/detect":
					i := f.starts.Load()
					if i == 1 && mode == "rejected" {
						return fakeResponse(429, `{"error":"当前来源检测任务过多"}`)
					}
					if i == 1 && mode == "unknown" {
						return nil, errors.New("author wire lost")
					}
					if i == 2 && (mode == "partial" || mode == "stopped") && reads != 2 {
						t.Error("next account submitted before first ended")
					}
					return fakeResponse(202, fmt.Sprintf(`{"report_id":"%032x"}`, i))
				case strings.HasPrefix(r.URL.Path, "/api/detect/"):
					if f.starts.Load() == 1 {
						reads++
						if reads == 1 {
							return fakeResponse(503, `{"error":"临时读取失败"}`)
						}
						if mode == "stopped" {
							if _, err := s.batchByOwner(testOwner.UserID, batch.ID, true); err != nil {
								t.Error(err)
							}
						}
					}
					return fakeResponse(200, `{"status":"partial"}`)
				default:
					return nil, fmt.Errorf("unexpected call %s", r.URL.Path)
				}
			}
			if _, err := s.batchByOwner("other", batch.ID, true); asProblem(err).Status != 404 {
				t.Fatal("other user can stop batch")
			}
			// Change the current workspace. The worker must not consult it.
			s.workspace = nil
			s.runBatch(batch, time.Millisecond)
			out, _ := s.batchByOwner(testOwner.UserID, batch.ID, false)
			wantCalls := int32(2)
			if mode == "stopped" {
				wantCalls = 1
			}
			if !out.Done || f.starts.Load() != wantCalls {
				t.Fatalf("mode %s: completed=%v submissions=%d", mode, out.Done, f.starts.Load())
			}
			for i, item := range out.Items {
				want := "ended"
				if (i == 0 && (mode == "rejected" || mode == "unknown")) || (i == 1 && mode == "stopped") {
					want = "not_submitted"
				}
				if item.State != want {
					t.Fatalf("account %d state = %s, want %s", i, item.State, want)
				}
			}
			close(batchTargets.reads)
			resolved := []string{}
			for read := range batchTargets.reads {
				resolved = append(resolved, read)
			}
			if len(resolved) != int(wantCalls) || resolved[0] != "user-a:workspace-a:A:group-a" || (wantCalls == 2 && resolved[1] != "user-a:workspace-a:B:group-a") {
				t.Fatalf("wrong captured account scope: %v", resolved)
			}
		})
	}
}

func TestNativeDetectionDefaultsAndOriginalReportRetry(t *testing.T) {
	s, author, targets := fixture(t)
	targets.auth = "x_api_key"
	var payload map[string]any
	author.fn = func(r *http.Request) (*http.Response, error) {
		payload = nil
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		return fakeResponse(202, `{"report_id":"`+testReportID+`"}`)
	}
	input := startInput()
	input.Model = "[flow]openai/gpt-6.2-sol"
	if w := request(t, s, "POST", "/detect", input); w.Code != 202 || payload["protocol"] != "openai" || payload["preset"] != "deep" {
		t.Fatalf("default GPT detection: HTTP %d, protocol=%v preset=%v", w.Code, payload["protocol"], payload["preset"])
	}
	if w := request(t, s, "POST", "/reports/"+testReportID+"/retry", nil); w.Code != 202 {
		t.Fatalf("native report retry rejected: %d", w.Code)
	}
	if payload["protocol"] != nil {
		t.Fatal("retry changed original author protocol")
	}
	input.Model = "claude-sonnet-5-5"
	if w := request(t, s, "POST", "/detect", input); w.Code != 202 || payload["protocol"] != "anthropic" {
		t.Fatalf("default Claude detection: HTTP %d, protocol=%v", w.Code, payload["protocol"])
	}
}

func TestAdaptiveUnknownModelRequiresMessagesAuthentication(t *testing.T) {
	s, author, targets := fixture(t)
	targets.auth = ""
	input := startInput()
	input.Model = "vendor/my-custom-model"
	input.Protocol = "auto"
	if w := request(t, s, "POST", "/detect", input); w.Code != 422 || author.starts.Load() != 0 {
		t.Fatalf("adaptive Messages accepted without configured authentication: %d", w.Code)
	}
	s.reports.(*fakeReports).items = []Report{{ReportID: testReportID, Owner: testOwner, TargetID: "account-a", AccountID: "a", GroupID: "group-a", Model: input.Model, BaseURL: "https://fixture.invalid", Protocol: "auto", ContextProtocol: "chat"}}
	if w := request(t, s, "POST", "/reports/"+testReportID+"/retry", nil); w.Code != 422 || author.starts.Load() != 0 {
		t.Fatalf("adaptive Messages retry bypassed auth check: %d", w.Code)
	}
	input.Model = "deepseek-v4-1"
	author.fn = func(r *http.Request) (*http.Response, error) {
		return fakeResponse(202, `{"report_id":"`+testReportID+`"}`)
	}
	if w := request(t, s, "POST", "/detect", input); w.Code != 202 {
		t.Fatalf("adaptive Chat unexpectedly rejected: %d", w.Code)
	}
}

type modelHistoryFixture struct{ *fakeReports }

func (f modelHistoryFixture) listWorkspace(ctx context.Context, owner Owner, _, _ time.Time) ([]Report, error) {
	return f.list(ctx, owner.UserID)
}

func TestModelFieldGuard(t *testing.T) {
	s, author, targets := fixture(t)
	input := startInput()
	input.Model = "sk-" + strings.Repeat("fixture.", 4)
	for path, body := range map[string]any{
		"/detect":  input,
		"/ask":     AskInput{DetectInput: input, Prompt: "fixture"},
		"/batches": BatchInput{GroupID: input.GroupID, TargetIDs: []string{input.TargetID}, Model: input.Model},
	} {
		w := request(t, s, "POST", path, body)
		if w.Code != 422 || !strings.Contains(w.Body.String(), "误填") || strings.Contains(w.Body.String(), input.Model) {
			t.Errorf("%s: invalid model should be rejected without echo, got HTTP %d", path, w.Code)
		}
	}
	ai := AIDetectionInput{AccountID: "637", GroupID: "group-a", Model: "Authorization: fixture"}
	if err := ai.Normalize(); err == nil || strings.Contains(err.Error(), ai.Model) {
		t.Error("AI accepted or echoed an authorization header in the model")
	}
	if targets.calls.Load() != 0 || author.starts.Load() != 0 || author.availableCalls.Load() != 0 {
		t.Error("unexpected account or author access")
	}
	valid := "openai/[vip]gpt-6.2-astra[1m]"
	s.reports = modelHistoryFixture{&fakeReports{items: []Report{
		{Owner: testOwner, ReportID: testReportID, Model: input.Model},
		{Owner: testOwner, ReportID: strings.Repeat("b", 32), Model: valid},
	}}}
	if w := request(t, s, "POST", "/reports/"+testReportID+"/retry", nil); w.Code != 422 || targets.calls.Load() != 0 {
		t.Error("retry should require a corrected model before account resolution")
	}
	w := request(t, s, "GET", "/reports", nil)
	if w.Code != 200 || strings.Contains(w.Body.String(), input.Model) || !strings.Contains(w.Body.String(), "[redacted-api-key]") || !strings.Contains(w.Body.String(), valid) {
		t.Error("report history should conceal the synthetic field and preserve a routed model")
	}
	items, err := s.AIHistory(t.Context(), testOwner, time.Time{}, time.Now())
	if err != nil || len(items) != 2 || items[0].Model != "[redacted-api-key]" || items[1].Model != valid {
		t.Error("workspace history has incorrect model projection")
	}
}
