package ai_call

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"transithub/backend/internal/modules/chanshui"
	"transithub/backend/internal/modules/group_rates"
	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/businesstime"
)

type billingSelector struct {
	SiteID       string `json:"siteId"`
	SiteName     string `json:"siteName"`
	ConnectionID string `json:"connectionId"`
	AccountID    string `json:"accountId"`
	AccountName  string `json:"accountName"`
	KeyID        string `json:"keyId"`
	GroupID      string `json:"groupId"`
	GroupName    string `json:"groupName"`
}

type billingTarget struct {
	billingSelector
	KeyName           string          `json:"keyName"`
	Group             string          `json:"group"`
	Model             string          `json:"model"`
	ModelContains     string          `json:"modelContains"`
	Types             []string        `json:"types"`
	From              string          `json:"from"`
	To                string          `json:"to"`
	StartDate         string          `json:"startDate"`
	EndDate           string          `json:"endDate"`
	Timezone          string          `json:"timezone"`
	RequestID         string          `json:"requestId"`
	UpstreamRequestID string          `json:"upstreamRequestId"`
	RecordID          string          `json:"recordId"`
	StatusCode        *int            `json:"statusCode"`
	ErrorCategory     string          `json:"errorCategory"`
	Keyword           json.RawMessage `json:"keyword"`
	Stream            *bool           `json:"stream"`
	RequestType       string          `json:"requestType"`
	BillingType       *int            `json:"billingType"`
	BillingMode       string          `json:"billingMode"`
	Page              int             `json:"page"`
	PageSize          int             `json:"pageSize"`
	MaxPages          int             `json:"maxPages"`
	BoundedTimeFilter bool            `json:"boundedTimeFilter"`
}

type billingInput struct {
	Mode    string          `json:"mode"`
	Targets []billingTarget `json:"targets"`
}

type billingBinding struct {
	ID, SiteID, GroupID, GroupName, KeyID string
}

type billingDirectory interface {
	billingBindings(context.Context, chanshui.Owner, billingSelector) ([]billingBinding, error)
}

type billingRecordReader interface {
	ReadAIBillingRecordsBatch(context.Context, string, string, string, []upstream.AIBillingRecordQuery, func(context.Context) bool, *upstream.AIReadSlots) []upstream.AIBillingRecords
}

type groupRateHistoryReader interface {
	AIHistory(context.Context, string, string, group_rates.AIHistoryQuery) (group_rates.AIHistoryPage, error)
}

func (s *Service) SetGroupRateHistory(reader groupRateHistoryReader) {
	s.upstreamRead.rateHistory = reader
}

