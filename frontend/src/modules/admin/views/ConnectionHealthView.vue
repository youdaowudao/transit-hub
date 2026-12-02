<script setup lang="ts">
import { useChanshuiLauncher } from '../composables/useChanshuiLauncher'
import { costFailureText } from '../utils/upstream'
import { accountLabelForTarget, accountNameText, accountReminderLabel, displayAccountName, missingAccountNameHelp, upstreamAccountStatus, type HistoryAccountLabel } from '../utils/connectionHealthAccountLabel'
import { computed, onActivated, onDeactivated, onBeforeUnmount, onMounted, ref, shallowRef, watch, watchEffect } from 'vue'
import { useDocumentVisibility, useIntervalFn } from '@vueuse/core'
import { useRoute, useRouter } from 'vue-router'
import {
  Activity,
  AlertTriangle,
  ArrowDownUp,
  CheckCircle2,
  ChevronDown,
  ChevronUp,
  Gauge,
  FlaskConical,
  Layers,
  Loader2,
  RefreshCw,
  Search,
  Settings2,
  ShieldCheck,
} from 'lucide-vue-next'
import { Button } from '@/components/ui/button'
import { Tooltip } from '@/components/ui/tooltip'
import { modelControlRuleRevision, modelControlSupplyWarning } from '../utils/questionAnswerModelControl'
import {
  confirmRemoteActionCurrent, ConnectionHealthApiError, getPrioritySyncStatus, getRemoteActionCurrent,
  probeTargetWithProgress, refreshTargetMultiplier, RemoteActionCurrentError,
} from '../api/connectionHealth'
import type { AdminGroupsRefreshSite, ProbeTargetProgressPhase, RemoteActionCurrent, TargetMultiplierRefreshSite } from '../api/connectionHealth'
import { listUpstreamSites } from '../api/upstream'
import { listRealConnections } from '../api/mySites'
import { useMainAccountInventoryCheck } from '../composables/useMainAccountInventoryCheck'
import { groupRegistrationLines, inventoryGroupRegistrationHelp, refreshGroupRegistrationHelp } from '../utils/newAPIGroupRegistration'
import type { UpstreamSiteResponse } from '../types/upstream'
import { safeScopedErrorText } from '../utils/scopedErrorText'
import { canOpenManualProbeHistory, connectionHealthMessageKey, formatConnectionHealthTime, testProtocolName, useConnectionHealth } from '../composables/useConnectionHealth'
import { createRefreshCoordinator } from '../utils/connectionHealthRefresh'
import { collectConnectionHealthSiteIssues, isSiteLevelPriorityFailure, isSub2APIBinding, siteWebsiteLink, type BoundSiteRateState } from '../utils/connectionHealthSiteIssues'
import { publishChanshuiCatalog } from '../composables/chanshuiCatalog'
import { useAdminAccounts } from '../composables/useAdminAccounts'
import AdminGroupHealthDetail from '../components/dashboard/AdminGroupHealthDetail.vue'
import ConnectionHealthEventsDialog from '../components/dashboard/ConnectionHealthEventsDialog.vue'
import GroupHealthSetupDrawer from '../components/dashboard/GroupHealthSetupDrawer.vue'
import ManualOneTimeProbeDialog from '../components/dashboard/ManualOneTimeProbeDialog.vue'
import type { ManualProbeTargetSummary } from '../components/dashboard/ManualOneTimeProbeDialog.vue'
import { getQuestionAnswerSummary } from '../api/connectionHealth'
import QuestionAnswerBatchDrawer from '../components/dashboard/QuestionAnswerBatchDrawer.vue'
import QuestionAnswerScheduleDrawer from '../components/dashboard/QuestionAnswerScheduleDrawer.vue'
import QuestionAnswerModelControlDrawer from '../components/dashboard/QuestionAnswerModelControlDrawer.vue'
import QuestionAnswerScheduleBatchDialog from '../components/dashboard/QuestionAnswerScheduleBatchDialog.vue'
import { useQuestionAnswerRecentSummaries } from '../composables/useQuestionAnswerRecentSummaries'
import { useHiddenAccounts, hiddenWriteReason } from '../composables/useHiddenAccounts'
import { formatLastUsedAt } from '../utils/userLastUsed'
import { refreshQuestionAnswerQueue } from '../composables/useQuestionAnswerQueue'
import PolicyConfigDrawer from '../components/dashboard/PolicyConfigDrawer.vue'
import type { OwnGroupOption } from '../components/dashboard/PolicyConfigDrawer.vue'
import ProbePolicyListDialog from '../components/dashboard/ProbePolicyListDialog.vue'
import TargetPolicyAssignmentDialog from '../components/dashboard/TargetPolicyAssignmentDialog.vue'
import type {
  AccountFocusLabel,
  AccountTierResult,
  AdminGroupAccount,
  AdminGroupHealth,
	AdminGroupPolicyConfiguration,
  ConnectionHealthPolicy,
	ModelHealth,
	PolicyInput,
	PrioritySyncStatus,
  TargetMultiplierRefreshLine,
} from '../types/connectionHealth'
import { resolveConnectionHealthStrategyMode } from '../utils/connectionHealthPolicy'
import {
  collectPrioritySyncBlockers,
  isDisabledUpstreamSchedulable,
  type PrioritySyncBlocker,
  resolvePrioritySyncBlockReasonMessage,
  prioritySyncBlockReasonTranslationKey,
  resolvePrioritySyncFailureMessage,
  resolvePriorityWorkspaceLabel,
} from '../utils/connectionHealthMultiplier'
import {
  clearQuestionAnswerUnread,
  createDefaultConnectionHealthPreferences,
  markQuestionAnswerUnread,
  mergeConnectionHealthGroupOrder,
  readConnectionHealthPreferences,
  type ConnectionHealthPreferences,
  type QuestionAnswerPreferences,
  type QuestionAnswerSelectionPreferences,
  writeConnectionHealthPreferences,
} from '../utils/connectionHealthPreferences'

import { t, te, locale } from '@/locales'
const route = useRoute()
const router = useRouter()
const {
  overview,
  groups,
  adminGroups,
  adminGroupsAcceptedRevision,
  adminGroupsReadFailure,
  adminGroupsLoaded,
  getAdminGroupsCatalogScope,
  events,
  policies,
  isLoading,
  isActionLoading,
  errorKey,
  terminalRefreshSummary,
  refreshRunSnapshot,
  refreshConflictNotice,
  refreshConnectionState,
  cancelAdminGroupsRefresh,
  setAdminGroupsWorkspace,
  invalidateAdminGroupsReads,
  invalidateAndScheduleAdminGroupsReload,
  applyAccountTier,
  applyAccountPriority,
  applyAccountConcurrency,
  applyQuestionAnswerTodaySummary,
  applyQuestionAnswerRecentSummary,
  loadAll,
  loadGroups,
  loadAdminGroups,
  refreshAdminGroups,
  refreshAdminGroupsAutomatically: refreshAdminGroupsAutomaticallyRequest,
  loadEvents,
  loadPolicies,
  removePolicy,
  savePolicy,
  updateTargetSchedulable,
} = useConnectionHealth()
const { currentAccount } = useAdminAccounts()

const searchText = ref('')
const selectedType = ref('')
const selectedGroupId = ref('')
const focusedGroupId = ref('')
const focusNotice = ref('')
const focusAccountTarget = ref<{ groupId: string; accountIds: string[] } | null>(null)
const selectedConnectionId = ref('')
const eventsDialogOpen = ref(false)
let eventsOpenRequestSequence = 0
const siteNameMap = ref<Map<string, string>>(new Map())
// 常驻提示区：已对接站点最近一次分组倍率读取未确认。独立于站点名称读取和"辅助读取失败"。
const boundSiteRateState = ref<BoundSiteRateState>({ kind: 'idle' })
let boundSiteRateSeq = 0
const focusedAccountLabels = computed<Record<string, AccountFocusLabel>>(() => {
  const savedLabels = boundSiteRateState.value.kind === 'idle' ? {} : boundSiteRateState.value.accountLabels
  return Object.fromEntries((focusAccountTarget.value?.accountIds ?? []).map(id => {
    const current = adminGroups.value.flatMap(group => group.accounts).find(account => account.id === id)
    return [id, { name: current?.name?.trim() || savedLabels[id]?.name || '', siteNames: savedLabels[id]?.siteNames ?? [] }]
  }))
})
const preferences = ref<ConnectionHealthPreferences>(createDefaultConnectionHealthPreferences())
const groupManagerOpen = ref(false)
const prioritySyncStatus = ref<PrioritySyncStatus | null>(null)
let priorityStatusRequestSequence = 0
type RemoteAccountStatus = 'active' | 'inactive'
type ConfirmableRemoteAction = RemoteActionCurrent & {
  dispatchId: string
  pendingValue: RemoteAccountStatus
  currentValue: RemoteAccountStatus
  willMarkAs: 'applied' | 'rejected'
}
type RemoteActionDialog = {
  workspaceId: string
  accountId: string
  accountLabel: string
  phase: 'reading' | 'ready' | 'submitting' | 'blocked'
  preview?: ConfirmableRemoteAction
  message?: string
}
const remoteActionDialog = shallowRef<RemoteActionDialog | null>(null)
const remoteActionNotice = ref('')
const clearRemoteAction = () => {
  remoteActionDialog.value = null
  remoteActionNotice.value = ''
}
const actionDiagnosticAccountLabel = (diagnostic: { accountId: string; accountName?: string }): string => {
  const targetId = `sub2api:${preferenceScope.value}:${diagnostic.accountId}`
  const live = adminGroups.value.flatMap(group => group.accounts).find(account => account.targetId === targetId)
  const label = accountLabelForTarget(accountLabelsByTarget.value, targetId)
  return accountReminderLabel({ ...label, name: accountNameText(live?.name, diagnostic.accountName, label.name) })
}
const actionDiagnosticNameMissing = (diagnostic: { accountId: string; accountName?: string }): boolean => {
  const targetId = `sub2api:${preferenceScope.value}:${diagnostic.accountId}`
  return !accountNameText(accountLabelsByTarget.value[targetId]?.name, diagnostic.accountName)
}
const actionDiagnosticReasonLabel = (reason: string): string => {
  const prefix = 'admin.connectionHealth.groupDetail.remoteActionPending.reasons'
  const key = `${prefix}.${reason}`
  return te(key) ? t(key) : t(`${prefix}.unknown`)
}
const refreshLoading = ref(false)
type RefreshMode = 'manual' | 'automatic'
const refreshMode = ref<RefreshMode | null>(null)
const lastRefreshMode = ref<RefreshMode | null>(null)
const manualRefreshLoading = computed(() => refreshLoading.value && refreshMode.value === 'manual')
const refreshStartedAt = ref<number | null>(null)
const refreshWaitSeconds = ref(0)
let refreshWaitTimer: ReturnType<typeof setInterval> | null = null
const refreshCoordinator = createRefreshCoordinator()
const preferenceScope = computed(() => currentAccount.value?.id ?? 'anonymous')
const multiplierRefreshingTargets = ref(new Set<string>())
const multiplierRefreshResults = ref(new Map<string, TargetMultiplierRefreshLine[]>())
let multiplierRefreshWorkspaceRevision = 0
let multiplierRefreshViewRevision = 0
const clearMultiplierRefreshResults = () => {
  multiplierRefreshViewRevision++
  multiplierRefreshResults.value.clear()
}
watch(preferenceScope, () => { multiplierRefreshWorkspaceRevision++ }, { flush: 'sync' })
watch([preferenceScope, () => currentAccount.value?.platform], clearRemoteAction, { flush: 'sync' })
// 屏蔽清单：只影响分组详情账号表、批量问答候选、计划表单候选和模型管理条目，不改健康探测与统计。
const hiddenAccounts = useHiddenAccounts()
const hiddenNotice = ref('')
const hiddenListEnabled = computed(() => currentAccount.value?.platform === 'sub2api' && preferenceScope.value !== 'anonymous')
const hiddenTargetIds = computed(() => hiddenAccounts.hiddenTargetIds.value)
const accountLabelsByTarget = computed<Record<string, AccountFocusLabel>>(() => {
  const workspace = preferenceScope.value
  const labels: Record<string, AccountFocusLabel> = {}
  if (currentAccount.value && (!currentAccount.value.platform || currentAccount.value.platform === 'sub2api')) {
    const saved = boundSiteRateState.value.kind === 'idle' ? {} : boundSiteRateState.value.accountLabels
    for (const [id, label] of Object.entries(saved)) labels[`sub2api:${workspace}:${id}`] = label
  }
  for (const group of adminGroups.value) for (const account of group.accounts) {
    const parts = account.targetId?.split(':')
    if (parts?.length !== 3 || parts[1] !== workspace) continue
    const saved = labels[account.targetId]
    labels[account.targetId] = { name: accountNameText(account.name, saved?.name), siteNames: saved?.siteNames ?? [] }
  }
  return labels
})
const documentVisibility = useDocumentVisibility()
const mainTableMounted = ref(false)
const displayedQuestionAnswerTargetIds = ref<string[]>([])
const scheduleStatsRevision = ref(0)
const recentSummaries = useQuestionAnswerRecentSummaries({ workspace: () => preferenceScope.value, visible: () => mainTableMounted.value && documentVisibility.value === 'visible', apply: applyQuestionAnswerRecentSummary })
const recentSummaryFailures = recentSummaries.failures
const modelControlFailures = recentSummaries.modelControlFailures
const scheduleReadOnlyBatch = ref<{ targetId: string; batchId: string; accountName: string; accountNameNote?: string } | null>(null)
const historyAccountLabel = ref<HistoryAccountLabel | null>(null)
let loadedPreferenceScope = ''

type QuickProbePhase = 'starting' | ProbeTargetProgressPhase
type QuickProbeSessionIdentity = {
  targetId: string
  workspaceId: string
  workspaceLifecycle: number
  controller: AbortController
}
type QuickProbeSuccess = {
  protocol?: string | null
  timeoutSeconds?: number | null
  modelName: string
  latencyMs: number
}
type QuickProbeReloadObligation = {
  workspaceLifecycle: number
  workspaceId: string
  version: number
}

const quickProbePhases = ref<Record<string, QuickProbePhase>>({})
const quickProbeErrors = ref<Record<string, string>>({})
const quickProbeSuccesses = ref<Record<string, QuickProbeSuccess>>({})
const quickProbeSessions = new Map<string, QuickProbeSessionIdentity>()
const quickProbeSuccessTimers = new Map<string, ReturnType<typeof setTimeout>>()
let quickProbeWorkspaceLifecycle = 0
let quickProbeReloadVersion = 0
let quickProbeReloadSettledVersion = 0
let quickProbeReloadPendingVersion = 0
let quickProbeReloadInFlight: Promise<boolean> | null = null

const clearQuickProbeSuccess = (targetId: string) => {
  const timer = quickProbeSuccessTimers.get(targetId)
  if (timer) clearTimeout(timer)
  quickProbeSuccessTimers.delete(targetId)
  if (!quickProbeSuccesses.value[targetId]) return
  const next = { ...quickProbeSuccesses.value }
  delete next[targetId]
  quickProbeSuccesses.value = next
}

const clearAllQuickProbeSuccesses = () => {
  for (const timer of quickProbeSuccessTimers.values()) clearTimeout(timer)
  quickProbeSuccessTimers.clear()
  quickProbeSuccesses.value = {}
}

const setQuickProbeSuccess = (targetId: string, success: QuickProbeSuccess) => {
  clearQuickProbeSuccess(targetId)
  const workspaceLifecycle = quickProbeWorkspaceLifecycle
  quickProbeSuccesses.value = { ...quickProbeSuccesses.value, [targetId]: success }
  const timer = setTimeout(() => {
    if (
      workspaceLifecycle !== quickProbeWorkspaceLifecycle
      || quickProbeSuccessTimers.get(targetId) !== timer
    ) return
    quickProbeSuccessTimers.delete(targetId)
    const next = { ...quickProbeSuccesses.value }
    delete next[targetId]
    quickProbeSuccesses.value = next
  }, 20_000)
  quickProbeSuccessTimers.set(targetId, timer)
}

const invalidateQuickProbeSession = (clearErrors: boolean) => {
  quickProbeWorkspaceLifecycle++
  for (const identity of quickProbeSessions.values()) identity.controller.abort()
  quickProbeSessions.clear()
  quickProbeReloadVersion = 0
  quickProbeReloadSettledVersion = 0
  quickProbeReloadPendingVersion = 0
  quickProbeReloadInFlight = null
  quickProbePhases.value = {}
  clearAllQuickProbeSuccesses()
  if (clearErrors) quickProbeErrors.value = {}
}

type AuxiliaryFailureSource = 'policies' | 'events' | 'priority' | 'siteNames'
type AuxiliaryFailure = {
  source: AuxiliaryFailureSource
  reasonKey: string
}
const auxiliaryFailures = ref<AuxiliaryFailure[]>([])

const groupTypes = ['public', 'exclusive', 'subscription']
const groupTypeLabel = (type: string): string => t(`admin.connectionHealth.groupTypes.${groupTypes.includes(type) ? type : 'public'}`)

