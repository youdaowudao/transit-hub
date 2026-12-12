package notifications

import (
	"context"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type rateReport struct {
	rateSettingsResponse
	Date  string     `json:"date"`
	Slots []rateSlot `json:"slots"`
	Items []rateItem `json:"items"`
}

type rateItem struct {
	ID           string     `json:"id"`
	SubjectID    string     `json:"subjectId"`
	Level        Level      `json:"level"`
	ReadAt       *time.Time `json:"readAt"`
	CreatedAt    time.Time  `json:"createdAt"`
	DiscoveredAt time.Time  `json:"discoveredAt"`
	SiteName     string     `json:"siteName"`
	GroupName    string     `json:"groupName"`
	Basis        string     `json:"basis"`
	Before       *float64   `json:"before"`
	After        *float64   `json:"after"`
	Unit         string     `json:"unit"`
	Direction    string     `json:"direction"`
	Percent      *float64   `json:"percent"`
}

func rateNumber(value string) *float64 {
	n, err := strconv.ParseFloat(value, 64)
	if err != nil || n < 0 || math.IsNaN(n) || math.IsInf(n, 0) {
		return nil
	}
	return &n
}

func rateReportItem(n Notice) rateItem {
	const missing = "资料不全，请看原通知"
	result := rateItem{ID: n.ID, SubjectID: n.SubjectID, Level: n.Level, ReadAt: n.ReadAt, CreatedAt: n.CreatedAt, DiscoveredAt: n.DiscoveredAt, Unit: "unknown", Direction: "unknown"}
	var before, after *float64
	for _, field := range n.Content.Details {
		switch field.Label {
		case "网站":
			result.SiteName = field.Value
		case "分组":
			result.GroupName = field.Value
		case "接入判断":
			result.Basis = field.Value
		case "变动前成本":
			result.Before = rateNumber(field.Value)
		case "变动后成本":
			result.After = rateNumber(field.Value)
		case "上游倍率":
			if raw, ok := strings.CutSuffix(field.Value, "×"); ok {
				if a, b, found := strings.Cut(raw, "×变为"); found {
					before, after = rateNumber(a), rateNumber(b)
				}
			}
		}
	}
	if result.SiteName == "" {
		result.SiteName = missing
	}
	if result.GroupName == "" {
		result.GroupName = missing
	}
	if result.Basis == "" {
		result.Basis = missing
	}
	if result.Before != nil && result.After != nil {
		result.Unit = "cost"
	} else if before != nil && after != nil {
		result.Before, result.After = before, after
		result.Unit = "raw"
	} else {
		result.Before, result.After = nil, nil
	}
	if before != nil && after != nil && *before != *after {
		result.Direction = "up"
		if *before > *after {
			result.Direction = "down"
		}
		if *before > 0 {
			percent := (*after - *before) / *before * 100
			if !math.IsInf(percent, 0) {
				result.Percent = &percent
			}
		}
	}
	return result
}

func (s *Service) rateReports(ctx context.Context, user, ws string, date string, hasDate bool) (rateReport, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tx, err := s.repository.beginRead(ctx, user, ws)
	if err != nil {
		return rateReport{}, err
	}
	defer tx.Rollback(ctx)
	prefs, err := readPreference(ctx, tx, user, ws)
	if err != nil {
		return rateReport{}, storageFailure(ws, "读取当前工作区的涨跌报表时间", err)
	}
	if prefs.RateSchedule == nil {
		return rateReport{}, requestFailure(http.StatusServiceUnavailable, ws, "报表时间暂时无法读取", "已保存的时间或间隔超出范围，本次没有展示记录", "请重新加载站内通知设置", true)
	}
	now := *prefs.ServerTime
	day := rateMidnight(now)
	if hasDate {
		day, err = time.ParseInLocation(time.DateOnly, date, rateZone)
		if err != nil || day.Year() < 1 || day.After(now) {
			return rateReport{}, invalidRequest(ws, "涨跌报表日期无效，请按年-月-日填写新加坡时间今天或更早的日期")
		}
	}
	slots, from := rateReportSlots(day, *prefs.RateSchedule, now)
	until := day.AddDate(0, 0, 1)
	if now.Before(until) {
		until = now
	}
	result := rateReport{
		rateSettingsResponse: rateSettingsResponse{WorkspaceAdminAccountID: ws, RateSchedule: prefs.RateSchedule, ServerTime: now},
		Date:                 day.Format(time.DateOnly), Slots: slots, Items: []rateItem{},
	}
	rows, err := tx.Query(ctx, `SELECT `+noticeColumns+` FROM site_notifications n
 WHERE n.user_id=$1 AND n.admin_account_id=$2 AND n.kind='upstream.group_rate_changed'
 AND n.created_at >= $3 AND n.created_at < $4 ORDER BY n.created_at DESC,n.id DESC`, user, ws, from, until)
	if err != nil {
		return rateReport{}, storageFailure(ws, "读取"+result.Date+"涨跌记录", err)
	}
	defer rows.Close()
	for rows.Next() {
		n, err := scanNotice(rows)
		if err != nil {
			return rateReport{}, storageFailure(ws, "核对"+result.Date+"涨跌记录内容", err)
		}
		result.Items = append(result.Items, rateReportItem(n))
	}
	if err = rows.Err(); err != nil {
		return rateReport{}, storageFailure(ws, "读取"+result.Date+"全部涨跌记录", err)
	}
	if err = tx.Commit(ctx); err != nil {
		return rateReport{}, storageFailure(ws, "完成"+result.Date+"涨跌记录读取", err)
	}
	return result, nil
}
