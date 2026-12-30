package ai_call

import (
	"strings"
	"transithub/backend/internal/modules/upstream"
)

func diagnosticTurns(out mainObject, raw any, keys string) bool {
	for _, key := range strings.Fields(keys) {
		if v := mainGet(raw, key); v != nil {
			n, ok := diagnosticInt(v, 1)
			if !ok {
				return false
			}
			out[key] = n
		}
	}
	return true
}

func diagnosticSource(raw any) (mainObject, error) {
	source := caddyString(mainGet(raw, "source"))
	host := caddyString(mainGet(raw, "host"))
	id := caddyString(mainGet(raw, "source_id"))
	if caddyHost(host) != host || host == "" || !requestIDPattern.MatchString(id) || !mainHas("main_usage main_error main_summary caddy_access", source) {
		return nil, errDiagnosticFormat
	}
	return mainObject{"source": source, "source_id": id, "host": host}, nil
}

func diagnosticCoverage(raw any, version int) (mainObject, error) {
	gaps, ok := mainGet(raw, "gaps").([]any)
	complete, flag := mainGet(raw, "complete").(bool)
	if !ok || !flag || !diagnosticTime(mainGet(raw, "effective_from")) || complete && len(gaps) > 0 {
		return nil, errDiagnosticFormat
	}
	output := mainObject{"complete": complete, "effective_from": mainGet(raw, "effective_from")}
	if stamp := mainGet(raw, "through"); stamp != nil {
		if !diagnosticTime(stamp) {
			return nil, errDiagnosticFormat
		}
		output["through"] = stamp
	}
	list := make([]any, 0, len(gaps))
	for _, rawGap := range gaps {
		gap, err := diagnosticSource(rawGap)
		if err != nil {
			return nil, err
		}
		certainty := caddyString(mainGet(rawGap, "certainty"))
		if !mainHas("record interval unknown", certainty) {
			return nil, errDiagnosticFormat
		}
		gap["certainty"] = certainty
		reason := caddyString(mainGet(rawGap, "reason"))
		if version == 2 && reason == "scope_mismatch" {
			return nil, errDiagnosticScope
		}
		if !mainHas("queue_full disk_full disk_error write_failed dropped rotated limit timeout unknown unavailable not_covered expired missing_position", reason) && !(version == 2 && mainHas("ambiguous id_conflict", reason)) {
			reason = "unknown"
		}
		gap["reason"] = reason
		for _, name := range []string{"from", "to"} {
			if v := mainGet(rawGap, name); v != nil {
				if !diagnosticTime(v) {
					return nil, errDiagnosticFormat
				}
				gap[name] = v
			}
		}
		if version == 2 && mainHas("ambiguous id_conflict", reason) {
			list = append(list, gap)
			continue
		}
		if n, ok := diagnosticInt(mainGet(rawGap, "count"), 0); ok {
			gap["count"] = n
		} else if version == 2 && mainGet(rawGap, "count") != nil {
			return nil, errDiagnosticFormat
		}
		list = append(list, gap)
	}
	output["gaps"] = list
	return output, nil
}

// A shared handshake can supplement a turn, but its response metrics,
// headers and status belong to the connection, not that turn.
func validDiagnosticTurn(anchor, row mainObject, kind string) bool {
	selected, numbered := anchor["ws_turn"]
	current, hasTurn := row["ws_turn"]
	// A usage/error observation may carry a second, independently typed
	// turn. Either declaration can disprove an exact match.
	if observed := mainGet(mainGet(row["fields"], "request_observation"), "ws_turn"); observed != nil {
		turn, ok := diagnosticInt(observed, 1)
		if !ok || (hasTurn && current != turn) || row["scope"] == "connection" {
			return false
		}
		if numbered && kind == "exact" && selected != turn {
			return false
		}
	}
	if hasTurn {
		return !numbered || current == selected || kind != "exact"
	}
	if row["scope"] == "connection" {
		if !numbered || kind != "exact" {
			return false
		}
		if row["source"] == "caddy_access" {
			return true
		}
		return row["source"] == "main_summary" && mainGet(mainGet(row["fields"], "entry"), "protocol") == "ws"
	}
	return !numbered || kind != "exact" || !mainHas("main_summary caddy_access", caddyString(row["source"]))
}