func (r priceBindingRepository) billingBindings(ctx context.Context, owner chanshui.Owner, target billingSelector) ([]billingBinding, error) {
	rows, err := r.db.Query(ctx, `SELECT id,upstream_site_id,upstream_group_id,upstream_group_name,upstream_key_id
		FROM real_connections WHERE user_id=$1 AND workspace_admin_account_id=$2
		AND ($3='' OR upstream_site_id=$3) AND ($4='' OR id=$4)
		AND ($5='' OR admin_account_id=$5) AND ($6='' OR admin_account_name=$6)
		AND ($7='' OR upstream_key_id=$7) AND (admin_platform='' OR admin_platform='sub2api')
		ORDER BY id LIMIT 2`, owner.UserID, owner.WorkspaceID, target.SiteID, target.ConnectionID,
		target.AccountID, target.AccountName, target.KeyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []billingBinding{}
	for rows.Next() {
		var binding billingBinding
		if err := rows.Scan(&binding.ID, &binding.SiteID, &binding.GroupID, &binding.GroupName, &binding.KeyID); err != nil {
			return nil, err
		}
		out = append(out, binding)
	}
	return out, rows.Err()
}

type billingResult struct {
	KeyChanges []keySwitch `json:"keyChanges,omitempty"`
	Index      int         `json:"targetIndex"`
	Type       string      `json:"type,omitempty"`
	upstream.AIBillingSummary
	Timeline    []followPoint              `json:"timeline,omitempty"`
	History     []group_rates.AIHistoryRow `json:"history,omitempty"`
	Pagination  *billingPagination         `json:"pagination,omitempty"`
	HistoryNote string                     `json:"historyNote,omitempty"`
	Records     *[]map[string]any          `json:"records,omitempty"`
	PageTotals  map[string]any             `json:"pageTotals,omitempty"`
}

type billingPagination struct {
	Page        int   `json:"page"`
	PageSize    int   `json:"pageSize"`
	HasMore     bool  `json:"hasMore"`
	NextPage    *int  `json:"nextPage"`
	SourceTotal *int  `json:"sourceTotal,omitempty"`
	PagesRead   int   `json:"pagesRead,omitempty"`
	Scanned     int   `json:"scanned,omitempty"`
	Complete    *bool `json:"complete,omitempty"`
}

func billingProblem(status, reason string, retryable bool) billingResult {
	return billingResult{AIBillingSummary: upstream.AIBillingSummary{Status: status, Reason: reason, Retryable: retryable}}
}

// Every target is explicit. An unresolved or conflicting selector never
// widens the query to all sites or keys.
func (u *upstreamReadService) resolveBillingTarget(ctx context.Context, owner chanshui.Owner, target *billingSelector, mode string) (billingBinding, bool, error) {
	for _, value := range []string{target.SiteID, target.ConnectionID, target.AccountID} {
		if value != "" && !upstream.SafeAIBusinessID(value) {
			return billingBinding{}, false, errors.New("请使用已登记站点、账号、连接或 Key 业务编号")
		}
	}
	if target.KeyID != "" {
		number, err := strconv.ParseInt(target.KeyID, 10, 64)
		if err != nil || number <= 0 || strconv.FormatInt(number, 10) != target.KeyID {
			return billingBinding{}, false, errors.New("Key 请选择已登记的数字业务编号")
		}
	}
	for _, value := range []string{target.SiteName, target.AccountName} {
		if value != "" && !upstream.SafeAIBusinessLabel(value) {
			return billingBinding{}, false, errors.New("站点或账号名称无法确认为安全业务名称")
		}
	}
	directory, _ := u.bindings.(billingDirectory)
	if target.SiteName != "" {
		return billingBinding{}, false, errors.New("站点名称须先从当前工作区目录解析")
	}
	explicitBinding := target.ConnectionID != "" || target.AccountID != "" || target.AccountName != ""
	if target.SiteID == "" && !explicitBinding {
		return billingBinding{}, false, errors.New("请明确指定站点或已登记的主站对接账号")
	}
	if !explicitBinding && target.KeyID == "" {
		return billingBinding{}, false, nil
	}
	if directory == nil {
		return billingBinding{}, false, errors.New("当前服务无法读取已登记业务绑定")
	}
	rows, err := directory.billingBindings(ctx, owner, *target)
	if err != nil {
		return billingBinding{}, false, errors.New("读取已登记账号绑定失败，请检查调度站数据库")
	}
	if explicitBinding {
		if len(rows) == 0 && target.AccountID != "" {
			if reasons, ok := u.sessions.(interface {
				AccountMappingReason(context.Context, string, string, string) string
			}); ok {
				if reason := reasons.AccountMappingReason(ctx, owner.UserID, owner.WorkspaceID, target.AccountID); reason != "" {
					return billingBinding{}, false, errors.New(reason)
				}
			}
			return billingBinding{}, false, errors.New("这个账号尚未登记，请核对请求记录和上游登录状态")
		}
		if len(rows) != 1 || rows[0].SiteID == "" {
			return billingBinding{}, false, errors.New("所选账号无法唯一定位上游站点和 Key，请使用准确连接编号")
		}
		binding := rows[0]
		if target.SiteID != "" && target.SiteID != binding.SiteID {
			return billingBinding{}, false, errors.New("已登记账号与指定站点不一致")
		}
		if mode != "rate_history" && binding.KeyID == "" {
			return billingBinding{}, false, errors.New("所选账号没有可确认的上游 Key 业务编号，无法精确查询该账号的用量")
		}
		target.SiteID, target.KeyID = binding.SiteID, binding.KeyID
		target.ConnectionID, target.AccountID, target.AccountName = "", "", ""
		return binding, binding.KeyID != "", nil
	}
	// An explicit numeric Key ID can match several registrations of the same
	// upstream Key. It still identifies the Key, but its binding name is only
	// useful when a single independent connection ID is known.
	if len(rows) == 1 {
		return rows[0], true, nil
	}
	return billingBinding{}, len(rows) > 0, nil
}

type billingResolvedSelector struct {
	selector billingSelector
	binding  billingBinding
	knownKey bool
}

type billingJob struct {
	switches         []keySwitch
	mode             string
	target           billingTarget
	binding          billingBinding
	knownKey         bool
	accountSelection bool
	window           upstream.AIQueryWindow
	asOf             time.Time
	indices          []int
}

func billingTypes(mode string, types []string) ([]string, bool) {
	if len(types) == 0 {
		if mode == "request" {
			return []string{"consumption", "error", "refund"}, true
		}
		return []string{"consumption"}, true
	}
	if len(types) > 3 {
		return nil, false
	}
	for _, kind := range types {
		if !slices.Contains([]string{"consumption", "error", "refund"}, kind) {
			return nil, false
		}
	}
	return uniqueReadList(types), true
}

func (u *upstreamReadService) billingTargets(ctx context.Context, owner chanshui.Owner, inputs []billingInput, allowed func(context.Context) bool, budget int) [][]billingResult {
	type plannedTarget struct {
		mode   string
		target billingTarget
	}
	var targets []plannedTarget
	for _, input := range inputs {
		for _, target := range input.Targets {
			targets = append(targets, plannedTarget{input.Mode, target})
		}
	}
	byIndex := make([][]billingResult, len(targets))
	jobsByKey := map[string]*billingJob{}
	type resolvedKey struct {
		selector billingSelector
		history  bool
	}
	resolved := map[resolvedKey]billingResolvedSelector{}
	siteJobs := map[string][]*billingJob{}
	now := time.Now().UTC()
	for index, planned := range targets {
		target, mode := planned.target, planned.mode
		set := func(result billingResult) {
			byIndex[index] = []billingResult{result}
		}
		if ctx.Err() != nil {
			set(billingProblem("partial", "本次查询时间已到，该目标尚未读取，请减少目标后重试", true))
			continue
		}
		if target.SiteID == "" && target.SiteName == "" && target.ConnectionID == "" && target.AccountID == "" && target.AccountName == "" {
			set(billingProblem("invalid_input", "请明确指定站点或已登记的主站对接账号", false))
			continue
		}
		if mode != "rate_history" {
			types, ok := billingTypes(mode, target.Types)
			if !ok {
				set(billingProblem("invalid_input", "请选择消费、错误或退款记录类型", false))
				continue
			}
			target.Types = types
		}
		if mode != "rate_history" && len(target.Keyword) != 0 {
			set(billingProblem("not_supported", "账单查询支持明确业务条件；本站不提供正文关键词搜索", false))
			continue
		}
		if mode == "rate_history" && (len(target.Types) != 0 || target.KeyID != "" || target.KeyName != "" ||
			target.Group != "" || target.Model != "" || target.ModelContains != "" || target.RequestID != "" ||
			target.UpstreamRequestID != "" || target.RecordID != "" || target.StatusCode != nil || target.ErrorCategory != "" ||
			len(target.Keyword) != 0 || target.Stream != nil || target.RequestType != "" || target.BillingType != nil ||
			target.BillingMode != "" || target.MaxPages != 0 || target.BoundedTimeFilter) {
			set(billingProblem("not_supported", "倍率历史请指定站点、准确分组编号或唯一旧分组名称、时间和页码", false))
			continue
		}
		accountSelection := target.ConnectionID != "" || target.AccountID != "" || target.AccountName != ""
		selector := resolvedKey{target.billingSelector, mode == "rate_history"}
		identity, exists := resolved[selector]
		if !exists {
			binding, knownKey, err := u.resolveBillingTarget(ctx, owner, &target.billingSelector, mode)
			if err != nil {
				set(billingProblem("not_mapped", err.Error(), false))
				continue
			}
			identity = billingResolvedSelector{target.billingSelector, binding, knownKey}
			resolved[selector] = identity
		}
		target.billingSelector = identity.selector
		binding, knownKey := identity.binding, identity.knownKey
		var err error
		if !upstream.SafeAIBusinessID(target.SiteID) {
			set(billingProblem("invalid_input", "请使用已登记站点编号", false))
			continue
		}
		if mode == "summary" && (target.KeyName != "" && !upstream.SafeAIKeyBusinessName(target.KeyName, binding.ID) ||
			target.Model != "" && !upstream.SafeAIBusinessLabel(target.Model) || target.Group != "" && !upstream.SafeAIBusinessLabel(target.Group)) {
			set(billingProblem("invalid_input", "请使用已登记的安全 Key 业务名称、模型和分组名称", false))
			continue
		}
		if mode == "rate_history" {
			if (target.GroupID == "" && target.GroupName == "" && !accountSelection) || target.GroupID != "" && target.GroupName != "" ||
				target.GroupID != "" && !upstream.SafeAIBusinessID(target.GroupID) && !upstream.SafeAIBusinessLabel(target.GroupID) ||
				target.GroupName != "" && !upstream.SafeAIBusinessLabel(target.GroupName) {
				set(billingProblem("invalid_input", "请指定准确分组编号或唯一旧分组业务名称", false))
				continue
			}
			if target.Page == 0 {
				target.Page = 1
			}
			if target.PageSize == 0 {
				target.PageSize = 50
			}
			if target.Page < 1 || target.Page > 1000000 || target.PageSize < 1 || target.PageSize > 100 {
				set(billingProblem("invalid_input", "倍率历史页码须为正整数，单页最多100条", false))
				continue
			}
			if target.From == "" && target.To == "" && target.StartDate == "" && target.EndDate == "" {
				target.StartDate, target.EndDate = businesstime.DateAt(now.AddDate(0, 0, -6)), businesstime.DateAt(now)
			}
		}
		var window upstream.AIQueryWindow
		hasWindow := target.From != "" || target.To != "" || target.StartDate != "" || target.EndDate != ""
		if hasWindow || mode == "summary" || mode == "rate_history" || target.BoundedTimeFilter || target.Timezone != "" && target.Timezone != businesstime.Timezone {
			window, err = upstream.ParseAIQueryWindow(target.From, target.To, target.StartDate, target.EndDate, target.Timezone, now)
			if err != nil {
				set(billingProblem("invalid_input", err.Error(), false))
				continue
			}
		}
		if mode == "rate_history" && window.To.After(now) {
			window.To = now
		}
		keyBytes, _ := json.Marshal(struct {
			Mode             string
			Target           billingTarget
			Binding          billingBinding
			KnownKey         bool
			AccountSelection bool
		}{mode, target, binding, knownKey, accountSelection})
		key := string(keyBytes)
		if existing := jobsByKey[key]; existing != nil {
			existing.indices = append(existing.indices, index)
			continue
		}
		job := &billingJob{mode: mode, target: target, binding: binding, knownKey: knownKey, accountSelection: accountSelection, window: window, asOf: now, indices: []int{index}}
		if accountSelection && mode != "rate_history" {
			if repo, ok := u.bindings.(priceBindingRepository); ok {
				job.switches, err = repo.keySwitches(ctx, owner, job)
				if err != nil {
					set(billingProblem("storage_error", "读取换 Key 记录失败，请稍后重试", true))
					continue
				}
			}
		}
		jobsByKey[key] = job
		siteJobs[target.SiteID] = append(siteJobs[target.SiteID], job)
	}
	work := make(chan []*billingJob, len(siteJobs))
	for _, jobs := range siteJobs {
		work <- jobs
	}
	close(work)
	var workers sync.WaitGroup
	var budgetMu sync.Mutex
	remaining := budget
	for range min(3, len(siteJobs)) {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for jobs := range work {
				var queries []upstream.AIBillingRecordQuery
				var queryJobs []*billingJob
				for _, job := range jobs {
					if job.mode == "rate_history" {
						result := u.readBillingHistory(ctx, owner, job)
						for _, index := range job.indices {
							byIndex[index] = []billingResult{result}
						}
						continue
					}
					reserve := func(size int) bool {
						budgetMu.Lock()
						defer budgetMu.Unlock()
						if remaining <= 0 || size > remaining/len(job.indices) {
							return false
						}
						remaining -= size * len(job.indices)
						return true
					}
					for _, query := range billingQueries(job.mode, job, reserve) {
						queries = append(queries, query)
						queryJobs = append(queryJobs, job)
					}
				}
				if len(queries) == 0 {
					continue
				}
				reader, ok := u.sites.(billingRecordReader)
				var records []upstream.AIBillingRecords
				if ok {
					records = reader.ReadAIBillingRecordsBatch(ctx, owner.UserID, owner.WorkspaceID, jobs[0].target.SiteID, queries, allowed, u.slots)
				}
				for i, query := range queries {
					job := queryJobs[i]
					result := billingProblem("not_supported", "当前实例未提供上游账单明细读取能力", false)
					result.Type = query.Kind
					if i < len(records) {
						result = projectBillingRecords(job.mode, query.Kind, records[i])
					}
					if job.accountSelection && result.SiteID != "" {
						result.KeyChanges = job.switches
						if len(result.KeyChanges) > 0 {
							result.KeyIdentityNote += "查询时间内曾更换上游 Key，请用原站点和旧编号另查更换前的用量。"
						}
						if result.KeyIdentityNote != "" {
							result.KeyIdentityNote += "。"
						}
						result.KeyIdentityNote += "按当前对接的上游站点和 Key 查询。多个主站账号共用同一 Key 时，账单总额无法单独归属其中一个账号"
					}
					for _, index := range job.indices {
						byIndex[index] = append(byIndex[index], result)
					}
				}
			}
		}()
	}
	workers.Wait()
	results := make([][]billingResult, len(inputs))
	start := 0
	for i, input := range inputs {
		results[i] = []billingResult{}
		for j, entries := range byIndex[start : start+len(input.Targets)] {
			for _, entry := range entries {
				entry.Index = j
				results[i] = append(results[i], entry)
			}
		}
		start += len(input.Targets)
	}
	return results
}

