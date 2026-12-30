package upstream

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

type RequestError struct {
	MessageKey string
	Platform   Platform
	// Failure details are ephemeral and never enter storage. Only Create may log
	// its safe message summary after masking all submitted credentials again.
	Reason          string
	Stage           string
	UpstreamMessage string
	Attempts        []FailureAttempt
	Timeout         bool
	// StatusCode 是失败步骤返回的 HTTP 状态码，包括 2xx 业务失败；未收到响应时为 0。
	// 现有调用方只读 MessageKey，新增此字段向后兼容；需要区分 403/401 等细分场景的调用方
	// （如 new-api channel key 获取的安全验证判定）可读取它。
	StatusCode   int
	UpstreamCode string
	// Only allowlisted response metadata is retained; never keep a raw body.
	RemoteReason       string
	RemoteMessage      string
	RemoteCode         *int
	RemoteResponseType string
	RemoteChallenge    bool
	MutationOutcome    string
	Cause              error
}

func (e *RequestError) Error() string {
	return e.MessageKey
}

func (e *RequestError) Unwrap() error { return e.Cause }

const (
	MutationNotSent           = "not_sent"
	MutationConfirmedRejected = "confirmed_rejected"
	MutationConfirmedApplied  = "confirmed_applied"
	MutationUncertain         = "uncertain"
)

// RemoteMutationOutcome is conservative when evidence is absent.
func RemoteMutationOutcome(err error) string {
	if err == nil {
		return MutationConfirmedApplied
	}
	var requestErr *RequestError
	if errors.As(err, &requestErr) && requestErr.MutationOutcome != "" {
		return requestErr.MutationOutcome
	}
	return MutationUncertain
}

func localMutationError(key string) *RequestError {
	return &RequestError{MessageKey: key, Platform: PlatformSub2API, MutationOutcome: MutationNotSent}
}

func newRequestError(messageKey string, platform Platform) *RequestError {
	return &RequestError{MessageKey: messageKey, Platform: platform}
}

func newRequestErrorWithStatus(messageKey string, platform Platform, statusCode int) *RequestError {
	return &RequestError{MessageKey: messageKey, Platform: platform, StatusCode: statusCode}
}

func errorKey(err error) string {
	if requestErr, ok := err.(*RequestError); ok {
		return requestErr.MessageKey
	}
	return ErrorUnknown
}

func requestTimedOut(err error) bool {
	var requestErr *RequestError
	return errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &requestErr) && requestErr.Timeout)
}

const (
	ErrorSavedWithoutVerification = "admin.upstream.errors.savedWithoutVerification"
	ErrorLoginRejected            = "admin.upstream.errors.loginRejected"
	ErrorLoginIncomplete          = "admin.upstream.errors.loginIncomplete"
	ErrorRefreshTokenRejected     = "admin.upstream.errors.refreshTokenRejected"
	ErrorAccessTokenRejected      = "admin.upstream.errors.accessTokenRejected"
	ErrorBusinessRejected         = "admin.upstream.errors.businessRejected"
	ErrorForbidden                = "admin.upstream.errors.forbidden"
	ErrorRateLimited              = "admin.upstream.errors.rateLimited"
	ErrorUpstreamServer           = "admin.upstream.errors.upstreamServerError"
	ErrorNetworkTimeout           = "admin.upstream.errors.networkTimeout"
	ErrorNetworkUnreachable       = "admin.upstream.errors.networkUnreachable"
	ErrorTLSFailed                = "admin.upstream.errors.tlsFailed"
	ErrorAutoDetectFailed         = "admin.upstream.errors.autoDetectFailed"
	ErrorInvalidFields            = "admin.upstream.errors.invalidFields"
	ErrorIdentityCheckFailed      = "admin.upstream.errors.identityCheckFailed"
	ErrorUserKeyDetectFailed      = "admin.upstream.errors.userKeyDetectFailed"
)

type FailureAttempt struct {
	Platform        Platform `json:"platform"`
	ErrorKey        string   `json:"errorKey"`
	Stage           string   `json:"stage,omitempty"`
	HTTPStatus      int      `json:"httpStatus"`
	UpstreamMessage string   `json:"upstreamMessage,omitempty"`
}

type FieldValidationError struct {
	Fields []string
	Detail string // Safe local validation text; never contains submitted URLs or credentials.
}

func (e *FieldValidationError) Error() string { return ErrorInvalidFields }

func siteErrorKey(err error) string {
	var requestErr *RequestError
	if errors.As(err, &requestErr) {
		if requestErr.Reason != "" {
			return requestErr.Reason
		}
		return requestErr.MessageKey
	}
	var validationErr *FieldValidationError
	if errors.As(err, &validationErr) {
		return ErrorInvalidFields
	}
	return ErrorUnknown
}

