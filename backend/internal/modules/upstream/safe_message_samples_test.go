package upstream

import (
	"strings"
	"testing"
)

// 上游原话里写得像我们自己的占位符时，后面的标签照样要认：占位符可以被上游伪造。
func TestSafeUpstreamMessageTreatsUpstreamPlaceholdersAsPlainText(t *testing.T) {
	for _, message := range []string{"登录失败，[已遮盖]password=blue7", "登录失败，[凭据已遮盖]password=blue7"} {
		got := safeUpstreamMessage(message)
		if strings.Contains(got, "blue7") || !strings.Contains(got, "登录失败，") {
			t.Fatalf("上游自带的占位符不能挡住后面的标签：%q", got)
		}
	}
}

// 已知凭据值嵌在一个词里：整个词一起遮盖，不留下和占位符黏在一起的字母，也不拼出看似标签的文字。
func TestSafeUpstreamMessageKnownSecretInsideAWordMasksTheWholeWord(t *testing.T) {
	got := safeUpstreamMessage("Region Turkey: please sign in again", "Tur")
	if got != "Region [已遮盖]: please sign in again" || safeUpstreamMessage(got) != got {
		t.Fatalf("应整词遮盖并且再脱敏一次结果不变：%q", got)
	}
	if got := safeUpstreamMessage("token=abc123xyz tail", "abc123"); strings.Contains(got, "xyz") {
		t.Fatalf("被截短的凭据值后面的字母也要遮盖：%q", got)
	}
}

// 原话里内嵌了转义过的 JSON（\"password\":\"...\"）：标签后面的 \" 不能让标记认不出来。
func TestSafeUpstreamMessageRecognisesEscapedQuoteAfterLabel(t *testing.T) {
	got := safeUpstreamMessage(`账号已停用，拒绝字段 {\"password\":\"blue7\"}`)
	if strings.Contains(got, "blue7") || !strings.Contains(got, "账号已停用，拒绝字段") {
		t.Fatalf("转义引号写法的密码没有遮盖：%q", got)
	}
}

// 标记落在地址的路径里时，只在标记处截断：地址和前面的说明、地址后面黏着的中文都不被编码或丢掉；
// 标记落在地址的用户信息里时，从地址开头截断。
func TestSafeUpstreamMessageURLCutDependsOnWhereTheMarkerIs(t *testing.T) {
	got := safeUpstreamMessage("账号锁定：https://help.invalid/restore（请先申诉）;password=blue7")
	if strings.Contains(got, "blue7") || !strings.Contains(got, "https://help.invalid/restore（请先申诉）") {
		t.Fatalf("路径里的标记应只在标记处截断，保留地址和说明：%q", got)
	}
	got = safeUpstreamMessage("拒绝 https://demo9-token=blue7@upstream.invalid/ later")
	if strings.Contains(got, "demo9") || strings.Contains(got, "blue7") || strings.Contains(got, "upstream") {
		t.Fatalf("用户信息里的标记应从地址开头截断：%q", got)
	}
	// 地址里的用户信息、查询和片段照常去掉，其余原样保留。
	got = safeUpstreamMessage("见 https://user:pw@host.invalid/a/b?x=1#frag 说明")
	if got != "见 https://host.invalid/a/b 说明" {
		t.Fatalf("地址清理不对：%q", got)
	}
}

// 二次转义的 JSON：引号前可以有任意多个反斜杠。
func TestSafeUpstreamMessageRecognisesRepeatedlyEscapedQuotes(t *testing.T) {
	got := safeUpstreamMessage(`拒绝字段 {\\\"password\\\":\\\"blue7\\\"}`)
	if strings.Contains(got, "blue7") || !strings.Contains(got, "拒绝字段") {
		t.Fatalf("多重转义的密码没有遮盖：%q", got)
	}
}