func billingQueries(mode string, job *billingJob, reserve func(int) bool) []upstream.AIBillingRecordQuery {
	target := job.target
	results := make([]upstream.AIBillingRecordQuery, 0, len(target.Types))
	for _, kind := range target.Types {
		query := upstream.AIBillingSummaryQuery{
			SiteID: target.SiteID, Group: target.Group, Model: target.Model, KeyID: target.KeyID,
			GroupID: target.GroupID, GroupName: target.GroupName,
			KeyName: target.KeyName, BindingID: job.binding.ID, KnownKey: job.knownKey,
			Stream: target.Stream, RequestType: target.RequestType, BillingMode: target.BillingMode,
			BillingType: target.BillingType, Window: job.window, AsOf: job.asOf,
		}
		preferNative := mode == "summary" && kind == "consumption" && target.RequestID == "" && target.UpstreamRequestID == "" && target.RecordID == "" &&
			target.ModelContains == "" && target.StatusCode == nil && target.ErrorCategory == "" && !target.BoundedTimeFilter &&
			target.Page == 0 && target.PageSize == 0 && target.MaxPages == 0
		results = append(results, upstream.AIBillingRecordQuery{
			AIBillingSummaryQuery: query, Mode: mode, Kind: kind,
			ModelContains: target.ModelContains,
			RequestID:     target.RequestID, UpstreamRequestID: target.UpstreamRequestID, RecordID: target.RecordID,
			StatusCode: target.StatusCode, ErrorCategory: target.ErrorCategory,
			Page: target.Page, PageSize: target.PageSize, MaxPages: target.MaxPages,
			PreferNative: preferNative, ReservePage: reserve,
		})
	}
	return results
}