const groupCostDisplay = (value: number | null | undefined): string => {
  if (value === null || value === undefined || !Number.isFinite(value)) return t('admin.connectionHealth.costUnknown')
  return t('admin.upstream.currency.amountValue', { amount: value.toFixed(2) })
}

const groupCostReasonDisplay = (reason?: string): string => costFailureText(reason)

const updatePreferences = (updater: (current: ConnectionHealthPreferences) => ConnectionHealthPreferences) => {
  const next = updater(preferences.value)
  preferences.value = next
  writeConnectionHealthPreferences(preferenceScope.value, next)
}

const loadPreferences = (scope: string) => {
  if (loadedPreferenceScope === scope) return
  preferences.value = readConnectionHealthPreferences(scope)
  loadedPreferenceScope = scope
}

const questionAnswerSummaryFailures = ref<Set<string>>(new Set())
const questionAnswerSummaryPending = new Map<string, number>()
const questionAnswerSummarySettled = new Map<string, number>()
const questionAnswerSummaryRequests = new Map<string, AbortController>()
let questionAnswerSummaryLifecycle = 0
const clearQuestionAnswerSummaryRequests = () => {
  questionAnswerSummaryLifecycle++
  for (const controller of questionAnswerSummaryRequests.values()) controller.abort()
  questionAnswerSummaryRequests.clear()
  questionAnswerSummaryPending.clear()
  questionAnswerSummarySettled.clear()
  questionAnswerSummaryFailures.value = new Set()
}
const refreshQuestionAnswerSummary = async (targetId: string) => {
  if (questionAnswerSummaryRequests.has(targetId)) return
  const workspace = preferenceScope.value
  const lifecycle = questionAnswerSummaryLifecycle
  if (!targetId.startsWith(`sub2api:${workspace}:`)) return
  const controller = new AbortController()
  questionAnswerSummaryRequests.set(targetId, controller)
  const isCurrent = () => lifecycle === questionAnswerSummaryLifecycle && workspace === preferenceScope.value && !controller.signal.aborted
  try {
    while (isCurrent() && (questionAnswerSummaryPending.get(targetId) ?? 0) > (questionAnswerSummarySettled.get(targetId) ?? 0)) {
      const version = questionAnswerSummaryPending.get(targetId)!
      try {
        const summary = await getQuestionAnswerSummary(targetId, controller.signal)
        if (!isCurrent()) return
        if (summary.targetId !== targetId) throw new Error('admin.connectionHealth.errors.request')
        if (version !== questionAnswerSummaryPending.get(targetId)) continue
        applyQuestionAnswerTodaySummary(summary)
        questionAnswerSummarySettled.set(targetId, version)
        const failures = new Set(questionAnswerSummaryFailures.value); failures.delete(targetId); questionAnswerSummaryFailures.value = failures
      } catch (error) {
        if (!isCurrent()) return
        if (version !== questionAnswerSummaryPending.get(targetId)) continue
        questionAnswerSummaryFailures.value = new Set([...questionAnswerSummaryFailures.value, targetId])
        return
      }
    }
  } finally {
    if (questionAnswerSummaryRequests.get(targetId) === controller) questionAnswerSummaryRequests.delete(targetId)
  }
}
const onQuestionAnswerStatsDirty = (targetId: string) => {
  if (!targetId.startsWith(`sub2api:${preferenceScope.value}:`)) return
  refreshQuestionAnswerQueue(preferenceScope.value)
  questionAnswerSummaryPending.set(targetId, (questionAnswerSummaryPending.get(targetId) ?? 0) + 1)
  void refreshQuestionAnswerSummary(targetId)
  recentSummaries.refreshTargets([targetId])
  scheduleStatsRevision.value++
}
const retryQuestionAnswerSummaries = (targetId: string) => { void refreshQuestionAnswerSummary(targetId); recentSummaries.retry(targetId) }
const onScheduleSettled = (targetIds: string[]) => { for (const targetId of targetIds) onQuestionAnswerStatsDirty(targetId) }
const onDisplayedQuestionAnswerTargets = (targetIds: string[]) => { displayedQuestionAnswerTargetIds.value = [...new Set(targetIds)]; recentSummaries.refreshTargets(displayedQuestionAnswerTargetIds.value) }
const retryPendingQuestionAnswerSummaries = () => {
  for (const [targetId, version] of questionAnswerSummaryPending) if (version > (questionAnswerSummarySettled.get(targetId) ?? 0)) void refreshQuestionAnswerSummary(targetId)
}

let hiddenRereadNotice = ''
let hiddenReloadRevision: number | undefined
const savedHiddenOperation = ref<{ action: string; revision: number } | null>(null)
watch([preferenceScope, hiddenListEnabled], ([scope, enabled]) => {
  hiddenAccounts.reset(enabled ? scope : '')
  hiddenNotice.value = ''
  hiddenRereadNotice = ''
  hiddenReloadRevision = undefined
  savedHiddenOperation.value = null
  if (enabled) void hiddenAccounts.load()
}, { immediate: true })
// 每次接受新的分组主列表（普通读取和刷新流两条路径）后重读屏蔽清单，使另一标签页的修改在下次刷新时生效。
// 摘要、探活结果等本地补丁不触发重读。
watch(() => adminGroupsAcceptedRevision?.value, () => {
  savedHiddenOperation.value = null
  if (hiddenListEnabled.value) void hiddenAccounts.load()
})
watch([preferenceScope, hiddenTargetIds], ([scope, ids], [previousScope, previousIds]) => {
  if (!hiddenListEnabled.value || scope !== previousScope) return
  if (ids.size === previousIds.size && [...ids].every(id => previousIds.has(id))) return
  hiddenReloadRevision = invalidateAndScheduleAdminGroupsReload?.()
})
const hiddenCountForGroup = (group: AdminGroupHealth): number => group.accounts.filter(account => hiddenTargetIds.value.has(account.targetId)).length
const hiddenDisplayName = (targetId: string, fallback?: string): string => accountNameText(accountLabelsByTarget.value[targetId]?.name, fallback, targetId.split(':').pop())
const changeHiddenAccount = async (targetId: string, hidden: boolean, name: string) => {
  const action = `${hidden ? '屏蔽' : '取消屏蔽'}「${name}」`
  hiddenNotice.value = ''
  hiddenRereadNotice = ''
  savedHiddenOperation.value = null
  const previousReloadRevision = hiddenReloadRevision
  const previousAcceptedRevision = adminGroupsAcceptedRevision?.value
  const result = await hiddenAccounts.write(targetId, hidden, hidden ? name : '')
  if (!result) return
  const { outcome, reread } = result
  if (outcome.kind === 'saved') {
    if (hiddenReloadRevision !== undefined && hiddenReloadRevision !== previousReloadRevision && adminGroupsAcceptedRevision?.value === previousAcceptedRevision) {
      savedHiddenOperation.value = { action, revision: hiddenReloadRevision }
    }
    const reason = hiddenAccounts.readError.value
    if (!reread && reason) {
      hiddenNotice.value = `「${action}」已保存，屏蔽清单没有读到（${reason}）。主站结果尚未确认，请重新读取清单并刷新分组健康。`
      hiddenRereadNotice = hiddenNotice.value
    } else {
      hiddenNotice.value = hidden
        ? `已保存「${action}」。后台处理结果可在分组健康页的状态和操作诊断查看。`
        : `已取消屏蔽「${name}」。后台将按当前策略判断是否探测或调整主站，请到分组详情查看。`
    }
  } else if (outcome.kind === 'rejected') {
    hiddenNotice.value = `「${action}」没有保存（${hiddenWriteReason(outcome)}）。这次请求没有改主站。请核对工作区和账号，或按上面的原因处理后重试。`
  } else if (hiddenAccounts.unconfirmed.value) {
    hiddenNotice.value = `「${action}」没有确认（${hiddenWriteReason(outcome)}）。可能已经保存，后台也可能开始处理。请先重新读取清单核对，再决定是否重试。`
    hiddenRereadNotice = hiddenNotice.value
  }
}
const onHideAccount = async (account: AdminGroupAccount) => {
  if (!hiddenListEnabled.value || !account.targetId || hiddenAccounts.writing.value) return
  const name = hiddenDisplayName(account.targetId, account.name)
  if (!confirm(`确认屏蔽「${name}」？检查到屏蔽的新一批正式探测会停止，已经放行的一批仍可能继续请求。后台可能恢复健康管理曾改过的 Priority 或启用状态，也可能重新排列其他受管账号。可到「分组显示管理 → 屏蔽的账号」取消屏蔽。`)) return
  await changeHiddenAccount(account.targetId, true, name)
}
const onUnhideAccount = async (targetId: string, savedName: string) => {
  if (!hiddenListEnabled.value || hiddenAccounts.writing.value) return
  await changeHiddenAccount(targetId, false, hiddenDisplayName(targetId, savedName))
}
const reloadHiddenAccounts = async () => {
  const notice = hiddenRereadNotice
  if (await hiddenAccounts.load(true) && notice && hiddenNotice.value === notice) {
    hiddenNotice.value = ''
    hiddenRereadNotice = ''
  }
}

watch(preferenceScope, (scope, previous) => {
  prioritySyncStatus.value = null
  priorityStatusRequestSequence++
  historyAccountLabel.value = null
  focusNotice.value = ''
  focusAccountTarget.value = null
  boundSiteRateState.value = { kind: 'idle' }
  boundSiteRateSeq++
  // 整页打开时工作区在挂载后才读到，进入页面那次读取会被上面丢弃，需按新工作区重读；首次触发由进入页面负责读取。
  if (previous !== undefined) void loadBoundSiteRateStatus()
  invalidateQuickProbeSession(true)
  clearQuestionAnswerSummaryRequests()
  recentSummaries.reset()
  displayedQuestionAnswerTargetIds.value = []
  scheduleReadOnlyBatch.value = null
  setAdminGroupsWorkspace(scope)
  loadPreferences(scope)
}, { immediate: true })

const filteredGroups = computed(() => {
  const keyword = searchText.value.trim().toLocaleLowerCase()
  return orderedGroups.value
    .filter(group => !preferences.value.hiddenGroupIds.includes(group.id))
    .filter((group) => {
      if (selectedType.value && group.type !== selectedType.value) return false
      if (!keyword) return true
      return group.name.toLocaleLowerCase().includes(keyword)
        || group.platform.toLocaleLowerCase().includes(keyword)
        || group.accounts.some((account) => (account.name || account.id).toLocaleLowerCase().includes(keyword))
    })
})

const emptyGroupMessage = computed(() => {
  if (adminGroups.value.length === 0 || searchText.value.trim() || selectedType.value) {
    return t('admin.connectionHealth.adminEmpty')
  }
  return t('admin.connectionHealth.groupDisplay.noVisibleGroups')
})

const groupMonitoringEnabled = (group: AdminGroupHealth): boolean =>
  group.hasEnabledProbePolicy ?? group.hasEnabledPolicy ?? group.assignedPolicies?.some((policy) => policy.enabled) ?? Boolean(group.hasAssignedPolicy)

const compareDefaultGroups = (first: AdminGroupHealth, second: AdminGroupHealth): number => {
  const firstRank = first.minProductionRank ?? null
  const secondRank = second.minProductionRank ?? null
  if (firstRank == null || secondRank == null) {
    if (firstRank != null) return -1
    if (secondRank != null) return 1
  } else if (firstRank !== secondRank) {
    return firstRank - secondRank
  }
  const monitoredDiff = Number(groupMonitoringEnabled(first)) - Number(groupMonitoringEnabled(second))
  if (monitoredDiff !== 0) return -monitoredDiff
  const nameDiff = first.name.localeCompare(second.name)
  return nameDiff !== 0 ? nameDiff : first.id.localeCompare(second.id)
}

const orderedGroups = computed(() => {
  const currentGroups = adminGroups.value
  const currentIds = currentGroups.map(group => group.id)
  const hasStoredOrder = preferences.value.groupOrder.some(id => currentIds.includes(id))
  if (!hasStoredOrder) return [...currentGroups].sort(compareDefaultGroups)

  const order = mergeConnectionHealthGroupOrder(preferences.value.groupOrder, currentIds)
  const groupMap = new Map(currentGroups.map(group => [group.id, group]))
  return order.flatMap(id => {
    const group = groupMap.get(id)
    return group ? [group] : []
  })
})

// 模型检测名单与账号表用同一份屏蔽清单扣掉屏蔽账号；清单还没读到时与账号表一样暂时不扣。
watch([preferenceScope, adminGroupsLoaded, () => adminGroupsAcceptedRevision?.value, filteredGroups, hiddenTargetIds], ([scope, loaded, , groups, hidden]) => {
  const source = getAdminGroupsCatalogScope?.()
  if (scope === 'anonymous' || scope !== loadedPreferenceScope || !loaded || source?.workspaceId !== scope || currentAccount.value?.platform !== 'sub2api') return
  publishChanshuiCatalog(scope, groups, source.session, hidden)
}, { immediate: true, flush: 'post' })

const sameStringArray = (first: string[], second: string[]): boolean =>
  first.length === second.length && first.every((value, index) => value === second[index])

watch(
  [() => adminGroups.value.map(group => group.id), preferenceScope],
  ([currentIds, scope]) => {
    if (scope === 'anonymous' || currentIds.length === 0) return
    if (!preferences.value.groupOrder.some(id => currentIds.includes(id))) return
    const mergedOrder = mergeConnectionHealthGroupOrder(preferences.value.groupOrder, currentIds)
    if (sameStringArray(mergedOrder, preferences.value.groupOrder)) return
    updatePreferences(current => ({ ...current, groupOrder: mergedOrder }))
  },
)

const selectedGroup = computed(() => filteredGroups.value.find(group => group.id === selectedGroupId.value) ?? filteredGroups.value[0] ?? null)
watch(selectedGroup, group => { if (!group) displayedQuestionAnswerTargetIds.value = [] })
watch([preferenceScope, () => selectedGroup.value?.id], clearMultiplierRefreshResults, { flush: 'sync' })

watch(filteredGroups, (nextGroups) => {
  if (nextGroups.some((group) => group.id === selectedGroupId.value)) return
  selectedGroupId.value = nextGroups[0]?.id ?? ''
}, { immediate: true })

const routeQueryValue = (value: unknown): string => {
  if (Array.isArray(value)) return typeof value[0] === 'string' ? value[0] : ''
  return typeof value === 'string' ? value : ''
}

const clearGroupFocusQuery = async () => {
  const query = { ...route.query }
  delete query.focusGroupId
  delete query.focusGroupName
  delete query.focusAccountIds
  delete query.focusWorkspace
  await router.replace({ query })
}

const consumeRouteGroupFocus = async () => {
  const focusId = routeQueryValue(route.query.focusGroupId).trim()
  const focusName = routeQueryValue(route.query.focusGroupName).trim()
  if (!focusId && !focusName) return
  if (!adminGroupsLoaded.value) return
  const focusWorkspace = routeQueryValue(route.query.focusWorkspace).trim()
  if (focusWorkspace && preferenceScope.value === 'anonymous') return
  focusNotice.value = ''
  focusAccountTarget.value = null
  if (focusWorkspace && focusWorkspace !== preferenceScope.value) {
    focusNotice.value = '这次要查看的分组属于另一个工作区，当前工作区已经不同，所以没有定位。需要时请回到分组倍率重新点站点名称。'
    await clearGroupFocusQuery()
    return
  }

  const target = filteredGroups.value.find(group => (
    (focusId && group.id === focusId) || (!focusId && focusName && group.name === focusName)
  ))
  if (target) {
    selectedGroupId.value = target.id
    focusedGroupId.value = target.id
  }
  const knownGroup = target ?? adminGroups.value.find(group => (
    (focusId && group.id === focusId) || (!focusId && focusName && group.name === focusName)
  ))
  const accountIds = [...new Set(routeQueryValue(route.query.focusAccountIds).split(',').map(id => id.trim()).filter(Boolean))]
  if (knownGroup && accountIds.length) focusAccountTarget.value = { groupId: knownGroup.id, accountIds }
  if (!target) {
    const name = knownGroup?.name || focusName || `分组编号 ${focusId}`
    if (knownGroup && preferences.value.hiddenGroupIds.includes(knownGroup.id)) {
      focusNotice.value = `要查看的分组「${name}」在本页被设为不显示。请点左侧‘管理分组显示’勾选它，再在列表里点它；这只改本机显示，不会修改主站。`
    } else if (knownGroup) {
      focusNotice.value = `要查看的分组「${name}」被当前搜索或类型筛选挡住了。请清空搜索、把类型选为‘全部类型’，再在列表里点它。`
    } else {
      focusNotice.value = `主站分组列表里没有找到「${name}」，可能已在主站删除或改名。请点右上角‘刷新’重新读取；仍没有时，到分组倍率检查这条对接。`
    }
  }
  await clearGroupFocusQuery()
}

watchEffect(() => { void consumeRouteGroupFocus() })

const selectGroup = (groupId: string) => {
  focusNotice.value = ''
  if (focusAccountTarget.value?.groupId !== groupId) focusAccountTarget.value = null
  selectedGroupId.value = groupId
  focusedGroupId.value = ''
}

const clearGroupHighlight = () => {
  focusedGroupId.value = ''
}

