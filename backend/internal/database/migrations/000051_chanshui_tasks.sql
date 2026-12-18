-- rollback-safe: additive. Prior TransitHub versions do not read this table.
CREATE TABLE IF NOT EXISTS chanshui_tasks (
    report_id TEXT PRIMARY KEY,
    workspace_id TEXT NOT NULL,
    user_id TEXT NOT NULL,
    target_id TEXT NOT NULL,
    account_id TEXT NOT NULL,
    account_name TEXT NOT NULL,
    group_id TEXT NOT NULL,
    model TEXT NOT NULL,
    base_url TEXT NOT NULL,
    protocol TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_chanshui_tasks_user_time ON chanshui_tasks (user_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_chanshui_tasks_time ON chanshui_tasks (created_at);