func projectBillingRecords(mode, kind string, source upstream.AIBillingRecords) billingResult {
	result := billingResult{Type: kind, AIBillingSummary: source.AIBillingSummary}
	if p := source.Pagination; p != nil {
		result.Pagination = &billingPagination{Page: p.Page, PageSize: p.PageSize, HasMore: p.HasMore, NextPage: p.NextPage,
			SourceTotal: p.SourceTotal, PagesRead: p.PagesRead, Scanned: p.Scanned, Complete: &p.Complete}
	}
	if source.Records == nil || source.Pagination == nil || source.Pagination.PagesRead == 0 {
		return result
	}
	rows := source.Records
	if mode != "summary" {
		result.Records = &rows
	}
	result.PageTotals = map[string]any{"matched_records": len(rows)}
	if len(rows) == 0 {
		return result
	}
	fields := strings.Fields("quota actual_cost total_cost prompt_tokens completion_tokens input_tokens output_tokens cache_tokens cache_creation_tokens cache_read_tokens")
	for _, field := range fields {
		sum := new(big.Rat)
		complete := true
		for _, row := range rows {
			amount, ok := mainDecimal(row[field])
			if !ok {
				complete = false
				break
			}
			sum.Add(sum, amount)
		}
		if complete {
			result.PageTotals[field] = json.Number(mainExactDecimal(sum))
		}
	}
	if basis := result.AmountBasis; basis != nil {
		field := "actual_cost"
		if basis.RawUnit == "quota" {
			field = "quota"
		}
		// A single verified conversion basis applies to every returned row and
		// its covered amount; raw original amounts remain exact separately.
		convert := func(value any) *float64 {
			amount, ok := mainDecimal(value)
			if !ok {
				return nil
			}
			v, _ := amount.Float64()
			if basis.RawUnit == "quota" {
				if basis.QuotaPerUnit == nil || *basis.QuotaPerUnit <= 0 {
					return nil
				}
				v /= *basis.QuotaPerUnit
			}
			if math.IsInf(v, 0) || math.IsNaN(v) {
				return nil
			}
			return &v
		}
		basis.StationAmount = convert(result.PageTotals[field])
		if basis.StationAmount != nil && basis.DisplayRate != nil {
			v := *basis.StationAmount * *basis.DisplayRate
			if !math.IsInf(v, 0) && !math.IsNaN(v) {
				basis.DisplayAmount = &v
			}
		}
		if basis.CurrentRechargeRate != nil {
			basis.AccountingReference = upstream.AIReadAccountingAmount(basis.StationAmount, *basis.CurrentRechargeRate)
		}
		if mode != "summary" {
			for _, row := range rows {
				if amount := convert(row[field]); amount != nil {
					row["station_amount"] = *amount
					if basis.CurrentRechargeRate != nil {
						row["accounting_reference"] = upstream.AIReadAccountingAmount(amount, *basis.CurrentRechargeRate)
					}
				}
			}
		}
		basis.ConversionNote += "。金额合计仅对应本次已读取的匹配记录"
	}
	return result
}

