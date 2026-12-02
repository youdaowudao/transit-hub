import { locale } from '@/locales'
import { ref } from 'vue'
import { chanshuiCatalogSession } from './chanshuiCatalog'
import type {
  AccountTierResult,
  QuestionAnswerTodaySummary,
  QuestionAnswerRecentSummaryItem,
  ModelControlAccountSummary,
  AccountManagementResult,
  AdminGroupTestConfiguration,
  GroupTestConfiguration,
  EffectiveTestConfiguration,
  AdminGroupPolicyConfiguration,
  AdminGroupPolicyConfigurationInput,
  AdminGroupHealth,
  ConnectionHealthEvent,
  ConnectionHealthOverview,
  ConnectionHealthPolicy,
  ConnectionHealthState,
  ManualProbeModelOption,
  ManualProbeResult,
  ModelHealth,
  OwnGroupHealth,
  PolicyInput,
  ProbeModelCandidate,
  TargetPolicyAssignments,
} from '../types/connectionHealth'
import type { AdminGroupAccount } from '../types/connectionHealth'
import {
  getAdminGroupTestConfiguration,
  setAdminGroupTestConfiguration,
  createConnectionHealthPolicy,
  deleteConnectionHealthPolicy,
  disableConnection,
  discoverTargetModels,
  getConnectionHealthAdminGroups,
  refreshConnectionHealthAdminGroups,
  refreshConnectionHealthAdminGroupsAutomatically,
  getConnectionHealthEvents,
  getConnectionHealthGroups,
  getConnectionHealthOverview,
  getAdminGroupPolicyConfiguration,
  getTargetPolicyAssignments,
  listConnectionHealthPolicies,
  manualProbeOnce,
  probeConnection,
  probeTargetWithProgress,
  restoreConnection,
  setTargetPolicyAssignments,
  setAdminGroupPolicyConfiguration,
  setTargetSchedulable,
  updateConnectionHealthPolicy,
} from '../api/connectionHealth'
import type {
  AdminGroupsRefreshConflict,
  AdminGroupsRefreshConnectionState,
  AdminGroupsRefreshResult,
  AdminGroupsRefreshSite,
  AdminGroupsRefreshSnapshot,
  AdminGroupsRefreshSummary,
  AdminGroupsRefreshTerminal,
  ProbeTargetProgressPhase,
} from '../api/connectionHealth'

const overview = ref<ConnectionHealthOverview | null>(null)
const groups = ref<OwnGroupHealth[]>([])
// adminGroups 是新的主列表数据源：当前 admin workspace 下的 admin 全量分组。
// 与旧的 groups（我的分组链路）并存，供改造后的 ConnectionHealthView 主列表使用。
const adminGroups = ref<AdminGroupHealth[]>([])
const adminGroupsLoaded = ref(false)
// 每次接受一份新的分组主列表（普通读取或刷新流终态）时递增；本地补丁（摘要、探活结果）不递增。
const adminGroupsAcceptedRevision = ref(0)
type AdminGroupsCatalogScope = { workspaceId: string; session: number }
let adminGroupsCatalogScope: AdminGroupsCatalogScope | null = null
const captureAdminGroupsCatalogScope = (): AdminGroupsCatalogScope => ({ workspaceId: adminGroupsWorkspace, session: chanshuiCatalogSession() })
const adminGroupsReadFailure = ref<{ revision: number; errorKey: string } | null>(null)
const events = ref<ConnectionHealthEvent[]>([])
const policies = ref<ConnectionHealthPolicy[]>([])
const isLoading = ref(false)
const isActionLoading = ref(false)
const errorKey = ref('')
const manualRefreshState = ref<AdminGroupsRefreshSummary['state'] | null>(null)
const manualRefreshSites = ref<AdminGroupsRefreshSite[]>([])
const terminalRefreshSummary = ref<AdminGroupsRefreshSummary | null>(null)
const refreshRunSnapshot = ref<AdminGroupsRefreshSnapshot | null>(null)
const refreshConflictNotice = ref('')
const refreshConnectionState = ref<AdminGroupsRefreshConnectionState>('connected')
let eventsRequestSequence = 0
let eventsAppliedSequence = 0
let activeEventsScope = ''
let adminGroupsRequestSequence = 0
let adminGroupsLoadingRequests = 0
let adminGroupsActiveRequests = 0
let adminGroupsWorkspace = ''
let accountTierRevision = 0
let adminGroupsDataRevision = 0
let questionAnswerSummaryRevision = 0
const savedQuestionAnswerSummaries = new Map<string, QuestionAnswerTodaySummary & { revision: number }>()
let questionAnswerRecentRevision = 0
const savedQuestionAnswerRecentSummaries = new Map<string, QuestionAnswerRecentSummaryItem & { revision: number }>()
const savedModelControlSummaries = new Map<string, { modelControl: ModelControlAccountSummary | null; revision: number }>()
let adminGroupsReloadPending = false
let adminGroupsReloadRunning = false
let adminGroupsReloadRequest: Promise<boolean> | null = null
let adminGroupsReloadWorkspace = ''
const savedAccountTiers = new Map<string, AccountTierResult & { revision: number }>()
let adminGroupsRefreshController: AbortController | null = null
const manualRefreshRequests = ref(0)
const terminalRefreshRequests = ref(0)

export const judgedModelHealth = (account: AdminGroupAccount): ModelHealth[] => (account.modelHealth ?? []).filter(model => !model.modelControlClosed)
export const judgedUnprobedModels = (account: AdminGroupAccount) => (account.unprobedModels ?? []).filter(model => !model.modelControlClosed)

const overviewFromAdminGroups = (groupList: AdminGroupHealth[]): ConnectionHealthOverview => {
  const result: ConnectionHealthOverview = {
    totalConnections: 0,
    healthy: 0,
    suspect: 0,
    degraded: 0,
    suspended: 0,
    observing: 0,
    recovering: 0,
    disabled: 0,
    unconfigured: 0,
    recentEvents: [],
  }
  type TargetOverview = {
    probeAvailable: boolean
    hasClosedProbe: boolean
    models: Map<string, ModelHealth>
    unprobed: Set<string>
  }
  const targets = new Map<string, TargetOverview>()
  for (const group of groupList) {
    for (const account of group.accounts) {
      const enabled = account.hasEnabledProbePolicy
        ?? account.hasEnabledPolicy
        ?? account.assignedPolicies?.some((policy) => policy.enabled && policy.priorityMode !== 'multiplier')
        ?? Boolean(account.hasAssignedPolicy)
      if (!enabled) continue
      let target = targets.get(account.targetId)
      if (!target) {
        target = { probeAvailable: true, hasClosedProbe: false, models: new Map(), unprobed: new Set() }
        targets.set(account.targetId, target)
      }
      target.probeAvailable = target.probeAvailable && account.probeAvailable
      target.hasClosedProbe ||= [...(account.modelHealth ?? []), ...(account.unprobedModels ?? [])].some(model => model.modelControlClosed)
      for (const model of judgedModelHealth(account)) {
        target.models.set(model.modelName, model)
        target.unprobed.delete(model.modelName)
      }
      for (const model of judgedUnprobedModels(account)) {
        if (!target.models.has(model.modelName)) target.unprobed.add(model.modelName)
      }
    }
  }
  for (const target of targets.values()) {
    result.totalConnections++
    if (target.models.size === 0 && target.unprobed.size === 0 && target.hasClosedProbe) continue
    if (!target.probeAvailable) {
      result.unconfigured++
      continue
    }
    if (target.models.size === 0 && target.unprobed.size === 0) {
      result.unconfigured++
      continue
    }
    result.unconfigured += target.unprobed.size
    for (const model of target.models.values()) {
      if (!model.configured || model.currentHealthResult?.status === 'unverified') {
        result.unconfigured++
        continue
      }
      if (model.state === 'suspect') {
        result.suspect = (result.suspect ?? 0) + 1
        result.healthy++
      } else result[model.state]++
    }
  }
  return result
}

