package ai_call

import (
	"net/netip"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"transithub/backend/internal/modules/upstream"
)

func mainText(out mainObject, value any, keys string) {
	for _, key := range strings.Fields(keys) {
		if raw, ok := mainGet(value, key).(string); ok {
			if safe := upstream.SafeAIDiagnosticText(raw); safe != "" || raw == "" {
				out[key] = safe
			}
		} else if obj, ok := value.(map[string]any); ok && obj[key] == nil {
			if _, exists := obj[key]; exists {
				out[key] = nil
			}
		}
	}
}

func mainIP(out mainObject, value any, keys string) {
	for _, key := range strings.Fields(keys) {
		if ip := caddyAddr(mainGet(value, key)); ip != "" {
			out[key] = ip
		} else if obj, ok := value.(map[string]any); ok && obj[key] == nil {
			if _, exists := obj[key]; exists {
				out[key] = nil
			}
		}
	}
}

func mainIPList(out mainObject, value any, key string) {
	if input, ok := mainGet(value, key).([]any); ok {
		addresses := make([]string, 0, len(input))
		for _, item := range input {
			if ip := caddyAddr(item); ip != "" {
				addresses = append(addresses, ip)
			} else if prefix, err := netip.ParsePrefix(caddyString(item)); err == nil {
				addresses = append(addresses, prefix.String())
			}
		}
		out[key] = addresses
	}
}

// A session correlation identifier is a dedicated business field, not an
// authentication session. Match the source's length bound and reject URLs,
// headers, control characters and recognizable credential formats.
func mainSessionID(id string) bool {
	return id != "" && utf8.ValidString(id) && utf8.RuneCountInString(id) <= 255 && strings.TrimSpace(id) == id && !strings.ContainsFunc(id, unicode.IsControl) && !strings.ContainsAny(id, "?&#=<>\"'\\") && !strings.Contains(id, "://") && !upstream.LooksLikeAICredential(id)
}

var mainCorrelationPart = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
var mainStructuredName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// Only call on known DTO objects, never a free map such as extra, headers or
// credentials. Values of unclassified fields are not accessed by this check.
func mainUnclassified(out mainObject, value any, classified string) {
	obj, ok := value.(map[string]any)
	if !ok {
		return
	}
	var unknown []string
	for key := range obj {
		if !mainHas(classified, key) && mainStructuredName.MatchString(key) && !upstream.LooksLikeAICredential(key) {
			unknown = append(unknown, key)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		out["unclassified_fields"] = unknown
	}
}

// For established DTO projections, returned field names are already known.
// Explicitly excluded/transformed source fields complete their classification.
func mainDTOUnknown(out mainObject, value any, excluded string) {
	var known strings.Builder
	known.WriteString(excluded)
	for key := range out {
		known.WriteByte(' ')
		known.WriteString(key)
	}
	mainUnclassified(out, value, known.String())
}

const observationNumbers = "input_items input_images inline_images inline_image_bytes max_inline_image_bytes ws_turn body_bytes upload_ms inbound_encoded_bytes inbound_decoded_bytes upstream_body_bytes attempted_body_bytes send_attempts upstream_encoded_bytes upstream_decoded_bytes replay_input_items upstream_retries account_switches read_limit bytes_read ws_close_code declared_bytes"
const observationStrings = "received_at gateway_request_id client_transport inbound_encoding upstream_transport upstream_encoding bridge_reason failure_stage failure_kind"
const observationBools = "has_previous_response has_compaction_item history_replay"
const memoryNumbers = "requested_bytes total_used total_limit ws_used ws_limit connection_used connection_limit user_used user_limit"
const memoryBools = "total_exceeded ws_exceeded connection_exceeded user_exceeded"

func mainRequestObservation(value any) mainObject {
	out := mainFields(value, observationNumbers, observationStrings, observationBools)
	mainNested(out, value, "memory_budget", func(v any) mainObject {
		row := mainFields(v, memoryNumbers, "", memoryBools)
		mainUnclassified(row, v, memoryNumbers+" "+memoryBools)
		return row
	})
	mainUnclassified(out, value, observationNumbers+" "+observationStrings+" "+observationBools+" memory_budget")
	return out
}

func mainAsyncTask(value any) mainObject {
	const numbers = "upstream_observed_at_ms evidence_rank success_count fail_count total_count"
	const texts = "task_id kind fact stage result_state reason_code dispatch upstream_task_id upstream_request_id observed_request_id"
	out := mainFields(value, numbers, texts, "")
	mainUnclassified(out, value, numbers+" "+texts+" dedupe_key")
	return out
}

func mainUpstreamAttempt(value any) mainObject {
	row := mainFields(value, "at_unix_ms account_id proxy_id dropped_earlier_attempts upstream_status_code", "platform account_name proxy_name upstream_request_id stage scope reason", "passthrough")
	mainText(row, value, "message detail")
	if kind, ok := mainGet(value, "kind").(string); ok && mainHas("budget_constraint_error credential_failover failover failover_on_400 first_output_timeout http_error invalid_response prompt_too_long request_error response_error retry retry_exhausted retry_exhausted_failover signature_error signature_retry signature_retry_request_error signature_retry_thinking signature_retry_tools_request_error stream_error stream_failed stream_failed_after_output ws_error", kind) {
		row["kind"] = kind
	}
	if address := mainSafeURL(mainGet(value, "upstream_url")); address != "" {
		row["upstream_url"] = address
	}
	// Stream labels can contain provider text. Project only counters and flags.
	mainNested(row, value, "stream_output", func(v any) mainObject {
		output := mainFields(v, "data_index sequence_number", "", "queue_heartbeat keepalive")
		mainNested(output, v, "written", mainTypedFields("", "", "text reasoning tool other unknown", "", ""))
		mainDTOUnknown(output, v, "first_event subtype reason write written data_index sequence_number queue_heartbeat keepalive")
		return output
	})
	mainDTOUnknown(row, value, "upstream_url upstream_response_body reported_headers message detail stream_output")
	return row
}

func mainSystemLog(value any) mainObject {
	out := mainFields(value, mainEventIDs, "created_at host level component request_id client_request_id platform model", "")
	mainText(out, value, "message")
	mainNested(out, value, "extra", func(v any) mainObject {
		// These are named fields emitted by the source's structured gateway
		// and request body failure logs. Never traverse other extra keys.
		row := mainFields(v, "status status_code content_length bytes_read read_ms duration_ms auth_latency_ms routing_latency_ms upstream_latency_ms response_latency_ms time_to_first_token_ms body_bytes inbound_encoded_bytes inbound_decoded_bytes upstream_body_bytes attempted_body_bytes send_attempts upstream_retries account_switches ws_turn ws_close_code read_limit declared_bytes input_items input_images inline_images inline_image_bytes max_inline_image_bytes requested_bytes total_used total_limit ws_used ws_limit connection_used connection_limit user_used user_limit account_id group_id user_id api_key_id proxy_id", "error_kind protocol content_encoding failure_stage failure_kind client_transport upstream_transport inbound_encoding upstream_encoding gateway_request_id upstream_request_id bridge_reason", "chunked stream history_replay has_previous_response has_compaction_item total_exceeded ws_exceeded connection_exceeded user_exceeded")
		mainIP(row, v, "client_ip ip_address remote_ip")
		return row
	})
	mainUnclassified(out, value, mainEventIDs+" created_at host level component request_id client_request_id platform model message extra")
	return out
}
