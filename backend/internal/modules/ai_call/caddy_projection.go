package ai_call

import (
	"encoding/json"
	"math"
	"mime"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"transithub/backend/internal/modules/upstream"
)

type caddyRecord struct {
	Time     time.Time
	Position string
	Data     map[string]any
	// These IDs come from the source's safe structured IDs or the
	// service-generated response header. Incoming headers remain diagnostic.
	RequestID       string
	ClientRequestID string
	// X-Request-ID may be forwarded from an upstream. It remains searchable
	// as a recorded header, but cannot establish an exact main-site join.
	ResponseRequestID bool
}

func caddyString(value any) string {
	text, _ := value.(string)
	return text
}

func caddyFloat(value any) (float64, bool) {
	var n float64
	switch v := value.(type) {
	case float64:
		n = v
	case json.Number:
		n, _ = v.Float64()
	case int:
		n = float64(v)
	case int64:
		n = float64(v)
	default:
		return 0, false
	}
	return n, !math.IsNaN(n) && !math.IsInf(n, 0)
}

func caddyTime(value any) (time.Time, bool) {
	n, ok := caddyFloat(value)
	if !ok || n <= 0 || n >= 253402300800 {
		return time.Time{}, false
	}
	sec, frac := math.Modf(n)
	return time.Unix(int64(sec), int64(math.Round(frac*1e9))).UTC(), true
}

func caddyAddr(value any) string {
	addr, err := netip.ParseAddr(caddyString(value))
	if err != nil || addr.Zone() != "" {
		return ""
	}
	return addr.Unmap().String()
}

func caddyHost(value any) string {
	host := caddyString(value)
	if h, port, err := net.SplitHostPort(host); err == nil {
		if n, err := strconv.Atoi(port); err == nil && n > 0 && n <= 65535 {
			host = h
		}
	}
	if !validCaddyHost(host) {
		return ""
	}
	return strings.ToLower(host)
}

func caddyID(value any) string {
	id := caddyString(value)
	if upstream.SafeAIBillingRequestID(id) {
		return id
	}
	return ""
}

