package dashboard

import (
	"math"
	"testing"
	"time"

	"transithub/backend/internal/modules/my_sites"
	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/businesstime"
)

const poolTestDate = "2031-02-03"

func costSite(id string, amount float64) siteCostUse {
	return siteCostUse{SiteID: id, SiteName: "站点" + id, Amount: ptrFloat64(amount), State: siteCostFresh}
}

func conn(site, key, account, groupID, groupName string) my_sites.RealConnection {
	return my_sites.RealConnection{
		Status: "active", UpstreamSiteID: site, UpstreamKeyID: key, AdminAccountID: account, AdminAccountName: "账号" + account,
		UpstreamGroupID: groupID, UpstreamGroupName: groupName,
	}
}

func snapshotWith(date string, sites ...upstream.KeyUsageSiteResult) upstream.KeyUsageForDateResult {
	return upstream.KeyUsageForDateResult{BusinessDate: date, ExpectedSites: len(sites), Sites: sites}
}

func snapSite(id, status string, collectedAt *time.Time, items ...upstream.KeyUsageTodayItem) upstream.KeyUsageSiteResult {
	return upstream.KeyUsageSiteResult{
		SiteID: id, SiteName: "站点" + id, Status: status, Complete: true, Timezone: businesstime.Timezone,
		ConsumeDate: poolTestDate, CollectedAt: collectedAt, Items: items,
	}
}

func keyItem(key string, amount float64) upstream.KeyUsageTodayItem {
	return upstream.KeyUsageTodayItem{KeyID: key, KeyName: "Key" + key, TodayAmount: amount}
}

func mergedItem(name string, amount float64, members ...string) upstream.KeyUsageTodayItem {
	return upstream.KeyUsageTodayItem{KeyID: members[0], KeyName: name, KeyIDs: members, Merged: true, TodayAmount: amount}
}

// runAllocation 把三步（选比例、算 Key 成本、建池）串起来，供多数用例使用。
func runAllocation(t *testing.T, sites []siteCostUse, snapshot upstream.KeyUsageForDateResult, history map[string][]SiteKeyDayCost, connections []my_sites.RealConnection) (costs []keyCost, unassigned []unassignedCost, pools []*costPool, issues []GroupProfitIssue) {
	t.Helper()
	shares, need := chooseKeyShares(sites, snapshot, poolTestDate, nil)
	if len(need) > 0 {
		if history == nil {
			history = map[string][]SiteKeyDayCost{}
		}
		shares, _ = chooseKeyShares(sites, snapshot, poolTestDate, history)
	}
	normalized := normalizePoolConnections(connections)
	costs, unknown, unassigned, siteIssues := siteKeyCosts(sites, shares, normalized)
	pools, poolIssues := buildCostPools(normalized, costs, unknown)
	return costs, unassigned, pools, append(siteIssues, poolIssues...)
}

func issueKinds(issues []GroupProfitIssue) map[string]int {
	kinds := map[string]int{}
	for _, issue := range issues {
		kinds[issue.Kind]++
	}
	return kinds
}

func approx(a, b float64) bool { return math.Abs(a-b) <= 1e-9 }

func stat(group string, actual, standard float64) upstream.AccountGroupStat {
	return upstream.AccountGroupStat{GroupID: group, GroupName: "分组" + group, ActualCost: actual, StandardCost: standard}
}

func TestPoolOneKeyOneAccountSplitsAcrossGroupsByStandardCost(t *testing.T) {
	sites := []siteCostUse{costSite("s", 100)}
	snap := snapshotWith(poolTestDate, snapSite("s", "ok", nil, keyItem("k1", 100)))
	_, unassigned, pools, issues := runAllocation(t, sites, snap, nil, []my_sites.RealConnection{conn("s", "k1", "10", "u1", "上游分组")})
	if len(pools) != 1 || len(unassigned) != 0 || len(issues) != 0 || !approx(pools[0].Cost, 100) {
		t.Fatalf("pools=%+v unassigned=%+v issues=%+v", pools, unassigned, issues)
	}
	rows, issue := allocatePool(pools[0], map[string][]upstream.AccountGroupStat{"10": {stat("1", 60, 30), stat("2", 40, 10), stat("0", 5, 10)}})
	if issue != nil || len(rows) != 3 {
		t.Fatalf("rows=%+v issue=%+v", rows, issue)
	}
	byGroup := map[string]float64{}
	var sum float64
	for _, row := range rows {
		byGroup[row.GroupID] = row.Cost
		sum += row.Cost
	}
	if !approx(byGroup["1"], 60) || !approx(byGroup["2"], 20) || !approx(byGroup["0"], 20) || !approx(sum, 100) {
		t.Fatalf("by group=%v sum=%v", byGroup, sum)
	}
}

