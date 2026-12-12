package upstream

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"transithub/backend/internal/modules/notifications"
)

func TestRateNoticeDisplayUsesConfirmedPageCopy(t *testing.T) {
	multiplier := 2.0
	site := Site{ID: "site-copy", UserID: "user-copy", AdminAccountID: "workspace-copy", Name: "验收网站"}
	group := GroupInfo{ID: "group-copy", Name: "验收分组", Multiplier: &multiplier}
	bindings := []RateNoticeBinding{{AccountID: "7", AccountName: "登记账号", KeyID: "key-copy", AdminPlatform: "sub2api", Status: "active"}}
	observed := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		name        string
		bindings    []RateNoticeBinding
		assignments map[string]RateNoticeKeyAssignment
		level       notifications.Level
		title       string
		copy        string
	}{
		{"registered-known", bindings, map[string]RateNoticeKeyAssignment{"key-copy": {Confirmed: true, GroupID: group.ID}}, notifications.LevelUrgent, "已接入分组涨价", "验收网站·验收分组：上游倍率1×→2×，成本未知。按最近核实的分组判断。查看或知悉不会调整主站售价。"},
		{"registered-unknown", bindings, nil, notifications.LevelNormal, "验收网站的上游倍率发生变化", "接入待核实，请到分组健康核对账号和分组"},
		{"unmatched", nil, nil, notifications.LevelNormal, "验收网站的上游倍率发生变化", "未匹配到接入。"},
	} {
		t.Run(test.name, func(t *testing.T) {
			input, err := rateChangeNotice(site, group, 1, observed, test.bindings, test.assignments)
			if err != nil {
				t.Fatal(err)
			}
			if input.Level != test.level {
				t.Fatalf("classification changed: got %d", input.Level)
			}
			if test.title != "" && input.Content.Title != test.title {
				t.Fatalf("confirmed title missing: %q", input.Content.Title)
			}
			if !strings.Contains(input.Content.Summary, test.copy) {
				t.Fatalf("confirmed visible copy missing: %q", input.Content.Summary)
			}
			if input.SubjectID != site.ID || input.Content.Action == nil || input.Content.Action.SiteID != site.ID || input.Content.Action.FocusGroupID != group.ID {
				t.Fatal("page copy must keep original business identity and fixed action")
			}
			fixture := notifications.Notice{ID: "copy-" + test.name, AdminAccountID: site.AdminAccountID, Kind: input.Kind, SubjectType: input.SubjectType, SubjectID: input.SubjectID, Level: input.Level, DiscoveredAt: observed, CreatedAt: observed, Content: input.Content}
			raw, err := json.Marshal(fixture)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("[notification-copy-fixture]%s", raw)
		})
	}
}

func TestRateNoticeDisplayDoesNotKeepQuoteOrNestedURLCredentials(t *testing.T) {
	for _, unsafeName := range []string{
		"https://viewer:prefix'fixture-producer-tail@example.test/rates",
		"https://viewer:prefix\"fixture-producer-tail@example.test/rates",
		"https://safe.example/rates?next=https://viewer:fixture-producer-tail@example.test/child",
	} {
		for _, field := range []string{"site", "group"} {
			t.Run(field+"-"+unsafeName[:12], func(t *testing.T) {
				multiplier := 2.0
				site := Site{ID: "site-a", UserID: "user", AdminAccountID: "workspace-a", Name: "正常网站"}
				group := GroupInfo{ID: "7", Name: "正常分组", Multiplier: &multiplier}
				if field == "site" {
					site.Name = unsafeName
				} else {
					group.Name = unsafeName
				}
				input, err := rateChangeNotice(site, group, 1, time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC), nil, nil)
				if err != nil {
					t.Fatal("known safe destination should retain a readable rate-change fact")
				}
				raw, err := json.Marshal(input.Content)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(raw), "fixture-producer-tail") {
					t.Fatal("actual rate-change producer left a URL credential suffix in immutable notification content")
				}
				if input.SubjectID != "site-a" || input.Content.Action == nil || input.Content.Action.SiteID != "site-a" || input.Content.Action.FocusGroupID != "7" {
					t.Fatal("masking display names must preserve complete existing destination identifiers")
				}
			})
		}
	}
}

