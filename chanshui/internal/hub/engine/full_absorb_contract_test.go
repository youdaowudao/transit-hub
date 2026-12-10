package engine

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kiss-kedaya/chanshui/internal/api"
	"github.com/kiss-kedaya/chanshui/internal/hub/store"
)

func TestFullAbsorbBlacklistFinishesWithoutTransportOrFakeAnswers(t *testing.T) {
	for _, version := range api.HubScoringVersions() {
		t.Run(version, func(t *testing.T) { verifyBlacklistReport(t, version) })
	}
}

func verifyBlacklistReport(t *testing.T, version string) {
	t.Helper()
	s, o, id, credential := setup(t, []string{"Q2"}, "chat")
	credential.BaseURL = "https://sub.jaaak.cc"
	// Target is frozen at create time, so create the blacklist fixture separately.
	req := store.CreateRequest{ReportID: strings.Repeat("b", 32), TargetID: "1", Model: "gpt-6.2-sol",
		SelectedQuestionIDs: []string{"Q2"}, Target: store.Target{AccountID: "1", AccountName: "隔离名单账号", BaseURL: credential.BaseURL, Protocol: "chat"}}
	if _, err := s.CreateReport(t.Context(), o, req); err != nil {
		t.Fatal(err)
	}
	id = req.ReportID
	if version != api.HubScoringVersionV14 {
		if _, err := s.RuntimeDB().ExecContext(t.Context(), `UPDATE hub_reports SET summary_json=json_set(summary_json,'$.verdict.scoring_version',?) WHERE report_id=?`, version, id); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var calls atomic.Int32
	transport := fixtureTransport(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		cancel()
		return nil, context.Canceled
	})
	err := RunOne(ctx, s, o, id, credential, Config{DisableBankSync: true, Transport: transport})
	if err != nil {
		t.Errorf("名单命中应正常保存结束：%v", err)
	}
	if calls.Load() != 0 {
		t.Errorf("名单命中不得发送任何外部请求，实际%d", calls.Load())
	}
	r, err := s.Report(t.Context(), o, id)
	if err != nil {
		t.Fatal(err)
	}
	var summary map[string]any
	if err := json.Unmarshal(r.Summary.Summary, &summary); err != nil {
		t.Fatal(err)
	}
	if r.Status != "done" || summary["totalScore"] != float64(0) {
		t.Errorf("名单报告应结束并为0分，实际状态%s/分数%v", r.Status, summary["totalScore"])
	}
	verdict := asMap(summary["verdict"])
	const reason = "名单判零、未发检测请求。名单来自上游调查，并非本次模型实测。"
	if verdict["scoring_version"] != version || asMap(summary["total"])["reason"] != reason || asMap(verdict["total"])["reason"] != reason {
		t.Fatalf("名单报告应保留评分版本和固定原因：%v", summary)
	}
	items, err := s.ListItems(t.Context(), o, id, store.Filters{})
	if err != nil {
		t.Fatal(err)
	}
	if len(items.Items) != 1 {
		t.Fatalf("应保留原检测项，实际%d", len(items.Items))
	}
	item := items.Items[0]
	var result struct {
		Answer   string         `json:"answer"`
		Evidence map[string]any `json:"evidence"`
	}
	if err := json.Unmarshal(item.Result, &result); err != nil {
		t.Fatal(err)
	}
	if item.Status != "done" || item.Attempts != 0 || result.Answer != "" || result.Evidence["status"] != "blocked" {
		t.Errorf("必须保留0请求的blocked证据，不得伪造回答：%s/%d/%+v", item.Status, item.Attempts, result)
	}
}
