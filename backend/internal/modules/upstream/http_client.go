package upstream

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

// BrowserUserAgent 是所有上游 HTTP 请求统一使用的浏览器 User-Agent。
const BrowserUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/136.0.0.0 Safari/537.36"

type HTTPClient struct {
	client *http.Client
}

type requestOptions struct {
	Method      string
	Body        any
	Cookie      string
	UserID      string
	AccessToken string
	TokenType   string
	AdminAPIKey string
	// C5 retains only a validated ID from a complete failed JSON receipt.
	// Other request paths preserve their response shape and error contract.
	PreserveImportMutationID bool
	// ImportDiagnostics opts only this import request into ephemeral safe hints.
	ImportDiagnostics bool
	// PreserveJSONNumbers retains numeric spelling for callers that validate an enum.
	PreserveJSONNumbers bool
	// NoRedirect keeps requests tied to their original endpoint.
	NoRedirect bool
	// Use a fresh HTTP/1 connection to avoid replay after a request was written.
	freshHTTP1Connection bool
	// Scoped to the new account metadata contract; old callers retain their wire format.
	standardAccountContract bool
	// Optional synchronous observation of the existing response bytes. A failed
	// observation cannot alter the legacy parser or request result.
	projectJSON     func([]byte)
	errorRedactions []string
}

type jsonResponse struct {
	Payload           any
	Header            http.Header
	ReceivedAt        time.Time
	StatusCode        int
	SafeImportMessage string
	Direct            bool
}

func NewHTTPClient(client *http.Client) *HTTPClient {
	return &HTTPClient{client: client}
}

func (c *HTTPClient) requestJSON(reqURL string, options requestOptions) (jsonResponse, error) {
	return c.requestJSONWithContext(context.Background(), reqURL, options)
}

// requestJSONWithTimeout 为少量对延迟敏感的只读请求设置更短的调用时限，
// 不改变共享 HTTP client 的全局超时配置。
func (c *HTTPClient) requestJSONWithTimeout(reqURL string, options requestOptions, timeout time.Duration) (jsonResponse, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return c.requestJSONWithContext(ctx, reqURL, options)
}

func (c *HTTPClient) requestJSONWithContext(ctx context.Context, reqURL string, options requestOptions) (jsonResponse, error) {
	return c.requestJSONWithContextLimit(ctx, reqURL, options, 0)
}

func freshHTTP1Transport(existing http.RoundTripper) http.RoundTripper {
	if existing == nil {
		existing = http.DefaultTransport
	}
	base, ok := existing.(*http.Transport)
	if !ok {
		return existing
	}
	transport := base.Clone()
	transport.DisableKeepAlives = true
	transport.Protocols = new(http.Protocols)
	transport.Protocols.SetHTTP1(true)
	transport.TLSNextProto = nil
	if transport.TLSClientConfig != nil {
		transport.TLSClientConfig.NextProtos = []string{"http/1.1"}
	}
	return transport
}