func TestPoolOneKeyManyAccountsShareOnePool(t *testing.T) {
	sites := []siteCostUse{costSite("s", 90)}
	snap := snapshotWith(poolTestDate, snapSite("s", "ok", nil, keyItem("k1", 90)))
	_, _, pools, _ := runAllocation(t, sites, snap, nil, []my_sites.RealConnection{conn("s", "k1", "10", "u", "U"), conn("s", "k1", "20", "u", "U")})
	if len(pools) != 1 || len(pools[0].Accounts) != 2 {
		t.Fatalf("pools=%+v", pools)
	}
	rows, _ := allocatePool(pools[0], map[string][]upstream.AccountGroupStat{"10": {stat("1", 10, 10)}, "20": {stat("1", 20, 20)}})
	costByAccount := map[string]float64{}
	for _, row := range rows {
		costByAccount[row.AccountID] += row.Cost
	}
	if !approx(costByAccount["10"], 30) || !approx(costByAccount["20"], 60) {
		t.Fatalf("costs=%v", costByAccount)
	}
}

func TestPoolOneAccountManyKeysReportsMultiKeyPool(t *testing.T) {
	sites := []siteCostUse{costSite("s", 100)}
	snap := snapshotWith(poolTestDate, snapSite("s", "ok", nil, keyItem("k1", 60), keyItem("k2", 40)))
	_, _, pools, issues := runAllocation(t, sites, snap, nil, []my_sites.RealConnection{conn("s", "k1", "10", "u", "U"), conn("s", "k2", "10", "u", "U")})
	if len(pools) != 1 || len(pools[0].Keys) != 2 || !approx(pools[0].Cost, 100) {
		t.Fatalf("pools=%+v", pools)
	}
	if issueKinds(issues)[issueMultiKeyPool] != 1 {
		t.Fatalf("issues=%+v", issues)
	}
	for _, issue := range issues {
		if issue.Kind == issueMultiKeyPool && (issue.Count != 2 || issue.AccountName != "账号10") {
			t.Fatalf("issue=%+v", issue)
		}
	}
}

// K1 成本 100 只给 A，K2 成本 0 同时给 A 和 B：成本为 0 的 Key 不把 B 连进 A 的池，B 分到的成本必须是 0。
func TestPoolZeroCostKeyDoesNotLinkAccounts(t *testing.T) {
	sites := []siteCostUse{costSite("s", 100)}
	snap := snapshotWith(poolTestDate, snapSite("s", "ok", nil, keyItem("k1", 100), keyItem("k2", 0)))
	_, _, pools, _ := runAllocation(t, sites, snap, nil, []my_sites.RealConnection{
		conn("s", "k1", "1", "u", "U"), conn("s", "k2", "1", "u", "U"), conn("s", "k2", "2", "u", "U"),
	})
	if len(pools) != 1 || len(pools[0].Accounts) != 1 || pools[0].Accounts[0] != "1" {
		t.Fatalf("账号 2 不应进入账号 1 的池：%+v", pools)
	}
	rows, _ := allocatePool(pools[0], map[string][]upstream.AccountGroupStat{"1": {stat("1", 1, 1)}})
	for _, row := range rows {
		if row.AccountID == "2" {
			t.Fatalf("账号 2 分到了成本：%+v", row)
		}
	}
}

func TestPoolMergedItems(t *testing.T) {
	cases := []struct {
		name        string
		connections []my_sites.RealConnection
		assigned    bool
	}{
		{"成员全在同一账号", []my_sites.RealConnection{conn("s", "m1", "1", "u", "U"), conn("s", "m2", "1", "u", "U")}, true},
		{"只登记了一部分成员", []my_sites.RealConnection{conn("s", "m1", "1", "u", "U")}, false},
		{"成员分属两个账号", []my_sites.RealConnection{conn("s", "m1", "1", "u", "U"), conn("s", "m2", "2", "u", "U")}, false},
		{"成员都没有登记", nil, false},
		{"成员同时登记在两个账号", []my_sites.RealConnection{conn("s", "m1", "1", "u", "U"), conn("s", "m2", "1", "u", "U"), conn("s", "m2", "2", "u", "U")}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sites := []siteCostUse{costSite("s", 100)}
			snap := snapshotWith(poolTestDate, snapSite("s", "ok", nil, keyItem("k1", 60), mergedItem("同名", 40, "m1", "m2")))
			connections := append([]my_sites.RealConnection{conn("s", "k1", "9", "u", "U")}, tc.connections...)
			costs, unassigned, _, issues := runAllocation(t, sites, snap, nil, connections)
			mergedAssigned := false
			for _, cost := range costs {
				if len(cost.MemberIDs) > 0 && approx(cost.Amount, 40) {
					mergedAssigned = true
				}
			}
			if mergedAssigned != tc.assigned {
				t.Fatalf("assigned=%v costs=%+v unassigned=%+v", mergedAssigned, costs, unassigned)
			}
			if !tc.assigned {
				if len(unassigned) != 1 || !approx(unassigned[0].Amount, 40) || issueKinds(issues)[issueMergedUnsplittable] != 1 {
					t.Fatalf("unassigned=%+v issues=%+v", unassigned, issues)
				}
			}
		})
	}
}

