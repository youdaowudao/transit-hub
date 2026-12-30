package ai_call

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"transithub/backend/internal/modules/chanshui"
	"transithub/backend/internal/modules/upstream"
	"transithub/backend/internal/shared/modelcatalog"
)

type mainQueryPlatform interface {
	AIMainRead(context.Context, upstream.Session, string, url.Values, []int64) (map[string]any, error)
}

func (s *Service) mainReadAvailable() bool {
	if s.upstreamRead == nil {
		return false
	}
	_, ok := s.upstreamRead.platform.(mainQueryPlatform)
	return ok
}

type mainQueryRequest struct {
	WorkspaceID string          `json:"workspaceId"`
	Queries     []mainQueryItem `json:"queries"`
}

type mainQueryResult struct {
	requiresMainRead bool
	ID               string            `json:"id"`
	Type             string            `json:"type"`
	View             string            `json:"view"`
	Status           string            `json:"status"`
	Sources          []mainQuerySource `json:"sources,omitempty"`
	Window           map[string]any    `json:"window,omitempty"`
	Data             []mainQueryPart   `json:"data,omitempty"`
	Aggregate        map[string]any    `json:"aggregate,omitempty"`
	Timeline         []map[string]any  `json:"timeline,omitempty"`
	Missing          []string          `json:"missing,omitempty"`
	Error            *chanshui.Problem `json:"error,omitempty"`
}

type mainQueryPart struct {
	Source      string `json:"source"`
	SourceIndex int    `json:"sourceIndex"`
	Value       any    `json:"value"`
}

type mainQuerySource struct {
	Path       string            `json:"path"`
	Method     string            `json:"method"`
	Status     string            `json:"status"`
	ReceivedAt time.Time         `json:"receivedAt,omitempty"`
	Window     map[string]string `json:"window,omitempty"`
	Filters    map[string]string `json:"filters,omitempty"`
	IDs        []int64           `json:"ids,omitempty"`
}

type mainQueryBatch struct {
	consumedPages     []diagnosticPageKey
	diagnosticRevoked bool
	diagnosticIPs     sourceIPs
	service           *Service
	owner             chanshui.Owner
	session           upstream.Session
	allowed           func(context.Context, bool) bool
	platform          mainQueryPlatform
	asOf              time.Time
	mu                sync.Mutex
	cached            map[string]*mainQueryCached
	outputSize        int
	outputFull        bool
	rosterBytes       int
}

type mainQueryCached struct {
	done   chan struct{}
	value  any
	source mainQuerySource
	err    error
}

var errMainDetailsDisabled = errors.New("当前工作区未授权读取所连接主站的明细")