// requestJSONWithContextLimit keeps one bounded read isolated to callers that
// fetch potentially large paginated payloads. A zero limit preserves the
// existing response handling used by the rest of the upstream client.
func (c *HTTPClient) requestJSONWithContextLimit(ctx context.Context, reqURL string, options requestOptions, maxResponseBytes int64) (jsonResponse, error) {
	method := options.Method
	if method == "" {
		method = http.MethodGet
	}

	body, err := encodeBody(options.Body)
	if err != nil {
		return jsonResponse{}, err
	}

	req, err := http.NewRequestWithContext(ctx, method, reqURL, body)
	if err != nil {
		return jsonResponse{}, &RequestError{MessageKey: ErrorInvalidURL, MutationOutcome: MutationNotSent}
	}
	req.Header.Set("Accept", "application/json")
	if options.standardAccountContract {
		req.Header.Set("X-Admin-Account-Contract", "standard")
	}
	if options.Body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if options.AccessToken != "" {
		tokenType := options.TokenType
		if tokenType == "" {
			tokenType = "Bearer"
		}
		req.Header.Set("Authorization", tokenType+" "+options.AccessToken)
	}
	if options.AdminAPIKey != "" {
		req.Header.Set("x-api-key", options.AdminAPIKey)
	}

	req.Header.Set("User-Agent", BrowserUserAgent)
	if options.Cookie != "" {
		req.Header.Set("Cookie", options.Cookie)
	}

	if options.UserID != "" {
		req.Header.Set("New-Api-User", options.UserID)
	}

	if scope, ok := ctx.Value(aiReadContextKey{}).(aiReadScope); ok {
		return c.restrictedRead(ctx, req, scope)
	}
	options = optionsWithURLSecrets(options, reqURL)

	if err := ctx.Err(); err != nil {
		if method == http.MethodGet || method == http.MethodHead {
			return jsonResponse{}, err
		}
		return jsonResponse{}, &RequestError{MessageKey: ErrorNetwork, MutationOutcome: MutationNotSent, Cause: err}
	}
	var traceMu sync.Mutex
	wroteRequest, dialFailed := false, false
	trace := &httptrace.ClientTrace{
		WroteRequest: func(httptrace.WroteRequestInfo) { traceMu.Lock(); wroteRequest = true; traceMu.Unlock() },
		ConnectDone: func(_, _ string, err error) {
			if err != nil {
				traceMu.Lock()
				dialFailed = true
				traceMu.Unlock()
			}
		},
		DNSDone: func(info httptrace.DNSDoneInfo) {
			if info.Err != nil {
				traceMu.Lock()
				dialFailed = true
				traceMu.Unlock()
			}
		},
	}
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), trace))
	client := c.client
	directImport := options.NoRedirect && options.ImportDiagnostics
	noRedirect := options.NoRedirect || (options.standardAccountContract && method == http.MethodPut)
	if noRedirect || options.freshHTTP1Connection {
		local := *client
		if noRedirect {
			local.CheckRedirect = func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			}
		}
		if options.freshHTTP1Connection {
			local.Transport = freshHTTP1Transport(local.Transport)
		}
		client = &local
	}
	response, err := client.Do(req)
	receivedAt := time.Now().UTC()
	if err != nil {
		traceMu.Lock()
		outcome := MutationUncertain
		var opErr *net.OpError
		var dnsErr *net.DNSError
		if !wroteRequest && dialFailed && ((errors.As(err, &opErr) && opErr.Op == "dial") || errors.As(err, &dnsErr)) {
			outcome = MutationNotSent
		}
		traceMu.Unlock()
		var netErr net.Error
		requestErr := &RequestError{MessageKey: ErrorNetwork, MutationOutcome: outcome}
		requestErr.Timeout = errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout())
		requestErr.Reason = ErrorNetworkUnreachable
		var certificateErr *tls.CertificateVerificationError
		var unknownAuthority x509.UnknownAuthorityError
		var hostnameErr x509.HostnameError
		var tlsFailure bool
		if directImport {
			// Only the final error can identify the failing connection. Neither a
			// discarded dial nor response text provides that evidence.
			var alert tls.AlertError
			var recordHeader tls.RecordHeaderError
			tlsFailure = errors.As(err, &alert) || errors.As(err, &recordHeader)
			for cause := err; cause != nil && !tlsFailure; cause = errors.Unwrap(cause) {
				if operation, ok := cause.(*net.OpError); ok && (operation.Op == "local error" || operation.Op == "remote error") {
					tlsFailure = strings.HasPrefix(operation.Err.Error(), "tls:")
				}
			}
		} else {
			tlsFailure = strings.Contains(strings.ToLower(err.Error()), "tls:")
		}
		if requestErr.Timeout {
			requestErr.Reason = ErrorNetworkTimeout
		} else if errors.As(err, &certificateErr) || errors.As(err, &unknownAuthority) || errors.As(err, &hostnameErr) || tlsFailure {
			requestErr.Reason = ErrorTLSFailed
		}
		if ctx.Err() != nil {
			requestErr.Cause = ctx.Err()
		}
		log.Printf("[http-client] 请求失败 method=%s %s category=%s reason=%s outcome=%s timeout=%t", method, safeHTTPDiagnostic(reqURL), requestErr.MessageKey, siteErrorKey(requestErr), outcome, requestErr.Timeout)
		// Read callers retain the shared client's original cancellation contract;
		// write callers require the dispatch evidence even after cancellation.
		if requestErr.Cause != nil && (method == http.MethodGet || method == http.MethodHead) {
			return jsonResponse{}, requestErr.Cause
		}
		return jsonResponse{}, requestErr
	}
	defer response.Body.Close()
	if options.NoRedirect && !directImport && response.StatusCode >= 300 && response.StatusCode < 400 {
		return jsonResponse{}, &RequestError{MessageKey: ErrorRequest, StatusCode: response.StatusCode, UpstreamMessage: "上游接口返回跳转，无法确认返回的是本站账单"}
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		log.Printf("[http-client] 非 2xx 响应 method=%s %s status=%d", method, safeHTTPDiagnostic(reqURL), response.StatusCode)
		key := ErrorRequest
		if response.StatusCode == http.StatusUnauthorized {
			key = ErrorAuth
		}
		requestErr := newRequestErrorWithStatus(key, "", response.StatusCode)
		requestErr.MutationOutcome = MutationUncertain
		result := jsonResponse{Header: response.Header, ReceivedAt: receivedAt, StatusCode: response.StatusCode}
		redirect, omitResponseText := false, false
		if directImport && response.StatusCode >= 300 && response.StatusCode < 400 {
			omitResponseText = !addRedirectRedactions(&options, response.Header.Values("Location"))
			if response.Header.Get("Location") != "" {
				switch response.StatusCode {
				case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
					redirect = true
				}
			}
		}
		switch response.StatusCode {
		case http.StatusForbidden:
			requestErr.Reason = ErrorForbidden
		case http.StatusNotFound:
			requestErr.Reason = ErrorNotFound
		case http.StatusTooManyRequests:
			requestErr.Reason = ErrorRateLimited
		default:
			if response.StatusCode >= 500 {
				requestErr.Reason = ErrorUpstreamServer
			}
		}
		// A bounded, structured allowlist prevents response bodies or metadata
		// containing credentials from reaching callers, audit events, or logs.
		data, readErr := io.ReadAll(io.LimitReader(response.Body, 4097))
		if options.ImportDiagnostics && (len(data) > 4096 || omitResponseText) {
			result.SafeImportMessage = importDiagnosticOverBudget
			requestErr.UpstreamMessage = result.SafeImportMessage
		}
		if readErr == nil && len(data) <= 4096 {
			var record map[string]any
			if json.Unmarshal(data, &record) == nil {
				if options.ImportDiagnostics && !omitResponseText {
					result.SafeImportMessage = safeImportResponseMessage(record, options)
					requestErr.UpstreamMessage = result.SafeImportMessage
				}
				if options.PreserveImportMutationID {
					result.Payload = importMutationIDEvidence(record)
				}
				requestErr.UpstreamCode = ParseUpstreamCode(record)
				if code, ok := record["code"].(float64); ok && code == float64(int(code)) {
					value := int(code)
					requestErr.RemoteCode = &value
				}
				if reason, ok := record["reason"].(string); ok && safeRemoteReason(reason) {
					requestErr.RemoteReason = reason
				}
				if code, ok := record["code"].(string); ok && safeRemoteReason(code) && requestErr.RemoteReason == "" {
					requestErr.RemoteReason = code
				}
				if message, ok := record["message"].(string); ok {
					requestErr.RemoteMessage = safeRemoteMutationMessage(message)
				}
				if message, ok := responseMessage(record); ok && !options.PreserveImportMutationID && !options.ImportDiagnostics && !omitResponseText {
					requestErr.UpstreamMessage = safeRequestMessage(message, options, responseCredentialSecrets(record)...)
				}
			}
		}
		if redirect {
			message := "上游要求跳转，本次没有跟随。请核对这个站点可直接访问的 API 地址；资源结果按当前步骤说明处理。"
			if result.SafeImportMessage != "" {
				message += " " + result.SafeImportMessage
			}
			result.SafeImportMessage, requestErr.UpstreamMessage = message, message
		}
		applyKnownUpstreamCodeReason(requestErr)
		return result, requestErr
	}
	reader := io.Reader(response.Body)
	var counted *importDiagnosticReader
	if options.ImportDiagnostics {
		counted = &importDiagnosticReader{Reader: reader}
		reader = counted
	}
	payload, err := parseJSONWithNumberMode(reader, reqURL, maxResponseBytes, options.PreserveJSONNumbers, options.projectJSON)
	if err != nil {

		var requestErr *RequestError
		if errors.As(err, &requestErr) {
			requestErr.StatusCode = response.StatusCode
			if counted != nil && counted.bytes > 4096 {
				requestErr.UpstreamMessage = importDiagnosticOverBudget
			}
		}
		return jsonResponse{}, err
	}
	safeImportMessage := ""
	if counted != nil {
		if counted.bytes > 4096 {
			safeImportMessage = importDiagnosticOverBudget
		} else if record, ok := payload.(map[string]any); ok {
			safeImportMessage = safeImportResponseMessage(record, options)
		}
	}
	// new-api commonly reports authentication/authorization failures as HTTP 200
	// with {"success": false}. Treat that envelope as an error so Root/Admin
	// writes cannot be mistaken for successful no-op operations.
	if record, ok := payload.(map[string]any); ok {
		if success, exists := record["success"].(bool); exists && !success {
			requestErr := newRequestErrorWithStatus(ErrorRequest, "", response.StatusCode)
			requestErr.UpstreamCode = ParseUpstreamCode(record)
			applyKnownUpstreamCodeReason(requestErr)
			if options.ImportDiagnostics {
				requestErr.UpstreamMessage = safeImportMessage
			} else if message, ok := responseMessage(record); ok && !options.PreserveImportMutationID {
				requestErr.UpstreamMessage = safeRequestMessage(message, options, responseCredentialSecrets(record)...)
			}
			// UpstreamMessage 已经过 safeRequestMessage 脱敏并截断到 120 字，写进日志方便定位主站为什么拒绝。
			// 导入诊断的提示只用于页面上短期展示，不写进共享日志。
			messageSuffix := ""
			if requestErr.UpstreamMessage != "" && !options.ImportDiagnostics && !options.PreserveImportMutationID {
				messageSuffix = " message=" + strconv.Quote(requestErr.UpstreamMessage)
			}
			log.Printf("[http-client] 上游业务拒绝 method=%s %s status=%d category=%s%s", method, safeHTTPDiagnostic(reqURL), response.StatusCode, requestErr.MessageKey, messageSuffix)
			if options.PreserveImportMutationID {
				return jsonResponse{Payload: importMutationIDEvidence(record), StatusCode: response.StatusCode, Header: response.Header, ReceivedAt: receivedAt, SafeImportMessage: safeImportMessage}, requestErr
			}
			return jsonResponse{}, requestErr
		}
	}
	direct := response.Request != nil && response.Request.Response == nil && response.Request.URL.String() == req.URL.String()
	return jsonResponse{Payload: payload, Header: response.Header, ReceivedAt: receivedAt, StatusCode: response.StatusCode, SafeImportMessage: safeImportMessage, Direct: direct}, nil
}

