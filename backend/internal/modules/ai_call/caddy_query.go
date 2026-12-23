package ai_call

import (
	"container/heap"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math"
	"mime"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"transithub/backend/internal/modules/chanshui"
	"transithub/backend/internal/modules/upstream"
)

type caddyQueryRequest struct {
	WorkspaceID string           `json:"workspaceId"`
	Queries     []caddyQueryItem `json:"queries"`
}
type caddyQueryItem struct {
	ID      string                     `json:"id"`
	View    string                     `json:"view"`
	Filters map[string]json.RawMessage `json:"filters"`
}

type caddyFilters struct {
	Start           time.Time `json:"start_time"`
	End             time.Time `json:"end_time"`
	SourceID        string    `json:"source_id"`
	Host            string    `json:"host"`
	Method          string    `json:"method"`
	Path            string    `json:"path"`
	Status          *int      `json:"status"`
	MinDuration     *float64  `json:"min_duration_ms"`
	MaxDuration     *float64  `json:"max_duration_ms"`
	MinSize         *int64    `json:"min_size"`
	MaxSize         *int64    `json:"max_size"`
	MinBytesRead    *int64    `json:"min_bytes_read"`
	MaxBytesRead    *int64    `json:"max_bytes_read"`
	Protocol        string    `json:"protocol"`
	RemoteIP        string    `json:"remote_ip"`
	RequestID       string    `json:"request_id"`
	ClientRequestID string    `json:"client_request_id"`
	Keyword         string    `json:"keyword"`
	GroupBy         string    `json:"group_by"`
	PageSize        int       `json:"page_size"`
	Cursor          string    `json:"cursor"`
	Level           string    `json:"level"`
	Component       string    `json:"component"`
	UserID          int64     `json:"user_id"`
	ErrorID         int64     `json:"error_id"`
	ExplicitWindow  bool      `json:"-"`
}

type caddyCursor struct {
	Query        string                         `json:"q"`
	Start        time.Time                      `json:"s"`
	End          time.Time                      `json:"e"`
	Files        map[string][]caddyFileBoundary `json:"f,omitempty"`
	Journal      map[string]string              `json:"j,omitempty"`
	Main         string                         `json:"m,omitempty"`
	LastTime     time.Time                      `json:"t"`
	LastPosition string                         `json:"p"`
}

type caddyPageResult struct {
	HasMore    bool   `json:"has_more"`
	NextCursor string `json:"next_cursor,omitempty"`
	Returned   int    `json:"returned"`
	CanRestart bool   `json:"can_restart"`
}

type caddyQueryResult struct {
	ID                    string               `json:"id"`
	View                  string               `json:"view"`
	Status                string               `json:"status"`
	Window                map[string]time.Time `json:"window,omitempty"`
	Sources               []caddySourceInfo    `json:"sources,omitempty"`
	Coverage              []caddyCoverage      `json:"coverage,omitempty"`
	Page                  caddyPageResult      `json:"page"`
	Data                  []map[string]any     `json:"data"`
	Aggregate             map[string]any       `json:"aggregate,omitempty"`
	Association           *caddyAssociation    `json:"association,omitempty"`
	AssociationDurationMS *float64             `json:"association_duration_ms,omitempty"`
	Missing               []string             `json:"missing,omitempty"`
	Error                 *chanshui.Problem    `json:"error,omitempty"`
}