func (s *Service) mainQuery(w http.ResponseWriter, r *http.Request) {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		fail(w, 415, makeProblem("input", "请使用 application/json 提交主站查询；未执行读取", "not_started", true))
		return
	}
	var input mainQueryRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	decoder.DisallowUnknownFields()
	var tail any
	if decoder.Decode(&input) != nil || decoder.Decode(&tail) != io.EOF || len(input.Queries) == 0 {
		fail(w, 422, makeProblem("input", "请提供有效的 queries 查询列表和已公开的业务参数；未执行读取", "not_started", true))
		return
	}
	workspaces, ok := s.allowedForFeature(w, r, input.WorkspaceID, "main-read")
	if !ok {
		return
	}
	if len(workspaces) != 1 {
		fail(w, 409, makeProblem("workspace", "请先使用 /api/ai/workspaces?feature=main-read 选择一个主站工作区；未执行读取", "not_started", true))
		return
	}
	owner := workspaces[0].Owner
	if !s.upstreamRead.begin(owner, "main") {
		fail(w, 429, makeProblem("read", "当前工作区已有 AI 数据读取，请等待查询结束后重试", "not_started", true))
		return
	}
	defer s.upstreamRead.end(owner, "main")
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	session, exists, err := s.upstreamRead.sessions.StoredSession(ctx, owner.UserID, owner.WorkspaceID)
	if err != nil || !exists || session.Platform != upstream.PlatformSub2API {
		fail(w, 503, makeProblem("main", "当前工作区没有可用的 Sub2API 主站连接，请在工作区检查主站登录后重试", "not_started", true))
		return
	}
	ips := sourceIP(r)
	allowed := func(checkCtx context.Context, details bool) bool {
		list, err := s.store.mainWorkspaces(checkCtx, ips, owner.WorkspaceID)
		return err == nil && len(list) == 1 && list[0].Owner == owner && (!details || (list[0].MainDetailsOrigin != "" && list[0].MainDetailsOrigin == session.BaseURL))
	}
	batch := &mainQueryBatch{service: s, owner: owner, session: session, allowed: allowed, platform: s.upstreamRead.platform.(mainQueryPlatform), asOf: time.Now(), cached: make(map[string]*mainQueryCached)}
	result := make([]mainQueryResult, len(input.Queries))
	seen := make(map[string]bool, len(input.Queries))
	var jobs []int
	for i, item := range input.Queries {
		if !requestIDPattern.MatchString(item.ID) || upstream.UnsafeAIQueryText(item.ID) || seen[item.ID] {
			result[i] = mainQueryResult{Status: "invalid", Error: makeProblem("input", "每项查询应提供唯一的字母、数字、下划线或连字符编号", "not_started", true)}
			continue
		}
		seen[item.ID] = true
		jobs = append(jobs, i)
	}
	// Parallelize independent views within the same existing four-read budget.
	queue := make(chan int, len(jobs))
	for _, i := range jobs {
		queue <- i
	}
	close(queue)
	var workers sync.WaitGroup
	for i := 0; i < min(4, len(jobs)); i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for index := range queue {
				result[index] = batch.execute(ctx, input.Queries[index])
			}
		}()
	}
	workers.Wait()
	if !allowed(r.Context(), false) {
		fail(w, 403, makeProblem("permission", "主站运营读取许可或来源 IP 已变化，请核对 AI 调用设置；未返回查询结果", "not_started", false))
		return
	}
	// A revoked detail grant must not expose detail data that completed before it.
	hasDetails := false
	for _, item := range result {
		for _, part := range item.Data {
			if mainDetailPath(part.Source) {
				hasDetails = true
			}
		}
	}
	if hasDetails && !allowed(r.Context(), true) {
		for i := range result {
			item := &result[i]
			kept := item.Data[:0]
			removed := false
			for _, part := range item.Data {
				if mainDetailPath(part.Source) {
					removed = true
					continue
				}
				kept = append(kept, part)
			}
			if !removed {
				continue
			}
			item.Data = kept
			if len(item.Timeline) > 0 {
				retained := item.Timeline[:0]
				for _, row := range item.Timeline {
					path, _ := row["source"].(string)
					if !mainDetailPath(path) {
						retained = append(retained, row)
					}
				}
				item.Timeline = retained
			}
			item.Status = "partial"
			if len(kept) == 0 {
				item.Status = "unavailable"
			}
			item.Missing = append(item.Missing, "明细许可已变化，请检查工作区设置后重试")
			for j := range item.Sources {
				if mainDetailPath(item.Sources[j].Path) {
					item.Sources[j].Status = "unavailable"
				}
			}
		}
	}

	reply(w, 200, map[string]any{"workspaceId": owner.WorkspaceID, "results": result, "units": map[string]string{"amount": "USD", "tokens": "tokens", "duration": "ms", "cache_hit_rate": "percent"}})
}

