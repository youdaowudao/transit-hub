package upstream

import (
	"bytes"
	"context"
	"errors"
	"log"
	"net/http"
	"strings"
	"testing"
)

func rejectionLog(t *testing.T, body any, options requestOptions) string {
	t.Helper()
	var captured bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&captured)
	t.Cleanup(func() { log.SetOutput(previous) })
	client := NewHTTPClient(&http.Client{Transport: c5ImportTransport(func(r *http.Request) (*http.Response, error) {
		return c5ImportResponse(r, http.StatusOK, body)
	})})
	if options.Method == "" {
		options.Method = http.MethodGet
	}
	if _, err := client.requestJSONWithContext(context.Background(), "https://log.invalid/api/ping", options); err == nil {
		t.Fatal("success=false 的响应应当报错")
	}
	return captured.String()
}

// 主站返回了拒绝原因：日志里追加 message=，写的是脱敏、截断后的内容。
func TestRejectionLogAppendsSanitizedMessage(t *testing.T) {
	output := rejectionLog(t, map[string]any{"success": false, "message": "账号不存在或已停用"}, requestOptions{})
	if !strings.Contains(output, `上游业务拒绝`) || !strings.Contains(output, `message="账号不存在或已停用"`) {
		t.Fatalf("日志缺少上游提示：%s", output)
	}
}

// 没有拒绝原因时，日志与原来完全一致，不多出空的 message=。
func TestRejectionLogOmitsEmptyMessage(t *testing.T) {
	output := rejectionLog(t, map[string]any{"success": false}, requestOptions{})
	if !strings.Contains(output, "上游业务拒绝") || strings.Contains(output, "message=") {
		t.Fatalf("没有提示时不应出现 message=：%s", output)
	}
}

// 用现有的脱敏样本验证：请求里的凭据、地址里的查询、带标签的密钥和长串令牌都不能出现在日志里。
func TestRejectionLogRedactsCredentials(t *testing.T) {
	const accessToken = "synthetic-access-token-value"
	const longToken = "abcdefghijklmnopqrstuvwxyz0123456789"
	message := "令牌 " + accessToken + " 无效，password=hunter2，详见 https://user:pw@log.invalid/x?secret=1 ，编号 " + longToken
	output := rejectionLog(t, map[string]any{"success": false, "message": message}, requestOptions{AccessToken: accessToken})
	if !strings.Contains(output, "message=") {
		t.Fatalf("日志缺少上游提示：%s", output)
	}
	for _, secret := range []string{accessToken, "hunter2", "user:pw", "secret=1", longToken} {
		if strings.Contains(output, secret) {
			t.Fatalf("日志泄露了 %q：%s", secret, output)
		}
	}
}

// 创建渠道时密钥在请求体的 channel.key 里：主站若把短密钥原样写进拒绝提示，日志里也不能出现。
func TestRejectionLogRedactsKeyInNestedChannelBody(t *testing.T) {
	const channelKey = "sk-short1"
	output := rejectionLog(t, map[string]any{"success": false, "message": "渠道密钥 " + channelKey + " 已存在"}, requestOptions{
		Method: http.MethodPost,
		Body:   map[string]any{"mode": "single", "channel": map[string]any{"type": 1, "key": channelKey, "name": "测试渠道"}},
	})
	if !strings.Contains(output, "message=") || strings.Contains(output, channelKey) {
		t.Fatalf("日志泄露了渠道密钥或缺少提示：%s", output)
	}
}

// 拒绝响应自己带回的凭据（data.key）不在请求里，也不能出现在日志和错误提示里。
func TestRejectionLogRedactsCredentialsEchoedInResponseData(t *testing.T) {
	const echoed = "fixture-short"
	var captured bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&captured)
	t.Cleanup(func() { log.SetOutput(previous) })
	client := NewHTTPClient(&http.Client{Transport: c5ImportTransport(func(r *http.Request) (*http.Response, error) {
		return c5ImportResponse(r, http.StatusOK, map[string]any{"success": false, "message": "凭据 " + echoed + " 已停用", "data": map[string]any{"key": echoed}})
	})})
	_, err := client.requestJSONWithContext(context.Background(), "https://log.invalid/api/ping", requestOptions{Method: http.MethodGet})
	var requestErr *RequestError
	if !errors.As(err, &requestErr) || strings.Contains(requestErr.UpstreamMessage, echoed) || strings.Contains(captured.String(), echoed) {
		t.Fatalf("泄露了响应里的凭据：err=%v log=%s", err, captured.String())
	}
}

// data.token 也是响应里常见的凭据字段；普通的非 2xx 响应同样要遮盖，不能通过 UpstreamMessage 显示到页面上。
func TestRejectionMessageRedactsResponseTokenOnHTTPErrorStatus(t *testing.T) {
	const echoed = "fixture-short"
	client := NewHTTPClient(&http.Client{Transport: c5ImportTransport(func(r *http.Request) (*http.Response, error) {
		return c5ImportResponse(r, http.StatusForbidden, map[string]any{"message": "凭据 " + echoed + " 已停用", "data": map[string]any{"token": echoed}})
	})})
	_, err := client.requestJSONWithContext(context.Background(), "https://log.invalid/api/ping", requestOptions{Method: http.MethodGet})
	var requestErr *RequestError
	if !errors.As(err, &requestErr) || requestErr.UpstreamMessage == "" || strings.Contains(requestErr.UpstreamMessage, echoed) {
		t.Fatalf("非 2xx 响应的提示泄露了凭据：err=%v", err)
	}
}