export function useConnectionHealth() {
  const cancelAdminGroupsRefresh = () => {
    // 先让所有旧回调失效，再触发 abort；AbortError 只代表浏览器订阅取消。
    adminGroupsRequestSequence++
    adminGroupsRefreshController?.abort()
    refreshConnectionState.value = 'connected'
  }

  const invalidateAdminGroupsReads = () => {
    adminGroupsDataRevision++
  }

  const invalidateAndScheduleAdminGroupsReload = () => {
    invalidateAdminGroupsReads()
    if (!adminGroupsWorkspace) return
    adminGroupsReloadPending = true
    void flushAdminGroupsReload()
    return adminGroupsDataRevision
  }

  const setAdminGroupsWorkspace = (workspaceId: string) => {
    if (workspaceId === adminGroupsWorkspace) return
    cancelAdminGroupsRefresh()
    adminGroupsWorkspace = workspaceId
    accountTierRevision = 0
    adminGroupsDataRevision = 0
    adminGroupsReloadPending = false
    savedAccountTiers.clear()
    questionAnswerSummaryRevision = 0
    savedQuestionAnswerSummaries.clear()
    questionAnswerRecentRevision = 0
    savedQuestionAnswerRecentSummaries.clear()
    savedModelControlSummaries.clear()
    adminGroups.value = []
    adminGroupsLoaded.value = false
    adminGroupsCatalogScope = null
    adminGroupsReadFailure.value = null
    overview.value = null
    manualRefreshState.value = null
    manualRefreshSites.value = []
    terminalRefreshSummary.value = null
    refreshRunSnapshot.value = null
    refreshConflictNotice.value = ''
    errorKey.value = ''
  }

  const applyQuestionAnswerTodaySummary = (summary: QuestionAnswerTodaySummary) => {
    if (!adminGroupsWorkspace || !summary.targetId.startsWith(`sub2api:${adminGroupsWorkspace}:`)) return
    const saved = { targetId: summary.targetId, todayStats: { requests: { ...summary.todayStats.requests }, reviews: { ...summary.todayStats.reviews } }, revision: ++questionAnswerSummaryRevision }
    savedQuestionAnswerSummaries.set(summary.targetId, saved)
    adminGroups.value = adminGroups.value.map(group => ({ ...group, accounts: group.accounts.map(account => account.targetId === summary.targetId
      ? { ...account, todayQuestionAnswerSubmitted: saved.todayStats.requests.submitted, todayQuestionAnswerCorrect: saved.todayStats.reviews.correct, todayQuestionAnswerJudged: saved.todayStats.reviews.correct + saved.todayStats.reviews.incorrect }
      : account) }))
  }

  const preserveQuestionAnswerSummaries = (nextGroups: AdminGroupHealth[], readRevision: number): AdminGroupHealth[] => {
    const accepted = nextGroups.map(group => ({ ...group, accounts: group.accounts.map(account => {
      const saved = savedQuestionAnswerSummaries.get(account.targetId)
      return saved && saved.revision > readRevision
        ? { ...account, todayQuestionAnswerSubmitted: saved.todayStats.requests.submitted, todayQuestionAnswerCorrect: saved.todayStats.reviews.correct, todayQuestionAnswerJudged: saved.todayStats.reviews.correct + saved.todayStats.reviews.incorrect }
        : account
    }) }))
    for (const [targetId, saved] of savedQuestionAnswerSummaries) if (saved.revision <= readRevision) savedQuestionAnswerSummaries.delete(targetId)
    return accepted
  }

  const applyQuestionAnswerRecentSummary = (summary: QuestionAnswerRecentSummaryItem, options = { modelControlFailed: false }) => {
    if (!adminGroupsWorkspace || !summary.targetId.startsWith(`sub2api:${adminGroupsWorkspace}:`)) return
    const saved = { ...summary, modelControl: summary.modelControl === null ? null : { ...summary.modelControl }, recentQuestionAnswer: summary.recentQuestionAnswer === null ? null : {
      ...summary.recentQuestionAnswer, requests: { ...summary.recentQuestionAnswer.requests }, reviews: { ...summary.recentQuestionAnswer.reviews },
    }, revision: ++questionAnswerRecentRevision }
    savedQuestionAnswerRecentSummaries.set(summary.targetId, saved)
    if (!options.modelControlFailed) savedModelControlSummaries.set(summary.targetId, { modelControl: summary.modelControl === null ? null : { ...summary.modelControl }, revision: saved.revision })
    adminGroups.value = adminGroups.value.map(group => ({ ...group, accounts: group.accounts.map(account => account.targetId === summary.targetId
      ? { ...account, recentQuestionAnswer: saved.recentQuestionAnswer, activeNewerQuestionAnswerBatch: saved.activeNewerBatch, ...(!options.modelControlFailed ? { modelControl: saved.modelControl } : {}) }
      : account) }))
  }

  const preserveQuestionAnswerRecentSummaries = (nextGroups: AdminGroupHealth[], readRevision: number): AdminGroupHealth[] => {
    const accepted = nextGroups.map(group => ({ ...group, accounts: group.accounts.map(account => {
      const saved = savedQuestionAnswerRecentSummaries.get(account.targetId)
      return saved && saved.revision > readRevision
        ? { ...account, recentQuestionAnswer: saved.recentQuestionAnswer, activeNewerQuestionAnswerBatch: saved.activeNewerBatch }
        : account
    }) }))
    for (const [targetId, saved] of savedQuestionAnswerRecentSummaries) if (saved.revision <= readRevision) savedQuestionAnswerRecentSummaries.delete(targetId)
    return accepted
  }

  const preserveModelControlSummaries = (nextGroups: AdminGroupHealth[], readRevision: number): AdminGroupHealth[] => {
    const accepted = nextGroups.map(group => ({ ...group, accounts: group.accounts.map(account => {
      const saved = savedModelControlSummaries.get(account.targetId)
      return saved && saved.revision > readRevision ? { ...account, modelControl: saved.modelControl } : account
    }) }))
    for (const [targetId, saved] of savedModelControlSummaries) if (saved.revision <= readRevision) savedModelControlSummaries.delete(targetId)
    return accepted
  }

  const applyAccountTier = (result: AccountTierResult) => {
    if (!adminGroupsWorkspace || !result.targetId.startsWith(`sub2api:${adminGroupsWorkspace}:`)
      || (result.accountTier !== 1 && result.accountTier !== 2)) return
    savedAccountTiers.set(result.targetId, { ...result, revision: ++accountTierRevision })
    const groupsWithSavedTier = adminGroups.value.map(group => ({
      ...group,
      accounts: group.accounts.map(account => account.targetId === result.targetId
        ? { ...account, accountTier: result.accountTier }
        : account),
    }))
    adminGroups.value = groupsWithSavedTier
    invalidateAndScheduleAdminGroupsReload()
  }

  const applyAccountPriority = (result: AccountManagementResult) => {
    if (!adminGroupsWorkspace || !result.targetId.startsWith(`sub2api:${adminGroupsWorkspace}:`)) return
    adminGroups.value = adminGroups.value.map(group => ({ ...group, accounts: group.accounts.map(account => {
      if (account.targetId !== result.targetId || result.result === 'not_sent' || result.result === 'noop') return account
      if (result.result === 'pending') return { ...account, priorityActionPending: true }
      if (result.priority === undefined) return account
      const manual = result.priority >= 1 && result.priority <= 9
      return { ...account, priority: result.priority, priorityActionPending: false,
        priorityManaged: !manual, priorityExpected: manual ? undefined : result.priority,
        priorityOriginal: manual ? undefined : account.priorityOriginal,
        priorityConflict: false, priorityConflictValue: undefined, priorityConflictAt: null,
        prioritySyncBlocked: false, prioritySyncBlockReason: undefined }
    }) }))
    invalidateAndScheduleAdminGroupsReload()
  }

  const applyAccountConcurrency = (result: AccountManagementResult) => {
    if (!adminGroupsWorkspace || !result.targetId.startsWith(`sub2api:${adminGroupsWorkspace}:`)) return
    adminGroups.value = adminGroups.value.map(group => ({ ...group, accounts: group.accounts.map(account => {
      if (account.targetId !== result.targetId || result.result === 'not_sent' || result.result === 'noop') return account
      if (result.result === 'pending') return { ...account, concurrencyResultUnconfirmed: true, concurrencyLoadFactorRequired: Number(account.loadFactor) > 0 }
      return { ...account, concurrency: result.concurrency ?? account.concurrency,
        loadFactor: result.loadFactor ?? account.loadFactor, concurrencyResultUnconfirmed: false }
    }) }))
    invalidateAndScheduleAdminGroupsReload()
  }

  // 保存前发起的读取不允许覆盖保存结果；层级仍按账号在所有分组保持一致。
  const preserveSavedAccountTiers = (nextGroups: AdminGroupHealth[], readRevision: number): AdminGroupHealth[] => {
    const groupsWithSavedTiers = nextGroups.map(group => ({
      ...group,
      accounts: group.accounts.map(account => {
        const saved = savedAccountTiers.get(account.targetId)
        return saved && saved.revision > readRevision
          ? { ...account, accountTier: saved.accountTier }
          : account
      }),
    }))
    return groupsWithSavedTiers
  }

  const confirmConcurrencyRead = (nextGroups: AdminGroupHealth[]): AdminGroupHealth[] => {
    const pendingByTarget = new Map(adminGroups.value.flatMap(group => group.accounts)
      .filter(account => account.concurrencyResultUnconfirmed).map(account => [account.targetId, account]))
    return nextGroups.map(group => ({ ...group, accounts: group.accounts.map(account => {
      const previous = pendingByTarget.get(account.targetId)
      if (!previous) return account
      const complete = Number.isInteger(account.concurrency) && Number(account.concurrency) >= 1
        && (!previous?.concurrencyLoadFactorRequired || (typeof account.loadFactor === 'number' && Number.isFinite(account.loadFactor) && account.loadFactor >= 0))
      return { ...account, concurrencyResultUnconfirmed: Boolean(previous && !complete),
        ...(previous && !complete ? { concurrencyLoadFactorRequired: previous.concurrencyLoadFactorRequired } : {}) }
    }) }))
  }

  const loadOverview = async () => {
    try {
      overview.value = await getConnectionHealthOverview()
    } catch (err) {
      errorKey.value = err instanceof Error ? err.message : 'admin.connectionHealth.errors.request'
    }
  }

  // silent=true 时跳过 isLoading 切换：用于手动探活等已经在链路级别自带 loading 反馈的
  // 场景下后台刷新主列表数据，避免主列表出现整页 loading 空白/重绘。
  const loadGroups = async (opts: { silent?: boolean } = {}) => {
    if (!opts.silent) isLoading.value = true
    errorKey.value = ''
    try {
      groups.value = await getConnectionHealthGroups()
    } catch (err) {
      errorKey.value = err instanceof Error ? err.message : 'admin.connectionHealth.errors.request'
    } finally {
      if (!opts.silent) isLoading.value = false
    }
  }

  // loadAdminGroups 载入新的主列表数据源（admin 全量分组）。silent 语义同 loadGroups。
  const loadAdminGroups = (opts: { silent?: boolean } = {}): Promise<boolean> => {
    if (terminalRefreshRequests.value > 0) return Promise.resolve(false)
    if (opts.silent && adminGroupsReloadRequest && adminGroupsReloadWorkspace === adminGroupsWorkspace) {
      return adminGroupsReloadRequest
    }
    const sequence = ++adminGroupsRequestSequence
    const tierRevision = accountTierRevision
    const questionAnswerRevision = questionAnswerSummaryRevision
    const recentRevision = questionAnswerRecentRevision
    const dataRevision = adminGroupsDataRevision
    const catalogScope = captureAdminGroupsCatalogScope()
    adminGroupsActiveRequests++
    const request = (async () => {
      if (!opts.silent) {
        adminGroupsLoadingRequests++
        isLoading.value = true
      }
      errorKey.value = ''
      try {
        const nextGroups = await getConnectionHealthAdminGroups()
        if (sequence !== adminGroupsRequestSequence || dataRevision !== adminGroupsDataRevision) return false
        const acceptedGroups = preserveSavedAccountTiers(nextGroups, tierRevision)
        adminGroups.value = preserveModelControlSummaries(preserveQuestionAnswerRecentSummaries(preserveQuestionAnswerSummaries(confirmConcurrencyRead(acceptedGroups), questionAnswerRevision), recentRevision), recentRevision)
        overview.value = overviewFromAdminGroups(adminGroups.value)
        adminGroupsLoaded.value = true
        adminGroupsReadFailure.value = null
        adminGroupsCatalogScope = catalogScope
        adminGroupsAcceptedRevision.value++
        return true
      } catch (err) {
        if (sequence !== adminGroupsRequestSequence || dataRevision !== adminGroupsDataRevision) return false
        errorKey.value = err instanceof Error ? err.message : 'admin.connectionHealth.errors.request'
        adminGroupsReadFailure.value = { revision: dataRevision, errorKey: errorKey.value }
        return false
      } finally {
        adminGroupsActiveRequests--
        if (!opts.silent) {
          adminGroupsLoadingRequests--
          if (adminGroupsLoadingRequests === 0) isLoading.value = false
        }
        if (adminGroupsActiveRequests === 0) void flushAdminGroupsReload()
      }
    })()
    return request
  }

  type RefreshApplicationState = {
    questionAnswerRevision: number
    recentRevision: number
    tierRevision: number
    dataRevision: number
    catalogScope: AdminGroupsCatalogScope
    runId: string
    revision: number
    terminalAccepted: boolean
    terminalSucceeded: boolean
  }

  const applyRefreshSnapshot = (
    sequence: number,
    state: RefreshApplicationState,
    snapshot: AdminGroupsRefreshSnapshot,
  ) => {
    if (sequence !== adminGroupsRequestSequence || state.terminalAccepted) return
    if (state.runId && snapshot.runId !== state.runId) return
    if (snapshot.revision <= state.revision) return
    state.runId = snapshot.runId
    state.revision = snapshot.revision
    refreshRunSnapshot.value = snapshot
  }

  const applyRefreshTerminal = (
    sequence: number,
    state: RefreshApplicationState,
    terminal: AdminGroupsRefreshTerminal,
    manual: boolean,
  ): boolean | null => {
    if (sequence !== adminGroupsRequestSequence || state.terminalAccepted) return null
    if (state.runId && terminal.runId && terminal.runId !== state.runId) return null
    if (terminal.revision !== undefined && terminal.revision <= state.revision) return null

    if (terminal.runId) state.runId = terminal.runId
    if (terminal.revision !== undefined) state.revision = terminal.revision
    state.terminalAccepted = true
    state.terminalSucceeded = terminal.status === 'success'
    const failedStageErrorKey = terminal.failedStage === 'main_groups'
      ? 'main_groups_unavailable'
      : terminal.failedStage === 'multiplier_refresh'
        ? 'multiplier_unavailable'
        : terminal.failedStage === 'site_sync'
          ? 'site_sync_unavailable'
          : 'admin.connectionHealth.errors.request'
    const summary: AdminGroupsRefreshSummary = terminal.status === 'failed'
      ? {
          ...terminal.refresh,
          state: 'failure',
          errorKey: terminal.errorKey?.trim() || terminal.refresh.errorKey?.trim() || failedStageErrorKey,
          sites: terminal.refresh.sites,
        }
      : terminal.refresh
    terminalRefreshSummary.value = summary
    if (manual) {
      manualRefreshState.value = summary.state
      manualRefreshSites.value = summary.sites
    }
    if (terminal.status === 'success' && terminal.groups) {
      if (state.dataRevision !== adminGroupsDataRevision) {
        if (adminGroupsWorkspace) adminGroupsReloadPending = true
      } else {
        const acceptedGroups = preserveSavedAccountTiers(terminal.groups, state.tierRevision)
        adminGroups.value = preserveModelControlSummaries(preserveQuestionAnswerRecentSummaries(preserveQuestionAnswerSummaries(confirmConcurrencyRead(acceptedGroups), state.questionAnswerRevision), state.recentRevision), state.recentRevision)
        overview.value = overviewFromAdminGroups(adminGroups.value)
        adminGroupsLoaded.value = true
        adminGroupsReadFailure.value = null
        adminGroupsCatalogScope = state.catalogScope
        adminGroupsAcceptedRevision.value++
      }
    }
    return state.terminalSucceeded
  }

  const normalizeRefreshResult = (response: AdminGroupsRefreshResult): AdminGroupsRefreshTerminal => {
    if (response.status === 'success' || response.status === 'failed') return response
    const legacy = response as AdminGroupsRefreshResult & { groups?: AdminGroupHealth[] }
    return {
      status: 'success',
      groups: legacy.groups ?? [],
      refresh: legacy.refresh,
    }
  }

  const recordRefreshConflict = (sequence: number, conflict: AdminGroupsRefreshConflict) => {
    if (sequence !== adminGroupsRequestSequence) return
    refreshConflictNotice.value = conflict.errorKey === 'refresh_run_conflict'
      ? 'admin.connectionHealth.refreshStatus.conflictAutomatic'
      : conflict.errorKey
  }

  const runAdminGroupsRefresh = async (manual: boolean): Promise<boolean> => {
    const sequence = ++adminGroupsRequestSequence
    const previousController = adminGroupsRefreshController
    previousController?.abort()
    const controller = new AbortController()
    adminGroupsRefreshController = controller
    if (manual) manualRefreshRequests.value++
    terminalRefreshRequests.value++
    errorKey.value = ''
    refreshConflictNotice.value = ''
    refreshRunSnapshot.value = null
    refreshConnectionState.value = 'connected'
    const application: RefreshApplicationState = {
      tierRevision: accountTierRevision,
      questionAnswerRevision: questionAnswerSummaryRevision,
      recentRevision: questionAnswerRecentRevision,
      dataRevision: adminGroupsDataRevision,
      catalogScope: captureAdminGroupsCatalogScope(),
      runId: '',
      revision: -1,
      terminalAccepted: false,
      terminalSucceeded: false,
    }
    try {
      const request = manual
        ? refreshConnectionHealthAdminGroups
        : refreshConnectionHealthAdminGroupsAutomatically
      const response = await request({
        onSnapshot: snapshot => {
          if (!controller.signal.aborted) applyRefreshSnapshot(sequence, application, snapshot)
        },
        onTerminal: terminal => {
          if (!controller.signal.aborted) applyRefreshTerminal(sequence, application, terminal, manual)
        },
        onConflict: conflict => {
          if (!controller.signal.aborted) recordRefreshConflict(sequence, conflict)
        },
        onConnectionState: state => {
          if (!controller.signal.aborted && sequence === adminGroupsRequestSequence && !application.terminalAccepted) {
            refreshConnectionState.value = state
          }
        },
        signal: controller.signal,
      })
      if (controller.signal.aborted || sequence !== adminGroupsRequestSequence) return false
      if (response.conflict) recordRefreshConflict(sequence, response.conflict)
      if (!application.terminalAccepted) {
        applyRefreshTerminal(sequence, application, normalizeRefreshResult(response), manual)
      }
      return application.terminalAccepted && application.terminalSucceeded
    } catch (err) {
      if (controller.signal.aborted || sequence !== adminGroupsRequestSequence) return false
      if (err instanceof Error && err.name === 'AbortError') return false
      const refreshErrorKey = err instanceof Error ? err.message : 'admin.connectionHealth.errors.request'
      errorKey.value = refreshErrorKey
      if (manual) {
        manualRefreshState.value = 'failure'
        manualRefreshSites.value = []
      }
      terminalRefreshSummary.value = { state: 'failure', errorKey: refreshErrorKey, sites: [] }
      return false
    } finally {
      if (adminGroupsRefreshController === controller) adminGroupsRefreshController = null
      if (sequence === adminGroupsRequestSequence) refreshConnectionState.value = 'connected'
      if (manual) manualRefreshRequests.value--
      terminalRefreshRequests.value--
      void flushAdminGroupsReload()
    }
  }

  async function flushAdminGroupsReload() {
    if (!adminGroupsReloadPending || adminGroupsReloadRunning
      || terminalRefreshRequests.value > 0 || adminGroupsActiveRequests > 0 || !adminGroupsWorkspace) return
    adminGroupsReloadPending = false
    adminGroupsReloadRunning = true
    adminGroupsReloadWorkspace = adminGroupsWorkspace
    let request: Promise<boolean> | null = null
    try {
      request = loadAdminGroups({ silent: true })
      adminGroupsReloadRequest = request
      await request
    } finally {
      if (adminGroupsReloadRequest === request) {
        adminGroupsReloadRequest = null
        adminGroupsReloadWorkspace = ''
      }
      adminGroupsReloadRunning = false
      if (adminGroupsReloadPending) void flushAdminGroupsReload()
    }
  }

  // 失败 terminal 只更新终态摘要，不覆盖当前列表；成功 terminal 才一次性替换权威分组。
  const refreshAdminGroups = async (): Promise<boolean> => runAdminGroupsRefresh(true)

  const refreshAdminGroupsAutomatically = async (): Promise<boolean> => runAdminGroupsRefresh(false)

  // adminGroups 已包含主页面概览所需的全部状态；直接在本地聚合，避免 overview 后端再次
  // 完整扫描一遍上游分组和账号。loadOverview 保留给旧调用方作为兼容入口。
  // 旧的 groups 仍需加载：探活事件弹窗按 connectionId 关联链路上下文、手动探活候选模型按
  // 链路所属 own group 匹配策略，都依赖这份数据；主列表展示已切换到 adminGroups。
  const loadAll = async (opts: { silent?: boolean } = {}) => {
    if (manualRefreshRequests.value > 0 || terminalRefreshRequests.value > 0) return
    await Promise.all([loadAdminGroups(opts), loadGroups({ silent: true })])
  }

  const loadEvents = async (connectionId?: string, opts: { recordError?: boolean } = {}): Promise<boolean> => {
    const sequence = ++eventsRequestSequence
    const scope = connectionId ?? ''
    activeEventsScope = scope
    try {
      const nextEvents = await getConnectionHealthEvents(connectionId)
      if (scope !== activeEventsScope) return false
      if (sequence >= eventsAppliedSequence) {
        events.value = nextEvents
        eventsAppliedSequence = sequence
      }
      return true
    } catch (err) {
      if (scope === activeEventsScope && sequence >= eventsAppliedSequence) {
        if (opts.recordError !== false) {
          events.value = []
          errorKey.value = err instanceof Error ? err.message : 'admin.connectionHealth.errors.request'
        }
      }
      return false
    }
  }

  const loadPolicies = async (opts: { recordError?: boolean } = {}) => {
    try {
      policies.value = await listConnectionHealthPolicies()
      return true
    } catch (err) {
      if (opts.recordError !== false) {
        errorKey.value = err instanceof Error ? err.message : 'admin.connectionHealth.errors.request'
      }
      return false
    }
  }

  const savePolicy = async (input: PolicyInput) => {
    errorKey.value = ''
    try {
      if (input.id) {
        await updateConnectionHealthPolicy(input.id, input)
      } else {
        await createConnectionHealthPolicy(input)
      }
      invalidateAndScheduleAdminGroupsReload()
      await loadPolicies()
      return true
    } catch (err) {
      errorKey.value = err instanceof Error ? err.message : 'admin.connectionHealth.errors.request'
      return false
    }
  }

  const removePolicy = async (policyId: string) => {
    errorKey.value = ''
    try {
      await deleteConnectionHealthPolicy(policyId)
      policies.value = policies.value.filter(policy => policy.id !== policyId)
      invalidateAndScheduleAdminGroupsReload()
      return true
    } catch (err) {
      errorKey.value = err instanceof Error ? err.message : 'admin.connectionHealth.errors.request'
      return false
    }
  }

  // createPolicyForSetup 服务首次启用向导：需要拿到新策略 ID 后立即绑定 admin 分组。
  // 与 savePolicy 分开，避免改变旧调用方只依赖 boolean 的返回契约。
  const createPolicyForSetup = async (input: PolicyInput): Promise<{ policy: ConnectionHealthPolicy } | { errorKey: string }> => {
    try {
      const policy = await createConnectionHealthPolicy(input)
      invalidateAndScheduleAdminGroupsReload()
      await loadPolicies()
      return { policy }
    } catch (err) {
      return { errorKey: err instanceof Error ? err.message : 'admin.connectionHealth.errors.request' }
    }
  }

  // 旧后端兼容向导在“策略已创建、分组绑定失败”后会复用同一策略。用户调整配置
  // 再重试时先更新该策略，避免每次点击都创建新的孤立策略。
  const updatePolicyForSetup = async (policyId: string, input: PolicyInput): Promise<{ policy: ConnectionHealthPolicy } | { errorKey: string }> => {
    try {
      const policy = await updateConnectionHealthPolicy(policyId, { ...input, id: policyId })
      invalidateAndScheduleAdminGroupsReload()
      await loadPolicies()
      return { policy }
    } catch (err) {
      return { errorKey: err instanceof Error ? err.message : 'admin.connectionHealth.errors.request' }
    }
  }

  // manualProbe 触发一次手动探活。返回值区分三种情况供调用方展示不同反馈：
  // - null：请求失败（含"所选模型未匹配当前链路策略"等业务错误），errorKey 已同步设置。
  // - []：探活接口成功执行但没有产出任何结果（例如探活过程中逐个模型请求异常），
  //   调用方应提示"探活完成但结果为空"，不能等同于"没有匹配模型"。
  // - ModelHealth[]（非空）：正常探活结果。
  // 故意不在这里 loadAll()：手动探活是高频的链路级操作，如果每次都强制刷新并 loading 整个
  // 主列表，用户会感觉"整页刷新"。数据刷新交给调用方（ConnectionHealthView）按需做：
  // 刷新当前链路事件 + 用 silent 选项后台刷新 groups/overview。
  const manualProbe = async (connectionId: string, models?: string[]): Promise<ModelHealth[] | null> => {
    isActionLoading.value = true
    errorKey.value = ''
    try {
      const result = await probeConnection(connectionId, models)
      invalidateAndScheduleAdminGroupsReload()
      return result
    } catch (err) {
      errorKey.value = err instanceof Error ? err.message : 'admin.connectionHealth.errors.request'
      return null
    } finally {
      isActionLoading.value = false
    }
  }

  // manualProbeTarget 触发正式手动探活（targetId 维度），进入后端共同状态、事件和调度链路。
  // 返回值语义同 manualProbe：
  // null=失败（errorKey 已设置，含 credential_unavailable 等结构化不可探活错误）、
  // []=执行成功但无结果、非空=正常结果。
  const manualProbeTarget = async (
    targetId: string,
    models?: string[],
    signal?: AbortSignal,
    onPhase?: (phase: ProbeTargetProgressPhase) => void,
  ): Promise<ModelHealth[] | null> => {
    isActionLoading.value = true
    errorKey.value = ''
    try {
      const result = await probeTargetWithProgress(targetId, models, onPhase ?? (() => {}), signal)
      invalidateAndScheduleAdminGroupsReload()
      return result
    } catch (err) {
      errorKey.value = err instanceof Error ? err.message : 'admin.connectionHealth.errors.request'
      return null
    } finally {
      isActionLoading.value = false
    }
  }

  // discoverModels / manualProbeOnce 服务于新的手动一次性探活弹窗。这两个动作是弹窗自身的
  // 一次性交互，不影响主列表的探活状态徽标，因此不复用 isActionLoading/errorKey 这两个
  // 面向主列表操作的共享状态——弹窗组件自己持有 loading/error 展示，避免多个弹窗实例之间
  // 或与主列表操作互相污染 loading/错误提示。
  const discoverModels = async (targetId: string, signal?: AbortSignal): Promise<{ models: ManualProbeModelOption[] } | { errorKey: string }> => {
    try {
      return { models: await discoverTargetModels(targetId, signal) }
    } catch (err) {
      return { errorKey: err instanceof Error ? err.message : 'admin.connectionHealth.errors.request' }
    }
  }

  const runManualProbeOnce = async (targetId: string, models: string[], signal?: AbortSignal): Promise<{ results: ManualProbeResult[] } | { errorKey: string }> => {
    try {
      return { results: await manualProbeOnce(targetId, models, signal) }
    } catch (err) {
      return { errorKey: err instanceof Error ? err.message : 'admin.connectionHealth.errors.request' }
    }
  }

  const updateTargetSchedulable = async (targetId: string, schedulable: boolean): Promise<boolean> => {
    isActionLoading.value = true
    errorKey.value = ''
    try {
      const result = await setTargetSchedulable(targetId, schedulable)
      adminGroups.value = adminGroups.value.map(group => ({
        ...group,
        accounts: group.accounts.map(account => account.targetId === result.targetId
          ? {
              ...account,
              schedulable: result.schedulable,
              schedulableSource: result.actionSource,
              schedulableChangedAt: result.actionAt,
              lastSchedulableAction: result.schedulable ? 'sub2api_schedulable_enabled' : 'sub2api_schedulable_disabled',
              lastSchedulableActionAt: result.actionAt,
              lastSchedulableActionResult: 'schedulable_user_action_succeeded',
              lastSchedulableActionErrorKey: '',
            }
          : account),
      }))
      invalidateAndScheduleAdminGroupsReload()
      return true
    } catch (err) {
      errorKey.value = err instanceof Error ? err.message : 'admin.connectionHealth.errors.request'
      return false
    } finally {
      isActionLoading.value = false
    }
  }

  const loadTargetPolicyAssignments = async (targetId: string): Promise<{ assignments: TargetPolicyAssignments } | { errorKey: string }> => {
    try {
      return { assignments: await getTargetPolicyAssignments(targetId) }
    } catch (err) {
      return { errorKey: err instanceof Error ? err.message : 'admin.connectionHealth.errors.request' }
    }
  }

  const saveTargetPolicyAssignments = async (targetId: string, policyIds: string[]): Promise<{ assignments: TargetPolicyAssignments } | { errorKey: string }> => {
    try {
      const assignments = await setTargetPolicyAssignments(targetId, policyIds)
      invalidateAndScheduleAdminGroupsReload()
      return { assignments }
    } catch (err) {
      return { errorKey: err instanceof Error ? err.message : 'admin.connectionHealth.errors.request' }
    }
  }

  const loadAdminGroupTestConfiguration = async (adminGroupId: string): Promise<{ configuration: AdminGroupTestConfiguration } | { errorKey: string }> => {
    try { return { configuration: await getAdminGroupTestConfiguration(adminGroupId) } }
    catch (err) { return { errorKey: err instanceof Error ? err.message : 'admin.connectionHealth.errors.request' } }
  }

  const saveAdminGroupTestConfiguration = async (adminGroupId: string, input: GroupTestConfiguration | null): Promise<{ configuration: AdminGroupTestConfiguration } | { errorKey: string }> => {
    const workspace = adminGroupsWorkspace
    try {
      const configuration = await setAdminGroupTestConfiguration(adminGroupId, input)
      if (workspace !== adminGroupsWorkspace) return { configuration }
      // Discard reads and SSE snapshots that started before the committed save.
      adminGroupsRequestSequence++
      const byTarget = new Map(configuration.accounts.map(account => [account.targetId, account.testConfiguration]))
      adminGroups.value = adminGroups.value.map(group => {
        const healthSummary = { ...group.healthSummary }
        const accounts = group.accounts.map(account => {
          const nextConfiguration = byTarget.get(account.targetId)
          if (!nextConfiguration) return account
          const evidencePending = isTestConfigurationBlocked(nextConfiguration) || nextConfiguration.protocol !== (account.testConfiguration?.protocol ?? 'chat_completions')
          const hasProbePolicy = account.hasEnabledProbePolicy ?? account.hasEnabledPolicy ?? Boolean(account.hasAssignedPolicy)
          if (evidencePending && hasProbePolicy && account.probeAvailable && account.probeModelsConfigured !== false) {
            for (const model of judgedModelHealth(account)) {
              if (model.currentHealthResult?.status === 'unverified' || !model.configured) continue
              const field = `${model.state}Models` as 'healthyModels' | 'suspectModels' | 'degradedModels' | 'suspendedModels' | 'observingModels' | 'recoveringModels' | 'disabledModels'
              healthSummary[field] = Math.max(0, (healthSummary[field] ?? 0) - 1)
              if (model.state === 'suspect') healthSummary.healthyModels = Math.max(0, healthSummary.healthyModels - 1)
              // Backend degradedModels also includes observing and recovering.
              if (model.state === 'observing' || model.state === 'recovering') healthSummary.degradedModels = Math.max(0, healthSummary.degradedModels - 1)
              healthSummary.unconfiguredModels = (healthSummary.unconfiguredModels ?? 0) + 1
            }
          }
          return { ...account, testConfiguration: nextConfiguration, ...(evidencePending ? {
            modelHealth: account.modelHealth.map(model => ({ ...model, currentHealthResult: { status: 'unverified' as const }, lastSuccessLatencyMs: null, firstTokenMs: null, firstEventMs: null })),
          } : {}) }
        })
        return { ...group, accounts, healthSummary }
      })
      invalidateAdminGroupsReads()
      overview.value = overviewFromAdminGroups(adminGroups.value)
      if (terminalRefreshRequests.value > 0 || adminGroupsActiveRequests > 0) {
        adminGroupsReloadPending = true
        void flushAdminGroupsReload()
      } else await loadAdminGroups({ silent: true })
      return { configuration }
    } catch (err) { return { errorKey: err instanceof Error ? err.message : 'admin.connectionHealth.errors.request' } }
  }

  const loadAdminGroupPolicyConfiguration = async (adminGroupId: string): Promise<{ configuration: AdminGroupPolicyConfiguration } | { errorKey: string }> => {
    try {
      return { configuration: await getAdminGroupPolicyConfiguration(adminGroupId) }
    } catch (err) {
      return { errorKey: err instanceof Error ? err.message : 'admin.connectionHealth.errors.request' }
    }
  }

  const saveAdminGroupPolicyConfiguration = async (
    adminGroupId: string,
    input: AdminGroupPolicyConfigurationInput,
  ): Promise<{ configuration: AdminGroupPolicyConfiguration } | { errorKey: string }> => {
    try {
      const configuration = await setAdminGroupPolicyConfiguration(adminGroupId, input)
      invalidateAndScheduleAdminGroupsReload()
      return { configuration }
    } catch (err) {
      return { errorKey: err instanceof Error ? err.message : 'admin.connectionHealth.errors.request' }
    }
  }

  const disable = async (connectionId: string) => {
    isActionLoading.value = true
    errorKey.value = ''
    try {
      await disableConnection(connectionId)
      invalidateAndScheduleAdminGroupsReload()
      await loadAll()
      return true
    } catch (err) {
      errorKey.value = err instanceof Error ? err.message : 'admin.connectionHealth.errors.request'
      return false
    } finally {
      isActionLoading.value = false
    }
  }

  const restore = async (connectionId: string) => {
    isActionLoading.value = true
    errorKey.value = ''
    try {
      await restoreConnection(connectionId)
      invalidateAndScheduleAdminGroupsReload()
      await loadAll()
      return true
    } catch (err) {
      errorKey.value = err instanceof Error ? err.message : 'admin.connectionHealth.errors.request'
      return false
    } finally {
      isActionLoading.value = false
    }
  }

  return {
    overview,
    groups,
    adminGroups,
    adminGroupsLoaded,
    adminGroupsAcceptedRevision,
    getAdminGroupsCatalogScope: () => adminGroupsCatalogScope,
    adminGroupsReadFailure,
    events,
    policies,
    isLoading,
    isActionLoading,
    errorKey,
    manualRefreshState,
    manualRefreshSites,
    terminalRefreshSummary,
    refreshRunSnapshot,
    refreshConflictNotice,
    refreshConnectionState,
    cancelAdminGroupsRefresh,
    setAdminGroupsWorkspace,
    invalidateAdminGroupsReads,
    invalidateAndScheduleAdminGroupsReload,
    applyAccountTier,
    applyQuestionAnswerTodaySummary,
    applyQuestionAnswerRecentSummary,
    applyAccountPriority,
    applyAccountConcurrency,
    loadAll,
    loadOverview,
    loadGroups,
    loadAdminGroups,
    refreshAdminGroups,
    refreshAdminGroupsAutomatically,
    loadEvents,
    loadPolicies,
    savePolicy,
    removePolicy,
    createPolicyForSetup,
    updatePolicyForSetup,
    manualProbe,
    manualProbeTarget,
    discoverModels,
    runManualProbeOnce,
    updateTargetSchedulable,
    loadTargetPolicyAssignments,
    saveTargetPolicyAssignments,
    loadAdminGroupTestConfiguration,
    saveAdminGroupTestConfiguration,
    loadAdminGroupPolicyConfiguration,
    saveAdminGroupPolicyConfiguration,
    disable,
    restore,
  }
}