func (b *mainQueryBatch) execute(ctx context.Context, item mainQueryItem) mainQueryResult {
	result := mainQueryResult{ID: item.ID, Type: item.Type, View: item.View, Status: "ok"}
	if item.Type == "catalog" && item.View == "capabilities" {
		if len(item.Filters) != 0 {
			result.Status = "invalid"
			result.Error = makeProblem("input", "能力查询不接受筛选参数", "not_started", true)
			return result
		}
		value := mainObject{"views": mainCapabilities(), "detail_granted": b.allowed(ctx, true), "source_authorization": "主站按已配置连接的实际权限返回数据；支持的视图不代表当前源版本或身份必然可读", "caddy": mainObject{"endpoint": "/api/ai/caddy-query", "request": mainObject{"anchor": "request 视图只接受 usage_id 或 error_id，单条用量或错误明细的正整数行号，超过 2^53-1 请用十进制字符串", "continuation": "同一明细行号和返回的 page.recheck，失效时重查第一页", "permission": "须工作区同时授权主站、明细和 Caddy 读取，并批准对应来源和域名"}, "fields": []string{"duration_ms", "bytes_read", "size", "status", "remote_ip", "remote_port", "client_ip", "protocol", "tls", "request_id", "client_request_id"}}}
		value["request_review"] = mainObject{
			"endpoint": "/api/ai/request-review", "method": "POST",
			"input":   "仅在管理员要求复查时提供 workspaceId、review_id，续页附同一编号和 page.recheck。复查号由主站管理员提供，每次读取一页。",
			"meaning": "按 request_ref 与 ws_turn 分开核对，连接指标属于握手。写出成功或 HTTP 200 都无法证明客户端已收到。请同时报告未观测项、采集缺口及可重查条件。",
		}
		b.appendResult(&result, value, mainQuerySource{Path: "Hub", Method: "local", Status: "ok", ReceivedAt: time.Now().UTC()}, nil)
		return result
	}
	plan, err := planMainQuery(item, b.asOf)
	if err != nil {
		result.Status = "invalid"
		if upstream.UnsafeAIQueryText(result.Type) || !requestIDPattern.MatchString(result.Type) {
			result.Type = ""
		}
		if upstream.UnsafeAIQueryText(result.View) || !requestIDPattern.MatchString(result.View) {
			result.View = ""
		}
		if errors.Is(err, errMainUnsupported) {
			result.Status = "unsupported"
		}
		result.Error = makeProblem("input", err.Error(), "not_started", true)
		return result
	}
	result.Window = plan.Window
	result.Missing = append(result.Missing, plan.Missing...)
	for _, call := range plan.Calls {
		b.appendCall(ctx, &result, call)
	}
	if item.Type == "logs" && item.View == "timeline" {
		b.timeline(ctx, &result, plan)
	}

	if plan.TargetGroup != "" {
		path := "Hub 已有分组目标与绑定"
		if plan.TargetSupply {
			path = "主站分组账号目录"
		}
		source := mainQuerySource{Path: path, Method: "GET", Status: "unavailable", Filters: map[string]string{"group_id": plan.TargetGroup}}
		key, _ := json.Marshal([]any{path, plan.TargetGroup, plan.TargetModels})
		value, source, err := b.readCached(ctx, string(key), source, func() (any, error) {
			if plan.TargetSupply {
				for _, part := range result.Data {
					if part.Source == "/api/v1/admin/groups/"+plan.TargetGroup {
						if groupInfo, ok := part.Value.(map[string]any); ok {
							return b.supply(ctx, plan.TargetGroup, plan.TargetModels, groupInfo)
						}
					}
				}
				return nil, errors.New("主站分组配置未读取成功")
			}
			return b.catalogTargets(ctx, plan.TargetGroup, plan.TargetModels)
		})
		b.appendResult(&result, value, source, err)
	}
	if item.Type == "usage" && item.View == "successRate" {
		result.Aggregate = aggregateMainSuccessRate(result.Data)
	}
	if plan.Rolling && len(result.Data) == len(plan.Calls) {
		var missing []string
		result.Aggregate, missing = aggregateMainUsage(result.Data)
		if len(missing) > 0 {
			result.Missing = append(result.Missing, "部分时段未提供以下完整字段，未计算其滚动总计："+strings.Join(missing, ", "))
		}
	}
	if len(result.Missing) > 0 {
		result.Status = "partial"
		if len(result.Data) == 0 {
			result.Status = "unavailable"
		}
	}
	return result
}

func mainDetailPath(path string) bool {
	return path == "/api/v1/admin/usage" || ((strings.HasPrefix(path, "/api/v1/admin/users/") || strings.HasPrefix(path, "/api/v1/admin/groups/")) && strings.HasSuffix(path, "/api-keys"))
}

var errMainBudget = errors.New("本批安全结果超过 8 MiB，请缩小范围或分页续查")

func (b *mainQueryBatch) reserve(value any) bool {
	raw, err := json.Marshal(value)
	if err != nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.outputFull || b.outputSize+len(raw) > 8<<20 {
		b.outputFull = true
		return false
	}
	b.outputSize += len(raw)
	return true
}

func (b *mainQueryBatch) read(ctx context.Context, call mainReadCall) (any, mainQuerySource, error) {
	method := "GET"
	if len(call.IDs) > 0 {
		method = "POST"
	}
	source := mainQuerySource{Path: call.Path, Method: method, Status: "unavailable", Window: mainSourceWindow(call), Filters: mainSourceFilters(call.Query), IDs: call.IDs}
	if ctx.Err() != nil {
		return nil, source, ctx.Err()
	}
	diagnostic := call.Path == diagnosticPath
	if diagnostic != (call.Projection == "requestDiagnostic") || diagnostic && (!call.Details || call.finishDiagnostic == nil) {
		return nil, source, errMainDetailsDisabled
	}
	if call.Details && !b.allowed(ctx, true) {
		return nil, source, errMainDetailsDisabled
	}
	key, _ := json.Marshal([]any{call.Path, call.Query.Encode(), call.IDs, call.Projection, call.Details, call.pageRef})
	return b.readCached(ctx, string(key), source, func() (any, error) {
		scope, err := upstream.WithAIMainRead(ctx, b.session.BaseURL, func(checkCtx context.Context) bool { return b.allowed(checkCtx, call.Details) }, b.service.upstreamRead.slots)
		if err != nil {
			return nil, err
		}
		if diagnostic {
			scope, err = upstream.WithRequestDiagnostic(scope, call.diagnosticCursor)
			if err != nil {
				return nil, err
			}
		}
		envelope, err := b.platform.AIMainRead(scope, b.session, call.Path, call.Query, call.IDs)
		if err != nil {
			return nil, err
		}
		result, err := projectMainRead(call, envelope)
		if err != nil {
			return nil, err
		}
		if diagnostic {
			if !b.allowed(ctx, true) {
				return nil, errMainDetailsDisabled
			}
			doc, ok := result.(mainObject)
			if !ok {
				return nil, errDiagnosticFormat
			}
			// Take ownership of the continuation before the batch cache stores
			// the projected evidence. Only the local reference can be reused.
			return call.finishDiagnostic(doc)
		}
		return result, nil
	})
}

