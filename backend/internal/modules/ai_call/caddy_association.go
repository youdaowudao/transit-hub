package ai_call

import (
	"context"
	"net/url"
	"sort"
	"strconv"
	"time"

	"transithub/backend/internal/modules/chanshui"
	"transithub/backend/internal/modules/upstream"
)

type caddyEvidence struct {
	Kind string         `json:"kind"`
	Data map[string]any `json:"data"`
	// Internal comparison fields come exclusively from the safe projection.
	Time            time.Time `json:"-"`
	Address         string    `json:"-"`
	Path            string    `json:"-"`
	RequestID       string    `json:"-"`
	ClientRequestID string    `json:"-"`
}

type caddyMainCoverage struct {
	Path     string            `json:"path"`
	Window   map[string]string `json:"window,omitempty"`
	Pages    int               `json:"pages"`
	Complete bool              `json:"complete"`
	Reason   string            `json:"reason,omitempty"`
}

type caddyAssociation struct {
	Evidence    []caddyEvidence     `json:"evidence"`
	Coverage    []caddyMainCoverage `json:"main_coverage"`
	Missing     []string            `json:"missing,omitempty"`
	Complete    bool                `json:"complete"`
	Exact       int64               `json:"exact_id_count"`
	Candidates  int64               `json:"address_candidate_count"`
	Unmatched   int64               `json:"no_match_count"`
	usedMain    bool
	usedDetails bool
	addresses   map[string][]caddyEvidence
	requestIDs  map[string][]caddyEvidence
	clientIDs   map[string][]caddyEvidence
}

func newCaddyMainBatch(ctx context.Context, s *Service, owner chanshui.Owner, ips sourceIPs, caddyAllowed func(context.Context) bool) *mainQueryBatch {
	if !s.mainReadAvailable() {
		return nil
	}
	list, err := s.store.mainWorkspaces(ctx, ips, owner.WorkspaceID)
	if err != nil || len(list) != 1 || list[0].Owner != owner {
		return nil
	}
	session, exists, err := s.upstreamRead.sessions.StoredSession(ctx, owner.UserID, owner.WorkspaceID)
	if err != nil || !exists || session.Platform != upstream.PlatformSub2API {
		return nil
	}
	allowed := func(checkCtx context.Context, details bool) bool {
		if !caddyAllowed(checkCtx) {
			return false
		}
		list, err := s.store.mainWorkspaces(checkCtx, ips, owner.WorkspaceID)
		return err == nil && len(list) == 1 && list[0].Owner == owner && (!details || (list[0].MainDetailsOrigin != "" && list[0].MainDetailsOrigin == session.BaseURL))
	}
	return &mainQueryBatch{service: s, owner: owner, session: session, allowed: allowed, platform: s.upstreamRead.platform.(mainQueryPlatform), cached: make(map[string]*mainQueryCached)}
}

// Only these internal projections are callable by the association logic.
func mainCaddyEvidence(value any, kind string) mainObject {
	out := mainFields(value, mainEventIDs+" error_id status_code client_status_code upstream_status_code duration_ms first_token_ms", "created_at model platform kind phase severity level component", "stream")
	for _, key := range []string{"request_id", "client_request_id"} {
		if id := caddyID(mainGet(value, key)); id != "" {
			out[key] = id
		}
	}
	for _, key := range []string{"client_ip", "ip_address"} {
		if addr := caddyAddr(mainGet(value, key)); addr != "" {
			out[key] = addr
		}
	}
	for _, key := range []string{"request_path", "inbound_endpoint", "upstream_endpoint"} {
		if path, complete := caddyPath(caddyString(mainGet(value, key))); complete && path != "" {
			out[key] = path
		}
	}
	mainNested(out, value, "request_observation", mainRequestObservation)
	mainText(out, value, "user_agent")
	if kind == "caddySystemLogs" {
		mainNested(out, value, "extra", func(v any) mainObject {
			return mainFields(v, "status content_length bytes_read read_ms", "error_kind protocol content_encoding", "chunked")
		})
	}
	// The raw error-record endpoint can contain a representative object.
	if kind == "error" && mainGet(value, "representative") != nil {
		out["representative"] = mainCaddyEvidence(mainGet(value, "representative"), "detail")
	}
	return out
}