// adminTargetProbeCandidates 推导一个独立探活目标（账号/渠道）可手动探活的候选模型：
// 与后端 candidateModelSpecs 语义一致——策略池取当前 workspace 全部启用策略下的启用 modelTargets；
// 目标自带模型列表（account.models）非空时取「目标模型 ∩ 策略池」，否则用整个策略池。
// 保证前端展示的候选与后端实际会探活的模型一致，避免用户勾选到后端会拒绝的模型。
export function adminTargetProbeCandidates(
  account: AdminGroupAccount,
  policies: ConnectionHealthPolicy[],
): ProbeModelCandidate[] {
  const pool = new Map<string, ProbeModelCandidate>()
  for (const policy of policies) {
    if (!policy.enabled) continue
    for (const target of policy.modelTargets) {
      if (!target.enabled) continue
      if (pool.has(target.modelName)) continue
      pool.set(target.modelName, {
        modelName: target.modelName,
        providerFamily: target.providerFamily,
        policyId: policy.id,
        policyName: policy.name,
        autoRemoteActionEnabled: policy.autoRemoteActionEnabled,
        maxProbeTokens: target.maxProbeTokens,
      })
    }
  }

  const targetModels = (account.models ?? '')
    .split(',')
    .map((m) => m.trim())
    .filter((m) => m.length > 0)

  if (targetModels.length === 0) {
    return Array.from(pool.values())
  }
  const allowed = new Set(targetModels)
  return Array.from(pool.values()).filter((c) => allowed.has(c.modelName))
}

