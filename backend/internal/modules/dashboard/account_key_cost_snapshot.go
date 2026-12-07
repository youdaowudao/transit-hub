package dashboard

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/businesstime"
)

const (
	KeyCostQualityComplete = "complete"
	KeyCostQualityMismatch = "mismatch"
	KeyCostQualityMissing  = "missing"
)

type UpstreamKeyDailyCost struct {
	RunID             string
	UserID            string
	AdminAccountID    string
	BusinessDate      string
	SiteID            string
	KeyID             string
	KeyName           string
	RawAmountMicros   int64
	AdjustedCostCents int64
	Status            string
	ObservedAt        time.Time
}

type UpstreamKeyCostRun struct {
	UsageTimezone     string
	ID                string
	SnapshotRunID     string
	UserID            string
	AdminAccountID    string
	BusinessDate      string
	SiteID            string
	ExpectedKeyCount  int
	CollectedKeyCount int
	SiteTotalCents    int64
	KeyTotalCents     int64
	Complete          bool
	Quality           string
	ObservedAt        time.Time
	Items             []UpstreamKeyDailyCost
}

// UpstreamKeyRecordedTotals is read-only. Each site's latest complete Singapore
// run supplies each day once, independently of today's site configuration.
func (r *MetricsRepository) UpstreamKeyRecordedTotals(ctx context.Context, userID, adminAccountID string) ([]UpstreamKeyRecordedTotalItem, error) {
	rows, err := r.db.Query(ctx, `
		WITH latest_runs AS (
			SELECT DISTINCT ON (business_date,site_id) id,business_date,site_id
			FROM dashboard_upstream_key_cost_runs
			WHERE user_id=$1 AND admin_account_id=$2 AND complete=true AND usage_timezone=$3
			ORDER BY business_date,site_id,observed_at DESC,created_at DESC
		), selected_costs AS (
			SELECT costs.site_id,costs.key_id,costs.business_date,costs.adjusted_cost_cents,costs.status
			FROM latest_runs runs
			JOIN dashboard_upstream_key_daily_costs costs ON costs.run_id=runs.id
				AND costs.business_date=runs.business_date AND costs.site_id=runs.site_id
			WHERE costs.user_id=$1 AND costs.admin_account_id=$2
		), site_merged AS (
			SELECT site_id,count(*) FILTER (WHERE status='merged') AS merged_days
			FROM selected_costs GROUP BY site_id
		)
		SELECT costs.site_id,costs.key_id,sum(costs.adjusted_cost_cents),count(*),
		       min(costs.business_date)::text,max(costs.business_date)::text,merged.merged_days
		FROM selected_costs costs JOIN site_merged merged ON merged.site_id=costs.site_id
		GROUP BY costs.site_id,costs.key_id,merged.merged_days
		ORDER BY costs.site_id,costs.key_id
	`, userID, adminAccountID, businesstime.Timezone)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]UpstreamKeyRecordedTotalItem, 0)
	for rows.Next() {
		var item UpstreamKeyRecordedTotalItem
		var totalCents int64
		if err := rows.Scan(&item.SiteID, &item.KeyID, &totalCents, &item.Days, &item.FirstDate, &item.LastDate, &item.SiteMergedDays); err != nil {
			return nil, err
		}
		item.TotalAmount = float64(totalCents) / 100
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return items, nil
}

// SiteKeyDayCost 是某个站点在某个业务日、某把 Key 的已记录成本（按充值比例折算后，单位分）。
type SiteKeyDayCost struct {
	BusinessDate string
	SiteID       string
	KeyID        string
	KeyName      string // 已保存的 key_name；为空时页面显示“编号 {KeyID}”
	Cents        int64
	Status       string // 原样保存；merged 表示同名合并项
}