func makeCaddyEvidence(kind string, raw map[string]any) (caddyEvidence, bool) {
	if representative, ok := raw["representative"].(map[string]any); ok {
		// In raw mode the representative is the real event. Retain the
		// top-level fields if the source also provided them.
		merged := map[string]any{}
		for k, v := range representative {
			merged[k] = v
		}
		for k, v := range raw {
			if k != "representative" && v != nil {
				merged[k] = v
			}
		}
		raw = merged
	}
	t, err := time.Parse(time.RFC3339Nano, caddyString(raw["created_at"]))
	if err != nil {
		return caddyEvidence{}, false
	}
	address := caddyAddr(raw["client_ip"])
	if address == "" {
		address = caddyAddr(raw["ip_address"])
	}
	path := caddyString(raw["request_path"])
	if path == "" {
		path = caddyString(raw["inbound_endpoint"])
	}
	return caddyEvidence{Kind: kind, Data: raw, Time: t.UTC(), Address: address, Path: path, RequestID: caddyID(raw["request_id"]), ClientRequestID: caddyID(raw["client_request_id"])}, true
}

func (a *caddyAssociation) missing(reason string) {
	a.Complete = false
	for _, old := range a.Missing {
		if reason == old {
			return
		}
	}
	a.Missing = append(a.Missing, reason)
}

func (a *caddyAssociation) add(kind string, row map[string]any, filters caddyFilters) bool {
	e, ok := makeCaddyEvidence(kind, row)
	if !ok {
		return false
	}
	if filters.UserID > 0 {
		id, ok := mainInteger(e.Data["user_id"])
		if !ok || !id.IsInt64() || id.Int64() != filters.UserID {
			return false
		}
	}
	if filters.RequestID != "" && e.RequestID != filters.RequestID {
		return false
	}
	if filters.ClientRequestID != "" && e.ClientRequestID != filters.ClientRequestID {
		return false
	}
	if !filters.Start.IsZero() && (e.Time.Before(filters.Start) || !e.Time.Before(filters.End)) {
		return true
	}
	a.Evidence = append(a.Evidence, e)
	return true
}

func (a *caddyAssociation) readPage(ctx context.Context, b *mainQueryBatch, path, projection, kind string, query url.Values, details bool, filters caddyFilters) {
	coverage := caddyMainCoverage{Path: path, Complete: true, Window: mainSourceWindow(mainReadCall{Path: path, Query: query})}
	defer func() {
		a.Coverage = append(a.Coverage, coverage)
		if !coverage.Complete {
			a.missing(coverage.Reason)
		}
	}()
	if details && !b.allowed(ctx, true) {
		coverage.Complete = false
		coverage.Reason = mainQueryReason(errMainDetailsDisabled)
		return
	}
	seenRows := 0
	for page := 1; ; page++ {
		params := mainCopyValues(query)
		params.Set("page", strconv.Itoa(page))
		if details {
			params.Set("page_size", "200")
		} else {
			params.Set("page_size", "100")
		}
		value, _, err := b.read(ctx, mainReadCall{Path: path, Query: params, Projection: projection, Details: details})
		if err != nil {
			coverage.Complete = false
			coverage.Reason = mainQueryReason(err)
			return
		}
		a.usedMain = true
		a.usedDetails = a.usedDetails || details
		if !b.reserve(value) {
			coverage.Complete = false
			coverage.Reason = errMainBudget.Error()
			return
		}
		coverage.Pages++
		rows, _ := mainGet(value, "items").([]any)
		for _, raw := range rows {
			row, ok := raw.(map[string]any)
			if !ok || !a.add(kind, row, filters) {
				coverage.Complete = false
				coverage.Reason = "主站返回无法确认关联对象或时间的记录，请核对接口字段；这部分未用于关联"
				continue
			}
			if path == mainAdminPath+"/ops/requests" {
				if id, ok := mainInteger(row["error_id"]); ok && id.Sign() > 0 && id.IsInt64() {
					a.readError(ctx, b, id.Int64(), filters)
				}
			}
		}
		seenRows += len(rows)
		total, known := mainInteger(mainGet(value, "total"))
		if !known {
			total, known = mainInteger(mainGet(value, "total_records"))
		}
		pages, knownPages := mainInteger(mainGet(value, "total_pages"))
		if !knownPages {
			pages, knownPages = mainInteger(mainGet(value, "pages"))
		}
		if known && total.IsInt64() && int64(seenRows) >= total.Int64() || knownPages && pages.IsInt64() && int64(page) >= pages.Int64() {
			return
		}
		if len(rows) == 0 {
			if known && total.IsInt64() && int64(seenRows) < total.Int64() || knownPages && pages.IsInt64() && int64(page) < pages.Int64() {
				coverage.Complete = false
				coverage.Reason = "主站分页记录少于已报告数量，请重新查询该时段"
			}
			if !known && !knownPages {
				coverage.Complete = false
				coverage.Reason = "主站未返回可确认完整性的分页信息，请核对接口版本"
			}
			return
		}
		// The source may impose a smaller page size. Use its explicit
		// pagination metadata and stop only at a confirmed boundary.
		if !known && !knownPages {
			coverage.Complete = false
			coverage.Reason = "主站未返回可确认完整性的分页信息，请核对接口版本"
			return
		}
	}
}