// matchingProbeCandidates 推导某条对接链路可手动探活的候选模型：按该链路所属的 own group
// （ownGroupId）匹配当前 workspace 下已启用策略的已启用 modelTargets——策略 ownGroupId 为空
// 表示匹配全部已对接分组链路。选择"前端基于 policies + groups 推导"而不是让后端在 Groups
// 响应里额外装载匹配摘要，是因为 policies 本身已经是前端已有的、职责单一的数据源，无需为了
// 这一个交互改动后端聚合接口的返回形态（更稳定、改动面更小）。
// 同一模型名可能被多条匹配策略重复收录（例如全局策略 + 该分组的专属策略都配置了同一模型），
// 这里按 modelName 去重，保留先匹配到的策略元信息，避免探活弹窗里出现重复行。
export function matchingProbeCandidates(ownGroupId: string, policies: ConnectionHealthPolicy[]): ProbeModelCandidate[] {
  const seen = new Set<string>()
  const candidates: ProbeModelCandidate[] = []
  for (const policy of policies) {
    if (!policy.enabled) continue
    if (policy.ownGroupId && policy.ownGroupId !== ownGroupId) continue
    for (const target of policy.modelTargets) {
      if (!target.enabled) continue
      if (seen.has(target.modelName)) continue
      seen.add(target.modelName)
      candidates.push({
        modelName: target.modelName,
        providerFamily: target.providerFamily,
        policyId: policy.id,
        policyName: policy.name,
        autoRemoteActionEnabled: policy.autoRemoteActionEnabled,
        maxProbeTokens: target.maxProbeTokens,
      })
    }
  }
  return candidates
}