func errorCategory(key string) string {
	switch key {
	case ErrorLoginRejected, ErrorLoginIncomplete, ErrorRefreshTokenRejected, ErrorAccessTokenRejected:
		return ErrorAuth
	case ErrorNetworkTimeout, ErrorNetworkUnreachable, ErrorTLSFailed:
		return ErrorNetwork
	case ErrorForbidden, ErrorNotFound, ErrorRateLimited, ErrorUpstreamServer, ErrorAutoDetectFailed, ErrorBusinessRejected,
		ErrorAnnouncementAckRequired, ErrorUpstreamInsufficientBalance, ErrorUpstreamKeyQuotaExhausted, ErrorUpstreamKeyExpired:
		return ErrorRequest
	default:
		return key
	}
}

func withFailureStage(err error, stage string, platform Platform) error {
	if err == nil {
		return nil
	}
	var original *RequestError
	if !errors.As(err, &original) {
		return err
	}
	detail := *original
	detail.Stage, detail.Platform = stage, platform
	// Preserve HTTP-level reasons and the original coarse category. A rejected
	// business envelope is a request failure, regardless of the failing step.
	if detail.Reason != "" {
		return &detail
	}
	if detail.StatusCode >= 200 && detail.StatusCode < 300 && detail.MessageKey == ErrorRequest {
		detail.Reason = ErrorBusinessRejected
	} else if detail.MessageKey == ErrorAuth {
		switch stage {
		case "refresh":
			detail.Reason = ErrorRefreshTokenRejected
		case "login":
			detail.Reason = ErrorLoginRejected
		case "verify":
			detail.Reason = ErrorAccessTokenRejected
		}
	}
	return &detail
}

func incompleteLogin(platform Platform, stage string, response jsonResponse) *RequestError {
	err := newRequestErrorWithStatus(ErrorAuth, platform, response.StatusCode)
	err.Reason, err.Stage = ErrorLoginIncomplete, stage
	return err
}

func failureAttempt(platform Platform, err error) FailureAttempt {
	result := FailureAttempt{Platform: platform, ErrorKey: siteErrorKey(err)}
	var detail *RequestError
	if errors.As(err, &detail) {
		result.Stage, result.HTTPStatus, result.UpstreamMessage = detail.Stage, detail.StatusCode, detail.UpstreamMessage
	}
	return result
}

// 24 位以上的连续字母数字。带连字符的写法（claude-sonnet-4-5-20250929 这样的模型名）是普通标识，不遮盖；
// 带连字符分段的凭据没有标签、也不是已知凭据值时识别不了，凭据靠已知值的精确替换和标记截断兜住。
var longMessageToken = regexp.MustCompile(`[A-Za-z0-9]{24,}`)
var messageURL = regexp.MustCompile(`(?i)https?://[^\s<>，。；]+`)

// urlSchemeStart：地址的开头。两个地址被逗号等字符连在一起时，messageURL 会把它们匹配成一段；标记落在这样的一段里时，
// 要从离标记最近的协议头判断（maskCredentials）。
var urlSchemeStart = regexp.MustCompile(`(?i)https?://`)

// 查询：问号后面是 名=值 的样子才算（?token=abc）；句子里的问号（账号已锁定?请先申诉）不是查询。
// 值只含 URL 里可能出现的字符，遇到别的字符（括号、引号、竖线、中文等）就结束：后面黏着的说明（?doc=login(Please appeal first)）不是查询的一部分。
var messageQuery = regexp.MustCompile(`\?[A-Za-z0-9_.~%+-]+=[A-Za-z0-9_.~%+\-!$&*,;=:@/?#]*`)

// 原话里可能用来包住标签、值或地址的引号：半角、弯引号、反引号、全角引号、直角引号。
const messageQuoteChars = "\"'`“”‘’＂＇「」『』"

const maskedCredential = "[凭据已遮盖]"

