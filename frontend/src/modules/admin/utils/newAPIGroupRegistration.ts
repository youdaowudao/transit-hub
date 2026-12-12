import type { NewAPIGroupRegistration } from '../types/mySites'
import { safeScopedErrorText } from './scopedErrorText'

const isObject = (value: unknown): value is Record<string, unknown> =>
  value != null && typeof value === 'object' && !Array.isArray(value)
const isCount = (value: unknown): value is number => typeof value === 'number' && Number.isSafeInteger(value) && value >= 0
const isText = (value: unknown): value is string => typeof value === 'string' && value.trim().length > 0 && value.length <= 512 && !/[\u0000-\u001f\u007f-\u009f]/.test(value)

/** Undefined means an older response had no registration result. Null is an
 * unconfirmed registration result; it never invalidates the enclosing operation. */
export function parseNewAPIGroupRegistration(value: unknown, scheduled = false): NewAPIGroupRegistration | null | undefined {
  if (value === undefined) return undefined
  if (!isObject(value) || !isCount(value.updated) || !isCount(value.unchanged) || !isCount(value.unconfirmed)) return null
  const issues: NonNullable<NewAPIGroupRegistration['issues']> = []
  if (value.issues !== undefined) {
    if (!Array.isArray(value.issues)) return null
    for (const issue of value.issues) {
      if (!isObject(issue) || !isText(issue.detail) || !isText(issue.next)
        || (issue.accountId !== undefined && !isText(issue.accountId))
        || (issue.accountName !== undefined && !isText(issue.accountName))) return null
      issues.push({
        ...(!scheduled && typeof issue.accountId === 'string' ? { accountId: safeScopedErrorText(issue.accountId) } : {}),
        ...(!scheduled && typeof issue.accountName === 'string' ? { accountName: safeScopedErrorText(issue.accountName) } : {}),
        detail: safeScopedErrorText(issue.detail),
        next: safeScopedErrorText(issue.next),
      })
    }
  }
  return { updated: value.updated, unchanged: value.unchanged, unconfirmed: value.unconfirmed,
    ...(issues.length ? { issues: scheduled ? issues.slice(0, 1) : issues } : {}) }
}

export function groupRegistrationLines(value: NewAPIGroupRegistration | null | undefined, accountName?: (id: string) => string): string[] {
  if (value === undefined) return []
  if (value === null) return ['New API 分组登记结果无法确认；请在分组健康手动刷新后核对主站账号。原核对或刷新结果仍保留。']
  if (!value.updated && !value.unchanged && !value.unconfirmed) return []
  return [
    `New API 分组登记：${value.updated} 个已更新、${value.unchanged} 个登记值相同或无需更新、${value.unconfirmed} 个未确认。`,
    ...(value.issues ?? []).map(issue => [issue.accountName || (issue.accountId ? accountName?.(issue.accountId) || '未命名账号' : ''), issue.detail, issue.next].filter(Boolean).join('；')),
  ]
}

export const inventoryGroupRegistrationHelp = '确认主站已删除账号后，自动清理对应的本地对接和调价来源，不修改主站账号状态。使用管理 Key 核对时保留上游 Key。使用管理员令牌登录时，系统创建且确认没有其他对接使用的上游 Key 也会尝试删除。如已有最近确认的 New API Key 分组资料，同时补齐或更新主站的上游分组名称；主站会关闭 New API 不支持的旧成本和名称同步开关。'
export const refreshGroupRegistrationHelp = '刷新时会把已核对的 New API Key 上游分组名称登记到主站，仅用于公开倍率显示；不会修改实际成本倍率、账号名称、备注、调度或上游 Key。主站会关闭 New API 不支持的旧成本和名称同步开关。登记值相同时不发送更新请求。'
export const healthNavigationGroupRegistrationHelp = '进入后自动刷新可能登记已确认的 New API 上游分组名称；只用于公开倍率显示，不修改实际成本倍率、账号名称、备注或调度。'