func (b *mainQueryBatch) readCached(ctx context.Context, key string, source mainQuerySource, fetch func() (any, error)) (any, mainQuerySource, error) {
	if ctx.Err() != nil {
		return nil, source, ctx.Err()
	}
	b.mu.Lock()
	if b.outputFull {
		b.mu.Unlock()
		return nil, source, errMainBudget
	}
	if entry := b.cached[key]; entry != nil {
		b.mu.Unlock()
		select {
		case <-entry.done:
			return entry.value, entry.source, entry.err
		case <-ctx.Done():
			return nil, source, ctx.Err()
		}
	}
	entry := &mainQueryCached{done: make(chan struct{}), source: source}
	b.cached[key] = entry
	b.mu.Unlock()
	defer close(entry.done)
	entry.value, entry.err = fetch()
	entry.source.ReceivedAt = time.Now().UTC()
	if entry.err == nil {
		entry.source.Status = "ok"
	}
	return entry.value, entry.source, entry.err
}

func mainQueryReason(err error) string {
	if errors.Is(err, errMainBudget) {
		return errMainBudget.Error()
	}
	if errors.Is(err, errMainDetailsDisabled) {
		return "当前工作区尚未授权读取此主站的明细，请在 AI 调用设置中开启主站明细读取"
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return "主站查询时间已到或被取消，请缩小查询范围再试"
	}
	var response *upstream.RequestError
	if errors.As(err, &response) {
		switch response.StatusCode {
		case 401, 403:
			return "主站拒绝该项读取，请检查当前工作区登录和接口读取权限"
		case 404:
			return "主站未提供该读取接口或对象，请核对主站接口版本和编号"
		case 429:
			return "主站限制请求频率，请稍后重试"
		}
	}
	return "未能读取或确认该项主站数据，请检查主站接口状态与服务版本后重试"
}

// The directory and roster depend on the selected group and session, not on
// requested models. Share these safe business reads within this batch.
func (b *mainQueryBatch) catalogTargets(ctx context.Context, group string, models []string) (any, error) {
	value, _, err := b.readCached(ctx, "catalog-group-directory", mainQuerySource{}, func() (any, error) {
		groups, err := b.service.upstreamRead.mainGroups(ctx, b.session, func(c context.Context) bool { return b.allowed(c, false) })
		if err != nil {
			return nil, err
		}
		ids := make(map[string]bool, len(groups))
		for _, g := range groups {
			ids[g.ID] = true
		}
		return ids, nil
	})
	if err != nil {
		return nil, err
	}
	if !value.(map[string]bool)[group] {
		return nil, errReadGroup
	}
	roster, err := b.catalogRoster(ctx, group)
	if err != nil {
		return nil, err
	}
	targets, _, err := b.service.upstreamRead.targetsFromRoster(ctx, b.owner, group, models, nil, roster, false)
	return targets, err
}

func (b *mainQueryBatch) catalogRoster(ctx context.Context, group string) ([]upstream.AdminGroupAccountInfo, error) {
	key := "catalog-group-roster:" + group
	value, _, err := b.readCached(ctx, key, mainQuerySource{}, func() (any, error) {
		scope, err := upstream.WithAIRead(ctx, b.session.BaseURL, true, func(c context.Context) bool { return b.allowed(c, false) }, b.service.upstreamRead.slots)
		if err != nil {
			return nil, err
		}
		accounts, err := b.service.upstreamRead.platform.ListAdminGroupAccountsContext(scope, b.session, upstream.AdminGroupInfo{ID: group})
		if err != nil {
			return nil, err
		}
		roster := make([]upstream.AdminGroupAccountInfo, 0, len(accounts))
		// The output budget does not account for an internal roster's unused
		// models. Bound additional retained memory across all groups using a
		// conservative estimate of strings, slice entries and map entries.
		const rosterBudget = 8 << 20
		retainedBytes := 0
		for _, account := range accounts {
			roster = append(roster, upstream.AdminGroupAccountInfo{
				ID: account.ID, Name: account.Name, Platform: account.Platform, GroupIDs: account.GroupIDs,
				ModelMapping: account.ModelMapping, ModelMappingKnown: account.ModelMappingKnown, OpenAIPassthrough: account.OpenAIPassthrough,
				Status: account.Status, Schedulable: account.Schedulable, RateLimitResetAt: account.RateLimitResetAt,
				OverloadUntil: account.OverloadUntil, TempUnschedulableUntil: account.TempUnschedulableUntil,
				AutoPauseOnExpired: account.AutoPauseOnExpired, ExpiresAt: account.ExpiresAt,
			})
			if retainedBytes <= rosterBudget {
				retainedBytes += 512 + len(account.ID) + len(account.Name) + len(account.Platform) + len(account.Status)
				for _, id := range account.GroupIDs {
					retainedBytes += 16 + len(id)
				}
				for model, mapped := range account.ModelMapping {
					retainedBytes += 64 + len(model) + len(mapped)
					if retainedBytes > rosterBudget {
						break
					}
				}
			}
		}
		b.mu.Lock()
		if retainedBytes > rosterBudget-b.rosterBytes {
			// Current waiters still receive the result. Later callers can use
			// the original lookup without accumulating unbounded cached rosters.
			delete(b.cached, key)
		} else {
			b.rosterBytes += retainedBytes
		}
		b.mu.Unlock()
		return roster, nil
	})
	if err != nil {
		return nil, err
	}
	return value.([]upstream.AdminGroupAccountInfo), nil
}