func caddyParse(item caddyQueryItem, now time.Time) (caddyFilters, *caddyCursor, error) {
	f := caddyFilters{PageSize: 50}
	allowed := "source_id host request_id client_request_id keyword page_size cursor start_time end_time"
	switch item.View {
	case "access", "user", "request":
		allowed += " method path status min_duration_ms max_duration_ms min_size max_size min_bytes_read max_bytes_read protocol remote_ip group_by"
		if item.View == "user" {
			allowed += " user_id"
		}
		if item.View == "request" {
			allowed += " error_id"
		}
	case "runtime":
		allowed += " level component"
	default:
		return f, nil, errMainUnsupported
	}
	for key, raw := range item.Filters {
		if !mainHas(allowed, key) || string(raw) == "null" {
			return f, nil, errors.New("筛选字段无效，请使用该查询已公开的参数")
		}
	}
	raw, _ := json.Marshal(item.Filters)
	if err := json.Unmarshal(raw, &f); err != nil {
		return f, nil, errors.New("筛选字段类型无效，请检查时间、字符串或数字参数")
	}
	if item.View == "user" && f.UserID <= 0 {
		return f, nil, mainInvalid("user_id", "填写正整数用户编号")
	}
	if item.View == "request" {
		selectors := 0
		if f.RequestID != "" {
			selectors++
		}
		if f.ClientRequestID != "" {
			selectors++
		}
		if f.ErrorID > 0 {
			selectors++
		}
		if selectors != 1 || f.ErrorID < 0 {
			return f, nil, errors.New("请提供 request_id、client_request_id 或正整数 error_id 中的一项")
		}
	}
	f.ExplicitWindow = item.Filters["start_time"] != nil || item.Filters["end_time"] != nil
	if f.ExplicitWindow && (f.Start.IsZero() || f.End.IsZero() || !f.Start.Before(f.End)) {
		return f, nil, errors.New("请同时填写带时区的 start_time 和 end_time，结束时刻必须晚于开始时刻")
	}
	for _, key := range []string{"source_id", "request_id", "client_request_id"} {
		if v := item.Filters[key]; v != nil {
			var value string
			json.Unmarshal(v, &value)
			if caddyID(value) == "" || key == "source_id" && !requestIDPattern.MatchString(value) {
				return f, nil, mainInvalid(key, "填写有效编号")
			}
		}
	}
	if f.Host != "" {
		if !validCaddyHost(f.Host) {
			return f, nil, mainInvalid("host", "填写获准的精确域名")
		}
		f.Host = strings.ToLower(f.Host)
	}
	if f.RemoteIP != "" {
		f.RemoteIP = caddyAddr(f.RemoteIP)
		if f.RemoteIP == "" {
			return f, nil, mainInvalid("remote_ip", "填写有效的 IPv4 或 IPv6 地址")
		}
	}
	if f.Method != "" && !mainHas("GET HEAD POST PUT PATCH DELETE CONNECT OPTIONS TRACE", f.Method) {
		return f, nil, mainInvalid("method", "填写有效 HTTP 方法")
	}
	if f.Protocol != "" && !mainHas("HTTP/1.0 HTTP/1.1 HTTP/2.0 HTTP/3.0 HTTP/2 HTTP/3", f.Protocol) {
		return f, nil, mainInvalid("protocol", "填写有效 HTTP 协议")
	}
	if f.GroupBy != "" && !mainHas("minute status path host method protocol", f.GroupBy) {
		return f, nil, mainInvalid("group_by", "选择 minute、status、path、host、method 或 protocol")
	}
	if f.Level != "" && !mainHas("debug info notice warn warning error critical alert emergency fatal panic", f.Level) {
		return f, nil, mainInvalid("level", "填写已公开日志级别")
	}
	if f.Status != nil && (*f.Status < 0 || *f.Status > 999) {
		return f, nil, mainInvalid("status", "填写非负整数 HTTP 状态")
	}
	if f.PageSize < 1 || f.PageSize > 200 {
		return f, nil, mainInvalid("page_size", "填写1至200的整数")
	}
	if f.MinSize != nil && *f.MinSize < 0 || f.MaxSize != nil && *f.MaxSize < 0 || f.MinSize != nil && f.MaxSize != nil && *f.MinSize > *f.MaxSize {
		return f, nil, errors.New("响应大小筛选无效，请填写非负且顺序正确的字节数")
	}
	if f.MinBytesRead != nil && *f.MinBytesRead < 0 || f.MaxBytesRead != nil && *f.MaxBytesRead < 0 || f.MinBytesRead != nil && f.MaxBytesRead != nil && *f.MinBytesRead > *f.MaxBytesRead {
		return f, nil, errors.New("上传读取字节筛选无效，请填写非负且顺序正确的字节数")
	}
	if f.MinDuration != nil && *f.MinDuration < 0 || f.MaxDuration != nil && *f.MaxDuration < 0 || f.MinDuration != nil && f.MaxDuration != nil && *f.MinDuration > *f.MaxDuration {
		return f, nil, errors.New("耗时筛选无效，请填写非负且顺序正确的毫秒数")
	}
	for _, v := range []string{f.Path, f.Keyword, f.Component} {
		if v != "" && (!plainReadText(v, 1024) || upstream.UnsafeAIQueryText(v)) {
			return f, nil, errors.New("路径、关键词或组件名称无效，请填写安全业务文本")
		}
	}
	var cursor *caddyCursor
	if f.Cursor != "" {
		bytes, err := base64.RawURLEncoding.DecodeString(f.Cursor)
		if err != nil {
			return f, nil, errors.New(caddySnapshotChanged)
		}
		cursor = &caddyCursor{}
		if json.Unmarshal(bytes, cursor) != nil || cursor.Start.IsZero() || !cursor.Start.Before(cursor.End) || cursor.LastTime.IsZero() || cursor.LastPosition == "" {
			return f, nil, errors.New(caddySnapshotChanged)
		}
		if f.ExplicitWindow && (!f.Start.Equal(cursor.Start) || !f.End.Equal(cursor.End)) {
			return f, nil, errors.New(caddySnapshotChanged)
		}
		f.Start, f.End = cursor.Start, cursor.End
	}
	if f.Start.IsZero() {
		f.Start, f.End = now.Add(-30*time.Minute), now
	}
	f.Start, f.End = f.Start.UTC(), f.End.UTC()
	return f, cursor, nil
}