// Return only known route components. Unknown suffixes may contain dynamic
// secrets; no decoding or hashing of those segments is needed.
func caddyPath(raw string) (path string, complete bool) {
	if raw == "/" {
		return "/", true
	}
	if !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") {
		return "", false
	}
	known := mainObject{}
	mainEndpoint(known, map[string]any{"path": raw}, "path")
	if p, ok := known["path"].(string); ok {
		return p, true
	}
	parts := strings.Split(strings.TrimPrefix(raw, "/"), "/")
	// These fixed gateway and authenticated portal routes are exposed by
	// Sub2API. A safe numeric ID is kept only at a known business-ID position.
	const fixed = "/v1 /v1/models /v1/usage /v1/sub2api/billing /v1/messages/count_tokens /v1/images/generations/async /v1/images/edits/async /v1/images/batches /v1/images/batches/models /v1/live /v1/realtime /v1/media/uploads /v1/tts /v1/stt /v1/custom-voices /v1/web_search /v1/x_search /v1beta /api /api/v1 /api/v1/user /api/v1/user/profile /api/v1/user/api-keys /api/v1/user/video-tasks /api/v1/user/video-models /api/v1/usage /api/v1/keys /api/v1/admin /api/v1/admin/users /api/v1/admin/accounts /api/v1/admin/groups /api/v1/admin/usage /api/v1/admin/ops /api/v1/admin/ops/errors /api/v1/admin/ops/error-records /api/v1/admin/ops/requests /api/v1/admin/ops/system-logs /api/v1/auth /api/v1/auth/login /api/v1/auth/register /api/v1/auth/refresh /backend-api/codex /backend-api/codex/responses /backend-api/codex/models /antigravity/v1 /antigravity/v1/messages /antigravity/v1/messages/count_tokens /antigravity/v1/models /antigravity/v1/usage /antigravity/v1beta/models"
	for i, segment := range parts {
		candidate := path + "/" + segment
		known = mainObject{}
		mainEndpoint(known, map[string]any{"path": candidate}, "path")
		if mainHas(fixed, candidate) || known["path"] != nil ||
			// Intermediate prefixes of fixed routes are independently safe.
			mainHas("/v1/chat /v1/audio /v1/alpha /v1/images /v1/videos /v1/sub2api /v1/media /api/v3 /api/v3/contents /api/v3/contents/generations /backend-api /antigravity /antigravity/v1beta", candidate) {
			path = candidate
			continue
		}
		if mainHas("/api/v1/admin/users /api/v1/admin/accounts /api/v1/admin/groups /api/v1/admin/ops/errors /api/v1/user/api-keys /api/v1/keys /v1/images/batches", path) && mainNumericKey(segment) {
			path = candidate
			continue
		}
		if mainHas("/v1/images/tasks", path) && caddyImageTaskPattern.MatchString(segment) ||
			mainHas("/v1/videos /v1/videos/generations /v1/videos/edits /v1/videos/extensions /api/v1/user/video-tasks", path) && caddyVideoTaskPattern.MatchString(segment) {
			path = candidate
			// Task and content IDs are known business route values. Stop at
			// any unrelated suffix rather than exposing an unknown segment.
			remaining := parts[i+1:]
			if len(remaining) == 0 {
				return path, true
			}
			if remaining[0] == "content" {
				path += "/content"
				if len(remaining) == 1 {
					return path, true
				}
				if caddyImageTaskPattern.MatchString(segment) && len(remaining) == 2 {
					// The image local-result route uses a numeric index.
					index, err := strconv.Atoi(remaining[1])
					if err == nil && index >= 0 && strconv.Itoa(index) == remaining[1] {
						return path + "/" + remaining[1], true
					}
				}
			}
			return path, false
		}
		if i == len(parts)-1 && mainHas("/v1beta/models /antigravity/v1beta/models", path) {
			// Gemini's model action is an established non-credential route value.
			model, action, hasAction := strings.Cut(segment, ":")
			if caddyModel(model) && (!hasAction || mainHas("generateContent streamGenerateContent countTokens embedContent batchEmbedContents", action)) {
				return candidate, true
			}
		}
		return path, false
	}
	return path, true
}

var caddyImageTaskPattern = regexp.MustCompile(`^imgtask_[a-f0-9]{32}$`)
var caddyVideoTaskPattern = regexp.MustCompile(`^video_[a-f0-9]{32}$`)

var caddyModelPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,255}$`)

func caddyModel(value string) bool {
	return caddyModelPattern.MatchString(value) && validReadText(value, 256)
}

func caddyQueryValue(name, value string) bool {
	if !validReadText(value, 512) || upstream.LooksLikeAICredential(value) {
		return false
	}
	switch name {
	case "page", "page_size", "limit", "offset", "duration", "duration_ms", "user_id", "group_id", "account_id", "api_key_id", "status", "min_duration_ms", "max_duration_ms":
		n, err := strconv.ParseFloat(value, 64)
		return err == nil && !math.IsNaN(n) && !math.IsInf(n, 0) && n >= 0
	case "stream", "exact_total", "include_stats", "include_performance", "resolved", "risk_only":
		return mainHas("true false 0 1", value)
	case "model":
		return caddyModel(value)
	case "start_time", "end_time":
		_, err := time.Parse(time.RFC3339Nano, value)
		return err == nil
	case "start_date", "end_date":
		_, err := time.Parse("2006-01-02", value)
		return err == nil
	case "alt":
		return mainHas("sse json media proto", value)
	case "format":
		return mainHas("json text csv sse png jpeg webp mp3 wav opus flac pcm", value)
	case "view", "display", "scope", "finance", "sort_order", "sort_by", "period", "model_source", "endpoint_type", "kind", "platform":
		return requestIDPattern.MatchString(value)
	}
	return false
}

func projectCaddyURI(raw string) map[string]any {
	out := map[string]any{}
	path, query, _ := strings.Cut(raw, "?")
	// Referer and Location can contain an absolute URL. Delimit its path
	// without copying its authority or any embedded userinfo.
	if strings.HasPrefix(path, "https://") || strings.HasPrefix(path, "http://") {
		_, rest, _ := strings.Cut(path, "://")
		if index := strings.IndexByte(rest, '/'); index >= 0 {
			path = rest[index:]
		} else {
			path = "/"
		}
	}
	path, _, _ = strings.Cut(path, "#")
	safe, complete := caddyPath(path)
	if safe != "" {
		out["path"] = safe
	}
	if !complete {
		out["path_incomplete"] = true
	}
	params := map[string][]string{}
	modelVersion := path == "/models" || complete && mainHas("/v1/models /backend-api/codex/models", safe)
	// Never decode the value of an unapproved parameter.
	for _, pair := range strings.Split(query, "&") {
		rawName, rawValue, ok := strings.Cut(pair, "=")
		if !ok {
			continue
		}
		name, err := url.QueryUnescape(rawName)
		if err == nil && modelVersion && name == "client_version" {
			if version, err := url.QueryUnescape(rawValue); err == nil && upstream.AIClientVersion(version) {
				params[name] = append(params[name], version)
			}
			continue
		}
		if err != nil || !mainHas("alt stream model page page_size limit offset format view duration duration_ms user_id group_id account_id api_key_id status min_duration_ms max_duration_ms exact_total include_stats include_performance resolved risk_only start_time end_time start_date end_date display scope finance sort_order sort_by period model_source endpoint_type kind platform", name) {
			continue
		}
		rawValue, _, _ = strings.Cut(rawValue, "#")
		value, err := url.QueryUnescape(rawValue)
		if err == nil && caddyQueryValue(name, value) {
			params[name] = append(params[name], value)
		}
	}
	if len(params["client_version"]) > 1 {
		delete(params, "client_version")
		out["client_version_state"] = "multiple"
	}
	if len(params) > 0 {
		out["query"] = params
	}
	return out
}

func projectCaddyHeaders(raw any, grant caddyGrant) map[string]any {
	headers, _ := raw.(map[string]any)
	out := map[string]any{}
	for name, values := range headers {
		name = strings.ToLower(name)
		if !mainHas("host content-type accept accept-encoding content-encoding transfer-encoding content-length cache-control range content-range retry-after server user-agent x-request-id x-client-request-id forwarded x-forwarded-for referer location", name) {
			continue
		}
		list, ok := values.([]any)
		if !ok {
			if _, ok := values.(string); !ok {
				continue
			}
			list = []any{values}
		}
		safe := []any{}
		for _, entry := range list {
			value, ok := entry.(string)
			if !ok || !plainReadText(value, 2048) {
				continue
			}
			switch name {
			case "host":
				host := caddyHost(value)
				if grant.allows(host) {
					safe = append(safe, host)
				}
			case "x-request-id", "x-client-request-id":
				if id := caddyID(value); id != "" {
					safe = append(safe, id)
				}
			case "content-length":
				if n, err := strconv.ParseInt(value, 10, 64); err == nil && n >= 0 {
					safe = append(safe, n)
				}
			case "retry-after":
				if n, err := strconv.ParseInt(value, 10, 64); err == nil && n >= 0 {
					safe = append(safe, n)
				} else if t, err := time.Parse(time.RFC1123, value); err == nil {
					safe = append(safe, t.UTC())
				}
			case "referer", "location":
				safe = append(safe, projectCaddyURI(value))
			case "x-forwarded-for":
				for _, addr := range strings.Split(value, ",") {
					if ip := caddyAddr(strings.TrimSpace(addr)); ip != "" {
						safe = append(safe, ip)
					}
				}
			case "forwarded":
				// Preserve the network information within the standard for= parameter.
				for _, item := range strings.Split(value, ",") {
					for _, parameter := range strings.Split(item, ";") {
						key, val, _ := strings.Cut(strings.TrimSpace(parameter), "=")
						if !strings.EqualFold(key, "for") {
							continue
						}
						val = strings.Trim(val, "\"")
						if host, _, err := net.SplitHostPort(val); err == nil {
							val = host
						}
						if ip := caddyAddr(strings.Trim(val, "[]")); ip != "" {
							safe = append(safe, ip)
						}
					}
				}
			case "content-type", "accept":
				for _, item := range strings.Split(value, ",") {
					media, _, err := mime.ParseMediaType(strings.TrimSpace(item))
					if err == nil && caddyMediaType.MatchString(media) && validReadText(media, 128) {
						safe = append(safe, media)
					}
				}
			case "accept-encoding", "content-encoding", "transfer-encoding":
				for _, item := range strings.Split(value, ",") {
					token, _, _ := strings.Cut(strings.TrimSpace(item), ";")
					if mainHas("gzip deflate br zstd identity compress chunked trailers *", token) {
						safe = append(safe, token)
					}
				}
			case "range", "content-range":
				if caddyByteRange.MatchString(value) {
					safe = append(safe, value)
				}
			case "cache-control":
				for _, item := range strings.Split(value, ",") {
					key, val, hasValue := strings.Cut(strings.TrimSpace(item), "=")
					if !hasValue && mainHas("no-cache no-store private public must-revalidate proxy-revalidate immutable no-transform", key) {
						safe = append(safe, key)
					} else if hasValue && mainHas("max-age s-maxage min-fresh max-stale stale-while-revalidate stale-if-error", key) {
						if n, err := strconv.ParseInt(val, 10, 64); err == nil && n >= 0 {
							safe = append(safe, key+"="+strconv.FormatInt(n, 10))
						}
					}
				}
			case "user-agent":
				if description := upstream.SafeAIUserAgent(value); description != "" {
					safe = append(safe, description)
				}
			case "server":
				if description := upstream.SafeAIDiagnosticText(value); description != "" {
					safe = append(safe, description)
				}
			}
		}
		if len(safe) > 0 {
			out[name] = safe
		}
	}
	return out
}

var caddyMediaType = regexp.MustCompile(`^[a-z0-9*.+-]+/[a-z0-9*.+-]+$`)
var caddyByteRange = regexp.MustCompile(`^bytes[= ](?:[0-9]{1,19}-[0-9]{0,19}|-[0-9]{1,19}|\*)(?:,(?:[0-9]{1,19}-[0-9]{0,19}|-[0-9]{1,19}))*(?:/(?:[0-9]{1,19}|\*))?$`)

func caddyHeaderID(headers map[string]any, key string) string {
	values, _ := headers[key].([]any)
	if len(values) == 1 {
		return caddyID(values[0])
	}
	return ""
}

func projectCaddyRequest(out map[string]any, raw any, grant caddyGrant) {
	if host := caddyHost(mainGet(raw, "host")); grant.allows(host) {
		out["host"] = host
	}
	if method := caddyString(mainGet(raw, "method")); mainHas("GET HEAD POST PUT PATCH DELETE CONNECT OPTIONS TRACE", method) {
		out["method"] = method
	}
	if proto := caddyString(mainGet(raw, "proto")); mainHas("HTTP/1.0 HTTP/1.1 HTTP/2.0 HTTP/3.0 HTTP/2 HTTP/3", proto) {
		out["protocol"] = proto
	}
	for _, key := range []string{"remote_ip", "client_ip"} {
		if addr := caddyAddr(mainGet(raw, key)); addr != "" {
			out[key] = addr
		}
	}
	for _, key := range []string{"remote_port", "client_port"} {
		port := caddyString(mainGet(raw, key))
		if port == "" {
			if n, ok := mainInteger(mainGet(raw, key)); ok {
				port = n.String()
			}
		}
		if n, err := strconv.Atoi(port); err == nil && n > 0 && n <= 65535 {
			out[key] = n
		}
	}
	for key, value := range projectCaddyURI(caddyString(mainGet(raw, "uri"))) {
		out[key] = value
	}
	caddyClientSignals(out, mainGet(raw, "headers"))
	if headers := projectCaddyHeaders(mainGet(raw, "headers"), grant); len(headers) > 0 {
		out["headers"] = headers
	}
	tls := mainFields(mainGet(raw, "tls"), "version cipher_suite", "", "resumed")
	if proto := caddyString(mainGet(mainGet(raw, "tls"), "proto")); mainHas("h2 h3 http/1.1", proto) {
		tls["proto"] = proto
	}
	if name := caddyHost(mainGet(mainGet(raw, "tls"), "server_name")); grant.allows(name) {
		tls["server_name"] = name
	}
	if len(tls) > 0 {
		out["tls"] = tls
	}
}

func projectAccess(source caddySource, grant caddyGrant, raw map[string]any) (caddyRecord, bool) {
	request := raw["request"]
	host := caddyHost(mainGet(request, "host"))
	if !grant.allows(host) {
		return caddyRecord{}, false
	}
	stamp, ok := caddyTime(raw["ts"])
	if !ok {
		return caddyRecord{}, false
	}
	out := map[string]any{"source_id": source.ID, "source_name": source.Name, "ts": stamp}
	projectCaddyRequest(out, request, grant)
	for _, key := range []string{"status", "size", "bytes_read"} {
		if n, ok := mainInteger(raw[key]); ok && n.Sign() >= 0 && n.IsInt64() {
			out[key] = n.Int64()
		}
	}
	if _, ok := out["bytes_read"]; !ok {
		if _, present := raw["bytes_read"]; present {
			out["bytes_read_state"] = "invalid"
		} else {
			out["bytes_read_state"] = "not_recorded"
		}
	}
	if d, ok := caddyFloat(raw["duration"]); ok && d >= 0 && d < float64(math.MaxInt64)/1e9 {
		out["duration_ms"] = d * 1000
		out["estimated_start_time"] = stamp.Add(-time.Duration(d * 1e9))
	}
	if out["status"] == int64(0) {
		out["status_note"] = "日志未记录正常 HTTP 响应状态"
	}
	headers := projectCaddyHeaders(raw["resp_headers"], grant)
	if len(headers) > 0 {
		out["resp_headers"] = headers
	}
	record := caddyRecord{Time: stamp, Data: out, RequestID: caddyID(raw["request_id"]), ClientRequestID: caddyID(raw["client_request_id"])}
	if record.RequestID == "" {
		record.RequestID = caddyHeaderID(headers, "x-request-id")
		record.ResponseRequestID = record.RequestID != ""
	}
	if record.ClientRequestID == "" {
		record.ClientRequestID = caddyHeaderID(headers, "x-client-request-id")
	}
	if record.RequestID != "" {
		out["request_id"] = record.RequestID
		if record.ResponseRequestID {
			out["request_id_source"] = "response_header"
		}
	}
	if record.ClientRequestID != "" {
		out["client_request_id"] = record.ClientRequestID
		out["client_request_id_source"] = "log_field"
		if caddyID(raw["client_request_id"]) == "" {
			out["client_request_id_source"] = "response_header"
		}
	}
	caddyMissingFields(out, "request_id", "client_request_id", "headers", "resp_headers", "client_ip", "remote_ip", "remote_port", "tls", "duration_ms", "size", "bytes_read", "status")
	return record, true
}

func caddyMissingFields(out map[string]any, keys ...string) {
	var missing []string
	for _, key := range keys {
		if _, ok := out[key]; !ok {
			missing = append(missing, key)
		}
	}
	if len(missing) > 0 {
		out["missing_fields"] = missing
	}
}

func caddyErrorReasons(raw string) []string {
	lower := strings.ToLower(raw)
	var reasons []string
	for _, reason := range []string{"connection refused", "connection reset by peer", "connection reset", "context canceled", "context deadline exceeded", "i/o timeout", "tls handshake timeout", "tls handshake", "unexpected eof", "eof", "broken pipe", "no route to host", "network is unreachable", "no such host", "certificate has expired", "certificate signed by unknown authority", "client disconnected"} {
		if strings.Contains(lower, reason) {
			// Prefer the more specific reason when both are present.
			exists := false
			for _, previous := range reasons {
				if strings.Contains(previous, reason) {
					exists = true
					break
				}
			}
			if !exists {
				reasons = append(reasons, reason)
			}
		}
	}
	return reasons
}

var caddyDialPattern = regexp.MustCompile(`(?i)\b(dial|read|write) (tcp|udp)(?:[46])? ([0-9a-f:.\[\]]+:[0-9]+)`)

func projectRuntime(source caddySource, grant caddyGrant, raw map[string]any) (caddyRecord, bool) {
	if !grant.Runtime {
		return caddyRecord{}, false
	}
	micros, err := strconv.ParseInt(caddyString(raw["__REALTIME_TIMESTAMP"]), 10, 64)
	if err != nil || micros <= 0 {
		return caddyRecord{}, false
	}
	stamp := time.UnixMicro(micros).UTC()
	out := map[string]any{"source_id": source.ID, "source_name": source.Name, "ts": stamp}
	message := caddyString(raw["MESSAGE"])
	event, _ := caddyDecode([]byte(message))
	if event == nil {
		event = map[string]any{}
	}
	host := caddyHost(mainGet(event["request"], "host"))
	if host == "" {
		host = caddyHost(event["host"])
	}
	if host != "" && !grant.allows(host) {
		return caddyRecord{}, false
	}
	if host != "" {
		out["host"] = host
	}
	if level := caddyString(event["level"]); mainHas("debug info warn warning error fatal panic", level) {
		out["level"] = level
	} else {
		if priority := caddyString(raw["PRIORITY"]); mainHas("0 1 2 3 4 5 6 7", priority) {
			out["level"] = map[string]string{"0": "emergency", "1": "alert", "2": "critical", "3": "error", "4": "warn", "5": "notice", "6": "info", "7": "debug"}[priority]
		}
	}
	logger := caddyString(event["logger"])
	if logger == "" {
		logger = caddyString(event["component"])
	}
	if mainHas("http http.log http.log.error http.log.access http.handlers.reverse_proxy http.handlers.file_server tls tls.handshake tls.obtain tls.renew tls.cache tls.cache.maintenance admin admin.api caddy caddyfile autosave", logger) {
		out["component"] = logger
	}
	if event["request"] != nil {
		projectCaddyRequest(out, event["request"], grant)
	}
	for _, key := range []string{"status", "error_code", "size", "bytes_read"} {
		if n, ok := mainInteger(event[key]); ok && n.Sign() >= 0 && n.IsInt64() {
			out[key] = n.Int64()
		}
	}
	if d, ok := caddyFloat(event["duration"]); ok && d >= 0 {
		out["duration_ms"] = d * 1000
	}
	// For unstructured messages record known error reasons, never raw free text.
	if len(event) == 0 {
		event["msg"] = message
	}
	var reasons []string
	for _, key := range []string{"msg", "error", "err", "error_reason"} {
		value := caddyString(event[key])
		for _, reason := range caddyErrorReasons(value) {
			if !slices.Contains(reasons, reason) {
				reasons = append(reasons, reason)
			}
		}
		if match := caddyDialPattern.FindStringSubmatch(value); len(match) == 4 {
			host, port, err := net.SplitHostPort(match[3])
			if ip := caddyAddr(host); err == nil && ip != "" {
				if n, e := strconv.Atoi(port); e == nil && n > 0 && n <= 65535 {
					out["network_operation"] = strings.ToLower(match[1] + " " + match[2])
					out["upstream_address"] = net.JoinHostPort(ip, port)
				}
			}
		}
	}
	if len(reasons) > 0 {
		out["error_reasons"] = reasons
	} else if message != "" {
		out["message_missing"] = "运行日志原文没有可确认安全的错误原因"
	}
	record := caddyRecord{Time: stamp, Data: out, RequestID: caddyID(event["request_id"]), ClientRequestID: caddyID(event["client_request_id"])}
	if record.RequestID != "" {
		out["request_id"] = record.RequestID
	}
	if record.ClientRequestID != "" {
		out["client_request_id"] = record.ClientRequestID
		out["client_request_id_source"] = "log_field"

	}
	return record, true
}