// Bound the work done by error-message redaction before considering response text.
func addRedirectRedactions(options *requestOptions, locations []string) bool {
	if len(locations) > 8 {
		return false
	}
	remaining := 4096
	var unique []string
	for _, location := range locations {
		remaining -= len(location)
		if remaining < 0 {
			return false
		}
		if location = strings.TrimSpace(location); location != "" && !slices.Contains(unique, location) {
			unique = append(unique, location)
		}
	}
	if len(unique) != 0 {
		options.errorRedactions = append(append([]string(nil), options.errorRedactions...), unique...)
	}
	return true
}

func encodeBody(body any) (io.Reader, error) {
	if body == nil {
		return nil, nil
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return nil, newRequestError(ErrorInvalidResponse, "")
	}
	return bytes.NewReader(encoded), nil
}

func parseJSON(reader io.Reader, reqURL string) (any, error) {
	return parseJSONWithLimit(reader, reqURL, 0)
}

func parseJSONWithLimit(reader io.Reader, reqURL string, maxBytes int64) (any, error) {
	return parseJSONWithNumberMode(reader, reqURL, maxBytes, false)
}

func parseJSONWithNumberMode(reader io.Reader, reqURL string, maxBytes int64, preserveNumbers bool, projection ...func([]byte)) (any, error) {
	if maxBytes > 0 {
		reader = io.LimitReader(reader, maxBytes+1)
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		log.Printf("[http-client] 读取响应体失败 %s category=%s", safeHTTPDiagnostic(reqURL), ErrorInvalidResponse)
		return nil, newRequestError(ErrorInvalidResponse, "")
	}
	if maxBytes > 0 && int64(len(data)) > maxBytes {
		log.Printf("[http-client] 响应体超过限制 %s limit=%d", safeHTTPDiagnostic(reqURL), maxBytes)
		return nil, newRequestError(ErrorInvalidResponse, "")
	}
	if len(projection) > 0 && projection[0] != nil {
		projection[0](data)
	}
	if len(data) == 0 {
		return map[string]any{}, nil
	}
	var payload any
	if err := decodeJSONResponse(data, &payload, preserveNumbers); err != nil {
		log.Printf("[http-client] JSON 解析失败 %s category=%s", safeHTTPDiagnostic(reqURL), ErrorInvalidResponse)
		return nil, newRequestError(ErrorInvalidResponse, "")
	}
	return payload, nil
}

