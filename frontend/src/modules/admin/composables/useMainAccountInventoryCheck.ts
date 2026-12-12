import { onBeforeUnmount, ref, watch } from 'vue'
import { checkScopedRealConnections, ScopedCheckApiError } from '../api/mySites'
import type { ScopedCheckResult } from '../types/mySites'
import { t, te } from '@/locales'
import { safeScopedErrorText } from '../utils/scopedErrorText'
import { groupRegistrationLines } from '../utils/newAPIGroupRegistration'

type Account = { id: string; createdAt?: string; platform?: string } | null | undefined
const safe = (value: unknown) => { const text = typeof value === 'string' ? value : ''; return safeScopedErrorText(te(text) ? t(text) : text) }
export const confirmedMissingConnectionIds = (statuses: ScopedCheckResult['confirmedStatuses'] = {}, changed?: ReadonlySet<string>) =>
  Object.keys(statuses).filter(id => statuses[id] === 'missing' && !changed?.has(id))
export const missingCheckSummary = (count: number, dailyListUpdated = false) =>
  `已核对 ${count} 条失效关联。旧对接尚未清理完成，原记录不会用于日常调度。请稍后重新核对。${dailyListUpdated ? '日常列表已更新。' : ''}`

export const accountInventorySummary = (result: ScopedCheckResult) => {
  const statuses = Object.values(result.confirmedStatuses)
  const active = statuses.filter(v => v === 'active').length
  const missing = confirmedMissingConnectionIds(result.confirmedStatuses).length
  const unconfirmed = result.unconfirmedConnectionIds.length + result.changedConnectionIds.length
  const skipped = result.skippedConnectionIds.length
  if (result.cleanedConnectionIds === undefined || result.upstreamCleanupFailedCount === undefined) {
    return `本次确认 ${active} 条对接的主站账号仍在、${missing} 条已删除；${unconfirmed} 条未确认，${skipped} 条未检查。未返回清理结果，请读取最新对接状态确认。`
  }
  const cleaned = result.cleanedConnectionIds.length
  return `确认仍在 ${active} 条，已清理本地对接 ${cleaned} 条，${missing - cleaned} 条待下次继续，${unconfirmed} 条未确认，${skipped} 条不适用；上游 Key 清理异常 ${result.upstreamCleanupFailedCount} 条（见通知或本次详情）。不会删除仍存在的主站账号，也不修改它们的成本倍率和调度。`
}

/** The same explicit inventory operation is used on all three buttons; no polling. */
export function useMainAccountInventoryCheck(account: () => Account, reload: (current: () => boolean) => Promise<boolean>, registrationName?: (id: string) => string) {
  const busy = ref(false)
  const site = ref('')
  const summary = ref('')
  const error = ref('')
  const registrationLines = ref<string[]>([])
  let controller: AbortController | null = null
  let generation = 0
  function reset() {
    generation++
    controller?.abort()
    controller = null
    busy.value = false
    site.value = ''
    summary.value = ''
    registrationLines.value = []
    error.value = ''
  }
  watch(() => [account()?.id, account()?.createdAt, account()?.platform], reset, { flush: 'sync' })
  onBeforeUnmount(reset)
  async function run(siteId = '', owner: () => boolean = () => true) {
    const snapshot = account()
    if (busy.value || !snapshot?.id || !snapshot.createdAt || snapshot.platform !== 'sub2api' || !owner()) return
    const seq = ++generation
    const request = new AbortController()
    controller = request
    const current = () => seq === generation && controller === request && !request.signal.aborted && account()?.id === snapshot.id && account()?.createdAt === snapshot.createdAt && account()?.platform === 'sub2api' && owner()
    busy.value = true
    site.value = siteId
    summary.value = ''
    registrationLines.value = []
    error.value = ''
    let result: ScopedCheckResult | undefined
    let failure = ''
    try {
      try {
        result = await checkScopedRealConnections({ workspaceAdminAccountId: snapshot.id, workspaceCreatedAt: snapshot.createdAt, mode: 'inventory', ...(siteId ? { siteId } : { workspaceWide: true }) }, request.signal)
      } catch (err) {
        if (!current()) return
        if (err instanceof ScopedCheckApiError) {
          result = err.result
          failure = [err.message, err.detail, err.next].map(safe).filter(Boolean).join('；')
        } else failure = `主站账号核对结果未能取得：${safe(err instanceof Error ? err.message : '') || '原因无法确认'}；请重新读取本地对接状态并查看Hub后端记录。`
      }
      if (!current()) return
      if (result) {
        summary.value = accountInventorySummary(result)
        registrationLines.value = groupRegistrationLines(result.newAPIGroupRegistration, registrationName)
        const details = result.issues.map(issue => [issue.accountName, issue.detail, issue.next].map(safe).filter(Boolean).join('：'))
        failure = [failure, ...new Set(details)].filter(Boolean).join('；')
      }
      error.value = failure
      let read = false
      try { read = await reload(current) } catch { /* reload failure is reported below */ }
      if (!current()) return
      if (read) {
        const confirmedMissing = confirmedMissingConnectionIds(result?.confirmedStatuses).length
        if (confirmedMissing && result?.cleanedConnectionIds === undefined && !result?.storageUncertain) {
          summary.value = `${missingCheckSummary(confirmedMissing)} ${summary.value}`
        }
      } else {
        const reason = result?.cleanedConnectionIds?.length && !result.storageUncertain
          ? '本次清理结果已保存，但页面未取得最新资料，请刷新。'
          : result?.confirmedConnectionIds.length && !result.storageUncertain
            ? '账号状态已保存，但页面未能读取最新状态；请重新打开或点击刷新。'
            : '页面未能读取最新对接状态，请重新打开并检查 Hub 连接；本次结果尚未确认。'
        error.value = [error.value, reason].filter(Boolean).join('；')
      }
    } finally {
      if (seq === generation && controller === request) {
        controller = null
        busy.value = false
      }
    }
  }
  return { busy, site, summary, error, registrationLines, run, reset }
}