// 响应字段名的大小写和写法不固定（apiKey、api-token、Secret 等）：只要看起来是凭据，提示里的原值就要遮盖。
func TestRejectionMessageRedactsResponseCredentialsWithAnyFieldSpelling(t *testing.T) {
	for _, field := range []string{"apiKey", "api-token", "Secret", "access_key", "clientSecret"} {
		t.Run(field, func(t *testing.T) {
			const echoed = "sk-fixture9"
			var captured bytes.Buffer
			previous := log.Writer()
			log.SetOutput(&captured)
			t.Cleanup(func() { log.SetOutput(previous) })
			client := NewHTTPClient(&http.Client{Transport: c5ImportTransport(func(r *http.Request) (*http.Response, error) {
				return c5ImportResponse(r, http.StatusOK, map[string]any{"success": false, "message": "凭据 " + echoed + " 已停用", "data": map[string]any{field: echoed}})
			})})
			_, err := client.requestJSONWithContext(context.Background(), "https://log.invalid/api/ping", requestOptions{Method: http.MethodGet})
			var requestErr *RequestError
			if !errors.As(err, &requestErr) || strings.Contains(requestErr.UpstreamMessage, echoed) || strings.Contains(captured.String(), echoed) {
				t.Fatalf("泄露了 %s：err=%v log=%s", field, err, captured.String())
			}
		})
	}
}

// Authorization 字段值是 “Bearer 令牌” 时，提示里单独出现的令牌也要遮盖。
func TestRejectionMessageRedactsBareTokenFromAuthorizationField(t *testing.T) {
	const bare = "fixture-bearer9"
	var captured bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&captured)
	t.Cleanup(func() { log.SetOutput(previous) })
	client := NewHTTPClient(&http.Client{Transport: c5ImportTransport(func(r *http.Request) (*http.Response, error) {
		return c5ImportResponse(r, http.StatusOK, map[string]any{"success": false, "message": "凭据 " + bare + " 已停用", "data": map[string]any{"Authorization": "Bearer " + bare}})
	})})
	_, err := client.requestJSONWithContext(context.Background(), "https://log.invalid/api/ping", requestOptions{Method: http.MethodGet})
	var requestErr *RequestError
	if !errors.As(err, &requestErr) || strings.Contains(requestErr.UpstreamMessage, bare) || strings.Contains(captured.String(), bare) {
		t.Fatalf("泄露了令牌：err=%v log=%s", err, captured.String())
	}
}

// 导入诊断的提示只用于页面短期展示：不写进共享日志，字段名不被宽泛遮盖。
func TestImportDiagnosticsRejectionIsNotLoggedAndKeepsFieldNames(t *testing.T) {
	var captured bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&captured)
	t.Cleanup(func() { log.SetOutput(previous) })
	client := NewHTTPClient(&http.Client{Transport: c5ImportTransport(func(r *http.Request) (*http.Response, error) {
		return c5ImportResponse(r, http.StatusOK, map[string]any{"success": false, "message": `request field "priority" does not exist`, "error": map[string]any{"fieldKey": "priority"}})
	})})
	_, err := client.requestJSONWithContext(context.Background(), "https://log.invalid/api/ping", requestOptions{Method: http.MethodGet, ImportDiagnostics: true})
	var requestErr *RequestError
	if !errors.As(err, &requestErr) || !strings.Contains(requestErr.UpstreamMessage, `"priority"`) || strings.Contains(captured.String(), "message=") {
		t.Fatalf("导入诊断应保留字段名且不进日志：err=%v log=%s", err, captured.String())
	}
}

// 提示里直接写出的 “Bearer 令牌”（响应里没有对应的凭据字段）也要遮盖，哪怕令牌很短。
func TestRejectionMessageRedactsInlineBearerToken(t *testing.T) {
	const short = "fixture-short9"
	output := rejectionLog(t, map[string]any{"success": false, "message": "Authorization: Bearer " + short + " 已停用"}, requestOptions{})
	if !strings.Contains(output, "message=") || strings.Contains(output, short) {
		t.Fatalf("日志泄露了令牌：%s", output)
	}
}

// Bearer 和令牌之间夹着制表符也要遮盖；“Basic authentication required” 这类普通提示不能被误遮。
func TestRejectionMessageRedactsTabSeparatedBearerButKeepsPlainBasicHint(t *testing.T) {
	const short = "fixture-short9"
	output := rejectionLog(t, map[string]any{"success": false, "message": "Bearer\t" + short + " 已停用"}, requestOptions{})
	if !strings.Contains(output, "message=") || strings.Contains(output, short) {
		t.Fatalf("日志泄露了令牌：%s", output)
	}
	output = rejectionLog(t, map[string]any{"success": false, "message": "Basic authentication required"}, requestOptions{})
	if !strings.Contains(output, "Basic authentication required") {
		t.Fatalf("普通提示被误遮：%s", output)
	}
}

// Authorization: Basic 后面的 Base64 凭据要遮盖；不含数字和符号的普通英文提示不误遮。
func TestRejectionMessageRedactsBasicCredential(t *testing.T) {
	const encoded = "ZGVtbzpwd2Q="
	output := rejectionLog(t, map[string]any{"success": false, "message": "Authorization: Basic " + encoded + " 已拒绝"}, requestOptions{})
	if !strings.Contains(output, "message=") || strings.Contains(output, encoded) {
		t.Fatalf("日志泄露了 Basic 凭据：%s", output)
	}
	// 前面有 Authorization 标签时，值再短、带引号也要遮盖。
	for _, message := range []string{`Authorization: Basic YTpi rejected`, `Authorization: "Basic ZGVtbzphYmNk" rejected`, `rejected header {"Authorization":"Basic YTpi"}`} {
		output = rejectionLog(t, map[string]any{"success": false, "message": message}, requestOptions{})
		if strings.Contains(output, "YTpi") || strings.Contains(output, "ZGVtbzphYmNk") {
			t.Fatalf("日志泄露了带标签的 Basic 凭据（%s）：%s", message, output)
		}
	}
	// 纯字母、没有填充的 Base64 值，前面有 Authorization 标签时也要遮盖。
	const lettersOnly = "dXNlcnBhc3N3b3Jk"
	output = rejectionLog(t, map[string]any{"success": false, "message": "Authorization: Basic " + lettersOnly + " 已拒绝"}, requestOptions{})
	if strings.Contains(output, lettersOnly) {
		t.Fatalf("日志泄露了纯字母的 Basic 凭据：%s", output)
	}
	output = rejectionLog(t, map[string]any{"success": false, "message": "Basic authentication required"}, requestOptions{})
	if !strings.Contains(output, "Basic authentication required") {
		t.Fatalf("普通提示被误遮：%s", output)
	}
}

