import type { MarginChangeMode, MarginChangeResponse, MarginChangeScope } from '../types/marginChange'
import { requestJson } from './adminRequest'
import { ReadFailure, timedRead } from './timedRead'

/** 利润率对比用的“无法识别”提示：这个区块的按钮叫“重新读取”，不是“重试”。 */
export const MARGIN_GENERIC_REASON = '本站服务返回了无法识别的内容'
export const MARGIN_MODE_MISMATCH_REASON = '利润率对比的结果与所选的对比方式不一致，已停止显示；请重新读取。'
export const MARGIN_WORKSPACE_MISMATCH_REASON = '利润率对比的结果与当前工作区不一致，已停止显示；请重新展开当前工作区后再读取。'

const isRecord = (value: unknown): value is Record<string, unknown> => !!value && typeof value === 'object' && !Array.isArray(value)
const isFiniteNumber = (value: unknown): value is number => typeof value === 'number' && Number.isFinite(value)
const isNullableNumber = (value: unknown): boolean => value === null || isFiniteNumber(value)
const isStringArray = (value: unknown): boolean => Array.isArray(value) && value.every((item) => typeof item === 'string')

const isMarginPeriod = (value: unknown): boolean => {
  if (!isRecord(value)) return false
  return typeof value.from === 'string' && typeof value.to === 'string'
    && ['validDates', 'notSettledDates', 'incompleteDates', 'partialDates'].every((key) => isStringArray(value[key]))
    && ['revenue', 'discount', 'upstream', 'operating', 'upstreamShare', 'otherShare', 'discountShare', 'margin'].every((key) => isNullableNumber(value[key]))
}

const isMarginChangeResponse = (value: unknown): value is MarginChangeResponse => {
  if (!isRecord(value)) return false
  if (value.mode !== 'today_vs_7d' && value.mode !== '7d_vs_prev7d') return false
  if (!isMarginPeriod(value.current) || !isMarginPeriod(value.previous)) return false
  if (value.effects !== null && !(isRecord(value.effects) && ['upstream', 'other', 'discount', 'total'].every((key) => isFiniteNumber((value.effects as Record<string, unknown>)[key])))) return false
  if (typeof value.observedAt !== 'string') return false
  return Array.isArray(value.groups) && value.groups.every((group) => (
    isRecord(group) && typeof group.groupId === 'string' && typeof group.groupName === 'string'
    && isNullableNumber(group.currentShare) && isNullableNumber(group.previousShare) && isNullableNumber(group.change)
  ))
}

/**
 * 读取“利润率为什么变了”。30 秒上限和取消、超时、网络、服务端四类失败与分组利润相同（timedRead）；
 * 返回前再校验一次工作区，不一致就丢弃，不显示别的工作区的数字。
 */
export const getMarginChange = async (
  mode: MarginChangeMode,
  scope: MarginChangeScope,
  signal?: AbortSignal,
): Promise<MarginChangeResponse> => {
  const query = new URLSearchParams({
    mode,
    workspaceAdminAccountId: scope.workspaceAdminAccountId,
    workspaceCreatedAt: scope.workspaceCreatedAt,
  })
  const response = await timedRead(
    async (requestSignal) => {
      const body = await requestJson<MarginChangeResponse>(`/dashboard/margin-change?${query}`, { signal: requestSignal })
      // 缺字段的 200 响应不能交给页面渲染：当成无法识别的内容，显示失败提示和“重新读取”。
      if (!isMarginChangeResponse(body)) throw new Error('invalid margin change response')
      return body
    },
    signal,
    undefined,
    MARGIN_GENERIC_REASON,
  )
  if (response.mode !== mode) throw new ReadFailure('server', MARGIN_MODE_MISMATCH_REASON)
  if (
    response.workspaceAdminAccountId !== scope.workspaceAdminAccountId
    || response.workspaceCreatedAt !== scope.workspaceCreatedAt
  ) {
    throw new ReadFailure('server', MARGIN_WORKSPACE_MISMATCH_REASON)
  }
  return response
}
