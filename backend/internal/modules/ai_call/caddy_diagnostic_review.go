package ai_call

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"

	"transithub/backend/internal/modules/upstream"
)

var reviewRequestPattern = regexp.MustCompile(`^q_[0-9a-f]{32}$`)

// Only evidence is suitable for model output. Keep continuation data private.
// The ordinary main-query and single-row tools never call this projection.
type diagnosticReviewPage struct {
	evidence mainObject
	cursor   string
}

func projectDiagnosticReview(status int, raw []byte, reviewID, cursor string, grants map[string]caddyGrant) (diagnosticReviewPage, error) {
	var denied diagnosticReviewPage
	if status != 200 {
		return denied, reviewFailure(status)
	}
	if len(raw) > 1<<20 || !upstream.ValidReviewID(reviewID) || !json.Valid(raw) {
		return denied, errDiagnosticFormat
	}
	var envelope mainObject
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&envelope) != nil {
		return denied, errDiagnosticFormat
	}
	if envelope["code"] != json.Number("0") {
		code, valid := diagnosticInt(envelope["code"], 1)
		if !valid || code > 599 {
			return denied, errDiagnosticFormat
		}
		return denied, reviewFailure(int(code))
	}
	data, ok := envelope["data"].(mainObject)
	if !ok || data["version"] != json.Number("2") {
		return denied, errDiagnosticFormat
	}
	anchor := data["anchor"]
	site, host := caddyString(mainGet(anchor, "source_id")), caddyString(mainGet(anchor, "host"))
	grant, ok := grants[site]
	if !ok || !requestIDPattern.MatchString(site) || host == "" || caddyHost(host) != host || !grant.allows(host) || mainGet(anchor, "review_id") != reviewID {
		return denied, errDiagnosticScope
	}
	if cursor != "" && (!grant.DiagnosticCursorVerified || !validReviewCursor(cursor)) {
		return denied, errDiagnosticScope
	}
	window, err := reviewWindow(data["window"])
	if err != nil {
		return denied, err
	}
	coverage, err := diagnosticCoverage(data["coverage"], 2)
	if err != nil {
		return denied, err
	}
	items, ok := data["items"].([]any)
	if !ok || len(items) > 10 {
		return denied, errDiagnosticFormat
	}
	lookup, next, err := reviewLookup(data, coverage["complete"] == true, len(items))
	if err != nil {
		return denied, err
	}
	if next != "" && (!grant.DiagnosticCursorVerified || next == cursor) {
		return denied, errDiagnosticScope
	}
	// Reject any reflection through trusted identifiers or nested business
	// fields before joining rows, choosing the next page or storing a cursor.
	rows := make([]any, 0, len(items))
	for _, rawRow := range items {
		row, err := reviewRecord(rawRow, window)
		if errors.Is(err, errReviewTurnConflict) {
			if mainGet(rawRow, "source_id") != site || mainGet(rawRow, "host") != host {
				return denied, errDiagnosticScope
			}
			coverage["complete"] = false
			gaps := coverage["gaps"].([]any)
			coverage["gaps"] = append(gaps, mainObject{
				"source_id": site, "host": host, "source": mainGet(rawRow, "source"),
				"reason": "id_conflict", "certainty": "record",
			})
			continue
		}
		if err != nil {
			return denied, err
		}
		if !diagnosticEvidenceSafe(row, reviewID, cursor, next) {
			return denied, errDiagnosticFormat
		}
		rows = append(rows, row)
	}
	doc := mainObject{
		"version": 2, "anchor": mainObject{"source_id": site, "host": host},
		"window": window, "lookup": lookup, "coverage": coverage,
		"truncated": data["truncated"], "items": rows,
	}
	if len(items) > 0 && len(rows) == 0 && lookup["status"] == "found" {
		doc["lookup"] = mainObject{"status": "conflict", "retryable": false}
	}
	if !diagnosticScope(doc, grants) {
		return denied, errDiagnosticScope
	}
	if !diagnosticEvidenceSafe(doc, reviewID, cursor, next) {
		return denied, errDiagnosticFormat
	}
	return diagnosticReviewPage{evidence: doc, cursor: next}, nil
}

type reviewFailure int