// 只有主机名的地址（没有 / ? #）后面黏着中文说明时，说明和前面的原话保留，地址后面的凭据标签照样截断。
func TestSafeUpstreamMessageHostOnlyURLKeepsGuidanceBeforeMarker(t *testing.T) {
	got := safeUpstreamMessage("账号锁定：https://help.invalid（请先申诉）;password=blue7")
	if strings.Contains(got, "blue7") || !strings.Contains(got, "https://help.invalid（请先申诉）") {
		t.Fatalf("只有主机名的地址应保留说明：%q", got)
	}
}

// 带查询的地址：查询和片段去掉，但黏在后面的中文说明保留。
func TestSafeUpstreamMessageURLQueryIsRemovedButTrailingGuidanceStays(t *testing.T) {
	got := safeUpstreamMessage("账号锁定：https://help.invalid/reset?doc=login（请先申诉）;password=fixture9")
	if strings.Contains(got, "doc=login") || strings.Contains(got, "fixture9") || !strings.Contains(got, "https://help.invalid/reset（请先申诉）") {
		t.Fatalf("查询应去掉、说明应保留：%q", got)
	}
}

// 第 25 轮复核的样本：credentials 标签、Bearer 后面的中文说明、括号和句子里的问号不被当成查询。
func TestSafeUpstreamMessageRound25Samples(t *testing.T) {
	for _, tc := range []struct {
		name, message string
		gone, kept    []string
	}{
		{"credentials 标签", "主站拒绝登录，credentials: fixture9", []string{"fixture9"}, []string{"主站拒绝登录，"}},
		{"Bearer 后面是中文说明", "请使用 Bearer 认证重新登录", nil, []string{"请使用 Bearer 认证重新登录"}},
		{"Bearer 后面是普通小写单词", "Bearer authentication required", nil, []string{"Bearer authentication required"}},
		{"Bearer 后面是令牌", "拒绝 Bearer demo-token later", []string{"demo-token", "later"}, []string{"拒绝"}},
		{"查询后面紧跟括号里的说明", "账号锁定：https://help.invalid/reset?doc=login(Please appeal first);password=fixture9", []string{"doc=login", "fixture9"}, []string{"(Please appeal first)", "https://help.invalid/reset"}},
		{"句子里的问号不是查询", "账号已锁定?请先申诉。 password=fixture9", []string{"fixture9"}, []string{"账号已锁定?请先申诉。"}},
		{"名=值 的查询仍遮盖", "see /api/x?id=77&n=1 end", []string{"id=77"}, []string{"see /api/x", "end"}},
		{"查询里带标签时从标签处截断", "see /api/x?token=abc9&n=1 end", []string{"abc9"}, []string{"see /api/x"}},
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

// 第 26 轮复核的样本：句号结尾的 Bearer 说明、相对地址后面括号里的说明。
func TestSafeUpstreamMessageRound26Samples(t *testing.T) {
	for _, tc := range []struct {
		name, message string
		gone, kept    []string
	}{
		{"Bearer 说明以句号结尾", "Please enable Bearer authentication. Then retry.", nil, []string{"Please enable Bearer authentication. Then retry."}},
		{"Bearer 后面是令牌", "denied Bearer abc9Z.x8", []string{"abc9Z"}, []string{"denied"}},
		{"相对地址的查询后面紧跟括号说明", "Please open /help/reset?doc=login(Please appeal first);password=fixture9", []string{"doc=login", "fixture9"}, []string{"Please open /help/reset", "(Please appeal first)"}},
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

// 第 27 轮复核的样本：驼峰标签、会话编号标签、紧贴域名的分号。
func TestSafeUpstreamMessageRound27Samples(t *testing.T) {
	for _, tc := range []struct {
		name, message string
		gone, kept    []string
	}{
		{"驼峰的账号密码", "主站账号校验失败，accountPassword=fixture-pw9", []string{"fixture-pw9"}, []string{"主站账号校验失败，"}},
		{"驼峰的客户端密钥", "拒绝：clientSecret: fixture-cs9", []string{"fixture-cs9"}, []string{"拒绝："}},
		{"会话编号", "主站会话已过期，session_id=fixture-sid9", []string{"fixture-sid9"}, []string{"主站会话已过期，"}},
		{"sid 标签", "会话已过期 sid=fixture-sid9", []string{"fixture-sid9"}, []string{"会话已过期"}},
		{"普通词里的 key 不是标签", "Turkey: 暂不支持；monkey=香蕉", nil, []string{"Turkey: 暂不支持；monkey=香蕉"}},
		{"紧贴域名的分号", "账号锁定，请访问 https://help.invalid;password=fixture9", []string{"fixture9"}, []string{"账号锁定，请访问 https://help.invalid"}},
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

// 第 28 轮复核的样本：带引号的小写 Bearer 值、端口后面的标记、用户信息里的分号。
func TestSafeUpstreamMessageRound28Samples(t *testing.T) {
	for _, tc := range []struct {
		name, message string
		gone, kept    []string
	}{
		{"带引号的小写 Bearer 值", `拒绝 Bearer "readonly" 已停用`, []string{"readonly"}, []string{"拒绝"}},
		{"带引号的小写 Basic 值", `拒绝 Basic 'readonly' 已停用`, []string{"readonly"}, []string{"拒绝"}},
		{"不带引号的普通说明仍保留", "Bearer authentication required", nil, []string{"Bearer authentication required"}},
		{"端口后面黏着标记", "账号锁定，请访问 https://help.invalid:443:password=fixture9", []string{"fixture9"}, []string{"账号锁定，请访问 https://help.invalid:443:"}},
		{"用户信息里带分号和标签", "上游引用 https://demo-user9;password=fixture9@help.invalid/ 失败", []string{"fixture9", "demo-user9"}, []string{"上游引用"}},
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

// 第 29 轮复核的样本：括号后面的标记、密码里的 @。
func TestSafeUpstreamMessageRound29Samples(t *testing.T) {
	for _, tc := range []struct {
		name, message string
		gone, kept    []string
	}{
		{"全角括号包着的地址", "账号锁定，请访问（https://help.invalid:443）;password=fixture9@local", []string{"fixture9"}, []string{"账号锁定，请访问（https://help.invalid:443）"}},
		{"半角括号包着的地址", "账号锁定，请访问 (https://help.invalid:443);password=fixture9@local", []string{"fixture9"}, []string{"账号锁定，请访问 (https://help.invalid:443)"}},
		{"用户信息里的标签仍整段去掉", "上游引用 https://user;password=fixture9@help.invalid/ 失败", []string{"fixture9", "user;"}, []string{"上游引用"}},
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

// 第 30 轮复核的样本：引号包住的帮助地址。
func TestSafeUpstreamMessageRound30Samples(t *testing.T) {
	got := safeUpstreamMessage(`账号锁定，请访问 "https://help.invalid:443";password=fixture9@local`)
	if strings.Contains(got, "fixture9") || !strings.Contains(got, `账号锁定，请访问 "https://help.invalid:443"`) {
		t.Fatalf("引号包住的地址应保留、凭据应遮盖：%q", got)
	}
}

// 第 31 轮复核的样本：全角引号、直角引号包住的标签和地址。
func TestSafeUpstreamMessageRound31Samples(t *testing.T) {
	for _, tc := range []struct {
		name, message string
		gone, kept    []string
	}{
		{"全角引号包住的标签", "账号校验失败，＂password＂：＂fixture9＂", []string{"fixture9"}, []string{"账号校验失败，"}},
		{"直角引号包住的标签", "账号校验失败，「password」：「fixture9」", []string{"fixture9"}, []string{"账号校验失败，"}},
		{"全角引号包住的地址", "账号锁定，请访问 ＂https://help.invalid:443＂;password=fixture9@local", []string{"fixture9"}, []string{"账号锁定，请访问 ＂https://help.invalid:443＂"}},
		{"全角引号里的小写 Bearer 值", "拒绝 Bearer ＂readonly＂ 已停用", []string{"readonly"}, []string{"拒绝"}},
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

// 第 32 轮复核的样本：用斜杠分隔的方案名、中文括号包住的地址。
func TestSafeUpstreamMessageRound32Samples(t *testing.T) {
	for _, tc := range []struct {
		name, message string
		gone, kept    []string
	}{
		{"斜杠分隔的两个方案名", "可选认证方式为 Bearer / Basic，请选一种后重试。", nil, []string{"可选认证方式为 Bearer / Basic，请选一种后重试。"}},
		{"方括号包住的地址", "账号锁定，请访问【https://help.invalid:443】;password=fixture9@local", []string{"fixture9"}, []string{"账号锁定，请访问【https://help.invalid:443】"}},
		{"半角方括号包住的地址", "账号锁定，请访问 [https://help.invalid:443];password=fixture9@local", []string{"fixture9"}, []string{"账号锁定，请访问 [https://help.invalid:443]"}},
		{"全角冒号接标记", "账号锁定，请访问 https://help.invalid:443：password=fixture9@local", []string{"fixture9"}, []string{"账号锁定，请访问 https://help.invalid:443"}},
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

// 第 33 轮复核的样本：带引号的符号值、and/or、IPv6 地址。
func TestSafeUpstreamMessageRound33Samples(t *testing.T) {
	for _, tc := range []struct {
		name, message string
		gone, kept    []string
	}{
		{"引号里的纯符号 Bearer 值", `会话已失效，Bearer "----____"，请重新登录。`, []string{"----____"}, []string{"会话已失效，"}},
		{"and/or 不是凭据", "Authentication methods: Bearer and/or Basic. Select one and retry.", nil, []string{"Authentication methods: Bearer and/or Basic. Select one and retry."}},
		{"带斜杠的真实令牌仍遮盖", "denied Bearer abc/Def9 later", []string{"abc/Def9"}, []string{"denied"}},
		{"IPv6 地址后面黏着标记", "账号锁定，请访问 https://[2001:db8::1]:password=fixture9", []string{"fixture9"}, []string{"账号锁定，请访问 https://[2001:db8::1]"}},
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

// 第 34 轮复核的样本：引号里以符号开头的 Bearer / Basic 值、句末句号。
func TestSafeUpstreamMessageRound34Samples(t *testing.T) {
	for _, tc := range []struct {
		name, message string
		gone, kept    []string
	}{
		{"引号里以感叹号开头的 Bearer 值", `认证失败，Bearer "!fixture9"，请重新登录。`, []string{"fixture9"}, []string{"认证失败，"}},
		{"引号里全是符号的 Basic 值", `认证失败，Basic "!!!"，请重新登录。`, []string{"!!!"}, []string{"认证失败，"}},
		{"地址后面的句号", "请访问 https://[2001:db8::1]:443. password=fixture9", []string{"fixture9"}, []string{"请访问 https://[2001:db8::1]:443."}},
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

// 第 35 轮复核的样本：破折号接标记、单引号包住带端口的地址、地址后面的感叹号。
func TestSafeUpstreamMessageRound35Samples(t *testing.T) {
	for _, tc := range []struct {
		name, message string
		gone, kept    []string
	}{
		{"破折号接标记", "账号锁定，请访问 https://help.invalid:443——password=fixture9@local", []string{"fixture9"}, []string{"账号锁定，请访问 https://help.invalid:443"}},
		{"单引号包住带端口的地址", "请访问 'https://help.invalid:443' password=fixture9", []string{"fixture9"}, []string{"请访问 'https://help.invalid:443'"}},
		{"单引号包住带端口的地址（没有标记）", "请访问 'https://help.invalid:443' 重试", nil, []string{"请访问 'https://help.invalid:443' 重试"}},
		{"地址后面的感叹号", "请访问 https://help.invalid:443! 重试", nil, []string{"请访问 https://help.invalid:443! 重试"}},
		{"端口不是数字仍遮盖", "请访问 https://help.invalid:abc' 重试", nil, []string{"[地址已遮盖]"}},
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

// 第 36 轮复核的样本：竖线接标记、查询后面方括号里的说明。
func TestSafeUpstreamMessageRound36Samples(t *testing.T) {
	for _, tc := range []struct {
		name, message string
		gone, kept    []string
	}{
		{"竖线接标记", "账号锁定，请访问 https://help.invalid:443|password=fixture9@local", []string{"fixture9"}, []string{"账号锁定，请访问 https://help.invalid:443"}},
		{"查询后面方括号里的说明", "Please visit https://help.invalid/reset?doc=login[Contact support first]; password=fixture9", []string{"fixture9", "doc=login"}, []string{"Please visit https://help.invalid/reset", "[Contact support first]"}},
		{"用户信息里带标签仍整段去掉", "上游引用 https://user:password=abc@help.invalid/ 失败", []string{"abc"}, []string{"上游引用"}},
		{"普通方案名后面紧跟真的 bearer", "认证方式 bearer\nbearer fixture9", []string{"fixture9"}, []string{"认证方式 bearer"}},
		{"普通方案名后面紧跟真的 basic", "认证方式 basic\nbasic dTpw", []string{"dTpw"}, []string{"认证方式 basic"}},
		{"相对地址的查询后面弯引号里的说明", "请访问 /help/reset?doc=login“先申诉”; password=fixture9", []string{"fixture9", "doc=login"}, []string{"请访问 /help/reset", "“先申诉”"}},
		{"相对地址的查询后面方括号里的说明", "Please open /help/reset?doc=login[Contact support first]; password=fixture9", []string{"fixture9", "doc=login"}, []string{"Please open /help/reset", "[Contact support first]"}},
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

// 第 38 轮复核的样本：查询后面紧跟单引号或中文方括号里的说明。
func TestSafeUpstreamMessageRound38Samples(t *testing.T) {
	for _, tc := range []struct {
		name, message string
		gone, kept    []string
	}{
		{"地址查询后面单引号里的说明", "Please open https://help.invalid/reset?doc=login'appeal first'; password=fixture9", []string{"fixture9", "doc=login"}, []string{"Please open https://help.invalid/reset", "'appeal first'"}},
		{"相对地址查询后面中文方括号里的说明", "请访问 /help/reset?doc=login【先申诉】; password=fixture9", []string{"fixture9", "doc=login"}, []string{"请访问 /help/reset", "【先申诉】"}},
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

// 第 39 轮复核的样本：地址后面黏着的说明里的 #。
func TestSafeUpstreamMessageRound39Samples(t *testing.T) {
	got := safeUpstreamMessage("请访问「https://help.invalid/reset」【申诉编号#4821】; password=fixture9")
	if strings.Contains(got, "fixture9") || !strings.Contains(got, "【申诉编号#4821】") || !strings.Contains(got, "「https://help.invalid/reset」") {
		t.Fatalf("申诉编号应保留、凭据应遮盖：%q", got)
	}
	// 地址自己的查询和片段仍然去掉。
	if got := safeUpstreamMessage("see https://help.invalid/reset?doc=login#top end"); strings.Contains(got, "doc=login") || strings.Contains(got, "#top") || !strings.Contains(got, "end") {
		t.Fatalf("地址自己的查询和片段应去掉：%q", got)
	}
}

// 第 40 轮复核的样本：带斜杠的 Basic 值、相对地址查询后面的竖线。
func TestSafeUpstreamMessageRound40Samples(t *testing.T) {
	for _, tc := range []struct {
		name, message string
		gone, kept    []string
	}{
		{"全小写带斜杠的 Basic 值", "认证失败：Basic ajo/ajpa，请重新登录。", []string{"ajo/ajpa"}, []string{"认证失败："}},
		{"and/or 仍是普通说明", "Authentication methods: Bearer and/or Basic. Select one and retry.", nil, []string{"Authentication methods: Bearer and/or Basic. Select one and retry."}},
		{"相对地址查询后面的竖线", "请访问 /help/reset?doc=login|请先申诉; password=fixture9", []string{"fixture9", "doc=login"}, []string{"请访问 /help/reset", "|请先申诉"}},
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

// 第 41 轮复核的样本：端口后面黏着方括号里的说明；IPv6 地址仍能识别。
func TestSafeUpstreamMessageRound41Samples(t *testing.T) {
	for _, tc := range []struct {
		name, message string
		gone, kept    []string
	}{
		{"端口后面方括号里的说明", "请访问 https://help.invalid:443[Contact support]; password=fixture9", []string{"fixture9"}, []string{"请访问 https://help.invalid:443", "[Contact support]"}},
		{"IPv6 地址保留", "请访问 https://[2001:db8::1]:443/help 重试", nil, []string{"https://[2001:db8::1]:443/help 重试"}},
		{"主机名里不能有方括号", "请访问 https://help[x].invalid/ 重试", nil, []string{"[x]"}},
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

// 第 42 轮复核的样本：主机名恰好叫 token；端口后面黏着单引号里的说明。
func TestSafeUpstreamMessageRound42Samples(t *testing.T) {
	for _, tc := range []struct {
		name, message string
		gone, kept    []string
	}{
		{"主机名叫 token", "请访问 https://token:443/reset 后重试", nil, []string{"请访问 https://token:443/reset 后重试"}},
		{"主机名带前缀 api-token", "请访问 https://api-token:8443/reset 后重试", nil, []string{"请访问 https://api-token:8443/reset 后重试"}},
		{"主机名叫 token 后面还有凭据", "请访问 https://token:443/reset 后重试; password=fixture9", []string{"fixture9"}, []string{"请访问 https://token:443/reset 后重试"}},
		{"token: 后面不是端口数字仍按凭据", "请访问 https://token:fixture9/reset 重试", []string{"fixture9"}, []string{"请访问 https://"}},
		{"token: 后面数字紧跟字母不是端口", "请访问 https://token:443fixture9/reset 重试", []string{"443fixture9"}, nil},
		{"token:数字@主机 是用户信息", "https://token:fixture9@help.invalid/ 访问失败", []string{"fixture9"}, nil},
		{"token:数字@ 的数字是密码", "https://token:443@help.invalid/ 访问失败", []string{"443@"}, nil},
		{"端口后面单引号里的说明", "请访问 https://help.invalid:443'Contact support'; password=fixture9", []string{"fixture9"}, []string{"请访问 https://help.invalid:443'Contact support'"}},
		{"带 @ 的用户信息里的单引号", "请访问 https://us'er:fixture9@help.invalid/ 重试", []string{"fixture9"}, []string{"help.invalid/ 重试"}},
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

// 第 43 轮复核的样本：端口后面不是 @ 但这一段里有 @（密码里带逗号）；国际化域名里的端口。
func TestSafeUpstreamMessageRound43Samples(t *testing.T) {
	for _, tc := range []struct {
		name, message string
		gone, kept    []string
	}{
		{"端口后面逗号再 @ 是密码", "账号认证失败，请检查 https://token:443,fixture9@help.invalid/", []string{"fixture9"}, []string{"账号认证失败，请检查 "}},
		{"端口后面分号再 @ 是密码", "账号认证失败，请检查 https://token:443;fixture9@help.invalid/", []string{"fixture9"}, nil},
		{"端口后面中文逗号再说明里有邮箱", "请访问 https://token:443，联系ops@help.invalid重试", nil, []string{"https://token:443，联系ops@help.invalid重试"}},
		{"国际化域名里的端口", "请访问 https://docs.büro-token:443/reset 后重试", nil, []string{"请访问 https://docs.büro-token:443/reset 后重试"}},
		{"百分号编码的国际化域名里的端口", "请访问 https://docs.b%C3%BCro-token:443/reset 后重试", nil, []string{"请访问 https://docs.b%C3%BCro-token:443/reset 后重试"}},
		{"端口后面方括号里的联系邮箱", "请访问 https://token:443[ops@help.invalid] 后重试", nil, []string{"请访问 https://token:443[ops@help.invalid] 后重试"}},
		{"用户信息里成对的圆括号后面再出现标记", "拒绝访问 https://ops:443(fixture9;password=tail8)@help.invalid/reset", []string{"fixture9", "tail8"}, []string{"拒绝访问 "}},
		{"端口后面破折号再说明里有邮箱", "请访问 https://token:443—联系ops@help.invalid", nil, []string{"请访问 https://token:443—联系ops@help.invalid"}},
		{"端口后面省略号再说明里有邮箱", "请访问 https://token:443…联系ops@help.invalid", nil, []string{"请访问 https://token:443…联系ops@help.invalid"}},
		{"前面补零的端口", "请访问 https://token:000443/reset 后重试", nil, []string{"请访问 https://token:000443/reset 后重试"}},
		{"用户信息里的单引号后面再出现标记", "拒绝访问 https://ops:443'fixture9;password=tail8@help.invalid/reset", []string{"fixture9", "tail8"}, []string{"拒绝访问 "}},
		{"单引号包住带端口的地址后面黏着标记", "请访问 'https://help.invalid:443';password=fixture9@local", []string{"fixture9"}, []string{"请访问 'https://help.invalid:443'"}},
		{"单引号包住主机名叫 token 的地址后面黏着标记", "请访问 'https://token:443';password=fixture9@local", []string{"fixture9"}, []string{"请访问 'https://token:443'"}},
		{"标签里冒号前有空格不是端口", "认证失败，https://token :739184，请重试", []string{"739184"}, []string{"认证失败，https://"}},
		{"括号包住主机名叫 token 的地址后面黏着标记", "请访问 (https://token:443);password=fixture9@local", []string{"fixture9"}, []string{"请访问 ("}},
		{"括号包住主机名叫 token 的地址后面是空白", "请访问 (https://token:443) 后重试", nil, []string{"请访问 (https://token:443) 后重试"}},
		{"括号包住主机名叫 token 的地址后面是句号", "请访问 (https://token:443). 后重试", nil, []string{"请访问 (https://token:443). 后重试"}},
		{"多层括号里右括号后面是密码", "认证失败（原话：(请核对 https://token:443)fixture9@help.invalid/reset)）", []string{"fixture9"}, []string{"认证失败（原话：(请核对 "}},
		{"逗号连着两个地址后一个带用户信息和标记", "请核对 https://upstream.invalid/,https://ops:fixture9;password=tail8@help.invalid/reset", []string{"fixture9", "tail8", "[地址已遮盖]"}, []string{"请核对 https://upstream.invalid/,[凭据已遮盖]"}},
		{"查询值里带另一个地址", "请访问 https://portal.invalid/login?return=https://help.invalid/reset 后重试；password=fixture9", []string{"fixture9", "return=", "loginhttps"}, []string{"请访问 https://portal.invalid/login 后重试；[凭据已遮盖]"}},
		{"查询值里带 IPv6 地址", "请访问 https://portal.invalid/login?return=https://[2001:db8::1]/reset 后重试；password=fixture9", []string{"fixture9", "return=", "2001"}, []string{"请访问 https://portal.invalid/login 后重试；[凭据已遮盖]"}},
		{"查询值里带括号的路径", "请访问 https://portal.invalid/login?return=https://help.invalid/Reset_(account)/step2 后重试；password=fixture9", []string{"fixture9", "return=", "account"}, []string{"请访问 https://portal.invalid/login 后重试；[凭据已遮盖]"}},
		{"路径里有括号后面还有查询", "请访问 https://help.invalid/Reset_(account)/step2?ticket=abc 后重试", []string{"ticket=abc"}, []string{"请访问 https://help.invalid/Reset_(account)/step2 后重试"}},
		{"括号里是中文说明：里面的 # 不是片段，原样保留", "请看 https://help.invalid/reset(申诉编号#4821) 后重试", nil, []string{"请看 https://help.invalid/reset(申诉编号#4821) 后重试"}},
		{"括号没有在地址里闭合：后面的说明原样保留", "Please open https://help.invalid/reset?doc=login(Please appeal first); password=fixture9", []string{"fixture9", "doc=login"}, []string{"Please open https://help.invalid/reset(Please appeal first)"}},
		{"Basic 后面带点的值", "认证失败：Basic fixture.demo9，请重新登录。", []string{"fixture", "demo9"}, []string{"认证失败：[凭据已遮盖]"}},
		{"Basic 后面是句末的小写单词", "说明：用 Basic fixture. 请重新登录", nil, []string{"说明：用 Basic fixture. 请重新登录"}},
		{"查询值里带另一个地址（没有标记）", "请访问 https://portal.invalid/login?return=https://help.invalid/reset 后重试", []string{"return=", "loginhttps"}, []string{"请访问 https://portal.invalid/login 后重试"}},
		{"主机名里带波浪号", "请访问 https://ops~token:443/reset 后重试", nil, []string{"请访问 https://ops~token:443/reset 后重试"}},
		{"端口后面加号接着的密码", "认证失败，请核对 https://token:443+fixture9/reset", []string{"fixture9"}, []string{"认证失败，请核对 "}},
		{"端口后面句号接字母是密码", "认证失败，请核对 https://token:443.fixture9/reset", []string{"fixture9"}, nil},
		{"端口后面句末逗号", "请访问 https://token:443, 后重试", nil, []string{"请访问 https://token:443, 后重试"}},
		{"端口后面句末句号", "请访问 https://token:443. 后重试", nil, []string{"请访问 https://token:443. 后重试"}},
		{"单引号包住的地址后面黏着冒号和联系邮箱", "联系信息 'https://token:443':ops@help.invalid", nil, []string{"联系信息 'https://token:443':ops@help.invalid"}},
		{"端口后面右括号接着的密码", "认证失败，请核对 https://token:443)fixture9@help.invalid/reset", []string{"fixture9"}, []string{"认证失败，请核对 "}},
		{"英文括号里包着的地址", "Please contact support (see https://token:443) for help", nil, []string{"Please contact support (see https://token:443) for help"}},
		{"端口后面圆括号里的密码", "认证失败，请检查 https://token:443(fixture9)@help.invalid/reset", []string{"fixture9"}, []string{"认证失败，请检查 "}},
		{"端口后面花括号里的联系邮箱", "请访问 https://token:443{ops@help.invalid} 后重试", nil, []string{"请访问 https://token:443{ops@help.invalid} 后重试"}},
		{"分解写法的国际化域名里的端口", "请访问 https://docs.bu\u0308ro-token:443/reset 后重试", nil, []string{"请访问 https://docs.bu\u0308ro-token:443/reset 后重试"}},
		{"端口后面中文括号里的联系邮箱", "请访问 https://token:443【ops@help.invalid】后重试", nil, []string{"请访问 https://token:443【ops@help.invalid】后重试"}},
		{"端口后面单引号再 @ 仍是密码", "账号认证失败，请检查 https://token:443'fixture9@help.invalid/", []string{"fixture9"}, nil},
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