// 错误原话里带引号的字段名（"X-API-Key":"值"）也要遮盖值。
func TestRejectionMessageRedactsQuotedFieldNamesInText(t *testing.T) {
	const key = "sk-fixture9"
	output := rejectionLog(t, map[string]any{"success": false, "message": `rejected header {"X-API-Key":"` + key + `"}`}, requestOptions{})
	if !strings.Contains(output, "message=") || strings.Contains(output, key) {
		t.Fatalf("日志泄露了带引号字段的值：%s", output)
	}
}

// 错误原话里的 Cookie 有多项时整条都要遮盖，带空格的引号值（密码）也要整段遮盖。
func TestRejectionMessageRedactsWholeCookieAndQuotedValuesWithSpaces(t *testing.T) {
	for _, tc := range []struct{ message, secret string }{
		{`rejected header {"Cookie":"theme=dark; sid=fixture-session9"}`, "fixture-session9"},
		{`rejected Cookie: theme=dark; sid=fixture-session9; lang=zh`, "fixture-session9"},
		{`rejected cookie=theme=dark;sid=fixture-session9`, "fixture-session9"},
		{`rejected {"password":"my fixture pass9"}`, "pass9"},
		{`rejected header {"Cookie":"theme=\"dark\"; sid=fixture-session9"}`, "fixture-session9"},
		{`rejected {"password":"my \"fixture pass9"}`, "pass9"},
	} {
		output := rejectionLog(t, map[string]any{"success": false, "message": tc.message}, requestOptions{})
		if !strings.Contains(output, "message=") || strings.Contains(output, tc.secret) {
			t.Fatalf("日志泄露了 %q：%s", tc.secret, output)
		}
	}
}

// 见到凭据标记就从标记处起隐藏后面的原话；标记前面的原话保留，页面上还能看到它。
func TestSafeUpstreamMessageKeepsTextBeforeCredentialMarker(t *testing.T) {
	got := safeUpstreamMessage("会话已失效，Cookie: theme=dark; sid=fixture-session9; expired")
	if !strings.Contains(got, "会话已失效") || strings.Contains(got, "theme=dark") || strings.Contains(got, "fixture-session9") || strings.Contains(got, "expired") {
		t.Fatalf("标记前的原话应保留、标记起的整段应隐藏：%q", got)
	}
}

// 一个凭据可以写成很多样子（引号、转义、空格、多个参数、Bearer / Basic）：从标记起整段隐藏，一个字符都不留。
func TestSafeUpstreamMessageCredentialShapes(t *testing.T) {
	for _, tc := range []struct {
		name, message string
		gone, kept    []string
	}{
		{"方案名后接 密码=带空格的引号值", `rejected: Authorization: demo-token password="demo pass9"; more`, []string{"pass9", "demo-token", "more"}, []string{"rejected"}},
		{"没有引号的带空格密码", `Authorization: demo-token password=demo pass9; rejected`, []string{"pass9", "demo-token", "rejected"}, nil},
		{"Digest 多个参数，等号两侧带空格", `Authorization: Digest username = "demo", nonce = "fixture9", response = "signature9"; expired`, []string{"fixture9", "signature9", "expired"}, nil},
		{"Bearer 外面带引号", `Authorization: "Bearer demo-token" 已停用`, []string{"demo-token", "已停用"}, nil},
		{"密码值里夹着 Bearer", `password="synthetic phrase Bearer demo-token"; rejected`, []string{"phrase", "demo-token"}, nil},
		{"只含字母的 Basic，没有标签", `rejected Basic ZGVtbzphYmNE; later`, []string{"ZGVtbzphYmNE", "later"}, []string{"rejected"}},
		{"首字母大写的 4 位 Basic 值", `rejected Basic Yjph; later`, []string{"Yjph"}, []string{"rejected"}},
		{"带连字符的标识（模型名）不是凭据", `当前套餐不支持 claude-sonnet-4-5-20250929，请切换模型`, nil, []string{"claude-sonnet-4-5-20250929", "请切换模型"}},
		{"24 位以上的连续字母数字仍遮盖", `rejected abcdefghijklmnopqrstuvwx9`, []string{"abcdefghijklmnopqrstuvwx9"}, []string{"rejected"}},
		{"带 = 填充的 Basic 值", `拒绝，Basic bjphbng=`, []string{"bjphbng"}, []string{"拒绝"}},
		{"控制字符拆开的标签，前面还有查询符", "参数无效 ?pass\u0000word=demo pass9", []string{"pass9", "demo"}, []string{"参数无效"}},
		{"词内的 key 不是标签", `区域 Turkey: 暂不开放`, nil, []string{"区域 Turkey: 暂不开放"}},
		{"复合标签仍是标签", `bad apiKey=abc1 and more; x-api-key: abc2; access_token=abc3`, []string{"abc1", "abc2", "abc3"}, []string{"bad"}},
		{"Basic 值是 URL-safe Base64", `拒绝 Basic bjphbng_ later`, []string{"bjphbng_"}, []string{"拒绝"}},
		{"Bearer 后面是不换行空格", "拒绝 Bearer\u00a0blue9 later", []string{"blue9"}, []string{"拒绝"}},
		{"标签前的分隔符要保留", `账号已停用。password=demo9`, []string{"demo9"}, []string{"账号已停用。"}},
		{"逗号也要保留", `拒绝，password=demo blue9`, []string{"blue9", "demo"}, []string{"拒绝，"}},
		{"标记落在地址的用户信息里", `拒绝 https://demo9-token=blue7@upstream.invalid/ later`, []string{"demo9", "blue7", "upstream", "later"}, []string{"拒绝"}},
		{"全角冒号的标签", `登录失败，密码：fixture9`, []string{"fixture9"}, []string{"登录失败，"}},
		{"反引号包住的 Basic 值", "登录失败，Basic `ZGVtbzphYmNk` later", []string{"ZGVtbzphYmNk", "later"}, []string{"登录失败，"}},
		{"普通英文提示不误遮", `Basic authentication required, Cookie policy updated, key not found`, nil, []string{"Basic authentication required", "Cookie policy updated", "key not found"}},
	} {
		got := safeUpstreamMessage(tc.message)
		for _, secret := range tc.gone {
			if strings.Contains(got, secret) {
				t.Fatalf("%s：泄露了 %q：%q", tc.name, secret, got)
			}
		}
		for _, text := range tc.kept {
			if !strings.Contains(got, text) {
				t.Fatalf("%s：应保留 %q：%q", tc.name, text, got)
			}
		}
	}
}