func diagnosticRecord(raw any, version int) (mainObject, error) {
	row, err := diagnosticSource(raw)
	if err != nil || !diagnosticTime(mainGet(raw, "at")) || !diagnosticTurns(row, raw, "ws_turn attempt") {
		return nil, errDiagnosticFormat
	}
	row["at"] = mainGet(raw, "at")
	input, ok := mainGet(raw, "fields").(mainObject)
	ids, hasIDs := mainGet(raw, "ids").([]any)
	missing, hasMissing := mainGet(raw, "missing_fields").([]any)
	if !ok || !hasIDs || !hasMissing || len(ids) > 12 {
		return nil, errDiagnosticFormat
	}
	numbers := []mainObject{}
	for _, id := range ids {
		kind := caddyString(mainGet(id, "kind"))
		origin := caddyString(mainGet(id, "origin"))
		if !mainHas("gateway client inbound_client billing upstream response", kind) || !mainHas("ingress_header main_context gateway_response usage_row error_row upstream_response caddy_record", origin) {
			continue
		}
		val := caddyID(mainGet(id, "value"))
		entry := mainObject{"kind": kind, "origin": origin}
		// Only these pairs assert a trusted business identifier. A UUID shape
		// or an inbound client declaration by itself is never an authorization.
		trusted := kind == "client" && mainHas("gateway_response main_context", origin) || kind == "gateway" && origin == "main_context" || kind == "billing" && origin == "usage_row" || kind == "upstream" && origin == "upstream_response"
		if !trusted || val == "" {
			entry["state"] = "present_only"
		} else {
			entry["value"] = val
		}
		numbers = append(numbers, entry)
	}
	row["ids"] = numbers
	if attempts, exists := input["attempts"].([]any); exists && len(attempts) > 6 {
		return nil, errDiagnosticFormat
	}
	projected := diagnosticFields(input, caddyString(row["source"]), caddyString(row["host"]))
	if version == 2 {
		if err := projectReviewDelivery(row, input, projected, missing); err != nil {
			return nil, err
		}
	}
	row["fields"] = projected
	if !diagnosticClassified(input, projected) {
		row["unclassified"] = true
	}
	absent := []mainObject{}
	for _, v := range missing {
		path, reason := caddyString(mainGet(v, "field")), caddyString(mainGet(v, "reason"))
		if path == "ws_turn" && reason == "connection_only" {
			if row["ws_turn"] != nil {
				return nil, errDiagnosticFormat
			}
			row["scope"] = "connection"
		} else if !diagnosticMissingField(path, reason, version) {
			row["unclassified"] = true
			continue
		}
		absent = append(absent, mainObject{"field": path, "reason": reason})
	}
	row["missing_fields"] = absent
	return row, nil
}

func diagnosticMissingField(path, reason string, version int) bool {
	if version == 2 {
		return (diagnosticKnownField(path) || reviewDeliveryField(path)) &&
			mainHas("not_enabled not_observed not_recorded not_applicable invalid truncated connection_only expired partial_window filtered", reason)
	}
	return diagnosticKnownField(path) && mainHas("not_recorded not_observed filtered not_applicable invalid truncated", reason)
}

// Unknown response keys never flow into AI text, including missing paths.
// Only classify the presence of unprojected fields in the approved DTO.
func diagnosticClassified(input, projected mainObject) bool {
	for key, raw := range input {
		v, ok := projected[key]
		if !ok {
			return false
		}
		if dict, ok := raw.(mainObject); ok {
			nested, ok := v.(mainObject)
			if !ok || !diagnosticClassified(dict, nested) {
				return false
			}
		}
		if entries, ok := raw.([]any); ok && key == "attempts" {
			filtered, _ := v.([]any)
			if len(entries) != len(filtered) {
				return false
			}
			for i, entry := range entries {
				obj, ok := entry.(mainObject)
				mapped, approved := filtered[i].(mainObject)
				if !ok || !approved || !diagnosticClassified(obj, mapped) {
					return false
				}
			}
		}
	}
	return true
}

const diagnosticCounts = "duration_ms first_token_ms request_type_code remote_port status size bytes_read"
const diagnosticEntry = "thread_source window_source session_thread subagent client_name declared_version engine_version source session_header relation protocol repeated"
const diagnosticChanges = "user_agent originator session thread protocol compression"
const diagnosticTLS = "version cipher_suite protocol server_name resumed"

func diagnosticKnownField(path string) bool {
	parent, key, nested := strings.Cut(path, ".")
	if !nested {
		return mainHas(diagnosticCounts+" gateway_status elapsed_ms attempts_total attempts_incomplete user_agent session_id inbound_endpoint request_type remote_ip client_ip method path protocol tls entry attempts request_observation", parent)
	}
	switch parent {
	case "entry":
		return mainHas(diagnosticEntry, key)
	case "tls":
		return mainHas(diagnosticTLS, key)
	case "request_observation":
		return mainHas(observationNumbers+" "+observationStrings+" "+observationBools, key)
	case "attempts":
		return mainHas("transport attempt changes", key) || strings.HasPrefix(key, "changes.") && mainHas(diagnosticChanges, strings.TrimPrefix(key, "changes."))
	}
	return false
}