// formatConnectionHealthTime 是分组健康页面/弹窗共用的时间展示格式化：非法或缺失日期统一
// 展示为 em dash，避免每个组件各自处理无效日期分支。
export function formatConnectionHealthTime(iso: string | null): string {
  if (!iso) return '—'
  const date = new Date(iso)
  if (Number.isNaN(date.getTime())) return '—'
  return new Intl.DateTimeFormat(locale, { dateStyle: 'medium', timeStyle: 'short', timeZone: 'Asia/Singapore' }).format(date)
}

// connectionHealthTimeMs 让显示层统一使用同一套有效时间判定。后端恢复成功后仍会保留
// 最近一次失败的错误详情，因此不能只凭 errorKey 判断它是否仍是当前异常。
function connectionHealthTimeMs(iso: string | null | undefined): number | null {
  if (!iso) return null
  const value = new Date(iso).getTime()
  return Number.isNaN(value) ? null : value
}

export function hasValidConnectionHealthTime(iso: string | null | undefined): boolean {
  return connectionHealthTimeMs(iso) != null
}

export const isTestConfigurationBlocked = (configuration?: EffectiveTestConfiguration): boolean =>
  configuration?.status === 'conflict' || configuration?.status === 'unavailable'

export const canOpenManualProbeHistory = (account: AdminGroupAccount): boolean => account.probeAvailable
  || (isTestConfigurationBlocked(account.testConfiguration)
    && ['', 'test_configuration_conflict', 'test_configuration_unavailable'].includes(account.probeUnavailableReason ?? ''))

