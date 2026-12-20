import { costFailureText, isVideoSite, nextSingaporeMidnight, singaporeDay, upstreamRefreshRejectedKey, upstreamSiteAuthUnconfirmed } from '../utils/upstream'
import { safeScopedErrorText } from '../utils/scopedErrorText'
import { computed, inject, onActivated, onBeforeUnmount, onDeactivated, onMounted, ref, watch } from 'vue'
import { useAdminAccounts } from './useAdminAccounts'
import { NotificationControllerKey } from './useNotifications'
import {
  createUpstreamSite,
  listUpstreamSites,
  removeUpstreamSite,
  streamSyncAllUpstreamSites,
  syncAllUpstreamSites,
  syncUpstreamSite,
  updateUpstreamSiteEnabled,
  updateUpstreamSitePinned,
  updateUpstreamSite,
  updateSiteSettings, updatePriceAdapter,
} from '../api/upstream'
import type { CreateUpstreamSiteOptions, SiteSettings, SiteSyncRetry, UpstreamFailure, SiteSyncState, UpstreamMetricValue, UpstreamMetrics, UpstreamSite, UpstreamSiteForm, UpstreamSiteResponse } from '../types/upstream'

const logoClasses = [
  'bg-primary/10 text-primary border-primary/20',
  'bg-accent/10 text-accent border-accent/20',
  'bg-warning/10 text-warning border-warning/20',
  'bg-signal/10 text-signal border-signal/20',
]

const createSiteId = (): string => {
  if (typeof crypto !== 'undefined' && 'randomUUID' in crypto) return crypto.randomUUID()
  return `${Date.now()}-${Math.random().toString(16).slice(2)}`
}

const siteLogo = (name: string): string => name.trim().charAt(0).toUpperCase() || 'U'

const emptyMetric = (): UpstreamMetricValue => ({ value: null, display: '-' })
const noCurrentWorkspaceKey = 'admin.adminAccounts.errors.noCurrentAccount'

const normalizeSyncRetry = (retry: SiteSyncRetry | undefined): SiteSyncRetry | undefined => {
  if (!retry || !['waiting', 'running', 'exhausted', 'stopped'].includes(retry.phase) ||
      !Number.isInteger(retry.attempted) || retry.attempted < 1 || retry.attempted > 6) return undefined
  return { ...retry, errorKey: typeof retry.errorKey === 'string' ? retry.errorKey : undefined, errorDetail: safeScopedErrorText(retry.errorDetail) }
}

const safeUpstreamErrorKey = (error: unknown): string => {
  const key = error instanceof Error ? error.message.trim() : ''
  if (key === noCurrentWorkspaceKey || /^(?:admin\.upstream\.errors\.[A-Za-z][A-Za-z0-9]*|auth\.errors\.unauthorized)$/.test(key)) return key
  return 'admin.upstream.errors.unknown'
}

const normalizeMetrics = (metrics: UpstreamSiteResponse['metrics'] | null | undefined): UpstreamMetrics => {
  const singaporeDate = singaporeDay(Date.now())
  const usable = metrics?.todayConsumeTimezone === 'Asia/Singapore' && metrics.todayConsumeDate === singaporeDate && metrics.todayConsume?.value != null && Number.isFinite(metrics.todayConsume.value) && metrics.todayConsume.value >= 0
  const legacy = metrics?.todayConsumeTimezone !== 'Asia/Singapore'
  return {
    todayConsumeDate: metrics?.todayConsumeDate,
    todayConsumeTimezone: metrics?.todayConsumeTimezone,
    todayConsumeErrorDetail: legacy ? "旧费用尚未按新加坡日期重新读取，请同步这个站点；此操作不会修改主站。" + (metrics?.todayConsumeErrorDetail ? " " + metrics.todayConsumeErrorDetail : metrics?.todayConsumeErrorKey ? " " + costFailureText(metrics.todayConsumeErrorKey) : "") : metrics?.todayConsumeErrorDetail,
    todayConsumeAt: metrics?.todayConsumeAt,
    todayConsumeStatus: metrics?.todayConsumeStatus,
    todayConsumeErrorKey: metrics?.todayConsumeErrorKey,
    todayConsumeUpstreamCode: metrics?.todayConsumeUpstreamCode,
    todayConsumeHTTPStatus: metrics?.todayConsumeHTTPStatus,
    todayConsumeFailedAt: metrics?.todayConsumeFailedAt,
    displayCurrency: metrics?.displayCurrency,
    balance: metrics?.balance ?? emptyMetric(),
    todayConsume: usable ? metrics!.todayConsume : emptyMetric(),
    todayNetConsume: metrics?.todayNetConsume,
    totalConsume: metrics?.totalConsume ?? emptyMetric(),
    historyRecharge: metrics?.historyRecharge ?? emptyMetric(),
    subscriptionExpireAt: metrics?.subscriptionExpireAt,
    group: metrics?.group ?? { id: '', name: '-', platform: null, multiplier: null, multiplierDisplay: '-' },
    groups: Array.isArray(metrics?.groups) ? metrics.groups : [],
  }
}