func decodeJSONResponse(data []byte, payload *any, preserveNumbers bool) error {
	if !preserveNumbers {
		return json.Unmarshal(data, payload)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(payload); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return errors.New("expected a single JSON response")
	}
	return nil
}

func safeRemoteReason(value string) bool {
	switch value {
	case "UNAUTHORIZED", "INVALID_ADMIN_KEY", "TOKEN_EXPIRED", "INVALID_TOKEN", "USER_NOT_FOUND", "USER_INACTIVE", "TOKEN_REVOKED", "FORBIDDEN", "ACCOUNT_NOT_FOUND", "INTERNAL_ERROR":
		return true
	}
	return false
}

// Preserve just the handler's safe validation category, never binding details.
func safeRemoteMutationMessage(value string) string {
	if strings.HasPrefix(value, "Invalid request: ") {
		return "Invalid request"
	}
	switch value {
	case "Invalid request", "Invalid account ID", "No updates provided", "account_ids or filters is required":
		return value
	}
	return ""
}

// urlTextSecrets 找出文本里地址形式的写法（https://user:pass@host）带的凭据：密码的原样写法和解码后的写法，
// 以及 Go 据此发出的 Basic 凭据（“用户名:密码”的 base64）。用户名不算凭据值（admin 这样的名字也是普通词）。
func urlTextSecrets(text string) []string {
	start := strings.Index(text, "://")
	if start < 0 {
		return nil
	}
	authority := text[start+3:]
	if end := strings.IndexAny(authority, "/?#"); end >= 0 {
		authority = authority[:end]
	}
	at := strings.LastIndex(authority, "@")
	if at < 0 {
		return nil
	}
	// 只有用户名（https://ops@host）时 Go 发出的也是 Basic base64(“用户名:”)。
	rawUser, rawPassword, _ := strings.Cut(authority[:at], ":")
	secrets := []string{rawPassword, base64.StdEncoding.EncodeToString([]byte(rawUser + ":" + rawPassword))}
	if parsed, err := url.Parse(strings.TrimSpace(text)); err == nil && parsed.User != nil {
		password, _ := parsed.User.Password()
		secrets = append(secrets, password, base64.StdEncoding.EncodeToString([]byte(parsed.User.Username()+":"+password)))
	}
	return secrets
}

