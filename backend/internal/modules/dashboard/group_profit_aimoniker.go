package dashboard

import (
	"math"
	"time"

	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/businesstime"
)

// The group samples are already converted at the current recharge rate by
// ListSitesForWorkspace. Only one complete round may be used as a whole.
func aimonikerGroupSource(site siteCostUse, snapshot upstream.KeyUsageSiteResult, resultDate, date string) shareSource {
	if site.State != siteCostFresh || resultDate != date {
		return shareSource{}
	}
	direct := aimonikerKeyAmounts(site, snapshot, resultDate, date)
	if groups, ok := balancedGroupAmounts(site, date); ok {
		if direct.usable() && agreesWithGroupAmounts(direct, groups) {
			return direct
		}
		source := shareSource{Kind: shareSourceGroup, Total: *site.Amount}
		byGroup := make(map[string][]string)
		for id, name := range snapshot.AttemptKeyGroups {
			if name == "" {
				return shareSource{}
			}
			byGroup[name] = append(byGroup[name], id)
		}
		for _, group := range groups {
			if *group.TodayCost <= 0 {
				continue
			}
			entry := shareItem{GroupName: group.Name, Weight: *group.TodayCost}
			keys := byGroup[group.Name]
			if len(keys) == 1 {
				entry.KeyID = keys[0]
			} else {
				entry.MemberIDs = keys
			}
			source.Items = append(source.Items, entry)
		}
		return source
	}
	return direct
}

func agreesWithGroupAmounts(direct shareSource, groups []upstream.GroupInfo) bool {
	amounts := make(map[string]float64)
	for _, item := range direct.Items {
		amounts[item.GroupName] += item.Weight
	}
	for _, group := range groups {
		if !sameGroupCost(amounts[group.Name], *group.TodayCost) {
			return false
		}
		delete(amounts, group.Name)
	}
	for _, amount := range amounts {
		if amount > 0 {
			return false
		}
	}
	return true
}

func aimonikerKeyAmounts(site siteCostUse, snapshot upstream.KeyUsageSiteResult, resultDate, date string) shareSource {
	// A fixed cutoff may precede the site total. Keep the verified amounts and
	// leave the later spend unassigned. A retained ratio cannot identify it.
	if !snapshotSiteUsable(snapshot, resultDate, date) || snapshot.Status != "ok" || snapshot.CoverageEnd == nil ||
		businesstime.DateAt(*snapshot.CoverageEnd) != date {
		return shareSource{}
	}
	source := shareFromSnapshot(snapshot, shareSourceToday)
	if source.Total > *site.Amount+1e-9 || snapshot.CollectedRawCost == nil ||
		!sameGroupCost(source.Total, *snapshot.CollectedRawCost*snapshot.RechargeRate) {
		return shareSource{}
	}
	return source
}

func balancedGroupAmounts(site siteCostUse, date string) ([]upstream.GroupInfo, bool) {
	groups := site.aimoniker.Metrics.Groups
	var observed time.Time
	var total float64
	seen := make(map[string]bool)
	for _, group := range groups {
		if group.CostMode != upstream.GroupCostModeExact || !group.CostComplete ||
			group.CostSource != upstream.GroupCostSourceSummary || group.CostObservedAt == nil ||
			businesstime.DateAt(*group.CostObservedAt) != date ||
			(!observed.IsZero() && !observed.Equal(*group.CostObservedAt)) ||
			group.Name == "" || seen[group.Name] || group.TodayCost == nil || *group.TodayCost < 0 ||
			group.SiteReportedCost == nil || group.GroupAttributedCost == nil || group.UnattributedCost == nil ||
			*group.UnattributedCost != 0 || !sameGroupCost(*group.SiteReportedCost, *site.Amount) ||
			!sameGroupCost(*group.GroupAttributedCost, *site.Amount) {
			return nil, false
		}
		seen[group.Name] = true
		observed = *group.CostObservedAt
		total += *group.TodayCost
	}
	return groups, len(groups) > 0 && sameGroupCost(total, *site.Amount)
}

func sameGroupCost(a, b float64) bool {
	return math.Abs(a-b) <= 1e-9
}

func aimonikerKeyCosts(site siteCostUse, source shareSource, connections []poolConnection) ([]keyCost, []unassignedCost) {
	var costs []keyCost
	var pending []unassignedCost
	for _, item := range source.Items {
		if item.Weight <= 0 {
			continue
		}
		if item.KeyID == "" || item.Merged || !singleGroupConnection(site.SiteID, item, connections, source.Kind == shareSourceGroup) {
			ids := item.MemberIDs
			if len(ids) == 0 && item.KeyID != "" {
				ids = []string{item.KeyID}
			}
			pending = append(pending, unassignedCost{SiteName: site.SiteName, GroupName: item.GroupName, KeyIDs: ids, Amount: item.Weight, Reason: "无法唯一确认上游分组、Key 和主站账号的对应关系"})
			continue
		}
		costs = append(costs, keyCost{SiteID: site.SiteID, SiteName: site.SiteName, KeyID: item.KeyID,
			KeyName: item.KeyName, Amount: item.Weight, Estimated: source.Kind == shareSourceGroup || source.Total < *site.Amount-1e-9})
	}
	if remainder := *site.Amount - source.Total; remainder > 1e-9 {
		pending = append(pending, unassignedCost{SiteName: site.SiteName, Amount: remainder, Reason: "站点总额中还有费用缺少可核对的明细"})
	}
	return costs, pending
}

func singleGroupConnection(siteID string, item shareItem, connections []poolConnection, byGroup bool) bool {
	var account string
	for _, connection := range connections {
		if connection.SiteID != siteID {
			continue
		}
		if connection.KeyID != item.KeyID && (!byGroup || connection.UpstreamGroup != item.GroupName) {
			continue
		}
		if connection.KeyID != item.KeyID || connection.UpstreamGroup != item.GroupName ||
			(account != "" && account != connection.AccountID) {
			return false
		}
		account = connection.AccountID
	}
	return account != ""
}