// supply reports only the accounts whose explicit model mapping and recorded
// availability establish configured support. A real scheduling decision may
// also depend on the live scheduler, group allowlist and user constraints.
func (b *mainQueryBatch) supply(ctx context.Context, group string, models []string, groupInfo map[string]any) (any, error) {
	accounts, err := b.catalogRoster(ctx, group)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	results := make([]map[string]any, 0, len(models))
	for _, model := range models {
		candidates, unknown := 0, 0
		groupAllowed, groupKnown := configuredGroupModelAllowed(groupInfo, model)
		if !groupKnown || !groupAllowed {
			var count any
			if groupKnown {
				count = 0
			}
			results = append(results, map[string]any{"model": model, "configuredCandidates": count, "groupAllowsModel": func() any {
				if groupKnown {
					return groupAllowed
				}
				return nil
			}(), "actualSchedulableCount": nil})
			continue
		}
		matched := []map[string]any{}
		for _, account := range accounts {
			if len(account.GroupIDs) > 0 && !slices.Contains(account.GroupIDs, group) {
				continue
			}
			if account.Status == "" || account.Schedulable == nil {
				unknown++
				continue
			}
			if account.Status != "active" || !*account.Schedulable {
				continue
			}
			if futureTime(account.RateLimitResetAt, now) || futureTime(account.OverloadUntil, now) || futureTime(account.TempUnschedulableUntil, now) {
				continue
			}
			if account.AutoPauseOnExpired != nil && *account.AutoPauseOnExpired && account.ExpiresAt != nil && !account.ExpiresAt.After(now) {
				continue
			}
			if !account.ModelMappingKnown || len(account.ModelMapping) == 0 || account.OpenAIPassthrough {
				unknown++
				continue
			}
			_, supported := account.ModelMapping[model]
			for mapping := range account.ModelMapping {
				if strings.HasSuffix(mapping, "*") && strings.HasPrefix(model, strings.TrimSuffix(mapping, "*")) {
					supported = true
					break
				}
			}
			if !supported {
				continue
			}
			mapped := modelcatalog.MappedModel(account.ModelMapping, model)
			if !validReadText(mapped, 256) {
				unknown++
				continue
			}
			candidates++
			matched = append(matched, map[string]any{"accountId": account.ID, "name": account.Name, "mappedModel": mapped})
		}
		results = append(results, map[string]any{"model": model, "configuredCandidates": candidates, "unknownEligibility": unknown, "accounts": matched, "actualSchedulableCount": nil})
	}
	return map[string]any{"groupId": group, "models": results, "accountCount": len(accounts), "coverage": "已知分组白名单与明确账号映射、当前记录未停调或临停的配置候选；实时主站调度供给仍未知"}, nil
}

func futureTime(value *time.Time, now time.Time) bool { return value != nil && value.After(now) }

// The source stats window has inclusive calendar dates or exclusive exact
// endpoints; don't echo arbitrary input or query values in response metadata.
func mainSourceWindow(call mainReadCall) map[string]string {
	query := call.Query
	window := map[string]string{}
	for _, key := range []string{"start_time", "end_time", "start_date", "end_date", "timezone", "period", "time_range", "window"} {
		if value := query.Get(key); value != "" {
			window[key] = value
		}
	}
	if call.Projection == "dashboard" && query.Get("include_stats") == "true" {
		window["kind"] = "source_today_and_lifetime"
		window["coverage"] = "全站今日及累计统计（含今日活跃人数），使用主站时区；其他默认日期不限定这些总览字段"
	}
	// These legacy dashboard handlers use midnight + 24 hours, unlike the
	// usage-stats calendar boundary. Only disclose the different actual end.
	if query.Has("start_date") && query.Get("match_usage_filters") != "true" && mainHas("models groupsUsage usersBreakdown activeUsers userTrend keyTrend userRanking", call.Projection) {
		loc, err := time.LoadLocation(query.Get("timezone"))
		if err == nil {
			start, e1 := time.ParseInLocation("2006-01-02", query.Get("start_date"), loc)
			end, e2 := time.ParseInLocation("2006-01-02", query.Get("end_date"), loc)
			if e1 == nil && e2 == nil {
				actualEnd := end.Add(24 * time.Hour)
				window["effective_start_time"] = start.Format(time.RFC3339)
				window["effective_end_time"] = actualEnd.Format(time.RFC3339)
				if !actualEnd.Equal(end.AddDate(0, 0, 1)) {
					window["calendar_end_differs"] = "true"
				}
			}
		}
	}
	return window
}