// optionsWithURLSecrets 把站点地址里写的密码加进要遮盖的值：Go 会把地址里的用户名和密码当 Basic 凭据发给对端，
// 对端回显时也要遮盖。返回副本，不改调用方的 options；请求之外判断业务失败的调用方（分组清单、分组用量）
// 用同一个函数，才能和共享客户端遮盖得一样。
func optionsWithURLSecrets(options requestOptions, rawURL string) requestOptions {
	extra := urlTextSecrets(rawURL)
	if len(extra) == 0 {
		return options
	}
	options.errorRedactions = append(append([]string{}, options.errorRedactions...), extra...)
	return options
}

// hasVisibleText：去掉零宽字符这类不可见字符、规整空白之后，还剩下可见的文字（脱敏会先做同样的清理，只剩不可见字符的提示清理后是空的）。
func hasVisibleText(message string) bool {
	return strings.TrimSpace(stripInvisible(message)) != ""
}

// responseMessage 取响应里给人看的原因文字：顶层的 message；顶层没有或是空白（包括只有零宽字符）时取 error 对象里的 message
// （{"error":{"message":…}} 这种写法，顶层可能还带着空的 "message":""）。两处都没有可用的文字时，照旧返回顶层的值。
func responseMessage(record map[string]any) (string, bool) {
	top, topOK := record["message"].(string)
	if topOK && hasVisibleText(top) {
		return top, true
	}
	if nested, ok := record["error"].(map[string]any); ok {
		if message, ok := nested["message"].(string); ok {
			return message, true
		}
	}
	return top, topOK
}

