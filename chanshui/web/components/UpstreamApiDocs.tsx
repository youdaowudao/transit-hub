'use client';

import { DEFAULT_HUB_SECTIONS, GPT_PROTOCOL_NOTE, HUB_KINDS, GPT_INJECTION_NOTE, USAGE_COMPARISON_NOTE, NUMERIC_BUDGET_NOTE, CHART_NOTE } from '../lib/hub-policy';
import { useI18n } from '../lib/i18n';
import { HUB_SCORING_VERSION_V15 } from '../lib/report-view';

const endpoints = [
  ['GET /targets?catalog=1', '读取当前工作区的分组账号名单。用分组的 id 和账号的 targetId，账号数字编号不能代替 targetId。'],
  ['GET /targets/{targetId}/context?groupId={groupId}', '核对账号是否可用，并读取创建请求所需的 expectedContext。只核对账号，不发起检测。'],
  ['POST /targets/{targetId}/models', '发送 groupId 和 expectedContext，向上游读取该账号的模型列表。创建检测时原样使用返回的模型 ID。'],
  ['GET /stats', '读取当前用户、当前工作区今日与累计报告数；按新加坡日期，单问单答不计，补测和重复提交不新增。'],
  ['GET /settings', '读取运行设置；PUT 更新原设置，使用 revision 防止覆盖。'],
  ['GET /questions', '按 kind、enabled、cursor 读取题目摘要；单题读取、预览、编辑和删除沿用题库接口。'],
  ['POST /reports', '创建报告，冻结账号上下文、检测选择、题库和多轮模式；相同 reportId 与相同请求只返回原报告。'],
  ['POST /batches', '冻结一批1～32份报告；conversation 适用于整批，每份使用独立题目快照。'],
  ['GET /reports/{reportId}', '读取保存的进度、总分、计分规则与已知用量。'],
  ['GET /reports/{reportId}/items', '分页读取逐题结果，包含新专项 evidence 与 conversation_turns。'],
  ['POST /reports/{reportId}/retry', 'V11、V12、V13、V14、V15 普通报告和 v0.1.99、v0.1.100、v0.1.106、v0.1.110 单问可在原报告补测符合条件的失败、待确认或未完成项。提交 itemIds、retryId 和 expectedRetryId。报告需已结束，批次需完成首次执行。成功结果保留，缓存补测独立执行六轮。名单报告和版本不受支持的报告可查看已保存结果，不能补测。'],
  ['POST /reports/{reportId}/retry?action=judge-item', '已结束的 V11、V12、V13、V14、V15 普通报告可按 itemId 人工判定符合条件的模型自报或证据完整的缓存。单问不计分，无人工判定。名单报告和版本不受支持的报告可查看已保存结果，不能人工判定。'],
  ['POST /reports/{reportId}/cancel', '停止或取消现有报告，保留已保存内容；不会修改主站账号或调度设置。'],
] as const;

export default function UpstreamApiDocs({ referenceOnly: _referenceOnly = false }: { referenceOnly?: boolean }) {
  const { t: tr } = useI18n();
  const contextFields = ['workspaceId', 'targetId', 'groupId', 'baseURL', 'protocol'];
  const example = {
    reportId: tr('32位小写十六进制随机编号'),
    targetId: tr('名单返回的 targetId'),
    groupId: tr('名单返回的分组 id'),
    model: tr('账号返回的原模型ID'),
    conversation: true,
    selectedSectionIds: DEFAULT_HUB_SECTIONS,
    selectedQuestionIds: [],
    expectedContext: Object.fromEntries(contextFields.map(field => [field, tr('账号核对结果中的 {field}', { field })])),
  };
  return <section className="hero-card hub-card">
    <h1>{tr('模型检测接口文档')}</h1>
    <p>{tr('以下接口沿用调度站登录身份和当前工作区；账号密钥由已有账号配置读取，请求正文不填写 API Key。全部接口位于 /api/chanshui，不提供匿名检测接口。')}</p>
    <p>{tr('每次请求都要带上 {authorization} 和 {workspace}（当前工作区 ID）。发送 JSON 时使用 {contentType}。', {
      authorization: 'Authorization: Bearer <' + tr('调度站登录令牌') + '>',
      workspace: 'X-Chanshui-Workspace',
      contentType: 'Content-Type: application/json',
    })}</p>
    <p>{tr('创建前先从分组账号名单取得原始 targetId 和 groupId，再核对账号，把返回的 expectedContext 原样放入创建请求。工作区、分组或协议有变化时，重新核对后再提交。')}</p>
    <table>
      <thead><tr><th>{tr('方法与路径')}</th><th>{tr('作用')}</th></tr></thead>
      <tbody>{endpoints.map(([path, note]) => <tr key={path}><td><code>{path}</code></td><td>{tr(note)}</td></tr>)}</tbody>
    </table>
    <h2>{tr('创建参数')}</h2>
    <pre>{JSON.stringify(example, null, 2)}</pre>
    <p>{tr('conversation 缺省 true；false 表示每题独立请求。单问单答始终 false、不计分。selectedQuestionIds 为空使用所选分类已启用题；非空只运行选中题。批次另填 batchId、settingsRevision 和 tasks（每项包含报告编号、账号、分组、模型、expectedContext）。')}</p>
    <h2>{tr('全部板块')}</h2>
    <ul>{HUB_KINDS.map(k => <li key={k.value}><code>{k.value}</code> — {tr(k.label)}</li>)}</ul>
    <p>{tr('gpt_official 默认不选。按分类选时填写 selectedSectionIds，按题目选时填写 selectedQuestionIds。两个列表都非空时只执行交集。')} {tr(GPT_PROTOCOL_NOTE)}</p>
    <p>{tr('GPT 协议核对默认不选，仅适用于支持 Responses 的 GPT、Codex 和 o 系列。明确选择 Chat 或 Messages 时跳过。')}</p>
    <p>{tr('普通题使用所选接口；Claude 签名、17项协议校验、10项深度体检和强制缓存使用 Messages，DeepSeek、Kimi 专项使用 Chat 等原生路径。模型不适用时不发送专项请求，接口缺失或证据不足不能算通过。')}</p>
    <p>{tr('新建普通检测报告的 scoring_version 为 {version}。总分由服务端保存。V15 正常结束时适用项目按实际结果计算总分，验证失败项计0；total.complete=false 表示证据并未全部取得，不阻止已保存的总分。取消、中断或执行中不发布最终分。知识与 Token 用量对比不计分。旧报告保留原题和原分数。', { version: HUB_SCORING_VERSION_V15 })}</p>
    <p>{tr(GPT_INJECTION_NOTE)} {tr(NUMERIC_BUDGET_NOTE)}</p>
    <p>{tr(USAGE_COMPARISON_NOTE)} {tr(CHART_NOTE)}</p>
    <p>{tr('verdict.channel 和 verdict.capability 分别保存渠道表现和能力实测。诊断分仅供排查，未测项目不显示。')}</p>
    <p>{tr('verdict.usage（单问为顶层 usage）含 input_tokens、output_tokens、cache_read_tokens、cache_write_tokens、total_tokens、requests、known_requests。只合计实际回传的已知用量；known_requests 小于 requests 时缺失部分未知，并非零消耗。补测累加原用量。')}</p>
    <p>{tr('命中上游名单的报告保存 blacklist、blocked 逐题依据与 domain_blocked_zero_score 信号，总分0且不发送检测请求。接口错误包含已知具体原因、步骤、影响和下一步；不确定受理时先按原编号查询。')}</p>
  </section>;
}
