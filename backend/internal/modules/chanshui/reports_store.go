package chanshui

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Report struct {
	ReportID    string    `json:"reportId"`
	AccountName string    `json:"accountName"`
	Model       string    `json:"model"`
	CreatedAt   time.Time `json:"createdAt"`

	Owner           Owner  `json:"-"`
	TargetID        string `json:"-"`
	AccountID       string `json:"-"`
	GroupID         string `json:"-"`
	BaseURL         string `json:"-"`
	Protocol        string `json:"-"`
	ContextProtocol string `json:"-"`
}

type reportRepository interface {
	save(context.Context, Report) error
	list(context.Context, string) ([]Report, error)
	get(context.Context, string, string) (Report, error)
}

type pgReports struct{ db *pgxpool.Pool }

func (s *Service) SetReportDB(db *pgxpool.Pool) {
	if db != nil {
		s.reports = pgReports{db}
	}
}

func (p pgReports) save(ctx context.Context, r Report) error {
	return pgx.BeginFunc(ctx, p.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM chanshui_tasks WHERE created_at < now() - INTERVAL '30 days'`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO chanshui_tasks
            (report_id, workspace_id, user_id, target_id, account_id, account_name, group_id, model, base_url, protocol, context_protocol, created_at)
            VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
			r.ReportID, r.Owner.WorkspaceID, r.Owner.UserID, r.TargetID, r.AccountID, r.AccountName, r.GroupID, r.Model, r.BaseURL, r.Protocol, r.ContextProtocol, r.CreatedAt)
		return err
	})
}

func (p pgReports) list(ctx context.Context, user string) ([]Report, error) {
	rows, err := p.db.Query(ctx, `SELECT report_id, account_name, model, created_at
        FROM chanshui_tasks WHERE user_id = $1 AND created_at >= now() - INTERVAL '30 days'
        ORDER BY created_at DESC, report_id`, user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	reports := []Report{}
	for rows.Next() {
		var r Report
		if err := rows.Scan(&r.ReportID, &r.AccountName, &r.Model, &r.CreatedAt); err != nil {
			return nil, err
		}
		reports = append(reports, r)
	}
	return reports, rows.Err()
}

func (p pgReports) get(ctx context.Context, user, id string) (Report, error) {
	var r Report
	err := p.db.QueryRow(ctx, `SELECT report_id, workspace_id, user_id, target_id, account_id, account_name, group_id, model, base_url, protocol, context_protocol, created_at
        FROM chanshui_tasks WHERE user_id = $1 AND report_id = $2 AND created_at >= now() - INTERVAL '30 days'`, user, id).
		Scan(&r.ReportID, &r.Owner.WorkspaceID, &r.Owner.UserID, &r.TargetID, &r.AccountID, &r.AccountName, &r.GroupID, &r.Model, &r.BaseURL, &r.Protocol, &r.ContextProtocol, &r.CreatedAt)
	return r, err
}

func (p pgReports) listWorkspace(ctx context.Context, owner Owner, from, to time.Time) ([]Report, error) {
	rows, err := p.db.Query(ctx, `SELECT report_id, account_name, model, created_at
        FROM chanshui_tasks WHERE user_id=$1 AND workspace_id=$2 AND created_at >= now() - INTERVAL '30 days'
        AND created_at >= $3 AND created_at < $4 ORDER BY created_at DESC, report_id`, owner.UserID, owner.WorkspaceID, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	reports := []Report{}
	for rows.Next() {
		var report Report
		if err := rows.Scan(&report.ReportID, &report.AccountName, &report.Model, &report.CreatedAt); err != nil {
			return nil, err
		}
		reports = append(reports, report)
	}
	return reports, rows.Err()
}