func caddyFilterHash(workspace, view string, f caddyFilters) string {
	f.Cursor = ""
	f.PageSize = 0
	return caddyHash([]any{workspace, view, f})
}

func (s *Service) caddyQuery(w http.ResponseWriter, r *http.Request) {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		fail(w, 415, makeProblem("input", "请使用 application/json 提交 Caddy 查询；未执行读取", "not_started", true))
		return
	}
	var input caddyQueryRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	decoder.DisallowUnknownFields()
	var tail any
	if decoder.Decode(&input) != nil || decoder.Decode(&tail) != io.EOF || len(input.Queries) == 0 {
		fail(w, 422, makeProblem("input", "请提供有效的 queries 查询列表和已公开的业务参数；未执行读取", "not_started", true))
		return
	}
	workspaces, ok := s.allowedForFeature(w, r, input.WorkspaceID, "caddy-read")
	if !ok {
		return
	}
	if len(workspaces) != 1 {
		fail(w, 409, makeProblem("workspace", "请先使用 /api/ai/workspaces?feature=caddy-read 选择一个工作区；未执行读取", "not_started", true))
		return
	}
	owner := workspaces[0].Owner
	if s.upstreamRead == nil {
		fail(w, 503, makeProblem("configuration", "当前服务未提供 AI 读取资源控制，请由运维核对 Hub 服务配置", "not_started", false))
		return
	}
	if !s.upstreamRead.begin(owner, "caddy") {
		fail(w, 429, makeProblem("read", "当前工作区已有 AI 数据读取，请等待查询结束后重试", "not_started", true))
		return
	}
	defer s.upstreamRead.end(owner, "caddy")
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	ips := sourceIP(r)
	configured := s.caddy
	workspace := workspaces[0]
	reader := s.caddyReader(owner.WorkspaceID, workspace.CaddyConfig, workspace.CaddyOrigin, workspace.CaddyLocalAllowed)
	allowed := func(checkCtx context.Context) bool {
		list, err := s.store.caddyWorkspaces(checkCtx, ips, owner.WorkspaceID)
		return err == nil && len(list) == 1 && list[0].Owner == owner && s.caddy == configured && list[0].CaddyConfig == workspace.CaddyConfig && list[0].CaddyOrigin == workspace.CaddyOrigin && list[0].CaddyLocalAllowed == workspace.CaddyLocalAllowed
	}
	now := time.Now().UTC()
	results := make([]caddyQueryResult, 0, len(input.Queries))
	plans := make([]caddyPlannedQuery, 0, len(input.Queries))
	seen := map[string]bool{}
	for _, item := range input.Queries {
		plan := caddyPlannedQuery{item: item, result: caddyQueryResult{ID: item.ID, View: item.View, Status: "invalid", Data: []map[string]any{}}}
		if !requestIDPattern.MatchString(item.ID) || upstream.UnsafeAIQueryText(item.ID) || seen[item.ID] {
			plan.result.ID = ""
			plan.result.View = ""
			plan.result.Error = makeProblem("input", "每项查询应提供唯一的字母、数字、下划线或连字符编号", "not_started", true)
		} else {
			seen[item.ID] = true
			f, cursor, err := caddyParse(item, now)
			if err != nil {
				if !mainHas("access user request runtime", plan.result.View) {
					plan.result.View = ""
				}
				if errors.Is(err, errMainUnsupported) {
					plan.result.Status = "unsupported"
					plan.result.View = ""
				}
				plan.result.Error = makeProblem("input", err.Error(), "not_started", true)
			} else {
				plan.filters = f
				plan.prior = cursor
				plan.valid = true
			}
		}
		plans = append(plans, plan)
	}
	var mainBatch *mainQueryBatch
	mainTried := false
	remaining := (8 << 20) - 512 - len(owner.WorkspaceID) - len(input.Queries)*1024
	appendResult := func(result caddyQueryResult) {
		packed, _ := json.Marshal(result)
		remaining -= len(packed)
		results = append(results, result)
	}
	for i := 0; i < len(plans); {
		plan := plans[i]
		if !plan.valid {
			appendResult(plan.result)
			i++
			continue
		}
		if (plan.item.View == "user" || plan.item.View == "request") && !mainTried {
			mainTried = true
			mainBatch = newCaddyMainBatch(ctx, s, owner, ips, allowed)
		}
		// At most four narrow requests share a physical read, using their own
		// bounded accumulators. Mixed views and continuations retain their
		// independent snapshot/cursor handling.
		if plan.shareable() {
			end := i + 1
			for end < len(plans) && end-i < 4 && plans[end].shareable() {
				end++
			}
			if end-i > 1 {
				for _, read := range reader.prepareNarrowRequests(ctx, owner.WorkspaceID, plans[i:end], mainBatch) {
					appendResult(read.finish(remaining))
				}
				i = end
				continue
			}
		}
		appendResult(reader.execute(ctx, owner.WorkspaceID, plan.item, plan.filters, plan.prior, mainBatch, remaining))
		i++
	}
	if !allowed(r.Context()) {
		fail(w, 403, makeProblem("permission", "Caddy 日志读取许可、来源 IP 或日志源配置已变化，请核对 AI 调用设置；未返回查询结果", "not_started", false))
		return
	}
	// Recheck the grants used by the derived main-site association before
	// returning any affected result. An independent Caddy retry needs only
	// caller-supplied conditions and can use the existing direct entry.
	hasMain, hasDetails := false, false
	for _, result := range results {
		if a := result.Association; a != nil && a.usedMain {
			hasMain = true
			hasDetails = hasDetails || a.usedDetails
		}
	}
	mainAllowed := !hasMain || mainBatch != nil && mainBatch.allowed(r.Context(), false)
	detailsAllowed := !hasDetails || mainAllowed && mainBatch.allowed(r.Context(), true)
	for i := range results {
		result := &results[i]
		a := result.Association
		if a != nil && a.usedMain && (!mainAllowed || a.usedDetails && !detailsAllowed) {
			result.Status = "unavailable"
			result.Error = makeProblem("permission", "主站关联读取许可已变化，已移除关联证据和派生候选；请检查许可，或使用已知来源 IP、请求号直接查询 Caddy", "not_started", true)
			clearCaddyResultData(result)
		}
	}
	if !allowed(r.Context()) {
		fail(w, 403, makeProblem("permission", "Caddy 日志读取许可或来源 IP 已变化，未返回查询结果", "not_started", false))
		return
	}
	reply(w, 200, map[string]any{"workspaceId": owner.WorkspaceID, "results": results, "field_units": map[string]string{"duration_ms": "ms", "bytes_read": "Caddy 读取的请求体字节", "size": "Caddy 记录的响应字节"}})
}