const monitoredGroupCount = computed(() => adminGroups.value.filter(groupMonitoringEnabled).length)
const conflictCount = computed(() => adminGroups.value.reduce((sum, group) => sum + (group.priorityConflictCount ?? 0), 0))
const hiddenAccountsReadKey = 'admin.connectionHealth.errors.hiddenAccountsRead'
const healthStatisticsReadFailure = () => t('admin.connectionHealth.errors.hiddenHealthStatisticsRead', {
  statistics: t(`admin.connectionHealth.errors.${adminGroupsLoaded.value ? 'hiddenHealthStatisticsRetained' : 'hiddenHealthStatisticsEmpty'}`),
})
const readableMessage = (rawKey: string): string => t(connectionHealthMessageKey(rawKey, te))
const displayedHiddenNotice = computed(() => {
  const operation = savedHiddenOperation.value
  const failure = adminGroupsReadFailure?.value
  if (!operation || !failure || operation.revision !== failure.revision || hiddenAccounts.readError.value) return hiddenNotice.value
  const reason = failure.errorKey === hiddenAccountsReadKey ? '读取屏蔽清单失败' : readableMessage(failure.errorKey)
  return `「${operation.action}」已保存，分组健康统计没有读到（${reason}）。主站结果尚未确认，请重新读取清单并刷新分组健康。`
})

const auxiliarySourceLabel = (source: AuxiliaryFailureSource): string =>
  t(`admin.connectionHealth.refreshStatus.auxiliarySource.${source}`)
const auxiliaryFailureText = (failure: AuxiliaryFailure): string =>
  t('admin.connectionHealth.refreshStatus.auxiliaryFailure', {
    source: auxiliarySourceLabel(failure.source),
    reason: readableMessage(failure.reasonKey),
  })

const setAuxiliaryFailure = (source: AuxiliaryFailureSource, reasonKey: string) => {
  auxiliaryFailures.value = [
    ...auxiliaryFailures.value.filter(failure => failure.source !== source),
    { source, reasonKey },
  ]
}

const clearAuxiliaryFailure = (source: AuxiliaryFailureSource) => {
  auxiliaryFailures.value = auxiliaryFailures.value.filter(failure => failure.source !== source)
}

const runAuxiliaryRequest = async (source: AuxiliaryFailureSource, request: () => Promise<boolean | void>): Promise<boolean> => {
  clearAuxiliaryFailure(source)
  try {
    const ok = await request()
    if (ok === false) {
      const reasonKey = 'admin.connectionHealth.errors.request'
      setAuxiliaryFailure(source, reasonKey)
      return false
    }
    return true
  } catch (err) {
    const reasonKey = err instanceof Error ? err.message : 'admin.connectionHealth.errors.request'
    setAuxiliaryFailure(source, reasonKey)
    return false
  }
}

const priorityFailureTime = computed(() => {
	const raw = prioritySyncStatus.value?.lastFailureAt
	if (!raw) return t('admin.connectionHealth.prioritySync.unknownTime')
	const parsed = new Date(raw)
	return Number.isNaN(parsed.getTime())
		? t('admin.connectionHealth.prioritySync.unknownTime')
		: parsed.toLocaleString(locale, { hour12: false, timeZone: 'Asia/Singapore' })
})
const prioritySyncBlockers = computed(() => collectPrioritySyncBlockers(adminGroups.value).map(blocker => ({ ...blocker, accountName: displayAccountName(accountLabelsByTarget.value[blocker.targetId]?.name, blocker.accountName) })))
const priorityWorkspaceLabel = computed(() => resolvePriorityWorkspaceLabel(
  currentAccount.value?.displayName,
  prioritySyncStatus.value?.workspaceId ?? currentAccount.value?.id ?? '',
))
const priorityFailureText = computed(() => {
	const status = prioritySyncStatus.value
	if (!status || (status.status !== 'failed' && status.status !== 'partial')) return ''
	if (status.errorKey === hiddenAccountsReadKey) return t('admin.connectionHealth.errors.hiddenHealthPriorityRead')
	const reasonKey = connectionHealthMessageKey(status.errorKey, te)
	const reason = t(reasonKey === 'admin.connectionHealth.errors.unknown'
		? 'admin.connectionHealth.prioritySync.unknownReason'
		: reasonKey)
	const message = resolvePrioritySyncFailureMessage(
		{ ...status, workspaceId: priorityWorkspaceLabel.value },
		priorityFailureTime.value,
		reason,
	)
	return t(message.key, message.params)
})
const priorityFailedTargets = computed(() => prioritySyncStatus.value?.status === 'failed'
  ? (prioritySyncStatus.value.failedTargets ?? []).slice(0, 10)
  : [])
const priorityFailedTargetsMore = computed(() => Math.max(0,
  (prioritySyncStatus.value?.failedCount ?? 0) - priorityFailedTargets.value.length,
))
const priorityFailedTargetReasonLabel = (reason: string): string => {
  const prefix = 'admin.connectionHealth.prioritySync.failedTargetReasons'
  const key = `${prefix}.${reason}`
  return te(key) ? t(key) : t(`${prefix}.other`)
}
const pendingDiagnosticReasons = new Set(['pending', 'conflict', 'uncertain', 'legacy', 'dual_claim', 'overdue'])
const pendingDiagnosticAccountIds = computed(() => new Set(
  (prioritySyncStatus.value?.actionDiagnostics ?? [])
    .filter(diagnostic => pendingDiagnosticReasons.has(diagnostic.reason))
    .map(diagnostic => diagnostic.accountId),
))
const priorityBlockReasonLabel = (blocker: PrioritySyncBlocker): string => {
  if (blocker.reason === 'group_missing') {
    const group = blocker.groupName ? `「${blocker.groupName}」` : ''
    const id = blocker.groupId ? `（ID ${blocker.groupId}）` : ''
    return t('admin.connectionHealth.siteIssues.priority.groupMissing', {
      group: group + id || t('admin.connectionHealth.siteIssues.priority.unknownGroup'),
      groups: availablePrioritySiteGroups(blocker.siteId),
    })
  }
  if (blocker.reason === 'key_missing' || blocker.reason === 'key_deleted') return t('admin.connectionHealth.siteIssues.priority.keyMissing')
  if (blocker.reason === 'binding_missing') return t('admin.connectionHealth.siteIssues.priority.bindingMissing')
  const message = resolvePrioritySyncBlockReasonMessage(blocker.reason, blocker.groupName, blocker.groupId)
  return t(prioritySyncBlockReasonTranslationKey(message.key), message.params)
}
const priorityBlockerSiteLabel = (siteId: string): string =>
  siteId ? siteName(siteId) : t('admin.connectionHealth.prioritySync.siteUnknown')
const priorityBlockerDetailsChanged = computed(() => {
  const status = prioritySyncStatus.value
  if (!status || (status.status !== 'partial' && status.errorKey !== 'admin.connectionHealth.errors.priorityMetadataUnavailable')) return false
  return status.failedCount !== prioritySyncBlockers.value.length
})

const loadPrioritySyncStatus = async (): Promise<boolean> => {
  const workspace = preferenceScope.value, sequence = ++priorityStatusRequestSequence
	try {
    const result = await getPrioritySyncStatus()
    if (workspace !== preferenceScope.value || sequence !== priorityStatusRequestSequence || result.workspaceId !== workspace) return true
		prioritySyncStatus.value = result
    return true
	} catch {
    if (workspace !== preferenceScope.value || sequence !== priorityStatusRequestSequence) return true
		// 同步状态是轻量辅助信息；读取失败不覆盖主列表的真实请求错误。
    return false
	}
}

const applySavedGroupConfiguration = (configuration?: AdminGroupPolicyConfiguration) => {
	if (!configuration) return
	const index = adminGroups.value.findIndex(group => group.id === configuration.adminGroupId)
	if (index < 0) return
	const current = adminGroups.value[index]
	const excluded = new Set(configuration.excludedTargetIds)
	adminGroups.value[index] = {
		...current,
		assignedPolicyIds: [...configuration.policyIds],
		assignedPolicies: [...configuration.policies],
		probeSortFallbackMultiplier: configuration.probeSortFallbackMultiplier ?? null,
		excludedAccountCount: current.accounts.filter(account => excluded.has(account.targetId)).length,
		accounts: current.accounts.map(account => ({ ...account, excludedFromGroupPolicy: excluded.has(account.targetId) })),
	}
}

const loadSiteNames = async (): Promise<boolean> => {
  try {
    const sites = await listUpstreamSites()
    siteNameMap.value = new Map(sites.map((site) => [site.id, site.name]))
    return true
  } catch {
    // 站点名称仅用于事件展示，失败时保留 ID，不阻塞健康主流程。
    return false
  }
}

// 只认三种原因，不透传返回文字：返回文字可能是未翻译的文字键或内部说明。
const boundSiteRateFailureReason = (error: unknown): string => {
  const message = error instanceof Error ? error.message : ''
  if (message === 'admin.mySites.errors.network' || message === 'admin.upstream.errors.network') return t('admin.connectionHealth.boundSiteRateStatus.reasonNetwork')
  if (message === 'auth.errors.unauthorized') return t('auth.errors.unauthorized')
  return t('admin.connectionHealth.boundSiteRateStatus.reasonUnknown')
}

// async 包装让同步抛出的错误也成为失败结果；本函数自己不抛错。
const settleBoundSiteRead = async <T,>(read: () => Promise<T>): Promise<T> => read()

const loadBoundSiteRateStatus = async (owner: () => boolean = () => true): Promise<boolean> => {
  const seq = ++boundSiteRateSeq
  const [sitesResult, connectionsResult] = await Promise.allSettled([
    settleBoundSiteRead(() => listUpstreamSites()),
    settleBoundSiteRead(() => listRealConnections()),
  ])
  // 较早发出的读取（含切换工作区前发出的）成功、失败都丢弃。
  if (seq !== boundSiteRateSeq || !owner()) return false
  const sites = sitesResult.status === 'fulfilled' && Array.isArray(sitesResult.value) ? sitesResult.value : null
  const connections = connectionsResult.status === 'fulfilled' && Array.isArray(connectionsResult.value) ? connectionsResult.value : null
  const accountLabels: Record<string, AccountFocusLabel> = Object.create(null)
  for (const connection of connections ?? []) {
    if (connection?.adminPlatform && connection.adminPlatform !== 'sub2api') continue
    const id = typeof connection?.adminAccountId === 'string' ? connection.adminAccountId.trim() : ''
    if (!id) continue
    const name = typeof connection.adminAccountName === 'string' ? connection.adminAccountName.trim() : ''
    const site = sites?.find(site => site?.id === connection.upstreamSiteId)
    const siteName = (typeof site?.name === 'string' ? site.name.trim() : '')
      || (typeof connection.siteName === 'string' ? connection.siteName.trim() : '')
    const label = accountLabels[id] ??= { name: '', siteNames: [] }
    if (!label.name) label.name = name
    if (siteName && !label.siteNames.includes(siteName)) label.siteNames.push(siteName)
  }
  if (sites && connections) {
    const boundIds = new Set<string>()
    for (const connection of connections) {
      const status = typeof connection?.status === 'string' ? connection.status.trim() : ''
      if (status !== '' && status !== 'active') continue
      const siteId = typeof connection?.upstreamSiteId === 'string' ? connection.upstreamSiteId.trim() : ''
      if (siteId) boundIds.add(siteId)
    }
    boundSiteRateState.value = { kind: 'ready', sites, connections, boundIds, accountLabels }
    return true
  }
  const unknown = t('admin.connectionHealth.boundSiteRateStatus.reasonUnknown')
  const reasons: string[] = []
  if (!sites) reasons.push(sitesResult.status === 'rejected' ? boundSiteRateFailureReason(sitesResult.reason) : unknown)
  if (!connections) reasons.push(connectionsResult.status === 'rejected' ? boundSiteRateFailureReason(connectionsResult.reason) : unknown)
  boundSiteRateState.value = { kind: 'failed', failedSites: !sites, failedConnections: !connections, reasons, accountLabels }
  return false
}
const mainAccountInventoryCheck = useMainAccountInventoryCheck(() => currentAccount.value, loadBoundSiteRateStatus)
const { busy: inventoryBusy, summary: inventorySummary, error: inventoryError, registrationLines: inventoryRegistrationLines } = mainAccountInventoryCheck
const checkMainAccountInventory = () => mainAccountInventoryCheck.run()

const boundSiteRateTime = (value: unknown): string => {
  const parsed = typeof value === 'string' && value ? new Date(value) : null
  return parsed && !Number.isNaN(parsed.getTime())
    ? parsed.toLocaleString(locale, { hour12: false, timeZone: 'Asia/Singapore' })
    : t('admin.connectionHealth.boundSiteRateStatus.unknownTime')
}

const boundSiteRateRows = computed(() => {
  const state = boundSiteRateState.value
  if (state.kind !== 'ready') return []
  return state.sites
    .filter(site => site.enabled !== false
      && site.status === 'connected'
      && site.metrics?.rateNoticeObservation?.confirmed === false
      && state.boundIds.has(site.id))
    .sort((a, b) => a.name.localeCompare(b.name))
    .map(site => ({
      id: site.id,
      name: site.name,
      time: boundSiteRateTime(site.metrics.rateNoticeObservation?.observedAt),
      reason: safeScopedErrorText(site.metrics.rateNoticeObservation?.reason) || t('admin.connectionHealth.boundSiteRateStatus.missingReason'),
    }))
})

const boundSiteRateFailureText = computed(() => {
  const state = boundSiteRateState.value
  if (state.kind !== 'failed') return ''
  const items = [
    ...(state.failedSites ? [t('admin.connectionHealth.boundSiteRateStatus.failedSites')] : []),
    ...(state.failedConnections ? [t('admin.connectionHealth.boundSiteRateStatus.failedConnections')] : []),
  ]
  return t('admin.connectionHealth.boundSiteRateStatus.failure', { items: items.join('、'), reasons: state.reasons.join('；') })
})

const siteIssues = computed(() => collectConnectionHealthSiteIssues(boundSiteRateState.value, adminGroups.value))
const siteIssueIds = computed(() => new Set(siteIssues.value.map(site => site.id)))
const siteIssuesPrefix = 'admin.connectionHealth.siteIssues'
const siteIssueText = (site: (typeof siteIssues.value)[number]): string => {
  const reason = (te(site.issueKey) ? t(site.issueKey) : t(`${siteIssuesPrefix}.${site.issueKey ? 'unknownError' : 'noErrorRecorded'}`)).replace(/。$/, '')
  const accounts = site.accounts.map(account => account.groups.length
    ? t(`${siteIssuesPrefix}.accountInGroups`, { account: account.name, groups: account.groups.join('、') })
    : account.name).join('、')
  return t(`${siteIssuesPrefix}.site`, {
    site: site.name, reason, count: site.count,
    accounts: site.count > site.accounts.length ? accounts + t(`${siteIssuesPrefix}.moreAccounts`, { count: site.count }) : accounts,
    advice: t(`${siteIssuesPrefix}.advice.${site.category}`),
  })
}
const staleConnectionCount = computed(() => currentAccount.value?.platform === 'sub2api' && boundSiteRateState.value.kind === 'ready'
  ? boundSiteRateState.value.connections.filter(connection => connection?.status === 'missing' && isSub2APIBinding(connection)).length
  : 0)
const boundSite = (siteId: string): UpstreamSiteResponse | undefined => boundSiteRateState.value.kind === 'ready'
  ? boundSiteRateState.value.sites.find(site => site?.id === siteId)
  : undefined
const availablePrioritySiteGroups = (siteId: string): string => {
  const groups = boundSite(siteId)?.metrics?.groups
  if (!groups?.length) return t(`${siteIssuesPrefix}.priority.groupsUnavailable`)
  return [...groups].sort((first, second) => first.name.localeCompare(second.name, locale)).slice(0, 10)
    .map(group => `${group.name} ${group.multiplier == null ? t(`${siteIssuesPrefix}.priority.unknownMultiplier`) : group.multiplierDisplay || `${group.multiplier}x`}`).join('、')
}
const priorityBlockerWebsite = (blocker: PrioritySyncBlocker): string => siteWebsiteLink(boundSite(blocker.siteId))
const priorityGroupReasons = new Set(['group_missing', 'group_ambiguous', 'group_not_found'])
const priorityBindingReasons = new Set([...priorityGroupReasons, 'key_missing', 'key_deleted', 'binding_missing'])
const groupRatesLink = (siteId: string): string => siteId ? `/admin/group-rates?siteId=${encodeURIComponent(siteId)}` : '/admin/group-rates'

const disabledUpstreamAccounts = computed(() => {
  if (currentAccount.value?.platform !== 'sub2api') return []
  const byTarget = new Map<string, { account: AdminGroupAccount; groupNames: Map<string, string> }>()
  for (const group of adminGroups.value) {
    for (const account of group.accounts) {
      if (!isDisabledUpstreamSchedulable(account)) continue
      const entry = byTarget.get(account.targetId) ?? { account, groupNames: new Map<string, string>() }
      entry.groupNames.set(group.id, group.name)
      byTarget.set(account.targetId, entry)
    }
  }
  const state = boundSiteRateState.value
  return [...byTarget.values()].map(({ account, groupNames }) => {
    const siteName = state.kind === 'ready' ? state.sites.find(site => site.id === account.upstreamSiteId)?.name : ''
    return {
      targetId: account.targetId,
      name: displayAccountName(account.name),
      id: account.id,
      site: siteName || account.upstreamSiteId || t('admin.connectionHealth.disabledUpstream.unknownSite'),
      groups: [...groupNames.values()].join('、'),
      status: t(`admin.connectionHealth.disabledUpstream.status.${upstreamAccountStatus(account.status)}`, {
        status: account.status || t('admin.connectionHealth.groupDetail.unknownUpstreamStatus'),
      }),
    }
  })
})