// 凭据标记：凭据类标签加冒号或等号，或者 Bearer / Basic 加一个值。
// 凭据的写法千变万化（引号、转义、空格、多个参数、Cookie 里的分号），逐种去解析总有漏的；
// 所以见到标记就从标记处起把后面整段都隐藏：宁可少看到后面的原话，也不让任何一段凭据留在日志和页面上。标记前面的原话照常保留。
var (
	// 标签前面必须是行首或非字母（Turkey: 里的 key 不是标签），或者带常见的凭据前缀（apiKey、access_token、x-api-key）。
	// 第 1 组是标签本身（不含前面的分隔符），截断和“凭据值替换时避开标签”都用它的位置。
	credentialLabelMarker = regexp.MustCompile(`(?i)(?:^|[^A-Za-z])((?:(?:api|access|refresh|secret|private|session|client|auth|admin|app|master|root|user|site|bot|oauth|id)[_ -]?)?(?:password|passwd|token|key|secret|credentials?|authorization|cookie|session[_ -]?id|sid|密码|密钥|令牌)(?:\\*[` + messageQuoteChars + `])?[\s\p{Z}]*[:=：＝])`)
	// 驼峰写法（accountPassword=、clientSecret:）：小写字母后面紧跟首字母大写的标签词。
	camelLabelMarker = regexp.MustCompile("[a-z]((?:Password|Passwd|Token|Key|Secret|Credentials?|Authorization|Cookie|SessionId|SessionID|Sid)(?:\\\\*[" + messageQuoteChars + "])?[\\s\\p{Z}]*[:=：＝])")
	// Bearer / Basic 后面直接是引号：引号里不管写的什么都是被引用的具体值。
	quotedSchemeMarker = regexp.MustCompile(`(?i)\b(?:bearer|basic)[\s\p{Z}]+\\*[` + messageQuoteChars + `]`)
	bearerMarker       = regexp.MustCompile(`(?i)\bbearer[\s\p{Z}]+(?:\\*[` + messageQuoteChars + `])?([A-Za-z0-9._~+/=-]+)`)
	basicMarker        = regexp.MustCompile(`(?i)\bbasic[\s\p{Z}]+(?:\\*[` + messageQuoteChars + `])?([A-Za-z0-9+/_.-]+={0,2})`)
)

type textSpan struct{ start, end int }

// isSchemeCredential：Bearer / Basic 后面的值是不是凭据。写了引号就是在引用一个具体的值，一律算；
// 不带引号时，没有字母数字的（Bearer / Basic 里的“/”）和普通的小写英文单词（Bearer authentication、Bearer and/or Basic）不算。
func isSchemeCredential(value string, start, end int) bool {
	if quotedValue(value, start) {
		return true
	}
	candidate := strings.TrimRight(value[start:end], ".")
	if !hasLetterOrDigit(candidate) {
		return false
	}
	// 普通写法只有“and/or”这一种带斜杠的；其余带斜杠的值（ajo/ajpa 这样的 Base64 值）都算凭据。
	if strings.EqualFold(candidate, "and/or") {
		return false
	}
	return !isPlainLowercaseWord(candidate)
}

// hasLetterOrDigit：值里至少有一个字母或数字。Bearer / Basic（用斜杠分隔的两个方案名）里的“/”只是分隔符，不是凭据值。
func hasLetterOrDigit(value string) bool {
	for _, r := range value {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return true
		}
	}
	return false
}

// quotedValue：值前面紧挨着引号（Bearer "readonly"）。写了引号就是在引用一个具体的值，不是普通说明里的单词。
func quotedValue(value string, start int) bool {
	if start <= 0 {
		return false
	}
	before, _ := utf8.DecodeLastRuneInString(value[:start])
	return strings.ContainsRune(messageQuoteChars, before) || before == '\\'
}

// credentialMarkers 返回原话里所有的凭据标记（标签、Bearer、Basic 加值）所在的区间。
// Basic 后面如果是普通的小写英文单词（Basic authentication required）不算标记，其余写法（含大写、数字、+ / = _ -）都算。
// findAllOverlapping 像 FindAllStringSubmatchIndex，但下一次从上一次匹配开头的下一个字符再找，允许匹配互相重叠。
// 普通写法（bearer bearer fixture9 里前一个 bearer 被当成“值”而排除）不能把紧随其后的真标记吞掉。
func findAllOverlapping(re *regexp.Regexp, value string) [][]int {
	var all [][]int
	for pos := 0; pos < len(value); {
		loc := re.FindStringSubmatchIndex(value[pos:])
		if loc == nil {
			break
		}
		for i := range loc {
			if loc[i] >= 0 {
				loc[i] += pos
			}
		}
		all = append(all, loc)
		_, size := utf8.DecodeRuneInString(value[loc[0]:])
		pos = loc[0] + size
	}
	return all
}