// LatestCompleteKeyCostsBySite 只读：对每个站点，取 [from, to] 范围内最新一份完整的逐 Key 记录的全部明细。
// 同一天有多份时按观测时间、创建时间、编号倒序取最新一份。结果是明细，不求和；
// 站点在范围内没有完整记录时，不返回该站点的行。分组利润在今日逐 Key 快照不可用时，用它得到各 Key 的成本比例。
func (r *MetricsRepository) LatestCompleteKeyCostsBySite(ctx context.Context, userID, adminAccountID, from, to string, siteIDs []string) ([]SiteKeyDayCost, error) {
	if len(siteIDs) == 0 {
		return []SiteKeyDayCost{}, nil
	}
	rows, err := r.db.Query(ctx, `
		WITH latest_runs AS (
			SELECT DISTINCT ON (site_id) id,business_date,site_id
			FROM dashboard_upstream_key_cost_runs
			WHERE user_id=$1 AND admin_account_id=$2 AND complete=true AND usage_timezone=$3
			  AND business_date BETWEEN $4::date AND $5::date AND site_id = ANY($6)
			ORDER BY site_id,business_date DESC,observed_at DESC,created_at DESC,id DESC
		)
		SELECT costs.site_id,costs.key_id,costs.key_name,costs.business_date::text,costs.adjusted_cost_cents,costs.status
		FROM latest_runs runs
		JOIN dashboard_upstream_key_daily_costs costs ON costs.run_id=runs.id
			AND costs.business_date=runs.business_date AND costs.site_id=runs.site_id
		WHERE costs.user_id=$1 AND costs.admin_account_id=$2
		ORDER BY costs.site_id,costs.key_id
	`, userID, adminAccountID, businesstime.Timezone, from, to, siteIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]SiteKeyDayCost, 0)
	for rows.Next() {
		var item SiteKeyDayCost
		if err := rows.Scan(&item.SiteID, &item.KeyID, &item.KeyName, &item.BusinessDate, &item.Cents, &item.Status); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return items, nil
}

func completeAccountKeySnapshotRunID(runs []UpstreamKeyCostRun) string {
	if len(runs) == 0 || runs[0].SnapshotRunID == "" {
		return ""
	}
	runID := runs[0].SnapshotRunID
	for _, run := range runs {
		if !run.Complete || run.SnapshotRunID != runID {
			return ""
		}
	}
	return runID
}

func buildAccountKeyCostRuns(userID, adminAccountID, runPrefix, date string, siteTotals []upstream.SiteCostForDateResult, keys upstream.KeyUsageForDateResult, observedAt time.Time, currentDates ...string) []UpstreamKeyCostRun {
	keySites := make(map[string]upstream.KeyUsageSiteResult, len(keys.Sites))
	for _, site := range keys.Sites {
		keySites[site.SiteID] = site
	}
	runs := make([]UpstreamKeyCostRun, 0, len(siteTotals))
	for index, siteTotal := range siteTotals {
		run := UpstreamKeyCostRun{
			ID: fmt.Sprintf("%s-%03d", runPrefix, index+1), SnapshotRunID: runPrefix, UserID: userID, AdminAccountID: adminAccountID,
			BusinessDate: date, SiteID: siteTotal.SiteID, Quality: KeyCostQualityMissing, ObservedAt: observedAt,
		}
		if !siteTotal.Meta.ObservedAt.IsZero() {
			run.ObservedAt = siteTotal.Meta.ObservedAt
		}
		if siteTotal.Err == nil {
			run.SiteTotalCents = cents(siteTotal.RawCost * siteTotal.RechargeRate)
		}
		keySite, exists := keySites[siteTotal.SiteID]
		if siteTotal.Err != nil || !exists || !keySite.Complete || keySite.Timezone != businesstime.Timezone || keys.BusinessDate != date {
			runs = append(runs, run)
			continue
		}
		run.UsageTimezone = keySite.Timezone
		run.ExpectedKeyCount = len(keySite.Items)
		run.CollectedKeyCount = len(keySite.Items)
		run.Items = make([]UpstreamKeyDailyCost, 0, len(keySite.Items))
		nonzeroKeys := 0
		for _, item := range keySite.Items {
			status := "ok"
			if item.Merged {
				status = "merged"
			}
			adjustedCents := cents(item.TodayAmount)
			if item.RawAmount != 0 || item.TodayAmount != 0 {
				nonzeroKeys++
			}
			run.KeyTotalCents += adjustedCents
			run.Items = append(run.Items, UpstreamKeyDailyCost{
				RunID: run.ID, UserID: userID, AdminAccountID: adminAccountID, BusinessDate: date,
				SiteID: item.SiteID, KeyID: item.KeyID, KeyName: item.KeyName,
				RawAmountMicros: int64(item.RawAmount * 1_000_000), AdjustedCostCents: adjustedCents,
				Status: status, ObservedAt: run.ObservedAt,
			})
		}
		tolerance := int64((nonzeroKeys + 1) / 2)
		lower, upper := run.SiteTotalCents-tolerance, run.SiteTotalCents+tolerance
		dateOK := keySite.ConsumeDate == date
		if (len(currentDates) == 0 || date == currentDates[0]) && keySite.CollectedAt != nil && businesstime.DateAt(*keySite.CollectedAt) != date {
			dateOK = false
		}

		if dateOK && run.KeyTotalCents >= lower && run.KeyTotalCents <= upper {
			run.Complete = true
			run.Quality = KeyCostQualityComplete
		} else {
			run.Quality = KeyCostQualityMismatch
		}
		runs = append(runs, run)
	}
	return runs
}