const mainSiteAccountListUrl = computed(() => {
  const baseUrl = currentAccount.value?.baseUrl
  if (!baseUrl) return ''
  try {
    const url = new URL(baseUrl)
    if (url.protocol !== 'https:' && url.protocol !== 'http:') return ''
    url.username = ''
    url.password = ''
    url.search = ''
    url.hash = ''
    url.pathname = `${url.pathname.replace(/\/+$/, '')}/admin/accounts`
    return url.href
  } catch {
    return ''
  }
})

const moveGroup = (groupId: string, offset: -1 | 1) => {
  const ids = orderedGroups.value.map(group => group.id)
  const index = ids.indexOf(groupId)
  const targetIndex = index + offset
  if (index < 0 || targetIndex < 0 || targetIndex >= ids.length) return
  const nextOrder = [...ids]
  ;[nextOrder[index], nextOrder[targetIndex]] = [nextOrder[targetIndex], nextOrder[index]]
  updatePreferences(current => ({ ...current, groupOrder: nextOrder }))
}

const toggleGroupVisibility = (groupId: string) => {
  updatePreferences((current) => {
    const hidden = new Set(current.hiddenGroupIds)
    if (hidden.has(groupId)) hidden.delete(groupId)
    else hidden.add(groupId)
    return { ...current, hiddenGroupIds: Array.from(hidden) }
  })
}

const setHideUnmonitoredAccounts = (value: boolean) => {
  updatePreferences(current => ({ ...current, hideUnmonitoredAccounts: value }))
}

const stopRefreshWaitTimer = () => {
  if (refreshWaitTimer !== null) {
    clearInterval(refreshWaitTimer)
    refreshWaitTimer = null
  }
  refreshStartedAt.value = null
  refreshWaitSeconds.value = 0
}

const startRefreshWaitTimer = () => {
  stopRefreshWaitTimer()
  refreshStartedAt.value = Date.now()
  refreshWaitSeconds.value = 0
  refreshWaitTimer = setInterval(() => {
    if (refreshStartedAt.value === null) return
    refreshWaitSeconds.value = Math.floor((Date.now() - refreshStartedAt.value) / 1000)
  }, 1000)
}

const loadMainListIfIdle = async (reload: () => Promise<unknown>): Promise<boolean> => {
  if (refreshCoordinator.isRefreshActive()) return false
  await reload()
  return true
}

const quickProbeIdentityIsCurrent = (identity: QuickProbeSessionIdentity): boolean =>
  identity.workspaceLifecycle === quickProbeWorkspaceLifecycle
  && identity.workspaceId === preferenceScope.value
  && !identity.controller.signal.aborted

const activeQuickProbeIsCurrent = (identity: QuickProbeSessionIdentity): boolean =>
  quickProbeIdentityIsCurrent(identity) && quickProbeSessions.get(identity.targetId) === identity

const quickProbeReloadWorkspaceIsCurrent = (obligation: QuickProbeReloadObligation): boolean =>
  obligation.workspaceLifecycle === quickProbeWorkspaceLifecycle
  && obligation.workspaceId === preferenceScope.value

const runQuickProbeAuthoritativeReload = async (obligation: QuickProbeReloadObligation) => {
  if (!quickProbeReloadWorkspaceIsCurrent(obligation)) return
  quickProbeReloadPendingVersion = Math.max(quickProbeReloadPendingVersion, obligation.version)

  while (
    quickProbeReloadWorkspaceIsCurrent(obligation)
    && quickProbeReloadPendingVersion > quickProbeReloadSettledVersion
  ) {
    if (refreshCoordinator.isRefreshActive()) return
    if (quickProbeReloadInFlight) {
      const loaded = await quickProbeReloadInFlight
      if (!loaded) return
      continue
    }

    const version = quickProbeReloadPendingVersion
    let trackedRead!: Promise<boolean>
    trackedRead = (async () => {
      let loaded = false
      try {
        loaded = await loadAdminGroups({ silent: true })
      } catch {
        // 权威补读失败不能覆盖正式探活已经确认的本次成功或失败结论；留待下一轮刷新补读。
      }
      if (!quickProbeReloadWorkspaceIsCurrent(obligation)) return false
      if (!loaded) {
        quickProbeReloadPendingVersion = Math.max(quickProbeReloadPendingVersion, version)
        return false
      }

      quickProbeReloadSettledVersion = Math.max(quickProbeReloadSettledVersion, version)
      if (quickProbeReloadSettledVersion >= quickProbeReloadPendingVersion) quickProbeReloadPendingVersion = 0
      return true
    })().finally(() => {
      if (quickProbeReloadInFlight === trackedRead) quickProbeReloadInFlight = null
    })
    quickProbeReloadInFlight = trackedRead
    if (!await trackedRead) return
  }
}

const reloadQuickProbeAuthoritatively = async (identity: QuickProbeSessionIdentity) => {
  if (!quickProbeIdentityIsCurrent(identity)) return
  const obligation: QuickProbeReloadObligation = {
    workspaceLifecycle: quickProbeWorkspaceLifecycle,
    workspaceId: identity.workspaceId,
    version: ++quickProbeReloadVersion,
  }
  quickProbeReloadPendingVersion = Math.max(quickProbeReloadPendingVersion, obligation.version)
  await runQuickProbeAuthoritativeReload(obligation)
}

const flushPendingQuickProbeReload = async () => {
  if (quickProbeReloadPendingVersion <= quickProbeReloadSettledVersion) return
  await runQuickProbeAuthoritativeReload({
    workspaceLifecycle: quickProbeWorkspaceLifecycle,
    workspaceId: preferenceScope.value,
    version: quickProbeReloadPendingVersion,
  })
}

let groupReloadPending = false
const reloadGroupsAfterMutation = async () => {
	const started = await loadMainListIfIdle(() => loadAdminGroups({ silent: true }))
	if (!started) groupReloadPending = true
}

const flushPendingGroupReload = async () => {
	if (!groupReloadPending) return
	groupReloadPending = false
	const started = await loadMainListIfIdle(() => loadAdminGroups({ silent: true }))
	if (!started) groupReloadPending = true
}

const completeRefresh = (generation: number) => {
	if (!refreshCoordinator.complete(generation)) return
	lastRefreshMode.value = refreshMode.value === 'manual' && !refreshConflictNotice.value ? 'manual' : 'automatic'
	refreshMode.value = null
	refreshLoading.value = false
	stopRefreshWaitTimer()
	void flushPendingGroupReload()
	void flushPendingQuickProbeReload()
}

let lastEntryRefreshAt = 0
const refreshOnEntry = () => {
  const now = Date.now()
  if (now - lastEntryRefreshAt < 500) return
  lastEntryRefreshAt = now
  if (!refreshCoordinator.isManualRefreshActive()) void refreshAdminGroupsAutomatically()
  void loadGroups({ silent: true })
  void runAuxiliaryRequest('events', () => loadEvents(undefined, { recordError: false }))
  void runAuxiliaryRequest('policies', () => loadPolicies({ recordError: false }))
  void runAuxiliaryRequest('siteNames', loadSiteNames)
	void runAuxiliaryRequest('priority', loadPrioritySyncStatus)
  void loadBoundSiteRateStatus()
}

onMounted(() => { mainTableMounted.value = true; recentSummaries.resume(); refreshOnEntry() })
onActivated(() => { mainTableMounted.value = true; recentSummaries.refreshTargets(displayedQuestionAnswerTargetIds.value); refreshOnEntry() })
onDeactivated(() => {
  mainTableMounted.value = false
  mainAccountInventoryCheck.reset()
  recentSummaries.suspend()
  clearMultiplierRefreshResults()
  clearRemoteAction()
})
const autoRefresh = async () => {
  if (documentVisibility.value !== 'visible' || probeDialogOpen.value || !refreshCoordinator.shouldRunAutomaticRefresh()) return
  await Promise.all([
    refreshAdminGroupsAutomatically(),
    loadGroups({ silent: true }),
    runAuxiliaryRequest('events', () => loadEvents(selectedConnectionId.value || undefined, { recordError: false })),
    runAuxiliaryRequest('priority', loadPrioritySyncStatus),
  ])
}
// immediate=false 会让 VueUse 的 interval 保持暂停；这里只关闭首次回调，计时器本身必须启动。
useIntervalFn(() => void autoRefresh(), 30_000, { immediate: true, immediateCallback: false })
useIntervalFn(() => { if (mainTableMounted.value && documentVisibility.value === 'visible') recentSummaries.refreshTargets(displayedQuestionAnswerTargetIds.value) }, 30_000, { immediate: true, immediateCallback: false })
watch(modelControlRuleRevision, value => { if (value.workspace === preferenceScope.value) recentSummaries.refreshTargets(displayedQuestionAnswerTargetIds.value) })
watch(documentVisibility, (visibility) => {
  if (visibility === 'visible') {
    retryPendingQuestionAnswerSummaries()
    recentSummaries.refreshTargets(displayedQuestionAnswerTargetIds.value)
    recentSummaries.resume()
    void autoRefresh()
    if (mainTableMounted.value) void loadBoundSiteRateStatus()
  }
  else recentSummaries.suspend()
})

const refreshAdminGroupsAutomatically = async (): Promise<boolean> => {
  const generation = refreshCoordinator.beginAutomatic()
  if (generation === null) return false
  refreshMode.value = 'automatic'
  refreshLoading.value = true
  startRefreshWaitTimer()
  try {
    return await refreshAdminGroupsAutomaticallyRequest()
  } finally {
    completeRefresh(generation)
  }
}

const refresh = async () => {
  const refreshWorkspace = preferenceScope.value
  quickProbeErrors.value = {}
  clearAllQuickProbeSuccesses()
  const generation = refreshCoordinator.begin()
  if (generation === null) return
  refreshMode.value = 'manual'
  refreshLoading.value = true
  startRefreshWaitTimer()
  void runAuxiliaryRequest('policies', () => loadPolicies({ recordError: false }))
  void runAuxiliaryRequest('events', () => loadEvents(undefined, { recordError: false }))
  void runAuxiliaryRequest('priority', loadPrioritySyncStatus)
  try {
    await refreshAdminGroups()
  } finally {
    completeRefresh(generation)
    void loadBoundSiteRateStatus()
    if (refreshWorkspace === preferenceScope.value) refreshQuestionAnswerQueue(refreshWorkspace)
  }
}

onBeforeUnmount(() => {
  mainTableMounted.value = false
  clearRemoteAction()
  recentSummaries.reset()
  clearQuestionAnswerSummaryRequests()
  invalidateQuickProbeSession(true)
  cancelAdminGroupsRefresh()
  stopRefreshWaitTimer()
	groupReloadPending = false
})

const siteName = (siteId: string): string => siteNameMap.value.get(siteId) ?? siteId

type RefreshFailureMessage = {
  phase: 'siteSync' | 'multiplier' | 'mainGroups' | 'refresh'
  reason: 'auth' | 'network' | 'invalidResponse' | 'request' | 'timeout' | 'queueTimeout' | 'requestTimeout' | 'connections' | 'unavailable' | 'disabled' | 'session' | 'updating' | 'cancelled' | 'stale' | 'internal'
}

const refreshFailureMessages: Record<string, RefreshFailureMessage> = {
  refresh_internal_error: { phase: 'refresh', reason: 'internal' },
  site_sync_connections: { phase: 'siteSync', reason: 'connections' },
  site_sync_auth: { phase: 'siteSync', reason: 'auth' },
  site_sync_network: { phase: 'siteSync', reason: 'network' },
  site_sync_invalid_response: { phase: 'siteSync', reason: 'invalidResponse' },
  site_sync_request: { phase: 'siteSync', reason: 'request' },
  site_sync_timeout: { phase: 'siteSync', reason: 'timeout' },
  site_sync_unavailable: { phase: 'siteSync', reason: 'unavailable' },
  site_sync_disabled: { phase: 'siteSync', reason: 'disabled' },
  site_sync_session: { phase: 'siteSync', reason: 'session' },
  site_sync_cancelled: { phase: 'siteSync', reason: 'cancelled' },
  site_sync_updating: { phase: 'siteSync', reason: 'updating' },
  site_sync_failed: { phase: 'siteSync', reason: 'request' },
  multiplier_auth: { phase: 'multiplier', reason: 'auth' },
  multiplier_timeout: { phase: 'multiplier', reason: 'timeout' },
  multiplier_queue_timeout: { phase: 'multiplier', reason: 'queueTimeout' },
  multiplier_request_timeout: { phase: 'multiplier', reason: 'requestTimeout' },
  multiplier_unavailable: { phase: 'multiplier', reason: 'unavailable' },
  multiplier_network: { phase: 'multiplier', reason: 'network' },
  multiplier_invalid_response: { phase: 'multiplier', reason: 'invalidResponse' },
  multiplier_request: { phase: 'multiplier', reason: 'request' },
  main_groups_unavailable: { phase: 'mainGroups', reason: 'unavailable' },
}

const refreshFailureMessagesByStatus: Record<string, RefreshFailureMessage> = {
  'admin.connectionHealth.errors.network': { phase: 'refresh', reason: 'network' },
  'admin.connectionHealth.errors.request': { phase: 'refresh', reason: 'request' },
  auth_failed: { phase: 'refresh', reason: 'auth' },
  stale: { phase: 'multiplier', reason: 'stale' },
  unavailable: { phase: 'refresh', reason: 'unavailable' },
  timeout: { phase: 'refresh', reason: 'timeout' },
  disabled: { phase: 'siteSync', reason: 'disabled' },
}

const refreshFailureLabel = (errorKey: string, status: string, retained = false): string => {
  if (errorKey === hiddenAccountsReadKey) return healthStatisticsReadFailure()
  const failureMessage = refreshFailureMessages[errorKey] ?? refreshFailureMessagesByStatus[status]
  const phase = t(`admin.connectionHealth.refreshStatus.failurePhase.${failureMessage?.phase ?? 'unknown'}`)
  const reason = t(`admin.connectionHealth.refreshStatus.failureReason.${failureMessage?.reason ?? 'unknown'}`)
  const retainedSuffix = retained
    ? `，${t('admin.connectionHealth.refreshStatus.retainedSnapshot')}`
    : ''
  return `${phase}：${reason}${retainedSuffix}`
}

const refreshSiteStatusLabel = (site: AdminGroupsRefreshSite): string => {
  const errorKey = site.errorKey?.trim() ?? ''
  return refreshFailureLabel(errorKey, site.status, site.status === 'stale')
}

const failedRefreshSites = computed(() => (terminalRefreshSummary.value?.sites ?? []).filter(site => site.status !== 'success' && site.status !== 'disabled'))
const refreshSummaryState = computed(() => terminalRefreshSummary.value?.state ?? null)
const refreshSummaryErrorKey = computed(() => {
  const errorKey = terminalRefreshSummary.value?.errorKey?.trim() ?? ''
  const representedBySiteFailure = failedRefreshSites.value.some(site => site.errorKey?.trim() === errorKey)
  return errorKey && !representedBySiteFailure ? errorKey : ''
})
const refreshSummaryErrorLabel = computed(() => refreshFailureLabel(refreshSummaryErrorKey.value, refreshSummaryState.value ?? 'failure'))
const refreshConflictText = computed(() => {
  const notice = refreshConflictNotice.value.trim()
  return notice.startsWith('admin.') ? readableMessage(notice) : notice
})
const refreshStageLabel = (stage: string): string => {
  const knownStages = ['discovering', 'site_sync', 'multiplier_refresh', 'main_groups', 'complete']
  return t(`admin.connectionHealth.refreshStatus.stage.${knownStages.includes(stage) ? stage : 'unknown'}`)
}
const refreshProgressLabel = computed(() => refreshRunSnapshot.value
  ? t('admin.connectionHealth.refreshStatus.progress', {
      stage: refreshStageLabel(refreshRunSnapshot.value.stage),
      completed: refreshRunSnapshot.value.stageCompletedSites ?? 0,
      total: refreshRunSnapshot.value.stageTotalSites ?? 0,
    })
  : '')
const refreshWaitingLabel = (siteName: string, phase: string, elapsedSeconds: number): string =>
  t('admin.connectionHealth.refreshStatus.waitingSite', {
    site: siteName,
    phase: refreshStageLabel(phase),
    seconds: elapsedSeconds,
  })
const refreshIssueLabel = (issue: { errorKey: string; status: string; groupRatesWarning?: import('../types/upstream').GroupRatesWarning }): string =>
  issue.groupRatesWarning ? [issue.groupRatesWarning.message, issue.groupRatesWarning.detail, issue.groupRatesWarning.next].filter(Boolean).join('；') : refreshFailureLabel(issue.errorKey, issue.status)

