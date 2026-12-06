package chanshui

import (
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"transithub/backend/internal/shared/authctx"
)

func TestAbsorbAuditStatsUsesAuthenticatedOwnerAndNeverStartsModel(t *testing.T) {
	s, f, targets := fixture(t)
	queries := 0
	f.fn = func(e Envelope) (any, error) {
		if e.Operation != "audit-stats" || e.Owner != (Owner{"user-a", "workspace-a"}) {
			t.Fatalf("wrong query: %+v", e)
		}
		queries++
		return map[string]any{"today": 2, "total": 3}, nil
	}
	for _, workspace := range []string{"workspace-a", "foreign-workspace"} {
		r := httptest.NewRequest("GET", "/api/chanshui/stats", nil)
		r.Header.Set(WorkspaceHeader, workspace)
		r = r.WithContext(authctx.WithUserID(r.Context(), "user-a"))
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if workspace == "workspace-a" {
			var envelope struct {
				PayloadBase64 string `json:"payloadBase64"`
				Complete      bool   `json:"complete"`
			}
			_ = json.Unmarshal(w.Body.Bytes(), &envelope)
			payload, _ := base64.StdEncoding.DecodeString(envelope.PayloadBase64)
			if w.Code != 200 || !envelope.Complete || !strings.Contains(string(payload), `"today":2`) {
				t.Fatal(w.Code, w.Body.String())
			}
		} else if w.Code != 409 {
			t.Fatal("cross workspace stats accepted", w.Code)
		}
	}
	if queries != 1 || f.starts.Load() != 0 || targets.calls.Load() != 0 {
		t.Fatal("stats resolved credentials or started model", queries, f.starts.Load(), targets.calls.Load())
	}
}
func TestAbsorbConversationNormalizationAndImmutableQueueCopy(t *testing.T) {
	value := false
	input := StartInput{Conversation: &value}
	copied := copyStartInput(input)
	value = true
	if copied.Conversation == nil || *copied.Conversation {
		t.Fatal("queue retained caller-owned conversation pointer")
	}
	batch := BatchInput{BatchID: strings.Repeat("a", 32), SettingsRevision: 1, SelectedSectionIDs: []string{"iq"}, Tasks: []BatchTaskInput{{ReportID: strings.Repeat("b", 32), TargetID: "a", GroupID: "g", Model: "fixture"}}}
	normalized, err := normalizeBatchInput(batch)
	if err != nil {
		t.Fatal(err)
	}
	if normalized.Conversation == nil || !*normalized.Conversation || normalized.Tasks[0].start(normalized).Conversation == nil {
		t.Fatal("batch default conversation was not frozen")
	}
	normalized.Conversation = &value
	again, err := normalizeBatchInput(normalized)
	if err != nil {
		t.Fatal(err)
	}
	value = false
	if !*again.Conversation {
		t.Fatal("batch retained caller-owned conversation pointer")
	}
}

func TestReviewLegacyHTTPReplayOmitsUnspecifiedConversationAndStaysReadOnly(t *testing.T) {
	s, executor, targets := fixture(t)
	reportID, singleID, batchID := strings.Repeat("a", 32), strings.Repeat("b", 32), strings.Repeat("c", 32)
	currentSingleID := strings.Repeat("d", 32)
	operations := []string{}
	executor.fn = func(e Envelope) (any, error) {
		operations = append(operations, e.Operation)
		if e.Owner != (Owner{"user-a", "workspace-a"}) {
			t.Fatalf("unexpected owner: %+v", e.Owner)
		}
		args := e.Args.(map[string]any)
		switch e.Operation {
		case "read-report":
			req := args["request"].(StartInput)
			if req.ReportID == currentSingleID {
				if req.Conversation == nil || !*req.Conversation || !strings.Contains(string(req.SingleAsk), "fixture question") {
					t.Fatal("the original explicit single ask did not reach the read-only comparison")
				}
			} else if req.Conversation != nil {
				return nil, problem(409, "create", "changed original request")
			}
			if req.ReportID == singleID && !strings.Contains(string(req.SingleAsk), "fixture question") {
				t.Fatal("original single ask missing")
			}
			return map[string]any{"reportId": req.ReportID, "status": "done"}, nil
		case "read-batch":
			req := args["request"].(BatchInput)
			if req.Conversation != nil {
				return nil, problem(409, "create-batch", "changed original request")
			}
			return map[string]any{"batchId": batchID, "reportIds": []string{reportID}, "settingsRevision": 1,
				"memoryLimitMiB": 128, "totalTimeoutSeconds": 60, "firstFinishedAtMs": 1,
				"memberStates": []map[string]string{{"reportId": reportID, "status": "done"}}}, nil
		default:
			t.Fatalf("mutating operation in replay: %s", e.Operation)
			return nil, nil
		}
	}

	start := StartInput{ReportID: reportID, TargetID: "a", GroupID: "g", Model: "fixture", SelectedSectionIDs: []string{"iq"}}
	single := start
	single.ReportID = singleID
	single.SingleAsk = json.RawMessage(`{"prompt":"fixture question"}`)
	batch := BatchInput{BatchID: batchID, SettingsRevision: 1, SelectedSectionIDs: []string{"iq"},
		Tasks: []BatchTaskInput{{ReportID: reportID, TargetID: "a", GroupID: "g", Model: "fixture"}}}
	post := func(path, space string, payload any, want int) {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("POST", "/api/chanshui/"+path, strings.NewReader(string(raw)))
		req.Header.Set(WorkspaceHeader, space)
		req = req.WithContext(authctx.WithUserID(req.Context(), "user-a"))
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("POST %s: status=%d body=%s", path, w.Code, w.Body.String())
		}
	}
	post("reports", "workspace-a", start, 202)
	post("reports", "workspace-a", single, 202)
	currentSingle := single
	currentSingle.ReportID = currentSingleID
	explicit := true
	currentSingle.Conversation = &explicit
	post("reports", "workspace-a", currentSingle, 202)
	single.Conversation = &explicit
	post("reports", "workspace-a", single, 409)
	post("batches", "workspace-a", batch, 202)
	post("reports", "foreign-workspace", start, 409)
	value := false
	batch.Conversation = &value
	post("batches", "workspace-a", batch, 409)
	if strings.Join(operations, ",") != "read-report,read-report,read-report,read-report,read-batch,read-batch" || targets.calls.Load() != 0 || executor.starts.Load() != 0 {
		t.Fatalf("replay read unexpected data or ran a report: %v", operations)
	}
}
