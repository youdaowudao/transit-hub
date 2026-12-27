package chanshui

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"transithub/backend/internal/modules/connection_health"
)

type selectableBatchTargets struct {
	*batchTargets
}

func (s *selectableBatchTargets) ListAuditCatalog(_ context.Context, _, workspace string) (connection_health.AuditCatalog, error) {
	return connection_health.AuditCatalog{WorkspaceID: workspace, Groups: []connection_health.AuditCatalogGroup{
		{ID: "group-a", Accounts: []connection_health.AuditCatalogAccount{
			{TargetID: "A", AccountName: "Account A"}, {TargetID: "B", AccountName: "Account B"}, {TargetID: "C", AccountName: "Account C"},
		}},
		{ID: "other-group", Accounts: []connection_health.AuditCatalogAccount{{TargetID: "D", AccountName: "Account D"}}},
	}}, nil
}

func TestBatchExplicitAccountsOnly(t *testing.T) {
	s, author, targets := fixture(t)
	selected := &selectableBatchTargets{&batchTargets{fakeTargets: targets, reads: make(chan string, 4)}}
	s.targets = selected
	author.fn = func(*http.Request) (*http.Response, error) {
		return fakeResponse(422, `{"error":"synthetic rejection"}`)
	}
	for _, ids := range [][]string{nil, {}, {"A", "A"}, {"A", "D"}, {"absent"}} {
		w := request(t, s, "POST", "/batches", map[string]any{"groupId": "group-a", "targetIds": ids, "model": "model-a"})
		if w.Code != 422 || len(selected.reads) != 0 || author.starts.Load() != 0 {
			t.Fatalf("invalid selection reached author: %d", w.Code)
		}
	}
	w := request(t, s, "POST", "/batches", map[string]any{"groupId": "group-a", "targetIds": []string{"C", "A"}, "model": "model-a", "preset": "deep", "concurrency": 64})
	var accepted Batch
	if err := json.Unmarshal(w.Body.Bytes(), &accepted); err != nil || w.Code != 202 {
		t.Fatalf("selected accounts not accepted: %d", w.Code)
	}
	if len(accepted.Items) != 2 || accepted.Items[0].TargetID != "A" || accepted.Items[1].TargetID != "C" || accepted.Concurrency != 64 {
		t.Fatalf("wrong selected items or options: %+v", accepted.Items)
	}
	s.workers.Wait()
	close(selected.reads)
	var read []string
	for item := range selected.reads {
		read = append(read, item)
	}
	if len(read) != 2 || read[0] != "user-a:workspace-a:A:group-a" || read[1] != "user-a:workspace-a:C:group-a" || author.starts.Load() != 2 {
		t.Fatalf("unselected account was read or submitted: %v", read)
	}
}

func TestInlineAskUsesSelectedAccountAndUnknownOutcome(t *testing.T) {
	s, author, targets := fixture(t)
	var calls int
	author.fn = func(r *http.Request) (*http.Response, error) {
		calls++
		var body map[string]any
		if r.URL.Path != "/api/ask" || json.NewDecoder(r.Body).Decode(&body) != nil || body["key"] != testKey ||
			body["base_url"] != "https://fixture.invalid" || body["protocol"] != "openai" || body["prompt"] != "fixture question" {
			t.Fatal("ask did not use original account and requested protocol")
		}
		if calls == 1 {
			return fakeResponse(200, `{"Answer":"fixture answer"}`)
		}
		return nil, errors.New("synthetic socket closed " + testKey)
	}
	input := map[string]any{
		"targetId": "account-a", "groupId": "group-a", "model": "gpt-6.2-sol", "protocol": "openai",
		"expectedContext": startInput().ExpectedContext, "prompt": "fixture question", "timeout": 120,
	}
	w := request(t, s, "POST", "/ask", input)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "fixture answer") {
		t.Fatalf("ask response: %d", w.Code)
	}
	w = request(t, s, "POST", "/ask", input)
	if w.Code != 502 || !strings.Contains(w.Body.String(), `"operationResult":"unknown"`) ||
		!strings.Contains(w.Body.String(), "产生费用") || strings.Contains(w.Body.String(), testKey) {
		t.Fatalf("uncertain ask outcome: %d", w.Code)
	}
	targets.address = "https://changed.invalid"
	w = request(t, s, "POST", "/ask", input)
	if w.Code != 409 || calls != 2 || author.starts.Load() != 0 || len(s.reports.(*fakeReports).items) != 0 {
		t.Fatalf("ask crossed account boundary or created report: %d", w.Code)
	}
}