const targetMultiplierRefreshPrefix = 'admin.connectionHealth.targetMultiplierRefresh'
const multiplierRefreshSiteLine = (site: TargetMultiplierRefreshSite): TargetMultiplierRefreshLine | null => {
  if (site.status === 'site_read_failed') return { tone: 'error', text: t(`${targetMultiplierRefreshPrefix}.siteReadFailed`) }
  const name = site.siteName || site.siteId
  if (site.errorKey === 'site_sync_timeout' || site.errorKey === 'site_sync_cancelled') {
    return { tone: 'muted', text: t(`${targetMultiplierRefreshPrefix}.siteUnconfirmed`, { site: name }) }
  }
  if (site.status === 'success') {
    if (!site.groupRatesWarning) return null
    const warning = refreshIssueLabel({ ...site, errorKey: site.errorKey ?? '' })
    return { tone: 'warning', text: t(`${targetMultiplierRefreshPrefix}.siteWarning`, { site: name, warning }) }
  }
  const reason = [refreshFailureLabel(site.errorKey ?? '', site.status), safeScopedErrorText(site.errorDetail)].filter(Boolean).join('；')
  return { tone: 'error', text: t(`${targetMultiplierRefreshPrefix}.siteFailed`, { site: name, reason }) }
}

const multiplierRefreshErrorText = (error: unknown): string => {
  const key = error instanceof Error ? error.message : ''
  const refusedKey = `${targetMultiplierRefreshPrefix}.refusedReasons.${key}`
  if (te(refusedKey)) return t(`${targetMultiplierRefreshPrefix}.refused`, { reason: t(refusedKey) })
  const reason = key === 'admin.connectionHealth.errors.network'
    ? t(`${targetMultiplierRefreshPrefix}.network`)
    : te(key) && key !== 'admin.connectionHealth.errors.request'
      ? t(key)
      : error instanceof ConnectionHealthApiError
        ? t(`${targetMultiplierRefreshPrefix}.unknownWithStatus`, { status: error.status })
        : t(`${targetMultiplierRefreshPrefix}.unknown`)
  return t(`${targetMultiplierRefreshPrefix}.requestFailed`, { reason })
}

const onRefreshTargetMultiplier = async (targetId: string) => {
  const workspaceId = currentAccount.value?.id
  if (!workspaceId || currentAccount.value?.platform !== 'sub2api' || !targetId || manualRefreshLoading.value
    || multiplierRefreshingTargets.value.has(targetId)) return

  const workspaceRevision = multiplierRefreshWorkspaceRevision
  const viewRevision = multiplierRefreshViewRevision
  multiplierRefreshingTargets.value.add(targetId)
  multiplierRefreshResults.value.delete(targetId)
  let lines: TargetMultiplierRefreshLine[]
  try {
    const result = await refreshTargetMultiplier(targetId, workspaceId)
    lines = []
    if (result.noBinding) {
      lines.push({ tone: 'muted', text: t(`${targetMultiplierRefreshPrefix}.noBinding`) })
    } else {
      if (result.sites.some(site => site.status === 'success')) {
        lines.push({ tone: 'muted', text: t(`${targetMultiplierRefreshPrefix}.synced`) })
      }
      for (const site of result.sites) {
        const line = multiplierRefreshSiteLine(site)
        if (line) lines.push(line)
      }
    }
  } catch (error) {
    lines = [{ tone: 'error', text: multiplierRefreshErrorText(error) }]
  } finally {
    multiplierRefreshingTargets.value.delete(targetId)
  }
  if (!mainTableMounted.value || workspaceRevision !== multiplierRefreshWorkspaceRevision) return
  if (viewRevision === multiplierRefreshViewRevision) multiplierRefreshResults.value.set(targetId, lines)
  void refreshAdminGroupsAutomatically()
  void loadBoundSiteRateStatus()
}

const remoteConfirmPrefix = 'admin.connectionHealth.remoteActionConfirm'
const remoteStatusLabel = (value: RemoteAccountStatus): string => t(`${remoteConfirmPrefix}.status.${value}`)
const canConfirmRemoteAction = (preview: RemoteActionCurrent): preview is ConfirmableRemoteAction => preview?.canConfirm === true
  && typeof preview.dispatchId === 'string' && preview.dispatchId.length > 0
  && (preview.pendingValue === 'active' || preview.pendingValue === 'inactive')
  && (preview.currentValue === 'active' || preview.currentValue === 'inactive')
  && (preview.willMarkAs === 'applied' || preview.willMarkAs === 'rejected')
const remoteActionBlockedText = (source?: Pick<RemoteActionCurrent, 'blockedReason' | 'currentValue' | 'detail'>): string => {
  const key = `${remoteConfirmPrefix}.blocked.${source?.blockedReason ?? ''}`
  if (!te(key)) return ''
  return t(key, {
    value: safeScopedErrorText(source?.currentValue) || t(`${remoteConfirmPrefix}.emptyStatus`),
    reason: safeScopedErrorText(source?.detail) || t(`${remoteConfirmPrefix}.mainSiteReasonUnknown`),
  })
}
const remoteActionNotChangedText = (error: RemoteActionCurrentError): string => {
  if (error.status !== 500 || (error.blockedReason !== 'read_failed' && error.blockedReason !== 'prepare_failed')) return ''
  return safeScopedErrorText(error.detail) || t(`${remoteConfirmPrefix}.notChanged.${error.blockedReason}`)
}
const remoteActionIsCurrent = (dialog: RemoteActionDialog): boolean =>
  remoteActionDialog.value === dialog && dialog.workspaceId === preferenceScope.value && currentAccount.value?.platform === 'sub2api'
const remoteActionCanOpen = (diagnostic: {action: string; reason: string}): boolean =>
  currentAccount.value?.platform === 'sub2api' && diagnostic.action === 'status' && diagnostic.reason === 'uncertain'
const openRemoteAction = async (diagnostic: NonNullable<PrioritySyncStatus['actionDiagnostics']>[number]) => {
  if (!remoteActionCanOpen(diagnostic) || !diagnostic.accountId || remoteActionDialog.value) return
  remoteActionNotice.value = ''
  const dialog: RemoteActionDialog = {
    workspaceId: preferenceScope.value, accountId: diagnostic.accountId,
    accountLabel: actionDiagnosticAccountLabel(diagnostic), phase: 'reading',
  }
  remoteActionDialog.value = dialog
  try {
    const preview = await getRemoteActionCurrent(dialog.accountId)
    if (!remoteActionIsCurrent(dialog)) return
    remoteActionDialog.value = canConfirmRemoteAction(preview)
      ? { ...dialog, phase: 'ready', preview }
      : { ...dialog, phase: 'blocked', message: remoteActionBlockedText(preview) || t(`${remoteConfirmPrefix}.previewFailed`) }
  } catch (error) {
    if (!remoteActionIsCurrent(dialog)) return
    const reason = error instanceof RemoteActionCurrentError
      ? remoteActionNotChangedText(error) || remoteActionBlockedText(error)
      : error instanceof Error && error.message === 'admin.connectionHealth.errors.network'
        ? t(`${remoteConfirmPrefix}.previewNetworkFailed`)
        : ''
    remoteActionDialog.value = { ...dialog, phase: 'blocked', message: reason || t(`${remoteConfirmPrefix}.previewFailed`) }
  }
}
const closeRemoteAction = () => {
  if (remoteActionDialog.value?.phase !== 'submitting') remoteActionDialog.value = null
}
const confirmRemoteAction = async () => {
  const current = remoteActionDialog.value
  if (!current || !remoteActionIsCurrent(current) || current.phase !== 'ready' || !current.preview) return
  const preview = current.preview
  const dialog: RemoteActionDialog = { ...current, phase: 'submitting' }
  remoteActionDialog.value = dialog
  try {
    await confirmRemoteActionCurrent(dialog.accountId, preview.dispatchId, preview.currentValue)
  } catch (error) {
    if (!remoteActionIsCurrent(dialog)) return
    let message = t(`${remoteConfirmPrefix}.resultUnknown`)
    if (error instanceof RemoteActionCurrentError) {
      message = remoteActionNotChangedText(error) || message
      if (error.status === 409 || error.status === 400) {
        const reason = remoteActionBlockedText(error)
        if (error.blockedReason === 'changed') message = t(`${remoteConfirmPrefix}.changed`)
        else if (reason) message = t(`${remoteConfirmPrefix}.noChanges`, { reason: reason.replace(/。$/, '') })
      }
    }
    remoteActionDialog.value = { ...dialog, phase: 'blocked', message }
    return
  }
  if (!remoteActionIsCurrent(dialog)) return
  remoteActionDialog.value = null
  remoteActionNotice.value = t(`${remoteConfirmPrefix}.success`)
  await Promise.all([
    reloadGroupsAfterMutation(),
    runAuxiliaryRequest('priority', loadPrioritySyncStatus),
  ])
}

// 分组启用/管理抽屉。
const setupDrawerOpen = ref(false)
const setupGroup = ref<AdminGroupHealth | null>(null)
const setupGroupsSnapshot = ref<AdminGroupHealth[]>([])
const policyAssignmentDialogOpen = ref(false)
const policyAssignmentTarget = ref<AdminGroupAccount | null>(null)

const openSetup = (group: AdminGroupHealth) => {
	setupGroupsSnapshot.value = adminGroups.value
	setupGroup.value = setupGroupsSnapshot.value.find(candidate => candidate.id === group.id) ?? group
  setupDrawerOpen.value = true
}

const onSetupSaved = async (configuration?: AdminGroupPolicyConfiguration) => {
  setupDrawerOpen.value = false
  applySavedGroupConfiguration(configuration)
  if (configuration?.prioritySyncStatus === 'pending' && currentAccount.value?.id) {
    prioritySyncStatus.value = { workspaceId: currentAccount.value.id, status: 'pending', failedCount: 0 }
  }
  await Promise.all([
    reloadGroupsAfterMutation(),
    runAuxiliaryRequest('policies', () => loadPolicies({ recordError: false })),
    runAuxiliaryRequest('priority', loadPrioritySyncStatus),
  ])
}

const onAssignPolicy = (account: AdminGroupAccount) => {
  policyAssignmentTarget.value = account
  policyAssignmentDialogOpen.value = true
}

const onTargetPolicySaved = async () => {
  policyAssignmentDialogOpen.value = false
  await Promise.all([loadAdminGroups({ silent: true }), runAuxiliaryRequest('priority', loadPrioritySyncStatus)])
}

// 手动探活弹窗同时承载正式探活和隔离的一次性测试。
const probeDialogOpen = ref(false)
const probeDialogTarget = ref<ManualProbeTargetSummary | null>(null)
const initialQuestionAnswerBatchId = ref<string | null>(null)
const initialQuestionAnswerExpandFailed = ref(false)

const onAccountTierSaved = (result: AccountTierResult) => {
  const workspaceId = currentAccount.value?.id
  if (!workspaceId || !result.targetId.startsWith(`sub2api:${workspaceId}:`)) return
  applyAccountTier(result)
  if (probeDialogTarget.value?.targetId === result.targetId) {
    probeDialogTarget.value = { ...probeDialogTarget.value, accountTier: result.accountTier }
  }
}

watch(() => {
  const targetId = probeDialogTarget.value?.targetId
  return adminGroups.value.flatMap(group => group.accounts).find(account => account.targetId === targetId)?.accountTier
}, accountTier => {
  if (probeDialogTarget.value && accountTier !== undefined) {
    probeDialogTarget.value = { ...probeDialogTarget.value, accountTier }
  }
})

const openQuestionAnswerTarget = (account: AdminGroupAccount, group: AdminGroupHealth, batchId: string | null = null, expandFailed = false) => {
  if (!batchId) historyAccountLabel.value = null
  if (!canOpenManualProbeHistory(account)) return
  initialQuestionAnswerBatchId.value = batchId
  initialQuestionAnswerExpandFailed.value = expandFailed
  const formalModelMap = new Map<string, { id: string; name: string; providerFamily?: string }>()
  if (account.hasEnabledProbePolicy) {
    for (const model of [...(account.modelHealth ?? []), ...(account.unprobedModels ?? [])]) {
      formalModelMap.set(model.modelName, {
        id: model.modelName,
        name: model.modelName,
        providerFamily: model.providerFamily,
      })
    }
  }
  const targetWorkspace = account.targetId.startsWith('sub2api:') ? account.targetId.split(':')[1] : undefined
  const probeEntryBlock = hiddenTargetIds.value.has(account.targetId)
    ? 'hidden'
    : targetWorkspace !== undefined && (
      !hiddenListEnabled.value || targetWorkspace !== preferenceScope.value
      || hiddenAccounts.status.value !== 'loaded' || Boolean(hiddenAccounts.readError.value)
    ) ? 'unconfirmed' : undefined
  probeDialogTarget.value = {
    targetId: account.targetId,
    probeEntryBlock,
    accountTier: account.accountTier,
    accountName: accountNameText(account.name, accountLabelsByTarget.value[account.targetId]?.name),
    platform: group.platform,
    type: account.type,
    status: account.status,
    groupName: group.name,
    formalModels: probeEntryBlock ? [] : Array.from(formalModelMap.values()),
    testConfiguration: account.testConfiguration,
  }
  probeDialogOpen.value = true
}

const onProbeAccount = (account: AdminGroupAccount) => {
  if (selectedGroup.value) openQuestionAnswerTarget(account, selectedGroup.value)
}
const onQuestionAnswerView = (value: { targetId: string; batchId?: string; expandFailed?: boolean }) => {
  if (!historyAccountLabel.value || historyAccountLabel.value.targetId !== value.targetId || historyAccountLabel.value.batchId !== value.batchId) historyAccountLabel.value = null
  const projections = adminGroups.value.flatMap(group => group.accounts.filter(account => account.targetId === value.targetId).map(account => ({ account, group })))
  const projection = projections.find(item => item.group.id === selectedGroup.value?.id) ?? projections[0]
  if (projection && canOpenManualProbeHistory(projection.account)) {
    scheduleReadOnlyBatch.value = null
    openQuestionAnswerTarget(projection.account, projection.group, value.batchId ?? null, value.expandFailed === true)
  }
  else if (value.batchId) scheduleReadOnlyBatch.value = { targetId: value.targetId, batchId: value.batchId, accountName: accountNameText(historyAccountLabel.value?.name, projection?.account.name, accountLabelsByTarget.value[value.targetId]?.name), accountNameNote: historyAccountLabel.value?.note ?? '当时未记录账号名称，以下名称来自当前资料' }
}
const onScheduleQuestionAnswerView = (value: { targetId: string; batchId: string; accountName: string; accountNameNote?: string; platform: string; groupName: string; expandFailed?: boolean }) => {
  historyAccountLabel.value = { targetId: value.targetId, batchId: value.batchId, name: accountNameText(value.accountName), note: value.accountNameNote ?? '当时未记录账号名称，以下名称来自当前资料' }
  const exists = adminGroups.value.some(group => group.accounts.some(account => account.targetId === value.targetId))
  if (exists) onQuestionAnswerView(value)
  else scheduleReadOnlyBatch.value = { targetId: value.targetId, batchId: value.batchId, accountName: value.accountName, accountNameNote: historyAccountLabel.value.note }
}

const formalProbeModels = (account: AdminGroupAccount): string[] => {
  if (!account.hasEnabledProbePolicy) return []
  return Array.from(new Set(
    [...(account.modelHealth ?? []), ...(account.unprobedModels ?? [])]
      .map(model => model.modelName)
      .filter(Boolean),
  ))
}

const defaultQuickProbeModel = (account: AdminGroupAccount): string => {
  const models = formalProbeModels(account)
  return models.includes('gpt-5.6-sol') ? 'gpt-5.6-sol' : (models[0] ?? '')
}

const clearQuickProbeError = (targetId: string) => {
  if (!quickProbeErrors.value[targetId]) return
  const next = { ...quickProbeErrors.value }
  delete next[targetId]
  quickProbeErrors.value = next
}

const setQuickProbeError = (targetId: string, message: string) => {
  clearQuickProbeSuccess(targetId)
  quickProbeErrors.value = { ...quickProbeErrors.value, [targetId]: message }
}

const safeQuickProbeErrorMessage = (rawKey: string): string => {
  const key = rawKey.trim() === hiddenAccountsReadKey
    ? 'admin.connectionHealth.errors.hiddenHealthProbeRead'
    : connectionHealthMessageKey(rawKey.trim(), te)
  return te(key) ? t(key) : t('admin.connectionHealth.groupDetail.quickProbe.requestFailed')
}

const mergeQuickProbeResults = (targetId: string, results: ModelHealth[]) => {
  adminGroups.value = adminGroups.value.map(group => ({
    ...group,
    accounts: group.accounts.map((account) => {
      if (account.targetId !== targetId) return account
      const modelHealth = [...(account.modelHealth ?? [])]
      let unprobedModels = [...(account.unprobedModels ?? [])]
      for (const result of results) {
        if (result.probeDisposition === 'stale') continue
        const existingIndex = modelHealth.findIndex(model => model.modelName === result.modelName)
        const projected = existingIndex >= 0
          ? modelHealth[existingIndex]
          : unprobedModels.find(model => model.modelName === result.modelName)
        const merged = {
          ...(projected ?? {}),
          ...result,
          ...(projected?.modelControlClosed !== undefined ? { modelControlClosed: projected.modelControlClosed } : {}),
          providerFamily: result.providerFamily.trim() || projected?.providerFamily || '',
        } as ModelHealth
        if (existingIndex >= 0) modelHealth[existingIndex] = merged
        else modelHealth.push(merged)
        unprobedModels = unprobedModels.filter(model => model.modelName !== result.modelName)
      }
      return { ...account, modelHealth, unprobedModels }
    }),
  }))
}

