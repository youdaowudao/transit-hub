package dashboard

import (
	"context"
	"strings"
	"time"

	"transithub/backend/internal/modules/my_sites"
	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/businesstime"
)

// realGroupUsageToday only reads the main platform's authoritative group
// revenue. It never waits for connection or upstream-key profit reads.
func (s *MetricsService) realGroupUsageToday(ctx context.Context, userID, adminAccountID string, session upstream.Session, date string) (GroupUsageTodayResponse, error) {
	groups, err := s.platform.FetchAdminAllGroups(session)
	if err != nil {
		return s.cachedGroupRevenue(ctx, userID, adminAccountID, date, err)
	}

	stats, err := s.platform.FetchSub2APIAdminGroupDailyStatsByIDForDate(session, date)
	if err != nil {
		return s.cachedGroupRevenue(ctx, userID, adminAccountID, date, err)
	}
	revenueStats := make([]groupRevenueStat, 0, len(stats))
	for _, stat := range stats {
		revenueStats = append(revenueStats, groupRevenueStat{GroupID: stat.GroupID, GroupName: stat.GroupName, Revenue: stat.TodayActualCost})
	}
	items := mergeGroupRevenue(groups, revenueStats)
	totalRevenue := sumGroupRevenue(items)
	s.saveGroupRevenueCache(ctx, userID, adminAccountID, items)
	return GroupUsageTodayResponse{
		Date:         date,
		Total:        totalRevenue,
		TotalRevenue: totalRevenue,
		Groups:       items,
	}, nil
}

func (s *MetricsService) cachedGroupRevenue(ctx context.Context, userID, adminAccountID, date string, cause error) (GroupUsageTodayResponse, error) {
	if s.metricsRepo == nil {
		return GroupUsageTodayResponse{}, cause
	}
	cached, err := s.metricsRepo.ListGroupMetricCache(ctx, userID, adminAccountID, "revenue")
	if err != nil || len(cached) == 0 {
		return GroupUsageTodayResponse{}, cause
	}
	items := make([]GroupUsageTodayItem, 0, len(cached))
	var fallbackAt *time.Time
	for _, item := range cached {
		if item.TodayRevenue == nil || businesstime.DateAt(item.ObservedAt) != date {
			continue
		}
		revenue := *item.TodayRevenue
		items = append(items, GroupUsageTodayItem{
			GroupID: item.GroupID, GroupName: item.GroupName,
			TodayAmount: revenue, TodayRevenue: revenue,
		})
		if fallbackAt == nil || item.ObservedAt.Before(*fallbackAt) {
			observedAt := item.ObservedAt
			fallbackAt = &observedAt
		}
	}
	if len(items) == 0 {
		return GroupUsageTodayResponse{}, cause
	}
	totalRevenue := sumGroupRevenue(items)
	return GroupUsageTodayResponse{
		Date: date, Total: totalRevenue, TotalRevenue: totalRevenue,
		Groups: items, Fallback: true, FallbackAt: fallbackAt,
	}, nil
}

func (s *MetricsService) saveGroupRevenueCache(ctx context.Context, userID, adminAccountID string, groups []GroupUsageTodayItem) {
	if s.metricsRepo == nil {
		return
	}
	now := s.currentTime()
	items := make([]GroupMetricCacheItem, 0, len(groups))
	for _, group := range groups {
		revenue := group.TodayRevenue
		items = append(items, GroupMetricCacheItem{
			MetricType: "revenue", GroupID: group.GroupID, GroupName: group.GroupName,
			TodayRevenue: &revenue, ObservedAt: now,
		})
	}
	_ = s.metricsRepo.SaveGroupMetricCache(ctx, userID, adminAccountID, items)
}