func (a *caddyAssociation) readError(ctx context.Context, b *mainQueryBatch, id int64, filters caddyFilters) {
	path := mainAdminPath + "/ops/errors/" + strconv.FormatInt(id, 10)
	coverage := caddyMainCoverage{Path: path, Complete: true}
	defer func() {
		a.Coverage = append(a.Coverage, coverage)
		if !coverage.Complete {
			a.missing(coverage.Reason)
		}
	}()
	value, _, err := b.read(ctx, mainReadCall{Path: path, Projection: "caddyErrorDetail"})
	if err != nil {
		coverage.Complete = false
		coverage.Reason = mainQueryReason(err)
		return
	}
	a.usedMain = true
	if !b.reserve(value) {
		coverage.Complete = false
		coverage.Reason = errMainBudget.Error()
		return
	}
	row, _ := value.(map[string]any)
	rowID, ok := mainInteger(row["id"])
	if !ok || !rowID.IsInt64() || rowID.Int64() != id || !a.add("error", row, filters) {
		coverage.Complete = false
		coverage.Reason = "主站没有返回可确认此错误编号、请求和时间的记录，请核对错误编号"
		return
	}
	coverage.Pages = 1
}

func caddyMainWindow(start, end time.Time) url.Values {
	return url.Values{"start_time": {start.UTC().Format(time.RFC3339Nano)}, "end_time": {end.UTC().Format(time.RFC3339Nano)}}
}