func safeRequestMessage(message string, options requestOptions, extraSecrets ...string) string {
	secrets := append([]string{}, options.errorRedactions...)
	secrets = append(secrets, extraSecrets...)
	// Go 写请求头时会去掉值两端的空白，所以实际发出的凭据是去掉空白的写法；两种都收集。
	for _, sent := range []string{options.AccessToken, options.Cookie, options.AdminAPIKey} {
		secrets = append(secrets, sent, strings.TrimSpace(sent))
	}
	for _, cookie := range strings.Split(options.Cookie, ";") {
		if _, value, ok := strings.Cut(strings.TrimSpace(cookie), "="); ok {
			// 值可能带引号（sid="abc"）；原话里回显的常常是不带引号的 abc。
			secrets = append(secrets, secretVariants(value)...)
		}
	}
	if body, ok := options.Body.(map[string]string); ok {
		for key, value := range body {
			if key == "password" || key == "refresh_token" || key == "username" || key == "email" {
				secrets = append(secrets, value)
			}
		}
	}
	if body, ok := options.Body.(map[string]any); ok {
		secrets = append(secrets, bodyURLSecrets(body, 0)...)
		secrets = append(secrets, importCredentialValues(body)...)
		// 凭据可能在请求体的子对象里：credentials（导入）、channel（创建渠道时 channel.key）等，一并遮盖。
		for _, value := range body {
			if nested, ok := value.(map[string]any); ok {
				secrets = append(secrets, importCredentialValues(nested)...)
			}
		}
	}
	return safeUpstreamMessage(message, secrets...)
}

// bodyURLSecrets 找出请求体里（最多两层）地址形式的字符串带的凭据（导入时站点地址作为 base_url 提交）。
func bodyURLSecrets(body map[string]any, depth int) []string {
	var secrets []string
	for _, value := range body {
		switch typed := value.(type) {
		case string:
			secrets = append(secrets, urlTextSecrets(typed)...)
		case map[string]any:
			if depth < 1 {
				secrets = append(secrets, bodyURLSecrets(typed, depth+1)...)
			}
		}
	}
	return secrets
}

const importDiagnosticOverBudget = "响应过大，未提取具体提示，请检查该步骤记录"

// Count the original stream without bounding or retaining the business body.
type importDiagnosticReader struct {
	io.Reader
	bytes int64
}

func (r *importDiagnosticReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	r.bytes += int64(n)
	return n, err
}

// importCredentialFieldNames 是已知的凭据字段名，比较时忽略大小写、下划线和连字符（api_key、apiKey、API-KEY 都算 apikey）。
var importCredentialFieldNames = map[string]struct{}{
	"apikey": {}, "key": {}, "password": {}, "passwd": {}, "accesstoken": {}, "refreshtoken": {}, "idtoken": {}, "token": {},
	"secret": {}, "clientsecret": {}, "apisecret": {}, "appsecret": {}, "sessionid": {}, "sid": {}, "cookie": {}, "authorization": {},
}

func importCredentialValues(record map[string]any) []string {
	values := []string{}
	for name, raw := range record {
		key := strings.NewReplacer("_", "", "-", "").Replace(strings.ToLower(name))
		if _, known := importCredentialFieldNames[key]; !known {
			continue
		}
		if value, ok := raw.(string); ok && value != "" {
			values = append(values, secretVariants(value)...)
			if key == "authorization" {
				values = append(values, authorizationSchemeSecrets(value)...)
			}
			if key == "cookie" {
				for _, cookie := range strings.Split(value, ";") {
					if _, part, ok := strings.Cut(strings.TrimSpace(cookie), "="); ok {
						// 值可能带引号（sid="abc"）；原话里回显的常常是不带引号的 abc。
						values = append(values, secretVariants(part)...)
					}
				}
			}
		}
	}
	return values
}