const applyQuickProbeResultError = (targetId: string, results: ModelHealth[]): boolean => {
  const requestMetadata = (result: ModelHealth): string => {
    if (!result.requestProtocol) return ''
    const phase = result.requestPhase === 'waiting_headers' || result.requestPhase === 'reading_body'
      ? ` · ${t('admin.connectionHealth.testConfiguration.requestPhases.' + result.requestPhase)}` : ''
    return ` · ${testProtocolName(result.requestProtocol)}${result.requestTimeoutSeconds ? ` / ${result.requestTimeoutSeconds}s` : ''}${result.requestLatencyMs != null ? ` · ${result.requestLatencyMs}ms` : ''}${phase}`
  }
  const stale = results.find(result => result.probeDisposition === 'stale')
  if (stale) {
    setQuickProbeError(targetId, t('admin.connectionHealth.testConfiguration.stale') + ' · ' + t('admin.connectionHealth.testConfiguration.changed') + requestMetadata(stale))
    return true
  }
  const failure = results.find(result => !['ok', 'slow_response'].includes(result.probeResult ?? ''))
  if (!failure) {
    clearQuickProbeError(targetId)
    return false
  }
  const detail = failure.requestErrorDetail ?? (failure.probeDisposition === 'invalid' ? (failure.lastAttempt?.errorDetail ?? '') : (failure.lastErrorDetail ?? ''))
  setQuickProbeError(
    targetId,
    (detail.trim() ? detail : safeQuickProbeErrorMessage(failure.requestErrorKey || failure.lastErrorKey || 'admin.connectionHealth.errors.unknown')) + requestMetadata(failure),
  )
  return true
}

const onQuickProbeAccount = async (account: AdminGroupAccount) => {
  if (quickProbeSessions.has(account.targetId)) return
  const model = defaultQuickProbeModel(account)
  if (!account.probeAvailable || !account.hasEnabledProbePolicy || !model || account.testConfiguration?.status === 'conflict' || account.testConfiguration?.status === 'unavailable') return

  const controller = new AbortController()
  const identity: QuickProbeSessionIdentity = {
    targetId: account.targetId,
    workspaceId: preferenceScope.value,
    workspaceLifecycle: quickProbeWorkspaceLifecycle,
    controller,
  }
  quickProbeSessions.set(account.targetId, identity)
  quickProbePhases.value = { ...quickProbePhases.value, [account.targetId]: 'starting' }
  clearQuickProbeError(account.targetId)
  clearQuickProbeSuccess(account.targetId)

  try {
    const results = await probeTargetWithProgress(
      account.targetId,
      [model],
      (phase) => {
        if (activeQuickProbeIsCurrent(identity)) {
          quickProbePhases.value = { ...quickProbePhases.value, [account.targetId]: phase }
        }
      },
      controller.signal,
    )
    if (!activeQuickProbeIsCurrent(identity)) return
    if (results.length === 0) {
      setQuickProbeError(account.targetId, t('admin.connectionHealth.groupDetail.quickProbe.emptyResult'))
      await reloadQuickProbeAuthoritatively(identity)
      return
    }
    invalidateAdminGroupsReads()
    mergeQuickProbeResults(account.targetId, results)
    const failed = applyQuickProbeResultError(account.targetId, results)
    if (!failed) {
      const completed = results.find(result => (
        result.modelName === model
        && ['ok', 'slow_response'].includes(result.probeResult ?? '')
        && result.lastLatencyMs != null
        && Number.isFinite(result.lastLatencyMs)
      ))
      if (completed?.lastLatencyMs != null) {
        setQuickProbeSuccess(account.targetId, { modelName: completed.modelName, latencyMs: completed.requestLatencyMs ?? completed.lastLatencyMs, protocol: completed.requestProtocol, timeoutSeconds: completed.requestTimeoutSeconds })
      }
    }
    await reloadQuickProbeAuthoritatively(identity)
  } catch (err) {
    if (!activeQuickProbeIsCurrent(identity)) return
    if (err instanceof Error && err.name === 'AbortError') return
    const key = err instanceof Error ? err.message : 'admin.connectionHealth.errors.request'
    setQuickProbeError(account.targetId, safeQuickProbeErrorMessage(key))
  } finally {
    if (!activeQuickProbeIsCurrent(identity)) return
    quickProbeSessions.delete(account.targetId)
    const nextPhases = { ...quickProbePhases.value }
    delete nextPhases[account.targetId]
    quickProbePhases.value = nextPhases
  }
}

const onFormalProbeCompleted = async () => {
  await loadMainListIfIdle(() => loadAdminGroups({ silent: true }))
}

const onQuestionAnswerStarted = (targetId: string) => {
  onQuestionAnswerStatsDirty(targetId)
  updatePreferences(current => markQuestionAnswerUnread(current, targetId))
}

const onQuestionAnswerViewed = (targetId: string) => {
  updatePreferences(current => clearQuestionAnswerUnread(current, targetId))
}

const onQuestionAnswerPreferencesChanged = (selection: QuestionAnswerSelectionPreferences) => {
  updatePreferences(current => ({
    ...current,
    questionAnswer: {
      ...current.questionAnswer,
      modelIds: selection.modelIds,
      questionIds: selection.questionIds,
      reasoningEffort: selection.reasoningEffort,
      repeatCount: selection.repeatCount,
    },
  }))
}

const onQuestionAnswerPreferencesReplaced = (value: QuestionAnswerPreferences) => {
  updatePreferences(current => ({ ...current, questionAnswer: value }))
}

// 策略探活事件。
const openAllEvents = async () => {
  const requestSequence = ++eventsOpenRequestSequence
  const previousConnectionId = selectedConnectionId.value
  selectedConnectionId.value = ''
  const eventsLoaded = await runAuxiliaryRequest('events', () => loadEvents(undefined, { recordError: false }))
  if (requestSequence !== eventsOpenRequestSequence) return
  if (eventsLoaded) eventsDialogOpen.value = true
  else selectedConnectionId.value = previousConnectionId
}

const onViewEventsAccount = async (account: AdminGroupAccount) => {
  const requestSequence = ++eventsOpenRequestSequence
  const previousConnectionId = selectedConnectionId.value
  selectedConnectionId.value = account.targetId
  const eventsLoaded = await runAuxiliaryRequest('events', () => loadEvents(account.targetId, { recordError: false }))
  if (requestSequence !== eventsOpenRequestSequence) return
  if (eventsLoaded) eventsDialogOpen.value = true
  else selectedConnectionId.value = previousConnectionId
}

const onSetTargetSchedulable = async (account: AdminGroupAccount) => {
  if (!account.targetId || !account.targetId.toLowerCase().startsWith('sub2api:') || account.schedulable == null) return
  const action = account.schedulable ? '关闭主站调度' : '恢复主站调度'
  if (!confirm(`确认对${accountReminderLabel(accountLabelForTarget(accountLabelsByTarget.value, account.targetId, account.name))}执行「${action}」？确认后会修改主站，取消不会执行。`)) return
  const updated = await updateTargetSchedulable(account.targetId, !account.schedulable)
  if (updated) await loadMainListIfIdle(() => loadAll({ silent: true }))
}

const showAllEvents = async () => {
  const requestSequence = ++eventsOpenRequestSequence
  const eventsLoaded = await runAuxiliaryRequest('events', () => loadEvents(undefined, { recordError: false }))
  if (requestSequence !== eventsOpenRequestSequence) return
  if (eventsLoaded) selectedConnectionId.value = ''
}

// 高级策略列表/编辑继续保留，但退出首次主流程。
const policyListDialogOpen = ref(false)
const policyDrawerOpen = ref(false)
const editingPolicy = ref<ConnectionHealthPolicy | null>(null)
const deletingPolicyId = ref('')
const deletePolicyError = ref('')
const ownGroupOptions = computed<OwnGroupOption[]>(() => groups.value.map((group) => ({ id: group.ownGroupId, name: group.ownGroupName || group.ownGroupId })))

const openCreatePolicy = () => {
  editingPolicy.value = null
  policyDrawerOpen.value = true
}

const openEditPolicy = (policy: ConnectionHealthPolicy) => {
  editingPolicy.value = policy
  policyDrawerOpen.value = true
}

const onHealthRulesChanged = async () => {
  await loadPolicies()
  await loadMainListIfIdle(() => loadAll({ silent: true }))
  if (editingPolicy.value) editingPolicy.value = policies.value.find(policy => policy.id === editingPolicy.value?.id) ?? null
}

const handleSavePolicy = async (input: PolicyInput) => {
  if (await savePolicy(input)) {
    policyDrawerOpen.value = false
    await loadMainListIfIdle(() => loadAll({ silent: true }))
  }
}

const togglePolicyEnabled = async (policy: ConnectionHealthPolicy) => {
  await savePolicy({
    id: policy.id,
    name: policy.name,
    enabled: !policy.enabled,
    ownGroupId: policy.ownGroupId,
    ownGroupName: policy.ownGroupName,
    probeIntervalSeconds: policy.probeIntervalSeconds,
    ...(policy.rulePresetId ? { rulePresetId: policy.rulePresetId } : {}),
    dailyProbeBudget: policy.dailyProbeBudget,
    continueProbeWhenUnschedulable: policy.continueProbeWhenUnschedulable,
    unschedulableProbeIntervalMinutes: policy.unschedulableProbeIntervalMinutes,
    autoDegradeEnabled: policy.autoDegradeEnabled,
    autoRemoteActionEnabled: policy.autoRemoteActionEnabled,
    priorityMode: policy.priorityMode ?? 'none',
    strategyMode: resolveConnectionHealthStrategyMode(policy),
    modelTargets: policy.modelTargets.map((model) => ({
      id: model.id,
      modelName: model.modelName,
      providerFamily: model.providerFamily,
      enabled: model.enabled,
      probePrompt: model.probePrompt,
      maxProbeTokens: model.maxProbeTokens,
    })),
  })
  await loadMainListIfIdle(() => loadAll({ silent: true }))
}

const handleDeletePolicy = async (policy: ConnectionHealthPolicy) => {
  if (deletingPolicyId.value) return
  deletingPolicyId.value = policy.id
  deletePolicyError.value = ''
  try {
    if (await removePolicy(policy.id)) {
      await loadMainListIfIdle(() => loadAll({ silent: true }))
    } else {
      deletePolicyError.value = readableMessage(errorKey.value)
    }
  } finally {
    deletingPolicyId.value = ''
  }
}
const modelAudit = useChanshuiLauncher()
watch(() => currentAccount.value?.id ?? '', id => { void modelAudit.load(id) }, { immediate: true })
const openModelAuditAccount = (account: AdminGroupAccount) => modelAudit.open({ targetId: account.targetId, accountName: account.name, groupId: selectedGroup.value?.id, groupName: selectedGroup.value?.name })
</script>