func resolveMainEvidence(ctx context.Context, b *mainQueryBatch, filters *caddyFilters) *caddyAssociation {
	a := &caddyAssociation{Evidence: []caddyEvidence{}, Complete: true}
	if b == nil || !b.allowed(ctx, false) {
		a.missing("当前工作区没有可用主站读取权限或连接，请检查主站登录和 AI 调用设置；可使用已知请求号或来源 IP 直接查询 Caddy")
		return a
	}
	if filters.ErrorID > 0 {
		target := *filters
		target.Start = time.Time{}
		a.readError(ctx, b, filters.ErrorID, target)
		if !filters.ExplicitWindow && len(a.Evidence) == 1 {
			stamp := a.Evidence[0].Time
			filters.Start, filters.End = stamp.Add(-5*time.Minute), stamp.Add(5*time.Minute)
		}
		a.index()
		return a
	}
	if filters.End.Sub(filters.Start) > 30*24*time.Hour {
		a.missing("主站运维查询时段最长30天，请缩小范围以补充错误和请求记录")
	} else {
		query := caddyMainWindow(filters.Start, filters.End)
		switch {
		case filters.UserID > 0:
			query.Set("user_id", strconv.FormatInt(filters.UserID, 10))
			query.Set("display", "raw")
			query.Set("scope", "all")
			query.Set("finance", "include")
			a.readPage(ctx, b, mainAdminPath+"/ops/error-records", "caddyErrorRecords", "error", query, false, *filters)
		case filters.RequestID != "":
			query.Set("request_id", filters.RequestID)
			a.readPage(ctx, b, mainAdminPath+"/ops/requests", "caddyRequests", "request", query, false, *filters)
		case filters.ClientRequestID != "":
			query.Set("client_request_id", filters.ClientRequestID)
			a.readPage(ctx, b, mainAdminPath+"/ops/system-logs", "caddySystemLogs", "system", query, false, *filters)
		}
	}
	if filters.UserID > 0 || filters.RequestID != "" {
		if !b.allowed(ctx, true) {
			a.missing(mainQueryReason(errMainDetailsDisabled))
			a.Coverage = append(a.Coverage, caddyMainCoverage{Path: mainAdminPath + "/usage", Reason: mainQueryReason(errMainDetailsDisabled)})
		} else {
			start := filters.Start.UTC().Truncate(time.Minute)
			end := filters.End.UTC().Truncate(time.Minute)
			if end.Before(filters.End) {
				end = end.Add(time.Minute)
			}
			for start.Before(end) {
				if ctx.Err() != nil {
					a.missing(mainQueryReason(ctx.Err()))
					break
				}
				next := start.Add(3 * time.Hour)
				if next.After(end) {
					next = end
				}
				query := caddyMainWindow(start, next)
				query.Set("exact_total", "true")
				if filters.UserID > 0 {
					query.Set("user_id", strconv.FormatInt(filters.UserID, 10))
				} else {
					query.Set("request_id", filters.RequestID)
				}
				a.readPage(ctx, b, mainAdminPath+"/usage", "caddyUsage", "usage", query, true, *filters)
				start = next
			}
		}
	}
	a.index()
	return a
}

func (a *caddyAssociation) index() {
	// Canonical ordering means source presentation order alone cannot
	// invalidate a continuation. Repeated identical evidence is counted once.
	sort.Slice(a.Evidence, func(i, j int) bool {
		left, right := a.Evidence[i], a.Evidence[j]
		if !left.Time.Equal(right.Time) {
			return left.Time.Before(right.Time)
		}
		return caddyHash(left) < caddyHash(right)
	})
	unique := a.Evidence[:0]
	seen := map[string]bool{}
	a.addresses = map[string][]caddyEvidence{}
	a.requestIDs = map[string][]caddyEvidence{}
	a.clientIDs = map[string][]caddyEvidence{}
	for _, e := range a.Evidence {
		key := caddyHash(e)
		if seen[key] {
			continue
		}
		seen[key] = true
		unique = append(unique, e)
		if e.Address != "" {
			a.addresses[e.Address] = append(a.addresses[e.Address], e)
		}
		if e.RequestID != "" {
			a.requestIDs[e.RequestID] = append(a.requestIDs[e.RequestID], e)
		}
		if e.ClientRequestID != "" {
			a.clientIDs[e.ClientRequestID] = append(a.clientIDs[e.ClientRequestID], e)
		}
	}
	a.Evidence = unique
}

func (a *caddyAssociation) digest() string {
	if a == nil {
		return ""
	}
	return caddyHash([]any{a.Evidence, a.Coverage, a.Complete, a.Missing})
}

func (a *caddyAssociation) hasEvidence() bool {
	return len(a.addresses) > 0 || len(a.requestIDs) > 0 || len(a.clientIDs) > 0
}