func TestPoolMergedItemWithSingleMemberIsUnassigned(t *testing.T) {
	sites := []siteCostUse{costSite("s", 100)}
	snap := snapshotWith(poolTestDate, snapSite("s", "ok", nil, mergedItem("同名", 100, "m1")))
	costs, unassigned, _, issues := runAllocation(t, sites, snap, nil, []my_sites.RealConnection{conn("s", "m1", "1", "u", "U")})
	if len(costs) != 0 || len(unassigned) != 1 || issueKinds(issues)[issueMergedUnsplittable] != 1 {
		t.Fatalf("costs=%+v unassigned=%+v issues=%+v", costs, unassigned, issues)
	}
}

// 站点成本 100，普通项 60、不可分配的合并项 40：普通 Key 分到 60，未分配 40，不做尾差修正。
func TestPoolUnassignableMergedDoesNotInflateOrdinaryKeys(t *testing.T) {
	sites := []siteCostUse{costSite("s", 100)}
	snap := snapshotWith(poolTestDate, snapSite("s", "ok", nil, keyItem("k1", 60), mergedItem("同名", 40, "m1", "m2")))
	costs, unassigned, _, _ := runAllocation(t, sites, snap, nil, []my_sites.RealConnection{conn("s", "k1", "1", "u", "U")})
	if len(costs) != 1 || !approx(costs[0].Amount, 60) || len(unassigned) != 1 || !approx(unassigned[0].Amount, 40) {
		t.Fatalf("costs=%+v unassigned=%+v", costs, unassigned)
	}
}

func TestPoolHistoryMergedItemIsNeverAssigned(t *testing.T) {
	sites := []siteCostUse{costSite("s", 100)}
	history := map[string][]SiteKeyDayCost{"s": {
		{BusinessDate: "2031-02-01", SiteID: "s", KeyID: "k1", KeyName: "一", Cents: 6000, Status: "ok"},
		{BusinessDate: "2031-02-01", SiteID: "s", KeyID: "m1", KeyName: "同名", Cents: 4000, Status: "merged"},
	}}
	costs, unassigned, _, issues := runAllocation(t, sites, snapshotWith(poolTestDate), history, []my_sites.RealConnection{conn("s", "k1", "1", "u", "U"), conn("s", "m1", "1", "u", "U")})
	if len(costs) != 1 || !approx(costs[0].Amount, 60) || len(unassigned) != 1 || !approx(unassigned[0].Amount, 40) {
		t.Fatalf("costs=%+v unassigned=%+v", costs, unassigned)
	}
	kinds := issueKinds(issues)
	if kinds[issueShareEstimated] != 1 || kinds[issueMergedUnsplittable] != 1 {
		t.Fatalf("issues=%+v", issues)
	}
}

func TestPoolOnlyMergedItems(t *testing.T) {
	sites := []siteCostUse{costSite("s", 100)}
	snap := snapshotWith(poolTestDate, snapSite("s", "ok", nil, mergedItem("同名", 10, "m1", "m2")))
	costs, unassigned, pools, _ := runAllocation(t, sites, snap, nil, nil)
	if len(costs) != 0 || len(pools) != 0 || len(unassigned) != 1 || !approx(unassigned[0].Amount, 100) {
		t.Fatalf("costs=%+v unassigned=%+v pools=%+v", costs, unassigned, pools)
	}
}

func TestPoolDuplicateRecords(t *testing.T) {
	sites := []siteCostUse{costSite("s", 50)}
	snap := snapshotWith(poolTestDate, snapSite("s", "ok", nil, keyItem("k1", 50)))
	t.Run("不同上游分组：T11，成本只算一次", func(t *testing.T) {
		_, _, pools, issues := runAllocation(t, sites, snap, nil, []my_sites.RealConnection{conn("s", "k1", "1", "g1", "上游甲"), conn("s", "k1", "1", "g2", "上游乙")})
		if len(pools) != 1 || !approx(pools[0].Cost, 50) {
			t.Fatalf("pools=%+v", pools)
		}
		var found *GroupProfitIssue
		for i := range issues {
			if issues[i].Kind == issueDuplicate {
				found = &issues[i]
			}
		}
		if found == nil || found.Count != 2 || len(found.UpstreamGroups) != 2 || found.UpstreamGroups[0] != "上游乙" && found.UpstreamGroups[0] != "上游甲" || issueKinds(issues)[issueDuplicateSameGroup] != 0 {
			t.Fatalf("issues=%+v", issues)
		}
	})
	t.Run("同一个上游分组：T11b", func(t *testing.T) {
		_, _, pools, issues := runAllocation(t, sites, snap, nil, []my_sites.RealConnection{conn("s", "k1", "1", "g1", "上游甲"), conn("s", "k1", "1", "g1", "上游甲")})
		if len(pools) != 1 || !approx(pools[0].Cost, 50) {
			t.Fatalf("pools=%+v", pools)
		}
		kinds := issueKinds(issues)
		if kinds[issueDuplicateSameGroup] != 1 || kinds[issueDuplicate] != 0 {
			t.Fatalf("issues=%+v", issues)
		}
	})
	t.Run("成本为 0 的重复记录不提醒", func(t *testing.T) {
		zero := snapshotWith(poolTestDate, snapSite("s", "ok", nil, keyItem("k1", 50), keyItem("k2", 0)))
		_, _, _, issues := runAllocation(t, sites, zero, nil, []my_sites.RealConnection{conn("s", "k1", "1", "g1", "甲"), conn("s", "k2", "1", "g1", "甲"), conn("s", "k2", "1", "g2", "乙")})
		if issueKinds(issues)[issueDuplicate] != 0 {
			t.Fatalf("issues=%+v", issues)
		}
	})
}