func (status reviewFailure) Error() string {
	// A refused review must never reveal its scope, upstream text or existence.
	switch status {
	case 400:
		return "主站拒绝复查号或续页参数，请核对原复查号及本地续页引用"
	case 401:
		return "主站无法验证复查身份，请由管理员核对专用通道和原连接"
	case 403, 404:
		return "主站未授权当前复查，请由管理员核对权限和追踪范围"
	case 409:
		return "复查快照已过期，请从第一页重新查询"
	case 503:
		return "主站诊断暂不可用，请稍后重查"
	default:
		return errDiagnosticFormat.Error()
	}
}

func diagnosticEvidenceSafe(value any, reviewID string, cursors ...string) bool {
	encoded, err := json.Marshal(value)
	if err != nil || reviewID != "" && bytes.Contains(encoded, []byte(reviewID)) {
		return false
	}
	for _, cursor := range cursors {
		if cursor != "" && bytes.Contains(encoded, []byte(`"`+cursor+`"`)) {
			return false
		}
	}
	return true
}

func validReviewCursor(value string) bool {
	return upstream.ValidDiagnosticCursor(value) && !upstream.ValidReviewID(value)
}

func reviewTime(value any) (time.Time, bool) {
	stamp, err := time.Parse(time.RFC3339Nano, caddyString(value))
	return stamp, err == nil
}

func reviewWindow(raw any) (mainObject, error) {
	scope, state := caddyString(mainGet(raw, "scope")), caddyString(mainGet(raw, "state"))
	start, fromOK := reviewTime(mainGet(raw, "started_at"))
	end, toOK := reviewTime(mainGet(raw, "ends_at"))
	if !mainHas("user business_key", scope) || !mainHas("active stopped elapsed", state) || !fromOK || !toOK || !start.Before(end) {
		return nil, errDiagnosticFormat
	}
	out := mainObject{"scope": scope, "state": state, "started_at": mainGet(raw, "started_at"), "ends_at": mainGet(raw, "ends_at")}
	if state == "stopped" {
		stamp := mainGet(raw, "stopped_at")
		stop, ok := reviewTime(stamp)
		if !ok || stop.Before(start) || stop.After(end) {
			return nil, errDiagnosticFormat
		}
		out["stopped_at"] = stamp
	} else if _, supplied := raw.(mainObject)["stopped_at"]; supplied {
		return nil, errDiagnosticFormat
	}
	return out, nil
}

func reviewLookup(data mainObject, complete bool, count int) (mainObject, string, error) {
	raw, ok := data["lookup"].(mainObject)
	status := caddyString(raw["status"])
	retry, flag := raw["retryable"].(bool)
	truncated, marked := data["truncated"].(bool)
	when, timed := raw["retry_when"]
	token, more := data["next_cursor"]
	next := caddyString(token)
	if !ok || !flag || !marked || !mainHas("found pending connection_open not_covered expired gap unknown rotated limit timeout unavailable no_match candidate conflict", status) {
		return nil, "", errDiagnosticFormat
	}
	if retry != timed || retry && !mainHas("after_flush after_close after_recovery next_page narrow_scope", caddyString(when)) {
		return nil, "", errDiagnosticFormat
	}
	if truncated != (status == "limit") || more != (when == "next_page") || more != (truncated && retry) {
		return nil, "", errDiagnosticFormat
	}
	if more && !validReviewCursor(next) {
		return nil, "", errDiagnosticFormat
	}
	if status == "found" && count == 0 || status == "no_match" && count > 0 || complete && !mainHas("found no_match", status) {
		return nil, "", errDiagnosticFormat
	}
	if mainHas("candidate conflict", status) && (count != 0 || retry || raw["candidate_count"] != nil) {
		return nil, "", errDiagnosticFormat
	}
	out := mainObject{"status": status, "retryable": retry}
	if retry {
		out["retry_when"] = when
	}
	return out, next, nil
}

var errReviewTurnConflict = errors.New("复查记录声明了冲突的 WS 轮次")