func (u *upstreamReadService) readBillingHistory(ctx context.Context, owner chanshui.Owner, job *billingJob) billingResult {
	if u.rateHistory == nil {
		return billingProblem("not_supported", "当前实例未提供分组倍率历史读取能力", false)
	}
	if job.accountSelection {
		reader, ok := u.bindings.(followHistoryReader)
		if !ok {
			return billingProblem("not_supported", "该工作区无法读取账号对接记录", false)
		}
		return u.accountHistory(ctx, owner, job, reader)
	}
	page, err := u.rateHistory.AIHistory(ctx, owner.UserID, owner.WorkspaceID, group_rates.AIHistoryQuery{
		SiteID: job.target.SiteID, GroupID: job.target.GroupID, GroupName: job.target.GroupName,
		From: job.window.From, To: job.window.To, Page: job.target.Page, PageSize: job.target.PageSize,
	})
	if errors.Is(err, group_rates.ErrAIHistoryAmbiguous) {
		return billingProblem("not_mapped", group_rates.ErrAIHistoryAmbiguous.Error(), false)
	}
	if err != nil {
		return billingProblem("storage_error", "读取当前工作区倍率历史失败，请核对站点、分组和数据库后重试", true)
	}
	for index := range page.Items {
		row := &page.Items[index]
		if !upstream.SafeAIBusinessID(row.ID) {
			row.ID = ""
		}
		if !upstream.SafeAIBusinessID(row.SiteID) {
			row.SiteID = ""
		}
		if !upstream.SafeAIBusinessLabel(row.SiteName) {
			row.SiteName = ""
		}
		if !upstream.SafeAIBusinessLabel(row.GroupName) {
			row.GroupName = ""
		}
		if !upstream.SafeAIBusinessID(row.GroupID) && !upstream.SafeAIBusinessLabel(row.GroupID) {
			row.GroupID = ""
		}
		if row.Platform != string(upstream.PlatformNewAPI) && row.Platform != string(upstream.PlatformSub2API) {
			row.Platform = ""
		}
	}
	result := billingResult{
		AIBillingSummary: upstream.AIBillingSummary{
			Status: "ok", Source: "local_group_rate_history", Window: &job.window,
		},
		History: page.Items, Pagination: &billingPagination{Page: page.Page, PageSize: page.PageSize, HasMore: page.HasMore, NextPage: page.NextPage},
		HistoryNote: "首次记录及最后确认是调度站保存的观察时间；已删除或缺失采样时间的最后确认未知。充值倍率为当前配置参考，历史充值倍率未核实。",
	}
	if len(page.Items) == 0 {
		result.Status = "no_data"
		result.Reason = "指定工作区、站点、分组及时间页没有保留的倍率记录"
	} else {
		result.SiteID, result.SiteName, result.Platform = page.Items[0].SiteID, page.Items[0].SiteName, upstream.Platform(page.Items[0].Platform)
	}
	return result
}