func mainSourceFilters(query url.Values) map[string]string {
	filters := map[string]string{}
	for _, key := range []string{"user_id", "api_key_id", "account_id", "group_id", "group", "api_key_group_id", "request_id", "task_id", "page", "page_size", "limit", "top_n", "platform", "model", "model_source", "display", "kind", "sort_by", "sort_order", "include_window_stats", "include_running", "include_avoidance", "include_scheduler_score", "include_upstream_errors", "include_video_pricing_comparison", "include_pricing_anomalies", "status", "status_codes", "phase", "scope", "dimension", "reason", "route_family", "protocol", "metric", "send_state"} {
		if value := strings.Join(query[key], ","); value != "" {
			if !upstream.LooksLikeAICredential(value) {
				filters[key] = value
			}
		}
	}
	return filters
}

func aggregateMainUsage(parts []mainQueryPart) (map[string]any, []string) {
	fields := strings.Fields("total_requests total_input_tokens total_output_tokens total_cache_tokens total_cache_creation_tokens total_cache_read_tokens total_tokens total_cost total_actual_cost total_account_cost")
	out := map[string]any{}
	var missing []string
	for _, field := range fields {
		sum := new(big.Rat)
		complete := true
		for _, part := range parts {
			object, ok := part.Value.(map[string]any)
			if !ok {
				complete = false
				break
			}
			number, ok := mainDecimal(object[field])
			if !ok {
				complete = false
				break
			}
			sum.Add(sum, number)
		}
		if complete {
			out[field] = json.Number(mainExactDecimal(sum))
		} else {
			missing = append(missing, field)
		}
	}
	input, i := mainInteger(out["total_input_tokens"])
	created, c := mainInteger(out["total_cache_creation_tokens"])
	read, r := mainInteger(out["total_cache_read_tokens"])
	out["cache_hit_rate"] = nil
	if i && c && r {
		denominator := new(big.Int).Add(input, created)
		denominator.Add(denominator, read)
		out["cache_denominator"] = json.Number(denominator.String())
		if denominator.Sign() > 0 {
			percent := new(big.Rat).SetFrac(new(big.Int).Mul(read, big.NewInt(100)), denominator)
			out["cache_hit_rate"] = json.Number(percent.FloatString(8))
		}
	}
	return out, missing
}

func mainDecimal(value any) (*big.Rat, bool) {
	var text string
	switch v := value.(type) {
	case json.Number:
		text = v.String()
	case float64:
		text = strconv.FormatFloat(v, 'g', -1, 64)
	case int64:
		text = strconv.FormatInt(v, 10)
	case int:
		text = strconv.Itoa(v)
	default:
		return nil, false
	}
	if len(text) > 100 {
		return nil, false
	}
	if i := strings.IndexAny(text, "eE"); i >= 0 {
		exponent, err := strconv.Atoi(text[i+1:])
		if err != nil || exponent > 100 || exponent < -100 {
			return nil, false
		}
	}
	return new(big.Rat).SetString(text)
}

// Decimal inputs have a denominator consisting solely of powers of two and
// five. Use the minimal exact decimal scale rather than rounding USD totals.
func mainExactDecimal(value *big.Rat) string {
	den := new(big.Int).Set(value.Denom())
	one := big.NewInt(1)
	scale := 0
	for _, factor := range []int64{2, 5} {
		f := big.NewInt(factor)
		count := 0
		for den.Cmp(one) > 0 && new(big.Int).Mod(den, f).Sign() == 0 {
			den.Div(den, f)
			count++
		}
		scale = max(scale, count)
	}
	return value.FloatString(scale)
}

func configuredGroupModelAllowed(group map[string]any, model string) (bool, bool) {
	status, ok := group["status"].(string)
	if !ok {
		return false, false
	}
	if status != "active" {
		return false, true
	}
	allowlist, ok := group["model_allowlist"].(map[string]any)
	if !ok {
		return false, false
	}
	enabled, ok := allowlist["enabled"].(bool)
	if !ok {
		return false, false
	}
	if !enabled {
		return true, true
	}
	models, ok := allowlist["models"].([]any)
	if !ok {
		return false, false
	}
	for _, entry := range models {
		name, ok := entry.(string)
		if ok && strings.EqualFold(strings.TrimSpace(name), model) {
			return true, true
		}
	}
	// Sub2API also matches its own model aliases and wildcard patterns. An
	// unmatched nonempty list cannot establish that the requested model is denied.
	return false, len(models) == 0
}