export const hasCurrentHealthFailure = (model: ModelHealth): boolean =>
  model.currentHealthResult ? model.currentHealthResult.status === 'failure' : isConnectionHealthCurrentFailure(model)

export const testProtocolName = (protocol?: string | null): string =>
  protocol === 'messages' ? 'Messages' : protocol === 'responses' ? 'Responses' : protocol === 'chat_completions' ? 'Chat Completions' : ''

export function isConnectionHealthCurrentFailure(input: {
  lastFailureAt: string | null | undefined
  lastProbeAt: string | null | undefined
  lastSuccessAt: string | null | undefined
}): boolean {
  const lastFailureAt = connectionHealthTimeMs(input.lastFailureAt)
  const lastProbeAt = connectionHealthTimeMs(input.lastProbeAt)
  if (lastFailureAt == null || lastProbeAt == null || lastFailureAt < lastProbeAt) return false

  const lastSuccessAt = connectionHealthTimeMs(input.lastSuccessAt)
  return lastSuccessAt == null || lastFailureAt >= lastSuccessAt
}

// elapsedSeconds 是后端在响应时刻给出的快照，页面刷新前允许短暂滞后。没有可靠失败时间时，
// 即使秒数存在也不能单独显示，避免用户看到无法对应具体事件的“距今”。
export function formatConnectionHealthElapsed(
  elapsedSeconds: number | null | undefined,
  lastFailureAt: string | null | undefined,
): string {
  if (!hasValidConnectionHealthTime(lastFailureAt) || typeof elapsedSeconds !== 'number' || !Number.isFinite(elapsedSeconds) || elapsedSeconds < 0) return ''
  const totalMinutes = Math.floor(elapsedSeconds / 60)
  if (totalMinutes < 1) return '不到 1 分钟'
  if (totalMinutes < 60) return `${totalMinutes} 分钟`
  const totalHours = Math.floor(totalMinutes / 60)
  if (totalHours < 24) return `${totalHours} 小时`
  return `${Math.floor(totalHours / 24)} 天`
}