type caddySelectedSource struct {
	source caddySource
	grant  caddyGrant
}

func (service *caddyService) selectSources(workspace, view string, f caddyFilters) []caddySelectedSource {
	var selected []caddySelectedSource
	for _, source := range service.sources {
		if f.SourceID != "" && source.ID != f.SourceID {
			continue
		}
		grant, ok := source.grant(workspace)
		if !ok || f.Host != "" && !grant.allows(f.Host) || view == "runtime" && !grant.Runtime {
			continue
		}
		selected = append(selected, caddySelectedSource{source, grant})
	}
	return selected
}

func (service *caddyService) prepareRead(ctx context.Context, workspace string, item caddyQueryItem, f caddyFilters, prior *caddyCursor, mainBatch *mainQueryBatch) caddyPreparedRead {
	result := caddyQueryResult{ID: item.ID, View: item.View, Status: "ok", Data: []map[string]any{}, Page: caddyPageResult{CanRestart: true}}
	sources := service.selectSources(workspace, item.View, f)
	if len(sources) == 0 {
		result.Status = "unavailable"
		result.Error = makeProblem("source", "没有获准查询的 Caddy 日志源、域名或运行日志权限，请由运维核对当前工作区的日志源授权", "not_started", false)
		return caddyPreparedRead{result: result}
	}
	if item.View == "user" || item.View == "request" {
		started := time.Now()
		result.Association = resolveMainEvidence(ctx, mainBatch, &f)
		elapsed := float64(time.Since(started)) / float64(time.Millisecond)
		result.AssociationDurationMS = &elapsed
		if !result.Association.hasEvidence() && !caddyHasDirectCondition(f) {
			result.Status = "unavailable"
			result.Error = makeProblem("association", caddyAssociationMissing(result.Association), "not_started", true)
			result.Missing = result.Association.Missing
			result.Window = map[string]time.Time{"start_time": f.Start, "end_time": f.End}
			return caddyPreparedRead{result: result}
		}
	}
	result.Window = map[string]time.Time{"start_time": f.Start, "end_time": f.End}
	scope := make([]caddySourceConfig, 0, len(sources))
	for _, selected := range sources {
		config := selected.source.caddySourceConfig
		config.Grants = []caddyGrant{selected.grant}
		scope = append(scope, config)
	}
	current := caddyCursor{Query: caddyHash([]any{caddyFilterHash(workspace, item.View, f), scope}), Start: f.Start, End: f.End, Files: map[string][]caddyFileBoundary{}, Journal: map[string]string{}, Main: result.Association.digest()}
	if prior != nil {
		if prior.Main != current.Main {
			return caddyPreparedRead{result: caddyRestart(result, "主站关联记录已变化，请按原条件重新查询第一页")}
		}
		if prior.Query != current.Query {
			return caddyPreparedRead{result: caddyRestart(result, caddySnapshotChanged)}
		}
	}
	scan := newCaddyAccumulator(f, prior, result.Association, item.View)
	return caddyPreparedRead{result: result, current: current, scan: scan, sources: sources, prior: prior}
}