// isHostPortLabel 判断“标签:”其实是地址里的“主机名:端口”（https://token:443/reset）：
// 标签前面从“://”起只有主机名字符（含国际化域名里的非 ASCII 字母，没有 @），冒号是半角的，后面紧跟端口数字；
// 而且端口数字后面紧跟地址的结束字符（endsAddress）。
// 带 @ 的写法（https://token:443@host/、https://token:443,fixture9@host/）里数字和后面的字符是密码，不在这里豁免。
func isHostPortLabel(value string, label textSpan) bool {
	if value[label.end-1] != ':' {
		return false
	}
	scheme := strings.LastIndex(value[:label.start], "://")
	if scheme < 0 {
		return false
	}
	// 地址前面紧挨着单引号（'https://token:443';password=…@local）时，端口后面的单引号是闭合引号，地址到此结束。
	urlStart := scheme
	for urlStart > 0 && value[urlStart-1] < unicode.MaxASCII && unicode.IsLetter(rune(value[urlStart-1])) {
		urlStart--
	}
	quoted := urlStart > 0 && value[urlStart-1] == '\''
	// 地址前面有没闭合的左括号（(https://token:443);…）时，端口后面的右括号闭合的是地址外面的括号；否则右括号可能是用户信息里的字符。
	parenDepth := 0
	for _, r := range value[:urlStart] {
		if r == '(' {
			parenDepth++
		} else if r == ')' && parenDepth > 0 {
			parenDepth--
		}
	}
	// 从“://”到冒号整段都是主机名字符：冒号前面有空格（https://token :739184）说明冒号前不是紧贴主机名，后面的数字是带标签的值。
	for _, r := range value[scheme+3 : label.end-1] {
		// % 是百分号编码的国际化域名（docs.b%C3%BCro-token）；组合字符是分解写法的国际化域名（u 加组合分音符）。
		if !(unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r) || strings.ContainsRune(urlHostPunctuation, r)) {
			return false
		}
	}
	// 冒号后面是端口数字，数字后面必须紧跟“地址到此结束”的字符：不再往后找 @，也不放过 + = $ ( 这些可能接着密码的字符。
	tail := value[label.end:]
	digits := 0
	for digits < len(tail) && tail[digits] >= '0' && tail[digits] <= '9' {
		digits++
	}
	return digits > 0 && endsAddress(tail[digits:], quoted, parenDepth)
}

// endsAddress 判断端口数字后面的内容是不是地址的结束：文本结束、空白、非 ASCII 字符（中文说明和标点）、
// ASCII 里的 / ? # < > " ` | \ ^ [ ] { }、右括号（只在地址前面有没闭合的左括号、并且右括号后面也是地址的结束时：
// 它闭合的是地址外面的括号（(see https://token:443) for help）；右括号后面紧跟字母数字之类的，它是用户信息里的字符
// https://token:443)abc@host/，整个原话里的括号配对也不能证明它不是）、
// 地址前面紧挨着单引号时的单引号，以及句末的 . , ; ! :（后面再跟文本结束、空白或非 ASCII 字符）。
// 半角的 ' ( + = $ & * - _ ~ % 紧跟端口数字时可能是用户信息里的密码（https://token:443+abc@host/），不算结束。
func endsAddress(rest string, quoted bool, parenDepth int) bool {
	if rest == "" {
		return true
	}
	r, size := utf8.DecodeRuneInString(rest)
	switch {
	case r >= unicode.MaxASCII || unicode.IsSpace(r):
		return true
	case strings.ContainsRune("/?#<>\"`|\\^[]{}", r):
		return true
	case parenDepth > 0 && r == ')':
		return endsAddress(rest[size:], quoted, parenDepth-1)
	case quoted && r == '\'':
		return true
	case strings.ContainsRune(".,;!:", r):
		next := rest[size:]
		if next == "" {
			return true
		}
		n, _ := utf8.DecodeRuneInString(next)
		return n >= unicode.MaxASCII || unicode.IsSpace(n)
	}
	return false
}

func credentialMarkers(value string) []textSpan {
	var markers []textSpan
	for _, loc := range credentialLabelMarker.FindAllStringSubmatchIndex(value, -1) {
		if span := (textSpan{loc[2], loc[3]}); !isHostPortLabel(value, span) {
			markers = append(markers, span)
		}
	}
	for _, loc := range camelLabelMarker.FindAllStringSubmatchIndex(value, -1) {
		if span := (textSpan{loc[2], loc[3]}); !isHostPortLabel(value, span) {
			markers = append(markers, span)
		}
	}
	for _, loc := range quotedSchemeMarker.FindAllStringIndex(value, -1) {
		markers = append(markers, textSpan{loc[0], loc[1]})
	}
	for _, loc := range findAllOverlapping(bearerMarker, value) {
		// Bearer 后面是普通的小写英文单词（Bearer authentication）或中文说明（Bearer 认证）不算标记，和 Basic 同样处理。
		// 句末的点（Bearer authentication. Then retry.）算在值里，判断是不是普通单词时先去掉。
		if isSchemeCredential(value, loc[2], loc[3]) {
			markers = append(markers, textSpan{loc[0], loc[1]})
		}
	}
	for _, loc := range findAllOverlapping(basicMarker, value) {
		if isSchemeCredential(value, loc[2], loc[3]) {
			markers = append(markers, textSpan{loc[0], loc[1]})
		}
	}
	return markers
}

func isWordRune(r rune) bool {
	return r == '_' || r == '-' || (r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r)))
}

func isPlainLowercaseWord(value string) bool {
	for _, r := range value {
		if r < 'a' || r > 'z' {
			return false
		}
	}
	return value != ""
}

// stripInvisible 把各种空白（制表符、换行、不换行空格等）统一成普通空格，去掉其余控制字符和零宽、方向标记这类不可见的格式字符：
// 后者可以夹在标签或凭据里把标记拆开，前者夹在 Bearer 和令牌之间时必须仍然认得出来。
func stripInvisible(value string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r):
			return -1
		}
		return r
	}, value)
}