const PROBE_FAILURE_RESULTS = new Set([
  'network_fluctuation',
  'rate_limited',
  'server_error',
  'auth',
  'model_not_found',
  'invalid_response',
])

const CONNECTION_HEALTH_PROBE_RESULTS = new Set([
  'ok',
  'slow_response',
  ...PROBE_FAILURE_RESULTS,
])

const ACCOUNT_AUDIT_ACTIONS = new Set([
  'sub2api_priority_manual_set', 'sub2api_priority_manual_set_failed',
  'sub2api_concurrency_set', 'sub2api_concurrency_set_failed',
])

export const isConnectionHealthAuditAction = (action?: string): boolean => Boolean(action && ACCOUNT_AUDIT_ACTIONS.has(action))

export function isConnectionHealthProbeFailure(result: string): boolean {
  return PROBE_FAILURE_RESULTS.has(result)
}

export function buildConnectionHealthRecordSummary<T extends { result: string; remoteAction?: string; probeDisposition?: string | null }>(eventsDesc: readonly T[]): {
  records: T[]
  availabilityPct: number | null
} {
  const records = eventsDesc.slice(0, 60).slice().reverse()
  const probeRecords = records.filter((record) => !isConnectionHealthAuditAction(record.remoteAction) && record.probeDisposition !== 'invalid' && record.probeDisposition !== 'stale' && CONNECTION_HEALTH_PROBE_RESULTS.has(record.result))
  const okCount = probeRecords.filter((record) => record.result === 'ok' || record.result === 'slow_response').length
  return {
    records,
    availabilityPct: probeRecords.length > 0 ? Math.round((okCount / probeRecords.length) * 100) : null,
  }
}

// 元数据未加载时，最多只能从当前已加载事件窗口推导最近失败；账号动作（空模型名或 *）
// 不属于模型探活失败。remoteAction 可以附着在真实探活失败上，因此不作为排除条件。
export function latestConnectionHealthProbeFailure<T extends {
  modelName: string
  result: string
  createdAt: string
  probeDisposition?: string | null
  remoteAction?: string
}>(records: readonly T[]): T | null {
  let latest: T | null = null
  let latestAt = Number.NEGATIVE_INFINITY
  for (const record of records) {
    if (isConnectionHealthAuditAction(record.remoteAction) || record.probeDisposition === 'stale' || record.probeDisposition === 'invalid') continue
    if (!record.modelName || record.modelName === '*' || !isConnectionHealthProbeFailure(record.result)) continue
    const createdAt = connectionHealthTimeMs(record.createdAt)
    if (createdAt == null || createdAt <= latestAt) continue
    latest = record
    latestAt = createdAt
  }
  return latest
}

