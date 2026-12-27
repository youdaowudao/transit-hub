package dashboard

import (
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"transithub/backend/internal/modules/my_sites"
	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/businesstime"
)

// 分组利润的成本分摊（纯函数，不读取任何外部数据）。
//
// 1. chooseKeyShares：选择各 Key 的比例，或 aimoniker 已核对的分组、逐 Key 金额。
// 2. siteKeyCosts：按比例分摊站点总成本，或直接采用可核对的金额。
// 3. buildCostPools：把共用同一把 Key 的账号连成成本池。
// 4. allocatePool：池内成本按各账号、各分组在主站的标准价比例分摊。

// 比例来源：1 今日 ok 明细，2 今日“沿用”明细，3 近 7 天最新一份完整的逐 Key 记录。
const (
	shareSourceNone     = 0
	shareSourceToday    = 1
	shareSourceRetained = 2
	shareSourceHistory  = 3
	shareSourceGroup    = 4
)

// 提醒种类，与 SPEC 5.3、PLAN A5 一致。
const (
	issueUnlinkedKeyCost    = "unlinked_key_cost"               // T10
	issueDuplicate          = "duplicate_connection"            // T11
	issueDuplicateSameGroup = "duplicate_connection_same_group" // T11b
	issueCostWithoutUsage   = "cost_without_usage"              // T12
	issueShareEstimated     = "share_estimated"                 // T13
	issueSiteUnsplittable   = "site_unsplittable"               // T13b
	issueSiteCostMissing    = "site_cost_missing"               // T13c
	issueMergedUnsplittable = "merged_key_unsplittable"         // T16
	issueMultiKeyPool       = "multi_key_pool"                  // T17a
	issueGroupCostPending   = "group_cost_pending"
)

// shareItem 是比例来源里的一项：一把 Key，或一组同名合并的 Key。
type shareItem struct {
	KeyID     string
	KeyName   string
	GroupName string
	MemberIDs []string // 仅今日快照里的合并项有，至少 2 个成员
	Merged    bool
	Weight    float64
}

// shareSource 是一个站点最终选定的比例来源。
type shareSource struct {
	Kind  int
	At    *time.Time // Kind=2：那次采集的时间
	Date  string     // Kind=3：那份记录的业务日
	Items []shareItem
	Total float64
}

func (s shareSource) usable() bool { return s.Total > 0 }

func snapshotSiteUsable(site upstream.KeyUsageSiteResult, resultDate, date string) bool {
	return site.Complete && site.Timezone == businesstime.Timezone && site.ConsumeDate == date && resultDate == date
}

func shareFromSnapshot(site upstream.KeyUsageSiteResult, kind int) shareSource {
	source := shareSource{Kind: kind, At: site.CollectedAt}
	for _, item := range site.Items {
		weight := item.TodayAmount
		if weight < 0 {
			weight = 0
		}
		entry := shareItem{KeyID: strings.TrimSpace(item.KeyID), KeyName: strings.TrimSpace(item.KeyName), GroupName: strings.TrimSpace(item.GroupName), Merged: item.Merged, Weight: weight}
		if item.Merged {
			for _, id := range item.KeyIDs {
				if id = strings.TrimSpace(id); id != "" {
					entry.MemberIDs = append(entry.MemberIDs, id)
				}
			}
		}
		source.Total += weight
		source.Items = append(source.Items, entry)
	}
	return source
}

func shareFromHistory(rows []SiteKeyDayCost) shareSource {
	source := shareSource{Kind: shareSourceHistory}
	for _, row := range rows {
		weight := float64(row.Cents) / 100
		if weight < 0 {
			weight = 0
		}
		// 历史记录里合并项只保存了一个 Key 编号，分不出成员。
		source.Items = append(source.Items, shareItem{KeyID: strings.TrimSpace(row.KeyID), KeyName: strings.TrimSpace(row.KeyName), Merged: row.Status == "merged", Weight: weight})
		source.Total += weight
		if source.Date == "" || row.BusinessDate > source.Date {
			source.Date = row.BusinessDate
		}
	}
	return source
}