func TestPoolSameNameDifferentKeyIDsStayDistinct(t *testing.T) {
	sites := []siteCostUse{costSite("s", 100)}
	a := keyItem("k1", 70)
	b := keyItem("k2", 30)
	b.KeyName = a.KeyName
	snap := snapshotWith(poolTestDate, snapSite("s", "ok", nil, a, b))
	costs, _, pools, _ := runAllocation(t, sites, snap, nil, []my_sites.RealConnection{conn("s", "k1", "1", "u", "U"), conn("s", "k2", "2", "u", "U")})
	if len(costs) != 2 || len(pools) != 2 {
		t.Fatalf("costs=%+v pools=%+v", costs, pools)
	}
}

func TestPoolKeyWithoutConnectionReportsT10(t *testing.T) {
	sites := []siteCostUse{costSite("s", 100)}
	snap := snapshotWith(poolTestDate, snapSite("s", "ok", nil, keyItem("k1", 70), keyItem("k2", 30)))
	_, _, pools, issues := runAllocation(t, sites, snap, nil, []my_sites.RealConnection{conn("s", "k1", "1", "u", "U")})
	if len(pools) != 1 || !approx(pools[0].Cost, 70) {
		t.Fatalf("pools=%+v", pools)
	}
	var found bool
	for _, issue := range issues {
		if issue.Kind == issueUnlinkedKeyCost && issue.KeyName == "Keyk2" && approx(issue.Amount, 30) && issue.SiteName == "站点s" {
			found = true
		}
	}
	if !found {
		t.Fatalf("issues=%+v", issues)
	}
}

func TestPoolInactiveAndInvalidRecordsAreIgnored(t *testing.T) {
	sites := []siteCostUse{costSite("s", 100)}
	snap := snapshotWith(poolTestDate, snapSite("s", "ok", nil, keyItem("k1", 100)))
	inactive := conn("s", "k1", "1", "u", "U")
	inactive.Status = "unlinked"
	bad := []my_sites.RealConnection{inactive, conn("s", "k1", "0", "u", "U"), conn("s", "k1", "-3", "u", "U"), conn("s", "k1", "abc", "u", "U"), conn("s", "k1", "", "u", "U"), conn("s", "", "5", "u", "U"), conn("", "k1", "5", "u", "U")}
	_, _, pools, issues := runAllocation(t, sites, snap, nil, bad)
	if len(pools) != 0 || issueKinds(issues)[issueUnlinkedKeyCost] != 1 {
		t.Fatalf("pools=%+v issues=%+v", pools, issues)
	}
}

func TestPoolZeroStandardCostReportsT12WithEverything(t *testing.T) {
	sites := []siteCostUse{costSite("s", 100)}
	snap := snapshotWith(poolTestDate, snapSite("s", "ok", nil, keyItem("k1", 60), keyItem("k2", 40)))
	_, _, pools, _ := runAllocation(t, sites, snap, nil, []my_sites.RealConnection{conn("s", "k1", "1", "u", "U"), conn("s", "k2", "1", "u", "U"), conn("s", "k2", "2", "u", "U")})
	if len(pools) != 1 {
		t.Fatalf("pools=%+v", pools)
	}
	rows, issue := allocatePool(pools[0], map[string][]upstream.AccountGroupStat{"1": {stat("1", 5, 0)}, "2": nil})
	if len(rows) != 0 || issue == nil || issue.Kind != issueCostWithoutUsage || !approx(issue.Amount, 100) {
		t.Fatalf("rows=%+v issue=%+v", rows, issue)
	}
	if len(issue.Keys) != 2 || len(issue.Accounts) != 2 || len(issue.Sites) != 1 || issue.Keys[0] != "站点s / Keyk1" {
		t.Fatalf("T12 必须列出池内全部 Key、账号和站点：%+v", issue)
	}
}

