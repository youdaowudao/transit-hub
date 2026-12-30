# TransitHub 对作者 v0.1.200 的补丁

基线是 `UPSTREAM_VERSION` 的发布标签和提交号；不要用作者 `VERSION` 文件推算版本。以后更新时，从新发布标签重新导出作者代码，逐条移植下表并重跑验收；表中列出对应文件和适配用途。旧 TransitHub 自建执行、重试、成绩和指纹库不要搬回。

| 编号 | 文件与位置 | 保留的差异 |
|---|---|---|
| P1 | `internal/knowledge/ladder.go`、`cutoff.go`、`anchors_fixture_test.go` | 27 道现有 TransitHub 生效题，含可识别的正确/错误词；弗吉尼亚州长选举沿用固定首问 ID `mamdani`。原测试仍用作者题表；评分器不改。 |
| P2 | `internal/api/handlers.go`、`transport.go`、`internal/gateway/client.go`、`claudecode.go`、`models.go` | 检测、失败项重试、模型列表支持 Anthropic Bearer；缺省仍发 `x-api-key`。 |
| P3 | `internal/api/handlers.go`、`web/app/page.tsx` | 提交、重试默认 32，最多 64；不改全局请求上限。 |
| P4 | `main.go`、`internal/api/handlers.go` | 新增 `-detect-rate`（默认 10）；TransitHub 传 60，同时在跑的每来源上限仍为 3。 |
| P5 | `internal/api/bank_sync.go` | 成功检查（含已是最新）记录在作者 SQLite `runtime_state` 表，7 天内不再检查。失败不记；数值库先写，分词器仍尽力更新。 |
| P6 | `internal/knowledge/market_trap.go`、`internal/api/handlers.go` | 成功行情快照只保存一条，同一个 UTC 昨日跨重启复用；保留作者验证、合并和失败冷却。 |
| P7 | `web/components/ReportShare.tsx`、`ScoreHero.tsx`、`ResultCards.tsx`、`web/app/history/page.tsx`、`web/lib/i18n-rows-report.ts` | 删除报告内复制外链、战报、证书、核验链接、二维码、徽章。保留复制 ID、导出 JSON、站点备注；备注的六语说明只提历史列表。证书和其他库不动。 |
| P8 | `web/next.config.mjs`、`web/app/layout.tsx`、`web/public/manifest.webmanifest`、`web/components/ResultCards.tsx` | 构建为 `/chanshui` 路径；保留 Next 导航和运行时报告图片、manifest 图标。 |
| P9 | `web/components/Sidebar.tsx`、`UPSTREAM_VERSION` | 页面显示构建时注入的作者标签。 |
| P10 | `main.go`、`internal/api/seal.go`、`web/lib/seal.ts` | 仅程序显式传 `-allow-plain` 才允许不加密提交；作者加密格式仍可用。HTTP 页面缺少 `crypto.subtle` 时发明文。 |
| P11 | `web/components/TopBar.tsx`、`SiteOverview.tsx`、`web/public/sitemap.xml`、TransitHub 后端 `/chanshui` 挂载 | 删除公开 API 文档入口和 `web/app/docs` 页面；调度站不转发作者 `/api/v1` 及其子路径，也不提供 `/docs*`、`/admin*`。作者的 API 处理函数不动。 |
| P12 | `internal/gateway/retry.go`、`internal/identity/identity.go`、`internal/api/run.go`、`internal/api/pelican.go`、`internal/knowledge/cutoff.go`、Hub 的 `detection_options.go` | 供应商路径前后都可能有方括号标签。检测程序用作者的 `integrity.StripModelPrefixes` 识别协议、模型专项、身份、输出预算和知识边界，Hub 的默认协议按相同顺序识别。发送给上游的模型名称保留原样，显式协议优先。 |

P12 补充。`integrity.BaseModelName` 组合作者的前缀和路由后缀处理，供签名比对、用量标定、Claude 缓存与压缩、GPT 推理检查、DeepSeek 参考指纹、画图预算及旗舰型号判断使用。Kimi 代际识别和用量探针保留显式 thinking 标记。身份探针、分词器另有冒号别名处理。报告卡片复用 `modelFamily`，网页旗舰型号判断同步处理后缀。

P12 身份测试沿用作者错误中明确返回型号的样例，带供应商、标签和路由后缀的 GPT 必须与原型号得到相同的身份判断和返回型号。指纹回归覆盖未校准基线别名、多重标签及已校准型号的跨家族替换。

P13 检测表单及重试提示。保留作者跨协议专项，`web/lib/report-view.ts` 的 `additionalAuditEndpoints` 根据型号、接口、账号地址路径、检测方案和重试项列出可能额外访问的接口。首页单账号、批量检测和历史页重试按钮前显示接口和计费提示。仅测识图与推理时隐藏提示。相关文件为 `web/app/page.tsx`、`web/app/history/page.tsx`、`web/components/RetryFailedBar.tsx`、`web/lib/i18n-rows.ts` 和 `web/app/globals.css`。

P12 的模型家族识别在 Go 和网页端均使用带前后缀处理的基础型号，确保带标签的 o 系列按 GPT 家族检测。用量判断区分显式开启和关闭思考。P13 对账号路径先解码，再按完整路径段判断 Anthropic 兼容接口。

P14 失败项重试。`internal/api/handlers.go` 从原任务选中的失败探针恢复 Claude 深度体检和强制缓存开关，沿用调度站原有重试请求。成功项目保留原结果，重试再次失败时可继续重试。

