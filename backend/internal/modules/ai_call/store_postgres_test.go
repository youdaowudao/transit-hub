package ai_call

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"transithub/backend/internal/config"
	"transithub/backend/internal/database/migrations"
	"transithub/backend/internal/modules/chanshui"
)

func TestAIQueuePersistencePostgres(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("explicit TEST_DATABASE_URL is required for isolated queue verification")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal("invalid test database configuration")
	}
	ctx := t.Context()
	admin, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("cannot connect to test database")
	}
	defer admin.Close()
	schema := pgx.Identifier{fmt.Sprintf("ai_call_test_%d", time.Now().UnixNano())}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal("create isolated test schema", err)
	}
	defer func() {
		if _, err := admin.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error("clean isolated test schema", err)
		}
	}()
	cfg = cfg.Copy()
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("cannot open isolated schema")
	}
	defer pool.Close()
	if err := migrations.Run(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `CREATE TABLE admin_accounts (id TEXT PRIMARY KEY,user_id TEXT NOT NULL,platform TEXT NOT NULL, display_name TEXT NOT NULL); INSERT INTO admin_accounts VALUES ('fixture-workspace','fixture-user','sub2api','fixture'),('other','other-user','sub2api','other')`); err != nil {
		t.Fatal(err)
	}
	r := repository{pool}
	if enabled, err := r.enabled(ctx, fixtureOwner); err != nil || enabled {
		t.Fatal(enabled, err)
	}
	if err := r.setEnabled(ctx, fixtureOwner, true, fixtureIP, directSource); err != nil {
		t.Fatal(err)
	}
	create := func(id, account string) task {
		return task{Owner: fixtureOwner, RequestID: id, AIDetectionInput: chanshui.AIDetectionInput{AccountID: account, GroupID: "61", Model: "model-a", Preset: "deep"}}
	}
	first := create("first", "637")
	if items, err := r.workspaces(ctx, sourceIPs{Direct: wrongIP}, ""); err != nil || len(items) != 0 {
		t.Fatal(items, err)
	}
	if items, err := r.workspaces(ctx, sourceIPs{Direct: fixtureIP}, ""); err != nil || len(items) != 1 || items[0].Owner != fixtureOwner {
		t.Fatal(items, err)
	}
	if _, err := r.enqueue(ctx, first, sourceIPs{Direct: wrongIP}); err != errDisabled {
		t.Fatal(err)
	}
	if err := r.setEnabled(ctx, fixtureOwner, true, fixtureIP, cloudflareSource); err != nil {
		t.Fatal(err)
	}
	if items, err := r.workspaces(ctx, sourceIPs{Direct: fixtureIP}, ""); err != nil || len(items) != 0 {
		t.Fatal(items, err)
	}
	if items, err := r.workspaces(ctx, sourceIPs{Cloudflare: fixtureIP}, ""); err != nil || len(items) != 1 {
		t.Fatal(items, err)
	}
	if _, err := r.enqueue(ctx, first, sourceIPs{Direct: fixtureIP}); err != errDisabled {
		t.Fatal(err)
	}
	if err := r.setEnabled(ctx, fixtureOwner, true, fixtureIP, directSource); err != nil {
		t.Fatal(err)
	}

	if got, err := r.enqueue(ctx, first, sourceIPs{Direct: fixtureIP}); err != nil || got.Status != "queued" {
		t.Fatal(got, err)
	}
	if got, err := r.enqueue(ctx, first, sourceIPs{Direct: fixtureIP}); err != nil || got.Status != "queued" {
		t.Fatal(got, err)
	}
	if _, err := r.enqueue(ctx, create("first", "638"), sourceIPs{Direct: fixtureIP}); err != errConflict {
		t.Fatal(err)
	}
	if _, err := r.enqueue(ctx, create("second", "638"), sourceIPs{Direct: fixtureIP}); err != nil {
		t.Fatal(err)
	}
	got, err := r.next(ctx)
	if err != nil || got.RequestID != "first" || got.Status != "submitting" {
		t.Fatal(got, err)
	}
	got.Status = "running"
	got.ReportID = "fixture-report"
	if err := r.update(ctx, got); err != nil {
		t.Fatal(err)
	}
	if again, err := r.next(ctx); err != nil || again.RequestID != "first" {
		t.Fatal(again, err)
	}
	got.Status = "partial"
	if err := r.update(ctx, got); err != nil {
		t.Fatal(err)
	}
	got, err = r.next(ctx)
	if err != nil || got.RequestID != "second" {
		t.Fatal(got, err)
	}
	if err := r.recover(ctx); err != nil {
		t.Fatal(err)
	}
	got, err = r.get(ctx, fixtureOwner, "second")
	if err != nil || got.Status != "unknown" || got.Problem == nil || got.Problem.Retryable {
		t.Fatal(got, err)
	}
	if _, err := r.enqueue(ctx, create("third", "639"), sourceIPs{Direct: fixtureIP}); err != nil {
		t.Fatal(err)
	}
	if err := r.setEnabled(ctx, fixtureOwner, false, fixtureIP, directSource); err != nil {
		t.Fatal(err)
	}
	if got, err := r.get(ctx, fixtureOwner, "third"); err != nil || got.Status != "failed" || got.Problem == nil {
		t.Fatal(got, err)
	}
	if _, err := r.next(ctx); err != pgx.ErrNoRows {
		t.Fatal(err)
	}
	if _, err := r.enqueue(ctx, create("fourth", "640"), sourceIPs{Direct: fixtureIP}); err != errDisabled {
		t.Fatal(err)
	}
	if _, err := r.get(ctx, chanshui.Owner{UserID: "other-user", WorkspaceID: "other"}, "first"); err != pgx.ErrNoRows {
		t.Fatal(err)
	}

	// Historical reports created by the normal Hub UI use the same association table.
	now := time.Now().UTC()
	for _, row := range []struct {
		id, user, workspace string
		created             time.Time
	}{{"inside", fixtureOwner.UserID, fixtureOwner.WorkspaceID, now.Add(-2 * time.Hour)}, {"before", fixtureOwner.UserID, fixtureOwner.WorkspaceID, now.Add(-10 * time.Hour)}, {"foreign", fixtureOwner.UserID, "other", now.Add(-2 * time.Hour)}, {"expired", fixtureOwner.UserID, fixtureOwner.WorkspaceID, now.Add(-31 * 24 * time.Hour)}} {
		if _, err := pool.Exec(ctx, `INSERT INTO chanshui_tasks(report_id,user_id,workspace_id,target_id,account_id,account_name,group_id,model,base_url,protocol,created_at) VALUES ($1,$2,$3,'fixture-target','637','fixture-account','61','fixture-model','https://example.invalid','openai',$4)`, row.id, row.user, row.workspace, row.created); err != nil {
			t.Fatal(err)
		}
	}
	detector := chanshui.NewService(config.Config{ChanshuiEnabled: true}, nil, nil)
	detector.SetReportDB(pool)
	reports, err := detector.AIHistory(ctx, fixtureOwner, now.Add(-3*time.Hour), now)
	if err != nil || len(reports) != 1 || reports[0].ReportID != "inside" {
		t.Fatal(reports, err)
	}
}
