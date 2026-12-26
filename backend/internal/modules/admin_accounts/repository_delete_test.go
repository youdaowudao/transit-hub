package admin_accounts

import (
	"strings"
	"testing"
)

func TestWorkspaceDeleteStatementsCoverAllWorkspaceTables(t *testing.T) {
	want := []string{
		"site_notifications",
		"site_notification_preferences",
		"upstream_rate_notice_baselines",
		"lottery_reward_jobs",
		"lottery_winners",
		"lottery_draws",
		"lottery_entries",
		"lottery_prizes",
		"lottery_audit_logs",
		"lottery_campaigns",
		"lottery_embed_configs",
		"mass_email_batch_items",
		"mass_email_batches",
		"group_rate_campaign_items",
		"group_rate_campaigns",
		"connection_health_account_configs",
		"connection_health_target_action_states",
		"connection_health_probe_budget_usage",
		"connection_health_priority_sync_states",
		"connection_health_group_target_exclusions",
		"connection_health_group_policy_assignments",
		"connection_health_policy_assignments",
		"connection_health_model_targets",
		"connection_health_states",
		"connection_health_events",
		"connection_health_policies",
		"ticket_attachments",
		"ticket_messages",
		"tickets",
		"ticket_embed_configs",
		"leaderboard_embed_configs",
		"group_rate_snapshots",
		"strategy_settings",
		"notification_channel_settings",
		"smtp_settings",
		"email_templates",
		"my_site_states",
		"dashboard_account_daily_stats",
		"dashboard_account_events",
		"dashboard_account_links",
		"dashboard_additional_costs",
		"dashboard_revenue_discount_rates",
		"dashboard_gift_ledger_records",
		"dashboard_gift_customer_usage",
		"dashboard_account_assets",
		"dashboard_account_batches",
		"dashboard_upstream_key_daily_costs",
		"dashboard_upstream_key_cost_runs",
		"connection_follow_failures",
		"real_connection_changes",
		"real_connections",
		"dashboard_daily_stats",
		"dashboard_balance_filter",
		"upstream_sites",
	}
	if len(workspaceDeleteStatements) != len(want) {
		t.Fatalf("delete statement count = %d, want %d", len(workspaceDeleteStatements), len(want))
	}

	seen := map[string]string{}
	for i, stmt := range workspaceDeleteStatements {
		if stmt.Name != want[i] {
			t.Fatalf("delete statement order[%d] = %s, want %s", i, stmt.Name, want[i])
		}
		seen[stmt.Name] = stmt.SQL
	}
	for _, table := range want {
		sql, ok := seen[table]
		if !ok {
			t.Fatalf("missing delete statement for %s", table)
		}
		if !strings.Contains(sql, "user_id = $1") {
			t.Fatalf("%s delete is not scoped by user_id: %s", table, sql)
		}
		workspaceColumn := "admin_account_id = $2"
		if table == "real_connections" || table == "connection_follow_failures" || table == "real_connection_changes" {
			workspaceColumn = "workspace_admin_account_id = $2"
		}
		if !strings.Contains(sql, workspaceColumn) {
			t.Fatalf("%s delete is not scoped by workspace column %q: %s", table, workspaceColumn, sql)
		}
	}
}

func TestLegacyWorkspaceDescriptorsCoverDeleteTables(t *testing.T) {
	descriptors := map[string]string{}
	for _, table := range legacyWorkspaceTables {
		descriptors[table.Name] = table.WorkspaceColumn
	}
	for _, stmt := range workspaceDeleteStatements {
		// Notifications, revenue discount rates and gift ledger tables start with explicit workspace ownership and never contain legacy rows.
		if stmt.Name == "site_notifications" || stmt.Name == "site_notification_preferences" || stmt.Name == "upstream_rate_notice_baselines" || stmt.Name == "dashboard_revenue_discount_rates" ||
			stmt.Name == "dashboard_gift_ledger_records" || stmt.Name == "dashboard_gift_customer_usage" {
			continue
		}
		column, ok := descriptors[stmt.Name]
		if !ok {
			t.Fatalf("legacy workspace descriptor missing for delete table %s", stmt.Name)
		}
		wantColumn := "admin_account_id"
		if stmt.Name == "real_connections" || stmt.Name == "connection_follow_failures" || stmt.Name == "real_connection_changes" {
			wantColumn = "workspace_admin_account_id"
		}
		if column != wantColumn {
			t.Fatalf("legacy descriptor column for %s = %s, want %s", stmt.Name, column, wantColumn)
		}
	}
}

func TestLegacyWorkspaceCreationOnlySelectsUnassignedRows(t *testing.T) {
	for _, table := range []workspaceTableDescriptor{
		{Name: "upstream_sites", WorkspaceColumn: "admin_account_id"},
		{Name: "real_connections", WorkspaceColumn: "workspace_admin_account_id"},
	} {
		sql := createLegacyAccountsForTableSQL(table)
		want := "WHERE user_id <> '' AND " + table.WorkspaceColumn + " = ''"
		if !strings.Contains(sql, want) {
			t.Fatalf("legacy creation for %s must only select unassigned rows: %s", table.Name, sql)
		}
	}
}

func TestWorkspaceDeleteStatementsDeleteChildrenBeforeParents(t *testing.T) {
	order := map[string]int{}
	for i, stmt := range workspaceDeleteStatements {
		order[stmt.Name] = i
	}
	assertBefore := func(child string, parent string) {
		t.Helper()
		if order[child] >= order[parent] {
			t.Fatalf("%s must be deleted before %s", child, parent)
		}
	}

	assertBefore("ticket_attachments", "ticket_messages")
	assertBefore("ticket_messages", "tickets")
	assertBefore("mass_email_batch_items", "mass_email_batches")
	assertBefore("group_rate_campaign_items", "group_rate_campaigns")
	assertBefore("connection_health_group_policy_assignments", "connection_health_policies")
	assertBefore("connection_health_policy_assignments", "connection_health_policies")
	assertBefore("connection_health_model_targets", "connection_health_policies")
	assertBefore("dashboard_account_daily_stats", "dashboard_account_assets")
	assertBefore("dashboard_account_events", "dashboard_account_assets")
	assertBefore("dashboard_account_links", "dashboard_account_assets")
	assertBefore("dashboard_account_assets", "dashboard_account_batches")
	assertBefore("dashboard_upstream_key_daily_costs", "dashboard_upstream_key_cost_runs")
}

func TestWorkspaceDeleteSQLDocumentsCurrentFallbackAndLocks(t *testing.T) {
	if !strings.Contains(nextCurrentWorkspaceIDSQL, "ORDER BY updated_at DESC, id ASC") {
		t.Fatal("current fallback must be deterministic")
	}
	if !strings.Contains(lockUserForWorkspaceDeleteSQL, "FOR UPDATE") {
		t.Fatal("user row must be locked")
	}
	if !strings.Contains(lockAccountForWorkspaceDeleteSQL, "user_id = $1") || !strings.Contains(lockAccountForWorkspaceDeleteSQL, "id = $2") || !strings.Contains(lockAccountForWorkspaceDeleteSQL, "FOR UPDATE") {
		t.Fatal("account row must be locked under user/account scope")
	}
}