func uniqueDirectProfitConnections(connections []my_sites.RealConnection) []my_sites.RealConnection {
	keyCounts := make(map[string]int)
	scopeCounts := make(map[string]int)
	for _, connection := range connections {
		if strings.TrimSpace(connection.Status) != "active" || len(normalizedDirectGroupIDs(connection.OwnGroupIDs)) != 1 {
			continue
		}
		key := directProfitKey(connection.UpstreamSiteID, connection.UpstreamKeyID)
		scope := strings.TrimSpace(connection.AdminAccountID) + "\x00" + normalizedDirectGroupIDs(connection.OwnGroupIDs)[0]
		if key == "\x00" || strings.TrimSpace(connection.AdminAccountID) == "" {
			continue
		}
		keyCounts[key]++
		scopeCounts[scope]++
	}
	result := make([]my_sites.RealConnection, 0, len(connections))
	for _, connection := range connections {
		groupIDs := normalizedDirectGroupIDs(connection.OwnGroupIDs)
		if strings.TrimSpace(connection.Status) != "active" || len(groupIDs) != 1 || strings.TrimSpace(connection.AdminAccountID) == "" {
			continue
		}
		key := directProfitKey(connection.UpstreamSiteID, connection.UpstreamKeyID)
		scope := strings.TrimSpace(connection.AdminAccountID) + "\x00" + groupIDs[0]
		if keyCounts[key] != 1 || scopeCounts[scope] != 1 {
			continue
		}
		connection.OwnGroupIDs = groupIDs
		result = append(result, connection)
	}
	return result
}

func normalizedDirectGroupIDs(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, exists := seen[value]; exists {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	return result
}

func directProfitKey(siteID, keyID string) string {
	return strings.TrimSpace(siteID) + "\x00" + strings.TrimSpace(keyID)
}

// groupRevenueStat 是主站某个分组今天的实收。
type groupRevenueStat struct {
	GroupID   string
	GroupName string
	Revenue   float64
}

// mergeGroupRevenue 把主站分组清单和今天的分组实收合并成一张表：清单里的分组即使没有用量也列出，
// 只在用量里出现的分组（包括 group_id=0 的“未设置分组”）按它自己的名称补上。每个分组只出现一次，
// 营收模式和分组利润共用这一段，保证两处的分组营收一致。
func mergeGroupRevenue(groups []upstream.AdminGroupInfo, stats []groupRevenueStat) []GroupUsageTodayItem {
	groupByID := make(map[string]upstream.AdminGroupInfo, len(groups))
	groupOrder := make([]string, 0, len(groups))
	for _, group := range groups {
		groupID := strings.TrimSpace(group.ID)
		if groupID == "" {
			continue
		}
		if _, exists := groupByID[groupID]; !exists {
			groupOrder = append(groupOrder, groupID)
		}
		groupByID[groupID] = group
	}
	revenueByGroup := make(map[string]float64, len(groupOrder)+len(stats))
	for _, groupID := range groupOrder {
		revenueByGroup[groupID] = 0
	}
	for _, stat := range stats {
		groupID := strings.TrimSpace(stat.GroupID)
		if groupID == "" {
			continue
		}
		if _, exists := groupByID[groupID]; !exists {
			groupByID[groupID] = upstream.AdminGroupInfo{ID: groupID, Name: strings.TrimSpace(stat.GroupName)}
			groupOrder = append(groupOrder, groupID)
		}
		revenueByGroup[groupID] += stat.Revenue
	}
	return realGroupRevenueItems(groupOrder, groupByID, revenueByGroup)
}

func realGroupRevenueItems(groupOrder []string, groupByID map[string]upstream.AdminGroupInfo, revenueByGroup map[string]float64) []GroupUsageTodayItem {
	items := make([]GroupUsageTodayItem, 0, len(groupOrder))
	for _, groupID := range groupOrder {
		group := groupByID[groupID]
		revenue := revenueByGroup[groupID]
		items = append(items, GroupUsageTodayItem{
			GroupID:      groupID,
			GroupName:    strings.TrimSpace(group.Name),
			TodayAmount:  revenue,
			TodayRevenue: revenue,
		})
	}
	return items
}

func sumGroupRevenue(groups []GroupUsageTodayItem) float64 {
	var total float64
	for _, group := range groups {
		total += group.TodayRevenue
	}
	return total
}