// 响应字段里的短值是请求凭据的前缀时，请求凭据仍要整段遮盖：长的先换。
func TestRejectionMessageReplacesLongerSecretBeforeItsPrefix(t *testing.T) {
	const token = "fixture-secret9"
	body := map[string]any{"success": false, "message": "rejected " + token, "data": map[string]any{"key": "fixture"}}
	output := rejectionLog(t, body, requestOptions{AccessToken: token})
	if !strings.Contains(output, "message=") || strings.Contains(output, "secret9") || strings.Contains(output, "fixture") {
		t.Fatalf("日志泄露了请求凭据的后半段：%s", output)
	}
}

// 响应里的短值（这里是 pass）会把原话里的 password= 改成 [已遮盖]word=：标记要在替换之前先认出来，后面的值才不会留下。
func TestRejectionMessageHidesCredentialWhenResponseValueSplitsTheLabel(t *testing.T) {
	body := map[string]any{"success": false, "message": "拒绝，password=demo blue9", "data": map[string]any{"key": "pass"}}
	output := rejectionLog(t, body, requestOptions{})
	if !strings.Contains(output, "拒绝") || strings.Contains(output, "blue9") || strings.Contains(output, "demo") {
		t.Fatalf("日志泄露了凭据：%s", output)
	}
}

// token_type 给的是认证方式，不是凭据：原话里的 bearer 要保留，用户要照着办。
func TestRejectionMessageKeepsAuthSchemeNamedByTokenType(t *testing.T) {
	body := map[string]any{"success": false, "message": "请求只支持 bearer", "error": map[string]any{"token_type": "bearer"}}
	output := rejectionLog(t, body, requestOptions{})
	if !strings.Contains(output, "请求只支持 bearer") {
		t.Fatalf("认证方式被遮掉了：%s", output)
	}
}

// 导入诊断也要按长短一起替换：响应里的短值 fixture 不能先把请求里的 fixture-secret9 拆开。
func TestImportDiagnosticMessageReplacesLongerRequestSecretFirst(t *testing.T) {
	record := map[string]any{"success": false, "message": "拒绝，fixture-secret9", "data": map[string]any{"key": "fixture"}}
	got := safeImportResponseMessage(record, requestOptions{errorRedactions: []string{"fixture-secret9"}})
	if strings.Contains(got, "secret9") || strings.Contains(got, "fixture") {
		t.Fatalf("导入提示泄露了请求凭据的尾段：%q", got)
	}
}

// 请求里带的凭据：回显时原样出现要整段遮盖，哪怕凭据里有制表符，或者自己含有 -key= 这样的标签样子。
func TestSafeUpstreamMessageReplacesKnownSecretsContainingTabsAndLabels(t *testing.T) {
	for _, secret := range []string{"red\tblue9", "red-key=blue9"} {
		got := safeUpstreamMessage("登录被拒绝，"+secret+" 无效", secret)
		if strings.Contains(got, "blue9") || strings.Contains(got, "red") || !strings.Contains(got, "登录被拒绝") {
			t.Fatalf("凭据 %q 没有被整段遮盖：%q", secret, got)
		}
	}
}

// 响应里带回的 token_status 这类字段是状态，不是凭据：原话里的 expired 要保留。
func TestRejectionMessageKeepsReasonNamedByTokenStatus(t *testing.T) {
	body := map[string]any{"success": false, "message": "Session expired, sign in again", "error": map[string]any{"token_status": "expired"}}
	output := rejectionLog(t, body, requestOptions{})
	if !strings.Contains(output, "Session expired, sign in again") {
		t.Fatalf("原因被遮掉了：%s", output)
	}
}

// 已知凭据值的替换不能改变“哪里是标记”：标记在原话上认，凭据值只换截断位置之前的部分。
func TestSafeUpstreamMessageKnownSecretsDoNotChangeMarkers(t *testing.T) {
	for _, tc := range []struct {
		name, message string
		secrets       []string
		gone, kept    []string
	}{
		{"凭据值横跨标签前的空格", "拒绝, password=demo blue9", []string{" pass"}, []string{"blue9", "demo"}, []string{"拒绝,"}},
		{"凭据值就是 Bearer", "拒绝 Bearer blue9", []string{"Bearer"}, []string{"blue9"}, []string{"拒绝"}},
		{"凭据值替换后拼出看似标签的文字", "Region Turkey: please sign in again", []string{"Tur"}, nil, []string{"please sign in again"}},
		{"两个已知凭据部分重叠", "拒绝，orange6blue9green7 无效", []string{"blue9green7", "orange6blue9"}, []string{"green7", "blue9", "orange6"}, []string{"拒绝，", "无效"}},
	} {
		got := safeUpstreamMessage(tc.message, tc.secrets...)
		for _, secret := range tc.gone {
			if strings.Contains(got, secret) {
				t.Fatalf("%s：泄露了 %q：%q", tc.name, secret, got)
			}
		}
		for _, text := range tc.kept {
			if !strings.Contains(got, text) {
				t.Fatalf("%s：应保留 %q：%q", tc.name, text, got)
			}
		}
	}
}