// knownSecretSpans 找出已知凭据值（请求里带的、响应里带回的）在原话里的全部位置，重叠或相接的合并成一段。
// limit 是截断位置（没有标记时是原话长度）：从 limit 起的内容整段被占位符取代，起点在那里或更后的匹配不用处理。
// 否则整词扩展会向左越过截断位置，把标记前面的原话（accountPassword=… 里的 account）一起换掉。
func knownSecretSpans(value string, secrets []string, limit int) []textSpan {
	var spans []textSpan
	for _, secret := range secrets {
		for from := 0; from < len(value); {
			index := strings.Index(value[from:], secret)
			if index < 0 {
				break
			}
			start := from + index
			if start >= limit {
				break
			}
			end := start + len(secret)
			from = start + 1
			// 凭据值嵌在一个词里（Tur 在 Turkey 里、被截短回显的 abc123xyz）时，整个词一起遮盖：只换掉其中一截，
			// 剩下的字母会和占位符黏在一起，既可能留下凭据的尾巴，也可能拼出看似标签的文字（[已遮盖]key:）。
			if first, _ := utf8.DecodeRuneInString(value[start:end]); isWordRune(first) {
				for start > 0 {
					r, size := utf8.DecodeLastRuneInString(value[:start])
					if !isWordRune(r) {
						break
					}
					start -= size
				}
			}
			if last, _ := utf8.DecodeLastRuneInString(value[start:end]); isWordRune(last) {
				for end < len(value) {
					r, size := utf8.DecodeRuneInString(value[end:])
					if !isWordRune(r) {
						break
					}
					end += size
				}
			}
			spans = append(spans, textSpan{start, end})
		}
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].start < spans[j].start })
	var merged []textSpan
	for _, span := range spans {
		if last := len(merged) - 1; last >= 0 && span.start <= merged[last].end {
			if span.end > merged[last].end {
				merged[last].end = span.end
			}
			continue
		}
		merged = append(merged, span)
	}
	return merged
}

// maskCredentials 先在原话上定下两件事，再动手改写，这样改写本身不会改变“哪里是标记”：
// 1. 截断位置：最早的凭据标记；
// 2. 要换成占位符的已知凭据值的位置（合并后的区间，只换截断位置之前的部分；横跨截断位置的整段都换掉，不留前半截）。
// 截断位置之后的原话整段换成一个占位符。
func maskCredentials(value string, secrets []string) string {
	cut := -1
	for _, marker := range credentialMarkers(value) {
		if cut < 0 || marker.start < cut {
			cut = marker.start
		}
	}
	// 标记落在某个地址里面（https://x-token=abc@host/ 的用户信息）：从这个地址的开头截断。
	// 只截到标记处会把用来分开用户信息和主机的 @ 一起删掉，剩下的前半截用户信息会被当成主机名留下。
	if cut >= 0 {
		for _, loc := range messageURL.FindAllStringIndex(value, -1) {
			if loc[0] < cut && cut < loc[1] {
				// 只有标记落在“://”到第一个 / ? # 之间（用户信息、主机）才从地址开头截断；落在路径或查询里的，仍在标记处截断，
				// 保留地址和前面的说明。
				// 而且标记后面、第一个 / ? # 之前还有 @（标记在用户信息里，@ 后面才是主机）；没有 @ 的话标记只是黏在地址后面，
				// 在标记处截断，地址（https://help.invalid:443:password=…）保留。
				// 逗号等字符把两个地址连在一起时（https://a.invalid/,https://ops:abc;password=…@host/），地址正则把它们匹配成一段；
				// 标记属于离它最近的那个地址，从那个地址的开头判断和截断。
				start := loc[0]
				if schemes := urlSchemeStart.FindAllStringIndex(value[loc[0]:cut], -1); len(schemes) > 0 {
					start = loc[0] + schemes[len(schemes)-1][0]
				}
				rest := value[start:loc[1]]
				schemeEnd := strings.Index(rest, "://") + 3
				segmentEnd := len(rest)
				if i := strings.IndexAny(rest[schemeEnd:], "/?#"); i >= 0 {
					segmentEnd = schemeEnd + i
				}
				// 标记前面如果已经出现括号或引号（https://help.invalid:443);password=…@local），它们就是地址的结束，后面的 @ 不是用户信息的分隔符。
				if cut-start <= segmentEnd && strings.Contains(rest[cut-start:segmentEnd], "@") && looksLikeUserinfo(rest[schemeEnd:cut-start], start > 0 && value[start-1] == '\'') {
					cut = start
				}
				break
			}
		}
	}
	end := len(value)
	if cut >= 0 {
		end = cut
	}
	known := knownSecretSpans(value, secrets, end)
	var out strings.Builder
	last := 0
	for _, span := range known {
		if span.start >= end {
			break
		}
		out.WriteString(value[last:span.start])
		out.WriteString("[已遮盖]")
		last = span.end
		if last > end {
			last = end
		}
	}
	if last < end {
		out.WriteString(value[last:end])
	}
	if cut >= 0 {
		out.WriteString(maskedCredential)
	}
	return out.String()
}