// chooseKeyShares 对每个成本大于 0 的站点，按顺序取第一个可用的来源（SPEC 5.1.2）。
// history 为 nil 表示还没有查过历史记录：走到第 3 个来源的站点放进 needHistory，由调用方查询后再调用一次；
// history 不为 nil（可以是空）时，第 3 个来源可用就采用，否则该站点没有来源。
func chooseKeyShares(sites []siteCostUse, snapshot upstream.KeyUsageForDateResult, date string, history map[string][]SiteKeyDayCost) (shares map[string]shareSource, needHistory []string) {
	shares = make(map[string]shareSource)
	snapshotSites := make(map[string]upstream.KeyUsageSiteResult, len(snapshot.Sites))
	for _, site := range snapshot.Sites {
		snapshotSites[site.SiteID] = site
	}
	for _, site := range sites {
		if site.Amount == nil || *site.Amount <= 0 {
			continue
		}
		if site.aimoniker != nil {
			shares[site.SiteID] = aimonikerGroupSource(site, snapshotSites[site.SiteID], snapshot.BusinessDate, date)
			continue
		}
		if snap, ok := snapshotSites[site.SiteID]; ok && snapshotSiteUsable(snap, snapshot.BusinessDate, date) {
			kind := 0
			switch snap.Status {
			case "ok", "":
				kind = shareSourceToday
			case "retained":
				kind = shareSourceRetained
			}
			if kind != 0 {
				if source := shareFromSnapshot(snap, kind); source.usable() {
					shares[site.SiteID] = source
					continue
				}
			}
			// 今日明细合计为 0：这个来源不可用，看下一个来源（历史记录）。
		}
		if history == nil {
			needHistory = append(needHistory, site.SiteID)
			continue
		}
		if source := shareFromHistory(history[site.SiteID]); source.usable() {
			shares[site.SiteID] = source
			continue
		}
		shares[site.SiteID] = shareSource{Kind: shareSourceNone}
	}
	sort.Strings(needHistory)
	return shares, needHistory
}

// poolConnection 是通过检查的有效对接记录。
type poolConnection struct {
	SiteID          string
	KeyID           string
	AccountID       string
	AccountName     string
	UpstreamGroupID string
	UpstreamGroup   string
	SiteName        string
}

func positiveAccountID(value string) (string, bool) {
	id, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
	if err != nil || id <= 0 {
		return "", false
	}
	return strconv.FormatInt(id, 10), true
}

// normalizePoolConnections 只保留状态为 active、账号 ID 为正整数、站点和 Key ID 都不为空的记录。
func normalizePoolConnections(connections []my_sites.RealConnection) []poolConnection {
	result := make([]poolConnection, 0, len(connections))
	for _, connection := range connections {
		if strings.TrimSpace(connection.Status) != "active" {
			continue
		}
		accountID, ok := positiveAccountID(connection.AdminAccountID)
		siteID, keyID := strings.TrimSpace(connection.UpstreamSiteID), strings.TrimSpace(connection.UpstreamKeyID)
		if !ok || siteID == "" || keyID == "" {
			continue
		}
		group := strings.TrimSpace(connection.UpstreamGroupName)
		if group == "" {
			group = strings.TrimSpace(connection.UpstreamGroupID)
		}
		result = append(result, poolConnection{
			SiteID: siteID, SiteName: strings.TrimSpace(connection.SiteName), KeyID: keyID, AccountID: accountID, AccountName: strings.TrimSpace(connection.AdminAccountName),
			UpstreamGroupID: strings.TrimSpace(connection.UpstreamGroupID), UpstreamGroup: group,
		})
	}
	return result
}

func poolKeyRef(siteID, keyID string) string { return siteID + "\x00" + keyID }

// keyCost 是分到一把 Key（或一组可以确定属于同一账号的同名合并 Key）的站点成本。
type keyCost struct {
	SiteID    string
	SiteName  string
	KeyID     string
	KeyName   string
	MemberIDs []string // 合并项的成员；普通 Key 为空
	Amount    float64
	Estimated bool
}

func (k keyCost) label() string {
	name := k.KeyName
	if name == "" {
		name = "编号 " + k.KeyID
	}
	return k.SiteName + " / " + name
}

// unknownSite 表示整站或其中一把 Key 的成本无法确认。相连的账号所在成本池暂不分配。
type unknownSite struct {
	SiteID   string
	SiteName string
	KeyID    string // 为空时整站未知，否则只排除这把 Key 连接的成本池。
}

