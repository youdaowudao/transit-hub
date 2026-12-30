package ai_call

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"

	"transithub/backend/internal/modules/chanshui"
	"transithub/backend/internal/modules/upstream"
)

const diagnosticPath = upstream.RequestDiagnosticPath

type diagnosticPoint struct {
	generation uint64
	kind       string
	id         int64
	page       string
}

func hasPointSelector(filters map[string]json.RawMessage) bool {
	for _, k := range []string{"request_id", "client_request_id", "error_id", "usage_id", "recheck", "gateway_request_id", "billing_request_id", "upstream_request_id"} {
		if _, exists := filters[k]; exists {
			return true
		}
	}
	return false
}

// Decimal strings are useful for AI clients that cannot represent int64
// exactly. Always send the business row as an exact positive decimal.
func parseBusinessRow(raw json.RawMessage, id *int64) bool {
	text := strings.TrimSpace(string(raw))
	if strings.HasPrefix(text, "\"") {
		if json.Unmarshal(raw, &text) != nil {
			return false
		}
	}
	n, err := strconv.ParseInt(text, 10, 64)
	if err != nil || n <= 0 || strconv.FormatInt(n, 10) != text {
		return false
	}
	*id = n
	return true
}

func parseDiagnostic(item caddyQueryItem) (diagnosticPoint, error) {
	var p diagnosticPoint
	for k, raw := range item.Filters {
		switch k {
		case "usage_id", "error_id":
			if p.kind != "" || !parseBusinessRow(raw, &p.id) {
				return p, errors.New("只填一条用量明细 usage_id 或单条错误明细 error_id，编号须为正整数")
			}
			p.kind = strings.TrimSuffix(k, "_id")
		case "recheck":
			if json.Unmarshal(raw, &p.page) != nil || !validPageRef(p.page) {
				return p, errors.New("续页标记无效或已停用，请用原明细编号重新查询")
			}
		default:
			return p, errors.New("按单查询只接受 usage_id 或 error_id 和可选 recheck，请先从获准的用量或错误明细中选定一行")
		}
	}
	if p.kind == "" {
		return p, errors.New("请使用用量明细 usage_id 或单条错误明细 error_id，不能用代表组号或请求号定位")
	}
	return p, nil
}

// Check both directions of the binding. A remote source cannot claim a
// different workspace's grant, even if the same host appears in both.
func (service *caddyService) diagnosticSources(workspace, origin string) (map[string]caddyGrant, bool) {
	if service == nil {
		return nil, false
	}
	grants := map[string]caddyGrant{}
	hosts := map[string]bool{}
	for _, src := range service.sources {
		g, ok := src.grant(workspace)
		if !ok {
			continue
		}
		if g.DiagnosticSourceID == "" || g.DiagnosticOrigin != origin || !requestIDPattern.MatchString(g.DiagnosticSourceID) {
			return nil, false
		}
		if _, exists := grants[g.DiagnosticSourceID]; exists {
			return nil, false
		}
		for _, h := range g.Hosts {
			h = strings.ToLower(h)
			if hosts[h] {
				return nil, false
			}
			hosts[h] = true
		}
		grants[g.DiagnosticSourceID] = g
	}
	return grants, len(grants) > 0
}

