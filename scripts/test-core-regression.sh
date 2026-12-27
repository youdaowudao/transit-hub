#!/usr/bin/env bash
set -Eeuo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
MODE="${1:-core}"

usage() {
  cat <<'USAGE'
Usage:
  bash scripts/test-core-regression.sh [core|connection-health|globalization]

Runs the local core regression gate. This script does not start dev services,
does not run SSH, and does not contact production.
USAGE
}

check_jobs() {
  local jobs
  jobs="$(jobs -pr || true)"
  if [[ -n "$jobs" ]]; then
    echo "background jobs left by test command:"
    echo "$jobs"
    return 1
  fi
}

run_step() {
  local name="$1"
  shift
  echo
  echo "==> $name"
  "$@"
  check_jobs
}

run_connection_health_gate() {
  run_step "git diff whitespace check" git -C "$ROOT_DIR" diff --check

  run_step "model detection isolated core contracts" \
    bash "$ROOT_DIR/scripts/test-chanshui.sh"

  run_step "test calendar boundary guard tests" \
    node --test "$ROOT_DIR/scripts/check-test-calendar-boundaries.test.mjs"

  run_step "test calendar boundary guard" \
    node "$ROOT_DIR/scripts/check-test-calendar-boundaries.mjs" --root "$ROOT_DIR"

  run_step "question answer browser fixture safety tests" \
    node --test \
      "$ROOT_DIR/scripts/question-answer-review-fixture.test.mjs" \
      "$ROOT_DIR/scripts/question-answer-batch-review-fixture.test.mjs" \
      "$ROOT_DIR/scripts/c1-question-answer-fixture.test.mjs" \
      "$ROOT_DIR/scripts/question-answer-keyword-highlight-fixture.test.mjs" \
      "$ROOT_DIR/scripts/test-core-regression-membership.test.mjs" \
      "$ROOT_DIR/scripts/test-c43-core-membership.test.mjs"

  run_step "frontend Responses question answer failure evidence" \
    bash -c "cd '$ROOT_DIR/frontend' && npm run test -- responses-question-answer.behavior.test.ts"

  run_step "frontend probe diagnostics and platform help behavior" \
    bash -c "cd '$ROOT_DIR/frontend' && npm run test -- connection-health-probe-diagnostics.behavior.test.ts"

  # CI 没有主站源码；本机存在时对照主站最新字段，漏接新字段直接失败。
  if [[ -d "$ROOT_DIR/../sub2api/backend" ]]; then
    run_step "Sub2API latest field contract" \
      python3 "$ROOT_DIR/scripts/check-main-query-dto.py" "$ROOT_DIR/../sub2api"
  fi

  run_step "AI upstream permission, scope and price evidence regression" \
    bash -c "cd '$ROOT_DIR/backend' && go test -race ./internal/modules/ai_call ./internal/modules/upstream -run 'TestAI|TestConnectionFollow' -count=1"

  run_step "frontend AI permission and upstream price setting behavior" \
    bash -c "cd '$ROOT_DIR/frontend' && npm run test -- ai-call.behavior.test.ts ai-main-query.behavior.test.ts ai-price-settings.behavior.test.ts"

  run_step "backend connection_health, upstream and notifications tests" \
    bash -c "cd '$ROOT_DIR/backend' && go test ./internal/modules/connection_health ./internal/modules/upstream ./internal/modules/group_rates ./internal/modules/notifications ./internal/modules/signup_risk ./internal/modules/admin_accounts -count=1"

  run_step "backend model control quality migration tests (real PG only when explicitly configured)" \
    bash -c "cd '$ROOT_DIR/backend' && go test ./internal/database/migrations -run 'TestModelControlV300' -count=1"

  run_step "backend connection_health priority race tests" \
    bash -c "cd '$ROOT_DIR/backend' && go test -race ./internal/modules/connection_health -run 'Test.*(Priority|Scheduler|Refresh|Sync|Regression|Protocol|ActionCheckpoint|ActionDiagnostics|ActionDispatch|RuntimeLease|ProbeModelC43|MessagesC41|MessagesC42|ModelControl|StageA|TaskA|TierSort|ManualSettings|TaskB|ManagedGroup|ProbeDiagnostics|ProbeErrorClassification|ProbeErrorState)' -count=1"

  run_step "backend New API group metadata guarded registration race tests" \
    bash -c "cd '$ROOT_DIR/backend' && go test -race ./internal/modules/my_sites ./internal/modules/upstream ./internal/modules/connection_health -run '^TestNewAPIGroup|^TestConnectionFollow' -count=1"

  run_step "backend upstream task B concurrency race tests" \
    bash -c "cd '$ROOT_DIR/backend' && go test -race ./internal/modules/upstream -run 'TestTaskBConcurrency' -count=1"

  run_step "backend upstream saved login concurrency and rejection race tests" \
    bash -c "cd '$ROOT_DIR/backend' && go test -race ./internal/modules/upstream ./internal/modules/my_sites -run 'TestSiteRead' -count=1"

  run_step "backend notification persistence and read-only assignment race tests" \
    bash -c "cd '$ROOT_DIR/backend' && go test -race ./internal/modules/notifications ./internal/modules/upstream ./internal/modules/connection_health -run 'Test.*(Notification|Notice|PeekKeyAssignment)' -count=1"

  run_step "backend notification authenticated API race tests (real PG only when explicitly configured)" \
    bash -c "cd '$ROOT_DIR/backend' && go test -race ./internal/httpserver -run 'TestNotificationAPI' -count=1"

  run_step "backend high-risk signup read-only polling and persistence race tests" \
    bash -c "cd '$ROOT_DIR/backend' && go test -race ./internal/modules/signup_risk ./internal/modules/notifications ./internal/modules/upstream ./internal/httpserver ./internal/database/migrations -run 'Test.*SignupRisk' -count=1"

  run_step "backend Singapore cost persistence race tests" \
    bash -c "cd '$ROOT_DIR/backend' && go test -race ./internal/modules/upstream ./internal/modules/dashboard -run 'TestSingaporeCost' -count=1"

  run_step "backend gift ledger revenue discount race tests (real PG only when explicitly configured)" \
    bash -c "cd '$ROOT_DIR/backend' && go test -race ./internal/modules/dashboard -run 'GiftLedger|FinalizeLedger|FinalizeRetry|LiveMetricsRevenue|LiveMetricsToday|BackfillShows|AccountSubstateAndDaily|NoGiftLedger' -count=1"

  run_step "backend group cost queue, read-only snapshot and shutdown race tests" \
    bash -c "cd '$ROOT_DIR/backend' && go test -race ./internal/modules/upstream ./internal/httpserver -run 'TestGroupCost(Queue|Retry|Snapshot|Shutdown)' -count=1"

  run_step "frontend group cost cache refresh and retained behavior" \
    bash -c "cd '$ROOT_DIR/frontend' && npm run test -- upstream-website-url.behavior.test.ts group-rates-site-name-menu.behavior.test.ts upstream-group-cost-refresh.behavior.test.ts upstream-group-cost-additional.behavior.test.ts upstream-group-cost-api.test.ts upstream-group-rates-warning.behavior.test.ts upstream-domain-migration.behavior.test.ts upstream-login-method-switch.behavior.test.ts upstream-site-read-session.behavior.test.ts upstream-site-read-session-race.behavior.test.ts"

  run_step "backend question answer race tests" \
    bash -c "cd '$ROOT_DIR/backend' && go test -race ./internal/modules/connection_health -run 'Test.*QuestionAnswer' -count=1"

  run_step "backend question answer keyword tests" \
    bash -c "cd '$ROOT_DIR/backend' && go test ./internal/modules/connection_health -run 'Test.*QuestionAnswerKeyword' -count=1"

  run_step "backend retired intelligence weight compatibility tests" \
    bash -c "cd '$ROOT_DIR/backend' && go test -race ./internal/modules/connection_health -run 'TestHandler.*RetiredIntelligenceWeightRequest' -count=1"

  run_step "frontend connection health regression tests" \
    bash -c "cd '$ROOT_DIR/frontend' && npm run test -- probe-models-c43.behavior.test.ts question-answer-storage-red.behavior.test.ts question-answer-storage.behavior.test.ts question-answer-queue-red.behavior.test.ts question-answer-queue.behavior.test.ts question-answer-queue-entry.behavior.test.ts question-answer-errors-compatibility.behavior.test.ts question-answer-diagnostics.behavior.test.ts connection-health-internal-errors.behavior.test.ts question-answer-internal-http.behavior.test.ts connection-health-scheduling-restoration.behavior.test.ts group-health-long-failure.behavior.test.ts health-rule-preset-help.behavior.test.ts messages-c42.behavior.test.ts messages-c41.behavior.test.ts c32-model-control-auto.behavior.test.ts c32-model-control-health.behavior.test.ts c32-model-control-api.behavior.test.ts v2910-model-control.behavior.test.ts v2911-c1-managed.behavior.test.ts v2911-model-control-utils.test.ts v2911-model-control-extra.behavior.test.ts v2911-managed-selection.behavior.test.ts v2911-model-supply.behavior.test.ts ui-plain-language.test.ts c3-model-control.behavior.test.ts c3-question-answer-integration.behavior.test.ts c2-question-answer-red.behavior.test.ts c2-question-answer-http-origin.behavior.test.ts c2-question-answer-schedules.behavior.test.ts c2-recent-summaries.behavior.test.ts c1-question-answer-red.behavior.test.ts c1-question-answer-keywords.test.ts c1-question-answer.behavior.test.ts connection-health-async-priority.test.ts connection-health-priority-failure-reason.behavior.test.ts connection-health-hidden-accounts.behavior.test.ts connection-health-hidden-health.behavior.test.ts connection-health-main-site-error.test.ts connection-health-main-site-error.behavior.test.ts connection-health-main-site-restrictions.behavior.test.ts connection-health-multiplier-resolution.test.ts connection-health-production-rank.test.ts connection-health-account-management.behavior.test.ts connection-health-quick-probe.behavior.test.ts connection-health-question-answer.test.ts connection-health-question-answer.behavior.test.ts connection-health-question-answer-compact-layout.behavior.test.ts connection-health-question-answer-preferences.test.ts connection-health-question-answer-batch.behavior.test.ts connection-health-question-answer-repeat-queue.behavior.test.ts connection-health-question-keywords.behavior.test.ts connection-health-today-accuracy.behavior.test.ts connection-health-intelligence-weight.behavior.test.ts connection-health-account-tier.behavior.test.ts connection-health-refresh-coordinator.test.ts connection-health-refresh-flow.test.ts use-connection-health-race.test.ts group-health-setup-exclusion-outcome.behavior.test.ts connection-health-history-display.test.ts connection-health-manual-probe-cancel.test.ts upstream-failure-fix-stage-a.behavior.test.ts upstream-failure-fix-stage-b.behavior.test.ts upstream-failure-fix-stage-b-metadata.behavior.test.ts upstream-failure-fix-stage-d.behavior.test.ts singapore-cost-critical.behavior.test.ts singapore-cost-dashboard-hydration.behavior.test.ts singapore-cost-sites.behavior.test.ts singapore-cost-daily-stats.behavior.test.ts home-cost-unreadable.behavior.test.ts home-cost-model-refusal.behavior.test.ts home-cost-multiplier-reasons.behavior.test.ts task-a-health-rules.behavior.test.ts task-a-timeout-warning.behavior.test.ts task-a-probe-measurements.behavior.test.ts v300-default-selection.behavior.test.ts v300-managed-selection-critical.behavior.test.ts v300-c1-selection-critical.behavior.test.ts v300-model-control-api.behavior.test.ts v300-model-control-row.behavior.test.ts"

  run_step "frontend New API group registration result and existing action contracts" \
    bash -c "cd '$ROOT_DIR/frontend' && npm run test -- connection-health-multiplier-actions.behavior.test.ts connection-health-refresh-progress.behavior.test.ts connection-health-refresh-stream.test.ts group-rates-stale-cleanup.behavior.test.ts newapi-group-registration-settings-api.test.ts"

  run_step "frontend typecheck" \
    bash -c "cd '$ROOT_DIR/frontend' && npm run typecheck"

  run_step "frontend notification scoped API and workspace UI contracts" \
    bash -c "cd '$ROOT_DIR/frontend' && npm run test -- notifications-api-critical.test.ts notifications-controller-critical.behavior.test.ts notifications-layout-critical.behavior.test.ts signup-risk-notification-red.behavior.test.ts signup-risk-hours-regression.behavior.test.ts signup-risk-hours-additional.behavior.test.ts signup-risk-refresh-red.behavior.test.ts signup-risk-notification.behavior.test.ts signup-risk-api.test.ts admin-layout-update-notice.behavior.test.ts admin-menu-hierarchy.behavior.test.ts"
}

