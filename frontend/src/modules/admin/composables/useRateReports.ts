import { computed, onBeforeUnmount, onMounted, ref, shallowRef, watch, type Ref } from 'vue'
import { getNotificationPreferences, getRateReports, saveRateSettings, saveRateShown } from '../api/notifications'
import type { NotificationPreferencesResponse, NotificationSummaryResponse, RateReport, RateReportSettings, RateSchedule } from '../types/notifications'
import { reportClock, sameRateSettings } from '../utils/rateReports'

interface RateReportOptions {
  requestScope: () => { controller: AbortController; workspace: string; current: () => boolean; finish: () => void }
  ready: () => boolean
  visible: () => boolean
  dialogVisible: () => boolean
  presentDeferredCritical: () => boolean
  busy: Ref<boolean>
  refresh: () => void
  reason: (error: unknown) => string
  mayHaveSaved: (error: unknown) => boolean
}
type Selection = 'today' | 'latest' | 'first' | { until: string }
const invalidTime = '报表时间暂时无法读取，请重新加载站内通知设置'
const unsupported = '当前服务暂不支持涨跌报表'

export function useRateReports(options: RateReportOptions) {
  const schedule = shallowRef<RateSchedule | null>(null)
  const unavailable = ref('')
  const saving = ref(false)
  const saveError = ref('')
  const needsCheck = ref(false)
  const open = ref(false)
  const report = shallowRef<RateReport | null>(null)
  const selected = ref(-1)
  const slot = computed(() => report.value?.slots[selected.value])
  const loading = ref(false)
  const loadError = ref('')
  const shownError = ref('')
  const autoError = ref('')
  let offset = 0
  let shownThrough = 0
  let pendingUntil = 0
  let lastResponse = 0
  let timer: ReturnType<typeof setTimeout> | undefined
  let observer: MutationObserver | undefined
  let request: AbortController | undefined
  let target: { day?: string; selection: Selection } = { selection: 'today' }
  const active = () => options.ready() && options.visible()
  const now = () => Date.now() + offset
  const clearWait = () => {
    clearTimeout(timer)
    observer?.disconnect()
    observer = undefined
  }
  const cancelLoad = () => {
    request?.abort()
    request = undefined
    loading.value = false
  }
  const pause = () => {
    clearWait()
    cancelLoad()
    open.value = saving.value = false
    report.value = null
    autoError.value = loadError.value = shownError.value = ''
    pendingUntil = 0
  }
  const reset = () => {
    schedule.value = null
    needsCheck.value = false
    unavailable.value = saveError.value = ''
    shownThrough = lastResponse = offset = 0
  }
  const accept = (value: Pick<NotificationPreferencesResponse, 'rateSchedule' | 'serverTime'>) => {
    if (value.rateSchedule?.shownThrough) shownThrough = Math.max(shownThrough, Date.parse(value.rateSchedule.shownThrough))
    const server = value.serverTime ? Date.parse(value.serverTime) : 0
    if (server && server < lastResponse) return
    lastResponse = server
    offset = server - Date.now()
    schedule.value = value.rateSchedule ?? null
    unavailable.value = value.rateSchedule ? '' : value.rateSchedule === undefined && !('preferenceWarning' in value && value.preferenceWarning) ? unsupported : invalidTime
  }

  const check = () => {
    clearWait()
    if (!active() || !schedule.value?.enabled || saving.value) return
    const time = now()
    const { next, due } = reportClock(schedule.value, time)
    timer = setTimeout(check, next - time)
    if (!due || due <= Math.max(shownThrough, pendingUntil) || open.value || options.busy.value || request || autoError.value || shownError.value) return
    if (options.dialogVisible()) {
      observer = new MutationObserver(() => { if (!options.dialogVisible()) check() })
      observer.observe(document.body, { subtree: true, childList: true, attributes: true, attributeFilter: ['style', 'class', 'open'] })
      return
    }
    if (!options.presentDeferredCritical()) void load(undefined, 'latest', true)
  }
  const sync = (value: NotificationPreferencesResponse | NotificationSummaryResponse) => {
    accept(value)
    if (!open.value) shownError.value = ''
    autoError.value = ''
    check()
  }
  const save = async (draft: RateReportSettings) => {
    if (!options.ready() || saving.value || needsCheck.value) return false
    const scope = options.requestScope()
    saving.value = true
    saveError.value = ''
    try {
      try {
        const result = await saveRateSettings(scope.workspace, draft, scope.controller.signal)
        if (!scope.current()) return false
        accept(result)
      } catch (error) {
        if (!scope.current()) return false
        if (!options.mayHaveSaved(error)) {
          saveError.value = `报表时间没有保存，${options.reason(error)}。保留原时间和本页修改，请核对后重试。`
          return false
        }
        try {
          const result = await getNotificationPreferences(scope.workspace, scope.controller.signal)
          if (!scope.current()) return false
          if (!result.rateSchedule) throw new Error(invalidTime)
          accept(result)
          if (!sameRateSettings(result.rateSchedule, draft)) {
            saveError.value = `报表时间保存结果与修改不一致，${options.reason(error)}。已重新读取设置，本页修改已保留，请核对后重试。`
            return false
          }
        } catch (readError) {
          if (scope.current()) {
            needsCheck.value = true
            saveError.value = `报表时间保存结果未确认，${options.reason(error)}。重新读取失败，${options.reason(readError)}。请重新读取设置，核对后再保存。`
          }
          return false
        }
      }
      cancelLoad()
      autoError.value = ''
      options.refresh()
      return true
    } finally {
      scope.finish()
      if (scope.current()) { saving.value = false; check() }
    }
  }

  const load = async (day: string | undefined, selection: Selection, automatic = false) => {
    if (!active()) return
    cancelLoad()
    const scope = options.requestScope()
    request = scope.controller
    if (!automatic) {
      open.value = true
      target = { day, selection }
      loading.value = true
      loadError.value = shownError.value = autoError.value = ''
    }
    try {
      const result = await getRateReports(scope.workspace, day, scope.controller.signal)
      if (!scope.current()) return
      const elapsedNow = now()
      accept(result)
      const latest = result.slots.at(-1)
      if (automatic) {
        if (!active() || !schedule.value?.enabled || !sameRateSettings(result.rateSchedule, schedule.value)) return
        const due = reportClock(schedule.value, Math.max(elapsedNow, now())).due
        if (!due || !latest || Date.parse(latest.until) !== due || due <= shownThrough || options.busy.value || options.dialogVisible() || options.presentDeferredCritical()) return
        open.value = true
        shownError.value = loadError.value = ''
      }
      report.value = result
      selected.value = selection === 'today' ? -1 : selection === 'latest' ? result.slots.length - 1 :
        selection === 'first' ? (result.slots.length ? 0 : -1) : result.slots.findIndex(item => Date.parse(item.until) === Date.parse(selection.until))
    } catch (error) {
      if (scope.current()) {
        const message = `${day ?? '今天'}涨跌记录读取失败，${options.reason(error)}。这期未记为已展示，请重试。`
        if (automatic) autoError.value = message
        else loadError.value = message
      }
    } finally {
      scope.finish()
      if (scope.current()) {
        request = undefined
        loading.value = false
        if (automatic && !open.value && (options.busy.value || options.dialogVisible())) check()
      }
    }
  }
  const close = () => {
    cancelLoad()
    open.value = false
    report.value = null
    selected.value = -1
  }
  const select = (index: number) => {
    cancelLoad()
    loadError.value = shownError.value = ''
    selected.value = index
  }
  const retry = () => load(target.day, target.selection)
  const retryAuto = () => { autoError.value = ''; check() }
  const markShown = async () => {
    const until = slot.value?.until
    if (!active() || !until || Math.max(shownThrough, pendingUntil) >= Date.parse(until)) return
    pendingUntil = Date.parse(until)
    const scope = options.requestScope()
    try {
      const shown = await saveRateShown(scope.workspace, until, scope.controller.signal)
      if (scope.current()) shownThrough = Math.max(shownThrough, Date.parse(shown))
    } catch (error) {
      if (scope.current() && slot.value?.until === until && shownThrough < Date.parse(until)) {
        shownError.value = `已展示，但进度未确认，稍后可能再次弹出。${options.reason(error)}。请重新读取本期核对进度。`
      }
    } finally {
      scope.finish()
      if (scope.current() && pendingUntil === Date.parse(until)) pendingUntil = 0
    }
  }
  const retryShown = () => {
    if (slot.value && report.value) void load(report.value.date, { until: slot.value.until })
  }
  const visibility = () => {
    if (!options.visible()) {
      clearWait()
      request?.abort()
      request = undefined
    } else if (open.value && loading.value) void retry()
    else check()
  }
  watch([options.busy, open], check, { flush: 'post' })
  onMounted(() => {
    window.addEventListener('focus', check)
    document.addEventListener('visibilitychange', visibility)
  })
  onBeforeUnmount(() => {
    window.removeEventListener('focus', check)
    document.removeEventListener('visibilitychange', visibility)
  })
  return {
    schedule, unavailable, saving, saveError, needsCheck, save, sync, pause, reset, check,
    open, report, selected, slot, loading, loadError, shownError, autoError,
    load, close, select, retry, retryAuto, markShown, retryShown,
  }
}
