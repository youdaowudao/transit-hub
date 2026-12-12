import { computed, onBeforeUnmount, ref, shallowRef, watch, type Ref } from 'vue'
import { getGroupProfitToday, type GroupProfitTodayResponse } from '../api/dashboardAdmin'
import { ReadFailure, GENERIC_SERVER_REASON, WORKSPACE_MISMATCH_REASON } from '../api/timedRead'
import { getDashboardDataSnapshot } from './useDashboardDataCache'
import { buildGroupProfitView } from '../utils/groupProfitBreakdown'
import { safeScopedErrorText } from '../utils/scopedErrorText'
import { groupCostObservedTime, singaporeDay } from '../utils/upstream'

export const useGroupMarginToday = (workspace: Ref<string>, active: Ref<boolean>, now: Ref<number>) => {
  const source = shallowRef<GroupProfitTodayResponse>()
  const pending = shallowRef<AbortController>()
  const error = ref('')
  const day = computed(() => singaporeDay(now.value))
  const today = computed(() => {
    if (!source.value || source.value.date !== day.value || source.value.workspaceAdminAccountId !== workspace.value) return
    const { rows, issues } = buildGroupProfitView(source.value)
    return {
      time: groupCostObservedTime(source.value.collectedAt).slice(11, 16),
      margins: new Map(rows.map(row => [row.groupId, row.margin])),
      hasIssues: issues.length > 0,
    }
  })

  const selectLatest = (result = getDashboardDataSnapshot(workspace.value)?.groupProfit) => {
    if (!result || result.workspaceAdminAccountId !== workspace.value || result.date !== singaporeDay(Date.now())) return
    const time = Date.parse(result.collectedAt)
    if (!Number.isFinite(time)) return
    if (!source.value || source.value.date !== result.date || time > Date.parse(source.value.collectedAt)) {
      source.value = result
      error.value = ''
    }
  }
  const cancel = () => {
    pending.value?.abort()
    pending.value = undefined
    error.value = ''
  }
  watch([workspace, day], () => { cancel(); source.value = undefined }, { flush: 'sync' })
  watch(active, open => { if (open) selectLatest(); else cancel() }, { flush: 'sync' })
  onBeforeUnmount(cancel)

  const read = async () => {
    if (pending.value || !active.value || today.value) return
    const controller = new AbortController()
    const startDay = singaporeDay(Date.now())
    const scope = workspace.value
    const current = () => pending.value === controller && workspace.value === scope && startDay === singaporeDay(Date.now())
    pending.value = controller
    error.value = ''
    try {
      const result = await getGroupProfitToday(controller.signal)
      if (!current()) return
      if (result.workspaceAdminAccountId !== scope) error.value = WORKSPACE_MISMATCH_REASON
      else if (result.date !== startDay) error.value = '返回的数据不属于新加坡今天'
      else if (!Number.isFinite(Date.parse(result.collectedAt))) error.value = '无法确认数据采集时间'
      else selectLatest(result)
    } catch (caught) {
      if (current()) error.value = caught instanceof ReadFailure ? safeScopedErrorText(caught.reason) || GENERIC_SERVER_REASON : GENERIC_SERVER_REASON
    } finally {
      if (pending.value === controller) pending.value = undefined
    }
  }
  return { today, pending, error, selectLatest, read }
}