// 响应里的 authorization 值，方案名和值之间可以是任意空白；字段名按“词”判断，不按子串。
func TestRejectionMessageResponseFieldNamesAndSchemeWhitespace(t *testing.T) {
	for _, tc := range []struct {
		name       string
		error      map[string]any
		message    string
		gone, kept string
	}{
		{"不换行空格分隔的 Bearer 值", map[string]any{"authorization": "Bearer fixture9"}, "凭据 fixture9 已失效", "fixture9", "已失效"},
		{"account 里的 count 不是 count", map[string]any{"account_api_key": "blue9"}, "账号凭据 blue9 已失效", "blue9", "已失效"},
		{"status_api_key 是 API Key，不是状态", map[string]any{"status_api_key": "fixture9"}, "状态接口凭据 fixture9 已失效", "fixture9", "已失效"},
		{"account_passwd 是密码", map[string]any{"account_passwd": "fixture9"}, "账号密码 fixture9 已失效", "fixture9", "已失效"},
		{"sessionCookie 里单独回显会话值", map[string]any{"sessionCookie": "sid=fixture9; theme=dark"}, "会话 fixture9 已失效", "fixture9", "已失效"},
		{"cookie_policy 是说明不是凭据", map[string]any{"cookie_policy": "SameSite"}, "Cookie policy requires SameSite", "", "Cookie policy requires SameSite"},
	} {
		output := rejectionLog(t, map[string]any{"success": false, "message": tc.message, "error": tc.error}, requestOptions{})
		if tc.gone != "" && strings.Contains(output, tc.gone) {
			t.Fatalf("%s：泄露了 %q：%s", tc.name, tc.gone, output)
		}
		if !strings.Contains(output, tc.kept) {
			t.Fatalf("%s：应保留 %q：%s", tc.name, tc.kept, output)
		}
	}
}

// 同一条原话先后脱敏两次（HTTP 客户端一次，续期失败处理一次）：第一次留下的占位符不能让第二次认出新标记。
func TestSafeUpstreamMessageIsStableWhenAppliedTwice(t *testing.T) {
	first := safeUpstreamMessage("Region Turkey: please sign in again", "Tur")
	second := safeUpstreamMessage(first)
	if !strings.Contains(first, "please sign in again") || second != first {
		t.Fatalf("第二次脱敏改变了结果：%q → %q", first, second)
	}
	hidden := safeUpstreamMessage("拒绝 password=demo9 later")
	if again := safeUpstreamMessage(hidden); again != hidden {
		t.Fatalf("已遮盖的结果再脱敏不应变化：%q → %q", hidden, again)
	}
}

// 响应里 Cookie 值带引号（sid="blue7"）时，原话里回显的是不带引号的 blue7。
func TestRejectionMessageHidesQuotedCookieValueEchoedWithoutQuotes(t *testing.T) {
	body := map[string]any{"success": false, "message": "会话 blue7 已过期", "error": map[string]any{"sessionCookie": `sid="blue7"; theme=dark`}}
	output := rejectionLog(t, body, requestOptions{})
	if strings.Contains(output, "blue7") || !strings.Contains(output, "已过期") {
		t.Fatalf("带引号的 Cookie 值没有遮盖：%s", output)
	}
}

// 请求里的 Cookie 值带引号（New API 登录返回 Set-Cookie: sid="blue7"）：原话里回显不带引号的 blue7 也要遮盖。
func TestRejectionMessageHidesQuotedRequestCookieValueEchoedWithoutQuotes(t *testing.T) {
	body := map[string]any{"success": false, "message": "会话 blue7 已过期"}
	output := rejectionLog(t, body, requestOptions{Cookie: `sid="blue7"`})
	if strings.Contains(output, "blue7") || !strings.Contains(output, "已过期") {
		t.Fatalf("请求 Cookie 的无引号回显泄露了：%s", output)
	}
}

// 响应的 error.credentials 里带回的凭据，和 data.credentials 一样要收集。
func TestRejectionMessageCollectsErrorCredentials(t *testing.T) {
	body := map[string]any{"success": false, "message": "会话 blue7 已过期", "error": map[string]any{"credentials": map[string]any{"access_token": "blue7"}}}
	output := rejectionLog(t, body, requestOptions{})
	if strings.Contains(output, "blue7") || !strings.Contains(output, "已过期") {
		t.Fatalf("error.credentials 里的凭据泄露了：%s", output)
	}
}

// 响应顶层的 credentials 对象、导入诊断里 error.credentials 带回的凭据，都要收集。
func TestRejectionMessageCollectsTopLevelAndImportErrorCredentials(t *testing.T) {
	body := map[string]any{"success": false, "message": "会话 fixture9 已过期", "credentials": map[string]any{"access_token": "fixture9"}}
	output := rejectionLog(t, body, requestOptions{})
	if strings.Contains(output, "fixture9") || !strings.Contains(output, "已过期") {
		t.Fatalf("顶层 credentials 里的凭据泄露了：%s", output)
	}
	record := map[string]any{"success": false, "error": map[string]any{"message": "会话 fixture9 已过期", "credentials": map[string]any{"access_token": "fixture9"}}}
	if got := safeImportResponseMessage(record, requestOptions{}); strings.Contains(got, "fixture9") {
		t.Fatalf("导入诊断漏收 error.credentials：%q", got)
	}
}

// 导入诊断里响应 Cookie 的会话值带引号时，原话里不带引号的回显也要遮盖。
func TestImportDiagnosticMessageHidesQuotedCookieValueEchoedWithoutQuotes(t *testing.T) {
	record := map[string]any{"success": false, "error": map[string]any{"message": "会话 fixture9 已过期", "credentials": map[string]any{"cookie": `sid="fixture9"; theme=dark`}}}
	if got := safeImportResponseMessage(record, requestOptions{}); strings.Contains(got, "fixture9") {
		t.Fatalf("导入诊断泄露了 Cookie 里的会话值：%q", got)
	}
}

// 响应凭据字段名写成驼峰（apiKey）也要收集。
func TestImportDiagnosticMessageHidesCamelCaseCredentialField(t *testing.T) {
	record := map[string]any{"success": false, "error": map[string]any{"message": "请求被拒绝，请检查 demo-f4x9Z 后重试", "credentials": map[string]any{"apiKey": "demo-f4x9Z"}}}
	if got := safeImportResponseMessage(record, requestOptions{}); strings.Contains(got, "demo-f4x9Z") {
		t.Fatalf("驼峰字段名里的凭据泄露了：%q", got)
	}
}