run_globalization_gate() {
  run_step "backend upstream absorption storage, scope and delivery regression tests" \
    bash -c "cd '$ROOT_DIR/backend' && go test -race ./internal/shared/secretbox ./internal/modules/user_activity ./internal/modules/vip ./internal/modules/sales ./internal/modules/reports ./internal/modules/dashboard ./internal/modules/upstream ./internal/modules/settings ./internal/httpserver ./internal/modules/admin_accounts -run 'TestAbsorb' -count=1"

  run_step "frontend upstream absorption behavior and API regression tests" \
    bash -c "cd '$ROOT_DIR/frontend' && npm run test -- upstream-absorb-clipboard.behavior.test.ts upstream-absorb-api.test.ts upstream-absorb-activity.behavior.test.ts upstream-absorb-user-count.behavior.test.ts upstream-absorb-vip-sales.behavior.test.ts upstream-absorb-insights.behavior.test.ts upstream-absorb-dashboard.behavior.test.ts upstream-absorb-reports.behavior.test.ts"

  run_step "backend globalization behavior and amount regression tests" \
    bash -c "cd '$ROOT_DIR/backend' && go test ./cmd/notification-cleanup ./internal/modules/settings ./internal/shared/businesstime ./internal/modules/my_sites ./internal/modules/group_rate_campaigns ./internal/modules/leaderboard ./internal/modules/lottery ./internal/modules/dashboard ./internal/modules/upstream ./internal/httpserver -count=1"

  run_step "frontend language, amount and Telegram recipient regression tests" \
    bash -c "cd '$ROOT_DIR/frontend' && npm run test -- locale-configuration.test.ts globalization-amount.behavior.test.ts globalization-time-input.behavior.test.ts notification-recipients.behavior.test.ts user-last-used.test.ts dashboard-cost-entrypoints.behavior.test.ts account-cost-workspace.behavior.test.ts account-cost-management-red.behavior.test.ts revenue-discount-rules.behavior.test.ts gift-ledger.behavior.test.ts gift-ledger-request.behavior.test.ts cost-workspace-layout.behavior.test.ts dashboard-cost-review-regressions.behavior.test.ts home-cost-snapshot.behavior.test.ts home-cost-margin-quality.behavior.test.ts dashboard-provisional-trend.test.ts dashboard-profit-margin.test.ts group-profit-dashboard.behavior.test.ts group-profit-breakdown.test.ts group-profit-api.test.ts profit-margin-locale-keys.test.ts"

  run_step "frontend group rates import and retained behavior regression tests" \
    bash -c "cd '$ROOT_DIR/frontend' && npm run test -- main-account-sync.behavior.test.ts main-account-inventory.behavior.test.ts group-rates-account-consumption.behavior.test.ts group-rates-import-domestic.behavior.test.ts group-rates-import-settings.behavior.test.ts group-rates-missing-connection.behavior.test.ts group-rates-scoped-critical.behavior.test.ts group-rates-scoped-additional.behavior.test.ts group-rates-scoped-api.additional.test.ts group-rates-cleanup-critical.behavior.test.ts group-associations-cleanup-critical.behavior.test.ts group-rates-maintenance.additional.behavior.test.ts group-rates-maintenance-api.additional.test.ts group-rates-maintenance-dialog-critical.behavior.test.ts group-associations-cleanup.additional.behavior.test.ts upstream-group-rates-warning.behavior.test.ts connection-health-group-rates-warning.behavior.test.ts connection-health-bound-site-rate-status.behavior.test.ts group-rates-type-edge-space.behavior.test.ts group-rates-sales-columns.behavior.test.ts group-rates-main-site-groups.behavior.test.ts my-sites-api.test.ts"
}

case "$MODE" in
  core|connection-health)
    run_connection_health_gate
    run_globalization_gate
    ;;
  globalization)
    run_globalization_gate
    ;;
  -h|--help|help)
    usage
    ;;
  *)
    usage >&2
    exit 2
    ;;
esac