// connectionHealthMessageKey 将后端返回的 i18n key 或探活错误码转换为可安全展示的文案 key。
// 未知值统一回退到通用错误，避免把 admin.connectionHealth.* 等内部标识直接暴露给用户。
export function connectionHealthMessageKey(
  rawKey: string | null | undefined,
  hasTranslation: (key: string) => boolean,
): string {
  const normalized = rawKey?.trim() ?? ''
  if (!normalized) return 'admin.connectionHealth.errors.unknown'

  const candidate = normalized.startsWith('admin.')
    ? normalized
    : `admin.connectionHealth.errorKeys.${normalized}`
  return hasTranslation(candidate) ? candidate : 'admin.connectionHealth.errors.unknown'
}

// connectionHealthStateBadgeClass 是分组健康状态徽标的颜色映射，主列表和事件弹窗状态卡片
// 共用同一套配色，避免两处各自维护一份容易产生视觉不一致。
export function connectionHealthStateBadgeClass(state: ConnectionHealthState | string): string {
  switch (state) {
    case 'healthy':
      return 'bg-green-500/10 text-green-600 dark:text-green-400'
    case 'suspect':
      return 'bg-amber-500/10 text-amber-600 dark:text-amber-400'
    case 'degraded':
      return 'bg-amber-500/10 text-amber-600 dark:text-amber-400'
    case 'suspended':
      return 'bg-red-500/10 text-red-600 dark:text-red-400'
    case 'observing':
      return 'bg-blue-500/10 text-blue-600 dark:text-blue-400'
    case 'recovering':
      return 'bg-cyan-500/10 text-cyan-600 dark:text-cyan-400'
    case 'disabled':
      return 'bg-zinc-500/10 text-zinc-500 dark:text-zinc-400'
    default:
      return 'bg-zinc-500/10 text-zinc-500 dark:text-zinc-400'
  }
}

// connectionHealthRecordColorClass 是事件弹窗"近 60 次记录条"的着色规则：ok 绿色，网络类
// 波动/限流/响应解析失败琥珀色，服务端/鉴权/模型类错误红色，人工禁用/恢复中性蓝色，
// 不支持场景灰色。主视图和链路详情卡片共用同一份映射，避免颜色定义分散、后续不一致。
const RECORD_COLOR_CLASS: Record<string, string> = {
  ok: 'bg-green-500',
  slow_response: 'bg-amber-500',
  network_fluctuation: 'bg-amber-500',
  rate_limited: 'bg-amber-500',
  invalid_response: 'bg-amber-500',
  server_error: 'bg-red-500',
  auth: 'bg-red-500',
  model_not_found: 'bg-red-500',
  manual_disable: 'bg-blue-500',
  manual_restore: 'bg-blue-500',
  account_edit_success: 'bg-blue-500',
  account_edit_not_sent: 'bg-blue-500',
  account_edit_pending: 'bg-amber-500',
  unsupported: 'bg-zinc-400',
}

export function connectionHealthRecordColorClass(result: string): string {
  return RECORD_COLOR_CLASS[result] ?? 'bg-zinc-400'
}

export function connectionHealthProbeResultLabelKey(result: string, ruleVersion?: string): string {
  return `admin.connectionHealth.errorKeys.${result === 'slow_response' && ruleVersion === 'v2' ? 'delayed' : result}`
}

// remoteActionLabelKey 把后端记录的 remoteAction 原始字符串（见 backend connection_health/
// actions.go 的 RemoteAction* 常量）映射为 i18n key + 插值参数，供事件弹窗展示"这次探活触发
// 的远端动作是什么"。返回 null 表示这次探活没有触发任何远端动作（remoteAction 为空），
// 调用方此时不应渲染这一行，避免每张卡片都显示一行空文案。
// 刻意做成不依赖 useI18n() 的纯函数（返回 key 而不是已翻译文案），因为这个模块内的其它
// 展示型工具函数（connectionHealthStateBadgeClass 等）都是同样的纯函数风格，调用方在
// 组件模板里自己执行 t(key, params)。
export function remoteActionLabelKey(remoteAction: string): { key: string; params?: Record<string, number | string> } | null {
  if (!remoteAction) return null
  const prefix = 'admin.connectionHealth.remoteActions'
  switch (remoteAction) {
    case 'unsupported':
      return { key: `${prefix}.unsupported` }
    case 'skipped_independent_probe':
      return { key: `${prefix}.skippedIndependentProbe` }
    case 'skipped_target_conflict':
      return { key: `${prefix}.skippedTargetConflict` }
    case 'skipped_target_initially_disabled':
      return { key: `${prefix}.skippedTargetInitiallyDisabled` }
    case 'skipped_upstream_scheduling_disabled':
      return { key: `${prefix}.skippedUpstreamScheduling` }
    case 'skipped_sub2api_group_last_active':
      return { key: `${prefix}.skippedSub2apiLastActive` }
    case 'skipped_sub2api_group_last_model_source':
      return { key: 'admin.connectionHealth.errors.sub2apiGroupLastModelSource' }
    case 'skipped_sub2api_group_last_usable':
      return { key: `${prefix}.skippedSub2apiLastUsable` }
    case 'skipped_sub2api_group_inventory_incomplete':
      return { key: `${prefix}.skippedSub2apiInventoryIncomplete` }
    case 'sub2api_account_status_inactive':
      return { key: `${prefix}.sub2apiInactive` }
    case 'sub2api_account_status_active':
      return { key: `${prefix}.sub2apiActive` }
    case 'sub2api_account_status_inactive_failed':
      return { key: `${prefix}.sub2apiInactiveFailed` }
    case 'sub2api_account_status_active_failed':
      return { key: `${prefix}.sub2apiActiveFailed` }
    case 'sub2api_priority_manual_set':
      return { key: `${prefix}.sub2apiPriorityManualSet` }
    case 'sub2api_priority_manual_set_failed':
      return { key: `${prefix}.sub2apiPriorityManualSetFailed` }
    case 'sub2api_concurrency_set':
      return { key: `${prefix}.sub2apiConcurrencySet` }
    case 'sub2api_concurrency_set_failed':
      return { key: `${prefix}.sub2apiConcurrencySetFailed` }
    case 'sub2api_schedulable_enabled':
      return { key: `${prefix}.sub2apiSchedulableEnabled` }
    case 'sub2api_schedulable_disabled':
      return { key: `${prefix}.sub2apiSchedulableDisabled` }
    case 'sub2api_schedulable_enable_failed':
      return { key: `${prefix}.sub2apiSchedulableEnableFailed` }
    case 'sub2api_schedulable_disable_failed':
      return { key: `${prefix}.sub2apiSchedulableDisableFailed` }
    case 'newapi_channel_disabled':
      return { key: `${prefix}.newapiDisabled` }
    case 'newapi_channel_update_failed':
      return { key: `${prefix}.newapiUpdateFailed` }
  }
  const weightMatch = /^newapi_channel_weight_(\d+)$/.exec(remoteAction)
  if (weightMatch) {
    return { key: `${prefix}.newapiWeight`, params: { weight: Number(weightMatch[1]) } }
  }
  // 未识别的取值（理论上不应出现，但不要因为一个新常量没有及时加 i18n 映射就隐藏信息）
  // 原样透出，让用户至少能看到后端记录的原始动作字符串。
  return { key: `${prefix}.other`, params: { action: remoteAction } }
}
