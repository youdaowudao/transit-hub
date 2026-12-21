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
	// Reapply the upgrade to a row from the first Caddy release inside the
	// isolated schema, then verify both the upgraded permission and new rows.
	if _, err := pool.Exec(ctx, `INSERT INTO ai_call_permissions(user_id,workspace_id,caddy_read_enabled) VALUES ('other-user','other',false); DELETE FROM schema_migrations WHERE version='000059_ai_caddy_defaults'`); err != nil {
		t.Fatal(err)
	}
	if err := migrations.Run(ctx, pool); err != nil {
		t.Fatal(err)
	}
	var upgraded bool
	if err := pool.QueryRow(ctx, `SELECT caddy_read_enabled FROM ai_call_permissions WHERE workspace_id='other'`).Scan(&upgraded); err != nil || !upgraded {
		t.Fatal("existing Caddy permission not enabled on upgrade", err)
	}
	if _, err := pool.Exec(ctx, `CREATE TABLE admin_accounts (id TEXT PRIMARY KEY,user_id TEXT NOT NULL,platform TEXT NOT NULL, display_name TEXT NOT NULL,base_url TEXT NOT NULL); INSERT INTO admin_accounts VALUES ('fixture-workspace','fixture-user','sub2api','fixture','https://fixture.example.test'),('other','other-user','sub2api','other','http://127.0.0.1:8080')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO users(id,email) VALUES ('fixture-user','fixture@example.test')`); err != nil {
		t.Fatal(err)
	}
	r := repository{pool}
	otherOwner := chanshui.Owner{UserID: "other-user", WorkspaceID: "other"}
	otherConfig := `{"accessFile":"/var/log/caddy/other.log","hosts":["other.example.test"],"runtime":false}`
	if err := r.updatePermissions(ctx, otherOwner, nil, nil, "", directSource, readPermissionUpdate{CaddyConfig: &otherConfig}); err != nil {
		t.Fatal("default-on source should be configurable before IP authorization", err)
	}
	if list, err := r.caddyWorkspaces(ctx, sourceIPs{Direct: fixtureIP}, "other"); err != nil || len(list) != 0 {
		t.Fatal("default-on Caddy has no access without a configured IP", err)
	}
	if enabled, err := r.enabled(ctx, fixtureOwner); err != nil || enabled {
		t.Fatal(enabled, err)
	}
	if current, err := r.settings(ctx, fixtureOwner); err != nil || current.UpstreamReadEnabled || current.Enabled || !current.CaddyReadEnabled || !current.CaddyLocalAllowed {
		t.Fatal("new Caddy permission must default on independently")
	}
	readEnabled := true
	if err := r.updatePermissions(ctx, fixtureOwner, nil, &readEnabled, fixtureIP, directSource); err != nil {
		t.Fatal(err)
	}
	if items, err := r.workspaces(ctx, sourceIPs{Direct: fixtureIP}, "", true); err != nil || len(items) != 1 {
		t.Fatal("independent read permission", err)
	}
	if items, err := r.workspaces(ctx, sourceIPs{Direct: fixtureIP}, ""); err != nil || len(items) != 0 {
		t.Fatal("read permission enabled detection", err)
	}

	mainOn, mainOff := true, false
	const origin = "https://fixture.example.test"
	if current, err := r.settings(ctx, fixtureOwner); err != nil || current.MainReadEnabled || current.MainReadDetailsEnabled {
		t.Fatal("main permission must default off", err)
	}
	if err := r.updatePermissions(ctx, fixtureOwner, nil, nil, fixtureIP, directSource, readPermissionUpdate{Details: &mainOn, Origin: origin}); err != errInvalidMainDetails {
		t.Fatal("details require main grant", err)
	}
	if err := r.updatePermissions(ctx, fixtureOwner, nil, nil, fixtureIP, directSource, readPermissionUpdate{Enabled: &mainOn, Details: &mainOn, Origin: origin}); err != nil {
		t.Fatal(err)
	}
	if list, err := r.mainWorkspaces(ctx, sourceIPs{Direct: fixtureIP}, ""); err != nil || len(list) != 1 || list[0].MainDetailsOrigin != origin {
		t.Fatal("main details grant", err)
	}
	if err := r.updatePermissions(ctx, fixtureOwner, nil, nil, fixtureIP, directSource, readPermissionUpdate{Enabled: &mainOff}); err != nil {
		t.Fatal(err)
	}
	if current, err := r.settings(ctx, fixtureOwner); err != nil || current.MainReadEnabled || current.MainReadDetailsEnabled || current.MainDetailsOrigin != "" || !current.UpstreamReadEnabled {
		t.Fatal("revoking main must revoke details only", err)
	}
	if current, err := r.settings(ctx, fixtureOwner); err != nil || !current.CaddyReadEnabled {
		t.Fatal("Caddy log permission must default on", err)
	}
	localConfig := `{"accessFile":"/var/log/caddy/api-access.log","hosts":["fixture.example.test"],"runtime":true}`
	if err := r.updatePermissions(ctx, fixtureOwner, nil, nil, fixtureIP, directSource, readPermissionUpdate{CaddyConfig: &localConfig}); err != nil {
		t.Fatal(err)
	}
	if list, err := r.caddyWorkspaces(ctx, sourceIPs{Direct: fixtureIP}, ""); err != nil || len(list) != 1 || list[0].Owner != fixtureOwner || list[0].CaddyConfig != localConfig || list[0].CaddyOrigin != origin || !list[0].CaddyLocalAllowed {
		t.Fatal("independent Caddy grant", err)
	}
	// A stale log configuration tab must not restore a previously authorized IP.
	if err := r.updatePermissions(ctx, fixtureOwner, nil, &readEnabled, wrongIP, cloudflareSource); err != nil {
		t.Fatal(err)
	}
	if err := r.updatePermissions(ctx, fixtureOwner, nil, nil, fixtureIP, directSource, readPermissionUpdate{CaddyConfig: &localConfig}); err != nil {
		t.Fatal(err)
	}
	if list, err := r.caddyWorkspaces(ctx, sourceIPs{Direct: fixtureIP}, ""); err != nil || len(list) != 0 {
		t.Fatal("stale config save restored a revoked source IP", err)
	}
	if list, err := r.caddyWorkspaces(ctx, sourceIPs{Cloudflare: wrongIP}, ""); err != nil || len(list) != 1 {
		t.Fatal("configuration save discarded actual source IP", err)
	}
	if list, err := r.workspaces(ctx, sourceIPs{Cloudflare: wrongIP}, "", true); err != nil || len(list) != 1 {
		t.Fatal("Caddy configuration save changed the upstream caller's permission", err)
	}
	if err := r.updatePermissions(ctx, fixtureOwner, nil, &readEnabled, fixtureIP, directSource); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO users(id,email) VALUES ('other-user','other@example.test')`); err != nil {
		t.Fatal(err)
	}
	if list, err := r.caddyWorkspaces(ctx, sourceIPs{Direct: fixtureIP}, ""); err != nil || len(list) != 1 || list[0].CaddyLocalAllowed {
		t.Fatal("multiple Hub users require operator-provided Caddy grants", err)
	}
	if list, err := r.caddyWorkspaces(ctx, sourceIPs{Direct: wrongIP}, ""); err != nil || len(list) != 0 {
		t.Fatal("Caddy grant accepted wrong IP", err)
	}
	if err := r.updatePermissions(ctx, fixtureOwner, nil, nil, "", directSource); err != errInvalidPermissionIP {
		t.Fatal("Caddy grant requires retained source IP", err)
	}
	if current, err := r.settings(ctx, fixtureOwner); err != nil || !current.CaddyReadEnabled || !current.UpstreamReadEnabled || current.MainReadEnabled || current.Enabled {
		t.Fatal("Caddy grant changed old permissions", err)
	}

	if err := r.setEnabled(ctx, fixtureOwner, true, fixtureIP, directSource); err != nil {
		t.Fatal(err)
	}
	if current, err := r.settings(ctx, fixtureOwner); err != nil || !current.CaddyReadEnabled {
		t.Fatal("old writer cleared Caddy grant", err)
	}
	if err := r.updatePermissions(ctx, fixtureOwner, nil, nil, fixtureIP, directSource, readPermissionUpdate{CaddyEnabled: &mainOff}); err != nil {
		t.Fatal(err)
	}
	if current, err := r.settings(ctx, fixtureOwner); err != nil || current.CaddyReadEnabled || !current.Enabled || !current.UpstreamReadEnabled {
		t.Fatal("Caddy revoke changed old permissions", err)
	}
	create := func(id, account string) task {
		return task{Owner: fixtureOwner, RequestID: id, AIDetectionInput: chanshui.AIDetectionInput{AccountID: account, GroupID: "61", Model: "model-a", Preset: "deep"}}
	}
	// An old writer omits detection_options. The migration must preserve its original protocol.
	if _, err := pool.Exec(ctx, `INSERT INTO ai_detection_tasks(user_id,workspace_id,request_id,account_id,group_id,model,preset,status) VALUES ($1,$2,'legacy','637','61','model-a','fast','done')`, fixtureOwner.UserID, fixtureOwner.WorkspaceID); err != nil {
		t.Fatal(err)
	}
	legacy := create("legacy", "637")
	legacy.Preset = ""
	if got, err := r.enqueue(ctx, legacy, sourceIPs{Direct: fixtureIP}); err != nil || got.Preset != "fast" || got.Protocol != chanshui.LegacyGroupProtocol {
		t.Fatal("omitted preset must return the old task", got, err)
	}
	legacy.Preset = "deep"
	if _, err := r.enqueue(ctx, legacy, sourceIPs{Direct: fixtureIP}); err != errConflict {
		t.Fatal("explicitly changed preset must conflict", err)
	}
	first := create("first", "637")
	first.DetectionOptions = chanshui.DetectionOptions{Protocol: "openai", Conversation: true, Concurrency: 8, Timeout: 120}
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

	if got, err := r.enqueue(ctx, first, sourceIPs{Direct: fixtureIP}); err != nil || got.Status != "queued" || got.DetectionOptions != first.DetectionOptions {
		t.Fatal(got, err)
	}
	if current, err := r.settings(ctx, fixtureOwner); err != nil || !current.UpstreamReadEnabled {
		t.Fatal("legacy settings write cleared new permission", err)
	}
	readEnabled = false
	if err := r.updatePermissions(ctx, fixtureOwner, nil, &readEnabled, fixtureIP, directSource); err != nil {
		t.Fatal(err)
	}
	if got, err := r.get(ctx, fixtureOwner, "first"); err != nil || got.Status != "queued" {
		t.Fatal("closing read permission altered detection queue", err)
	}
	if enabled, err := r.enabled(ctx, fixtureOwner); err != nil || !enabled {
		t.Fatal("closing read disabled detection", err)
	}
	readEnabled = true
	if err := r.updatePermissions(ctx, fixtureOwner, nil, &readEnabled, fixtureIP, directSource); err != nil {
		t.Fatal(err)
	}

	if got, err := r.enqueue(ctx, first, sourceIPs{Direct: fixtureIP}); err != nil || got.Status != "queued" || got.DetectionOptions != first.DetectionOptions {
		t.Fatal(got, err)
	}
	if _, err := r.enqueue(ctx, create("first", "638"), sourceIPs{Direct: fixtureIP}); err != errConflict {
		t.Fatal(err)
	}
	changed := first
	changed.Concurrency = 9
	if _, err := r.enqueue(ctx, changed, sourceIPs{Direct: fixtureIP}); err != errConflict {
		t.Fatal("changed options must conflict", err)
	}
	if _, err := r.enqueue(ctx, create("second", "638"), sourceIPs{Direct: fixtureIP}); err != nil {
		t.Fatal(err)
	}
	got, err := r.next(ctx)
	if err != nil || got.RequestID != "first" || got.Status != "submitting" || got.DetectionOptions != first.DetectionOptions {
		t.Fatal(got, err)
	}
	got.Status = "running"
	got.ReportID = "fixture-report"
	if err := r.update(ctx, got); err != nil {
		t.Fatal(err)
	}
	if again, err := r.next(ctx); err != nil || again.RequestID != "first" || again.DetectionOptions != first.DetectionOptions {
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
	if current, err := r.settings(ctx, fixtureOwner); err != nil || !current.UpstreamReadEnabled || current.Enabled {
		t.Fatal("closing detection must preserve independent read", err)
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