const siteForDate = (site: UpstreamSite, singaporeDate: string): UpstreamSite => {
  if (!isVideoSite(site)) return site
  const netCost = site.metrics.todayNetConsume?.date === singaporeDate ? site.metrics.todayNetConsume : undefined
  const value = netCost?.value
  const available = value != null && Number.isFinite(value) && value >= 0
  return { ...site, metrics: {
    ...site.metrics,
    todayNetConsume: netCost,
    todayConsume: available ? { value, display: value.toFixed(2) } : emptyMetric(),
    todayConsumeStatus: available ? 'ok' : 'unreadable',
    todayConsumeErrorDetail: available ? undefined :
      safeScopedErrorText(netCost?.error) ||
      '尚未取得今日扣费和退款，请点本站的「刷新」查看净消费。不会修改主站。',
  } }
}

// Only a confirmed amount may supplement a site response for the same account.
const withNewerNetCost = (site: UpstreamSite, source: UpstreamSite | UpstreamSiteResponse): UpstreamSite => {
  // Disabling clears the snapshot. Only a fresh site response can start it again.
  if (!site.enabled || !site.metrics.todayNetConsume?.checkedAt || source.enabled === false || !isVideoSite(site) || !isVideoSite(source) ||
      site.id !== source.id || site.baseUrl !== source.baseUrl || site.platform !== source.platform || site.account !== source.account) {
    return site
  }
  const netCost = source.metrics?.todayNetConsume
  if (!netCost?.checkedAt || netCost.value == null || netCost.date !== singaporeDay(Date.now())) return site
  const current = site.metrics.todayNetConsume
  const currentTime = current?.checkedAt ?? 0
  if (currentTime > netCost.checkedAt || (currentTime === netCost.checkedAt && current?.value != null)) return site
  return { ...site, metrics: { ...site.metrics, todayNetConsume: netCost } }
}

const normalizeSite = (site: UpstreamSiteResponse, logoBg: string, current?: UpstreamSite): UpstreamSite => {
  const settings = { ...(site.settings ?? { balanceThreshold: null }) }
  // An older response may omit the switch. Never revive a saved opt-out from its cached net amount.
  if (settings.videoSite == null && current?.settings.videoSite != null) settings.videoSite = current.settings.videoSite
  const metrics = normalizeMetrics(site.metrics)
  if (settings.videoSite == null && metrics.todayNetConsume) settings.videoSite = true
  if (settings.videoSite === false || site.enabled === false) delete metrics.todayNetConsume
  return {
    ...site,
    syncRetry: normalizeSyncRetry(site.syncRetry),
    groupRatesWarning: site.groupRatesWarning ? {
      message: safeScopedErrorText(site.groupRatesWarning.message),
      detail: safeScopedErrorText(site.groupRatesWarning.detail),
      next: safeScopedErrorText(site.groupRatesWarning.next),
    } : undefined,
    enabled: site.enabled ?? true,
    metrics,
    settings,
    logo: siteLogo(site.name),
    logoBg,
  }
}