func diagnosticFields(input mainObject, source, host string) mainObject {
	out := mainObject{}
	if source == "main_usage" || source == "main_error" {
		mainText(out, input, "user_agent")
		mainEndpoint(out, input, "inbound_endpoint")
		if session, ok := input["session_id"].(string); ok && mainSessionID(session) {
			out["session_id"] = session
		}
		if typ := caddyString(input["request_type"]); mainHas("sync stream ws ws_v2 websocket http unknown", typ) {
			out["request_type"] = typ
		}
		mainNested(out, input, "request_observation", func(raw any) mainObject {
			observation := mainRequestObservation(raw)
			delete(observation, "unclassified_fields")
			if budget, ok := observation["memory_budget"].(mainObject); ok {
				delete(budget, "unclassified_fields")
			}
			return observation
		})
	}
	if source == "caddy_access" {
		mainIP(out, input, "remote_ip client_ip")
		if path, complete := caddyPath(caddyString(input["path"])); complete && path != "" && !strings.ContainsAny(caddyString(input["path"]), "?#") {
			out["path"] = path
		}
		if method := caddyString(input["method"]); mainHas("GET HEAD POST PUT DELETE CONNECT OPTIONS PATCH TRACE", method) {
			out["method"] = method
		}
		if n, ok := caddyFloat(input["duration_ms"]); mainNumber(input["duration_ms"]) && ok && n >= 0 {
			out["duration_ms"] = input["duration_ms"]
		}
		mainNested(out, input, "tls", func(t any) mainObject {
			row := mainFields(t, "", "", "resumed")
			for _, key := range []string{"version", "cipher_suite"} {
				if n, ok := diagnosticInt(mainGet(t, key), 0); ok && n <= 65535 {
					row[key] = n
				}
			}
			if name := caddyString(mainGet(t, "server_name")); strings.EqualFold(name, host) {
				row["server_name"] = name
			}
			if proto := caddyString(mainGet(t, "protocol")); mainHas("h2 h3 http/1.1", proto) {
				row["protocol"] = proto
			}
			return row
		})
	}
	var numericFields string
	switch source {
	case "caddy_access":
		numericFields = "remote_port status size bytes_read"
	case "main_usage", "main_error":
		numericFields = "duration_ms first_token_ms request_type_code"
	case "main_summary":
		numericFields = "gateway_status elapsed_ms attempts_total"
	}
	for _, k := range strings.Fields(numericFields) {
		if input[k] == nil {
			if _, exists := input[k]; exists {
				out[k] = nil
			}
			continue
		}
		if n, ok := diagnosticInt(input[k], 0); ok && (k != "status" && k != "gateway_status" || n <= 999) && (k != "remote_port" || n <= 65535) {
			out[k] = n
		}
	}
	if protocol := caddyString(input["protocol"]); source == "caddy_access" && mainHas("HTTP/1.0 HTTP/1.1 HTTP/2 HTTP/2.0 HTTP/3 HTTP/3.0", protocol) {
		out["protocol"] = protocol
	}
	if source == "main_summary" {
		diagnosticSummary(out, input)
	}
	for key := range input {
		if input[key] == nil && diagnosticKnownField(key) {
			out[key] = nil
		}
	}
	return out
}

func diagnosticSummary(out, input mainObject) {
	if v, ok := input["attempts_incomplete"].(bool); ok {
		out["attempts_incomplete"] = v
	}
	mainNested(out, input, "entry", func(v any) mainObject {
		row := mainFields(v, "", "", "repeated subagent")
		name := caddyString(mainGet(v, "client_name"))
		if knownClientAttribute("originator", name) || name == "Codex Desktop" || name == "Claude Code" {
			row["client_name"] = name
		}
		for _, k := range []string{"declared_version", "engine_version"} {
			if version := caddyString(mainGet(v, k)); upstream.AIClientVersion(version) {
				row[k] = version
			}
		}
		for k, choices := range map[string]string{
			"thread_source": "header", "window_source": "header", "session_thread": "equal different",
			"session_header": caddyConversationHeaders, "source": "ua originator client_metadata protocol multiple unknown", "relation": "single same conflict unknown", "protocol": "http sse ws unknown"} {
			if text := caddyString(mainGet(v, k)); mainHas(choices, strings.ToLower(text)) || mainHas(choices, text) {
				row[k] = text
			}
		}
		return row
	})
	mainRowField(out, input, "attempts", func(v any) mainObject {
		row := mainObject{}
		if !diagnosticTurns(row, v, "attempt") || row["attempt"] == nil || row["attempt"].(int64) > 6 {
			return row
		}
		if protocol := caddyString(mainGet(v, "transport")); mainHas("http sse ws unknown", protocol) {
			row["transport"] = protocol
		}
		mainNested(row, v, "changes", func(changes any) mainObject {
			safe := mainObject{}
			for _, field := range strings.Fields(diagnosticChanges) {
				if state := caddyString(mainGet(changes, field)); mainHas("same added removed changed both_absent unobserved not_sent", state) {
					safe[field] = state
				}
			}
			return safe
		})
		return row
	})
}
