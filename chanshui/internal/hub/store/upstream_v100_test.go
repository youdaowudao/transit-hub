package store

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/kiss-kedaya/chanshui/internal/api"
)

func TestUpstream100UsageRepairSeparatesReportTypes(t *testing.T) {
	for _, version := range []string{"older", "", "2023b9ea39b9b10f965d32f236d8a8d461164956", "360b505a4f4e35473288371e04592206db391d22", "5322846049ec9c41f93c42f069223a2b73a85281", "e24ff8b01c1aa16863575766c8fceb5e36c8406e"} {
		t.Run(version, func(t *testing.T) {
			s := memoryStore(t)
			ctx := t.Context()
			id := strings.Repeat("a", 32)
			if _, err := s.CreateReport(ctx, testOwner, CreateRequest{ReportID: id, TargetID: "fixture", Model: "fixture", SingleAsk: &api.SingleAskInput{Prompt: "fixture"}}); err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(map[string]any{"singleAsk": true, "upstreamVersion": version, "verdict": map[string]any{"scoring_version": api.HubScoringVersion}})
			if _, err := s.db.ExecContext(ctx, "UPDATE hub_reports SET summary_json=?, snapshot_json=json_set(snapshot_json,'$.upstreamVersion', ?) WHERE report_id=?", string(raw), version, id); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.ExecContext(ctx, "UPDATE hub_items SET attempts=2 WHERE report_id=?", id); err != nil {
				t.Fatal(err)
			}
			assertUsage := func(raw []byte) {
				t.Helper()
				var summary map[string]json.RawMessage
				if err := json.Unmarshal(raw, &summary); err != nil {
					t.Fatal(err)
				}
				if version == "" || version == "older" {
					if _, ok := summary["usage"]; ok {
						t.Fatalf("unsupported single ask gained usage despite version: %s", raw)
					}
				} else {
					var usage struct{ Requests int }
					if err := json.Unmarshal(summary["usage"], &usage); err != nil || usage.Requests != 2 {
						t.Fatalf("accepted single ask did not repair usage: %s, %v", raw, err)
					}
				}
			}
			report, err := s.Report(ctx, testOwner, id)
			if err != nil {
				t.Fatal(err)
			}
			assertUsage(report.Summary.Summary)
			if err := s.Recover(ctx); err != nil {
				t.Fatal(err)
			}
			var persisted string
			if err := s.db.QueryRowContext(ctx, "SELECT summary_json FROM hub_reports WHERE report_id=?", id).Scan(&persisted); err != nil {
				t.Fatal(err)
			}
			assertUsage([]byte(persisted))
		})
	}
}