export const useUpstreamSites = () => {
  const notifications = inject(NotificationControllerKey, null)
  const { currentAccount } = useAdminAccounts()
  const workspaceId = computed(() => currentAccount.value?.id ?? '')
  const sites = ref<UpstreamSite[]>([])
  const isAdding = ref(false)
  const isForceSaving = ref(false)
  const isRefreshing = ref(false)
  const addErrorKey = ref<string | null>(null)
  const addFailure = ref<UpstreamFailure | null>(null)
  const clearAddFailure = () => { addErrorKey.value = null; addFailure.value = null }
  const enabledUpdatingIds = ref(new Set<string>())
  const enabledErrorKeys = ref(new Map<string, string>())
  const pinnedUpdatingIds = ref(new Set<string>())
  const pinnedErrorKeys = ref(new Map<string, string>())
  const siteSyncStates = ref(new Map<string, SiteSyncState>())
  const retryReadErrors = ref(new Map<string, { detail?: string; stopped: boolean }>())
  const syncingSiteIds = ref(new Set<string>())
  const siteOperationVersions = ref(new Map<string, number>())
  const pendingSiteOperations = ref(new Set<string>())
  const enabledSiteCount = computed(() => sites.value.filter((site) => site.enabled).length)
  const connectedCount = computed(() => sites.value.filter(site =>
    site.enabled && site.syncRetry?.phase !== 'stopped' &&
    !upstreamSiteAuthUnconfirmed(site, siteSyncStates.value.get(site.id)) &&
    (site.status === 'connected' || site.status === 'syncing'),
  ).length)

  // Reading and mutations have separate generations: an older finally must not
  // invalidate the result of a newer mutation. Each workspace owns its maps.
  let epoch = 0
  let disposed = false
  let operationVersions = new Map<string, number>()
  let pending = new Map<string, number>()
  let removedIds = new Set<string>()
  let streamController: AbortController | undefined
  const doneTimers = new Set<ReturnType<typeof setTimeout>>()
  const invalidateRead = (id: string) => {
    const next = new Map(siteOperationVersions.value)
    next.set(id, (next.get(id) ?? 0) + 1)
    siteOperationVersions.value = next
  }
  const beginOperation = (id: string, ownsSite = true) => {
    invalidateRead(id)
    // Only editing replaces the site fields. Independent fields and syncs use
    // the existing read generation; they never supersede an in-flight edit.
    const operations = ownsSite ? operationVersions : siteOperationVersions.value
    const version = ownsSite ? (operations.get(id) ?? 0) + 1 : operations.get(id)!
    if (ownsSite) operations.set(id, version)
    else if (!operationVersions.has(id)) operationVersions.set(id, 0)
    pending.set(id, (pending.get(id) ?? 0) + 1)
    pendingSiteOperations.value = new Set(pending.keys())
    return { id, version, epoch, workspace: workspaceId.value, operations, pending }
  }
  type Operation = ReturnType<typeof beginOperation>
  const sameWorkspace = (token: { epoch: number; workspace: string }) => !disposed && token.epoch === epoch && token.workspace === workspaceId.value
  const isCurrent = (token: Operation) => sameWorkspace(token) && (token.operations === operationVersions ? operationVersions : siteOperationVersions.value).get(token.id) === token.version
  const finishOperation = (token: Operation) => {
    const count = (token.pending.get(token.id) ?? 1) - 1
    if (count > 0) token.pending.set(token.id, count)
    else token.pending.delete(token.id)
    if (sameWorkspace(token)) {
      invalidateRead(token.id)
      pendingSiteOperations.value = new Set(pending.keys())
    }
  }
  const applySite = (remote: UpstreamSiteResponse, preserveWarning = false) => {
    const index = sites.value.findIndex(site => site.id === remote.id)
    if (index < 0 || removedIds.has(remote.id)) return
    const current = sites.value[index]!
    // 同步不会改置顶；逐站结果保留本地置顶，避免较早的同步结果覆盖刚保存的置顶。
    const next = withNewerNetCost(normalizeSite({ ...remote, pinned: current.pinned }, current.logoBg, current), current)
    if (preserveWarning && remote.groupRatesWarning === undefined) next.groupRatesWarning = current.groupRatesWarning
    retryReadErrors.value.delete(remote.id)
    const syncState = siteSyncStates.value.get(remote.id)
    if (current.syncRetry && syncState?.phase === 'error' &&
        (syncState.errorKey === 'admin.upstream.errors.rateLimited' || next.status === 'connected' && !next.syncRetry)) {
      siteSyncStates.value.delete(remote.id)
    }
    sites.value[index] = next
  }

  const applyNetCost = (remote: UpstreamSiteResponse) => {
    const index = sites.value.findIndex(site => site.id === remote.id)
    const current = sites.value[index]
    if (current?.enabled && !removedIds.has(remote.id)) sites.value[index] = withNewerNetCost(current, remote)
  }

  const loadSites = async () => {
    const token = { epoch, workspace: workspaceId.value }
    const versions = new Map(siteOperationVersions.value)
    try {
      const remoteSites = await listUpstreamSites()
      if (!sameWorkspace(token)) return
      // Keep objects changed since this initial/cache load began, including
      // deletions (their version remains even after the object is removed).
      const result = remoteSites.flatMap((remote, index) => {
        if (removedIds.has(remote.id)) return []
        const current = sites.value.find(site => site.id === remote.id)
        if ((versions.get(remote.id) ?? 0) !== (siteOperationVersions.value.get(remote.id) ?? 0)) {
          if (current) return [current]
          if (removedIds.has(remote.id)) return []
          // A stream may start before the initial objects have loaded.
        }
        retryReadErrors.value.delete(remote.id)
        const next = normalizeSite(remote, current?.logoBg ?? logoClasses[index % logoClasses.length]!, current)
        return [current ? withNewerNetCost(next, current) : next]
      })
      const ids = new Set(result.map(site => site.id))
      for (const current of sites.value) if (!ids.has(current.id) && (versions.get(current.id) ?? 0) !== (siteOperationVersions.value.get(current.id) ?? 0)) result.push(current)
      sites.value = result
    } catch {
      // Initial cache failure must not erase a newer operation's site objects.
    }
  }

  const readSiteSnapshot = async (id: string, signal?: AbortSignal, expectedWorkspace = workspaceId.value): Promise<boolean> => {
    if (disposed || signal?.aborted || expectedWorkspace !== workspaceId.value || pending.has(id)) return false
    const token = { epoch, workspace: workspaceId.value }
    const version = siteOperationVersions.value.get(id) ?? 0
    const remote = await listUpstreamSites(id, signal)
    if (!sameWorkspace(token) || signal?.aborted || pending.has(id) || version !== (siteOperationVersions.value.get(id) ?? 0)) return false
    // The API validates this too; retain the guard for adapters/test doubles.
    if (!Array.isArray(remote) || remote.length !== 1 || remote[0]?.id !== id || !remote[0]?.metrics || !Array.isArray(remote[0].metrics.groups)) throw new Error('本站缓存返回内容不完整，请检查 Hub 服务读取日志后重试；不会修改主站。')
    if (!sites.value.some(site => site.id === id)) return false
    applySite(remote[0], true)
    if (remote[0].status === 'connected' && siteSyncStates.value.get(id)?.errorKey === upstreamRefreshRejectedKey) siteSyncStates.value.delete(id)
    invalidateRead(id)
    return true
  }

  const visible = ref(typeof document !== 'undefined' && document.visibilityState !== 'hidden')
  const pageActive = ref(true)
  const siteDisplayDate = ref(singaporeDay(Date.now()))
  const hasNetCosts = computed(() => sites.value.some(site => site.metrics.todayNetConsume != null))
  const displayedSites = computed(() => sites.value.map(site => siteForDate(site, siteDisplayDate.value)))
  let netCostMidnight: ReturnType<typeof setTimeout> | undefined
  const updateNetCostClock = () => {
    clearTimeout(netCostMidnight)
    const now = Date.now()
    siteDisplayDate.value = singaporeDay(now)
    if (visible.value && pageActive.value && hasNetCosts.value) {
      netCostMidnight = setTimeout(updateNetCostClock, Math.max(1, nextSingaporeMidnight(now) - now))
    }
  }
  watch(hasNetCosts, updateNetCostClock)
  const retrySiteIds = computed(() => {
    if (!visible.value || !pageActive.value) return []
    return sites.value.filter(site => site.enabled && !retryReadErrors.value.get(site.id)?.stopped &&
      (site.syncRetry?.phase === 'waiting' || site.syncRetry?.phase === 'running')).map(site => site.id)
  })
  let retryTimer: ReturnType<typeof setTimeout> | undefined
  const retryReads = new Map<string, AbortController>()

  const readRetryProgress = async (id: string) => {
    if (pending.has(id) || retryReads.has(id)) return
    const owner = { epoch, workspace: workspaceId.value }
    const version = siteOperationVersions.value.get(id) ?? 0
    const controller = new AbortController()
    retryReads.set(id, controller)
    try {
      await readSiteSnapshot(id, controller.signal, owner.workspace)
    } catch (error) {
      if (!sameWorkspace(owner) || controller.signal.aborted || pending.has(id) ||
          version !== (siteOperationVersions.value.get(id) ?? 0)) return
      const key = safeUpstreamErrorKey(error)
      const failure = error instanceof Error && 'failure' in error ? error.failure as UpstreamFailure | undefined : undefined
      retryReadErrors.value.set(id, {
        detail: safeScopedErrorText(failure?.errorDetail) || costFailureText(key),
        stopped: key === 'admin.upstream.errors.siteNotFound' || key === 'auth.errors.unauthorized' || key === noCurrentWorkspaceKey,
      })
    } finally {
      if (retryReads.get(id) === controller) retryReads.delete(id)
    }
  }

  const updateRetryPolling = () => {
    const ids = retrySiteIds.value
    for (const [id, controller] of retryReads) {
      if (!ids.includes(id)) {
        controller.abort()
        retryReads.delete(id)
      }
    }
    if (ids.length === 0) {
      clearTimeout(retryTimer)
      retryTimer = undefined
    } else if (retryTimer === undefined) {
      retryTimer = setTimeout(() => {
        retryTimer = undefined
        for (const id of retrySiteIds.value) void readRetryProgress(id)
        updateRetryPolling()
      }, 5000)
    }
  }
  watch(retrySiteIds, updateRetryPolling, { flush: 'sync' })
  const updateVisibility = () => {
    visible.value = document.visibilityState !== 'hidden'
    updateNetCostClock()
    if (visible.value) for (const id of retrySiteIds.value) void readRetryProgress(id)
  }
  onMounted(() => document.addEventListener('visibilitychange', updateVisibility))
  onActivated(() => { pageActive.value = true; updateNetCostClock() })
  onDeactivated(() => { pageActive.value = false; updateNetCostClock() })

  const addSite = async (form: UpstreamSiteForm, pinned = false, options?: CreateUpstreamSiteOptions): Promise<boolean> => {
    if (isAdding.value) return false
    const token = { epoch, workspace: workspaceId.value }
    isAdding.value = true
    isForceSaving.value = options?.forceSave === true
    clearAddFailure()
    try {
      const site = await (options?.forceSave ? createUpstreamSite(form, pinned, options) : pinned ? createUpstreamSite(form, true) : createUpstreamSite(form))
      if (!sameWorkspace(token)) return false
      removedIds.delete(site.id)
      invalidateRead(site.id)
      sites.value.unshift(normalizeSite(site, logoClasses[sites.value.length % logoClasses.length]!))
      return true
    } catch (error) {
      if (sameWorkspace(token)) {
        addErrorKey.value = safeUpstreamErrorKey(error)
        addFailure.value = error instanceof Error && 'failure' in error ? (error.failure as UpstreamFailure | undefined) ?? null : null
      }
      return false
    } finally {
      if (sameWorkspace(token)) { isAdding.value = false; isForceSaving.value = false }
    }
  }

  const updateSite = async (id: string, form: UpstreamSiteForm): Promise<boolean> => {
    const token = beginOperation(id)
    const readVersion = siteOperationVersions.value.get(id)
    isAdding.value = true
    clearAddFailure()
    try {
      const nextSite = await updateUpstreamSite(id, form)
      if (!isCurrent(token)) return false
      const current = sites.value.find(site => site.id === id)
      if (!current || removedIds.has(id)) return false
      // A later disable can revoke the bill snapshot without cancelling this edit.
      // Keep the saved fields, but let the next refresh repopulate a cleared bill.
      const billCleared = readVersion !== siteOperationVersions.value.get(id) &&
        !current.metrics.todayNetConsume?.checkedAt && nextSite.metrics?.todayNetConsume?.checkedAt
      applySite({
        ...nextSite, enabled: current.enabled,
        metrics: billCleared ? { ...nextSite.metrics, todayNetConsume: undefined } : nextSite.metrics,
        settings: { ...nextSite.settings, balanceThreshold: current.settings.balanceThreshold, priceAdapter: current.settings.priceAdapter },
      })
      if (nextSite.status === 'connected' && [form.password, form.accessToken, form.refreshToken].some(value => value.trim() !== '') && siteSyncStates.value.get(id)?.errorKey === upstreamRefreshRejectedKey) siteSyncStates.value.delete(id)
      return true
    } catch (error) {
      if (isCurrent(token)) {
        addErrorKey.value = safeUpstreamErrorKey(error)
        addFailure.value = error instanceof Error && 'failure' in error ? (error.failure as UpstreamFailure | undefined) ?? null : null
      }
      return false
    } finally {
      finishOperation(token)
      if (sameWorkspace(token)) isAdding.value = false
    }
  }

  const saveSiteSettings = async (id: string, settings: SiteSettings): Promise<void> => {
    const token = beginOperation(id, false)
    const submitted = { balanceThreshold: settings.balanceThreshold }
    try {
      await updateSiteSettings(id, submitted)
      if (!sameWorkspace(token)) return
      const site = sites.value.find(site => site.id === id)
      if (site) site.settings.balanceThreshold = submitted.balanceThreshold
    } finally {
      finishOperation(token)
    }
  }

  const savePriceAdapter = async (id: string, adapter: import('../types/upstream').PriceAdapter): Promise<void> => {
    const token = beginOperation(id, false)
    try {
      const result = await updatePriceAdapter(id, adapter)
      if (!sameWorkspace(token)) return
      const site = sites.value.find(site => site.id === id)
      if (site) site.settings.priceAdapter = result.priceAdapter
    } finally {
      finishOperation(token)
    }
  }

  const syncSite = async (id: string) => {
    if (!sites.value.find(site => site.id === id)?.enabled || pending.has(id) || removedIds.has(id)) return
    const token = beginOperation(id, false)
    try {
      const nextSite = await syncUpstreamSite(id)
      if (isCurrent(token)) applySite(nextSite)
      else if (sameWorkspace(token)) applyNetCost(nextSite)
    } finally {
      finishOperation(token)
    }
  }

  const refreshSingleSite = async (id: string) => {
    if (!sites.value.find(site => site.id === id)?.enabled || syncingSiteIds.value.has(id) || pending.has(id) || removedIds.has(id)) return
    const token = beginOperation(id, false)
    let reconcileAuth = false
    siteSyncStates.value.delete(id)
    syncingSiteIds.value = new Set([...syncingSiteIds.value, id])
    try {
      const nextSite = await syncUpstreamSite(id)
      if (isCurrent(token)) applySite(nextSite)
      else if (sameWorkspace(token)) applyNetCost(nextSite)
    } catch (error) {
      if (isCurrent(token)) {
        const errorKey = safeUpstreamErrorKey(error)
        siteSyncStates.value.set(id, {
          phase: 'error', errorKey,
          errorDetail: error instanceof Error && 'failure' in error ? (error.failure as UpstreamFailure | undefined)?.errorDetail : undefined,
        })
        reconcileAuth = errorKey === upstreamRefreshRejectedKey
      }
    } finally {
      const mayReconcile = reconcileAuth && isCurrent(token) && !removedIds.has(id)
      finishOperation(token)
      if (sameWorkspace(token)) {
        const next = new Set(syncingSiteIds.value); next.delete(id); syncingSiteIds.value = next
      }
      if (mayReconcile && sameWorkspace(token) && !pending.has(id)) {
        const version = siteOperationVersions.value.get(id)
        try {
          await readSiteSnapshot(id, undefined, token.workspace)
        } catch (error) {
          if (sameWorkspace(token) && !pending.has(id) && !removedIds.has(id) && version === siteOperationVersions.value.get(id)) {
            const previous = siteSyncStates.value.get(id)
            if (previous?.phase === 'error' && previous.errorKey === upstreamRefreshRejectedKey) {
              const failure = error instanceof Error && 'failure' in error ? error.failure as UpstreamFailure | undefined : undefined
              const key = safeUpstreamErrorKey(error)
              const cause = safeScopedErrorText(failure?.errorDetail || failure?.upstreamMessage)
                || (key !== 'admin.upstream.errors.unknown' ? costFailureText(key) : '具体原因未返回，请检查 Hub 后端站点读取记录')
              siteSyncStates.value.set(id, { ...previous, errorDetail: `${previous.errorDetail || costFailureText(previous.errorKey)} 读取本站最新连接状态失败：${cause}。页面尚未核实当前状态，请刷新站点列表查看；不会修改主站。` })
            }
          }
        }
      }
    }
  }

  const refreshSites = async () => {
    if (isRefreshing.value) return
    const owner = { epoch, workspace: workspaceId.value }
    const tokens = new Map(sites.value.filter(site => !pending.has(site.id) && !removedIds.has(site.id)).map(site => [site.id, beginOperation(site.id, false)]))
    isRefreshing.value = true
    try {
      const remoteSites = await syncAllUpstreamSites()
      if (!sameWorkspace(owner)) return
      const result: UpstreamSite[] = []
      for (const [index, remote] of remoteSites.entries()) {
        if (removedIds.has(remote.id)) continue
        const token = tokens.get(remote.id)
        const current = sites.value.find(site => site.id === remote.id)
        if ((token && isCurrent(token)) || (!token && !siteOperationVersions.value.has(remote.id))) {
          invalidateRead(remote.id)
          retryReadErrors.value.delete(remote.id)
          const next = normalizeSite(current ? { ...remote, pinned: current.pinned } : remote, current?.logoBg ?? logoClasses[index % logoClasses.length]!, current)
          result.push(current ? withNewerNetCost(next, current) : next)
        } else if (current) result.push(current.enabled ? withNewerNetCost(current, remote) : current)
      }
      const ids = new Set(result.map(site => site.id))
      for (const current of sites.value) {
        const token = tokens.get(current.id)
        if (!ids.has(current.id) && (!token || !isCurrent(token))) result.push(current)
      }
      sites.value = result
    } finally {
      for (const token of tokens.values()) finishOperation(token)
      if (sameWorkspace(owner)) isRefreshing.value = false
    }
  }

  const streamRefreshSites = async () => {
    if (isRefreshing.value) return
    const owner = { epoch, workspace: workspaceId.value }
    const tokens = new Map(sites.value.filter(site => !pending.has(site.id) && !removedIds.has(site.id)).map(site => [site.id, beginOperation(site.id, false)]))
    const terminal = new Set<string>()
    const controller = new AbortController()
    streamController = controller
    isRefreshing.value = true
    siteSyncStates.value = new Map([...siteSyncStates.value].filter(([id]) => !tokens.has(id)))
    try {
      await streamSyncAllUpstreamSites(event => {
        if (!sameWorkspace(owner) || controller.signal.aborted) return
        const id = event.siteId
        if (event.event === 'complete') {
          for (const [siteId, token] of tokens) if (!terminal.has(siteId)) { terminal.add(siteId); finishOperation(token) }
          if (streamController === controller) isRefreshing.value = false
          return
        }
        let token = tokens.get(id)
        // Initial load may complete after stream start. Enrol its site only if
        // no newer mutation has claimed it since the stream began.
        if (!token && !removedIds.has(id) && !pending.has(id) && !operationVersions.has(id)) {
          token = beginOperation(id, false); tokens.set(id, token)
        }
        // Determine applicability before releasing this token: finish invalidates
        // reads, and an obsolete result still has to release its own pending work.
        const canApply = token && isCurrent(token) && !removedIds.has(id) && sites.value.find(site => site.id === id)?.enabled !== false
        try {
          if (!canApply) {
            if ((event.event === 'done' || event.event === 'error') && event.site?.id === id) applyNetCost(event.site)
            return
          }
          if (event.event === 'syncing') siteSyncStates.value.set(id, { phase: 'syncing' })
          if (event.event === 'done' || event.event === 'error') {
            invalidateRead(id)
            if (event.site) {
              if (!sites.value.some(site => site.id === id) && !removedIds.has(id)) sites.value.push(normalizeSite(event.site, logoClasses[sites.value.length % logoClasses.length]!))
              else applySite(event.site)
            }
            if (event.event === 'done') {
              siteSyncStates.value.set(id, { phase: 'done' })
              const doneState = siteSyncStates.value.get(id)
              const timer = setTimeout(() => {
                doneTimers.delete(timer)
                if (sameWorkspace(owner) && siteSyncStates.value.get(id) === doneState) siteSyncStates.value.delete(id)
              }, 2000)
              doneTimers.add(timer)
            } else if (event.site?.syncRetry) {
              siteSyncStates.value.delete(id)
            } else siteSyncStates.value.set(id, { phase: 'error', errorKey: event.errorKey, errorDetail: event.errorDetail })
          }
        } finally {
          if ((event.event === 'done' || event.event === 'error') && token && !terminal.has(id)) {
            terminal.add(id)
            if (!canApply && streamController === controller && siteSyncStates.value.get(id)?.phase === 'syncing') siteSyncStates.value.delete(id)
            finishOperation(token)
          }
        }
      }, controller.signal)
    } catch {
      // Preserve the last confirmed objects when the stream is interrupted.
    } finally {
      for (const [id, token] of tokens) if (!terminal.has(id)) finishOperation(token)
      if (streamController === controller) {
        streamController = undefined
        if (sameWorkspace(owner)) isRefreshing.value = false
      }
    }
  }

  const deleteSite = async (id: string) => {
    const token = beginOperation(id, false)
    try {
      const result = await removeUpstreamSite(id)
      if (sameWorkspace(token)) {
        removedIds.add(id)
        sites.value = sites.value.filter(site => site.id !== id)
        retryReadErrors.value.delete(id)
        notifications?.siteManagementChanged(workspaceId.value, id, false, true)
      }
      return result
    } finally { finishOperation(token) }
  }

  const setSiteEnabled = async (id: string, enabled: boolean) => {
    if (enabledUpdatingIds.value.has(id)) return
    const site = sites.value.find(item => item.id === id)
    if (!site || site.enabled === enabled) return
    const token = beginOperation(id, false)
    enabledUpdatingIds.value = new Set([...enabledUpdatingIds.value, id])
    enabledErrorKeys.value.delete(id)
    try {
      const nextSite = await updateUpstreamSiteEnabled(id, enabled)
      if (!sameWorkspace(token)) return
      const current = sites.value.find(site => site.id === id)
      if (!current || removedIds.has(id)) return
      current.enabled = nextSite.enabled ?? true
      if (!current.enabled) delete current.metrics.todayNetConsume
      notifications?.siteManagementChanged(workspaceId.value, id, current.enabled)
      if (!enabled) {
        current.syncRetry = undefined
        retryReadErrors.value.delete(id)
        const next = new Set(syncingSiteIds.value); next.delete(id); syncingSiteIds.value = next
        siteSyncStates.value.delete(id)
      }
    } catch (error) {
      if (sameWorkspace(token)) notifications?.siteManagementChanged(workspaceId.value, id)
      if (sameWorkspace(token) && sites.value.some(site => site.id === id)) enabledErrorKeys.value.set(id, error instanceof Error && 'failure' in error ? (error.failure as UpstreamFailure | undefined)?.errorDetail ?? safeUpstreamErrorKey(error) : safeUpstreamErrorKey(error))
    } finally {
      finishOperation(token)
      if (sameWorkspace(token)) { const next = new Set(enabledUpdatingIds.value); next.delete(id); enabledUpdatingIds.value = next }
    }
  }

  // 置顶只改本地排列顺序：不占用同步/读取版本（进行中的同步结果照常显示）、
  // 不发站点管理通知，失败时保持原状态。
  const setSitePinned = async (id: string, pinned: boolean) => {
    if (pinnedUpdatingIds.value.has(id)) return
    const site = sites.value.find(item => item.id === id)
    if (!site || (site.pinned === true) === pinned) return
    const token = { epoch, workspace: workspaceId.value }
    pinnedUpdatingIds.value = new Set([...pinnedUpdatingIds.value, id])
    pinnedErrorKeys.value.delete(id)
    try {
      const nextSite = await updateUpstreamSitePinned(id, pinned)
      if (!sameWorkspace(token)) return
      const current = sites.value.find(item => item.id === id)
      if (!current || removedIds.has(id)) return
      current.pinned = nextSite.pinned === true
    } catch (error) {
      if (sameWorkspace(token) && sites.value.some(item => item.id === id)) pinnedErrorKeys.value.set(id, error instanceof Error && 'failure' in error ? (error.failure as UpstreamFailure | undefined)?.errorDetail ?? safeUpstreamErrorKey(error) : safeUpstreamErrorKey(error))
    } finally {
      if (sameWorkspace(token)) { const next = new Set(pinnedUpdatingIds.value); next.delete(id); pinnedUpdatingIds.value = next }
    }
  }

  watch(workspaceId, () => {
    epoch++
    streamController?.abort()
    for (const timer of doneTimers) clearTimeout(timer)
    doneTimers.clear()
    sites.value = []
    operationVersions = new Map(); pending = new Map(); removedIds = new Set()
    siteOperationVersions.value = new Map(); pendingSiteOperations.value = new Set()
    siteSyncStates.value = new Map(); syncingSiteIds.value = new Set()
    retryReadErrors.value = new Map()
    enabledUpdatingIds.value = new Set(); enabledErrorKeys.value = new Map()
    pinnedUpdatingIds.value = new Set(); pinnedErrorKeys.value = new Map()
    isAdding.value = false; isForceSaving.value = false; isRefreshing.value = false; clearAddFailure()
    void loadSites()
  }, { flush: 'sync' })

  void loadSites()
  onBeforeUnmount(() => {
    disposed = true; epoch++
    clearTimeout(netCostMidnight)
    pageActive.value = false
    document.removeEventListener('visibilitychange', updateVisibility)
    streamController?.abort()
    for (const timer of doneTimers) clearTimeout(timer)
    doneTimers.clear()
  })
  return {
    sites: displayedSites, workspaceId, isAdding, isForceSaving, isRefreshing, addErrorKey, addFailure, clearAddFailure,
    connectedCount, enabledSiteCount, enabledUpdatingIds, enabledErrorKeys, pinnedUpdatingIds, pinnedErrorKeys, siteSyncStates, retryReadErrors,
    syncingSiteIds, siteOperationVersions, pendingSiteOperations, readSiteSnapshot,
    addSite, updateSite, saveSiteSettings, savePriceAdapter, syncSite, refreshSingleSite, refreshSites,
    streamRefreshSites, deleteSite, setSiteEnabled, setSitePinned, loadSites,
  }
}