// unassignedCost 是没有分到任何 Key 的站点成本，最终进入“没分到分组的上游成本”。
type unassignedCost struct {
	SiteName  string
	KeyName   string
	GroupName string
	KeyIDs    []string
	Amount    float64
	Reason    string
}

func formatShareBasis(source shareSource) string {
	switch source.Kind {
	case shareSourceRetained:
		if source.At != nil {
			return source.At.In(businesstime.Location()).Format("2006-01-02 15:04")
		}
	case shareSourceHistory:
		return source.Date
	}
	return ""
}

// siteKeyCosts 按 SPEC 5.1.2 计算每把 Key 的成本：份额 = 站点总成本 × 该项金额 ÷ 来源合计。
// 合并项只有在今日快照里列出至少 2 个成员，并且这些成员全部登记在同一个主站账号名下时才分配，其余都不分配（T16）。
// 不做尾差修正。
func siteKeyCosts(sites []siteCostUse, shares map[string]shareSource, connections []poolConnection) (costs []keyCost, unknown []unknownSite, unassigned []unassignedCost, issues []GroupProfitIssue) {
	accountsByKey := make(map[string]map[string]struct{})
	for _, connection := range connections {
		ref := poolKeyRef(connection.SiteID, connection.KeyID)
		if accountsByKey[ref] == nil {
			accountsByKey[ref] = make(map[string]struct{})
		}
		accountsByKey[ref][connection.AccountID] = struct{}{}
	}
	// 对接记录指向的站点不在本工作区的站点列表里（缓存里缺了）：这个站点的成本读不到，和“成本没读到”一样处理，
	// 登记在它上面的 Key 把账号连起来，所在的池整个不分配（T13c）。
	knownSites := make(map[string]struct{}, len(sites))
	for _, site := range sites {
		knownSites[site.SiteID] = struct{}{}
	}
	absentSeen := make(map[string]struct{})
	for _, connection := range connections {
		if _, known := knownSites[connection.SiteID]; known {
			continue
		}
		if _, seen := absentSeen[connection.SiteID]; seen {
			continue
		}
		absentSeen[connection.SiteID] = struct{}{}
		name := connection.SiteName
		if name == "" {
			name = "站点 " + connection.SiteID
		}
		unknown = append(unknown, unknownSite{SiteID: connection.SiteID, SiteName: name})
		issues = append(issues, GroupProfitIssue{Kind: issueSiteCostMissing, SiteName: name})
	}
	for _, site := range sites {
		switch site.State {
		case siteCostSkipped:
			continue
		case siteCostMissing:
			unknown = append(unknown, unknownSite{SiteID: site.SiteID, SiteName: site.SiteName})
			issues = append(issues, GroupProfitIssue{Kind: issueSiteCostMissing, SiteName: site.SiteName})
			continue
		}
		if site.Amount == nil || *site.Amount <= 0 {
			continue
		}
		source := shares[site.SiteID]
		if site.aimoniker != nil {
			direct, pending := aimonikerKeyCosts(site, source, connections)
			costs = append(costs, direct...)
			for _, item := range pending {
				unassigned = append(unassigned, item)
				issue := GroupProfitIssue{Kind: issueGroupCostPending, SiteName: site.SiteName, Amount: item.Amount, Reason: item.Reason}
				if item.GroupName != "" {
					issue.UpstreamGroups = []string{item.GroupName}
				}
				issues = append(issues, issue)
				// 不能让另一把 Key 独自承担该账号的全部营收。
				if !source.usable() {
					unknown = append(unknown, unknownSite{SiteID: site.SiteID, SiteName: site.SiteName})
					continue
				}
				if len(item.KeyIDs) == 0 && item.GroupName == "" {
					// 截止后的差额可能落在当时为零的 Key 上。已有金额的 Key 标注估算，
					// 其余 Key 不能让同账号其他站点的成本被当作完整费用。
					known := make(map[string]bool, len(direct))
					for _, cost := range direct {
						known[cost.KeyID] = true
					}
					for _, connection := range connections {
						if connection.SiteID == site.SiteID && !known[connection.KeyID] {
							unknown = append(unknown, unknownSite{SiteID: site.SiteID, SiteName: site.SiteName, KeyID: connection.KeyID})
						}
					}
					continue
				}
				for _, connection := range connections {
					if connection.SiteID == site.SiteID && (slices.Contains(item.KeyIDs, connection.KeyID) || connection.UpstreamGroup == item.GroupName) {
						unknown = append(unknown, unknownSite{SiteID: site.SiteID, SiteName: site.SiteName, KeyID: connection.KeyID})
					}
				}
			}
			continue
		}
		if !source.usable() {
			unknown = append(unknown, unknownSite{SiteID: site.SiteID, SiteName: site.SiteName})
			unassigned = append(unassigned, unassignedCost{SiteName: site.SiteName, Amount: *site.Amount, Reason: "没有可用的各 Key 比例"})
			issues = append(issues, GroupProfitIssue{Kind: issueSiteUnsplittable, SiteName: site.SiteName, Amount: *site.Amount})
			continue
		}
		estimated := source.Kind == shareSourceRetained || source.Kind == shareSourceHistory
		if estimated {
			issues = append(issues, GroupProfitIssue{Kind: issueShareEstimated, SiteName: site.SiteName, Basis: formatShareBasis(source)})
		}
		for _, item := range source.Items {
			amount := *site.Amount * item.Weight / source.Total
			if amount <= 0 {
				continue
			}
			if !item.Merged {
				costs = append(costs, keyCost{SiteID: site.SiteID, SiteName: site.SiteName, KeyID: item.KeyID, KeyName: item.KeyName, Amount: amount, Estimated: estimated})
				continue
			}
			if mergedMembersShareOneAccount(site.SiteID, item.MemberIDs, accountsByKey) {
				costs = append(costs, keyCost{SiteID: site.SiteID, SiteName: site.SiteName, KeyID: item.KeyID, KeyName: item.KeyName, MemberIDs: item.MemberIDs, Amount: amount, Estimated: estimated})
				continue
			}
			unassigned = append(unassigned, unassignedCost{SiteName: site.SiteName, KeyName: item.KeyName, Amount: amount, Reason: "同名 Key 分不清"})
			issues = append(issues, GroupProfitIssue{Kind: issueMergedUnsplittable, SiteName: site.SiteName, KeyName: item.KeyName, Amount: amount})
		}
	}
	return costs, unknown, unassigned, issues
}