// urlAuthorityEnd 返回地址里“用户信息 + 主机 + 端口”这一段的结束位置：到第一个不属于这一段的字符为止
// （/ ? # 或者中文标点、空白这类不可能出现在主机里的字符）。
// urlHostPunctuation：主机名里除字母数字以外允许的字符。urlAuthorityEnd 和 isHostPortLabel 共用，两处对“什么算主机名”必须一致。
const urlHostPunctuation = ".-_~%"

func urlAuthorityEnd(raw string, quoted bool) int {
	start := strings.Index(raw, "://") + 3
	userinfoChars := ".-_~%!$&'*+=:@"
	if quoted {
		// 地址前面紧挨着单引号：地址里的单引号是闭合引号，不是用户信息里的字符（'https://token:443':ops@help.invalid）。
		userinfoChars = strings.ReplaceAll(userinfoChars, "'", "")
	}
	end := scanAuthority(raw, start, userinfoChars)
	if !strings.Contains(raw[start:end], "@") {
		// 没有 @ 就没有用户信息：引号、感叹号、等号等只可能出现在用户信息里的字符，是地址后面黏着的说明，不属于地址。
		end = scanAuthority(raw, start, urlHostPunctuation+":")
	}
	return end
}

func scanAuthority(raw string, start int, allowed string) int {
	inBracket := false
	previous := '@' // 主机开头（“://”之后或 @ 之后）才可能是 IPv6 地址的左方括号
	for i, r := range raw[start:] {
		switch {
		case r == '[':
			// 方括号只用来包 IPv6 地址：左方括号只能出现在主机开头，右方括号只能配对关闭它。
			// 端口后面黏着的 [Contact support] 这样的说明不是地址的一部分。
			if inBracket || previous != '@' {
				return start + i
			}
			inBracket = true
		case r == ']':
			if !inBracket {
				return start + i
			}
			inBracket = false
		case !(r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune(allowed, r))):
			return start + i
		}
		previous = r
	}
	return len(raw)
}

// looksLikeUserinfo：标记前面的这一段只由 URL 用户信息里可能出现的字符组成（字母数字和 - . _ ~ % ! $ & * + , ; = :，
// 以及成对的半角圆括号、不是闭合引号的单引号）。里面出现没有配对的右括号、闭合引号、双引号、竖线、中文字符、破折号等任何别的字符，
// 就说明地址已经结束，标记只是黏在地址后面。用白名单，不用一个会越列越长的黑名单。
func looksLikeUserinfo(prefix string, quoted bool) bool {
	depth := 0
	for _, r := range prefix {
		switch {
		case r == '\'':
			// 地址前面紧挨着一个单引号（'https://help.invalid:443';…），前缀里的单引号是它的闭合引号，地址到此结束；
			// 否则单引号是用户信息里的字符（https://ops:443'abc;…@host/）。
			if quoted {
				return false
			}
		case r == '(':
			depth++
		case r == ')':
			// 没有左括号配对的右括号，是正文里包着地址的括号（(https://help.invalid:443);…），地址到此结束；
			// 有配对的（https://ops:443(abc);…@host/）是用户信息里的字符。
			if depth == 0 {
				return false
			}
			depth--
		case !(r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("-._~%!$&*+,;=:", r))):
			return false
		}
	}
	return true
}