// responseCredentialValues 收集主站响应里看起来是凭据的字符串值：在请求侧已知字段之外，
// 字段名（忽略大小写、下划线和连字符）含 key / token / secret / password / credential / cookie / authorization 的都算。
// 提示里原样出现这些值时会被遮盖；太短（少于 4 个字符）的值不遮盖，避免把普通词语遮掉。
func responseCredentialValues(record map[string]any) []string {
	values := importCredentialValues(record)
	for name, raw := range record {
		text, ok := raw.(string)
		if !ok || len(text) < 4 {
			continue
		}
		normalized := strings.NewReplacer("_", "", "-", "").Replace(strings.ToLower(name))
		// token_type、token_status、cookie_policy 这类字段给的是认证方式、有效期、范围、状态、说明，不是凭据；
		// 遮掉它们会把用户要照着办的指引或原因遮掉。字段名按“词”拆开，由最后一个词决定它是什么
		// （token_status 是状态，status_api_key 是 API Key；account 里的 count 不算 count）。
		if fieldEndsWithNonSecretWord(name) {
			continue
		}
		for _, marker := range []string{"key", "token", "secret", "password", "passwd", "credential", "cookie", "authorization"} {
			if strings.Contains(normalized, marker) {
				values = append(values, secretVariants(text)...)
				values = append(values, authorizationSchemeSecrets(text)...)
				if strings.Contains(normalized, "cookie") {
					// 原话里可能只回显 Cookie 里的某一项（会话值），整串匹配不上，所以每一项的值也要收集。
					for _, part := range strings.Split(text, ";") {
						if _, partValue, ok := strings.Cut(strings.TrimSpace(part), "="); ok {
							// 值可能带引号（sid="abc"）；原话里回显的常常是不带引号的 abc。
							if variants := secretVariants(partValue); len(variants) > 0 && len(variants[len(variants)-1]) >= 4 {
								values = append(values, variants...)
							}
						}
					}
				}
				break
			}
		}
	}
	return values
}

// secretVariants 返回一个值在原话里可能出现的几种写法：去掉两侧空白的原样、剥掉一层包裹引号的、剥掉所有两侧引号的。
// 值本身可能以引号字符结尾（demo9'），所以只剥一层和全剥的都要收集；按这个顺序返回，最后一个是剥得最干净的。
func secretVariants(value string) []string {
	// 原话进来时会先去掉零宽等不可见字符，凭据值也要先去掉，不然两侧的零宽字符会挡住剥引号。
	trimmed := strings.TrimSpace(stripInvisible(value))
	if trimmed == "" {
		return nil
	}
	variants := []string{trimmed}
	runes := []rune(trimmed)
	if len(runes) >= 2 && strings.ContainsRune(messageQuoteChars, runes[0]) && strings.ContainsRune(messageQuoteChars, runes[len(runes)-1]) {
		variants = append(variants, strings.TrimSpace(string(runes[1:len(runes)-1])))
	}
	// 引号和空白可以交错（" 'abc' "）：反复去掉两侧的引号和空白，直到都没有。
	return append(variants, strings.TrimFunc(trimmed, func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune(messageQuoteChars, r) }))
}

// authorizationSchemeSecrets 取出 “Bearer 值 / Basic 值” 里的值（几种写法）；方案名和值之间可以是任意空白，
// 值内部的空白原样保留（不合并），不然匹配不上原话。
func authorizationSchemeSecrets(value string) []string {
	var secrets []string
	// 整个字段值也可能被引号包住（"Bearer abc"）：每种写法都试一次。
	for _, variant := range secretVariants(value) {
		scheme := strings.Fields(variant)
		if len(scheme) < 2 || !(strings.EqualFold(scheme[0], "Bearer") || strings.EqualFold(scheme[0], "Basic")) {
			continue
		}
		secrets = append(secrets, secretVariants(variant[len(scheme[0]):])...)
	}
	return secrets
}

var nonSecretFieldWords = map[string]struct{}{
	"type": {}, "expire": {}, "expires": {}, "expired": {}, "expiry": {}, "expiration": {}, "scope": {}, "status": {}, "state": {},
	"mode": {}, "kind": {}, "count": {}, "length": {}, "ttl": {}, "policy": {}, "name": {},
}