type AccountCostComponents struct {
	AccountPurchaseCostCents          int64
	ReplacementDeductionCents         *int64
	RequiresReplacementDeduction      bool
	ReconciledUpstreamDirectCostCents *int64
	ReconciledSiteCount               int
	LiveKeySnapshot                   bool
	SnapshotRunID                     string
}

func (r *MetricsRepository) SaveUpstreamKeyCostRuns(ctx context.Context, runs []UpstreamKeyCostRun) error {
	if len(runs) == 0 {
		return nil
	}
	starter, ok := r.db.(metricsTxStarter)
	if !ok {
		return errors.New("key cost repository does not support transactions")
	}
	tx, err := starter.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := r.saveUpstreamKeyCostRuns(ctx, tx, runs); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *MetricsRepository) PublishAccountStatsRefresh(ctx context.Context, runs []UpstreamKeyCostRun, stats []AccountDailyStat) error {
	if len(runs) == 0 && len(stats) == 0 {
		return nil
	}
	starter, ok := r.db.(metricsTxStarter)
	if !ok {
		return errors.New("account stats refresh repository does not support transactions")
	}
	tx, err := starter.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	currentDate := accountCurrentDateFromContext(ctx)
	if currentDate != "" && len(runs) > 0 && runs[0].BusinessDate == currentDate && !usableAccountRunForDate(runs, runs[0].UserID, runs[0].AdminAccountID, currentDate, currentDate) {
		return errors.New(maskedAutomaticAccountGuidance())
	}
	before, err := r.historicalAccountBusinessState(ctx, tx, stats, currentDate)
	if err != nil {
		return err
	}
	if err := r.saveUpstreamKeyCostRuns(ctx, tx, runs); err != nil {
		return err
	}
	if err := r.saveAutomaticAccountDailyStats(ctx, tx, stats); err != nil {
		return err
	}
	if err := r.bindAccountStatsRefreshSnapshot(ctx, tx, runs, stats); err != nil {
		return err
	}
	if err := r.verifyHistoricalAccountBusinessState(ctx, tx, stats, currentDate, before); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *MetricsRepository) bindAccountStatsRefreshSnapshot(ctx context.Context, tx pgx.Tx, runs []UpstreamKeyCostRun, stats []AccountDailyStat) error {
	if len(runs) == 0 {
		return nil
	}
	first := runs[0]
	for _, run := range runs {
		if run.UserID != first.UserID || run.AdminAccountID != first.AdminAccountID || run.BusinessDate != first.BusinessDate || run.SnapshotRunID != first.SnapshotRunID || !run.Complete {
			return errors.New("account stats refresh contains inconsistent key runs")
		}
	}
	var accountPurchaseCents int64
	if err := tx.QueryRow(ctx, `SELECT COALESCE(sum(amount_cents),0) FROM dashboard_additional_costs WHERE user_id=$1 AND admin_account_id=$2 AND business_date=$3::date AND type=$4`, first.UserID, first.AdminAccountID, first.BusinessDate, AdditionalCostAccountPurchase).Scan(&accountPurchaseCents); err != nil {
		return err
	}
	result, err := tx.Exec(ctx, `UPDATE dashboard_daily_stats SET account_snapshot_run_id=$4,account_expected_count=$5,account_completed_count=$5,account_stats_quality=$6,account_purchase_cost=$7 WHERE user_id=$1 AND admin_account_id=$2 AND date=$3::date`, first.UserID, first.AdminAccountID, first.BusinessDate, first.SnapshotRunID, len(stats), KeyCostQualityComplete, float64(accountPurchaseCents)/100)
	if err != nil {
		return err
	}
	if result.RowsAffected() != 1 {
		return errors.New("dashboard snapshot is required for account stats refresh")
	}
	return nil
}