func reviewRecord(raw any, window mainObject) (mainObject, error) {
	ref := caddyString(mainGet(raw, "request_ref"))
	association, err := diagnosticAssociation(mainGet(raw, "association"))
	if err != nil || association["kind"] != "exact" || !reviewRequestPattern.MatchString(ref) {
		return nil, errDiagnosticScope
	}
	row, err := diagnosticRecord(raw, 2)
	if err != nil {
		return nil, err
	}
	row["request_ref"], row["association"] = ref, association
	if business, present := raw.(mainObject)["row"]; present {
		kind := caddyString(mainGet(business, "kind"))
		id, valid := diagnosticInt(mainGet(business, "id"), 1)
		usageOrError := mainHas("main_usage main_error", caddyString(row["source"]))
		if !valid || !mainHas("usage error", kind) || usageOrError && row["source"] != "main_"+kind {
			return nil, errDiagnosticFormat
		}
		row["row"] = mainObject{"kind": kind, "id": strconv.FormatInt(id, 10)}
	}
	fields := row["fields"].(mainObject)
	// Every turn is keyed by (request_ref, ws_turn). A nested business
	// observation can be the sole declaration. A handshake has no turn.
	if observed := mainGet(mainGet(fields, "request_observation"), "ws_turn"); observed != nil {
		turn, valid := diagnosticInt(observed, 1)
		if !valid || row["scope"] == "connection" || row["ws_turn"] != nil && row["ws_turn"] != turn {
			return nil, errReviewTurnConflict
		}
		row["ws_turn"] = turn
	}
	if row["scope"] == "connection" {
		handshake := row["source"] == "caddy_access" || row["source"] == "main_summary" && mainGet(fields["entry"], "protocol") == "ws"
		if !handshake || fields["delivery"] != nil {
			return nil, errDiagnosticFormat
		}
	} else if mainGet(fields["entry"], "protocol") == "ws" && row["ws_turn"] == nil {
		return nil, errDiagnosticFormat
	}
	if delivery, ok := fields["delivery"].(mainObject); ok {
		start, _ := reviewTime(window["started_at"])
		end, _ := reviewTime(window["ends_at"])
		if stop, ok := reviewTime(window["stopped_at"]); ok {
			end = stop
		}
		from, _ := reviewTime(delivery["observed_from"])
		until, _ := reviewTime(delivery["observed_until"])
		if from.Before(start) || !from.Before(end) || until.After(end) {
			return nil, errDiagnosticScope
		}
	}
	return row, nil
}

const reviewWriteCounts = "first_write_ms last_write_ms max_gap_ms bytes_written"

func reviewDeliveryField(path string) bool {
	key, nested := strings.CutPrefix(path, "delivery.")
	return path == "delivery" || nested && mainHas(reviewWriteCounts+" write_result upstream_terminal capture observed_from observed_until recipient_confirmed", key)
}

func projectReviewDelivery(row, fields, out mainObject, missing []any) error {
	raw, present := fields["delivery"]
	if !present {
		return nil
	}
	v, ok := raw.(mainObject)
	if !ok || row["source"] != "main_summary" {
		return errDiagnosticFormat
	}
	capture := caddyString(v["capture"])
	from, hasStart := reviewTime(v["observed_from"])
	until, hasEnd := reviewTime(v["observed_until"])
	if !mainHas("full partial", capture) || !hasStart || !hasEnd || until.Before(from) {
		return errDiagnosticFormat
	}
	receiptMissing := false
	for _, field := range missing {
		if mainGet(field, "field") == "delivery.recipient_confirmed" {
			if receiptMissing || mainGet(field, "reason") != "not_observed" {
				return errDiagnosticFormat
			}
			receiptMissing = true
		}
	}
	if !receiptMissing {
		return errDiagnosticFormat
	}
	projected := mainObject{"capture": capture, "observed_from": v["observed_from"], "observed_until": v["observed_until"]}
	for _, k := range strings.Fields(reviewWriteCounts) {
		if val, exists := v[k]; exists {
			n, valid := diagnosticInt(val, 0)
			if !valid {
				return errDiagnosticFormat
			}
			projected[k] = n
		}
	}
	for key, choices := range map[string]string{
		"write_result":      "success partial write_error flush_error canceled no_write unknown",
		"upstream_terminal": "completed failed incomplete eof_without_terminal canceled timeout not_started unknown",
	} {
		if state, supplied := v[key]; supplied {
			if !mainHas(choices, caddyString(state)) {
				return errDiagnosticFormat
			}
			projected[key] = state
		}
	}
	first, hasFirst := projected["first_write_ms"].(int64)
	last, hasLast := projected["last_write_ms"].(int64)
	gap, hasGap := projected["max_gap_ms"].(int64)
	if hasFirst && hasLast && (first > last || hasGap && gap > last-first) {
		return errDiagnosticFormat
	}
	out["delivery"] = projected
	return nil
}