func (service *caddyService) execute(ctx context.Context, workspace string, item caddyQueryItem, f caddyFilters, prior *caddyCursor, mainBatch *mainQueryBatch, budget int) caddyQueryResult {
	read := service.prepareRead(ctx, workspace, item, f, prior, mainBatch)
	if read.scan == nil {
		return read.result
	}
	result, current, scan, sources := read.result, read.current, read.scan, read.sources
	f = scan.filters
	for _, selected := range sources {
		source, grant := selected.source, selected.grant
		started := time.Now()
		result.Sources = append(result.Sources, source.info(grant))
		coverage := caddyCoverage{SourceID: source.ID, Complete: true, RotationConfigured: source.RotationGlob != ""}
		if item.View == "runtime" {
			select {
			case service.runtimeSlot <- struct{}{}:
				current.Journal[source.ID] = scanRuntime(ctx, service, source, grant, f.Start, f.End, &coverage, func(record caddyRecord) { scan.add(record, &coverage) })
				coverage.PhysicalBytes, coverage.PhysicalLines = coverage.Bytes, coverage.Lines
				<-service.runtimeSlot
			case <-ctx.Done():
				coverage.incomplete(caddyScanInterrupted)
			}
		} else {
			select {
			case source.slot <- struct{}{}:
				var previous []caddyFileBoundary
				if prior != nil {
					previous = prior.Files[source.ID]
					if previous == nil {
						<-source.slot
						return caddyRestart(result, caddySnapshotChanged)
					}
				}
				files, err := openSnapshot(source, previous, &coverage)
				if err != nil {
					<-source.slot
					if prior != nil {
						return caddyRestart(result, caddySnapshotChanged)
					}
					coverage.incomplete("无法打开固定访问日志或轮转文件，请由运维检查文件与服务读取权限")
					coverage.ElapsedMS = float64(time.Since(started)) / float64(time.Millisecond)
					result.Coverage = append(result.Coverage, coverage)
					continue
				}
				for _, file := range files {
					current.Files[source.ID] = append(current.Files[source.ID], file.boundary)
				}
				sort.Slice(current.Files[source.ID], func(i, j int) bool { return current.Files[source.ID][i].ID < current.Files[source.ID][j].ID })
				scanAccess(ctx, source, grant, files, f.Start, f.End, &coverage, service.ranges, func(record caddyRecord) { scan.add(record, &coverage) })
				closeCaddyFiles(files)
				<-source.slot
			case <-ctx.Done():
				coverage.incomplete(caddyScanInterrupted)
			}
		}
		if coverage.Start == nil || coverage.Start.After(f.Start) {
			coverage.note("查询起点之前的历史留存范围无法确认；计数仅覆盖源中实际存在并已扫描的记录")
		}
		if item.View != "runtime" && !coverage.RotationConfigured {
			coverage.note("此来源未配置轮转日志，统计仅覆盖当前访问文件")
		}
		coverage.ElapsedMS = float64(time.Since(started)) / float64(time.Millisecond)
		result.Coverage = append(result.Coverage, coverage)
	}
	return finishCaddyRead(result, current, scan, prior, budget)
}