func (r *MetricsRepository) GetPublishedAccountStatsRefresh(ctx context.Context, userID, adminAccountID, runID, date string, currentDates ...string) (AccountStatsRefreshResponse, bool, error) {
	currentDate := accountQueryCurrentDate(currentDates)
	response := AccountStatsRefreshResponse{Date: date, SnapshotRunID: runID}
	var expectedAccounts, completedAccounts sql.NullInt64
	var accountQuality string
	if err := r.db.QueryRow(ctx, `
		SELECT account_expected_count,account_completed_count,COALESCE(account_stats_quality,'missing')
		FROM dashboard_daily_stats
		WHERE user_id=$1 AND admin_account_id=$2 AND date=$3::date AND account_snapshot_run_id=$4
	`, userID, adminAccountID, date, runID).Scan(&expectedAccounts, &completedAccounts, &accountQuality); errors.Is(err, pgx.ErrNoRows) {
		return AccountStatsRefreshResponse{}, false, nil
	} else if err != nil {
		return AccountStatsRefreshResponse{}, false, err
	}
	if !expectedAccounts.Valid || !completedAccounts.Valid || accountQuality != KeyCostQualityComplete ||
		expectedAccounts.Int64 != completedAccounts.Int64 {
		return AccountStatsRefreshResponse{}, false, nil
	}
	response.ExpectedAccounts = int(expectedAccounts.Int64)
	response.CompletedAccounts = int(completedAccounts.Int64)
	var allComplete bool
	if err := r.db.QueryRow(ctx, `
		SELECT count(*)::int,count(*) FILTER (WHERE complete AND (NULLIF($5::text,'')::date IS DISTINCT FROM $4::date OR usage_timezone=$6))::int,COALESCE(bool_and(complete AND (NULLIF($5::text,'')::date IS DISTINCT FROM $4::date OR usage_timezone=$6)),false)
		FROM dashboard_upstream_key_cost_runs
		WHERE user_id=$1 AND admin_account_id=$2 AND snapshot_run_id=$3 AND business_date=$4::date
	`, userID, adminAccountID, runID, date, currentDate, businesstime.Timezone).Scan(&response.ExpectedSites, &response.CompletedSites, &allComplete); err != nil {
		return AccountStatsRefreshResponse{}, false, err
	}
	if response.ExpectedSites == 0 || !allComplete || response.CompletedSites != response.ExpectedSites {
		if currentDate == date && response.ExpectedSites > 0 {
			return AccountStatsRefreshResponse{}, false, errors.New("这份账号费用尚未按新加坡日期重新核对，请再次点击“刷新账号统计”创建新请求；旧记录保留，不会修改主站。")
		}
		return AccountStatsRefreshResponse{}, false, nil
	}
	var storedCompletedAccounts int
	if err := r.db.QueryRow(ctx, `
		SELECT count(*)::int FROM dashboard_account_daily_stats
		WHERE user_id=$1 AND admin_account_id=$2 AND business_date=$3::date AND key_cost_run_id=$4 AND quality=$5
	`, userID, adminAccountID, date, runID, KeyCostQualityComplete).Scan(&storedCompletedAccounts); err != nil {
		return AccountStatsRefreshResponse{}, false, err
	}
	if storedCompletedAccounts != response.CompletedAccounts {
		return AccountStatsRefreshResponse{}, false, nil
	}
	response.Quality = KeyCostQualityComplete
	return response, true, nil
}