// trimTrailingPunctuation 去掉末尾所有不是字母数字的字符（标记前留下的分隔符、句号、闭合引号、占位符的左方括号等）；
// 保留右方括号（IPv6 地址自己的），trimBracket 为真时连右方括号一起去掉（地址被方括号包住的写法）。
func trimTrailingPunctuation(raw string, trimBracket bool) string {
	return strings.TrimRightFunc(raw, func(r rune) bool {
		if r == ']' {
			return trimBracket
		}
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

func validURLText(raw string) bool {
	_, err := url.Parse(raw)
	return err == nil
}

// closingBracketInRun 返回 rest[open] 这个左括号对应的右括号位置：中间只能是地址字符，遇到别的括号、引号、非 ASCII 字符就算没有闭合（返回 -1）。
func closingBracketInRun(rest string, open int) int {
	closer := byte(')')
	if rest[open] == '[' {
		closer = ']'
	}
	for k := open + 1; k < len(rest); k++ {
		c := rest[k]
		switch {
		case c == closer:
			return k
		case c < utf8.RuneSelf && (c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("-._~%!$&*+,;=:@/?#", c) >= 0):
		default:
			return -1
		}
	}
	return -1
}

// sanitizeMessageURLs 处理原话里的每一段地址；地址前面紧挨着单引号时，把这一点告诉 sanitizeURLText（需要知道前面的字符，所以不能直接用 ReplaceAllStringFunc）。
func sanitizeMessageURLs(value string) string {
	locs := messageURL.FindAllStringIndex(value, -1)
	if len(locs) == 0 {
		return value
	}
	var out strings.Builder
	last := 0
	for _, loc := range locs {
		out.WriteString(value[last:loc[0]])
		// 不再按协议头拆开：查询值里常带另一个地址（/login?return=https://help.invalid/reset），拆开后拼回会改坏网址。
		quoted := loc[0] > 0 && value[loc[0]-1] == '\''
		out.WriteString(sanitizeURLText(value[loc[0]:loc[1]], quoted))
		last = loc[1]
	}
	out.WriteString(value[last:])
	return out.String()
}

// sanitizeURLText 去掉地址里的用户信息、查询和片段，其余原样保留（不重新编码：地址后面黏着的中文说明、占位符都不能被改成百分号编码）。
// 解析不了的地址整个遮盖；只检查“用户信息 + 主机 + 端口”这一段，后面黏着的文字不参与解析。
func sanitizeURLText(raw string, quoted bool) string {
	authorityEnd := urlAuthorityEnd(raw, quoted)
	// 原样解析不了时，末尾可能黏着标记前留下的分隔符（: ; , =）、后面占位符的左方括号，或包住地址的右方括号。
	// 先去掉末尾的标点（保住 IPv6 地址自己的右方括号），还不行再连右方括号一起去掉。
	if !validURLText(raw[:authorityEnd]) && !validURLText(trimTrailingPunctuation(raw[:authorityEnd], false)) && !validURLText(trimTrailingPunctuation(raw[:authorityEnd], true)) {
		return "[地址已遮盖]"
	}
	schemeEnd := strings.Index(raw, "://") + 3
	rest := raw[authorityEnd:]
	// 地址只到第一个不可能属于地址的字符为止（中文标点、闭合引号、空白等）；查询和片段只在这一段里找，
	// 后面黏着的说明（「…」【申诉编号#4821】里的 #）原样保留。
	runEnd := len(rest)
	for j := 0; j < len(rest); {
		r, size := utf8.DecodeRuneInString(rest[j:])
		// 路径和查询里常带成对的括号（/Reset_(account)/step2、?return=https://[2001:db8::1]/reset）：括号在这一段里闭合、
		// 里面都是地址字符，就算地址的一部分，不能在括号处停下，把后半截（连同后面的查询）当成黏在地址后面的说明；
		// 没有闭合的（?doc=login(Please appeal first)，空白已经把地址截断）仍是说明，原样保留。
		if r == '(' || r == '[' {
			if k := closingBracketInRun(rest, j); k > 0 {
				j = k + 1
				continue
			}
		}
		if !(r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("-._~%!$&*+,;=:@/?#", r))) {
			runEnd = j
			break
		}
		j += size
	}
	if i := strings.IndexAny(rest[:runEnd], "?#"); i >= 0 {
		rest = rest[:i] + rest[runEnd:]
	}
	authority := raw[schemeEnd:authorityEnd]
	if at := strings.LastIndex(authority, "@"); at >= 0 {
		authority = authority[at+1:]
	}
	return raw[:schemeEnd] + authority + rest
}

func safeUpstreamMessage(value string, secrets ...string) string {
	// 先把原话和凭据值里的不可见字符都规整成同一种写法，再一次定下截断位置和要遮盖的凭据值，最后才改写。
	value = stripInvisible(value)
	known := make([]string, 0, len(secrets))
	for _, secret := range secrets {
		if secret = stripInvisible(secret); secret != "" {
			known = append(known, secret)
		}
	}
	value = maskCredentials(value, known)
	value = sanitizeMessageURLs(value)
	value = messageQuery.ReplaceAllString(value, "[查询已遮盖]")
	value = longMessageToken.ReplaceAllString(value, "[已遮盖]")
	runes := []rune(strings.TrimSpace(value))
	if len(runes) > 120 {
		runes = runes[:120]
	}
	return string(runes)
}

// AI diagnostics are sourced from specific business text fields only. Reuse
// the established credential and URL redaction without the short UI error
// message truncation. Opaque words and structured payloads are not evidence.
var aiOpaqueDiagnosticWord = regexp.MustCompile(`[A-Za-z0-9_./+%=-]{16,}`)
var aiShortOpaqueDiagnosticWord = regexp.MustCompile(`[A-Za-z0-9]{8,}`)

func maskShortOpaqueDiagnosticWord(word string) string {
	var lower, upper, digit bool
	transitions := 0
	previousDigit := unicode.IsDigit(rune(word[0]))
	for _, r := range word {
		lower = lower || unicode.IsLower(r)
		upper = upper || unicode.IsUpper(r)
		isDigit := unicode.IsDigit(r)
		digit = digit || isDigit
		if isDigit != previousDigit {
			transitions++
			previousDigit = isDigit
		}
	}
	if digit && (lower && upper || transitions >= 3) {
		return "[已遮盖]"
	}
	return word
}

// Canonical route names and fixed error codes are not free-form labels.
// Match the entire token after URL, query and credential handling.
const aiDiagnosticCodes = "rate_limit_exceeded invalid_request_error insufficient_quota context_length_exceeded server_error upstream_error service_unavailable connection_reset_by_peer invalid_response request_timeout upstream_request_timeout retry_exhausted retry_exhausted_failover first_output_timeout stream_missing_terminal stream_failed_after_output model_not_found unsupported_model upstream_rate_limited overloaded_error invalid_api_key"
const aiDiagnosticRoutes = "/v1/responses /v1/responses/compact /v1/responses/input_tokens /v1/chat/completions /v1/messages/count_tokens /v1/messages /v1/images/generations /v1/embeddings"

func SafeAIDiagnosticText(value string) string {
	value = strings.TrimSpace(stripInvisible(value))
	for _, tag := range strings.Fields("gateway upstream client proxy retry timeout HTTP WS ERROR WARN INFO DEBUG") {
		value = strings.ReplaceAll(value, "["+tag+"]", "("+tag+")")
	}
	if value == "" || strings.ContainsAny(value, "{}[]<>\\`") {
		return ""
	}
	value = maskCredentials(value, nil)
	// A URL path can itself carry an authentication token. Keep the host only.
	value = messageURL.ReplaceAllStringFunc(value, func(raw string) string {
		parsed, err := url.Parse(raw)
		if err != nil || parsed.Host == "" {
			return "[地址已遮盖]"
		}
		return parsed.Scheme + "://" + parsed.Hostname()
	})
	value = messageQuery.ReplaceAllString(value, "[查询已遮盖]")
	if match := aiCredentialShape.FindStringIndex(value); match != nil {
		value = strings.TrimSpace(value[:match[0]]) + " " + maskedCredential
	}
	value = longMessageToken.ReplaceAllString(value, "[已遮盖]")
	value = aiShortOpaqueDiagnosticWord.ReplaceAllStringFunc(value, maskShortOpaqueDiagnosticWord)
	value = aiOpaqueDiagnosticWord.ReplaceAllStringFunc(value, func(word string) string {
		if looksLikePlainWord(word) || strings.Contains(" "+aiDiagnosticCodes+" "+aiDiagnosticRoutes+" ", " "+word+" ") {
			return word
		}
		return "[已遮盖]"
	})
	value = strings.TrimSpace(value)
	if value == "[已遮盖]" || value == maskedCredential {
		return ""
	}
	return value
}

func safeHost(value string) string {
	parsed, err := url.Parse(value)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return "-"
	}
	return parsed.Scheme + "://" + parsed.Host
}

var importDatabaseObjectDetail = regexp.MustCompile(`(?i)\b(?:(?:relation|column|schema|sequence|database|table|index|view|type|function|procedure|extension|role|tablespace|constraint|trigger|policy)\s+(?:"[^"\r\n]*"|[^\s()]+)(?:\.(?:"[^"\r\n]*"|[^\s()]+))*(?:\([^\r\n]*\))?(?:\s+(?:of|for|on|in)\s+(?:relation|table|schema|database|sequence|view|type)\s+(?:"[^"\r\n]*"|[^\s()]+)(?:\.(?:"[^"\r\n]*"|[^\s()]+))*(?:\([^\r\n]*\))?)?\s+does not exist|permission denied for (?:relation|column|schema|sequence|database|table|index|view|type|function|procedure|extension|role|tablespace|constraint|trigger|policy))\b`)

// ImportDiagnosticHint rejects identifiable database and stack details. Callers
// still apply credential masking at the request boundary before display.
func ImportDiagnosticHint(value string) string {
	if importDatabaseObjectDetail.MatchString(value) {
		return ""
	}
	lowered := strings.ToLower(value)
	for _, marker := range []string{
		"sqlstate", "pq:", "postgres://", "postgresql://", "mysql://", "sql: ", "goroutine ", "panic:",
		"duplicate key value violates unique constraint", "syntax error at or near", "password authentication failed for user",
		"violates foreign key constraint", "violates not-null constraint", "violates check constraint",
	} {
		if strings.Contains(lowered, marker) {
			return ""
		}
	}
	return value
}

// looksLikePlainWord：全是字母，并且全小写或只有首字母大写，才算普通英文单词。
func looksLikePlainWord(value string) bool {
	for index, r := range value {
		switch {
		case unicode.IsLower(r) && r < unicode.MaxASCII:
		case index == 0 && unicode.IsUpper(r) && r < unicode.MaxASCII:
		default:
			return false
		}
	}
	return value != ""
}