// 站点地址里写了用户名和密码时，对端回显密码，日志里不能出现。
func TestRejectionMessageHidesPasswordInSiteURL(t *testing.T) {
	var captured bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&captured)
	t.Cleanup(func() { log.SetOutput(previous) })
	client := NewHTTPClient(&http.Client{Transport: c5ImportTransport(func(r *http.Request) (*http.Response, error) {
		return c5ImportResponse(r, http.StatusOK, map[string]any{"success": false, "message": "入口认证失败，请检查 demo-pw72 后重试"})
	})})
	_, err := client.requestJSONWithContext(context.Background(), "https://fixture-user:demo-pw72@upstream.invalid/api/ping", requestOptions{Method: http.MethodGet})
	var requestErr *RequestError
	if !errors.As(err, &requestErr) {
		t.Fatalf("应返回 RequestError：%v", err)
	}
	if strings.Contains(requestErr.UpstreamMessage, "demo-pw72") || strings.Contains(captured.String(), "demo-pw72") {
		t.Fatalf("站点地址里的密码泄露了：%q / %s", requestErr.UpstreamMessage, captured.String())
	}
	if !strings.Contains(requestErr.UpstreamMessage, "入口认证失败") {
		t.Fatalf("标记前的原话应保留：%q", requestErr.UpstreamMessage)
	}
}

// 导入诊断：credentials 对象里的字段名按宽规则认（clientSecret 等）。
func TestImportDiagnosticMessageHidesClientSecretInCredentialsObject(t *testing.T) {
	record := map[string]any{"success": false, "error": map[string]any{"message": "主站拒绝导入，请检查 demo-f4x9Z 后重试", "credentials": map[string]any{"clientSecret": "demo-f4x9Z"}}}
	if got := safeImportResponseMessage(record, requestOptions{}); strings.Contains(got, "demo-f4x9Z") {
		t.Fatalf("clientSecret 泄露了：%q", got)
	}
}

// 导入请求体里的站点地址带用户名和密码（base_url）：对端回显密码时，诊断里不能出现。
func TestImportDiagnosticMessageHidesPasswordInRequestBodyURL(t *testing.T) {
	options := requestOptions{Body: map[string]any{"base_url": "https://demo-user9:fixture-pw9@source.invalid", "nested": map[string]any{"api_url": "https://u2:fixture-pw8@x.invalid"}}}
	for _, secret := range []string{"fixture-pw9", "fixture-pw8"} {
		got := safeRequestMessage("校验失败，请检查 "+secret+" 后重试", options)
		if strings.Contains(got, secret) || !strings.Contains(got, "校验失败") {
			t.Fatalf("请求体地址里的密码 %s 泄露，或标记前的原话丢了：%q", secret, got)
		}
	}
}

// 响应的 error.session_id 带回的会话值，普通业务拒绝的日志里不能出现。
func TestRejectionMessageHidesSessionIDField(t *testing.T) {
	output := rejectionLog(t, map[string]any{"success": false, "message": "会话 fixture-sid9 已过期", "error": map[string]any{"session_id": "fixture-sid9"}}, requestOptions{})
	if strings.Contains(output, "fixture-sid9") || !strings.Contains(output, "已过期") {
		t.Fatalf("session_id 泄露了：%s", output)
	}
}

// 导入响应把 clientSecret 直接放在 data 里。
func TestImportDiagnosticMessageHidesClientSecretInData(t *testing.T) {
	record := map[string]any{"success": false, "message": "校验失败，请检查 fixture-cs9 后重试", "data": map[string]any{"clientSecret": "fixture-cs9"}}
	if got := safeImportResponseMessage(record, requestOptions{}); strings.Contains(got, "fixture-cs9") || !strings.Contains(got, "校验失败") {
		t.Fatalf("data.clientSecret 泄露，或标记前的原话丢了：%q", got)
	}
}

// 请求体里的站点地址密码带百分号编码：请求体原样发出，对端回显的也是编码后的写法。
func TestImportDiagnosticMessageHidesPercentEncodedPasswordInBodyURL(t *testing.T) {
	options := requestOptions{Body: map[string]any{"base_url": "https://ops:blue%40p9@source.invalid"}}
	for _, echoed := range []string{"blue%40p9", "blue@p9"} {
		if got := safeRequestMessage("请核对地址中的 "+echoed+" 是否有效", options); strings.Contains(got, echoed) || !strings.Contains(got, "请核对地址中的") {
			t.Fatalf("地址里的密码 %s 泄露，或标记前的原话丢了：%q", echoed, got)
		}
	}
}

// 站点地址带用户名和密码时，Go 发出的是 Basic base64(用户名:密码)；对端回显这个值时也要遮盖。用户名本身不是凭据，普通词要保留。
func TestRejectionMessageHidesBasicValueGeneratedFromSiteURL(t *testing.T) {
	var captured bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&captured)
	t.Cleanup(func() { log.SetOutput(previous) })
	client := NewHTTPClient(&http.Client{Transport: c5ImportTransport(func(r *http.Request) (*http.Response, error) {
		return c5ImportResponse(r, http.StatusOK, map[string]any{"success": false, "message": "入口认证失败，请核对凭据 b3BzOnB3OQ== 是否有效；Please ask an ops to approve this account."})
	})})
	_, err := client.requestJSONWithContext(context.Background(), "https://ops:pw9@upstream.invalid/api/ping", requestOptions{Method: http.MethodGet})
	var requestErr *RequestError
	if !errors.As(err, &requestErr) {
		t.Fatalf("应返回 RequestError：%v", err)
	}
	if strings.Contains(requestErr.UpstreamMessage, "b3BzOnB3OQ") || strings.Contains(captured.String(), "b3BzOnB3OQ") || !strings.Contains(requestErr.UpstreamMessage, "入口认证失败") {
		t.Fatalf("Basic 值泄露，或标记前的原话丢了：%q", requestErr.UpstreamMessage)
	}
}

