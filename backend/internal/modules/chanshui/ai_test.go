package chanshui

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"transithub/backend/internal/modules/connection_health"
)

func TestAIDetectorUsesExistingWorkspaceCredentialAndReport(t *testing.T) {
	service, author, targets := fixture(t)
	author.fn = func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPost {
			var body map[string]string
			if json.NewDecoder(r.Body).Decode(&body) != nil || body["key"] != testKey || body["preset"] != "deep" || body["model"] != "gpt-6.2-sol" {
				t.Error("original server-side credential and model parameters were not used")
			}
			return fakeResponse(202, `{"report_id":"`+testReportID+`","control_token":"not-for-client"}`)
		}
		if r.URL.Path == "/api/reports/"+testReportID+"/vision.png" {
			res, err := fakeResponse(200, "fixture PNG")
			res.Header.Set("Content-Type", "image/png")
			return res, err
		}
		if r.URL.Path != "/api/detect/"+testReportID {
			t.Error("unexpected report path")
		}
		return fakeResponse(200, `{"status":"running","verdict":{"iq":{"answers":[1,2]},"cache":{"samples":[1,2]}}}`)
	}
	service.targets = &aiTargetFixture{fakeTargets: targets}
	receipt, err := service.SubmitAI(t.Context(), testOwner, AIDetectionInput{AccountID: "637", GroupID: "group-a", Model: "gpt-6.2-sol", Preset: "deep"}, func() bool { return true })
	if err != nil || receipt.ReportID != testReportID || strings.Contains(receipt.Message, testKey) {
		t.Fatal(receipt, err)
	}
	report, err := service.AIHistoryReport(t.Context(), testOwner, testReportID)
	if err != nil || !strings.Contains(string(report), `"answers":[1,2]`) || strings.Contains(string(report), testKey) {
		t.Fatal(string(report), err)
	}
	if _, err := service.AIHistoryReport(t.Context(), Owner{UserID: testOwner.UserID, WorkspaceID: "other"}, testReportID); err == nil {
		t.Fatal("cross-workspace report exposed")
	}
	image, err := service.AIHistoryImage(t.Context(), testOwner, testReportID)
	if err != nil || string(image) != "fixture PNG" {
		t.Fatal(string(image), err)
	}
	if _, err := service.AIHistoryImage(t.Context(), Owner{UserID: testOwner.UserID, WorkspaceID: "other"}, testReportID); err == nil {
		t.Fatal("cross-workspace image exposed")
	}
}

type aiTargetFixture struct{ *fakeTargets }

func (f *aiTargetFixture) ResolveAuditContextInWorkspace(ctx context.Context, user, workspace, target, group string, cred bool) (out connection_health.AuditContext, err error) {
	out, err = f.ResolveAuditContext(ctx, user, target, group, cred)
	out.TargetID = target
	out.AccountID = "637"
	return
}