func finishCaddyRead(result caddyQueryResult, current caddyCursor, scan *caddyAccumulator, prior *caddyCursor, budget int) caddyQueryResult {
	f := scan.filters
	if len(current.Journal) == 0 {
		current.Journal = nil
	}
	if len(current.Files) == 0 {
		current.Files = nil
	}
	if prior != nil {
		for _, coverage := range result.Coverage {
			if !coverage.Complete {
				return caddyRestart(result, caddySnapshotChanged)
			}
		}
		if caddyHash(prior.Journal) != caddyHash(current.Journal) || caddyHash(prior.Files) != caddyHash(current.Files) || !scan.foundPrior {
			return caddyRestart(result, caddySnapshotChanged)
		}
	}
	complete := true
	readAny := false
	for _, coverage := range result.Coverage {
		if coverage.Complete || coverage.Lines > 0 || coverage.reusedNonempty {
			readAny = true
		}
		if !coverage.Complete {
			complete = false
		}
		result.Missing = append(result.Missing, coverage.Reasons...)
	}
	if !complete {
		result.Status = "partial"
		if !readAny {
			result.Status = "unavailable"
		}
	}
	if result.Association != nil && !result.Association.Complete {
		if result.Status == "ok" {
			result.Status = "partial"
		}
		result.Missing = append(result.Missing, result.Association.Missing...)
	}
	result.Aggregate = scan.aggregate(complete)
	records := scan.records()
	if result.Association != nil {
		for i := range records {
			proof, _ := result.Association.associate(records[i], f, true)
			records[i].Data["association"] = proof
		}
	}
	// Unknown coverage may not issue a stable cursor. Full counts and the
	// best scanned records are retained and explicitly marked partial.
	maxRows := min(len(records), f.PageSize)
	fit := func(n int) bool {
		result.Data = make([]map[string]any, 0, n)
		for _, record := range records[:n] {
			result.Data = append(result.Data, record.Data)
		}
		result.Page.Returned = n
		result.Page.NextCursor = ""
		result.Page.HasMore = scan.afterPrior > int64(n)
		if complete && result.Page.HasMore && n > 0 {
			current.LastTime, current.LastPosition = records[n-1].Time, records[n-1].Position
			raw, _ := json.Marshal(current)
			result.Page.NextCursor = base64.RawURLEncoding.EncodeToString(raw)
		}
		raw, _ := json.Marshal(result)
		return len(raw) <= budget && (!complete || !result.Page.HasMore || n > 0)
	}
	if fit(maxRows) {
		return result
	}
	// A stable continuation must contain at least one row.
	low, high := 0, maxRows-1
	if complete && scan.afterPrior > 0 {
		low = 1
	}
	best := -1
	for low <= high {
		middle := (low + high) / 2
		if fit(middle) {
			best = middle
			low = middle + 1
		} else {
			high = middle - 1
		}
	}
	if best >= 0 && fit(best) {
		return result
	}

	result.Status = "unavailable"
	result.Error = makeProblem("budget", "本批安全结果超过 8 MiB，请缩小查询时段、筛选范围或减少分组后重试", "not_started", true)
	clearCaddyResultData(&result)
	return result
}