func (b *mainQueryBatch) appendCall(ctx context.Context, result *mainQueryResult, call mainReadCall) {
	value, source, err := b.read(ctx, call)
	b.appendResult(result, value, source, err)
}

func (b *mainQueryBatch) appendResult(result *mainQueryResult, value any, source mainQuerySource, err error) {
	result.Sources = append(result.Sources, source)
	if err != nil {
		result.Missing = append(result.Missing, mainQueryReason(err))
		return
	}
	if !b.reserve(value) {
		result.Sources[len(result.Sources)-1].Status = "unavailable"
		result.Missing = append(result.Missing, errMainBudget.Error())
		return
	}
	result.Data = append(result.Data, mainQueryPart{Source: source.Path, SourceIndex: len(result.Sources) - 1, Value: value})
	if mainHasUnclassified(value) {
		result.Missing = append(result.Missing, "主站返回了尚未分类或类型待核对的结构字段，详见 unclassified_fields 或 invalid_fields，已跳过异常值")
	}
	if source.Path == mainAdminPath+"/accounts" {
		if source.Filters["include_window_stats"] == "1" && mainGet(value, "stats_window") == nil {
			result.Missing = append(result.Missing, "主站未返回要求的统计窗口，请核对连接是否为完整管理员及接口版本")
		}
		if source.Filters["include_running"] == "1" && mainGet(value, "running_available") != true {
			result.Missing = append(result.Missing, "主站未提供可用的运行中请求摘要，可能受连接权限或运行观测状态限制")
		}
		if source.Filters["include_avoidance"] == "1" && mainGet(mainGet(value, "avoidance_snapshot"), "available") != true {
			result.Missing = append(result.Missing, "主站未返回可用的避让快照，请核对完整管理员权限及观测状态")
		}
	}
	if source.Path == mainAdminPath+"/usage/cache-hit-rate" && mainGet(value, "error_state") != nil && mainGet(value, "error_state") != "available" {
		result.Missing = append(result.Missing, "此筛选的上游错误事件统计不可用，详见 error_state")
	}
	if source.Filters["include_pricing_anomalies"] == "true" && mainGet(value, "pricing_anomalies") == nil {
		result.Missing = append(result.Missing, "主站未提供要求的今日/昨日定价异常，请核对源版本及权限")
	}
	if source.Path == mainAdminPath+"/usage/running" && mainGet(value, "available") != true {
		result.Missing = append(result.Missing, "当前主站实例未提供可用的运行中请求观测")
	}
	if mainGet(mainGet(value, "coverage"), "coverage_complete") == false {
		result.Missing = append(result.Missing, "主站被动监控历史覆盖尚未完整，请按 coverage 核对")
	}
	if source.Window["calendar_end_differs"] == "true" {
		result.Missing = append(result.Missing, "主站此仪表盘使用结束日加24小时，遇本地夏令时变更日与普通用量日历窗口不同，请按来源实际结束时刻比较")
	}
	switch mainGet(value, "recovery_error") {
	case "timeout":
		result.Missing = append(result.Missing, "主站错误记录已读取，恢复状态查询超时，请稍后重试")
	case "unavailable":
		result.Missing = append(result.Missing, "主站错误记录已读取，恢复状态查询失败，请检查主站运维记录后重试")
	}
}

func mainHasUnclassified(value any) bool {
	switch obj := value.(type) {
	case map[string]any:
		if _, has := obj["invalid_fields"]; has {
			return true
		}
		if _, has := obj["unclassified_fields"]; has {
			return true
		}
		for _, v := range obj {
			if mainHasUnclassified(v) {
				return true
			}
		}
	case []any:
		for _, v := range obj {
			if mainHasUnclassified(v) {
				return true
			}
		}
	}
	return false
}