// mergedMembersShareOneAccount：成员至少 2 个，每个成员都有登记，并且全部登记在同一个主站账号名下。
func mergedMembersShareOneAccount(siteID string, members []string, accountsByKey map[string]map[string]struct{}) bool {
	if len(members) < 2 {
		return false
	}
	union := make(map[string]struct{})
	for _, member := range members {
		accounts := accountsByKey[poolKeyRef(siteID, member)]
		if len(accounts) == 0 {
			return false
		}
		for account := range accounts {
			union[account] = struct{}{}
		}
	}
	return len(union) == 1
}

// costPool 是一组通过共用 Key 连在一起的账号，以及它们共同承担的成本。
type costPool struct {
	Keys      []keyCost
	Accounts  []string // 账号 ID，已排序
	Cost      float64
	Estimated bool
	Excluded  bool // 池里有成本未知的 Key：整个池不分配
	AccountOf map[string]string
}

type unionFind struct{ parent map[string]string }

func newUnionFind() *unionFind { return &unionFind{parent: make(map[string]string)} }

func (u *unionFind) find(x string) string {
	if _, ok := u.parent[x]; !ok {
		u.parent[x] = x
	}
	for u.parent[x] != x {
		u.parent[x] = u.parent[u.parent[x]]
		x = u.parent[x]
	}
	return x
}

func (u *unionFind) union(a, b string) {
	ra, rb := u.find(a), u.find(b)
	if ra != rb {
		if ra < rb {
			u.parent[rb] = ra
		} else {
			u.parent[ra] = rb
		}
	}
}