func TestRejectionMessageKeepsPlainWordThatEqualsSiteURLUsername(t *testing.T) {
	var secrets = urlTextSecrets("https://admin:pw9@upstream.invalid")
	got := safeUpstreamMessage("Please ask an admin to approve this account.", secrets...)
	if !strings.Contains(got, "ask an admin to approve") {
		t.Fatalf("用户名只是普通词，不应遮盖：%q", got)
	}
	if strings.Contains(safeUpstreamMessage("密码是 pw9 请核对", secrets...), "pw9") {
		t.Fatal("地址里的密码应遮盖")
	}
}

// 响应 authorization 字段的令牌带引号：原话里回显的是不带引号的值。
func TestRejectionMessageHidesQuotedAuthorizationTokenEchoedBare(t *testing.T) {
	output := rejectionLog(t, map[string]any{"success": false, "message": "会话 fixture9 已失效", "data": map[string]any{"authorization": `Bearer "fixture9"`}}, requestOptions{})
	if strings.Contains(output, "fixture9") || !strings.Contains(output, "已失效") {
		t.Fatalf("带引号的令牌泄露了：%s", output)
	}
	record := map[string]any{"success": false, "message": "会话 fixture9 已失效", "data": map[string]any{"authorization": `Bearer "fixture9"`}}
	if got := safeImportResponseMessage(record, requestOptions{}); strings.Contains(got, "fixture9") {
		t.Fatalf("导入诊断里带引号的令牌泄露了：%q", got)
	}
}

// 站点地址只有用户名（https://ops@host）：Go 发出的 Basic 值是 base64("ops:")，对端回显时也要遮盖。
func TestRejectionMessageHidesBasicValueForUsernameOnlySiteURL(t *testing.T) {
	var captured bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&captured)
	t.Cleanup(func() { log.SetOutput(previous) })
	client := NewHTTPClient(&http.Client{Transport: c5ImportTransport(func(r *http.Request) (*http.Response, error) {
		return c5ImportResponse(r, http.StatusOK, map[string]any{"success": false, "message": "入口认证失败，请核对 b3BzOg== 是否有效"})
	})})
	_, err := client.requestJSONWithContext(context.Background(), "https://ops@upstream.invalid/api/ping", requestOptions{Method: http.MethodGet})
	var requestErr *RequestError
	if !errors.As(err, &requestErr) {
		t.Fatalf("应返回 RequestError：%v", err)
	}
	if strings.Contains(requestErr.UpstreamMessage, "b3BzOg") || strings.Contains(captured.String(), "b3BzOg") || !strings.Contains(requestErr.UpstreamMessage, "入口认证失败") {
		t.Fatalf("Basic 值泄露，或标记前的原话丢了：%q", requestErr.UpstreamMessage)
	}
}

// 响应字段里的值用全角引号包着：原话里回显的是不带引号的值。
func TestRejectionMessageHidesFullWidthQuotedResponseValues(t *testing.T) {
	for name, data := range map[string]map[string]any{
		"authorization": {"authorization": "Bearer ＂fixture9＂"},
		"cookie":        {"cookie": "sid=＂fixture9＂; theme=dark"},
	} {
		output := rejectionLog(t, map[string]any{"success": false, "message": "会话 fixture9 已失效，请重新登录", "data": data}, requestOptions{})
		if strings.Contains(output, "fixture9") || !strings.Contains(output, "已失效") {
			t.Fatalf("%s：全角引号里的值泄露了：%s", name, output)
		}
	}
}

// Cookie 里等号后面有空格再接引号（sid= ＂abc＂）：值前后的空白和引号都要去掉再比对。
func TestRejectionMessageHidesCookieValueWithSpaceBeforeQuote(t *testing.T) {
	output := rejectionLog(t, map[string]any{"success": false, "message": "会话 fixture9 已失效，请重新登录", "data": map[string]any{"cookie": "sid= ＂fixture9＂; theme=dark"}}, requestOptions{})
	if strings.Contains(output, "fixture9") || !strings.Contains(output, "已失效") {
		t.Fatalf("等号后有空格的 Cookie 值泄露了：%s", output)
	}
}

// 值本身以引号字符结尾（Cookie 里的 demo9'），或值里有连续空格（Authorization 里的 demo  token9）：
// 原话里回显的是原样的值，不能因为剥引号、合并空格而匹配不上或留下半截。
func TestRejectionMessageHidesValuesWithQuoteSuffixAndInnerSpaces(t *testing.T) {
	for name, tc := range map[string]struct {
		data    map[string]any
		message string
		secret  string
	}{
		"cookie 值以引号结尾":         {map[string]any{"cookie": `sid="demo9'"`}, "会话 demo9' 已失效", "demo9"},
		"authorization 值里有两个空格": {map[string]any{"authorization": `Bearer "demo  token9"`}, "会话 demo  token9 已失效", "token9"},
	} {
		output := rejectionLog(t, map[string]any{"success": false, "message": tc.message, "data": tc.data}, requestOptions{})
		if strings.Contains(output, tc.secret) || strings.Contains(output, "demo9'") || strings.Contains(output, "已遮盖]'") || !strings.Contains(output, "已失效") {
			t.Fatalf("%s：泄露或留下半截：%s", name, output)
		}
	}
}

// 响应里 token、key、password 这类普通凭据字段的值带引号（"\"abc\""）：原话里回显的是不带引号的值。
func TestRejectionMessageHidesQuotedPlainCredentialFieldValues(t *testing.T) {
	for _, field := range []string{"token", "password", "api_key", "secret_value"} {
		output := rejectionLog(t, map[string]any{"success": false, "message": "会话 fixture9 已失效", "data": map[string]any{field: `"fixture9"`}}, requestOptions{})
		if strings.Contains(output, "fixture9") || !strings.Contains(output, "已失效") {
			t.Fatalf("%s：带引号的值泄露了：%s", field, output)
		}
	}
}