<template>
  <div class="space-y-5" @click.capture="clearGroupHighlight">
    <header class="flex flex-col gap-4 lg:flex-row lg:items-start lg:justify-between">
      <div class="min-w-0">
        <h1 class="text-xl font-semibold text-foreground">{{ t('admin.connectionHealth.title') }}</h1>
        <p class="mt-1 max-w-3xl text-sm leading-6 text-muted-foreground">{{ t('admin.connectionHealth.simplifiedSubtitle') }}</p>
        <p v-if="currentAccount?.platform === 'sub2api'" class="mt-1 max-w-3xl text-xs leading-5 text-muted-foreground">{{ refreshGroupRegistrationHelp }}</p>
      </div>
      <div class="flex flex-wrap items-center gap-2">
        <Tooltip v-if="modelAudit.enabled.value && currentAccount?.platform === 'sub2api'" text="打开检测页，选择账号或查看以前的报告；不会修改主站。">
          <Button variant="secondary" data-testid="chanshui-main-entry" @click="modelAudit.open()"><FlaskConical class="h-4 w-4" />模型检测</Button>
        </Tooltip>
        <Button variant="secondary" size="sm" @click="policyListDialogOpen = true">
          <Settings2 class="h-4 w-4" />
          {{ t('admin.connectionHealth.topActions.policies') }}
        </Button>
        <Button variant="secondary" size="sm" @click="openAllEvents">
          <Activity class="h-4 w-4" />
          {{ t('admin.connectionHealth.topActions.events') }}
        </Button>
        <Button v-if="currentAccount?.platform === 'sub2api'" variant="secondary" size="sm" :disabled="inventoryBusy || !currentAccount?.createdAt" data-testid="health-check-main-accounts" @click="checkMainAccountInventory">核对主站账号</Button>
        <Button variant="secondary" size="sm" :disabled="refreshLoading" @click="refresh">
          <Loader2 v-if="manualRefreshLoading" class="h-4 w-4 animate-spin" />
          <RefreshCw v-else class="h-4 w-4" />
          {{ t('admin.connectionHealth.refresh') }}
        </Button>
        <span v-if="manualRefreshLoading" class="text-xs text-muted-foreground" aria-live="polite">
          {{ t('admin.connectionHealth.refreshStatus.running', { seconds: refreshWaitSeconds }) }}
        </span>
        <span v-else-if="!refreshLoading && lastRefreshMode === 'manual' && refreshSummaryState === 'success'" class="text-xs text-emerald-600 dark:text-emerald-400" aria-live="polite">
          {{ t('admin.connectionHealth.refreshStatus.success') }}<span v-if="terminalRefreshSummary?.newAPIGroupRegistration !== undefined">（站点和分组数据；上游分组登记结果另见下方）</span>
        </span>
        <span v-else-if="!refreshLoading && lastRefreshMode === 'manual' && refreshSummaryState" class="text-xs text-muted-foreground" aria-live="polite">
          {{ t(`admin.connectionHealth.refreshStatus.${refreshSummaryState}`) }}
        </span>
      </div>
    </header>
    <div v-if="currentAccount?.platform === 'sub2api'" class="text-xs text-muted-foreground space-y-1" aria-live="polite">
      <p>核对当前工作区的全部对接，不探活。{{ inventoryGroupRegistrationHelp }}对接状态和分组名单按最近读取结果显示；定时核对结果在重新打开后显示。</p>
      <p v-if="inventoryBusy">正在核对主站账号，请稍候。</p>
      <p v-if="inventorySummary">{{ inventorySummary }}</p>
      <p v-for="(line, index) in inventoryRegistrationLines" :key="index" class="break-words">{{ line }}</p>
      <p v-if="inventoryError" role="alert" class="text-warning break-words">{{ inventoryError }}</p>
    </div>

    <p
      v-if="refreshConflictText"
      class="text-sm text-amber-600 dark:text-amber-400"
      role="status"
      aria-live="polite"
    >
      {{ refreshConflictText }}
    </p>

    <p
      v-if="refreshConnectionState === 'reconnecting'"
      class="text-xs text-amber-600 dark:text-amber-400"
      aria-live="polite"
    >
      {{ t('admin.connectionHealth.refreshStatus.reconnecting') }}
    </p>

    <div
      v-if="manualRefreshLoading && refreshRunSnapshot"
      class="space-y-2 text-sm text-muted-foreground"
      aria-live="polite"
    >
      <p class="font-medium text-foreground">{{ refreshProgressLabel }}</p>
      <div v-if="refreshRunSnapshot.waiting?.length" class="flex flex-wrap gap-x-4 gap-y-1 text-xs">
        <span class="font-medium">{{ t('admin.connectionHealth.refreshStatus.waitingLabel') }}</span>
        <span v-for="waiting in refreshRunSnapshot.waiting" :key="`${waiting.siteId}:${waiting.phase}`">
          {{ refreshWaitingLabel(waiting.siteName || siteName(waiting.siteId), waiting.phase, waiting.elapsedSeconds) }}
        </span>
      </div>
      <div v-if="refreshRunSnapshot.issues?.length" class="space-y-1 text-xs text-destructive">
        <p class="font-medium">{{ t('admin.connectionHealth.refreshStatus.issuesLabel') }}</p>
        <p v-for="issue in refreshRunSnapshot.issues" :key="`${issue.siteId}:${issue.phase}:${issue.errorKey}`">
          {{ issue.siteName || siteName(issue.siteId || '') }}: {{ refreshIssueLabel(issue) }}
        </p>
      </div>
    </div>

    <div v-if="!refreshLoading && refreshRunSnapshot?.issues?.some(issue => issue.groupRatesWarning)" class="space-y-2 text-xs text-warning" role="status" aria-live="polite" data-group-rates-warning>
      <p v-for="issue in refreshRunSnapshot.issues.filter(issue => issue.groupRatesWarning)" :key="`${issue.siteId}:${issue.phase}`" class="break-words">{{ issue.siteName || siteName(issue.siteId || '') }}: {{ refreshIssueLabel(issue) }}</p>
    </div>

    <div v-if="boundSiteRateFailureText || boundSiteRateRows.length > 0" class="space-y-1 rounded-xl border border-warning/20 bg-warning/10 px-3 py-2 text-xs text-warning" role="status" data-bound-site-rate-status>
      <p v-if="boundSiteRateFailureText" class="break-words">{{ boundSiteRateFailureText }}</p>
      <template v-else>
        <p class="font-semibold">{{ t('admin.connectionHealth.boundSiteRateStatus.title') }}</p>
        <p class="break-words">{{ t('admin.connectionHealth.boundSiteRateStatus.description') }}</p>
        <p v-for="row in boundSiteRateRows" :key="row.id" class="break-words"><span class="font-semibold">{{ row.name }}</span>（{{ row.time }}）：{{ row.reason }}</p>
      </template>
    </div>

    <div v-if="!manualRefreshLoading" class="space-y-1 text-xs text-muted-foreground" aria-live="polite">
      <p v-for="(line, index) in groupRegistrationLines(terminalRefreshSummary?.newAPIGroupRegistration)" :key="index" class="break-words">{{ line }}</p>
      <div v-if="failedRefreshSites.length > 0" class="flex flex-wrap items-center gap-x-4 gap-y-1">
        <span class="font-medium text-destructive">{{ t('admin.connectionHealth.refreshStatus.failedSitesLabel') }}</span>
        <span v-for="site in failedRefreshSites" :key="`failed:${site.siteId}`">
          {{ siteName(site.siteId) }}: {{ refreshSiteStatusLabel(site) }}
        </span>
      </div>
      <div v-if="refreshSummaryErrorKey" class="flex flex-wrap items-center gap-x-4 gap-y-1">
        <span class="font-medium text-destructive">{{ t('admin.connectionHealth.refreshStatus.summaryFailureLabel') }}</span>
        <span>{{ refreshSummaryErrorLabel }}</span>
      </div>
    </div>

    <div v-if="auxiliaryFailures.length > 0" class="space-y-1 text-xs text-amber-600 dark:text-amber-400" aria-live="polite">
      <p v-for="failure in auxiliaryFailures" :key="failure.source">
        {{ auxiliaryFailureText(failure) }}
      </p>
    </div>

    <div v-if="disabledUpstreamAccounts.length" class="space-y-2 rounded-lg border border-amber-500/30 bg-amber-500/5 px-4 py-3 text-xs text-amber-800 dark:text-amber-300" role="status" data-testid="disabled-upstream-schedulable-notice">
      <p class="font-semibold">{{ t('admin.connectionHealth.disabledUpstream.title') }}</p>
      <ul class="space-y-1">
        <li v-for="account in disabledUpstreamAccounts" :key="account.targetId" class="break-words">
          {{ t('admin.connectionHealth.disabledUpstream.account', account) }}
        </li>
      </ul>
      <p class="break-words">
        <a v-if="mainSiteAccountListUrl" :href="mainSiteAccountListUrl" class="font-medium underline" target="_blank" rel="noopener noreferrer">
          {{ t('admin.connectionHealth.disabledUpstream.openMainAccounts') }}
        </a>
        {{ ' ' + t('admin.connectionHealth.disabledUpstream.next') }}
      </p>
    </div>

    <div v-if="siteIssues.length" class="space-y-2 rounded-lg border border-warning/20 bg-warning/10 px-4 py-3 text-xs text-warning" role="status" data-testid="upstream-site-issues">
      <p class="font-semibold">{{ t(`${siteIssuesPrefix}.title`) }}</p>
      <ul class="space-y-2">
        <li v-for="site in siteIssues" :key="site.id" class="break-words">
          {{ siteIssueText(site) }}
          <RouterLink class="ml-2 font-medium underline" to="/admin/upstream">{{ t(`${siteIssuesPrefix}.openSiteList`) }}</RouterLink>
          <a v-if="site.href" class="ml-2 font-medium underline" :href="site.href" target="_blank" rel="noopener noreferrer">
            {{ t(`${siteIssuesPrefix}.openSite`) }}
          </a>
        </li>
      </ul>
    </div>
    <p v-if="staleConnectionCount" class="text-xs text-warning">
      <RouterLink to="/admin/group-rates?cleanup=stale" class="underline">{{ t(`${siteIssuesPrefix}.staleConnections`, { count: staleConnectionCount }) }}</RouterLink>
    </p>

		<div v-if="prioritySyncStatus?.actionDiagnostics?.length" data-testid="remote-action-diagnostics" class="mb-4 space-y-2 rounded-lg border border-amber-500/30 bg-amber-500/5 px-4 py-3 text-xs text-amber-800 dark:text-amber-300" role="status">
        <p v-for="diagnostic in prioritySyncStatus.actionDiagnostics" :key="diagnostic.accountId" class="whitespace-pre-wrap break-words">
          {{ actionDiagnosticAccountLabel(diagnostic) }}：{{ actionDiagnosticReasonLabel(diagnostic.reason) }}
          <span v-if="actionDiagnosticNameMissing(diagnostic)" class="block">{{ missingAccountNameHelp }}</span>
          <button v-if="remoteActionCanOpen(diagnostic)" type="button" class="ml-2 font-medium underline" @click="openRemoteAction(diagnostic)">
            {{ t(`${remoteConfirmPrefix}.open`) }}
          </button>
        </p>
      </div>
    <p v-if="remoteActionNotice" class="rounded-lg bg-emerald-500/10 px-4 py-3 text-sm text-emerald-700 dark:text-emerald-300" role="status">{{ remoteActionNotice }}</p>
      <div
			v-if="prioritySyncStatus?.status === 'failed' || prioritySyncStatus?.status === 'partial'"
			class="flex items-start gap-3 rounded-lg border px-4 py-3 text-sm"
			:class="prioritySyncStatus.status === 'partial'
				? 'border-amber-500/25 bg-amber-500/[0.07] text-amber-700 dark:text-amber-400'
				: 'border-destructive/20 bg-destructive/10 text-destructive'"
			:role="prioritySyncStatus.status === 'failed' ? 'alert' : 'status'"
			:aria-live="prioritySyncStatus.status === 'failed' ? 'assertive' : 'polite'"
		>
			<AlertTriangle class="mt-0.5 h-4 w-4 shrink-0" />
			<div class="min-w-0">
				<p>{{ priorityFailureText }}</p>
				<ul v-if="priorityFailedTargets.length > 0" class="mt-2 space-y-1 text-xs">
					<li v-for="target in priorityFailedTargets" :key="target.accountId" class="break-words">
						{{ t('admin.connectionHealth.prioritySync.failedTarget', {
							account: actionDiagnosticAccountLabel(target),
							reason: priorityFailedTargetReasonLabel(target.reason),
						}) }}
            <span v-if="target.reason === 'waiting_timeout' && pendingDiagnosticAccountIds.has(target.accountId)">{{ t(`${remoteConfirmPrefix}.priorityReference`) }}</span>
            <span v-if="actionDiagnosticNameMissing(target)" class="block">{{ missingAccountNameHelp }}</span>
					</li>
					<li v-if="priorityFailedTargetsMore > 0" class="break-words">
						{{ t('admin.connectionHealth.prioritySync.failedTargetsMore', { count: priorityFailedTargetsMore }) }}
					</li>
				</ul>
				<ul v-if="prioritySyncBlockers.length > 0" class="mt-2 space-y-1 text-xs">
					<li v-for="blocker in prioritySyncBlockers" :key="blocker.targetId" class="break-words">
						{{ t('admin.connectionHealth.prioritySync.blockedTarget', {
							account: blocker.accountName,
							site: priorityBlockerSiteLabel(blocker.siteId),
							reason: priorityBlockReasonLabel(blocker),
						}) }}
            <span v-if="isSiteLevelPriorityFailure(blocker.reason) && siteIssueIds.has(blocker.siteId)">{{ t(`${siteIssuesPrefix}.priority.siteReference`) }}</span>
            <a
              v-if="priorityGroupReasons.has(blocker.reason) && priorityBlockerWebsite(blocker)"
              class="ml-2 font-medium underline" :href="priorityBlockerWebsite(blocker)" target="_blank" rel="noopener noreferrer"
            >
              {{ t(`${siteIssuesPrefix}.openSite`) }}
            </a>
            <RouterLink v-if="priorityBindingReasons.has(blocker.reason)" class="ml-2 font-medium underline" :to="groupRatesLink(blocker.siteId)">
              {{ t(`${siteIssuesPrefix}.openGroupRates`) }}
            </RouterLink>
					</li>
				</ul>
				<p v-if="priorityBlockerDetailsChanged" class="mt-2 text-xs opacity-80">
					{{ t('admin.connectionHealth.prioritySync.detailsChanged') }}
				</p>
			</div>
		</div>
		<div
			v-else-if="prioritySyncStatus?.status === 'pending' || prioritySyncStatus?.status === 'running'"
			class="flex items-center gap-2 rounded-lg border border-border/60 bg-muted/40 px-4 py-3 text-sm text-muted-foreground"
			aria-live="polite"
		>
			<Loader2 class="h-4 w-4 shrink-0 animate-spin" />
			{{ t('admin.connectionHealth.prioritySync.pending', { workspace: priorityWorkspaceLabel }) }}
		</div>

    <!-- 汇总与主列表使用同一 admin target 数据源。 -->
    <section class="overflow-hidden rounded-lg border border-border/60 bg-card" :aria-label="t('admin.connectionHealth.summaryLabel')">
      <dl class="grid grid-cols-2 sm:grid-cols-3 xl:grid-cols-6">
        <div class="border-b border-r border-border/50 px-4 py-3 xl:border-b-0">
          <dt class="text-xs font-medium text-muted-foreground">{{ t('admin.connectionHealth.summary.total') }}</dt>
          <dd class="mt-1 text-xl font-semibold tabular-nums text-foreground">{{ overview?.totalConnections ?? 0 }}</dd>
        </div>
        <div class="border-b border-border/50 px-4 py-3 sm:border-r xl:border-b-0">
          <dt class="flex items-center gap-1 text-xs font-medium text-emerald-600 dark:text-emerald-400"><CheckCircle2 class="h-3.5 w-3.5" />{{ t('admin.connectionHealth.stateLabels.healthy') }}</dt>
          <dd class="mt-1 text-xl font-semibold tabular-nums text-foreground">{{ overview?.healthy ?? 0 }}</dd>
        </div>
        <div class="border-b border-r border-border/50 px-4 py-3 xl:border-b-0">
          <dt class="flex items-center gap-1 text-xs font-medium text-amber-600 dark:text-amber-400"><AlertTriangle class="h-3.5 w-3.5" />{{ t('admin.connectionHealth.stateLabels.degraded') }}</dt>
          <dd class="mt-1 text-xl font-semibold tabular-nums text-foreground">{{ overview?.degraded ?? 0 }}</dd>
        </div>
        <div class="border-b border-border/50 px-4 py-3 sm:border-r xl:border-b-0">
          <dt class="flex items-center gap-1 text-xs font-medium text-destructive"><Gauge class="h-3.5 w-3.5" />{{ t('admin.connectionHealth.stateLabels.suspended') }}</dt>
          <dd class="mt-1 text-xl font-semibold tabular-nums text-foreground">{{ overview?.suspended ?? 0 }}</dd>
        </div>
        <div class="border-r border-border/50 px-4 py-3">
          <dt class="flex items-center gap-1 text-xs font-medium text-primary"><ShieldCheck class="h-3.5 w-3.5" />{{ t('admin.connectionHealth.summary.monitoredGroups') }}</dt>
          <dd class="mt-1 text-xl font-semibold tabular-nums text-foreground">{{ monitoredGroupCount }}</dd>
        </div>
        <div class="px-4 py-3">
          <dt class="flex items-center gap-1 text-xs font-medium" :class="conflictCount > 0 ? 'text-amber-600 dark:text-amber-400' : 'text-muted-foreground'"><ArrowDownUp class="h-3.5 w-3.5" />{{ t('admin.connectionHealth.summary.priorityConflicts') }}</dt>
          <dd class="mt-1 text-xl font-semibold tabular-nums text-foreground">{{ conflictCount }}</dd>
        </div>
      </dl>
    </section>

    <p v-if="errorKey" class="rounded-lg bg-destructive/10 px-4 py-3 text-sm text-destructive">{{ errorKey === hiddenAccountsReadKey ? healthStatisticsReadFailure() : readableMessage(errorKey) }}</p>
    <p v-if="focusNotice" role="status" data-group-focus-notice class="rounded-lg bg-warning/10 px-4 py-3 text-sm text-warning">{{ focusNotice }}</p>
    <p v-if="displayedHiddenNotice" role="status" data-testid="hidden-accounts-notice" class="break-words rounded-lg bg-surface px-4 py-3 text-sm text-foreground">{{ displayedHiddenNotice }}</p>
    <p v-if="hiddenListEnabled && hiddenAccounts.status.value === 'failed'" role="status" data-testid="hidden-accounts-never-loaded" class="break-words rounded-lg bg-warning/10 px-4 py-3 text-sm text-warning">屏蔽清单还没读到：{{ hiddenAccounts.readError.value }}。已屏蔽的账号可能暂时显示出来。请点「重新读取」，仍失败请检查后端服务和数据库连接。 <button type="button" class="underline" @click="reloadHiddenAccounts">重新读取</button></p>

    <section class="overflow-hidden rounded-lg border border-border/60 bg-card text-card-foreground shadow-sm">
      <div v-if="isLoading && adminGroups.length === 0" class="grid min-h-[34rem] lg:grid-cols-[19rem_minmax(0,1fr)]">
        <div class="space-y-3 border-r border-border/50 p-4">
          <div class="h-10 animate-pulse rounded-lg bg-surface" />
          <div v-for="index in 6" :key="index" class="h-16 animate-pulse rounded-lg bg-surface/70" />
        </div>
        <div class="space-y-5 p-6">
          <div class="h-8 w-48 animate-pulse rounded bg-surface" />
          <div class="h-20 animate-pulse rounded-lg bg-surface/70" />
          <div class="h-72 animate-pulse rounded-lg bg-surface/70" />
        </div>
      </div>

      <div v-else class="grid min-h-[34rem] lg:grid-cols-[19rem_minmax(0,1fr)]">
        <aside class="flex min-h-0 flex-col border-b border-border/50 lg:border-b-0 lg:border-r">
          <div class="grid grid-cols-2">
          <QuestionAnswerBatchDrawer :account-labels="accountLabelsByTarget"
            :groups="orderedGroups"
            :hidden-target-ids="hiddenTargetIds"
            :preference-scope="preferenceScope"
            :preferences="preferences.questionAnswer"
            @preferences-changed="onQuestionAnswerPreferencesReplaced"
            @question-answer-started="onQuestionAnswerStarted"
            @question-answer-view="onQuestionAnswerView"
          />
          <QuestionAnswerScheduleDrawer :account-labels="accountLabelsByTarget" :groups="orderedGroups" :hidden-target-ids="hiddenTargetIds" :workspace="preferenceScope" :platform="currentAccount?.platform ?? ''" :preferences="preferences.questionAnswer" :stats-revision="scheduleStatsRevision" @question-answer-view="onScheduleQuestionAnswerView" @settled="onScheduleSettled" />
          <QuestionAnswerModelControlDrawer :account-labels="accountLabelsByTarget" :groups="orderedGroups" :hidden-group-ids="preferences.hiddenGroupIds" :hidden-target-ids="hiddenTargetIds" :hidden-list-pending="hiddenListEnabled && hiddenAccounts.status.value !== 'loaded'" :workspace="preferenceScope" :platform="currentAccount?.platform ?? ''" :refresh-key="scheduleStatsRevision" @question-answer-view="onQuestionAnswerView" @batch-view="onScheduleQuestionAnswerView" @settled="recentSummaries.refreshTargets($event)" />
          </div>
          <div class="space-y-3 border-b border-border/50 p-4">
            <div class="relative">
              <Search class="pointer-events-none absolute left-3 top-1/2 h-4 w-4 -translate-y-1/2 text-muted-foreground" />
              <input
                v-model="searchText"
                type="search"
                :placeholder="t('admin.connectionHealth.filters.searchGroup')"
                class="h-10 w-full rounded-lg border border-border/60 bg-background pl-9 pr-3 text-sm text-foreground outline-none placeholder:text-muted-foreground focus-visible:border-primary focus-visible:ring-2 focus-visible:ring-primary/20"
              >
            </div>
            <select v-model="selectedType" class="h-9 w-full rounded-lg border border-border/60 bg-background px-3 text-sm text-foreground">
              <option value="">{{ t('admin.connectionHealth.filters.allTypes') }}</option>
              <option v-for="type in groupTypes" :key="type" :value="type">{{ groupTypeLabel(type) }}</option>
            </select>
            <button
              type="button"
              class="inline-flex h-9 w-full items-center justify-center gap-2 rounded-lg border border-border/60 bg-background px-3 text-sm text-foreground transition-colors hover:bg-surface focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary"
              :aria-expanded="groupManagerOpen"
              @click="groupManagerOpen = !groupManagerOpen"
            >
              <Settings2 class="h-4 w-4" />
              {{ t('admin.connectionHealth.groupDisplay.manage') }}
            </button>
            <div v-if="groupManagerOpen" class="space-y-2 rounded-lg border border-border/60 bg-background p-2">
              <div class="flex items-center justify-between gap-2 px-1 text-xs text-muted-foreground">
                <span>{{ t('admin.connectionHealth.groupDisplay.title') }}</span>
                <span>{{ orderedGroups.length }}</span>
              </div>
              <div v-if="orderedGroups.length === 0" class="px-1 py-3 text-xs text-muted-foreground">
                {{ t('admin.connectionHealth.groupDisplay.empty') }}
              </div>
              <div
                v-for="(group, index) in orderedGroups"
                :key="`manage:${group.id}`"
                class="flex items-center gap-2 rounded-md px-1 py-1.5 hover:bg-surface/60"
              >
                <label class="flex min-w-0 flex-1 cursor-pointer items-center gap-2">
                  <input
                    type="checkbox"
                    :checked="!preferences.hiddenGroupIds.includes(group.id)"
                    class="h-4 w-4 rounded border-border accent-primary"
                    @change="toggleGroupVisibility(group.id)"
                  >
                  <span class="min-w-0 truncate text-xs text-foreground">{{ group.name }}</span>
                </label>
                <span class="h-2 w-2 shrink-0 rounded-full" :class="groupMonitoringEnabled(group) ? 'bg-emerald-500' : 'bg-muted-foreground/35'" />
                <button
                  type="button"
                  class="rounded p-1 text-muted-foreground transition-colors hover:bg-surface hover:text-foreground disabled:opacity-30"
                  :aria-label="t('admin.connectionHealth.groupDisplay.moveUp')"
                  :disabled="index === 0"
                  @click="moveGroup(group.id, -1)"
                >
                  <ChevronUp class="h-4 w-4" />
                </button>
                <button
                  type="button"
                  class="rounded p-1 text-muted-foreground transition-colors hover:bg-surface hover:text-foreground disabled:opacity-30"
                  :aria-label="t('admin.connectionHealth.groupDisplay.moveDown')"
                  :disabled="index === orderedGroups.length - 1"
                  @click="moveGroup(group.id, 1)"
                >
                  <ChevronDown class="h-4 w-4" />
                </button>
              </div>
              <div v-if="hiddenListEnabled" data-testid="hidden-accounts-panel" class="space-y-2 border-t border-border/50 px-1 pt-2">
                <div class="flex items-center justify-between gap-2 text-xs text-muted-foreground">
                  <span>屏蔽的账号（{{ hiddenAccounts.items.value.length }}）</span>
                  <button type="button" class="underline disabled:opacity-50" :disabled="hiddenAccounts.writing.value" @click="reloadHiddenAccounts">重新读取</button>
                </div>
                <p class="text-[11px] leading-5 text-muted-foreground">这里的账号已退出健康管理。后台可能恢复健康管理曾改过的主站设置。需要按当前策略重新参加时，请点「取消屏蔽」。</p>
                <p v-if="hiddenAccounts.writing.value" class="text-[11px] text-muted-foreground">正在保存屏蔽设置…</p>
                <p v-if="hiddenAccounts.unconfirmed.value" role="status" class="break-words text-[11px] text-warning">有一次屏蔽设置的结果没有确认（{{ hiddenAccounts.unconfirmed.value }}）。请稍后点「重新读取」核对。</p>
                <p v-if="hiddenAccounts.status.value === 'failed'" class="break-words text-[11px] text-destructive">屏蔽清单还没读到：{{ hiddenAccounts.readError.value }}。已屏蔽的账号可能暂时显示出来。请点「重新读取」，仍失败请检查后端服务和数据库连接。</p>
                <p v-else-if="hiddenAccounts.readError.value" class="break-words text-[11px] text-destructive">屏蔽清单这次没读到：{{ hiddenAccounts.readError.value }}。下面是上次读到的清单。</p>
                <p v-if="hiddenAccounts.status.value === 'loaded' && hiddenAccounts.items.value.length === 0" class="text-[11px] text-muted-foreground">还没有屏蔽的账号。在账号行点「屏蔽」图标即可加入。</p>
                <div v-for="item in hiddenAccounts.items.value" :key="`hidden:${item.targetId}`" data-testid="hidden-account-row" class="flex items-center justify-between gap-2 rounded-md px-1 py-1 text-xs hover:bg-surface/60">
                  <span class="min-w-0 flex-1">
                    <span class="block truncate text-foreground" :title="hiddenDisplayName(item.targetId, item.accountName)">{{ hiddenDisplayName(item.targetId, item.accountName) }}</span>
                    <span class="block text-[11px] text-muted-foreground">{{ formatLastUsedAt(new Date(item.hiddenAt)) }} 屏蔽</span>
                  </span>
                  <button type="button" class="shrink-0 rounded-md border border-border/60 px-2 py-1 text-[11px] disabled:opacity-50" :disabled="hiddenAccounts.writing.value" @click="onUnhideAccount(item.targetId, item.accountName)">取消屏蔽</button>
                </div>
              </div>
            </div>
          </div>

          <nav class="p-2" :aria-label="t('admin.connectionHealth.groupListLabel')">
            <div v-if="filteredGroups.length === 0" class="flex min-h-48 flex-col items-center justify-center px-5 text-center">
              <Layers class="h-8 w-8 text-muted-foreground/40" />
              <p class="mt-3 text-sm text-muted-foreground">{{ emptyGroupMessage }}</p>
            </div>
            <template v-else>
              <button
                v-for="group in filteredGroups"
                :key="group.id"
                type="button"
                class="mb-1 flex w-full items-start gap-3 rounded-lg px-3 py-3 text-left transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary"
                :class="[
                  selectedGroup?.id === group.id ? 'bg-primary/[0.08]' : 'hover:bg-surface/60',
                  focusedGroupId === group.id ? 'outline outline-2 -outline-offset-2 outline-primary/70' : '',
                ]"
                @click="selectGroup(group.id)"
              >
                <span
                  class="mt-1.5 h-2 w-2 shrink-0 rounded-full"
                  :class="groupMonitoringEnabled(group) ? 'bg-emerald-500' : group.priorityMode === 'multiplier' ? 'bg-primary' : 'bg-muted-foreground/35'"
                />
                <span class="min-w-0 flex-1">
                  <span class="flex items-center justify-between gap-2">
                    <span class="truncate text-sm font-medium text-foreground">{{ group.name }}</span>
                    <ArrowDownUp v-if="group.priorityMode === 'multiplier'" class="h-3.5 w-3.5 shrink-0 text-primary" />
                  </span>
                  <span class="mt-1 flex items-center justify-between gap-2 text-xs text-muted-foreground">
                    <span>{{ t('admin.connectionHealth.groupList.monitored', { count: group.monitoredAccountCount ?? 0, total: group.accountCount }) }}<template v-if="hiddenCountForGroup(group)"> · 已屏蔽 {{ hiddenCountForGroup(group) }}</template></span>
                    <span>{{ group.multiplierDisplay || '-' }}</span>
                  </span>
                  <span class="mt-1 grid grid-cols-2 gap-x-2 text-[11px] leading-tight text-muted-foreground/80" :title="'按新加坡当天统计；近一小时需要同一天的完整记录，记录不足时显示未知。费用显示不会改变主站调度。' + groupCostReasonDisplay(group.costReason)">
                    <span class="truncate">{{ t('admin.connectionHealth.groupList.recentHourCost') }} {{ groupCostDisplay(group.recentHourCost) }}</span>
                    <span class="truncate text-right">{{ t('admin.connectionHealth.groupList.todayCost') }} {{ groupCostDisplay(group.todayCost) }}</span>
                  </span>
                  <Tooltip v-if="modelControlSupplyWarning(group.modelSupply?.items)" :text="modelControlSupplyWarning(group.modelSupply?.items)!.tooltip" wide><span data-testid="model-control-supply-warning" class="mt-1 block break-words text-[11px]" :class="modelControlSupplyWarning(group.modelSupply?.items)!.tone === 'red' ? 'text-red-600 dark:text-red-400' : 'text-amber-600 dark:text-amber-400'">{{ modelControlSupplyWarning(group.modelSupply?.items)!.label }}</span></Tooltip>
                </span>
              </button>
            </template>
          </nav>
        </aside>

        <div v-if="!selectedGroup" class="flex min-h-[30rem] flex-col items-center justify-center text-center">
          <Layers class="h-9 w-9 text-muted-foreground/40" />
          <p class="mt-3 text-sm text-muted-foreground">{{ t('admin.connectionHealth.adminEmpty') }}</p>
        </div>
        <AdminGroupHealthDetail :account-labels="accountLabelsByTarget"
          :workspace-platform="currentAccount?.platform"
          :model-audit-enabled="modelAudit.enabled.value && currentAccount?.platform === 'sub2api'"
          v-else
          :key="selectedGroup.id"
          :group="selectedGroup"
          :hidden-target-ids="hiddenTargetIds"
          :hide-enabled="hiddenListEnabled && !hiddenAccounts.writing.value"
          :focused-account-ids="focusAccountTarget?.groupId === selectedGroup.id ? focusAccountTarget.accountIds : []"
          :focused-account-labels="focusAccountTarget?.groupId === selectedGroup.id ? focusedAccountLabels : {}"
          :hide-unmonitored-accounts="preferences.hideUnmonitoredAccounts"
          :question-answer-unread-target-ids="preferences.questionAnswerUnreadTargetIds"
          :action-loading="isActionLoading"
          :refreshing="manualRefreshLoading"
          :multiplier-refreshing-targets="multiplierRefreshingTargets"
          :multiplier-refresh-results="multiplierRefreshResults"
          :quick-probe-phases="quickProbePhases"
          :quick-probe-errors="quickProbeErrors"
          :quick-probe-successes="quickProbeSuccesses"
          :recent-summary-failures="recentSummaryFailures"
          :model-control-failures="modelControlFailures"
          @question-answer-view="onQuestionAnswerView"
          @question-answer-recent-retry="recentSummaries.retry"
          @displayed-targets="onDisplayedQuestionAnswerTargets"
          @setup="openSetup"
          @probe="onProbeAccount"
          @open-model-audit="openModelAuditAccount"
          @quick-probe="onQuickProbeAccount"
          @refresh-multiplier="onRefreshTargetMultiplier"
          @view-events="onViewEventsAccount"
          @set-schedulable="onSetTargetSchedulable"
          @hide-account="onHideAccount"
          @assign-policy="onAssignPolicy"
          @tier-saved="onAccountTierSaved"
          @priority-saved="applyAccountPriority"
          @concurrency-saved="applyAccountConcurrency"
          @update:hide-unmonitored-accounts="setHideUnmonitoredAccounts"
        />
      </div>
    </section>

    <Teleport to="body">
      <div v-if="remoteActionDialog" class="fixed inset-0 z-[150] flex items-center justify-center p-4">
        <div class="absolute inset-0 bg-background/60 backdrop-blur-sm" @click="closeRemoteAction" />
        <div role="dialog" aria-modal="true" aria-labelledby="remote-action-confirm-title" class="relative w-full max-w-lg space-y-4 rounded-2xl border border-border/60 bg-card px-5 py-4 text-sm shadow-2xl" @keydown.esc="closeRemoteAction">
          <div>
            <h2 id="remote-action-confirm-title" class="font-semibold text-foreground">{{ t(`${remoteConfirmPrefix}.open`) }}</h2>
            <p class="mt-1 break-words text-muted-foreground">{{ remoteActionDialog.accountLabel }}</p>
          </div>
          <p v-if="remoteActionDialog.phase === 'reading'" role="status" class="text-muted-foreground">{{ t(`${remoteConfirmPrefix}.reading`) }}</p>
          <template v-else-if="remoteActionDialog.preview && remoteActionDialog.phase !== 'blocked'">
            <p>{{ t(`${remoteConfirmPrefix}.preview`, {
              pending: remoteStatusLabel(remoteActionDialog.preview.pendingValue),
              current: remoteStatusLabel(remoteActionDialog.preview.currentValue),
              observedAt: formatConnectionHealthTime(remoteActionDialog.preview.observedAt ?? null),
              recordedAt: formatConnectionHealthTime(remoteActionDialog.preview.recordedAt ?? null),
            }) }}</p>
            <p>{{ t(`${remoteConfirmPrefix}.effect`, {
              outcome: t(`${remoteConfirmPrefix}.outcome.${remoteActionDialog.preview.willMarkAs}`),
              note: remoteActionDialog.preview.willMarkAs === 'rejected' && remoteActionDialog.preview.source === 'health_probe'
                ? t(`${remoteConfirmPrefix}.automaticNote`, { pending: remoteStatusLabel(remoteActionDialog.preview.pendingValue) }) : '',
            }) }}</p>
          </template>
          <p v-if="remoteActionDialog.message" class="break-words text-warning" role="status">{{ remoteActionDialog.message }}</p>
          <div class="flex justify-end gap-2">
            <Button type="button" variant="secondary" :disabled="remoteActionDialog.phase === 'submitting'" @click="closeRemoteAction">
              {{ t(`${remoteConfirmPrefix}.${remoteActionDialog.phase === 'blocked' ? 'close' : 'cancel'}`) }}
            </Button>
            <Button v-if="remoteActionDialog.phase === 'ready' || remoteActionDialog.phase === 'submitting'" type="button"
              :disabled="remoteActionDialog.phase === 'submitting'" @click="confirmRemoteAction">
              {{ t(`${remoteConfirmPrefix}.${remoteActionDialog.phase === 'submitting' ? 'submitting' : 'confirm'}`) }}
            </Button>
          </div>
        </div>
      </div>
    </Teleport>

    <GroupHealthSetupDrawer :account-labels="accountLabelsByTarget"
      :hidden-target-ids="hiddenTargetIds"
      :open="setupDrawerOpen"
      :workspace-platform="currentAccount?.platform ?? ''"
      :group="setupGroup"
      :policies="policies"
      :all-groups="setupDrawerOpen ? setupGroupsSnapshot : adminGroups"
      @close="setupDrawerOpen = false"
      @saved="onSetupSaved"
    />

    <TargetPolicyAssignmentDialog
      :open="policyAssignmentDialogOpen"
      :target-id="policyAssignmentTarget?.targetId ?? ''"
      :account-name="policyAssignmentTarget?.name ?? ''"
      :account-label="policyAssignmentTarget ? accountLabelsByTarget[policyAssignmentTarget.targetId] : undefined"
      :policies="policies"
      @close="policyAssignmentDialogOpen = false"
      @saved="onTargetPolicySaved"
    />

    <ManualOneTimeProbeDialog :account-labels="accountLabelsByTarget"
      :open="probeDialogOpen"
      :target="probeDialogTarget"
      :history-account-label="historyAccountLabel"
      :question-answer-preferences="preferences.questionAnswer"
      :initial-question-answer-batch-id="initialQuestionAnswerBatchId"
      :initial-question-answer-expand-failed="initialQuestionAnswerExpandFailed"
      :summary-refresh-failed="Boolean(probeDialogTarget && (questionAnswerSummaryFailures.has(probeDialogTarget.targetId) || recentSummaryFailures.includes(probeDialogTarget.targetId)))"
      @close="probeDialogOpen = false"
      @completed="onFormalProbeCompleted"
      @tier-saved="onAccountTierSaved"
      @question-answer-started="onQuestionAnswerStarted"
      @question-answer-viewed="onQuestionAnswerViewed"
      @question-answer-view="onQuestionAnswerView"
      @question-answer-stats-dirty="onQuestionAnswerStatsDirty"
      @question-answer-stats-retry="retryQuestionAnswerSummaries"
      @question-answer-preferences-changed="onQuestionAnswerPreferencesChanged"
    />
    <QuestionAnswerScheduleBatchDialog :account-labels="accountLabelsByTarget" v-if="scheduleReadOnlyBatch" :target-id="scheduleReadOnlyBatch.targetId" :batch-id="scheduleReadOnlyBatch.batchId" :account-name="scheduleReadOnlyBatch.accountName" :account-name-note="scheduleReadOnlyBatch.accountNameNote" :workspace="preferenceScope" @close="scheduleReadOnlyBatch = null" @question-answer-view="onQuestionAnswerView" />

    <ProbePolicyListDialog
      :open="policyListDialogOpen"
      :policies="policies"
      :workspace-id="currentAccount?.id"
      :workspace-platform="currentAccount?.platform"
      :deleting-policy-id="deletingPolicyId"
      :delete-error="deletePolicyError"
      @close="policyListDialogOpen = false"
      @create="openCreatePolicy"
      @delete="handleDeletePolicy"
      @edit="openEditPolicy"
      @toggle="togglePolicyEnabled"
      @rules-changed="onHealthRulesChanged"
    />

    <PolicyConfigDrawer
      :workspace-platform="currentAccount?.platform"
      :open="policyDrawerOpen"
      :policy="editingPolicy"
      :own-group-options="ownGroupOptions"
      :policies="policies"
      :workspace-id="currentAccount?.id"
      @close="policyDrawerOpen = false"
      @save="handleSavePolicy"
      @rules-changed="onHealthRulesChanged"
    />

    <ConnectionHealthEventsDialog :account-labels="accountLabelsByTarget"
      :open="eventsDialogOpen"
      :events="events"
      :groups="groups"
      :admin-groups="adminGroups"
      :selected-connection-id="selectedConnectionId"
      :site-name="siteName"
      @close="eventsDialogOpen = false"
      @view-all="showAllEvents"
    />
  </div>
</template>