// buildCostPools 按 SPEC 5.1.3 第 1–4 步建池。
// 只有成本大于 0 的 Key 和成本未知站点上登记的 Key 会把账号连起来；成本为 0 的 Key 不连任何账号。
func buildCostPools(connections []poolConnection, costs []keyCost, unknown []unknownSite) (pools []*costPool, issues []GroupProfitIssue) {
	// 同一账号、同一站点、同一 Key 的记录合并成一条；记录它们所在的上游分组。
	type dupKey struct{ account, site, key string }
	duplicates := make(map[dupKey][]poolConnection)
	for _, connection := range connections {
		k := dupKey{connection.AccountID, connection.SiteID, connection.KeyID}
		duplicates[k] = append(duplicates[k], connection)
	}
	accountNames := make(map[string]string)
	accountsByKey := make(map[string][]string)
	for k, records := range duplicates {
		ref := poolKeyRef(k.site, k.key)
		accountsByKey[ref] = append(accountsByKey[ref], k.account)
		for _, record := range records {
			if record.AccountName != "" && accountNames[k.account] == "" {
				accountNames[k.account] = record.AccountName
			}
		}
	}
	for ref := range accountsByKey {
		sort.Strings(accountsByKey[ref])
	}
	// 账号的显示名：同一工作区里有几个账号同名时，一律写成“名称（编号 X）”，提醒里才分得清是哪个账号。
	accountNameCount := make(map[string]int, len(accountNames))
	for _, name := range accountNames {
		accountNameCount[name]++
	}
	accountLabel := func(id string) string {
		name := accountNames[id]
		switch {
		case name == "":
			return "账号 " + id
		case accountNameCount[name] > 1:
			return name + "（编号 " + id + "）"
		}
		return name
	}

	// 同一站点里名称相同的 Key（不是合并项）：提醒里要带上编号，用户才分得清是哪一把。
	sameNameCount := make(map[string]int, len(costs))
	for _, cost := range costs {
		sameNameCount[cost.SiteID+"\x00"+cost.KeyName]++
	}
	keyLabelOf := func(cost keyCost) string {
		label := displayKeyName(cost)
		if cost.KeyName != "" && len(cost.MemberIDs) == 0 && sameNameCount[cost.SiteID+"\x00"+cost.KeyName] > 1 {
			label += "（编号 " + cost.KeyID + "）"
		}
		return label
	}

	uf := newUnionFind()
	var linked []keyCost // 至少登记了一个账号的有成本 Key
	for i := range costs {
		cost := costs[i]
		refs := []string{poolKeyRef(cost.SiteID, cost.KeyID)}
		if len(cost.MemberIDs) > 0 {
			refs = refs[:0]
			for _, member := range cost.MemberIDs {
				refs = append(refs, poolKeyRef(cost.SiteID, member))
			}
		}
		var accounts []string
		seen := map[string]struct{}{}
		for _, ref := range refs {
			for _, account := range accountsByKey[ref] {
				if _, ok := seen[account]; !ok {
					seen[account] = struct{}{}
					accounts = append(accounts, account)
				}
			}
		}
		if len(accounts) == 0 {
			issues = append(issues, GroupProfitIssue{Kind: issueUnlinkedKeyCost, SiteName: cost.SiteName, KeyName: keyLabelOf(cost), Amount: cost.Amount})
			continue
		}
		keyNode := "key\x00" + refs[0]
		for _, account := range accounts {
			uf.union(keyNode, "acct\x00"+account)
		}
		linked = append(linked, cost)
		// 重复记录提醒：只对今天有成本的 Key。
		for _, account := range accounts {
			for _, ref := range refs {
				parts := strings.SplitN(ref, "\x00", 2)
				records := duplicates[dupKey{account, parts[0], parts[1]}]
				if len(records) <= 1 {
					continue
				}
				// 同名合并项里每把 Key 的重复登记都要提醒，所以这里不提前结束；
				// 合并项由几把 Key 合成时，在名称后面写上这把 Key 的编号，页面上才分得清是哪一把。
				keyLabel := keyLabelOf(cost)
				if len(cost.MemberIDs) > 1 {
					keyLabel += "（编号 " + parts[1] + "）"
				}
				issues = append(issues, duplicateIssues(cost.SiteName, keyLabel, accountLabel(account), records)...)
			}
		}
	}
	unknownSites := make(map[string]struct{}, len(unknown))
	unknownKeys := make(map[string]struct{})
	for _, site := range unknown {
		if site.KeyID != "" {
			unknownKeys[poolKeyRef(site.SiteID, site.KeyID)] = struct{}{}
			continue
		}
		unknownSites[site.SiteID] = struct{}{}
	}
	excludedRoots := make(map[string]struct{})
	unknownAccounts := make(map[string]struct{})
	// 成本未知的 Key 把它的账号连起来，并排除这些账号所在的池。
	for _, connection := range connections {
		_, siteMissing := unknownSites[connection.SiteID]
		_, keyMissing := unknownKeys[poolKeyRef(connection.SiteID, connection.KeyID)]
		if !siteMissing && !keyMissing {
			continue
		}
		unknownAccounts[connection.AccountID] = struct{}{}
		keyNode := "unknown\x00" + poolKeyRef(connection.SiteID, connection.KeyID)
		uf.union(keyNode, "acct\x00"+connection.AccountID)
	}
	for account := range unknownAccounts {
		excludedRoots[uf.find("acct\x00"+account)] = struct{}{}
	}

	poolByRoot := make(map[string]*costPool)
	var order []string
	for _, cost := range linked {
		refs := cost.MemberIDs
		firstRef := poolKeyRef(cost.SiteID, cost.KeyID)
		if len(refs) > 0 {
			firstRef = poolKeyRef(cost.SiteID, refs[0])
		}
		root := uf.find("key\x00" + firstRef)
		pool := poolByRoot[root]
		if pool == nil {
			pool = &costPool{AccountOf: map[string]string{}}
			poolByRoot[root] = pool
			order = append(order, root)
		}
		pool.Keys = append(pool.Keys, cost)
		pool.Cost += cost.Amount
		pool.Estimated = pool.Estimated || cost.Estimated || len(cost.MemberIDs) > 1
	}
	accountSeen := make(map[string]struct{})
	var accountIDs []string
	for _, connection := range connections {
		if _, ok := accountSeen[connection.AccountID]; !ok {
			accountSeen[connection.AccountID] = struct{}{}
			accountIDs = append(accountIDs, connection.AccountID)
		}
	}
	sort.Strings(accountIDs)
	for _, account := range accountIDs {
		root := uf.find("acct\x00" + account)
		if pool := poolByRoot[root]; pool != nil {
			pool.Accounts = append(pool.Accounts, account)
			pool.AccountOf[account] = accountLabel(account)
		}
	}
	sort.Strings(order)
	for _, root := range order {
		pool := poolByRoot[root]
		if _, excluded := excludedRoots[root]; excluded {
			pool.Excluded = true
		}
		sort.Slice(pool.Keys, func(i, j int) bool {
			return poolKeyRef(pool.Keys[i].SiteID, pool.Keys[i].KeyID) < poolKeyRef(pool.Keys[j].SiteID, pool.Keys[j].KeyID)
		})
		pools = append(pools, pool)
		// T17a 只对“这个账号自己登记了多把有成本的 Key”提醒，数量是这个账号登记的把数，
		// 不是整个池里的把数（池里的 Key 可能是别的账号登记的）。
		for _, account := range pool.Accounts {
			count := 0
			for _, key := range pool.Keys {
				count += keysRegisteredTo(key, account, accountsByKey)
			}
			if count > 1 {
				issues = append(issues, GroupProfitIssue{Kind: issueMultiKeyPool, AccountName: pool.AccountOf[account], Count: count})
			}
		}
	}
	return pools, issues
}