func TestPoolMissingAccountResultDoesNotConfirmZeroRequests(t *testing.T) {
	zero := int64(0)
	pool := &costPool{Accounts: []string{"1", "2"}, Cost: 2}
	stats := map[string][]upstream.AccountGroupStat{"1": {{GroupID: "1", Requests: &zero}}}
	_, unknown := allocatePool(pool, stats)
	if unknown == nil || unknown.Kind != issueCostWithoutUsage || unknown.RequestEvidence != "" {
		t.Fatalf("missing account result: %+v", unknown)
	}
	stats["2"] = []upstream.AccountGroupStat{}
	_, noRequests := allocatePool(pool, stats)
	if noRequests == nil || noRequests.Kind != issueCostWithoutUsage || noRequests.RequestEvidence != "no_requests" {
		t.Fatalf("explicit empty account result: %+v", noRequests)
	}
}

func TestPoolSiteStates(t *testing.T) {
	missing := siteCostUse{SiteID: "m", SiteName: "缺失站", State: siteCostMissing}
	skipped := siteCostUse{SiteID: "k", SiteName: "未计入站", State: siteCostSkipped}
	zero := costSite("z", 0)
	sites := []siteCostUse{missing, skipped, zero, costSite("s", 100)}
	snap := snapshotWith(poolTestDate, snapSite("s", "ok", nil, keyItem("k1", 100)), snapSite("z", "ok", nil, keyItem("z1", 0)))
	costs, unknown, unassigned, issues := siteKeyCosts(sites, mustShares(t, sites, snap, nil), normalizePoolConnections([]my_sites.RealConnection{conn("s", "k1", "1", "u", "U")}))
	if len(costs) != 1 || len(unknown) != 1 || unknown[0].SiteID != "m" || len(unassigned) != 0 {
		t.Fatalf("costs=%+v unknown=%+v unassigned=%+v", costs, unknown, unassigned)
	}
	if issueKinds(issues)[issueSiteCostMissing] != 1 || len(issues) != 1 {
		t.Fatalf("站点成本为 0 和未计入不应提醒：%+v", issues)
	}
}

func mustShares(t *testing.T, sites []siteCostUse, snap upstream.KeyUsageForDateResult, history map[string][]SiteKeyDayCost) map[string]shareSource {
	t.Helper()
	shares, need := chooseKeyShares(sites, snap, poolTestDate, nil)
	if len(need) > 0 {
		if history == nil {
			history = map[string][]SiteKeyDayCost{}
		}
		shares, _ = chooseKeyShares(sites, snap, poolTestDate, history)
	}
	return shares
}

// 成本未知的站点（缺失）上登记的 Key 会把账号连起来，所在的池整个不分配（T13c）。
func TestPoolMissingSiteExcludesLinkedPool(t *testing.T) {
	sites := []siteCostUse{{SiteID: "m", SiteName: "缺失站", State: siteCostMissing}, costSite("s", 100)}
	snap := snapshotWith(poolTestDate, snapSite("s", "ok", nil, keyItem("k1", 100)))
	_, _, pools, issues := runAllocation(t, sites, snap, nil, []my_sites.RealConnection{conn("s", "k1", "1", "u", "U"), conn("m", "mk", "1", "u", "U")})
	if len(pools) != 1 || !pools[0].Excluded {
		t.Fatalf("pools=%+v", pools)
	}
	if issueKinds(issues)[issueSiteCostMissing] != 1 {
		t.Fatalf("issues=%+v", issues)
	}
	// 另一个不相干的池不受影响。
	_, _, pools, _ = runAllocation(t, sites, snap, nil, []my_sites.RealConnection{conn("s", "k1", "1", "u", "U"), conn("m", "mk", "2", "u", "U")})
	if len(pools) != 1 || pools[0].Excluded {
		t.Fatalf("不相干的池不应被排除：%+v", pools)
	}
}

func TestChooseKeySharesSourceOrder(t *testing.T) {
	at := time.Date(2031, 2, 3, 3, 0, 0, 0, time.UTC)
	sites := []siteCostUse{costSite("ok", 10), costSite("retained", 10), costSite("zero-ok", 10), costSite("none", 10), costSite("incomplete", 10)}
	incomplete := snapSite("incomplete", "ok", nil, keyItem("a", 5))
	incomplete.Complete = false
	snap := snapshotWith(poolTestDate,
		snapSite("ok", "ok", &at, keyItem("a", 5)),
		snapSite("retained", "retained", &at, keyItem("a", 5)),
		snapSite("zero-ok", "ok", &at, keyItem("a", 0)),
		snapSite("none", "missing", nil),
		incomplete,
	)
	shares, need := chooseKeyShares(sites, snap, poolTestDate, nil)
	if shares["ok"].Kind != shareSourceToday || shares["retained"].Kind != shareSourceRetained {
		t.Fatalf("shares=%+v", shares)
	}
	if len(need) != 3 || need[0] != "incomplete" || need[1] != "none" || need[2] != "zero-ok" {
		t.Fatalf("need=%v", need)
	}
	history := map[string][]SiteKeyDayCost{
		"zero-ok": {{SiteID: "zero-ok", KeyID: "a", Cents: 700, BusinessDate: "2031-02-01"}},
		"none":    {{SiteID: "none", KeyID: "a", Cents: 0, BusinessDate: "2031-02-01"}},
	}
	shares, _ = chooseKeyShares(sites, snap, poolTestDate, history)
	if shares["zero-ok"].Kind != shareSourceHistory || shares["zero-ok"].Date != "2031-02-01" || shares["none"].Kind != shareSourceNone || shares["incomplete"].Kind != shareSourceNone {
		t.Fatalf("shares=%+v", shares)
	}
	// 站点成本为 0、站点缺失、未计入：不需要比例。
	other, need := chooseKeyShares([]siteCostUse{costSite("zero", 0), {SiteID: "m", State: siteCostMissing}}, snap, poolTestDate, nil)
	if len(other) != 0 || len(need) != 0 {
		t.Fatalf("other=%+v need=%v", other, need)
	}
}