P11 的作者测试差异：用户要求直接删除公开接口说明页，且 TransitHub 的 `docs/` 忽略规则本就使源码不在干净检出中。随页删除 `web/tests/docs-page.test.cjs`，并只从 `ux-upgrades.test.cjs`、`seo-contract.test.cjs` 移除或反转该页的断言；不保留说明页夹具。首页 `SiteOverview` 的卡片、FAQ 及同条六语文案只保留密钥隐私与 30 天报告说明；`llms.txt` 不再链接作者站 OpenAPI。根布局的 JSON-LD 也不再列出公开接口。没有为这次文案收窄删减原有测试断言。

为通过 `git diff --check` 去掉 `report-view.test.cjs` 末尾空行。P1 的作者测试题表自 v0.1.189 同步后未变，生产题表保留 27 道。新版按作者规则复核知识边界。

P15 调度站在 `normalizeChoice` 校验单次、批量、单问和 AI 的型号，按作者规则过滤模型列表、阻止重试可疑旧型号，对我的报告及工作区历史隐藏误填内容。两个 Go 模块独立构建，升级时同步作者 `internal/api/handlers.go` 和调度站 `model_guard.go` 的三个型号检查函数。历史库保留原记录。

P16 补齐 v0.1.200 旧报告保护。画廊及匹配摘要、gpt_official、旧报告的 pelican.best_match、证书验签和 SVG 徽章都使用对外安全型号。仅在读取历史时投影，正常型号及数据库原文保留。适配见 `internal/api/pelican.go`、`handlers.go`、`public.go`、`certificate.go` 及 `transithub_test.go`。

## 一键升级兼容（V3.2.53）

已安装的 V3.2.51 维护脚本只认得旧入口。为了让它原样点一次“更新”就能构建出本作者程序，补了下面几处，作者根文件不动：

- `cmd/transit-hub/`：根包 `main.go`、`main_rescore.go`、`drain_signal_unix.go`、`drain_signal_windows.go` 的逐字副本，`copies_test.go` 校验与根文件一致。跟进上游时，重新复制这 4 个文件。
- `cmd/hub-manifest/main.go`：维护脚本在编译后调用此命令，移除暂存检测程序对其他用户开放的写权限，并输出 `{"format":"author","version":"<UPSTREAM_VERSION 的 tag>"}` 供脚本校验。作者程序不读取清单。
- `web/next.config.mjs`：`NEXT_PUBLIC_API_BASE=/chanshui` 或 `NEXT_PUBLIC_TRANSITHUB=1` 时，按 `/chanshui` 导出，并注入接口前缀和版本（显式传入优先，否则读 `UPSTREAM_VERSION`）；`NEXT_PUBLIC_TRANSITHUB=1` 时沿用单 worker 构建。
- `web/package-lock.json`：17 个 `registry.npmmirror.com` 地址换成 `registry.npmjs.org`，包、版本和 integrity 都不变。原因是新版 npm 会以 EALLOWREMOTE 拒绝锁文件中的镜像地址。

## 维护

- TransitHub 使用原目录内的 `history.db`，旧 `hub.sqlite` 保留但不读。用 `scripts/build-chanshui.sh` 成对构建/替换 Go 程序和静态页面；部署按 TransitHub 升级流程另行审批。
- 要提前检查指纹库：确认没有排队或正在跑的检测，等程序空闲关闭；备份当前 `history.db` 后，经运行环境授权在该数据库执行 `DELETE FROM runtime_state WHERE name = 'fingerprint_bank_checked_at';`（只重置检查时间，不删除指纹库、报告或行情）。下次正常打开检测页会启动作者的后台检查；在服务日志确认 `model bank background sync checked`。若下载失败，已核实的旧库不变，之后会再检查。

## AI 检测选项和原生协议（V3.3.0）

- `web/app/page.tsx`、`web/lib/report-view.ts`（`nativeDetectionProtocol`）、`web/lib/i18n-rows.ts`：保留深度检测默认方案、独立接口格式选项及原生协议辅助函数和对应测试。V3.3.1 页内适配已将默认协议留空交给调度站后端选择，GPT/Claude 优先原生，其余模型沿分组协议，显式选择 auto 仍传 auto。调度站后端沿用已有的检测选项透传、AI 队列和原报告关联。

## 调度站页内适配（V3.3.1）

- `web/app/page.tsx` 原连接卡改为调度站分组、账号、模型和批量选择，使用作者的 ModelPicker、预设、原生协议、高级选项和单问单答。地址、Key、浏览器记住密钥和本地部署提示从此页删除。新的 `web/lib/hub-bridge.tsx`、`use-hub-accounts.ts` 和 `HubAccountPicker`、`HubBatchProgress` 接入调度站既有会话、名单及服务端账号提交；选定账号后获取真实模型列表，不使用指纹名单冒充账号模型。
- `web/components/RetryFailedBar.tsx` 与 `web/app/history/page.tsx` 使用当前报告 ID 调调度站重试，服务端找回原账号。作者 `internal/history/store.go` 的历史查询和 Sidebar/ReportIndex 不再过滤零分或无分失败报告，沿用过期、私有报告与分页限制。
- `web/app/globals.css` 的 page-shell 占用完整可用宽度，保留原响应式布局。此处只修改页面接入和历史展示，检测作者的任务、探针、评分、指纹及原报告处理规则由原代码执行。