// A timeline follows only the final error records returned by the same exact
// request lookup. Arbitrary client-supplied error IDs cannot misattribute an
// unrelated request; the source's existing correlation endpoint is reused.
func (b *mainQueryBatch) timeline(ctx context.Context, result *mainQueryResult, plan mainQueryPlan) {
	var query url.Values
	for _, call := range plan.Calls {
		if call.Path == "/api/v1/admin/ops/requests" {
			query = call.Query
			break
		}
	}
	requestID := query.Get("request_id")
	known := map[string]bool{}
	var errorIDs []string
	hasSuccess := false
	for _, part := range result.Data {
		if part.Source != "/api/v1/admin/ops/requests" {
			continue
		}
		rows, _ := mainGet(part.Value, "items").([]any)
		for _, row := range rows {
			if mainGet(row, "request_id") == requestID && mainGet(row, "kind") == "success" {
				hasSuccess = true
			}
			id, ok := mainInteger(mainGet(row, "error_id"))
			if !ok || id.Sign() <= 0 || !id.IsInt64() || mainGet(row, "request_id") != requestID {
				continue
			}
			key := id.String()
			if !known[key] && (plan.TimelineErrorID == "" || plan.TimelineErrorID == key) {
				known[key] = true
				errorIDs = append(errorIDs, key)
			}
		}
	}
	if hasSuccess {
		if !b.allowed(ctx, true) {
			result.Missing = append(result.Missing, "成功用量的请求观测需要现有主站明细读取许可")
		} else if query.Has("start_time") && query.Has("end_time") {
			usageQuery := mainSelected(query, mainIDFilters+" "+mainExactFilters+" request_id model page_size")
			if _, _, err := mainExactWindow(usageQuery, "minute", time.Now()); err == nil {
				b.appendCall(ctx, result, mainReadCall{Path: mainAdminPath + "/usage", Query: usageQuery, Projection: "usageDetails", Details: true})
			} else {
				result.Missing = append(result.Missing, "成功用量明细只支持整分钟且最长3小时的精确窗口，请按同一请求号另查 usage/details")
			}
		} else {
			result.Missing = append(result.Missing, "当前相对运维窗口无法精确传递给用量明细，请按同一请求号指定用量窗口查询")
		}
	}
	if !hasSuccess {
		result.Missing = append(result.Missing, "计费号、主站网关号和上游号可能不同。仅按同名编号无法确认用量归属，请用获准的 usage_id 或单条 error_id 在 caddy-query 的 request 视图核验")
	}
	if len(errorIDs) == 0 {
		result.Missing = append(result.Missing, "当前请求记录未确认最终错误编号，独立上游失败或恢复记录可能缺失")
	}
	for _, id := range errorIDs {
		associated := mainSelected(query, mainOpsWindow+" platform page_size")
		b.appendCall(ctx, result, mainReadCall{Path: "/api/v1/admin/ops/request-errors/" + id + "/upstream-errors", Query: associated, Projection: "errorList"})
		b.appendCall(ctx, result, mainReadCall{Path: "/api/v1/admin/ops/errors/" + id, Projection: "errorDetail"})
	}
	var timeline []map[string]any
	add := func(path string, row any, stamp time.Time) {
		if stamp.IsZero() {
			return
		}
		safe := mainFields(row, "id user_id api_key_id account_id group_id error_id status_code upstream_status_code duration_ms first_token_ms", "request_id kind phase level component model platform", "")
		if path == mainAdminPath+"/usage" || path == mainAdminPath+"/ops/system-logs" {
			for _, key := range []string{"user_agent", "user_agent_state", "session_id", "request_observation", "extra", "upstream_request_id"} {
				if x := mainGet(row, key); x != nil {
					safe[key] = x
				}
			}
			if path == mainAdminPath+"/usage" {
				safe["matched_by"] = "billing_request_id"
				if usageGatewayID(row) == requestID {
					safe["matched_by"] = "gateway_request_id"
				}
			}
		}
		safe["source"], safe["time"] = path, stamp.UTC().Format(time.RFC3339Nano)
		timeline = append(timeline, safe)
	}
	for _, part := range result.Data {
		if rows, ok := mainGet(part.Value, "items").([]any); ok {
			for _, row := range rows {
				if mainHas(mainAdminPath+"/ops/requests "+mainAdminPath+"/usage "+mainAdminPath+"/ops/system-logs", part.Source) && mainGet(row, "request_id") != requestID && !(part.Source == mainAdminPath+"/usage" && usageGatewayID(row) == requestID) {
					continue
				}
				if instant, ok := mainGet(row, "created_at").(string); ok {
					stamp, _ := time.Parse(time.RFC3339Nano, instant)
					add(part.Source, row, stamp)
				}
			}
		}
		if attempts, ok := mainGet(part.Value, "upstream_errors").([]any); ok {
			for _, row := range attempts {
				if at, ok := mainInteger(mainGet(row, "at_unix_ms")); ok && at.IsInt64() && at.Sign() > 0 {
					add(part.Source, row, time.UnixMilli(at.Int64()))
				}
			}
		}
	}
	sort.SliceStable(timeline, func(i, j int) bool {
		left, _ := time.Parse(time.RFC3339Nano, timeline[i]["time"].(string))
		right, _ := time.Parse(time.RFC3339Nano, timeline[j]["time"].(string))
		return left.Before(right)
	})
	if b.reserve(timeline) {
		result.Timeline = timeline
	} else {
		result.Missing = append(result.Missing, errMainBudget.Error())
	}
}