func TestChooseKeySharesRejectsOtherDayOrTimezone(t *testing.T) {
	sites := []siteCostUse{costSite("s", 10)}
	stale := snapSite("s", "ok", nil, keyItem("a", 5))
	stale.ConsumeDate = "2031-02-02"
	wrongZone := snapSite("s", "ok", nil, keyItem("a", 5))
	wrongZone.Timezone = "UTC"
	for name, site := range map[string]upstream.KeyUsageSiteResult{"昨天": stale, "时区不对": wrongZone} {
		shares, need := chooseKeyShares(sites, snapshotWith(poolTestDate, site), poolTestDate, nil)
		if len(shares) != 0 || len(need) != 1 {
			t.Fatalf("%s: shares=%+v need=%v", name, shares, need)
		}
	}
	shares, need := chooseKeyShares(sites, snapshotWith("2031-02-02", snapSite("s", "ok", nil, keyItem("a", 5))), poolTestDate, nil)
	if len(shares) != 0 || len(need) != 1 {
		t.Fatalf("快照业务日不是今天：shares=%+v need=%v", shares, need)
	}
}

// 恒等式：池内各行成本之和等于池成本（误差不超过 1e-9）；站点成本 = 各 Key 成本 + 未分配。
func TestPoolAllocationConservesCost(t *testing.T) {
	sites := []siteCostUse{costSite("s", 137.31)}
	snap := snapshotWith(poolTestDate, snapSite("s", "ok", nil, keyItem("k1", 3), keyItem("k2", 7), keyItem("k3", 11), mergedItem("同名", 5, "m1", "m2")))
	costs, unassigned, pools, _ := runAllocation(t, sites, snap, nil, []my_sites.RealConnection{
		conn("s", "k1", "1", "u", "U"), conn("s", "k2", "1", "u", "U"), conn("s", "k2", "2", "u", "U"), conn("s", "k3", "3", "u", "U"),
	})
	var keyTotal, unassignedTotal float64
	for _, cost := range costs {
		keyTotal += cost.Amount
	}
	for _, item := range unassigned {
		unassignedTotal += item.Amount
	}
	if !approx(keyTotal+unassignedTotal, 137.31) {
		t.Fatalf("keys=%v unassigned=%v", keyTotal, unassignedTotal)
	}
	stats := map[string][]upstream.AccountGroupStat{"1": {stat("1", 1, 1.3), stat("2", 1, 2.9)}, "2": {stat("1", 1, 0.7)}, "3": {stat("0", 2, 5)}}
	var allocatedTotal float64
	for _, pool := range pools {
		rows, issue := allocatePool(pool, stats)
		if issue != nil {
			t.Fatalf("issue=%+v", issue)
		}
		var sum float64
		for _, row := range rows {
			sum += row.Cost
		}
		if !approx(sum, pool.Cost) {
			t.Fatalf("pool %+v allocated %v", pool.Accounts, sum)
		}
		allocatedTotal += sum
	}
	if !approx(allocatedTotal, keyTotal) {
		t.Fatalf("allocated=%v keys=%v", allocatedTotal, keyTotal)
	}
}

// T17a 的数量是“这个账号自己登记了几把有成本的 Key”：K1 登记给 A 和 B，K2 只登记给 A。
// 两把 Key 同属一个池，但只有 A 同时用着 2 把，B 只用着 1 把，不能提醒 B。
func TestPoolMultiKeyIssueCountsKeysRegisteredToEachAccount(t *testing.T) {
	sites := []siteCostUse{costSite("s", 100)}
	snap := snapshotWith(poolTestDate, snapSite("s", "ok", nil, keyItem("k1", 60), keyItem("k2", 40)))
	_, _, pools, issues := runAllocation(t, sites, snap, nil, []my_sites.RealConnection{
		conn("s", "k1", "10", "u", "U"), conn("s", "k1", "20", "u", "U"), conn("s", "k2", "10", "u", "U"),
	})
	if len(pools) != 1 || len(pools[0].Keys) != 2 || len(pools[0].Accounts) != 2 {
		t.Fatalf("pools=%+v", pools)
	}
	var multi []GroupProfitIssue
	for _, issue := range issues {
		if issue.Kind == issueMultiKeyPool {
			multi = append(multi, issue)
		}
	}
	if len(multi) != 1 || multi[0].AccountName != "账号10" || multi[0].Count != 2 {
		t.Fatalf("只应提醒账号10，数量 2：%+v", multi)
	}
}

