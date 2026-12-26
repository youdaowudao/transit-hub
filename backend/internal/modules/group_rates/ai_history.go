package group_rates

import (
	"context"
	"errors"
	"math"
	"strings"
	"time"
)

var ErrAIHistoryAmbiguous = errors.New("本站存在多个同名历史分组，请改用准确的分组编号")

// AIHistoryQuery is scoped to one existing site's group history. No upstream
// request or snapshot update is performed.
type AIHistoryQuery struct {
	SiteID, GroupID, GroupName string
	From, To                   time.Time
	Page, PageSize             int
}

type AIHistoryRow struct {
	ID                       string     `json:"id"`
	SiteID                   string     `json:"siteId"`
	SiteName                 string     `json:"siteName,omitempty"`
	GroupID                  string     `json:"groupId,omitempty"`
	GroupName                string     `json:"groupName,omitempty"`
	Platform                 string     `json:"platform"`
	Multiplier               float64    `json:"multiplier"`
	PreviousMultiplier       *float64   `json:"previousMultiplier"`
	FirstRecordedAt          time.Time  `json:"firstRecordedAt"`
	LastConfirmedAt          *time.Time `json:"lastConfirmedAt"`
	PreviousLastConfirmedAt  *time.Time `json:"previousLastConfirmedAt"`
	RecordedUpdatedAt        *time.Time `json:"recordedUpdatedAt"`
	Deleted                  bool       `json:"deleted"`
	CurrentRechargeRate      *float64   `json:"currentRechargeRate"`
	CurrentCostRateReference *float64   `json:"currentCostRateReference"`
}

type AIHistoryPage struct {
	Items    []AIHistoryRow `json:"items"`
	Page     int            `json:"page"`
	PageSize int            `json:"pageSize"`
	HasMore  bool           `json:"hasMore"`
	NextPage *int           `json:"nextPage"`
}

func (s *Service) AIHistory(ctx context.Context, userID, workspaceID string, q AIHistoryQuery) (AIHistoryPage, error) {
	result := AIHistoryPage{Items: []AIHistoryRow{}, Page: q.Page, PageSize: q.PageSize}
	if strings.TrimSpace(userID) == "" || strings.TrimSpace(workspaceID) == "" || q.SiteID == "" ||
		(q.GroupID == "") == (q.GroupName == "") || !q.From.Before(q.To) ||
		q.Page < 1 || q.Page > 1000000 || q.PageSize < 1 || q.PageSize > 100 {
		return result, errors.New("请指定当前工作区的网站、准确分组、有效时间范围和页码")
	}
	if q.GroupID == "" {
		// A name can identify a legacy name-only group or one stable ID, but
		// must never silently merge two distinct groups that shared a name.
		rows, err := s.repository.db.Query(ctx, `SELECT DISTINCT group_id FROM group_rate_snapshots
			WHERE user_id=$1 AND admin_account_id=$2 AND site_id=$3 AND group_name=$4 LIMIT 2`,
			userID, workspaceID, q.SiteID, q.GroupName)
		if err != nil {
			return result, err
		}
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return result, err
			}
			ids = append(ids, id)
		}
		err = rows.Err()
		rows.Close()
		if err != nil || len(ids) == 0 {
			return result, err
		}
		if len(ids) != 1 {
			return result, ErrAIHistoryAmbiguous
		}
		q.GroupID = ids[0]
	}

	// Compute the preceding snapshot before restricting the time window or
	// page so the first transition has the correct preceding multiplier.
	// Older MarkDeleted calls overwrote last_seen_at with deletion time.
	rows, err := s.repository.db.Query(ctx, `
		WITH history AS (
			SELECT id,site_id,site_name,group_id,group_name,platform,multiplier,deleted,created_at,last_seen_at,
				CASE WHEN NOT deleted THEN last_seen_at END AS confirmed_at,
				LEAD(CASE WHEN end_reason='' THEN multiplier END) OVER w AS previous_multiplier,
				LEAD(CASE WHEN NOT deleted THEN last_seen_at END) OVER w AS previous_confirmed_at
			FROM group_rate_snapshots
			WHERE user_id=$1 AND admin_account_id=$2 AND site_id=$3
				AND (($4<>'' AND group_id=$4) OR ($4='' AND group_id='' AND group_name=$5))
			WINDOW w AS (ORDER BY created_at DESC,id DESC)
		)
		SELECT h.id,h.site_id,h.site_name,h.group_id,h.group_name,h.platform,h.multiplier,
			h.previous_multiplier,h.created_at,h.confirmed_at,h.previous_confirmed_at,h.last_seen_at,h.deleted,
			s.recharge_rate
		FROM history h LEFT JOIN upstream_sites s
			ON s.user_id=$1 AND s.admin_account_id=$2 AND s.id=h.site_id
		WHERE h.created_at<$7 AND GREATEST(h.created_at,COALESCE(h.last_seen_at,h.created_at)) >= $6
		ORDER BY h.created_at DESC,h.id DESC LIMIT $8 OFFSET $9`,
		userID, workspaceID, q.SiteID, q.GroupID, q.GroupName, q.From, q.To, q.PageSize+1, (q.Page-1)*q.PageSize)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	for rows.Next() {
		var row AIHistoryRow
		if err := rows.Scan(&row.ID, &row.SiteID, &row.SiteName, &row.GroupID, &row.GroupName, &row.Platform,
			&row.Multiplier, &row.PreviousMultiplier, &row.FirstRecordedAt, &row.LastConfirmedAt,
			&row.PreviousLastConfirmedAt, &row.RecordedUpdatedAt, &row.Deleted, &row.CurrentRechargeRate); err != nil {
			return AIHistoryPage{}, err
		}
		if math.IsNaN(row.Multiplier) || math.IsInf(row.Multiplier, 0) ||
			row.PreviousMultiplier != nil && (math.IsNaN(*row.PreviousMultiplier) || math.IsInf(*row.PreviousMultiplier, 0)) {
			return AIHistoryPage{}, errors.New("已保存倍率无效，请核查站点倍率记录")
		}
		if row.CurrentRechargeRate != nil {
			rate := *row.CurrentRechargeRate
			if rate <= 0 || math.IsNaN(rate) || math.IsInf(rate, 0) {
				row.CurrentRechargeRate = nil
			} else if reference := row.Multiplier * rate; !math.IsInf(reference, 0) && !math.IsNaN(reference) {
				row.CurrentCostRateReference = &reference
			}
		}
		result.Items = append(result.Items, row)
	}
	if err := rows.Err(); err != nil {
		return AIHistoryPage{}, err
	}
	if len(result.Items) > q.PageSize {
		result.Items = result.Items[:q.PageSize]
		result.HasMore = true
		next := q.Page + 1
		result.NextPage = &next
	}
	return result, nil
}