func caddyRestart(result caddyQueryResult, reason string) caddyQueryResult {
	result.Status = "invalid"
	result.Error = makeProblem("cursor", reason, "not_started", true)
	clearCaddyResultData(&result)
	return result
}

func clearCaddyResultData(result *caddyQueryResult) {
	// The default window of an error-ID lookup can reveal the main-site
	// error time. Discard it together with the derived evidence.
	result.Window = nil
	result.Data = []map[string]any{}
	result.Aggregate = nil
	result.Association = nil
	result.AssociationDurationMS = nil
	result.Coverage = nil
	result.Missing = nil
	result.Page = caddyPageResult{CanRestart: true}
}

func caddyRecordBefore(left, right caddyRecord) bool {
	if !left.Time.Equal(right.Time) {
		return left.Time.After(right.Time)
	}
	return left.Position < right.Position
}

type caddyHeap []caddyRecord

func (h caddyHeap) Len() int           { return len(h) }
func (h caddyHeap) Less(i, j int) bool { return caddyRecordBefore(h[j], h[i]) }
func (h caddyHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *caddyHeap) Push(x any)        { *h = append(*h, x.(caddyRecord)) }
func (h *caddyHeap) Pop() any {
	list := *h
	v := list[len(list)-1]
	list[len(list)-1] = caddyRecord{}
	*h = list[:len(list)-1]
	return v
}

type caddyStats struct {
	Count     int64
	Status    map[string]int64
	Durations []float64
	Samples   int64
}

func (stats *caddyStats) add(record caddyRecord, sample bool) {
	stats.Count++
	if n, ok := record.Data["status"].(int64); ok {
		if stats.Status == nil {
			stats.Status = map[string]int64{}
		}
		stats.Status[strconv.FormatInt(n, 10)]++
	}
	if n, ok := caddyFloat(record.Data["duration_ms"]); ok {
		stats.Samples++
		if sample {
			stats.Durations = append(stats.Durations, n)
		}
	}
}
func (stats *caddyStats) result(complete bool) map[string]any {
	out := map[string]any{"total": stats.Count, "status_counts": stats.Status, "duration_sample_count": stats.Samples, "count_is_lower_bound": !complete, "p50_ms": nil, "p95_ms": nil, "p99_ms": nil}
	if stats.Status == nil {
		out["status_counts"] = map[string]int64{}
	}
	if int64(len(stats.Durations)) != stats.Samples {
		out["duration_coverage"] = "耗时样本超过100万，无法完整计算分位"
		return out
	}
	if len(stats.Durations) > 0 {
		sort.Float64s(stats.Durations)
		for _, p := range []struct {
			key  string
			rank float64
		}{{"p50_ms", .5}, {"p95_ms", .95}, {"p99_ms", .99}} {
			out[p.key] = stats.Durations[int(math.Ceil(p.rank*float64(len(stats.Durations))))-1]
		}
	}
	if !complete {
		out["duration_coverage"] = "已扫描样本"
	}
	return out
}

type caddyAccumulator struct {
	filters     caddyFilters
	prior       *caddyCursor
	association *caddyAssociation
	view        string
	stats       caddyStats
	groups      map[string]*caddyStats
	heap        caddyHeap
	afterPrior  int64
	foundPrior  bool
}