// 同一账号、同一把有成本的 Key，在上游分组甲有两条记录、在上游分组乙有一条：
// 同组的两条给 T11b（数量 2、只写甲），分布在两个上游分组给 T11（数量 3 条记录、写甲和乙），不能把 3 条都算在甲下面而漏掉乙。
func TestPoolDuplicateRecordsAcrossAndWithinGroups(t *testing.T) {
	sites := []siteCostUse{costSite("s", 50)}
	snap := snapshotWith(poolTestDate, snapSite("s", "ok", nil, keyItem("k1", 50)))
	_, _, pools, issues := runAllocation(t, sites, snap, nil, []my_sites.RealConnection{
		conn("s", "k1", "1", "g1", "上游甲"), conn("s", "k1", "1", "g1", "上游甲"), conn("s", "k1", "1", "g2", "上游乙"),
	})
	if len(pools) != 1 || !approx(pools[0].Cost, 50) {
		t.Fatalf("成本只算一次：%+v", pools)
	}
	var sameGroup, crossGroup []GroupProfitIssue
	for _, issue := range issues {
		switch issue.Kind {
		case issueDuplicateSameGroup:
			sameGroup = append(sameGroup, issue)
		case issueDuplicate:
			crossGroup = append(crossGroup, issue)
		}
	}
	if len(sameGroup) != 1 || sameGroup[0].Count != 2 || len(sameGroup[0].UpstreamGroups) != 1 || sameGroup[0].UpstreamGroups[0] != "上游甲" {
		t.Fatalf("T11b：%+v", sameGroup)
	}
	if len(crossGroup) != 1 || crossGroup[0].Count != 3 || len(crossGroup[0].UpstreamGroups) != 2 || crossGroup[0].UpstreamGroups[0] == crossGroup[0].UpstreamGroups[1] {
		t.Fatalf("T11：%+v", crossGroup)
	}
}

// 同名合并项由几把 Key 合成：T17a 的数量要按真实的 Key 把数算，而不是按“项”数。
func TestPoolMultiKeyIssueCountsMergedMembers(t *testing.T) {
	cases := []struct {
		name  string
		items []upstream.KeyUsageTodayItem
		want  int
	}{
		{"一个同名合并项（两把）", []upstream.KeyUsageTodayItem{mergedItem("同名", 40, "m1", "m2")}, 2},
		{"同名合并项（两把）加一把单列的", []upstream.KeyUsageTodayItem{mergedItem("同名", 40, "m1", "m2"), keyItem("k1", 60)}, 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sites := []siteCostUse{costSite("s", 100)}
			snap := snapshotWith(poolTestDate, snapSite("s", "ok", nil, tc.items...))
			var connections []my_sites.RealConnection
			for _, item := range tc.items {
				ids := item.KeyIDs
				if len(ids) == 0 {
					ids = []string{item.KeyID}
				}
				for _, id := range ids {
					connections = append(connections, conn("s", id, "7", "u", "U"))
				}
			}
			_, _, pools, issues := runAllocation(t, sites, snap, nil, connections)
			if len(pools) != 1 {
				t.Fatalf("成本池数量 %d", len(pools))
			}
			rows, issue := allocatePool(pools[0], map[string][]upstream.AccountGroupStat{"7": {stat("g", 30, 30)}})
			if issue != nil || len(rows) != 1 || !rows[0].Estimated {
				t.Fatalf("同名合并项必须标记估算，实际 %+v", rows)
			}
			var multi []GroupProfitIssue
			for _, issue := range issues {
				if issue.Kind == issueMultiKeyPool {
					multi = append(multi, issue)
				}
			}
			if len(multi) != 1 || multi[0].Count != tc.want {
				t.Fatalf("want one reminder with count %d: %+v", tc.want, multi)
			}
		})
	}
}

// 同名合并项里第二把 Key 在同一个上游分组下重复登记，也要提醒，不能因为第一把已经提醒过就漏掉。
func TestPoolDuplicateRecordsOnSecondMergedMember(t *testing.T) {
	sites := []siteCostUse{costSite("s", 40)}
	snap := snapshotWith(poolTestDate, snapSite("s", "ok", nil, mergedItem("同名", 40, "m1", "m2")))
	_, _, _, issues := runAllocation(t, sites, snap, nil, []my_sites.RealConnection{
		conn("s", "m1", "1", "g1", "上游甲"), conn("s", "m1", "1", "g2", "上游乙"),
		conn("s", "m2", "1", "g3", "上游丙"), conn("s", "m2", "1", "g3", "上游丙"),
	})
	var sameGroup []GroupProfitIssue
	for _, issue := range issues {
		if issue.Kind == issueDuplicateSameGroup {
			sameGroup = append(sameGroup, issue)
		}
	}
	if issueKinds(issues)[issueDuplicate] != 1 || len(sameGroup) != 1 || sameGroup[0].UpstreamGroups[0] != "上游丙" {
		t.Fatalf("第二把 Key 的同组重复登记应该提醒：%+v", issues)
	}
}