// fieldEndsWithNonSecretWord 把字段名拆成词（下划线、连字符、驼峰处断开），最后一个词是“类型/有效期/状态/说明”之类就不当凭据。
func fieldEndsWithNonSecretWord(name string) bool {
	var words []string
	var current []rune
	flush := func() {
		if len(current) > 0 {
			words = append(words, strings.ToLower(string(current)))
			current = nil
		}
	}
	runes := []rune(name)
	for i, r := range runes {
		switch {
		case !unicode.IsLetter(r) && !unicode.IsDigit(r):
			flush()
		case unicode.IsUpper(r) && i > 0 && unicode.IsLower(runes[i-1]):
			flush()
			current = append(current, r)
		default:
			current = append(current, r)
		}
	}
	flush()
	if len(words) == 0 {
		return false
	}
	_, ok := nonSecretFieldWords[words[len(words)-1]]
	return ok
}

func safeImportResponseMessage(record map[string]any, options requestOptions) string {
	message, _ := responseMessage(record)
	message = ImportDiagnosticHint(message)
	// Known response values must be hidden before any truncation occurs.
	// 导入诊断沿用原来的窄规则：诊断提示里要保留用户需要修正的字段名，不能按字段名宽泛遮盖。
	// credentials 对象里的字符串本来就是凭据，字段名按宽规则认（clientSecret 等）；
	// 顶层、data、error 里按窄的字段名清单认：fieldKey、keyName 这类写着“哪个字段有问题”的字段，值要留给用户看。
	var secrets []string
	records, credentialObjects := responseCredentialRecords(record)
	for _, nested := range records {
		secrets = append(secrets, importCredentialValues(nested)...)
	}
	for _, nested := range credentialObjects {
		secrets = append(secrets, responseCredentialValues(nested)...)
	}
	// 响应里带回的值和请求侧的凭据一起交给 safeRequestMessage，按长短顺序替换：先在这里替换短值，
	// 会让随后的请求凭据整段匹配不上。
	return safeRequestMessage(message, options, secrets...)
}

// responseCredentialRecords 返回响应里可能带回凭据的几层对象：顶层、data、error（第一个返回值），
// 以及它们各自的 credentials 对象（第二个返回值）。
func responseCredentialRecords(record map[string]any) (records, credentialObjects []map[string]any) {
	records = []map[string]any{record}
	add := func(parent map[string]any) {
		if credentials, ok := parent["credentials"].(map[string]any); ok {
			credentialObjects = append(credentialObjects, credentials)
		}
	}
	add(record)
	for _, key := range []string{"data", "error"} {
		if nested, ok := record[key].(map[string]any); ok {
			records = append(records, nested)
			add(nested)
		}
	}
	return records, credentialObjects
}

// responseCredentialSecrets 收集拒绝响应自己带回的凭据值（各层对象里的 key、令牌等）；
// 这些值不在请求里，safeRequestMessage 只认请求侧的凭据，所以要一起交给它，和请求侧的凭据按长短一起替换。
func responseCredentialSecrets(record map[string]any) []string {
	var secrets []string
	records, credentialObjects := responseCredentialRecords(record)
	for _, nested := range append(records, credentialObjects...) {
		secrets = append(secrets, responseCredentialValues(nested)...)
	}
	return secrets
}

// Only fixed known API paths may identify the origin. Arbitrary paths can carry
// secrets; a prefix match or a dynamic resource ID must never be logged.
func safeHTTPDiagnostic(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.RawPath != "" {
		return "host=- path=-"
	}
	switch parsed.Path {
	case "/api/user/login", "/api/user/self", "/api/status", "/api/log/self/stat", "/api/user/self/groups", "/api/user/groups", "/api/pricing",
		"/api/v1/auth/login", "/api/v1/auth/refresh", "/api/v1/auth/me", "/api/v1/usage/dashboard/stats", "/api/v1/groups/available", "/api/v1/groups/rates",
		"/api/v1/usage/stats", "/api/v1/keys", "/api/v1/admin/keys", "/api/v1/admin/groups/usage-summary", "/api/v1/usage/dashboard/api-keys-usage", "/api/v1/settings/public":
		return "host=" + safeHost(rawURL) + " path=" + parsed.Path
	default:
		return "host=- path=-"
	}
}