// keysRegisteredTo 数这一项（普通 Key 为 1 把；同名合并项按成员数）里有几把登记在这个账号名下。
func keysRegisteredTo(cost keyCost, account string, accountsByKey map[string][]string) int {
	refs := []string{poolKeyRef(cost.SiteID, cost.KeyID)}
	if len(cost.MemberIDs) > 0 {
		refs = refs[:0]
		for _, member := range cost.MemberIDs {
			refs = append(refs, poolKeyRef(cost.SiteID, member))
		}
	}
	count := 0
	for _, ref := range refs {
		for _, candidate := range accountsByKey[ref] {
			if candidate == account {
				count++
				break
			}
		}
	}
	return count
}

func displayKeyName(cost keyCost) string {
	if cost.KeyName != "" {
		return cost.KeyName
	}
	return "编号 " + cost.KeyID
}

// duplicateIssues 把同一账号、同一把 Key 的多条记录按上游分组整理成提醒：
//   - 同一个上游分组里有两条以上：分组倍率页无法单独选中其中一条，对每个这样的分组给一条 T11b，数量是这个分组里的条数；
//   - 分布在两个以上的上游分组：给一条 T11，列出全部上游分组，数量是这个账号、这把 Key 的全部记录条数
//     （同一分组内有多条时，另由上面的 T11b 单独说明那个分组）。
func duplicateIssues(siteName, keyLabel, account string, records []poolConnection) []GroupProfitIssue {
	perGroup := make(map[string]int)
	names := make(map[string]string)
	var order []string
	for _, record := range records {
		key := record.UpstreamGroupID
		if key == "" {
			key = record.UpstreamGroup
		}
		if perGroup[key] == 0 {
			order = append(order, key)
			names[key] = record.UpstreamGroup
		}
		perGroup[key]++
	}
	sort.Slice(order, func(i, j int) bool { return names[order[i]] < names[order[j]] })
	var issues []GroupProfitIssue
	for _, key := range order {
		if perGroup[key] >= 2 {
			issues = append(issues, GroupProfitIssue{Kind: issueDuplicateSameGroup, AccountName: account, SiteName: siteName, KeyName: keyLabel, Count: perGroup[key], UpstreamGroups: []string{names[key]}})
		}
	}
	if len(order) >= 2 {
		groups := make([]string, 0, len(order))
		for _, key := range order {
			groups = append(groups, names[key])
		}
		issues = append(issues, GroupProfitIssue{Kind: issueDuplicate, AccountName: account, SiteName: siteName, KeyName: keyLabel, Count: len(records), UpstreamGroups: groups})
	}
	return issues
}