func TestRateNoticeBasisMatchesOnlyAffectedAccounts(t *testing.T) {
	bindings := []RateNoticeBinding{
		{AccountID: "1", AccountName: "实际", KeyID: "a", UpstreamGroupID: "A", UpstreamGroupName: "甲"},
		{AccountID: "2", AccountName: "登记", KeyID: "b", UpstreamGroupName: "乙"},
		{AccountID: "3", AccountName: "已删", KeyID: "c", UpstreamGroupID: "A"},
		{AccountID: "4", AccountName: "停用", KeyID: "d", Status: "disabled", UpstreamGroupID: "A"},
	}
	current := map[string]RateNoticeKeyAssignment{
		"a": {Confirmed: true, GroupID: "B", GroupName: "乙"},
		"b": {Reason: "读取未完成"},
		"c": {Deleted: true},
	}
	for _, tc := range []struct {
		id, name        string
		snapshot        map[string]RateNoticeKeyAssignment
		level           notifications.Level
		basis, accounts string
	}{
		{"A", "甲", current, notifications.LevelNormal, "按登记判断，未匹配", ""},
		{"B", "乙", current, notifications.LevelUrgent, "按最近核实的分组判断", "实际,登记"},
		{"", "乙", current, notifications.LevelUrgent, "按最近核实的分组判断", "实际,登记"},
		{"A", "甲", nil, notifications.LevelUrgent, "按登记分组判断", "实际,已删"},
		{"B", "乙 ", nil, notifications.LevelNormal, "按登记判断，未匹配", ""},
	} {
		got := classifyRateNotice(GroupInfo{ID: tc.id, Name: tc.name}, bindings, tc.snapshot)
		if got.level != tc.level || !strings.Contains(got.description, tc.basis) || strings.Join(got.accountNames, ",") != tc.accounts {
			t.Fatalf("group %q %q: %+v", tc.id, tc.name, got)
		}
	}
}

func TestRateNoticeCostSnapshotAndDirection(t *testing.T) {
	for _, tc := range []struct {
		old, next, recharge float64
		title, price        string
	}{
		{.8, .88, .1, "已接入分组涨价", "成本0.08×→0.088×"},
		{.88, .8, .1, "已接入分组降价", "成本0.088×→0.08×"},
		{0, .8, .1, "已接入分组涨价", "成本0×→0.08×"},
		{.8, 0, .1, "已接入分组降价", "成本0.08×→0×"},
		{1, 2, 0, "已接入分组涨价", "上游倍率1×→2×，成本未知"},
		{1, 1.0000000000000002, 1, "已接入分组涨价", "成本1×→1.0000000000000002×"},
	} {
		input, err := rateChangeNotice(Site{Name: "甲", RechargeRate: tc.recharge}, GroupInfo{Name: "组", Multiplier: &tc.next}, tc.old, time.Now(), []RateNoticeBinding{{AccountID: "1", UpstreamGroupName: "组"}}, nil)
		if err != nil || input.Content.Title != tc.title || !strings.Contains(input.Content.Summary, "按登记分组判断") {
			t.Fatalf("direction/basis: %v %q", err, input.Content.Summary)
		}
		if !strings.Contains(input.Content.Summary, tc.price) {
			t.Fatalf("cost summary %q did not include %q", input.Content.Summary, tc.price)
		}
		details := map[string]string{}
		for _, d := range input.Content.Details {
			details[d.Label] = d.Value
		}
		if tc.recharge == 0 {
			if details["变动前成本"] != "" || details["变动后成本"] != "" || !strings.Contains(input.Content.Summary, "成本未知") {
				t.Fatal("missing recharge must not invent costs")
			}
			continue
		}
		if details["变动前成本"] != strconv.FormatFloat(tc.old*tc.recharge, 'g', -1, 64) || details["变动后成本"] != strconv.FormatFloat(tc.next*tc.recharge, 'g', -1, 64) {
			t.Fatalf("costs not recorded with observation-time conversion: %v", details)
		}
		if tc.old == 0 && details["变化比例"] != "" {
			t.Fatal("zero baseline has no percentage")
		}
	}
}

func TestRateNoticeMixedUnknownAndConfirmedBindings(t *testing.T) {
	bindings := []RateNoticeBinding{
		{AccountID: "1", KeyID: "known", AccountName: "匹配", UpstreamGroupID: "A"},
		{AccountID: "1", KeyID: "other", AccountName: "匹配"},
		{AccountID: "2", KeyID: "stale", AccountName: "未核实"},
		{UpstreamGroupID: "A"},
	}
	fresh := map[string]RateNoticeKeyAssignment{"known": {Confirmed: true, GroupID: "B"}}
	for _, tc := range []struct {
		group          string
		snapshot       map[string]RateNoticeKeyAssignment
		level          notifications.Level
		basis, account string
	}{
		{"B", fresh, notifications.LevelUrgent, "按最近核实", "匹配"},
		{"A", fresh, notifications.LevelNormal, "接入待核实", ""},
		{"A", map[string]RateNoticeKeyAssignment{"known": {Reason: "正在更新"}}, notifications.LevelUrgent, "按登记分组判断", "匹配"},
		{"B", map[string]RateNoticeKeyAssignment{"known": {Reason: "已过期"}}, notifications.LevelNormal, "接入待核实", ""},
	} {
		got := classifyRateNotice(GroupInfo{ID: tc.group, Name: tc.group}, bindings, tc.snapshot)
		if got.level != tc.level || !strings.HasPrefix(got.description, tc.basis) || strings.Join(got.accountNames, ",") != tc.account {
			t.Fatalf("group %s mismatch: %+v", tc.group, got)
		}
	}
}