// 整个 Authorization 字段值被引号包住（"Bearer abc"）：方案名和令牌都要认出来。
func TestRejectionMessageHidesWholeQuotedAuthorizationValue(t *testing.T) {
	output := rejectionLog(t, map[string]any{"success": false, "message": "会话 fixture9 已过期", "data": map[string]any{"authorization": `"Bearer fixture9"`}}, requestOptions{})
	if strings.Contains(output, "fixture9") || !strings.Contains(output, "已过期") {
		t.Fatalf("整体带引号的 Authorization 泄露了：%s", output)
	}
}

// 两层引号之间有空格（" 'Bearer abc' "）：反复去掉两侧的引号和空白后再认方案名。
func TestRejectionMessageHidesAuthorizationWithInterleavedQuotesAndSpaces(t *testing.T) {
	output := rejectionLog(t, map[string]any{"success": false, "message": "会话 fixture9 已过期", "data": map[string]any{"authorization": `" 'Bearer fixture9' "`}}, requestOptions{})
	if strings.Contains(output, "fixture9") || !strings.Contains(output, "已过期") {
		t.Fatalf("引号和空白交错的 Authorization 泄露了：%s", output)
	}
}

// 凭据值两侧有零宽字符（"​\"abc\"​"）：先去掉不可见字符，再剥引号。
func TestRejectionMessageHidesCredentialWithZeroWidthWrappedQuotes(t *testing.T) {
	output := rejectionLog(t, map[string]any{"success": false, "message": "会话 fixture9 已失效", "data": map[string]any{"api_key": "​\"fixture9\"​"}}, requestOptions{})
	if strings.Contains(output, "fixture9") || !strings.Contains(output, "已失效") {
		t.Fatalf("零宽字符包着的凭据泄露了：%s", output)
	}
}

// 登录返回的令牌末尾带空格：Go 写请求头时去掉空白，实际发出的是去掉空白的值；上游回显的也是它。
func TestRejectionMessageHidesSentTokenWithTrailingSpace(t *testing.T) {
	got := safeRequestMessage("令牌 fixture9。请重新登录", requestOptions{AccessToken: "fixture9 "})
	if strings.Contains(got, "fixture9") || !strings.Contains(got, "请重新登录") {
		t.Fatalf("末尾带空格的令牌泄露了：%q", got)
	}
}

// 主站把原因写在 error 对象里（{"error":{"message":…}}）：HTTP 失败和 success=false 两条路径都要取到，并脱敏；
// 顶层带着空的 message（空串、空白、只有零宽字符）时也一样。
func TestNestedErrorMessageIsKeptAndSanitized(t *testing.T) {
	nested := map[string]any{"message": "分组统计正在维护，请稍后再读；password=fixture9"}
	cases := []struct {
		name    string
		status  int
		top     any
		success bool
	}{
		{"403 没有顶层 message", http.StatusForbidden, nil, false},
		{"200 success=false", http.StatusOK, nil, true},
		{"403 顶层是空格", http.StatusForbidden, " ", false},
		{"403 顶层是空串", http.StatusForbidden, "", false},
		{"403 顶层只有零宽字符", http.StatusForbidden, "\u200b", false},
		{"200 success=false 顶层只有零宽字符", http.StatusOK, "\u200b\u2060", true},
	}
	for _, tc := range cases {
		body := map[string]any{"error": nested}
		if tc.top != nil {
			body["message"] = tc.top
		}
		if tc.success {
			body["success"] = false
		}
		client := NewHTTPClient(&http.Client{Transport: c5ImportTransport(func(r *http.Request) (*http.Response, error) {
			return c5ImportResponse(r, tc.status, body)
		})})
		_, err := client.requestJSONWithContext(context.Background(), "https://nested.invalid/api/ping", requestOptions{Method: http.MethodGet})
		var requestErr *RequestError
		if !errors.As(err, &requestErr) {
			t.Fatalf("%s：应返回请求错误：%v", tc.name, err)
		}
		if !strings.Contains(requestErr.UpstreamMessage, "分组统计正在维护，请稍后再读") || strings.Contains(requestErr.UpstreamMessage, "fixture9") {
			t.Fatalf("%s：应保留标记前的原话并遮盖凭据：%q", tc.name, requestErr.UpstreamMessage)
		}
	}
}

// 导入诊断有自己的取值入口：顶层 message 是空白或零宽字符时同样取 error.message。
func TestImportDiagnosticNestedMessageWhenTopIsBlank(t *testing.T) {
	for _, top := range []string{" ", "", "\u200b"} {
		record := map[string]any{"message": top, "error": map[string]any{"message": "分组统计正在维护，请稍后再读；password=fixture9"}}
		got := safeImportResponseMessage(record, requestOptions{})
		if !strings.Contains(got, "分组统计正在维护，请稍后再读") || strings.Contains(got, "fixture9") {
			t.Fatalf("顶层 %q：%q", top, got)
		}
	}
}

// 响应里带回的凭据值恰好就是标记里的词（data.key 是 "Password"）：截断位置是标记的开头，标记前面的 account 是原话，要保留。
func TestKnownSecretEqualToLabelKeepsTextBeforeMarker(t *testing.T) {
	body := map[string]any{"success": false, "message": "账号校验失败，请检查 accountPassword=fixture9", "data": map[string]any{"key": "Password"}}
	client := NewHTTPClient(&http.Client{Transport: c5ImportTransport(func(r *http.Request) (*http.Response, error) {
		return c5ImportResponse(r, http.StatusOK, body)
	})})
	_, err := client.requestJSONWithContext(context.Background(), "https://label.invalid/api/ping", requestOptions{Method: http.MethodGet})
	var requestErr *RequestError
	if !errors.As(err, &requestErr) {
		t.Fatalf("应返回请求错误：%v", err)
	}
	if requestErr.UpstreamMessage != "账号校验失败，请检查 account[凭据已遮盖]" {
		t.Fatalf("标记前的原话被误删或凭据残留：%q", requestErr.UpstreamMessage)
	}
}