// allocRow 是分摊到“账号 × 分组”的结果。
type allocRow struct {
	AccountID string
	GroupID   string
	GroupName string
	Revenue   float64 // 这个账号在这个分组的实收（actual_cost）
	Cost      float64
	Estimated bool
}

// allocatePool 按 SPEC 5.1.3 第 6 步分摊：S 为池内所有“账号 × 分组”的标准价合计。
// S > 0：每行成本 = 池成本 × 这一行的标准价 ÷ S；S = 0：不分配，返回 T12。不做尾差修正。
func allocatePool(pool *costPool, stats map[string][]upstream.AccountGroupStat) (rows []allocRow, issue *GroupProfitIssue) {
	var total float64
	for _, account := range pool.Accounts {
		for _, stat := range stats[account] {
			total += stat.StandardCost
		}
	}
	if total <= 0 {
		keys := make([]string, 0, len(pool.Keys))
		sites := make([]string, 0, len(pool.Keys))
		seenSite := map[string]struct{}{}
		for _, key := range pool.Keys {
			keys = append(keys, key.label())
			if _, ok := seenSite[key.SiteName]; !ok {
				seenSite[key.SiteName] = struct{}{}
				sites = append(sites, key.SiteName)
			}
		}
		accounts := make([]string, 0, len(pool.Accounts))
		for _, account := range pool.Accounts {
			accounts = append(accounts, pool.AccountOf[account])
		}
		return nil, &GroupProfitIssue{
			Kind: issueCostWithoutUsage, Sites: sites, Keys: keys, Accounts: accounts,
			Amount: pool.Cost, RequestEvidence: poolRequestEvidence(pool.Accounts, stats),
		}
	}
	for _, account := range pool.Accounts {
		for _, stat := range stats[account] {
			rows = append(rows, allocRow{
				AccountID: account, GroupID: stat.GroupID, GroupName: stat.GroupName,
				Revenue: stat.ActualCost, Cost: pool.Cost * stat.StandardCost / total,
				Estimated: pool.Estimated || len(pool.Keys) > 1 || len(pool.Accounts) > 1,
			})
		}
	}
	return rows, nil
}

func poolRequestEvidence(accounts []string, stats map[string][]upstream.AccountGroupStat) string {
	allZero := len(accounts) > 0
	for _, account := range accounts {
		accountStats, ok := stats[account]
		if !ok {
			allZero = false
		}
		for _, stat := range accountStats {
			if stat.Requests == nil {
				allZero = false
			} else if *stat.Requests > 0 {
				return "has_requests"
			}
		}
	}
	if allZero {
		return "no_requests"
	}
	return ""
}