func (a *caddyAssociation) associate(record caddyRecord, filters caddyFilters, includeEvidence bool) (map[string]any, bool) {
	// Compare only the same semantic ID. An explicit caller-provided ID
	// can be used even when the main site is unavailable.
	if filters.RequestID != "" && record.RequestID != "" && !record.ResponseRequestID && record.RequestID != filters.RequestID ||
		filters.ClientRequestID != "" && record.ClientRequestID != "" && record.ClientRequestID != filters.ClientRequestID {
		return nil, false
	}
	var requests []caddyEvidence
	if !record.ResponseRequestID {
		requests = a.requestIDs[record.RequestID]
	}
	clients := a.clientIDs[record.ClientRequestID]
	if len(requests) > 0 || len(clients) > 0 || filters.RequestID != "" && !record.ResponseRequestID && record.RequestID == filters.RequestID || filters.ClientRequestID != "" && record.ClientRequestID == filters.ClientRequestID {
		out := map[string]any{"kind": "exact_id", "main_coverage_complete": a.Complete}
		if includeEvidence {
			exact := append(append([]caddyEvidence(nil), requests...), clients...)
			out["evidence"] = caddyCandidateEvidence(record, exact)
		}
		return out, true
	}
	if filters.ErrorID > 0 && (record.RequestID != "" && !record.ResponseRequestID && len(a.requestIDs) > 0 || record.ClientRequestID != "" && len(a.clientIDs) > 0) {
		return nil, false
	}

	address := caddyString(record.Data["remote_ip"])
	candidates := a.addresses[address]
	if len(candidates) > 0 {
		out := map[string]any{"kind": "address_candidate", "address": address, "address_sharing": "未确认地址是否共享", "multiple_candidates": len(candidates) > 1, "main_coverage_complete": a.Complete}
		if !includeEvidence {
			return out, true
		}
		out["evidence"] = caddyCandidateEvidence(record, candidates)
		otherUser := map[string]bool{}
		for _, candidate := range candidates {
			if id, ok := mainInteger(candidate.Data["user_id"]); ok {
				otherUser[id.String()] = true
			}
		}
		if len(otherUser) > 1 {
			out["address_sharing"] = "存在共享地址证据"
		}
		return out, true
	}
	if record.ResponseRequestID && filters.RequestID != "" && record.RequestID == filters.RequestID {
		return map[string]any{"kind": "no_match", "recorded_id_match": true, "reason": "命中 Caddy 已记录的响应 X-Request-ID；尚未确认它与主站请求编号含义相同", "main_coverage_complete": a.Complete}, true
	}
	if filters.RemoteIP != "" && address == filters.RemoteIP {
		return map[string]any{"kind": "no_match", "reason": "按调用者提供的来源地址直接查询，未确认客户归属", "main_coverage_complete": a.Complete}, true
	}
	return nil, false
}

func caddyCandidateEvidence(record caddyRecord, evidence []caddyEvidence) []map[string]any {
	path := caddyString(record.Data["path"])
	rows := make([]map[string]any, 0, min(len(evidence), 4))
	best := map[string]caddyEvidence{}
	deltas := map[string]time.Duration{}
	for _, e := range evidence {
		previous, exists := best[e.Kind]
		if exists && previous.Path == path && e.Path != path {
			continue
		}
		difference := record.Time.Sub(e.Time)
		abs := difference
		if abs < 0 {
			abs = -abs
		}
		if !exists || e.Path == path && previous.Path != path || abs < deltas[e.Kind] {
			best[e.Kind] = e
			deltas[e.Kind] = abs
		}
	}
	for _, kind := range []string{"error", "usage", "request", "system"} {
		event, exists := best[kind]
		if !exists {
			continue
		}
		row := mainFields(event.Data, "id error_id user_id status_code client_status_code upstream_status_code duration_ms", "request_id client_request_id created_at", "")
		// These fields were already projected by mainCaddyEvidence before the
		// association index was built.
		for _, key := range []string{"request_observation", "extra", "user_agent"} {
			if val, exists := event.Data[key]; exists {
				row[key] = val
			}
		}
		row["kind"] = event.Kind
		row["same_path"] = path != "" && path == event.Path
		row["time_difference_ms"] = float64(record.Time.Sub(event.Time)) / float64(time.Millisecond)
		if duration, ok := caddyFloat(record.Data["duration_ms"]); ok {
			if mainDuration, ok := caddyFloat(event.Data["duration_ms"]); ok {
				row["duration_difference_ms"] = duration - mainDuration
			}
		}
		row["time_note"] = "Caddy 为完成时刻，主站为记录创建时刻；时间差仅作关联线索"
		rows = append(rows, row)
	}
	return rows
}

func caddyHasDirectCondition(filters caddyFilters) bool {
	return filters.RemoteIP != "" || filters.RequestID != "" || filters.ClientRequestID != ""
}

func caddyAssociationMissing(a *caddyAssociation) string {
	return "当前无法从主站取得该用户的来源地址或关联编号，请使用此前查到的请求编号、来源 IP 或故障时间继续查 Caddy。"
}