func (service *caddyService) readDiagnostic(ctx context.Context, workspace string, b *mainQueryBatch, p diagnosticPoint, result caddyQueryResult, budget int) caddyQueryResult {
	result.Status = "unavailable"
	if budget <= 0 {
		result.Error = makeProblem("budget", errMainBudget.Error(), "not_started", false)
		return result
	}
	if b == nil || b.diagnosticRevoked || !b.allowed(ctx, true) {
		if b != nil {
			b.diagnosticRevoked = true
			service.pages.revoke(b.owner.UserID, workspace)
		}
		result.Error = makeProblem("permission", "按单查询需要当前工作区和来源获准读取主站、主站明细及 Caddy 日志", "not_started", false)
		return result
	}
	grants, ok := service.diagnosticSources(workspace, b.session.BaseURL)
	if !ok {
		b.diagnosticRevoked = true
		service.pages.revoke(b.owner.UserID, workspace)
		result.Error = makeProblem("source", "主站按单读取的来源绑定缺失或冲突，请核对工作区、主站地址和日志源授权", "not_started", false)
		return result
	}
	// The main cursor never enters a URL, source filters or AI output.
	key := diagnosticPageKey{generation: p.generation, ips: b.diagnosticIPs, mainUser: b.session.UserID, workspace: workspace, principal: b.owner.UserID, origin: b.session.BaseURL, kind: p.kind, id: p.id, ref: p.page}
	verified := service.pages != nil
	for _, grant := range grants {
		verified = verified && grant.DiagnosticCursorVerified
	}
	if p.page != "" && !verified {
		service.pages.revoke(b.owner.UserID, workspace)
		result.Error = makeProblem("pagination", "主站按单续查通道尚未验收，请联系管理员", "not_started", false)
		return result
	}
	cursor, valid := service.pages.resolve(key)
	if !valid {
		result.Error = makeProblem("snapshot", "续查编号无效或已过期，请凭原明细行重新查询第一页", "not_started", false)
		return result
	}
	q := url.Values{"kind": {p.kind}, "id": {strconv.FormatInt(p.id, 10)}}
	call := mainReadCall{pageRef: p.page, diagnosticCursor: cursor, Path: diagnosticPath, Query: q, Projection: "requestDiagnostic", Details: true}
	call.finishDiagnostic = func(doc mainObject) (mainObject, error) {
		if !diagnosticScope(doc, grants) {
			return nil, errDiagnosticScope
		}
		token, more := doc["next_cursor"].(string)
		delete(doc, "next_cursor")
		if !diagnosticEvidenceSafe(doc, "", cursor, token) {
			return nil, errDiagnosticFormat
		}
		if more {
			doc["has_more"] = true
			if verified {
				doc["recheck"] = service.pages.store(key, token)
			}
		}
		return doc, nil
	}
	value, _, err := b.read(ctx, call)
	if err != nil {
		state, _ := readErrorStatus(err)
		denied := state == "not_authorized"
		if denied || errors.Is(err, errDiagnosticScope) || errors.Is(err, errMainDetailsDisabled) {
			b.diagnosticRevoked = true
			service.pages.revoke(b.owner.UserID, workspace)
		} else if p.page != "" {
			service.pages.forget(key)
		}
		result.Error = diagnosticError(err)
		return result
	}
	doc, ok := value.(mainObject)
	if !ok || !b.allowed(ctx, true) {
		b.diagnosticRevoked = true
		service.pages.revoke(b.owner.UserID, workspace)
		result.Error = makeProblem("permission", "无法核对当前明细的读取许可、来源和域名，请检查授权", "not_started", false)
		return result
	}
	if p.page != "" {
		// Another authorized item in this batch may use the same cached page.
		b.consumedPages = append(b.consumedPages, key)
	}
	meta := mainObject{}
	for _, k := range []string{"version", "anchor", "lookup", "association", "coverage"} {
		meta[k] = doc[k]
	}
	result.Diagnostic = meta
	for _, item := range doc["items"].([]any) {
		result.Data = append(result.Data, item.(mainObject))
	}
	for _, item := range result.Data {
		if item["unclassified"] == true {
			result.Missing = append(result.Missing, "主站含未核准或类型异常的诊断字段，已跳过相应内容")
			break
		}
	}
	result.Page.Returned = len(result.Data)
	if doc["has_more"] == true {
		result.Page.Recheck, _ = doc["recheck"].(string)
		result.Page.HasMore = true
		if result.Page.Recheck == "" {
			result.Missing = append(result.Missing, "本页后还有记录。续查通道尚未核准或复查编号已达上限，请由管理员核对")
		}
	}
	result.Status = "ok"
	if len(result.Missing) > 0 || mainGet(doc["coverage"], "complete") != true || mainGet(doc["association"], "truncated") == true || result.Page.HasMore || mainGet(doc["lookup"], "status") != "found" || mainGet(doc["association"], "kind") != "exact" {
		result.Status = "partial"
	}
	if packed, err := json.Marshal(result); err != nil || len(packed) > budget {
		result.Status = "unavailable"
		result.Error = makeProblem("budget", errMainBudget.Error(), "read", false)
		clearCaddyResultData(&result)
	}
	return result
}