func (r *MetricsRepository) LatestCompleteAccountKeyCostRuns(ctx context.Context, userID, adminAccountID, date string, currentDates ...string) (string, []UpstreamKeyCostRun, error) {
	currentDate := accountQueryCurrentDate(currentDates)
	var snapshotRunID string
	err := r.db.QueryRow(ctx, `
		SELECT snapshot_run_id FROM dashboard_upstream_key_cost_runs
		WHERE user_id=$1 AND admin_account_id=$2 AND business_date=$3::date
		GROUP BY snapshot_run_id HAVING bool_and(complete AND (NULLIF($4::text,'')::date IS DISTINCT FROM $3::date OR usage_timezone=$5))
		ORDER BY max(observed_at) DESC,max(created_at) DESC,snapshot_run_id DESC LIMIT 1
	`, userID, adminAccountID, date, currentDate, businesstime.Timezone).Scan(&snapshotRunID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	runs, err := r.AccountKeyCostRunsForSnapshot(ctx, userID, adminAccountID, date, snapshotRunID, currentDate)
	return snapshotRunID, runs, err
}

func (r *MetricsRepository) AccountKeyCostRunsForSnapshot(ctx context.Context, userID, adminAccountID, date, snapshotRunID string, currentDates ...string) ([]UpstreamKeyCostRun, error) {
	currentDate := accountQueryCurrentDate(currentDates)
	if snapshotRunID == "" {
		return nil, nil
	}
	rows, err := r.db.Query(ctx, `
		SELECT id,snapshot_run_id,user_id,admin_account_id,business_date::text,site_id,
		       expected_key_count,collected_key_count,site_total_cents,key_total_cents,complete,quality,observed_at,usage_timezone
		FROM dashboard_upstream_key_cost_runs
		WHERE user_id=$1 AND admin_account_id=$2 AND business_date=$3::date AND snapshot_run_id=$4
		ORDER BY site_id,id
	`, userID, adminAccountID, date, snapshotRunID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	runs := make([]UpstreamKeyCostRun, 0)
	for rows.Next() {
		var run UpstreamKeyCostRun
		if err := rows.Scan(&run.ID, &run.SnapshotRunID, &run.UserID, &run.AdminAccountID, &run.BusinessDate,
			&run.SiteID, &run.ExpectedKeyCount, &run.CollectedKeyCount, &run.SiteTotalCents, &run.KeyTotalCents,
			&run.Complete, &run.Quality, &run.ObservedAt, &run.UsageTimezone); err != nil {
			return nil, err
		}
		itemRows, err := r.db.Query(ctx, `
			SELECT run_id,user_id,admin_account_id,business_date::text,site_id,key_id,key_name,
			       raw_amount_micros,adjusted_cost_cents,status,observed_at
			FROM dashboard_upstream_key_daily_costs
			WHERE run_id=$1 AND user_id=$2 AND admin_account_id=$3 ORDER BY key_id
		`, run.ID, userID, adminAccountID)
		if err != nil {
			return nil, err
		}
		for itemRows.Next() {
			var item UpstreamKeyDailyCost
			if err := itemRows.Scan(&item.RunID, &item.UserID, &item.AdminAccountID, &item.BusinessDate, &item.SiteID,
				&item.KeyID, &item.KeyName, &item.RawAmountMicros, &item.AdjustedCostCents, &item.Status, &item.ObservedAt); err != nil {
				itemRows.Close()
				return nil, err
			}
			run.Items = append(run.Items, item)
		}
		if err := itemRows.Err(); err != nil {
			itemRows.Close()
			return nil, err
		}
		itemRows.Close()
		runs = append(runs, run)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(runs) == 0 {
		return nil, nil
	}
	for _, run := range runs {
		if !run.Complete || run.Quality != KeyCostQualityComplete || run.BusinessDate != date || currentDate == date && run.UsageTimezone != businesstime.Timezone {
			return nil, nil
		}
	}
	return runs, nil
}

func (r *MetricsRepository) saveUpstreamKeyCostRuns(ctx context.Context, db metricsDB, runs []UpstreamKeyCostRun) error {
	for _, run := range runs {
		if _, err := db.Exec(ctx, `
			INSERT INTO dashboard_upstream_key_cost_runs (
				id,snapshot_run_id,user_id,admin_account_id,business_date,site_id,expected_key_count,
				collected_key_count,site_total_cents,key_total_cents,complete,quality,observed_at,usage_timezone
			) VALUES ($1,$2,$3,$4,$5::date,$6,$7,$8,$9,$10,$11,$12,$13,$14)
			ON CONFLICT (id) DO NOTHING
		`, run.ID, run.SnapshotRunID, run.UserID, run.AdminAccountID, run.BusinessDate, run.SiteID,
			run.ExpectedKeyCount, run.CollectedKeyCount, run.SiteTotalCents, run.KeyTotalCents,
			run.Complete, run.Quality, run.ObservedAt, run.UsageTimezone); err != nil {
			return err
		}
		var storedTimezone, storedDate string
		var storedComplete bool
		if err := db.QueryRow(ctx, `SELECT usage_timezone,business_date::text,complete FROM dashboard_upstream_key_cost_runs WHERE id=$1 AND user_id=$2 AND admin_account_id=$3`, run.ID, run.UserID, run.AdminAccountID).Scan(&storedTimezone, &storedDate, &storedComplete); err != nil {
			return err
		}
		if storedTimezone != run.UsageTimezone || storedDate != run.BusinessDate || storedComplete != run.Complete {
			return errors.New("这个刷新请求已保存了旧费用记录，不能覆盖或视为新加坡已核对费用；请再次点击“刷新账号统计”创建新请求，不会修改主站。")
		}

		for _, item := range run.Items {
			if item.UserID != run.UserID || item.AdminAccountID != run.AdminAccountID || item.RunID != run.ID || item.SiteID != run.SiteID {
				return errors.New("key cost item workspace mismatch")
			}
			if _, err := db.Exec(ctx, `
				INSERT INTO dashboard_upstream_key_daily_costs (
					run_id,user_id,admin_account_id,business_date,site_id,key_id,key_name,
					raw_amount_micros,adjusted_cost_cents,status,observed_at
				) VALUES ($1,$2,$3,$4::date,$5,$6,$7,$8,$9,$10,$11)
				ON CONFLICT (run_id,key_id) DO NOTHING
			`, item.RunID, item.UserID, item.AdminAccountID, item.BusinessDate, item.SiteID,
				item.KeyID, item.KeyName, item.RawAmountMicros, item.AdjustedCostCents, item.Status, item.ObservedAt); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *MetricsRepository) AccountCostComponentsForDate(ctx context.Context, userID, adminAccountID, date string, currentDates ...string) (AccountCostComponents, error) {
	currentDate := accountQueryCurrentDate(currentDates)
	return r.accountCostComponentsForDate(ctx, r.db, userID, adminAccountID, date, "", true, currentDate)
}

func (r *MetricsRepository) AccountCostComponentsForSnapshotRun(ctx context.Context, userID, adminAccountID, date, snapshotRunID string, currentDates ...string) (AccountCostComponents, error) {
	currentDate := accountQueryCurrentDate(currentDates)
	return r.accountCostComponentsForDate(ctx, r.db, userID, adminAccountID, date, snapshotRunID, false, currentDate)
}

func (r *MetricsRepository) AccountCostComponentsFromKeySnapshot(ctx context.Context, userID, adminAccountID, date string, keys upstream.KeyUsageForDateResult) (AccountCostComponents, error) {
	components := AccountCostComponents{LiveKeySnapshot: true}
	if err := r.db.QueryRow(ctx, `SELECT COALESCE(sum(amount_cents),0) FROM dashboard_additional_costs WHERE user_id=$1 AND admin_account_id=$2 AND business_date=$3::date AND type=$4`, userID, adminAccountID, date, AdditionalCostAccountPurchase).Scan(&components.AccountPurchaseCostCents); err != nil {
		return components, err
	}
	var replacementLinks int
	if err := r.db.QueryRow(ctx, `SELECT count(DISTINCT(link.upstream_site_id,link.upstream_key_id)) FROM dashboard_account_links link JOIN dashboard_account_assets asset ON asset.id=link.account_asset_id AND asset.user_id=link.user_id AND asset.admin_account_id=link.admin_account_id WHERE link.user_id=$1 AND link.admin_account_id=$2 AND asset.accounting_mode=$4 AND link.effective_from<=$3::date AND (link.effective_to IS NULL OR link.effective_to>=$3::date)`, userID, adminAccountID, date, AccountingModeReplace).Scan(&replacementLinks); err != nil {
		return components, err
	}
	components.RequiresReplacementDeduction = replacementLinks > 0
	if !components.RequiresReplacementDeduction || keys.BusinessDate != date {
		return components, nil
	}
	costByKey := make(map[string]int64)
	for _, site := range keys.Sites {
		if !site.Complete || site.Status == "missing" || site.Timezone != businesstime.Timezone || site.ConsumeDate != date {
			continue
		}
		for _, item := range site.Items {
			if item.Merged {
				continue
			}
			costByKey[directProfitKey(site.SiteID, item.KeyID)] = cents(item.TodayAmount)
		}
	}
	rows, err := r.db.Query(ctx, `
 SELECT DISTINCT link.upstream_site_id,link.upstream_key_id
 FROM dashboard_account_links link
 JOIN dashboard_account_assets asset ON asset.id=link.account_asset_id AND asset.user_id=link.user_id AND asset.admin_account_id=link.admin_account_id
 JOIN real_connections live ON live.id=link.connection_id AND live.user_id=link.user_id AND live.workspace_admin_account_id=link.admin_account_id
  AND live.upstream_site_id=link.upstream_site_id AND live.upstream_key_id=link.upstream_key_id AND live.admin_account_id=link.scope_admin_account_id
  AND live.status='active' AND jsonb_array_length(live.own_group_ids)=1 AND live.own_group_ids->>0=link.own_group_id
 WHERE link.user_id=$1 AND link.admin_account_id=$2 AND asset.accounting_mode=$4
  AND link.effective_from<=$3::date AND (link.effective_to IS NULL OR link.effective_to>=$3::date)
  AND NOT EXISTS(SELECT 1 FROM real_connections other
   WHERE other.user_id=live.user_id AND other.workspace_admin_account_id=live.workspace_admin_account_id AND other.id<>live.id AND other.status='active' AND jsonb_array_length(other.own_group_ids)=1
    AND ((other.upstream_site_id=live.upstream_site_id AND other.upstream_key_id=live.upstream_key_id) OR (other.admin_account_id=live.admin_account_id AND other.own_group_ids->>0=live.own_group_ids->>0)))`, userID, adminAccountID, date, AccountingModeReplace)
	if err != nil {
		return components, err
	}
	defer rows.Close()
	var deduction int64
	matched := 0
	available := true
	for rows.Next() {
		var siteID, keyID string
		if err := rows.Scan(&siteID, &keyID); err != nil {
			return components, err
		}
		matched++
		amount, ok := costByKey[directProfitKey(siteID, keyID)]
		if !ok {
			available = false
			continue
		}
		deduction += amount
	}
	if err := rows.Err(); err != nil {
		return components, err
	}
	if matched == replacementLinks && available {
		components.ReplacementDeductionCents = &deduction
	}
	return components, nil
}

func (r *MetricsRepository) accountCostComponentsForDate(ctx context.Context, db metricsDB, userID, adminAccountID, date, requiredSnapshotRunID string, allowLatest bool, currentDate string) (AccountCostComponents, error) {
	var components AccountCostComponents
	if err := db.QueryRow(ctx, `
		SELECT COALESCE(sum(amount_cents),0) FROM dashboard_additional_costs
		WHERE user_id=$1 AND admin_account_id=$2 AND business_date=$3::date AND type=$4
	`, userID, adminAccountID, date, AdditionalCostAccountPurchase).Scan(&components.AccountPurchaseCostCents); err != nil {
		return AccountCostComponents{}, err
	}
	var replacementLinks int
	if err := db.QueryRow(ctx, `
		SELECT count(DISTINCT (link.upstream_site_id,link.upstream_key_id)) FROM dashboard_account_links link
		JOIN dashboard_account_assets asset
		  ON asset.id=link.account_asset_id AND asset.user_id=link.user_id AND asset.admin_account_id=link.admin_account_id
		WHERE link.user_id=$1 AND link.admin_account_id=$2 AND asset.accounting_mode=$4
		  AND link.effective_from <= $3::date AND (link.effective_to IS NULL OR link.effective_to >= $3::date)
	`, userID, adminAccountID, date, AccountingModeReplace).Scan(&replacementLinks); err != nil {
		return AccountCostComponents{}, err
	}
	components.RequiresReplacementDeduction = replacementLinks > 0
	if !components.RequiresReplacementDeduction {
		return components, nil
	}
	var reconciled int64
	err := db.QueryRow(ctx, `
		SELECT snapshot_run_id,COALESCE(sum(site_total_cents),0),count(*)::int
		FROM dashboard_upstream_key_cost_runs
		WHERE user_id=$1 AND admin_account_id=$2 AND business_date=$3::date
		  AND ($5 OR snapshot_run_id=$4)
		GROUP BY snapshot_run_id
		HAVING bool_and(complete AND (NULLIF($6::text,'')::date IS DISTINCT FROM $3::date OR usage_timezone=$7))
		ORDER BY max(observed_at) DESC,max(created_at) DESC,snapshot_run_id DESC LIMIT 1
	`, userID, adminAccountID, date, requiredSnapshotRunID, allowLatest, currentDate, businesstime.Timezone).Scan(&components.SnapshotRunID, &reconciled, &components.ReconciledSiteCount)
	if errors.Is(err, pgx.ErrNoRows) {
		return components, nil
	}
	if err != nil {
		return AccountCostComponents{}, err
	}
	components.ReconciledUpstreamDirectCostCents = &reconciled
	rows, err := db.Query(ctx, `
		SELECT matched.adjusted_cost_cents FROM (
		SELECT DISTINCT ON (link.upstream_site_id,link.upstream_key_id)
		       link.upstream_site_id,link.upstream_key_id,latest.adjusted_cost_cents
		FROM dashboard_account_links link
		JOIN dashboard_account_assets asset
		  ON asset.id=link.account_asset_id AND asset.user_id=link.user_id AND asset.admin_account_id=link.admin_account_id
		JOIN real_connections live
		  ON live.id=link.connection_id AND live.user_id=link.user_id
		 AND live.workspace_admin_account_id=link.admin_account_id
		 AND live.upstream_site_id=link.upstream_site_id AND live.upstream_key_id=link.upstream_key_id
		 AND live.admin_account_id=link.scope_admin_account_id
		 AND live.status='active' AND jsonb_array_length(live.own_group_ids)=1
		 AND live.own_group_ids->>0=link.own_group_id
		LEFT JOIN LATERAL (
			SELECT key_cost.adjusted_cost_cents
			FROM dashboard_upstream_key_cost_runs run
			JOIN dashboard_upstream_key_daily_costs key_cost
			  ON key_cost.run_id=run.id AND key_cost.user_id=run.user_id AND key_cost.admin_account_id=run.admin_account_id
			WHERE run.user_id=link.user_id AND run.admin_account_id=link.admin_account_id
			  AND run.business_date=$3::date AND run.site_id=link.upstream_site_id AND run.complete=true
			  AND run.snapshot_run_id=$5 AND (NULLIF($6::text,'')::date IS DISTINCT FROM $3::date OR run.usage_timezone=$7)
			  AND key_cost.key_id=link.upstream_key_id
			  AND key_cost.status IN ('ok','')
			ORDER BY run.observed_at DESC,run.created_at DESC,run.id DESC LIMIT 1
		) latest ON true
		WHERE link.user_id=$1 AND link.admin_account_id=$2 AND asset.accounting_mode=$4
		  AND link.effective_from <= $3::date AND (link.effective_to IS NULL OR link.effective_to >= $3::date)
		  AND NOT EXISTS (
			SELECT 1 FROM real_connections other
			WHERE other.user_id=live.user_id AND other.workspace_admin_account_id=live.workspace_admin_account_id
			  AND other.id<>live.id AND other.status='active' AND jsonb_array_length(other.own_group_ids)=1
			  AND ((other.upstream_site_id=live.upstream_site_id AND other.upstream_key_id=live.upstream_key_id)
			    OR (other.admin_account_id=live.admin_account_id AND other.own_group_ids->>0=live.own_group_ids->>0))
		  )
		ORDER BY link.upstream_site_id,link.upstream_key_id,link.id
		) matched
	`, userID, adminAccountID, date, AccountingModeReplace, components.SnapshotRunID, currentDate, businesstime.Timezone)
	if err != nil {
		return AccountCostComponents{}, err
	}
	defer rows.Close()
	var deduction int64
	matchedLinks := 0
	available := true
	for rows.Next() {
		matchedLinks++
		var amount *int64
		if err := rows.Scan(&amount); err != nil {
			return AccountCostComponents{}, err
		}
		if amount == nil {
			available = false
			continue
		}
		deduction += *amount
	}
	if err := rows.Err(); err != nil {
		return AccountCostComponents{}, err
	}
	if matchedLinks != replacementLinks {
		available = false
	}
	if components.RequiresReplacementDeduction && available {
		components.ReplacementDeductionCents = &deduction
	}
	return components, nil
}

func accountQueryCurrentDate(dates []string) string {
	if len(dates) > 0 {
		return dates[0]
	}
	return ""
}
func usableAccountRunForDate(runs []UpstreamKeyCostRun, userID, workspace, date, currentDate string) bool {
	if len(runs) == 0 {
		return false
	}
	runID := runs[0].SnapshotRunID
	if runID == "" {
		return false
	}
	seen := map[string]bool{}
	for _, run := range runs {
		if run.UserID != userID || run.AdminAccountID != workspace || run.BusinessDate != date || run.SnapshotRunID != runID || run.SiteID == "" || seen[run.SiteID] || !run.Complete || currentDate == date && run.UsageTimezone != businesstime.Timezone {
			return false
		}
		seen[run.SiteID] = true
	}
	return true
}

type accountCurrentDateContextKey struct{}

func withAccountCurrentDate(ctx context.Context, date string) context.Context {
	return context.WithValue(ctx, accountCurrentDateContextKey{}, date)
}
func accountCurrentDateFromContext(ctx context.Context) string {
	date, _ := ctx.Value(accountCurrentDateContextKey{}).(string)
	return date
}