func newCaddyAccumulator(f caddyFilters, prior *caddyCursor, a *caddyAssociation, view string) *caddyAccumulator {
	return &caddyAccumulator{filters: f, prior: prior, association: a, view: view, groups: map[string]*caddyStats{}}
}
func (scan *caddyAccumulator) add(record caddyRecord, coverage *caddyCoverage) {
	if record.Time.Before(scan.filters.Start) || !record.Time.Before(scan.filters.End) || !scan.matches(record) {
		return
	}
	if scan.association != nil {
		proof, ok := scan.association.associate(record, scan.filters, false)
		if !ok {
			return
		}
		record.Data["association"] = proof
		switch proof["kind"] {
		case "exact_id":
			scan.association.Exact++
		case "address_candidate":
			scan.association.Candidates++
		case "no_match":
			scan.association.Unmatched++
		}
	}
	coverage.Matched++
	sample := scan.stats.Samples < 1000000
	scan.stats.add(record, sample)
	if key := scan.filters.GroupBy; key != "" {
		group := "unknown"
		if key == "minute" {
			group = record.Time.Truncate(time.Minute).Format(time.RFC3339)
		} else if v, ok := record.Data[key]; ok {
			if text, ok := v.(string); ok {
				group = text
			} else if n, ok := v.(int64); ok {
				group = strconv.FormatInt(n, 10)
			}
		}
		if scan.groups[group] == nil {
			scan.groups[group] = &caddyStats{}
		}
		scan.groups[group].add(record, sample)
	}
	if scan.prior != nil {
		last := caddyRecord{Time: scan.prior.LastTime, Position: scan.prior.LastPosition}
		if last.Time.Equal(record.Time) && last.Position == record.Position {
			scan.foundPrior = true
			return
		}
		if caddyRecordBefore(record, last) {
			return
		}
	}
	scan.afterPrior++
	if len(scan.heap) < scan.filters.PageSize+1 {
		heap.Push(&scan.heap, record)
	} else if caddyRecordBefore(record, scan.heap[0]) {
		scan.heap[0] = record
		heap.Fix(&scan.heap, 0)
	}
}
func (scan *caddyAccumulator) records() []caddyRecord {
	sort.Slice(scan.heap, func(i, j int) bool { return caddyRecordBefore(scan.heap[i], scan.heap[j]) })
	return scan.heap
}
func (scan *caddyAccumulator) aggregate(complete bool) map[string]any {
	out := scan.stats.result(complete)
	if scan.filters.GroupBy != "" {
		groups := map[string]any{}
		for key, stats := range scan.groups {
			groups[key] = stats.result(complete)
		}
		out["group_by"] = scan.filters.GroupBy
		out["groups"] = groups
	}
	if scan.view == "access" || scan.view == "user" || scan.view == "request" {
		out["size_unit"] = "response_body_bytes"
		out["bytes_read_unit"] = "request_body_bytes_read_by_caddy"
		out["duration_unit"] = "ms"
	}
	return out
}
func (scan *caddyAccumulator) matches(record caddyRecord) bool {
	f, data := scan.filters, record.Data
	for key, value := range map[string]string{"host": f.Host, "method": f.Method, "path": f.Path, "level": f.Level, "component": f.Component, "protocol": f.Protocol, "remote_ip": f.RemoteIP} {
		if value != "" && data[key] != value {
			return false
		}
	}
	if f.Status != nil && data["status"] != int64(*f.Status) {
		return false
	}
	if f.MinSize != nil || f.MaxSize != nil {
		n, ok := data["size"].(int64)
		if !ok || f.MinSize != nil && n < *f.MinSize || f.MaxSize != nil && n > *f.MaxSize {
			return false
		}
	}
	if f.MinBytesRead != nil || f.MaxBytesRead != nil {
		n, ok := data["bytes_read"].(int64)
		if !ok || f.MinBytesRead != nil && n < *f.MinBytesRead || f.MaxBytesRead != nil && n > *f.MaxBytesRead {
			return false
		}
	}
	if f.MinDuration != nil || f.MaxDuration != nil {
		n, ok := caddyFloat(data["duration_ms"])
		if !ok || f.MinDuration != nil && n < *f.MinDuration || f.MaxDuration != nil && n > *f.MaxDuration {
			return false
		}
	}
	if scan.view != "request" {
		if f.RequestID != "" && record.RequestID != f.RequestID || f.ClientRequestID != "" && record.ClientRequestID != f.ClientRequestID {
			return false
		}
	}
	if f.Keyword != "" {
		raw, _ := json.Marshal(data)
		if !strings.Contains(strings.ToLower(string(raw)), strings.ToLower(f.Keyword)) {
			return false
		}
	}
	return true
}
