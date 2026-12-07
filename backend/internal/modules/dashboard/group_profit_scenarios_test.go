package dashboard

import (
	"testing"

	"transithub/backend/internal/modules/my_sites"
	"transithub/backend/internal/modules/upstream"
)

// 2026-12-06 生产只读核对中出现的几种登记问题，用合成数据按同样的结构重现一遍。
// 站点、Key、账号编号沿用现场的叫法，但全部是合成值，不连任何真实服务。

// 524 实际在用登记在 141 名下的 Key 416：141 的标准价是 0，416 的成本分不到分组，出现 T12；
// 141 在两个上游分组下各有一条记录，出现 T11。
// 按 T12 的步骤整理后（只在 X 那一行取消旧记录，改为登记 524；Y 那一行不动），T12、T11 都消失，
// 416 的成本全部分给 524 所在的分组。
func TestScenarioAccountUsesKeyRegisteredToAnotherAccount(t *testing.T) {
	sites := []siteCostUse{costSite("s", 90)}
	snap := snapshotWith(poolTestDate, snapSite("s", "ok", nil, keyItem("416", 90)))
	stats := map[string][]upstream.AccountGroupStat{
		"141": nil,                                    // 141 今天没有任何用量
		"524": {stat("7", 60, 30), stat("8", 30, 30)}, // 524 实际在用，标准价合计 60
	}

	before := []my_sites.RealConnection{conn("s", "416", "141", "X", "上游分组X"), conn("s", "416", "141", "Y", "上游分组Y")}
	_, unassigned, pools, issues := runAllocation(t, sites, snap, nil, before)
	if len(pools) != 1 || issueKinds(issues)[issueDuplicate] != 1 {
		t.Fatalf("整理前应出现 T11：pools=%+v issues=%+v", pools, issues)
	}
	for _, issue := range issues {
		if issue.Kind == issueDuplicate && (issue.Count != 2 || len(issue.UpstreamGroups) != 2) {
			t.Fatalf("T11 要写出两个上游分组名：%+v", issue)
		}
	}
	rows, issue := allocatePool(pools[0], stats)
	if len(rows) != 0 || issue == nil || issue.Kind != issueCostWithoutUsage || !approx(issue.Amount, 90) || len(unassigned) != 0 {
		t.Fatalf("整理前应出现 T12：rows=%+v issue=%+v", rows, issue)
	}

	after := []my_sites.RealConnection{conn("s", "416", "524", "X", "上游分组X"), conn("s", "416", "141", "Y", "上游分组Y")}
	_, unassigned, pools, issues = runAllocation(t, sites, snap, nil, after)
	if len(pools) != 1 || len(unassigned) != 0 || len(issues) != 0 {
		t.Fatalf("整理后不应再有提醒：pools=%+v unassigned=%+v issues=%+v", pools, unassigned, issues)
	}
	rows, issue = allocatePool(pools[0], stats)
	if issue != nil {
		t.Fatalf("整理后 T12 应消失：%+v", issue)
	}
	byGroup := map[string]float64{}
	var total float64
	for _, row := range rows {
		if row.AccountID != "524" {
			t.Fatalf("141 的标准价为 0，不应分到成本：%+v", row)
		}
		byGroup[row.GroupID] += row.Cost
		total += row.Cost
	}
	// 按标准价比例分摊：两个分组的标准价各 30，各分到一半；成本全部分给 524，没有剩余。
	if !approx(byGroup["7"], 45) || !approx(byGroup["8"], 45) || !approx(total, 90) {
		t.Fatalf("416 的成本应全部分给 524 所在的分组：%v", byGroup)
	}
}

// 136 用着没有对接记录的 Key 176：这把 Key 没有进任何成本池（成本留在“没分到分组的上游成本”里），并出现 T10，写明金额。
func TestScenarioKeyWithoutConnectionRecord(t *testing.T) {
	sites := []siteCostUse{costSite("nicole", 40)}
	snap := snapshotWith(poolTestDate, snapSite("nicole", "ok", nil, keyItem("176", 40)))
	_, _, pools, issues := runAllocation(t, sites, snap, nil, nil)
	if len(pools) != 0 {
		t.Fatalf("没有对接记录的 Key 不应进入成本池：%+v", pools)
	}
	found := false
	for _, issue := range issues {
		if issue.Kind == issueUnlinkedKeyCost && issue.KeyName == "Key176" && approx(issue.Amount, 40) {
			found = true
		}
	}
	if !found {
		t.Fatalf("应出现 T10：%+v", issues)
	}
}

// aimoniker 今天没有读到最新的逐 Key 成本，沿用最近一次完整读取的比例：出现 T13，成本照常分到各 Key。
func TestScenarioShareEstimatedFromHistory(t *testing.T) {
	sites := []siteCostUse{costSite("aimoniker", 100)}
	snap := upstream.KeyUsageForDateResult{BusinessDate: poolTestDate, ExpectedSites: 1, Sites: []upstream.KeyUsageSiteResult{
		{SiteID: "aimoniker", SiteName: "站点aimoniker", Status: "error", Complete: false},
	}}
	history := map[string][]SiteKeyDayCost{"aimoniker": {
		{BusinessDate: "2031-02-02", SiteID: "aimoniker", KeyID: "a", KeyName: "Keya", Cents: 3000, Status: "ok"},
		{BusinessDate: "2031-02-02", SiteID: "aimoniker", KeyID: "b", KeyName: "Keyb", Cents: 1000, Status: "ok"},
	}}
	costs, _, pools, issues := runAllocation(t, sites, snap, history, []my_sites.RealConnection{conn("aimoniker", "a", "1", "u", "U"), conn("aimoniker", "b", "2", "u", "U")})
	if len(costs) != 2 || len(pools) != 2 {
		t.Fatalf("costs=%+v pools=%+v", costs, pools)
	}
	var shareA, shareB float64
	for _, cost := range costs {
		if cost.KeyID == "a" {
			shareA = cost.Amount
		} else if cost.KeyID == "b" {
			shareB = cost.Amount
		}
	}
	if !approx(shareA, 75) || !approx(shareB, 25) {
		t.Fatalf("按 3:1 的旧比例分摊：a=%v b=%v", shareA, shareB)
	}
	found := false
	for _, issue := range issues {
		if issue.Kind == issueShareEstimated && issue.SiteName == "站点aimoniker" && issue.Basis == "2031-02-02" {
			found = true
		}
	}
	if !found {
		t.Fatalf("应出现 T13：%+v", issues)
	}
}