func TestNativeDefaultPreservesNonNativeGroupProtocol(t *testing.T) {
	s, author, targets := fixture(t)
	targets.auth = "x_api_key"
	var protocol string
	author.fn = func(r *http.Request) (*http.Response, error) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		protocol, _ = body["protocol"].(string)
		if r.URL.Path == "/api/ask" {
			return fakeResponse(200, `{"Status":200,"Answer":"fixture"}`)
		}
		return fakeResponse(202, `{"report_id":"`+testReportID+`"}`)
	}
	for _, model := range []string{"qwen-plus", "vendor/custom-model"} {
		input := startInput()
		input.Model = model
		if w := request(t, s, "POST", "/detect", input); w.Code != 202 || protocol != "chat" {
			t.Fatalf("default protocol for %s: %d %s", model, w.Code, protocol)
		}
		if w := request(t, s, "POST", "/ask", AskInput{DetectInput: input, Prompt: "fixture question"}); w.Code != 200 || protocol != "chat" {
			t.Fatalf("default question protocol for %s: %d %s", model, w.Code, protocol)
		}
		input.Protocol = "auto"
		if w := request(t, s, "POST", "/detect", input); w.Code != 202 || protocol != "auto" {
			t.Fatalf("explicit auto for %s: %d %s", model, w.Code, protocol)
		}
	}
}

func TestTaggedModelProtocolAtHubEntrypoints(t *testing.T) {
	s, author, targets := fixture(t)
	targets.auth = "authorization_bearer"
	var sent struct {
		Model         string       `json:"model"`
		Protocol      string       `json:"protocol"`
		AnthropicAuth string       `json:"anthropic_auth"`
		Thinking      *AskThinking `json:"thinking"`
	}
	author.fn = func(r *http.Request) (*http.Response, error) {
		if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
			t.Fatal(err)
		}
		if r.URL.Path == "/api/ask" {
			return fakeResponse(200, `{"Status":200,"Answer":"fixture"}`)
		}
		return fakeResponse(202, `{"report_id":"`+testReportID+`"}`)
	}
	const gpt = "openai/[vip]gpt-6.3-astra"
	const claude = "anthropic/[vip]claude-sonnet-5-6"
	input := startInput()
	input.Model = claude
	w := request(t, s, "POST", "/ask", AskInput{DetectInput: input, Prompt: "fixture", Thinking: &AskThinking{Type: "disabled"}})
	if w.Code != 200 || sent.Model != claude || sent.Protocol != "anthropic" || sent.AnthropicAuth != "bearer" || sent.Thinking == nil || sent.Thinking.Type != "disabled" {
		t.Errorf("Claude ask: HTTP %d, model=%q, protocol=%q, thinking=%v", w.Code, sent.Model, sent.Protocol, sent.Thinking)
	}
	for _, tc := range []struct{ model, selected, want string }{
		{gpt, "", "openai"}, {claude, "", "anthropic"},
		{gpt, "chat", "chat"}, {gpt, "auto", "auto"},
		{"[flow]openai/[vip][fast]GPT-6.3-Astra", "", "openai"},
		{"vendor/[vip]custom-model", "", "chat"},
	} {
		input.Model, input.Protocol = tc.model, tc.selected
		w = request(t, s, "POST", "/detect", input)
		if w.Code != 202 || sent.Model != tc.model || sent.Protocol != tc.want {
			t.Errorf("detect %q: HTTP %d, model=%q, protocol=%q, want %q", tc.model, w.Code, sent.Model, sent.Protocol, tc.want)
		}
	}
	s.targets = &aiTargetFixture{fakeTargets: targets}
	if _, err := s.SubmitAI(t.Context(), testOwner, AIDetectionInput{AccountID: "637", GroupID: "group-a", Model: gpt}, nil); err != nil || sent.Model != gpt || sent.Protocol != "openai" {
		t.Errorf("AI: model=%q, protocol=%q, err=%v", sent.Model, sent.Protocol, err)
	}
	s.targets = &batchTargets{fakeTargets: targets, reads: make(chan string, 1)}
	batch := &Batch{owner: testOwner, GroupID: "group-a", Model: gpt, Preset: "deep"}
	if _, err := s.submitBatchItem(batch, "A"); err != nil || sent.Model != gpt || sent.Protocol != "openai" {
		t.Errorf("batch: model=%q, protocol=%q, err=%v", sent.Model, sent.Protocol, err)
	}
}
