-- AI permissions are independent of normal user login sessions.
CREATE TABLE IF NOT EXISTS ai_call_permissions (
    user_id TEXT NOT NULL,
    workspace_id TEXT NOT NULL,
    model_detection_enabled BOOLEAN NOT NULL DEFAULT FALSE,
    PRIMARY KEY (user_id, workspace_id)
);

CREATE TABLE IF NOT EXISTS ai_detection_tasks (
    sequence BIGSERIAL PRIMARY KEY,
    user_id TEXT NOT NULL,
    workspace_id TEXT NOT NULL,
    request_id TEXT NOT NULL,
    account_id TEXT NOT NULL,
    group_id TEXT NOT NULL,
    model TEXT NOT NULL,
    preset TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'queued',
    report_id TEXT NOT NULL DEFAULT '',
    problem JSONB,
    message TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (user_id, workspace_id, request_id)
);
CREATE INDEX IF NOT EXISTS idx_ai_detection_queue ON ai_detection_tasks (status, sequence);