var errDiagnosticScope = errors.New("主站证据的授权来源或域名无法核验")

func diagnosticScope(doc mainObject, grants map[string]caddyGrant) bool {
	// Empty and candidate-only pages carry no evidence rows. Only the
	// authorized business anchor can authorize the host and candidate count.
	site := caddyString(mainGet(doc["anchor"], "source_id"))
	host := caddyString(mainGet(doc["anchor"], "host"))
	grant, ok := grants[site]
	if !ok || !grant.allows(host) {
		return false
	}
	for _, list := range []any{doc["items"], mainGet(doc["coverage"], "gaps")} {
		for _, row := range list.([]any) {
			if mainGet(row, "source_id") != site || mainGet(row, "host") != host {
				return false
			}
		}
	}
	return true
}

func diagnosticError(err error) *chanshui.Problem {
	msg := mainQueryReason(err)
	if errors.Is(err, errDiagnosticScope) || errors.Is(err, errDiagnosticFormat) {
		msg = err.Error()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		msg = "主站按单读取超时，请按同一明细行稍后重查"
	}
	step := "diagnostic"
	retry := false
	state, _ := readErrorStatus(err)
	if state == "not_authorized" || errors.Is(err, errDiagnosticScope) || errors.Is(err, errMainDetailsDisabled) {
		return makeProblem("permission", "主站拒绝按单读取或无法复核获准的来源范围，请检查明细及入口日志权限", "read", false)
	}
	var remote *upstream.RequestError
	if errors.As(err, &remote) {
		switch remote.StatusCode {
		case 400:
			msg = "主站拒绝查询参数，请核对明细类型、行号和续页标记"
		case 404:
			msg = "主站按单接口或该明细不可用，请核对接口部署和授权记录"
		case 409:
			step = "snapshot"
			msg = "续页快照已变化，请按原明细行重新查询第一页"
		case 503:
			msg = "主站按单定位暂不可用，请待主站就绪后再查"
			retry = true
		case 429:
			retry = true
		}
	}
	return makeProblem(step, msg, "read", retry)
}

var errDiagnosticFormat = errors.New("主站按单诊断版本、编号或证据格式无法确认")

func diagnosticInt(v any, min int64) (int64, bool) {
	n, ok := mainInteger(v)
	if !ok || !n.IsInt64() || n.Int64() < min {
		return 0, false
	}
	return n.Int64(), true
}
func diagnosticTime(v any) bool {
	_, err := time.Parse(time.RFC3339Nano, caddyString(v))
	return err == nil
}

func diagnosticAssociation(assoc any) (mainObject, error) {
	kind := caddyString(mainGet(assoc, "kind"))
	count, countOK := diagnosticInt(mainGet(assoc, "candidate_count"), 0)
	truncated, ok := mainGet(assoc, "truncated").(bool)
	if !ok || !countOK || !mainHas("exact candidate conflict none", kind) || kind == "exact" && count != 1 {
		return nil, errDiagnosticFormat
	}
	reason := caddyString(mainGet(assoc, "reason"))
	if reason == "scope_mismatch" {
		return nil, errDiagnosticScope
	}
	if kind == "exact" && (reason != "trusted_client_id" || truncated) {
		return nil, errDiagnosticFormat
	}
	if kind == "none" && count != 0 || reason == "id_conflict" && kind != "conflict" {
		return nil, errDiagnosticFormat
	}
	if !mainHas("trusted_client_id shared_gateway_id id_conflict missing_common_id outside_coverage lookup_timeout read_limit unconfirmed_candidates", reason) {
		reason = "unknown"
	}
	return mainObject{"kind": kind, "reason": reason, "candidate_count": count, "truncated": truncated}, nil
}