// 同名合并项的两把 Key 都有重复登记：提醒里要写出各自的编号，页面上才不会出现两句一模一样的话。
func TestPoolDuplicateRecordsOnMergedMembersAreLabelledByKeyID(t *testing.T) {
	sites := []siteCostUse{costSite("s", 40)}
	snap := snapshotWith(poolTestDate, snapSite("s", "ok", nil, mergedItem("同名", 40, "101", "102")))
	_, _, _, issues := runAllocation(t, sites, snap, nil, []my_sites.RealConnection{
		conn("s", "101", "1", "g", "上游甲"), conn("s", "101", "1", "g", "上游甲"),
		conn("s", "102", "1", "g", "上游甲"), conn("s", "102", "1", "g", "上游甲"),
	})
	names := map[string]bool{}
	for _, issue := range issues {
		if issue.Kind == issueDuplicateSameGroup {
			names[issue.KeyName] = true
		}
	}
	if len(names) != 2 || !names["同名（编号 101）"] || !names["同名（编号 102）"] {
		t.Fatalf("两条提醒应分别写明编号：%+v", issues)
	}
}

// 同一站点两把独立的同名 Key 都没登记：两条 T10 要写出各自的编号，不能是一模一样的两句话。
func TestPoolUnlinkedSameNameKeysAreLabelledByKeyID(t *testing.T) {
	sites := []siteCostUse{costSite("s", 100)}
	snap := snapshotWith(poolTestDate, snapSite("s", "ok", nil, upstream.KeyUsageTodayItem{KeyID: "101", KeyName: "月卡", TodayAmount: 50}, upstream.KeyUsageTodayItem{KeyID: "102", KeyName: "月卡", TodayAmount: 50}))
	_, _, _, issues := runAllocation(t, sites, snap, nil, nil)
	names := map[string]bool{}
	for _, issue := range issues {
		if issue.Kind == issueUnlinkedKeyCost {
			names[issue.KeyName] = true
		}
	}
	if len(names) != 2 || !names["月卡（编号 101）"] || !names["月卡（编号 102）"] {
		t.Fatalf("两条提醒应分别写明编号：%+v", issues)
	}
}

// 对接记录指向的站点不在站点列表里（缓存里缺了）：这个站点成本读不到，所在的池整个不分摊，并提醒站点成本缺失。
func TestPoolConnectionOnSiteAbsentFromListExcludesPool(t *testing.T) {
	sites := []siteCostUse{costSite("s", 100)}
	snap := snapshotWith(poolTestDate, snapSite("s", "ok", nil, keyItem("k1", 100)))
	_, _, pools, issues := runAllocation(t, sites, snap, nil, []my_sites.RealConnection{
		conn("s", "k1", "1", "g", "甲"), conn("ghost", "kx", "1", "g", "乙"),
	})
	if len(pools) != 1 || !pools[0].Excluded {
		t.Fatalf("池应整个排除：%+v", pools)
	}
	if issueKinds(issues)[issueSiteCostMissing] != 1 {
		t.Fatalf("应有一条站点成本缺失提醒：%+v", issues)
	}
}

// 同名账号各自登记了多把有成本的 Key：T17a 里账号名带编号，两条提醒才不会一模一样。
func TestPoolMultiKeyIssueLabelsSameNameAccountsByID(t *testing.T) {
	sites := []siteCostUse{costSite("s", 100)}
	snap := snapshotWith(poolTestDate, snapSite("s", "ok", nil, keyItem("k1", 50), keyItem("k2", 50), keyItem("k3", 0)))
	connections := []my_sites.RealConnection{
		conn("s", "k1", "141", "g", "上游"), conn("s", "k2", "141", "g", "上游"),
		conn("s", "k1", "524", "g", "上游"), conn("s", "k2", "524", "g", "上游"),
	}
	for i := range connections {
		connections[i].AdminAccountName = "Claude" // 两个账号显示名相同
	}
	_, _, _, issues := runAllocation(t, sites, snap, nil, connections)
	names := map[string]int{}
	for _, issue := range issues {
		if issue.Kind == issueMultiKeyPool {
			names[issue.AccountName]++
		}
	}
	if len(names) != 2 || names["Claude（编号 141）"] != 1 || names["Claude（编号 524）"] != 1 {
		t.Fatalf("同名账号应带编号：%+v", issues)
	}
}