func projectDiagnostic(call mainReadCall, value any) (any, error) {
	version, _ := diagnosticInt(mainGet(value, "version"), 1)
	anchor := mainGet(value, "anchor")
	rawID := mainGet(anchor, "id")
	if _, lossy := rawID.(float64); lossy && rawID.(float64) > 9007199254740991 {
		return nil, errDiagnosticFormat
	}
	id, _ := diagnosticInt(rawID, 1)
	if version != 1 || id == 0 || strconv.FormatInt(id, 10) != call.Query.Get("id") || mainGet(anchor, "kind") != call.Query.Get("kind") {
		return nil, errDiagnosticFormat
	}
	site := caddyString(mainGet(anchor, "source_id"))
	host := caddyString(mainGet(anchor, "host"))
	if !requestIDPattern.MatchString(site) || host == "" || caddyHost(host) != host {
		return nil, errDiagnosticScope
	}
	bound := mainObject{"id": strconv.FormatInt(id, 10), "kind": call.Query.Get("kind"), "source_id": site, "host": host}
	if !diagnosticTurns(bound, anchor, "ws_turn") {
		return nil, errDiagnosticFormat
	}
	result := mainObject{"version": 1, "anchor": bound}
	lookup := mainGet(value, "lookup")
	status := caddyString(mainGet(lookup, "status"))
	retry, ok := mainGet(lookup, "retryable").(bool)
	if !ok || !mainHas("found pending connection_open not_covered expired gap unknown rotated limit timeout unavailable no_match", status) {
		return nil, errDiagnosticFormat
	}
	state := mainObject{"status": status, "retryable": retry}
	if retry {
		when := caddyString(mainGet(lookup, "retry_when"))
		if !mainHas("after_flush after_close after_recovery next_page narrow_scope", when) {
			return nil, errDiagnosticFormat
		}
		state["retry_when"] = when
	}
	if !retry && mainGet(lookup, "retry_when") != nil {
		return nil, errDiagnosticFormat
	}
	result["lookup"] = state
	association, err := diagnosticAssociation(mainGet(value, "association"))
	if err != nil {
		return nil, err
	}
	result["association"] = association
	kind := association["kind"].(string)
	coverage, err := diagnosticCoverage(mainGet(value, "coverage"), 1)
	if err != nil {
		return nil, err
	}
	result["coverage"] = coverage
	items, ok := mainGet(value, "items").([]any)
	if !ok || len(items) > 10 || status == "found" && len(items) == 0 && kind != "candidate" || status == "no_match" && len(items) > 0 {
		return nil, errDiagnosticFormat
	}
	// Gateway-only matches authorize a count, never raw candidate rows.
	if kind == "candidate" && (association["reason"] != "shared_gateway_id" || len(items) != 0 || association["candidate_count"] == int64(0) && association["truncated"] == false) {
		return nil, errDiagnosticFormat
	}
	rows := make([]any, 0, len(items))
	for _, raw := range items {
		row, err := diagnosticRecord(raw, 1)
		if err != nil {
			return nil, err
		}
		if !validDiagnosticTurn(bound, row, kind) {
			return nil, errDiagnosticFormat
		}
		if row["source"] == "main_"+call.Query.Get("kind") && caddyString(mainGet(mainGet(row, "fields"), "session_id")) != "" && kind != "exact" {
			delete(row["fields"].(mainObject), "session_id")
			row["unclassified"] = true
		}
		if row["source"] == "main_usage" && call.Query.Get("kind") != "usage" || row["source"] == "main_error" && call.Query.Get("kind") != "error" {
			return nil, errDiagnosticFormat
		}
		rows = append(rows, row)
	}
	result["items"] = rows
	if cursor, provided := value.(mainObject)["next_cursor"]; provided {
		token := caddyString(cursor)
		if !upstream.ValidDiagnosticCursor(token) || token == call.diagnosticCursor {
			return nil, errDiagnosticFormat
		}
		result["next_cursor"] = token
	}
	return result, nil
}
