<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { AlertCircle, ArrowUpDown, Check, ChevronDown, History, KeyRound, Link2, Loader2, Megaphone, RefreshCw, Search, ServerCog, Sparkles, X } from 'lucide-vue-next'
import { Button } from '@/components/ui/button'
import { readOwnGroupRates, readConnectionMainSiteGroups, changeConnectionMainSiteGroups, syncConnectionHubGroups, MainSiteGroupsApiError, checkScopedRealConnections, listScopedRealConnections, listConnectionsNeedingAttention, ScopedCheckApiError, getMySiteMappingOptions, realConnect, realBind, listAdminResources, listUpstreamKeys, realDisconnect } from '../api/mySites'
import { listUpstreamSiteOptions } from '../api/upstream'
import { getUpstreamKeyUsageToday, getUpstreamKeyRecordedTotals, type UpstreamKeyUsageTodayResponse, type UpstreamKeyRecordedTotalsResponse } from '../api/dashboardAdmin'
import type { UpstreamSiteOption } from '../types/upstream'
import { safeScopedErrorText } from '../utils/scopedErrorText'
import { costFailureText, upstreamWebsiteLink } from '../utils/upstream'
import { formatDateTime as formatSnapshotTime } from '../utils/dashboard'
import { useGroupRates } from '../composables/useGroupRates'
import { useAdminAccounts } from '../composables/useAdminAccounts'
import { accountInventorySummary, confirmedMissingConnectionIds, healthNavigationHelp, missingCheckSummary } from '../composables/useMainAccountInventoryCheck'
import type { GroupRate, GroupRateStatusFilter, GroupRateHistoryRow } from '../types/groupRates'
import type { ConnectionMainSiteGroups, MainSiteGroupMutationResult, OwnGroupRate, AdminResourceOption, ConnectionCapabilities, ImportAccountSettings, ImportConfiguration, ImportDiagnostic, ImportFailure, MySiteMapping, MySiteMappingOwnGroupOption, RealConnectRequest, RealConnectResponse, RealConnection, ConnectionNeedingAttention, ExpectedRealConnection, ScopedCheckIssue, ScopedCheckRequest, ScopedCheckResult, ScopedGroupRef, UpstreamKeyItem } from '../types/mySites'
import type { ImportApiError } from '../api/mySites'
import { LEGACY_NEW_API_CHANNEL_SUGGESTIONS, NEW_API_CHANNEL_TYPES } from '../types/mySites'
import { catalogImportPlatforms, isImportAccountPlatform, isImportGroupCompatible } from '../utils/importPlatforms'
import { groupCatalogCategorySummary, groupCatalogNoticeKeys, readGroupCatalogMetadata } from '../utils/groupCatalog'

import { t, te, locale } from '@/locales'
const router = useRouter()
const route = useRoute()
const { currentAccount } = useAdminAccounts()
const siteMenuRate = ref<GroupRate | null>(null)
const siteMenuPosition = ref({ left: 8, top: 8, maxHeight: 0 })
const siteMenuRef = ref<HTMLElement | null>(null)
let siteMenuTrigger: HTMLElement | null = null
const siteNameMenuHelp = computed(() => currentAccount.value?.platform === 'sub2api'
  ? `点击去分组健康查看对应主站分组。${healthNavigationHelp}打开上游网站只跳转，不会修改主站。`
  : '点击选择：去分组健康查看对接的主站分组，或在新标签页打开上游网站；只跳转，不会修改主站。')
const closeSiteMenu = (restoreFocus = false) => {
  siteMenuRate.value = null
  if (restoreFocus) siteMenuTrigger?.focus()
  siteMenuTrigger = null
}
const openSiteMenu = async (rate: GroupRate, event: MouseEvent) => {
  const trigger = event.currentTarget as HTMLElement
  if (siteMenuRate.value && siteMenuTrigger === trigger) { closeSiteMenu(); return }
  siteMenuTrigger = trigger
  siteMenuRate.value = rate
  siteMenuPosition.value = { left: 8, top: 8, maxHeight: 0 }
  await nextTick()
  const menu = siteMenuRef.value
  if (!menu || !siteMenuRate.value || siteMenuTrigger !== trigger) return
  const rect = trigger.getBoundingClientRect()
  const menuRect = menu.getBoundingClientRect()
  const height = Math.max(menu.scrollHeight, menuRect.height)
  const below = Math.max(0, window.innerHeight - rect.bottom - 12)
  const above = Math.max(0, rect.top - 12)
  const placeBelow = height <= below || (height > above && below >= above)
  const rem = Number.parseFloat(getComputedStyle(document.documentElement).fontSize) || 16
  const maxHeight = Math.min(placeBelow ? below : above, 24 * rem)
  const width = Math.min(menuRect.width, window.innerWidth - 16)
  siteMenuPosition.value = {
    left: Math.max(8, Math.min(rect.left, window.innerWidth - width - 8)),
    top: placeBelow ? rect.bottom + 8 : rect.top - Math.min(height, maxHeight) - 8,
    maxHeight,
  }
}
const handleSiteMenuClick = (event: MouseEvent) => {
  const target = event.target
  if (target instanceof Node && siteMenuRef.value?.contains(target)) return
  if (target instanceof Element && target.closest('[data-site-name-trigger]')) return
  closeSiteMenu()
}
const handleSiteMenuKeydown = (event: KeyboardEvent) => {
  if (event.key === 'Escape' && siteMenuRate.value) closeSiteMenu(true)
}
const handleSiteMenuScroll = (event: Event) => {
  if (event.target instanceof Node && siteMenuRef.value?.contains(event.target)) return
  closeSiteMenu()
}
const handleSiteMenuResize = () => closeSiteMenu()

const {
  rates,
  history,
  total,
  page,
  pageSize,
  totalPages,
  types,
  platforms,
  typeFilter,
  platformFilter,
  siteFilter,
  statusFilter,
  sortMode,
  statusCounts,
  serverSupportsStatusFilters,
  isLoading,
  isHistoryLoading,
  isActionLoading,
  errorKey,
  historyErrorKey,
  loadRates,
  applyRates,
  search,
  loadHistory,
  saveType,
} = useGroupRates()

const selectedRate = ref<GroupRate | null>(null)
const isHistoryOpen = ref(false)
const editingRate = ref<GroupRate | null>(null)
const connectingRate = ref<GroupRate | null>(null)
const editTypeValue = ref('')
const connectOwnGroups = ref<string[]>([])
// NewAPI main sites retain their original two modes. Sub2API chooses each resource independently.
const connectMode = ref<'real' | 'bind'>('real')
const connectKeyMode = ref<'new' | 'existing'>('new')
const connectAccountMode = ref<'new' | 'existing'>('new')
const verifyByRequest = ref(false)
const replaceAdminCredential = ref(false)
const usingExistingKey = computed(() => adminPlatform.value === 'sub2api' ? connectKeyMode.value === 'existing' : connectMode.value === 'bind')
const usingExistingAccount = computed(() => adminPlatform.value === 'sub2api' ? connectAccountMode.value === 'existing' : connectMode.value === 'bind')
const ownGroups = ref<MySiteMappingOwnGroupOption[]>([])
const mySiteMappings = ref<MySiteMapping[]>([])
const hasLoadedMappingOptions = ref(false)
const connectionCapabilities = ref<ConnectionCapabilities | null>(null)
const searchQuery = ref('')
const upstreamSiteOptions = ref<UpstreamSiteOption[]>([])
const focusedRateKey = ref('')
const pendingFocusGroup = ref('')
const pendingFocusGroupId = ref('')
const focusError = ref('')
const siteOptionsError = ref('')
const connectionDataError = ref('')
const connectionDataKnown = ref(false)
const checkSummary = ref('')
let pageGeneration = 0
let pageController: AbortController | null = null
let checkController: AbortController | null = null
let optionsController: AbortController | null = null
let optionsGeneration = 0
let consumedFocusRoute = ''
let deferredRouteChange = false
let lastCheckScope: Omit<ScopedCheckRequest, 'mode'> | null = null
// Retain the existing batch's public identity copies for every local reread.
let checkIdentities = new Map<string, RealConnection>()
const confirmedIds = ref(new Set<string>())
const unconfirmedIds = ref(new Set<string>())
const changedIds = ref(new Set<string>())
const skippedIds = ref(new Set<string>())
const realConnectionsData = ref<RealConnection[]>([])
const ownGroupRatesState = ref<'idle' | 'loading' | 'ready' | 'failed'>('idle')
const ownGroupRatesById = ref(new Map<string, OwnGroupRate>())
const ownGroupRatesError = ref('')
let ownGroupRatesWorkspace = ''
let ownGroupRatesGeneration = 0
let ownGroupRatesController: AbortController | null = null
const resetOwnGroupRates = () => {
  ownGroupRatesController?.abort()
  ownGroupRatesController = null
  ownGroupRatesGeneration++
  ownGroupRatesState.value = 'idle'
  ownGroupRatesById.value = new Map()
  ownGroupRatesError.value = ''
  ownGroupRatesWorkspace = ''
}
const loadOwnGroupRates = async () => {
  const workspace = currentAccount.value?.id ?? ''
  if (!workspace) return
  ownGroupRatesController?.abort()
  const controller = new AbortController()
  ownGroupRatesController = controller
  const generation = ++ownGroupRatesGeneration
  ownGroupRatesWorkspace = workspace
  ownGroupRatesState.value = 'loading'
  ownGroupRatesById.value = new Map()
  ownGroupRatesError.value = ''
  const isCurrent = () => pageIsMounted && generation === ownGroupRatesGeneration && workspace === (currentAccount.value?.id ?? '')
  try {
    const response = await readOwnGroupRates(workspace, controller.signal)
    if (!isCurrent()) return
    ownGroupRatesById.value = new Map(response.groups.map(group => [group.id, group]))
    ownGroupRatesState.value = 'ready'
  } catch (error) {
    if (!isCurrent() || error instanceof Error && error.name === 'AbortError') return
    ownGroupRatesState.value = 'failed'
    const cause = error instanceof ScopedCheckApiError ? error.detail || error.message : displayCause(error)
    const next = error instanceof ScopedCheckApiError ? error.next : '请点“刷新数据”重试'
    ownGroupRatesError.value = `销售倍率暂时读不到：${cause}。销售倍率先不显示；这次销售倍率读取本身不会修改主站。${next}`
  } finally {
    if (isCurrent()) ownGroupRatesController = null
  }
}
const disconnectingRate = ref<{ siteId: string; siteName: string; groupName: string; pricingMapped?: boolean } | null>(null)
const disconnectIsMaintenance = ref(false)
let disconnectGeneration = 0
const attentionItems = ref<ConnectionNeedingAttention[]>([])
const attentionTotal = ref(0)
const attentionPage = ref(1)
const attentionTotalPages = ref(0)
const attentionSiteFilter = ref('')
const attentionExpanded = ref(false)
const attentionLoading = ref(false)
const attentionError = ref('')
const attentionKnown = ref(false)
const attentionCheckSummary = ref('')
const attentionCheckingSite = ref('')
let attentionGeneration = 0
let attentionController: AbortController | null = null
const disconnectConnection = ref<RealConnection | null>(null)
let disconnectWorkspace = ''
const disconnectMode = ref<'unlink' | 'full'>('unlink')
const disconnectRemovePricing = ref(true)
const isDisconnecting = ref(false)
const disconnectError = ref('')
const isCheckingConnections = ref(false)
// Preserve read-only navigation only while the check request is still unanswered.
const checkRequestPending = ref(false)
const connectionCheckError = ref('')
const groupEditingRate = ref<GroupRate | null>(null)
const groupEditorState = ref<'loading' | 'readFailed' | 'ready' | 'submitting' | 'syncing'>('loading')
const groupEditorData = ref<ConnectionMainSiteGroups | null>(null)
const groupEditorSelected = ref<string[]>([])
const groupEditorRemovePricing = ref(true)
const groupEditorReadError = ref('')
const groupEditorResultNotice = ref('')
const groupEditorBusy = computed(() => groupEditorState.value === 'submitting' || groupEditorState.value === 'syncing')
const groupEditorUnchanged = computed(() => {
  const current = groupEditorData.value?.currentGroups.map(group => group.id) ?? []
  return current.length === groupEditorSelected.value.length && current.every(id => groupEditorSelected.value.includes(id))
})
let groupEditorGeneration = 0
let groupEditorWorkspace = ''
let groupEditorConnectionId = ''
let groupEditorExpected: ExpectedRealConnection | null = null
let groupEditorRequestSent = false
let groupEditorController: AbortController | null = null
type StaleCleanupDialog = {
  workspace: string
  workspaceCreatedAt: string
  phase: 'intro' | 'checking' | 'complete'
  progress: string
  error: string
  summary: string
}
const staleCleanup = ref<StaleCleanupDialog | null>(null)
let staleCleanupCheckController: AbortController | null = null
const isAnyDialogOpen = computed(() => Boolean(isHistoryOpen.value || editingRate.value || connectingRate.value || disconnectingRate.value || groupEditingRate.value || staleCleanup.value))
let previouslyFocusedElement: HTMLElement | null = null
let previousBodyOverflow = ''

const dialogFocusableSelector = [
  'button:not([disabled])',
  'a[href]',
  'input:not([disabled])',
  'select:not([disabled])',
  'textarea:not([disabled])',
  '[tabindex]:not([tabindex="-1"])',
].join(',')

const handleDialogKeydown = (event: KeyboardEvent) => {
  const dialog = document.querySelector<HTMLElement>('[data-group-rates-dialog]')
  if (!dialog) return
  if (event.key === 'Escape') {
    event.preventDefault()
    if (staleCleanup.value) dismissStaleCleanup()
    else if (groupEditingRate.value) { if (!groupEditorBusy.value) closeGroupEditor() }
    else if (disconnectingRate.value && !isDisconnecting.value) closeDisconnect()
    else if (connectingRate.value && !isActionLoading.value) closeConnector()
    else if (editingRate.value && !isActionLoading.value) closeTypeEditor()
    else if (isHistoryOpen.value) closeHistory()
    return
  }
  if (event.key !== 'Tab') return
  const focusableElements = Array.from(dialog.querySelectorAll<HTMLElement>(dialogFocusableSelector))
  if (focusableElements.length === 0) return
  const first = focusableElements[0]
  const last = focusableElements[focusableElements.length - 1]
  if (event.shiftKey && document.activeElement === first) {
    event.preventDefault()
    last.focus()
  } else if (!event.shiftKey && document.activeElement === last) {
    event.preventDefault()
    first.focus()
  }
}
const selectedGroupType = ref('')
const selectedChannelType = ref(0)
const adminPlatform = computed(() => (currentAccount.value?.platform || '').trim().toLowerCase())
const isAdminReady = computed(() => Boolean(currentAccount.value?.id && ['sub2api', 'newapi'].includes(adminPlatform.value)))
const upstreamKeys = ref<UpstreamKeyItem[]>([])
const selectedKeyId = ref('')
const isLoadingKeys = ref(false)
const upstreamKeysError = ref('')
const selectedAdminGroupId = ref('')
const adminResources = ref<AdminResourceOption[]>([])
const selectedAdminResourceId = ref('')
const isLoadingAdminResources = ref(false)
const adminResourcesError = ref('')
const addToPricingMapping = ref(true)
const connectOperationId = ref('')
const connectOutcome = ref<'editing' | 'submitting' | 'succeeded' | 'failed' | 'pending'>('editing')
const connectPriorityMode = ref<ImportAccountSettings['priorityMode']>('automatic')
const connectPriority = ref<string | number>('100')
const connectAutomaticPriority = ref<string | number>('100')
const connectConcurrency = ref<string | number>('50')
const connectPassthrough = ref(false)
const connectPoolMode = ref(true)
const connectProbeEnabled = ref(true)
const connectFailure = ref<ImportFailure | null>(null)
const credentialMismatchMessage = 'admin.mySites.errors.importCredentialMismatch'
const credentialMismatch = computed(() => connectFailure.value?.message === credentialMismatchMessage
  ? connectFailure.value.diagnostics?.find(item => item.message === credentialMismatchMessage && item.stage === 'validation' && item.target === 'local')?.detail
  : undefined)
const connectResult = ref<RealConnectResponse | null>(null)
const connectRefreshError = ref('')
const connectGroupSelectionNotice = ref('')
let connectorGeneration = 0
let pageIsMounted = true
const connectSubmitLocked = ref(false)
const isC5Import = computed(() => !usingExistingAccount.value && adminPlatform.value === 'sub2api')
const selectedAdminResource = computed(() => adminResources.value.find(item => item.id === selectedAdminResourceId.value))
const eligibleAdminResources = computed(() => {
  if (adminPlatform.value !== 'sub2api') return adminResources.value
  const group = ownGroups.value.find(item => item.id === selectedAdminGroupId.value)
  return adminResources.value.filter(item => (item.type || '').trim().toLowerCase() === 'apikey' &&
    isImportGroupCompatible(item.platform || '', group?.platform || '') && item.groupIds?.includes(selectedAdminGroupId.value))
})
const clearRetryableConnectFailure = () => {
  if (connectOutcome.value === 'failed' && connectFailure.value?.retryAllowed) {
    connectFailure.value = null
    realConnectError.value = ''
  }
}
watch([selectedKeyId, selectedAdminGroupId, selectedAdminResourceId, connectKeyMode, connectAccountMode], () => {
  replaceAdminCredential.value = false
  clearRetryableConnectFailure()
})
watch([selectedGroupType, connectOwnGroups], clearRetryableConnectFailure)
let upstreamKeyReadGeneration = 0
let adminResourceReadGeneration = 0

const connectUpstreamPlatform = computed(() => (connectingRate.value?.type || '').trim().toLowerCase())
const connectAccountPlatform = computed(() => selectedGroupType.value.trim().toLowerCase())
const connectCatalog = computed(() => readGroupCatalogMetadata(connectingRate.value))
const isNewAPICatalogImport = computed(() => isC5Import.value && connectingRate.value?.platform === 'newapi')
const catalogImportBlocked = (rate: GroupRate) => (
  adminPlatform.value === 'sub2api' && rate.platform === 'newapi' &&
  readGroupCatalogMetadata(rate).modelAvailability === 'unavailable'
)
const connectCatalogBlocked = computed(() => connectingRate.value !== null && catalogImportBlocked(connectingRate.value))
const automaticConnectDescription = computed(() => t(connectCatalogBlocked.value
  ? 'admin.groupCatalog.automaticMode' : 'admin.groupRates.connect.realDescription'))
const defaultConnectPlatform = computed(() => {
  if (!isC5Import.value) return ''
  if (isImportAccountPlatform(connectUpstreamPlatform.value)) return connectUpstreamPlatform.value
  if (!isNewAPICatalogImport.value) return ''
  const [category] = connectCatalog.value.detectedPlatforms
  return connectCatalog.value.detectedPlatforms.length === 1 && catalogImportPlatforms.has(category) &&
    isImportAccountPlatform(category) ? category : ''
})
const connectCatalogPlatformMismatch = computed(() => (
  Boolean(connectAccountPlatform.value) && connectCatalog.value.categoryConfirmed &&
  !connectCatalog.value.detectedPlatforms.includes(connectAccountPlatform.value)
))
const supportsConnectPassthrough = computed(() => ['openai', 'anthropic'].includes(connectAccountPlatform.value))
const connectFormLocked = computed(() => isActionLoading.value || ['submitting', 'succeeded', 'pending'].includes(connectOutcome.value))
const validIntegerInput = (value: string | number, minimum: number, maximum: number): boolean => (
  String(value).trim() !== '' && Number.isInteger(Number(value)) && Number(value) >= minimum && Number(value) <= maximum
)
const connectPriorityError = computed(() => validIntegerInput(connectPriority.value, connectPriorityMode.value === 'manual' ? 1 : 10, connectPriorityMode.value === 'manual' ? 9 : 2147483647)
  ? '' : t(connectPriorityMode.value === 'manual' ? 'admin.groupRates.connect.importSettings.manualPriorityError' : 'admin.groupRates.connect.importSettings.automaticPriorityError'))
const connectConcurrencyError = computed(() => validIntegerInput(connectConcurrency.value, 1, 1000)
  ? '' : t('admin.groupRates.connect.importSettings.concurrencyError'))
const resetImportSettings = () => {
  connectPriorityMode.value = 'automatic'
  connectPriority.value = '100'
  connectAutomaticPriority.value = '100'
  connectConcurrency.value = '50'
  connectPassthrough.value = false
  connectPoolMode.value = true
  connectProbeEnabled.value = true
}
const setConnectPriorityMode = (mode: ImportAccountSettings['priorityMode']) => {
  if (connectFormLocked.value || mode === connectPriorityMode.value) return
  if (mode === 'manual') {
    connectAutomaticPriority.value = connectPriority.value
    connectPriority.value = '1'
  } else connectPriority.value = connectAutomaticPriority.value
  connectPriorityMode.value = mode
}
const connectConfiguration = computed<ImportConfiguration | null>(() => connectResult.value?.configuration ?? null)
const connectHasModelWarning = computed(() => connectConfiguration.value?.modelState === 'not_synced')
const initialImportDiagnostic = (failure: ImportFailure): ImportDiagnostic | undefined => {
  const diagnostics = failure.diagnostics?.filter(diagnostic => diagnostic.stage === failure.stage &&
    diagnostic.message !== 'admin.mySites.errors.importModelSyncWarning' &&
    !['account_cleanup', 'key_cleanup'].includes(diagnostic.stage)) ?? []
  return diagnostics.find(diagnostic => diagnostic.message === failure.message) ?? diagnostics[0]
}
const connectInitialDiagnostic = computed(() => connectFailure.value ? initialImportDiagnostic(connectFailure.value) : undefined)
const connectDiagnostics = computed(() => connectFailure.value?.diagnostics ?? connectResult.value?.diagnostics ?? [])
const isExplicitUpstreamPermissionDenial = (diagnostic?: ImportDiagnostic): boolean =>
  diagnostic?.target === 'upstream' && diagnostic.reason === 'admin.upstream.errors.forbidden' &&
  Boolean(diagnostic.detail?.toLowerCase().includes('the access token lacks the required permission'))
const connectDiagnosticsUnavailable = computed(() => connectFailure.value?.diagnosticsUnavailable || connectResult.value?.diagnosticsUnavailable)
const importReasonLabel = (reason: string | undefined, target?: ImportDiagnostic['target']): string => {
  if (!reason) return ''
  const labels: Record<string, string> = {
    auth: 'auth', forbidden: 'forbidden', notFound: 'notFound', rateLimited: 'rateLimited',
    upstreamServerError: 'server', networkTimeout: 'timeout', networkUnreachable: 'network', tlsFailed: 'tls',
    invalidResponse: 'invalidResponse', businessRejected: 'businessRejected', refreshTokenRejected: 'refresh',
    accessTokenRejected: 'auth', loginIncomplete: 'loginIncomplete', announcementAckRequired: 'announcement',
    upstreamInsufficientBalance: 'balance', upstreamKeyQuotaExhausted: 'quota', upstreamKeyExpired: 'expired',
  }
  const key = reason.startsWith('admin.upstream.errors.') ? labels[reason.slice('admin.upstream.errors.'.length)] : undefined
  if (key) {
    const object = t(`admin.groupRates.connect.importResult.targets.${target ?? 'peer'}`)
    const label = `admin.groupRates.connect.importResult.reasons.${key}`
    return te(label) ? t(label, { object }) : t('admin.groupRates.connect.importResult.unknownDetail', { object })
  }
  return te(reason) ? t(reason) : ''
}
const diagnosticGuide = (diagnostic: ImportDiagnostic): string => {
  if (diagnostic.stage === 'newapi_group_registration' && diagnostic.message === 'admin.mySites.errors.newAPIGroupRegistrationUnconfirmed') return '请在设置的“New API 分组登记”中查看后续结果，不要重复创建账号。'
  const object = t(`admin.groupRates.connect.importResult.targets.${diagnostic.target}`)
  const prefix = 'admin.groupRates.connect.importResult.guides.'
  const reason = diagnostic.reason ?? ''
  if (['admin.upstream.errors.auth', 'admin.upstream.errors.refreshTokenRejected', 'admin.upstream.errors.accessTokenRejected', 'admin.upstream.errors.loginIncomplete'].includes(reason) || diagnostic.httpStatus === 401) return t(prefix + (diagnostic.target === 'upstream' ? 'upstreamAuth' : 'mainAuth'))
  if (reason === 'admin.upstream.errors.upstreamInsufficientBalance') return t(prefix + 'balance')
  if (reason === 'admin.upstream.errors.upstreamKeyQuotaExhausted') return t(prefix + 'quota')
  if (reason === 'admin.upstream.errors.upstreamKeyExpired') return t(prefix + 'expired')
  if (reason === 'admin.upstream.errors.announcementAckRequired') return t(prefix + 'announcement')
  if (isExplicitUpstreamPermissionDenial(diagnostic)) return '请到上游站点的访问令牌权限设置，允许本次失败步骤所需的 Key 管理操作。查询权限可能无法读取完整 Key、创建或清理 Key。具体权限名称以该站点设置为准。'
  if (reason === 'admin.upstream.errors.forbidden' || diagnostic.httpStatus === 403) return t(prefix + 'forbidden', { object })
  if (reason === 'admin.upstream.errors.rateLimited' || diagnostic.httpStatus === 429) return t(prefix + 'rateLimited')
  if (['admin.upstream.errors.networkTimeout', 'admin.upstream.errors.networkUnreachable', 'admin.upstream.errors.tlsFailed'].includes(reason)) return t(prefix + 'network', { object })
  if (diagnostic.stage === 'model_sync') return t(prefix + 'model')
  if (diagnostic.stage === 'configuration_check') return connectFailure.value?.retryAllowed
    ? '请按具体原因处理，修复后可重新导入。' : t(prefix + 'configuration')
  if (diagnostic.stage === 'account_cleanup' || diagnostic.stage === 'key_cleanup') return t(prefix + 'cleanup', { object })
  if (diagnostic.target === 'local') return t(prefix + 'local')
  return t(prefix + 'records', { object })
}
const connectPreflightGuide = computed(() => {
  if (connectFailure.value?.message === 'admin.adminAccounts.errors.noCurrentAccount') return t('admin.groupRates.connect.importResult.preflightWorkspace')
  if (connectFailure.value?.message === 'admin.mySites.errors.connectionExists') return t('admin.groupRates.connect.importResult.preflightExisting')
  return t('admin.groupRates.connect.importResult.preflightReconnect')
})
const selectionReadErrorText = (error: unknown, fallback: string): string => {
  const failure = error instanceof Error && error.name === 'ImportApiError' ? error as ImportApiError : null
  const diagnostic = failure?.trusted ? initialImportDiagnostic(failure) : undefined
  if (diagnostic) {
    return [fallback, isExplicitUpstreamPermissionDenial(diagnostic) ? '上游访问令牌权限不足。' : importReasonLabel(diagnostic.reason, diagnostic.target),
      safeScopedErrorText(diagnostic.detail) || t('admin.groupRates.connect.importResult.unknownDetail', { object: t(`admin.groupRates.connect.importResult.targets.${diagnostic.target}`) }),
      diagnosticGuide(diagnostic)].filter(Boolean).join(' ')
  }
  const message = error instanceof Error ? error.message : ''
  const cause = message !== 'admin.mySites.errors.request' && te(message) ? t(message)
    : message === '读取结果格式未确认，请重新打开窗口检查该步骤。' ? message : '未能确认具体原因，请查看 Hub 后端读取记录。'
  return `${fallback} ${cause}`
}
const connectModelSummary = computed(() => {
  const config = connectConfiguration.value
  if (!config) return ''
  return t(`admin.groupRates.connect.importResult.models.${config.modelState}`, { count: config.models.length })
})
watch(selectedGroupType, () => {
  if (!isC5Import.value) return
  const kept = connectOwnGroups.value.filter(id => filteredOwnGroups.value.some(group => group.id === id))
  if (kept.length !== connectOwnGroups.value.length) connectGroupSelectionNotice.value = t('admin.groupRates.connect.importSettings.groupsRemoved')
  connectOwnGroups.value = kept
})
watch(supportsConnectPassthrough, (supported) => {
  if (!supported) connectPassthrough.value = false
})
watch([() => currentAccount.value?.id, () => currentAccount.value?.createdAt, adminPlatform], () => {
  closeSiteMenu()
  resetGroupEditor()
  resetStaleCleanup()
  connectorGeneration++
  disconnectGeneration++
  closeDisconnect()
  isDisconnecting.value = false
  invalidateAttention(true)
  attentionSiteFilter.value = ''
  attentionExpanded.value = false
  attentionPage.value = 1
  connectSubmitLocked.value = false
  isActionLoading.value = false
  connectingRate.value = null
  connectOwnGroups.value = []
  ownGroups.value = []
  mySiteMappings.value = []
  upstreamKeys.value = []
  adminResources.value = []
  upstreamKeysError.value = ''
  adminResourcesError.value = ''
  selectedKeyId.value = ''
  selectedAdminGroupId.value = ''
  selectedAdminResourceId.value = ''
  isLoadingKeys.value = false
  isLoadingAdminResources.value = false
  invalidatePage(true)
  connectionDataKnown.value = false
  realConnectionsData.value = []
  resetOwnGroupRates()
  upstreamSiteOptions.value = []
  siteOptionsError.value = ''
  todayConsumption.reset()
  totalConsumption.reset()
  optionsController?.abort()
  optionsGeneration++
  if (pageIsMounted) void enterPage()
  hasLoadedMappingOptions.value = false
  connectOutcome.value = 'editing'
  connectResult.value = null
  connectFailure.value = null
  realConnectError.value = ''
  connectRefreshError.value = ''
}, { flush: 'sync' })
let searchDebounceTimer: ReturnType<typeof setTimeout> | null = null
let pendingSearchValue: string | null = null

const queryValue = (value: unknown): string => {
  if (Array.isArray(value)) return typeof value[0] === 'string' ? value[0] : ''
  return typeof value === 'string' ? value : ''
}

siteFilter.value = queryValue(route.query.siteId)
pendingFocusGroup.value = queryValue(route.query.focusGroup)
pendingFocusGroupId.value = queryValue(route.query.focusGroupId)

const siteOptions = computed(() => {
  const options = new Map(upstreamSiteOptions.value.map(site => [site.id, site.name]))
  for (const rate of rates.value) {
    if (!options.has(rate.siteId)) options.set(rate.siteId, rate.siteName)
  }
  return Array.from(options, ([id, name]) => ({ id, name }))
    .sort((first, second) => first.name.localeCompare(second.name))
})

const consumptionBySiteId = computed(() => new Map(upstreamSiteOptions.value.map(site => [site.id, site.consumption])))
const singaporeDate = () => new Intl.DateTimeFormat('sv-SE', { timeZone: 'Asia/Singapore', year: 'numeric', month: '2-digit', day: '2-digit' }).format(new Date())
const singaporeToday = ref(singaporeDate())
let singaporeMidnightTimer: ReturnType<typeof setTimeout> | null = null
const updateSingaporeToday = () => {
  singaporeToday.value = singaporeDate()
  if (singaporeMidnightTimer) clearTimeout(singaporeMidnightTimer)
  const midnight = Date.parse(`${singaporeToday.value}T00:00:00+08:00`) + 24 * 60 * 60_000
  singaporeMidnightTimer = setTimeout(updateSingaporeToday, Math.max(1, midnight - Date.now()))
}
const onConsumptionVisibilityChange = () => {
  if (document.visibilityState === 'visible') updateSingaporeToday()
}
// Each independent read owns its generation and cancellation, including across workspaces.
const consumptionReader = <T extends { workspaceAdminAccountId?: string }>(read: (signal: AbortSignal) => Promise<T>, label: string, cause: string, canRetain: (value: T) => boolean = () => true) => {
  const data = ref<T | null>(null)
  const failureReason = ref('')
  const error = computed(() => failureReason.value
    ? `${label}暂时无法读取：${failureReason.value}；本次没有修改主站。${data.value && canRetain(data.value as T) ? '已显示的是上次读取结果，' : ''}请点‘刷新数据’重试，仍失败请查看 Hub 后端日志。`
    : '')
  let generation = 0
  let controller: AbortController | null = null
  const reset = () => { generation++; controller?.abort(); controller = null; data.value = null; failureReason.value = '' }
  const load = async () => {
    const workspace = currentAccount.value?.id ?? ''
    if (!workspace) { reset(); return }
    controller?.abort()
    controller = new AbortController()
    const activeController = controller
    const currentGeneration = ++generation
    const current = () => pageIsMounted && !activeController.signal.aborted && currentGeneration === generation && workspace === (currentAccount.value?.id ?? '')
    try {
      const response = await read(activeController.signal)
      if (!current()) return
      if (response.workspaceAdminAccountId !== workspace) throw new Error('工作区已变化，请刷新重试')
      data.value = response
      failureReason.value = ''
    } catch (failure) {
      if (!current()) return
      const knownReasons = ['工作区已变化，请刷新重试', '消费记录返回内容不完整', '每日消费记录返回内容不完整']
      failureReason.value = failure instanceof Error && knownReasons.includes(failure.message) ? failure.message : cause
    }
  }
  return { data, error, load, reset }
}
const todayConsumption = consumptionReader<UpstreamKeyUsageTodayResponse>(async signal => {
  const response = await getUpstreamKeyUsageToday({ includeZero: true, signal })
  if (!Array.isArray(response.keys) || !Array.isArray(response.sites)) throw new Error('消费记录返回内容不完整')
  return response
}, '今日消费', 'Hub 读取已保存的消费缓存失败，具体原因无法安全确认', response => response.date === singaporeToday.value)
const totalConsumption = consumptionReader<UpstreamKeyRecordedTotalsResponse>(async signal => {
  const response = await getUpstreamKeyRecordedTotals({ signal })
  if (!Array.isArray(response.items)) throw new Error('每日消费记录返回内容不完整')
  return response
}, '已记录合计', 'Hub 读取已保存的每日消费记录失败，具体原因无法安全确认')
const loadAccountConsumption = () => { updateSingaporeToday(); void todayConsumption.load(); void totalConsumption.load() }
type ConsumptionField = 'todayConsume' | 'totalConsume' | 'balance'
type ConsumptionCell = { amount: number | null; hint: string; retained?: boolean }
const missingKeyToday = '这个 Key 今天还没有采集记录，请先到上游管理同步该站点，再点‘刷新数据’'
const missingRecordedTotal = 'Hub 还没有这个账号的每日消费记录。每日记录由首页成本区的‘刷新账号统计’或每日结算生成，请到首页点‘刷新账号统计’；普通同步上游不会生成它，也不会修改主站'
const accountConsumptionCell = (rate: GroupRate, field: ConsumptionField): ConsumptionCell => {
  if (field === 'balance') {
    const summary = consumptionBySiteId.value.get(rate.siteId)
    const balance = summary?.balance?.value
    const factor = summary?.rechargeRate
    if (typeof balance !== 'number' || !Number.isFinite(balance) || typeof factor !== 'number' || !Number.isFinite(factor) || factor <= 0 || !Number.isFinite(balance * factor)) {
      return { amount: null, hint: '上游管理没有可用的余额或充值系数，请到上游管理检查充值系数并同步' }
    }
    return { amount: balance * factor, hint: '整站余额来自上游管理上次同步，按充值系数换算；不会修改主站。' + (siteOptionsError.value || ''), retained: Boolean(siteOptionsError.value) }
  }
  if (!connectionDataKnown.value) return { amount: null, hint: '对接资料还没读到，请点‘刷新数据’' }
  const connections = realConnectionsForRate(rate).filter(c => !c.status || c.status === 'active')
  if (!connections.length) return { amount: null, hint: '该分组还没有对接账号' }
  const seen = new Set<string>()
  let amount = 0, retained = false
  let coverageHint = ''
  const hints = new Set<string>()
  for (const connection of connections) {
    const siteId = connection.upstreamSiteId, keyId = connection.upstreamKeyId
    const identity = JSON.stringify([siteId, keyId])
    if (seen.has(identity)) continue
    seen.add(identity)
    if (field === 'todayConsume') {
      const response = todayConsumption.data.value
      if (!response || response.date !== singaporeToday.value) return { amount: null, hint: todayConsumption.error.value || missingKeyToday }
      const site = response.sites?.find(site => site.siteId === siteId)
      if (!site) return { amount: null, hint: '该站点已停用或充值系数无效，不参与消费采集，请到上游管理检查' }
      const detail = site.errorKey ? safeScopedErrorText(costFailureText(site.errorKey)) : ''
      const reason = detail ? `${detail}；请到上游管理查看该站点的同步结果，再点‘刷新数据’` : ''
      if (site.status === 'missing') return { amount: null, hint: reason || '无法确认原因，请到上游管理查看该站点的同步结果' }
      const item = response.keys.find(item => item.siteId === siteId && item.keyIds?.includes(keyId))
      if (item?.merged) return { amount: null, hint: '该 Key 与其他 Key 合并统计，无法拆分到单个账号' }
      if (!item || typeof item.todayAmount !== 'number' || !Number.isFinite(item.todayAmount) || item.todayAmount < 0) return { amount: null, hint: missingKeyToday }
      amount += item.todayAmount
      if (site.coverageEnd && !coverageHint) {
        const coverageTime = formatSnapshotTime(Date.parse(site.coverageEnd))
        if (coverageTime) coverageHint = `${site.siteName}的费用截至 ${coverageTime}。`
      }
      if (site.status === 'retained') { retained = true; hints.add(reason || '无法确认原因，请到上游管理查看该站点的同步结果') }
    } else {
      const response = totalConsumption.data.value
      if (!response) return { amount: null, hint: totalConsumption.error.value || missingRecordedTotal }
      if (response.items.some(item => item.siteId === siteId && item.siteMergedDays > 0)) return { amount: null, hint: '这个站点有合并统计的 Key，累计无法拆分到单个账号' }
      const item = response.items.find(item => item.siteId === siteId && item.keyId === keyId)
      if (!item || !(item.days > 0) || typeof item.totalAmount !== 'number' || !Number.isFinite(item.totalAmount) || item.totalAmount < 0) return { amount: null, hint: missingRecordedTotal }
      amount += item.totalAmount
      hints.add(`只统计按新加坡日期保存的记录：${item.firstDate} 至 ${item.lastDate}，共 ${item.days} 天；每日按分取整，可能与上游账单有分级误差。`)
    }
  }
  const error = field === 'todayConsume' ? todayConsumption.error.value : totalConsumption.error.value
  if (error) { retained = true; hints.add(error) }
  if (!Number.isFinite(amount)) return { amount: null, hint: '金额超出可显示范围，请查看 Hub 后端记录并重试；本次没有修改主站。' }
  const todayHint = field === 'todayConsume' ? '该主站账号对应上游 Key 今天已保存的消费金额，已按充值系数换算。' + coverageHint : ''
  return { amount, retained, hint: todayHint + [...hints].join('；') }
}
const accountConsumptionDisplay = (rate: GroupRate, field: ConsumptionField): string => {
  const cell = accountConsumptionCell(rate, field)
  return cell.amount === null ? '—' : cell.amount.toFixed(2) + (cell.retained ? '（上次读取）' : '')
}
const accountConsumptionHint = (rate: GroupRate, field: ConsumptionField) => accountConsumptionCell(rate, field).hint

const rateFocusKey = (rate: GroupRate): string => `${rate.siteId}\u0000${rate.groupId ? 'id:' + rate.groupId : 'name:' + rate.groupName}`

const routeScopeKey = () => [queryValue(route.query.siteId), queryValue(route.query.focusGroupId), queryValue(route.query.focusGroup)].join('\u0000')
const clearRateHighlight = () => { focusedRateKey.value = '' }
const consumeRouteFocus = async (found?: boolean) => {
  const name = pendingFocusGroup.value.trim()
  const id = pendingFocusGroupId.value.trim()
  if (!name && !id) return
  const target = rates.value.find(rate => rate.siteId === siteFilter.value && (id ? rate.groupId === id : rate.groupName === name))
  if (found === true && target) focusedRateKey.value = rateFocusKey(target)
  else focusError.value = `没有找到要查看的分组${name || id}，或存在多个同名分组；当前筛选保持不变。请检查网站与分组是否仍存在，或调整筛选后查找。`
  pendingFocusGroup.value = ''
  pendingFocusGroupId.value = ''
  const query = { ...route.query }
  delete query.focusGroup
  delete query.focusGroupId
  consumedFocusRoute = [queryValue(query.siteId), '', ''].join('\u0000')
  await router.replace({ query })
}
const displayCause = (error: unknown) => error instanceof Error ? (te(error.message) ? t(error.message) : error.message) : '原因无法确认，请查看Hub后端读取记录'
// Account names are plain text. They do not use error redaction or its length limit.
const accountNameText = (...names: unknown[]): string => {
  for (const value of names) {
    if (typeof value !== 'string') continue
    const name = value.replace(/[\u0000-\u001f\u007f-\u009f]/g, '').trim()
    if (name) return name
  }
  return ''
}
const displayAccountName = (...names: unknown[]): string => accountNameText(...names) || '账号名称暂未读到，请刷新后核对'
const labeledAccountName = (...names: unknown[]): string => {
  const name = accountNameText(...names)
  return name ? `账号「${name}」` : '账号（名称暂未读到）'
}
const connectionCheckIssueText = (issue: ScopedCheckIssue, before: readonly RealConnection[]): string => {
  let detail = issue.detail
  let prefix = ''
  if (issue.connectionId) {
    const hasAccountName = Object.prototype.hasOwnProperty.call(issue, 'accountName')
    const frozen = hasAccountName ? undefined : before.find(connection => connection.id === issue.connectionId && (connection.adminAccountId ?? '') === (issue.accountId ?? ''))
    prefix = `${labeledAccountName(hasAccountName ? issue.accountName : frozen?.adminAccountName)}：`
    // Only the four known local legacy prefixes contain an account ID here.
    // Preserve every number in the upstream cause and in the actual name.
    const prefixes: [RegExp, string][] = [
      [/^主站暂时查不到账号[0-9]+，/, '主站暂时查不到这个账号，'],
      [/^读取主站账号[0-9]+时未能确认：/, '读取主站账号时未能确认：'],
      [/^进一步核对(?:账号)[0-9]+是否已删除时，完整账号列表未能读取完成：/, '进一步核对这个账号是否已删除时，完整账号列表未能读取完成：'],
      [/^账号[0-9]+的关联资料在检查期间发生变化，本次结果没有覆盖它/, '账号的关联资料在检查期间发生变化，本次结果没有覆盖它'],
    ]
    for (const [oldPrefix, replacement] of prefixes) {
      if (oldPrefix.test(detail)) { detail = detail.replace(oldPrefix, replacement); break }
    }
  }
  return `${prefix}${detail}。${issue.next}`
}
const showMissingWorkspace = () => {
  isLoading.value = false
  connectionDataKnown.value = false
  realConnectionsData.value = []
  upstreamSiteOptions.value = []
  applyRates({ items: [], total: 0, page: 1, pageSize: 30, totalPages: 0, types: [], platforms: [], statusCounts: { all: 0, mapped: 0, unmapped: 0, deleted: 0 } })
  errorKey.value = '尚未选定当前工作区，本次未读取倍率或账号资料；请先选择工作区，再刷新页面。'
}
const loadUpstreamSiteOptions = async () => {
  const workspace = currentAccount.value?.id ?? ''
  if (!workspace) return
  optionsController?.abort()
  const controller = new AbortController()
  optionsController = controller
  const generation = ++optionsGeneration
  try {
    const response = await listUpstreamSiteOptions(controller.signal)
    if (!pageIsMounted || controller.signal.aborted || generation !== optionsGeneration || workspace !== (currentAccount.value?.id ?? '')) return
    if (response.workspaceAdminAccountId !== workspace) throw new Error('工作区已变化，请刷新重试')
    upstreamSiteOptions.value = response.items
    siteOptionsError.value = ''
  } catch (error) {
    if (!pageIsMounted || controller.signal.aborted || generation !== optionsGeneration || workspace !== (currentAccount.value?.id ?? '')) return
    siteOptionsError.value = `网站选项暂时无法加载：${displayCause(error)}。本次没有取得新的名称和整站余额；${upstreamSiteOptions.value.length ? '已显示的名称和整站余额为上次读取结果；' : ''}请点击“刷新数据”重试。`
  }
}

const editTypeOptions = computed(() => {
  const options = new Set(types.value)
  if (editingRate.value?.type) options.add(editingRate.value.type)
  return Array.from(options).sort((first, second) => first.localeCompare(second))
})
const mappedOwnGroupsForRate = (rate: GroupRate): string[] => (
  mySiteMappings.value
    .filter((mapping) => mapping.upstreamTargets.some((target) => target.siteId === rate.siteId && target.groupName === rate.groupName))
    .map((mapping) => mapping.ownGroup)
)

const firstMappedOwnGroupForRate = (rate: GroupRate): string => mappedOwnGroupsForRate(rate)[0] ?? ''

const filteredOwnGroups = computed(() => {
  // new-api admin 不按渠道类型筛选，直接显示全部自有分组
  if (isAdminNewAPI.value) return ownGroups.value
  if (isC5Import.value) {
    return ownGroups.value.filter(group => isImportGroupCompatible(connectAccountPlatform.value, group.platform))
  }
  const upstreamType = (connectingRate.value?.type || selectedGroupType.value).toLowerCase()
  return upstreamType ? ownGroups.value.filter(group => group.platform.toLowerCase() === upstreamType) : ownGroups.value
})
const canSelectOwnGroup = (group: MySiteMappingOwnGroupOption): boolean => (
  !isC5Import.value || !connectAccountPlatform.value || isImportGroupCompatible(connectAccountPlatform.value, group.platform)
)

const realConnectionsForRate = (rate: GroupRate): RealConnection[] =>
  realConnectionsData.value.filter(c => (
    c.upstreamSiteId === rate.siteId &&
    (Boolean(c.upstreamGroupId && rate.groupId) && c.upstreamGroupId === rate.groupId || ((!c.upstreamGroupId || !rate.groupId) && c.upstreamGroupName === rate.groupName))
  ))

const activeConnection = (connection: RealConnection) => !connection.status || connection.status === 'active'
const isRealConnected = (rate: GroupRate) => realConnectionsForRate(rate).some(activeConnection)
const isMainAccountMissing = (rate: GroupRate) => !isRealConnected(rate) && realConnectionsForRate(rate).some(c => c.status === 'missing')
const canAppendAccount = (rate: GroupRate) => adminPlatform.value === 'sub2api' && isRealConnected(rate)
const calculateProfitMargin = (saleMultiplier: number | null | undefined, costMultiplier: number | null): number | null => {
  if (saleMultiplier == null || costMultiplier == null || !Number.isFinite(saleMultiplier) || saleMultiplier <= 0) return null
  return (saleMultiplier - costMultiplier) / saleMultiplier
}
const profitMarginFormatter = new Intl.NumberFormat(locale, { style: 'percent', minimumFractionDigits: 2, maximumFractionDigits: 2 })
const formatProfitMargin = (value: number | null): string => value == null || !Number.isFinite(value)
  ? t('admin.groupRates.common.placeholder') : profitMarginFormatter.format(value)
const profitMarginClass = (value: number | null): string => {
  if (value == null || !Number.isFinite(value)) return 'text-muted-foreground'
  if (value < 0) return 'text-destructive'
  if (value === 0) return 'text-warning'
  return 'text-emerald-600 dark:text-emerald-400'
}
const groupEditorProfit = (id: string) => {
  const group = ownGroupRatesState.value === 'ready' ? ownGroupRatesById.value.get(id) : undefined
  const multiplier = group?.multiplier
  const cost = groupEditingRate.value?.currentMultiplier ?? null
  let reason = ''
  if (ownGroupRatesState.value === 'loading') reason = '分组倍率读取中，请稍候'
  else if (ownGroupRatesState.value !== 'ready') reason = ownGroupRatesError.value || '分组倍率暂时无法读取，请点‘刷新数据’重试'
  else if (!group || multiplier == null || !Number.isFinite(multiplier)) reason = '主站没有返回这个分组的倍率，请检查主站分组后点‘刷新数据’'
  else if (multiplier <= 0) reason = '分组倍率需要大于零才能估算利润率，请检查主站分组倍率'
  else if (cost == null || !Number.isFinite(cost)) reason = '当前成本倍率缺失，请到上游管理同步后点‘刷新数据’'
  return { multiplier: multiplier != null && Number.isFinite(multiplier) ? multiplier.toFixed(2) : '—', margin: reason ? null : calculateProfitMargin(multiplier, cost), reason }
}
// 配置对接弹窗：直接用分组选项里已显示的倍率和本上游分组的成本倍率，公式与列表相同。
const connectGroupProfit = (multiplier: number) => {
  const cost = connectingRate.value?.currentMultiplier ?? null
  let reason = ''
  if (!Number.isFinite(multiplier) || multiplier <= 0) reason = '这个分组的倍率不大于零（主站没有返回倍率时也按 0 显示），无法估算利润率，请到主站检查该分组倍率'
  else if (cost == null || !Number.isFinite(cost)) reason = '上方“上游倍率”缺失，无法估算利润率，请到上游管理同步后点‘刷新数据’'
  return { margin: reason ? null : calculateProfitMargin(multiplier, cost), reason }
}
type OwnGroupCellLine = { accountIds: string[]; key: string; id: string; name: string; title: string; value: string; valueTone: 'number' | 'muted'; suffix: string; profitMargin: number | null }
type OwnGroupCells = { kind: 'unknown' | 'blank'; lines: OwnGroupCellLine[] } | { kind: 'lines'; lines: OwnGroupCellLine[] }
const ownGroupCells = (rate: GroupRate): OwnGroupCells => {
  if (!connectionDataKnown.value) return { kind: 'unknown', lines: [] }
  const connections = realConnectionsForRate(rate).filter(c => !c.status || c.status === 'active')
  if (!connections.length) return { kind: 'blank', lines: [] }
  const groups = new Map<string, { id: string; name: string; accountIds: Set<string> }>()
  for (const connection of connections) {
    const ids = Array.isArray(connection.ownGroupIds) ? connection.ownGroupIds : []
    const names = Array.isArray(connection.ownGroupNames) ? connection.ownGroupNames : []
    for (let i = 0; i < Math.max(ids.length, names.length); i++) {
      const id = (ids[i] ?? '').trim(), name = (names[i] ?? '').trim()
      if (!id && !name) continue
      const key = id ? `id:${id}` : `name:${name}`
      if (!groups.has(key)) groups.set(key, { id, name, accountIds: new Set() })
      const accountId = connection.adminAccountId?.trim()
      if (accountId) groups.get(key)!.accountIds.add(accountId)
    }
  }
  if (!groups.size) return { kind: 'lines', lines: [{ accountIds: [], key: 'missing', id: '', name: '对接记录里没有主站分组', title: '对接记录里没有主站分组', value: '', valueTone: 'muted', suffix: '', profitMargin: null }] }
  const lines = Array.from(groups, ([key, group]): OwnGroupCellLine => {
    const live = ownGroupRatesState.value === 'ready' && group.id ? ownGroupRatesById.value.get(group.id) : undefined
    const name = live ? live.name : group.name || `分组编号 ${group.id}`
    let value: string, valueTone: 'number' | 'muted' = 'muted', suffix = ''
    if (ownGroupRatesState.value === 'loading') value = '读取中'
    else if (ownGroupRatesState.value !== 'ready') value = '暂时读不到'
    else if (!group.id) value = '对接记录没有分组编号'
    else if (!live) value = '读取时主站没有这个分组'
    else {
      value = live.multiplier === null ? '主站未返回倍率' : formatMultiplier(live.multiplier)
      if (live.multiplier !== null) valueTone = 'number'
      const status = live.status.trim().toLowerCase()
      if (status && status !== 'active') suffix = '（已停用）'
    }
    const profitMargin = live ? calculateProfitMargin(live.multiplier, rate.currentMultiplier) : null
    return { accountIds: [...group.accountIds].sort(), key, id: group.id, name, title: name, value, valueTone, suffix, profitMargin }
  })
  lines.sort((a, b) => a.name.localeCompare(b.name) || a.id.localeCompare(b.id))
  return { kind: 'lines', lines }
}

const isPricingMapped = (rate: GroupRate): boolean => rate.pricingMapped ?? mappedOwnGroupsForRate(rate).length > 0

const groupRefsForPage = (): ScopedGroupRef[] => Array.from(new Map(rates.value.map(rate => {
  const ref = { siteId: rate.siteId, groupId: rate.groupId || '', groupName: rate.groupName }
  return [JSON.stringify(ref), ref]
})).values())
const frozenScope = (): Omit<ScopedCheckRequest, 'mode'> => ({ workspaceAdminAccountId: currentAccount.value?.id ?? '', ...(siteFilter.value ? { siteId: siteFilter.value } : { groupRefs: groupRefsForPage() }) })
const connectionMatchesScope = (connection: RealConnection, scope = lastCheckScope): boolean => Boolean(scope && (scope.workspaceWide || (scope.siteId ? connection.upstreamSiteId === scope.siteId : scope.groupRefs?.some(ref => connection.upstreamSiteId === ref.siteId && ((Boolean(connection.upstreamGroupId && ref.groupId) && connection.upstreamGroupId === ref.groupId) || ((!connection.upstreamGroupId || !ref.groupId) && connection.upstreamGroupName === ref.groupName))))))
const applicableConnection = (connection: RealConnection) => Boolean(connection.adminAccountId?.trim() && (!connection.adminPlatform || connection.adminPlatform === 'sub2api'))
type SiteMenuHealthItem = { key: string; label: string; groupId: string; groupName: string; accountIds: string[]; disabledReason: string }
const siteMenuNavigating = ref(false)
const siteMenuConnectionMatches = (c: RealConnection, id: string, groupId: string, groupName: string) =>
  c.adminAccountId?.trim() === id && applicableConnection(c) && (!c.status || c.status === 'active') &&
  (checkRequestPending.value || !unconfirmedIds.value.has(c.id)) && !changedIds.value.has(c.id) &&
  (groupId ? c.ownGroupIds?.includes(groupId) : c.ownGroupNames?.includes(groupName))
const siteMenuHealthItems = computed<SiteMenuHealthItem[]>(() => {
  const rate = siteMenuRate.value
  if (!rate) return []
  const cells = ownGroupCells(rate)
  let disabledReason = ''
  if (cells.kind === 'unknown') disabledReason = '对接资料还没读到，请点‘刷新数据’后再试。'
  else if (isMainAccountMissing(rate)) disabledReason = '旧对接尚未清理完成，原记录不会用于日常调度。请稍后重新核对。'
  else if (cells.kind === 'blank') disabledReason = rate.deleted
    ? '这个上游分组已删除，也没有对接主站账号，分组健康里没有可查看的内容。'
    : '这个上游分组还没对接主站账号，分组健康里没有它；需要时点右侧‘配置对接’。'
  else if (cells.lines.length === 1 && cells.lines[0]?.key === 'missing') disabledReason = realConnectionsForRate(rate).some(conn => canEditMainSiteGroups(rate, conn))
    ? '对接记录里没有主站分组，无法定位；可点右侧‘修改主站分组’补上。'
    : '对接记录里没有主站分组，无法直接定位；请到分组健康，在左侧搜索框输入这个主站账号的名称查找。'
  if (disabledReason) return [{ key: 'disabled', label: '去分组健康', groupId: '', groupName: '', accountIds: [], disabledReason }]
  return cells.lines.map(line => {
    const ids = adminPlatform.value === 'sub2api' ? line.accountIds.filter(id => realConnectionsForRate(rate).some(c => siteMenuConnectionMatches(c, id, line.id, line.name))) : line.accountIds
    return { key: line.key, label: `去分组健康：${line.name}`, groupId: line.id, groupName: line.name, accountIds: ids, disabledReason: adminPlatform.value === 'sub2api' && !ids.length ? '这个账号的对接状态尚未确认，不能去分组健康，请点击刷新数据核对；清理完成后可正常配置对接。' : '' }
  })
})
const siteMenuWebsite = computed(() => {
  const site = upstreamSiteOptions.value.find(site => site.id === siteMenuRate.value?.siteId)
  const unavailable = (disabledReason: string) => ({ href: '', host: '', disabledReason })
  if (!site) return unavailable(siteOptionsError.value || '网站资料里没有这个网站，可能还在读取，或已在上游管理删除。请稍后点‘刷新数据’；仍没有时到上游管理检查。')
  return upstreamWebsiteLink(site)
})
const goToHealthGroup = async (item: SiteMenuHealthItem) => {
  if (item.disabledReason || siteMenuNavigating.value) return
  const rate = siteMenuRate.value
  const workspace = currentAccount.value?.id || ''
  const generation = pageGeneration
  const current = () => pageIsMounted && workspace === currentAccount.value?.id && generation === pageGeneration && siteMenuRate.value === rate
  let accountIds = item.accountIds
  if (adminPlatform.value === 'sub2api' && rate) {
    siteMenuNavigating.value = true
    try {
      const latest = await listScopedRealConnections({ workspaceAdminAccountId: workspace, groupRefs: [{ siteId: rate.siteId, groupId: rate.groupId || '', groupName: rate.groupName }] })
      if (!current()) return
      const before = realConnectionsForRate(rate)
      accountIds = accountIds.filter(id => latest.items.some(c => siteMenuConnectionMatches(c, id, item.groupId, item.groupName) && before.some(old => sameConnectionIdentity(old, c))))
      if (!accountIds.length) {
        closeSiteMenu()
        connectionCheckError.value = '对接已变化，无法按旧资料去分组健康；请核对主站账号，清理完成后可正常配置对接。'
        await loadLocalPage({ generation })
        return
      }
    } catch (error) {
      if (current()) { connectionCheckError.value = `去分组健康前无法读取最新对接：${displayCause(error)}；没有跳转，请点击刷新数据重试。`; closeSiteMenu() }
      return
    } finally { siteMenuNavigating.value = false }
  }
  if (rate && !current()) return
  closeSiteMenu()
  void router.push({ name: 'AdminConnectionHealth', query: {
    focusGroupId: item.groupId || undefined,
    focusGroupName: item.groupName || undefined,
    focusAccountIds: accountIds.join(',') || undefined,
    focusWorkspace: workspace || undefined,
  } })
}
watch(rates, () => closeSiteMenu())

const connectionOperationBlocked = (connection?: RealConnection): boolean => {
  if (!connectionDataKnown.value) return true
  if (!connection || !connectionMatchesScope(connection)) return false
  if (unconfirmedIds.value.has(connection.id) || changedIds.value.has(connection.id)) return true
  const frozen = checkIdentities.get(connection.id)
  const unchanged = frozen && sameConnectionIdentity(frozen, connection) && frozen.status === connection.status
  if (skippedIds.value.has(connection.id)) return !unchanged
  if (!applicableConnection(connection)) return false
  return isCheckingConnections.value || !confirmedIds.value.has(connection.id) || !unchanged
}
const operationBlockedReason = '这个账号正在检查或本次未能确认，暂时不能导入、解绑或修改主站分组；请等待检查结束，或点击刷新完成核对。'
// The backend trims the group name with Go strings.TrimSpace before matching by
// name, so such a row could update another group. Same character set as
// utils/questionAnswers.ts; JavaScript trim() misses U+0085.
const goTrimSpaceEdge = /^[\t-\r \u0085\u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000]|[\t-\r \u0085\u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000]$/
const typeEditBlocked = (rate: GroupRate): boolean => goTrimSpaceEdge.test(rate.groupName)
const typeEditBlockedReason = '这个分组的名字首尾带空白字符，暂时不能修改分类，请先保留现有分类；这项限制不影响倍率同步，也不会修改主站。'
const clearCheckState = () => {
  lastCheckScope = null
  checkIdentities.clear()
  confirmedIds.value = new Set()
  unconfirmedIds.value = new Set()
  changedIds.value = new Set()
  skippedIds.value = new Set()
  checkSummary.value = ''
  connectionCheckError.value = ''
}
const invalidatePage = (clear = false) => {
  pageGeneration++
  pageController?.abort()
  checkController?.abort()
  if (isCheckingConnections.value) {
    unconfirmedIds.value = new Set([...unconfirmedIds.value, ...realConnectionsData.value.filter(connection => applicableConnection(connection) && connectionMatchesScope(connection)).map(connection => connection.id)])
  }
  isCheckingConnections.value = false
  checkRequestPending.value = false
  attentionCheckingSite.value = ''
  if (clear) clearCheckState()
  return pageGeneration
}
const loadLocalPage = async (options: { generation?: number; focus?: boolean; isCurrent?: () => boolean } = {}): Promise<boolean> => {
  const generation = options.generation ?? invalidatePage()
  const workspace = currentAccount.value?.id ?? ''
  if (!workspace) { showMissingWorkspace(); return false }
  const controller = new AbortController()
  pageController?.abort()
  pageController = controller
  const isCurrent = () => pageIsMounted && !controller.signal.aborted && generation === pageGeneration && workspace === (currentAccount.value?.id ?? '') && (options.isCurrent?.() ?? true)
  try {
    const response = await loadRates(isCurrent, { workspaceAdminAccountId: workspace, siteId: siteFilter.value, signal: controller.signal,
      ...(options.focus ? { focusGroupId: pendingFocusGroupId.value, focusGroup: pendingFocusGroup.value } : {}) }, false)
    if (!response || !isCurrent()) return false
    if (response.workspaceAdminAccountId !== workspace) throw new Error('倍率返回的工作区已变化，请刷新页面')
    isLoading.value = true
    try {
      const connections = await listScopedRealConnections({ workspaceAdminAccountId: workspace, groupRefs: response.items.map(rate => ({ siteId: rate.siteId, groupId: rate.groupId || '', groupName: rate.groupName })) }, controller.signal)
      if (!isCurrent()) return false
      revokeChangedPermissions(connections.items)
      applyRates(response)
      realConnectionsData.value = connections.items
      connectionDataKnown.value = true
      connectionDataError.value = ''
    } catch (error) {
      if (!isCurrent()) return false
      applyRates(response)
      connectionDataKnown.value = false
      connectionDataError.value = `倍率已加载，但本页对接资料暂时无法读取：${displayCause(error)}。当前不会显示导入或解绑按钮，请点击刷新重试；本次没有执行账号操作。`
      return false
    }
    if (options.focus) await consumeRouteFocus(response.focusFound)
    return isCurrent()
  } catch (error) {
    if (isCurrent()) errorKey.value = displayCause(error)
    return false
  } finally { if (isCurrent()) isLoading.value = false }
}
const sameConnectionIdentity = (before: RealConnection, after: RealConnection) => before.id === after.id && before.adminAccountId === after.adminAccountId && before.upstreamSiteId === after.upstreamSiteId && before.upstreamGroupId === after.upstreamGroupId && before.upstreamGroupName === after.upstreamGroupName && (before.adminPlatform || '') === (after.adminPlatform || '')
const revokeChangedPermissions = (connections: RealConnection[], additionalConfirmedIds: readonly string[] = []) => {
  const current = new Map(connections.map(connection => [connection.id, connection]))
  const changed = new Set(changedIds.value)
  for (const id of new Set([...confirmedIds.value, ...skippedIds.value, ...additionalConfirmedIds])) {
    const latest = current.get(id)
    if (!latest) continue
    const frozen = checkIdentities.get(id)
    if (frozen && sameConnectionIdentity(frozen, latest) && frozen.status === latest.status) continue
    confirmedIds.value.delete(id)
    skippedIds.value.delete(id)
    changed.add(id)
  }
  if (changed.size !== changedIds.value.size) {
    changedIds.value = changed
    connectionCheckError.value = `${connectionCheckError.value ? connectionCheckError.value + ' ' : ''}账号的关联资料在检查后发生变化，旧结果没有确认最新资料；请点击刷新重新核对。`
  }
}
const runScopedCheck = async (mode: 'automatic' | 'manual', scope: Omit<ScopedCheckRequest, 'mode'>, before: RealConnection[], generation = pageGeneration) => {
  if (generation !== pageGeneration || !pageIsMounted || isAnyDialogOpen.value) return
  const workspace = scope.workspaceAdminAccountId
  if (!workspace || workspace !== (currentAccount.value?.id ?? '')) return
  const controller = new AbortController()
  checkController?.abort()
  checkController = controller
  const isCurrent = () => pageIsMounted && generation === pageGeneration && workspace === (currentAccount.value?.id ?? '') && !controller.signal.aborted
  lastCheckScope = scope
  checkIdentities = new Map(before.map(connection => [connection.id, { ...connection }]))
  confirmedIds.value = new Set()
  skippedIds.value = new Set()
  changedIds.value = new Set()
  unconfirmedIds.value = new Set(before.filter(connection => applicableConnection(connection) && connectionMatchesScope(connection, scope)).map(connection => connection.id))
  isCheckingConnections.value = true
  connectionCheckError.value = ''
  checkSummary.value = ''
  let result: ScopedCheckResult | undefined
  let failure = ''
  checkRequestPending.value = true
  try { result = await checkScopedRealConnections({ ...scope, mode }, controller.signal) }
  catch (error) {
    if (!isCurrent()) return
    if (error instanceof ScopedCheckApiError) { result = error.result; failure = [displayCause(error), error.detail, error.next].filter(Boolean).join('；') }
    else failure = `账号检查结果暂时无法取得：${displayCause(error)}；仍保留上次状态，请点击刷新重试，并检查Hub后端检查记录。`
  }
  if (!isCurrent()) return
  checkRequestPending.value = false
  if (result) {
    unconfirmedIds.value = new Set(result.unconfirmedConnectionIds)
    changedIds.value = new Set(result.changedConnectionIds)
    skippedIds.value = new Set(result.skippedConnectionIds)
  }
  const reread = await loadLocalPage({ generation })
  if (!isCurrent()) return
  if (reread && result) {
    const previous = new Map(before.map(connection => [connection.id, connection]))
    const current = new Map(realConnectionsData.value.map(connection => [connection.id, connection]))
    const confirmed = new Set<string>()
    let confirmedCount = result.confirmedConnectionIds.length
    const changed = new Set([...result.changedConnectionIds, ...changedIds.value])
    for (const id of result.confirmedConnectionIds) {
      const original = previous.get(id), latest = current.get(id)
      // Off-page backend confirmations count for this batch, but cannot
      // authorize a row that has no matching public before/after identity.
      if (!latest) continue
      if (result.cleanedConnectionIds?.includes(id)) { changed.add(id); confirmedCount--; continue }
      if (original && sameConnectionIdentity(original, latest) && latest.status === result.confirmedStatuses[id]) { confirmed.add(id); checkIdentities.set(id, { ...original, status: latest.status }) }
      else { changed.add(id); confirmedCount-- }
    }
    const known = new Set([...result.confirmedConnectionIds, ...result.unconfirmedConnectionIds, ...result.changedConnectionIds, ...result.skippedConnectionIds])
    const fresh = realConnectionsData.value.filter(connection => applicableConnection(connection) && connectionMatchesScope(connection, scope) && !known.has(connection.id))
    unconfirmedIds.value = new Set([...result.unconfirmedConnectionIds, ...fresh.map(connection => connection.id)])
    confirmedIds.value = confirmed
    changedIds.value = changed
    checkSummary.value = `本次确认${confirmedCount}条账号对接记录，${unconfirmedIds.value.size + changed.size}条仍显示上次状态。标签数量按本地保存结果统计，不代表所有账号刚刚检查过；未确认的账号可点击刷新重试。` + (skippedIds.value.size ? ` ${skippedIds.value.size}条记录不适用本次检查，保持原来的操作方式。` : '') + (fresh.length ? ` 本页有${fresh.length}条新出现的对接记录尚未检查，请点击刷新核对。` : '') + (changed.size ? ` ${changed.size}条关联资料在检查期间发生变化，本次结果没有覆盖它；请刷新查看最新记录。` : '')
    if (mode === 'manual' && result.cleanedConnectionIds !== undefined) {
      checkSummary.value = accountInventorySummary(result) + (fresh.length ? ` 本页有${fresh.length}条新出现的对接记录尚未检查，请点击刷新核对。` : '') + (changed.size ? ` ${changed.size}条关联资料在检查期间发生变化，请刷新查看最新记录。` : '')
      if (result.cleanedConnectionIds.length) { hasLoadedMappingOptions.value = false; mySiteMappings.value = [] }
    }
  } else if (!reread) {
    if (result) unconfirmedIds.value = new Set([...unconfirmedIds.value, ...result.confirmedConnectionIds.filter(id => !result?.cleanedConnectionIds?.includes(id))])
    if (result?.cleanedConnectionIds !== undefined) {
      checkSummary.value = accountInventorySummary(result)
      failure = [failure, result.cleanedConnectionIds.length ? '本次清理结果已保存，但页面未取得最新资料，请刷新。' : '页面未取得最新资料，请刷新。'].filter(Boolean).join('；')
    }
    failure = `${failure ? failure + '；' : ''}账号检查已完成，但最新对接状态暂时无法读取：${connectionDataError.value || (errorKey.value ? displayCause(new Error(errorKey.value)) : '原因无法确认，请查看Hub后端读取记录')}；请刷新，本次未执行导入或解绑。`
  } else checkSummary.value = `本次确认0条账号对接记录，${unconfirmedIds.value.size}条仍显示上次状态。标签数量按本地保存结果统计，不代表所有账号刚刚检查过；未确认的账号可点击刷新重试。`
  connectionCheckError.value = [failure, ...(result?.issues.map(issue => connectionCheckIssueText(issue, before)) ?? [])].filter(Boolean).join(' ')
  isCheckingConnections.value = false
  if (!reread || result?.storageUncertain) return
  const pending = confirmedMissingConnectionIds(result?.confirmedStatuses, changedIds.value).filter(id => !result?.cleanedConnectionIds?.includes(id))
  return { pending, hasCleanupResult: result?.cleanedConnectionIds !== undefined, needsAttentionRefresh: pending.length > 0 || !!result?.cleanedConnectionIds?.length }
}
const enterPage = async () => {
  const generation = invalidatePage(true)
  // A new scope cannot inherit old rows or their connection-read permission.
  connectionDataKnown.value = false
  connectionDataError.value = ''
  realConnectionsData.value = []
  rates.value = []
  page.value = 1
  if (!currentAccount.value?.id) { showMissingWorkspace(); return }
  if (ownGroupRatesWorkspace !== (currentAccount.value?.id ?? '')) void loadOwnGroupRates()
  void loadUpstreamSiteOptions()
  loadAccountConsumption()
  void loadAttention()
  if (await loadLocalPage({ generation, focus: Boolean(pendingFocusGroup.value || pendingFocusGroupId.value) })) {
    const scope = frozenScope()
    const before = realConnectionsData.value.map(connection => ({ ...connection }))
    void runScopedCheck('automatic', scope, before, generation)
  }
}
const checkThenLoadRates = async () => {
  if (isCheckingConnections.value || isAnyDialogOpen.value) return
  if (!currentAccount.value?.id) { showMissingWorkspace(); return }
  void loadOwnGroupRates()
  const scope = frozenScope()
  const before = realConnectionsData.value.map(connection => ({ ...connection }))
  const generation = invalidatePage(true)
  // Freeze before rereading: reordered/shrunk pages must not replace this batch.
  lastCheckScope = scope
  isCheckingConnections.value = true
  void loadUpstreamSiteOptions()
  loadAccountConsumption()
  const loaded = await loadLocalPage({ generation })
  if (generation !== pageGeneration || !pageIsMounted) return
  isCheckingConnections.value = false
  if (loaded) {
    const confirmedMissing = await runScopedCheck('manual', scope, before, generation)
    if (generation !== pageGeneration || !pageIsMounted) return
    if (confirmedMissing?.hasCleanupResult) {
      // The committed result describes this check, even if the subsequent
      // attention read fails or finds newer data. Healthy refreshes need no
      // additional attention request.
      if (!confirmedMissing.needsAttentionRefresh) return
      const isCurrent = () => generation === pageGeneration && pageIsMounted
      isCheckingConnections.value = true
      try {
        await loadAttention(isCurrent, confirmedMissing.pending, true)
      } finally {
        if (isCurrent()) isCheckingConnections.value = false
      }
    } else if (confirmedMissing?.pending.length) {
      checkSummary.value = ''
      if (attentionExpanded.value) return
      isCheckingConnections.value = true
      try {
        const dailyListUpdated = await loadAttention(undefined, confirmedMissing.pending)
        if (generation !== pageGeneration || !pageIsMounted || !dailyListUpdated) return
        const observed = new Set(attentionItems.value.map(item => item.connection.id))
        const count = confirmedMissing.pending.filter(id => !observed.has(id)).length
        if (count) checkSummary.value = missingCheckSummary(count, true)
      } finally {
        if (generation === pageGeneration && pageIsMounted) isCheckingConnections.value = false
      }
    }
  }
}

const filteredRates = computed(() => {
  if (serverSupportsStatusFilters.value) return rates.value.filter(rate => rate.deleted === (statusFilter.value === 'deleted'))

  const filtered = rates.value.filter(rate => {
    const typeMatch = !typeFilter.value || rate.type === typeFilter.value
    const platformMatch = !platformFilter.value || rate.platform === platformFilter.value
    const siteMatch = !siteFilter.value || rate.siteId === siteFilter.value

    if (statusFilter.value === 'deleted') return rate.deleted && typeMatch && platformMatch && siteMatch

    if (rate.deleted) return false

    const mappedMatch = statusFilter.value === 'all' ||
      (statusFilter.value === 'mapped' && rate.mapped) ||
      (statusFilter.value === 'unmapped' && !rate.mapped)

    return typeMatch && platformMatch && siteMatch && mappedMatch
  })

  return [...filtered].sort((a, b) => {
    switch (sortMode.value) {
      case 'multiplierAsc':
        return (a.currentMultiplier ?? Infinity) - (b.currentMultiplier ?? Infinity)
      case 'multiplierDesc':
        return (b.currentMultiplier ?? -Infinity) - (a.currentMultiplier ?? -Infinity)
      case 'siteNameAsc':
        return a.siteName.localeCompare(b.siteName)
      case 'groupNameAsc':
        return a.groupName.localeCompare(b.groupName)
    }
  })
})
const canGoPrevious = computed(() => page.value > 1 && !isLoading.value)
const canGoNext = computed(() => page.value < totalPages.value && !isLoading.value)

const applyPendingSearch = () => {
  if (pendingSearchValue === null || isAnyDialogOpen.value) return
  search.value = pendingSearchValue
  pendingSearchValue = null
  page.value = 1
  void loadLocalPage()
}
watch(searchQuery, (value) => {
  if (searchDebounceTimer) clearTimeout(searchDebounceTimer)
  pendingSearchValue = value
  if (isAnyDialogOpen.value) return
  searchDebounceTimer = setTimeout(() => {
    searchDebounceTimer = null
    applyPendingSearch()
  }, 300)
})
const hasAnyRateData = computed(() => ['all', 'mapped', 'unmapped', 'deleted'].some(key => statusCounts.value[key as keyof typeof statusCounts.value] > 0))
const hasActiveRateFilters = computed(() => Boolean(
  searchQuery.value.trim() ||
  typeFilter.value ||
  platformFilter.value ||
  siteFilter.value ||
  statusFilter.value !== 'all',
))

watch(isAnyDialogOpen, async (open) => {
  if (open) {
    if (searchDebounceTimer) { clearTimeout(searchDebounceTimer); searchDebounceTimer = null }
    previouslyFocusedElement = document.activeElement as HTMLElement | null
    previousBodyOverflow = document.body.style.overflow
    document.body.style.overflow = 'hidden'
    await nextTick()
    document.querySelector<HTMLElement>('[data-group-rates-dialog] button:not([disabled]), [data-group-rates-dialog] input:not([disabled])')?.focus()
    return
  }
  document.body.style.overflow = previousBodyOverflow
  previouslyFocusedElement?.focus()
  previouslyFocusedElement = null
  if (deferredRouteChange) {
    deferredRouteChange = false
    if (pendingSearchValue !== null) { search.value = pendingSearchValue; pendingSearchValue = null }
    siteFilter.value = queryValue(route.query.siteId)
    pendingFocusGroup.value = queryValue(route.query.focusGroup)
    pendingFocusGroupId.value = queryValue(route.query.focusGroupId)
    void enterPage()
  } else {
    applyPendingSearch()
    if (pageIsMounted && attentionController?.signal.aborted && !attentionLoading.value) void loadAttention()
  }
})

onMounted(async () => {
  document.addEventListener('click', handleSiteMenuClick)
  document.addEventListener('keydown', handleSiteMenuKeydown)
  document.addEventListener('scroll', handleSiteMenuScroll, true)
  window.addEventListener('resize', handleSiteMenuResize)
  document.addEventListener('keydown', handleDialogKeydown)
  document.addEventListener('visibilitychange', onConsumptionVisibilityChange)
  updateSingaporeToday()
  await enterPage()
})

onBeforeUnmount(() => {
  closeSiteMenu()
  document.removeEventListener('click', handleSiteMenuClick)
  document.removeEventListener('keydown', handleSiteMenuKeydown)
  document.removeEventListener('scroll', handleSiteMenuScroll, true)
  window.removeEventListener('resize', handleSiteMenuResize)
  pageIsMounted = false
  resetGroupEditor()
  resetStaleCleanup()
  resetOwnGroupRates()
  invalidatePage(true)
  optionsController?.abort()
  optionsGeneration++
  todayConsumption.reset()
  totalConsumption.reset()
  if (singaporeMidnightTimer) clearTimeout(singaporeMidnightTimer)
  document.removeEventListener('visibilitychange', onConsumptionVisibilityChange)
  invalidateAttention(true)
  disconnectGeneration++
  connectorGeneration++
  if (searchDebounceTimer) clearTimeout(searchDebounceTimer)
  document.removeEventListener('keydown', handleDialogKeydown)
  document.body.style.overflow = previousBodyOverflow
})

const isAdminNewAPI = computed(() => adminPlatform.value === 'newapi')
const needsGroupTypeSelection = computed(() => isC5Import.value || (
  !usingExistingAccount.value &&
  (connectionCapabilities.value?.requiresGroupType ?? (!connectingRate.value?.type && !isAdminNewAPI.value))
) && !connectingRate.value?.type)
const needsChannelTypeSelection = computed(() => !usingExistingAccount.value && (connectionCapabilities.value?.requiresChannelType ?? isAdminNewAPI.value))

// new-api admin：根据自有分组类型过滤可选的渠道类型
// 分组类型已知时只显示对应渠道，未知时显示全部
const filteredChannelTypes = computed(() => {
  const groupType = (connectingRate.value?.type || '').toLowerCase()
  const available = connectionCapabilities.value?.channelTypes?.length
    ? connectionCapabilities.value.channelTypes
    : NEW_API_CHANNEL_TYPES
  const suggestedId = connectionCapabilities.value?.suggestedChannelTypeByGroup?.[groupType]
    ?? LEGACY_NEW_API_CHANNEL_SUGGESTIONS[groupType]
  if (suggestedId) {
    return available.filter(channelType => channelType.id === suggestedId)
  }
  return available
})

const canSubmitConnect = computed(() => {
  if (!isAdminReady.value || !connectingRate.value || connectSubmitLocked.value || connectFormLocked.value) return false
  if (connectOutcome.value === 'failed' && connectFailure.value?.retryAllowed === false) return false
  if (usingExistingKey.value && (isLoadingKeys.value || !upstreamKeys.value.some(key => key.id === selectedKeyId.value))) return false
  if (usingExistingAccount.value) {
    if (isLoadingAdminResources.value || !selectedAdminGroupId.value || !selectedAdminResourceId.value) return false
    if (adminPlatform.value === 'sub2api') {
      return eligibleAdminResources.value.some(item => item.id === selectedAdminResourceId.value) &&
        (verifyByRequest.value || usingExistingKey.value || replaceAdminCredential.value)
    }
    return true
  }
  if (isC5Import.value && connectCatalogBlocked.value) return false
  if (connectOwnGroups.value.length === 0) return false
  if (isC5Import.value && (!currentAccount.value?.id || !isImportAccountPlatform(connectAccountPlatform.value) || connectPriorityError.value || connectConcurrencyError.value ||
    connectOwnGroups.value.some(id => !filteredOwnGroups.value.some(group => group.id === id && canSelectOwnGroup(group))))) return false
  // sub2api admin：分组类型未知时必须手动选择
  if (needsGroupTypeSelection.value && !selectedGroupType.value) return false
  // new-api admin：必须选择渠道类型
  if (needsChannelTypeSelection.value && !selectedChannelType.value) return false
  return true
})

const handleTypeChange = async (event: Event) => {
  const target = event.target as HTMLSelectElement
  clearRateHighlight()
  typeFilter.value = target.value
  page.value = 1
  await loadLocalPage()
}

const formatMultiplier = (value: number | null): string => {
  if (value === null || !Number.isFinite(value)) return t('admin.groupRates.common.placeholder')
  return t('admin.groupRates.format.multiplier', { value: Number(value.toFixed(4)).toString() })
}

const formatDelta = (delta: number | null): string => {
  if (delta === null || !Number.isFinite(delta)) return t('admin.groupRates.common.placeholder')

  const sign = delta > 0 ? '+' : ''
  const deltaValue = `${sign}${Number(delta.toFixed(4)).toString()}`
  return t('admin.groupRates.format.deltaMultiplier', { value: deltaValue })
}

const formatDateTime = (value: string | number | null): string => {
  if (!value) return t('admin.groupRates.common.placeholder')
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return t('admin.groupRates.common.placeholder')
  return new Intl.DateTimeFormat(locale, {
    timeZone: 'Asia/Singapore',
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
  }).format(date)
}

const platformLabel = (platform: string | null): string => {
  if (!platform) return t('admin.groupRates.common.unknown')
  if (platform === 'newapi') return t('admin.groupRates.platforms.newapi')
  if (platform === 'sub2api') return t('admin.groupRates.platforms.sub2api')
  return platform
}

const typeLabel = (type: string | null): string => {
  if (!type) return t('admin.groupRates.common.unknown')
  return type
}

const importPlatformLabel = (platform: string): string => {
  const labelKeys: Record<string, string> = {
    openai: 'groupTypeOpenai', anthropic: 'groupTypeAnthropic', gemini: 'groupTypeGemini', antigravity: 'groupTypeAntigravity', grok: 'groupTypeGrok', kimi: 'groupTypeKimi', zhipu: 'groupTypeZhipu',
    deepseek: 'groupTypeDeepseek', minimax: 'groupTypeMinimax', composite: 'groupTypeComposite',
  }
  const key = labelKeys[platform.trim().toLowerCase()]
  return key ? t(`admin.groupRates.connect.${key}`) : typeLabel(platform)
}

const platformClasses = (platform: string | null): string => {
  if (platform === 'newapi') return 'border-sky-400/30 bg-sky-500/10 text-sky-600 dark:text-sky-300'
  if (platform === 'sub2api') return 'border-violet-400/30 bg-violet-500/10 text-violet-600 dark:text-violet-300'
  return 'border-border/60 bg-surface-elevated text-muted-foreground'
}

const typeClasses = (type: string | null): string => {
  if (!type) return 'border-border/60 bg-surface-elevated text-muted-foreground'

  let hash = 0
  for (const char of type) {
    hash = (hash + char.charCodeAt(0)) % 4
  }

  return [
    'border-emerald-400/30 bg-emerald-500/10 text-emerald-600 dark:text-emerald-300',
    'border-amber-400/30 bg-amber-500/10 text-amber-600 dark:text-amber-300',
    'border-rose-400/30 bg-rose-500/10 text-rose-600 dark:text-rose-300',
    'border-cyan-400/30 bg-cyan-500/10 text-cyan-600 dark:text-cyan-300',
  ][hash]
}

const deltaClasses = (delta: number | null): string => {
  if (delta === null || !Number.isFinite(delta)) return 'bg-surface-elevated text-muted-foreground border-border/50'
  if (delta > 0) return 'bg-red-500/10 text-red-500 border-red-500/20'
  if (delta < 0) return 'bg-emerald-500/10 text-emerald-500 border-emerald-500/20'
  return 'bg-primary/10 text-primary border-primary/20'
}

const historyActionLabel = (rate: GroupRate): string => (
  t('admin.groupRates.actions.viewHistoryForRate', {
    site: rate.siteName,
    group: rate.groupName,
    delta: formatDelta(rate.delta),
  })
)

const openHistory = async (rate: GroupRate) => {
  invalidatePage()
  invalidateAttention()
  selectedRate.value = rate
  isHistoryOpen.value = true
  await loadHistory({
    siteId: rate.siteId,
    groupId: rate.groupId,
    groupName: rate.groupId || rate.groupName,
    platform: rate.platform,
  })
}

const closeHistory = () => {
  isHistoryOpen.value = false
  selectedRate.value = null
}

const openTypeEditor = (rate: GroupRate) => {
  if (typeEditBlocked(rate)) return
  invalidatePage()
  invalidateAttention()
  editingRate.value = rate
  editTypeValue.value = rate.type ?? ''
}

const closeTypeEditor = () => {
  editingRate.value = null
  editTypeValue.value = ''
}

const openConnector = async (rate: GroupRate, verify = false) => {
  if (rate.deleted || !connectionDataKnown.value || realConnectionsForRate(rate).some(connectionOperationBlocked) || (realConnectionsForRate(rate).length && !canAppendAccount(rate)) || (verify && adminPlatform.value !== 'sub2api') || isCheckingConnections.value || isAnyDialogOpen.value) return
  invalidatePage()
  invalidateAttention()
  connectorGeneration++
  connectOutcome.value = 'editing'
  connectSubmitLocked.value = false
  connectResult.value = null
  connectFailure.value = null
  realConnectError.value = ''
  upstreamKeysError.value = ''
  adminResourcesError.value = ''
  connectRefreshError.value = ''
  connectGroupSelectionNotice.value = ''
  resetImportSettings()
  verifyByRequest.value = verify
  connectingRate.value = rate
  connectOwnGroups.value = []
  connectMode.value = 'real'
  connectKeyMode.value = 'new'
  connectAccountMode.value = verify ? 'existing' : 'new'
  replaceAdminCredential.value = false
  selectedGroupType.value = defaultConnectPlatform.value
  selectedChannelType.value = 0
  addToPricingMapping.value = !verify
  connectOperationId.value = globalThis.crypto?.randomUUID?.() ?? `${Date.now()}-${Math.random().toString(36).slice(2)}`
  const generation = connectorGeneration
  const workspace = currentAccount.value?.id
  const isCurrent = () => pageIsMounted && generation === connectorGeneration && workspace === currentAccount.value?.id
  try { await loadMySiteMappingData(false, isCurrent) } catch (error) {
    if (isCurrent()) {
      const detail = error instanceof Error ? error as Error & { detail?: string; next?: string } : undefined
      const knownCause = detail?.message && detail.message !== 'admin.mySites.errors.request' && te(detail.message) ? t(detail.message) : ''
      realConnectError.value = [t('admin.groupRates.connect.importSettings.loadFailed'), safeScopedErrorText(detail?.detail) || knownCause, safeScopedErrorText(detail?.next)].filter(Boolean).join(' ')
    }
  }
}

const isActiveResourceStatus = (status: string): boolean => ['1', 'active', 'enabled'].includes(status.toLowerCase())

const resourceStatusLabel = (status: string): string => (
  isActiveResourceStatus(status)
    ? t('admin.groupRates.connect.resourceActive')
    : t('admin.groupRates.connect.resourceInactive')
)

const adminResourceTypeLabel = (resource: AdminResourceOption): string => {
  if (adminPlatform.value === 'newapi') {
    const channelType = NEW_API_CHANNEL_TYPES.find(item => item.id === Number(resource.type))
    if (channelType) return channelType.name
  }
  return resource.platform || resource.type || t('admin.groupRates.common.unknown')
}

const closeConnector = () => {
  if (connectSubmitLocked.value || connectOutcome.value === 'submitting') return
  connectorGeneration++
  verifyByRequest.value = false
  connectingRate.value = null
  connectOwnGroups.value = []
  connectMode.value = 'real'
  connectKeyMode.value = 'new'
  connectAccountMode.value = 'new'
  replaceAdminCredential.value = false
  realConnectError.value = ''
  selectedGroupType.value = ''
  selectedChannelType.value = 0
  upstreamKeys.value = []
  upstreamKeysError.value = ''
  selectedKeyId.value = ''
  isLoadingKeys.value = false
  selectedAdminGroupId.value = ''
  adminResources.value = []
  adminResourcesError.value = ''
  selectedAdminResourceId.value = ''
  isLoadingAdminResources.value = false
  addToPricingMapping.value = true
  connectOperationId.value = ''
  connectResult.value = null
  connectFailure.value = null
  connectRefreshError.value = ''
  connectOutcome.value = 'editing'
}

const setConnectMode = async (mode: 'real' | 'bind') => {
  if (connectFormLocked.value || mode === connectMode.value) return
  connectorGeneration++
  isLoadingKeys.value = false
  isLoadingAdminResources.value = false
  upstreamKeysError.value = ''
  adminResourcesError.value = ''
  resetImportSettings()
  connectResult.value = null
  connectFailure.value = null
  connectRefreshError.value = ''
  connectOutcome.value = 'editing'
  connectMode.value = mode
  connectOwnGroups.value = []
  selectedGroupType.value = defaultConnectPlatform.value
  selectedChannelType.value = 0
  selectedKeyId.value = ''
  selectedAdminGroupId.value = ''
  selectedAdminResourceId.value = ''
  adminResources.value = []
  realConnectError.value = ''
  if (mode === 'bind' && connectingRate.value) {
    await loadUpstreamKeys(connectingRate.value)
  }
}

const setConnectKeyMode = async (mode: 'new' | 'existing') => {
  if (connectFormLocked.value || connectKeyMode.value === mode) return
  connectKeyMode.value = mode
  upstreamKeyReadGeneration++
  isLoadingKeys.value = false
  upstreamKeys.value = []
  upstreamKeysError.value = ''
  selectedKeyId.value = ''
  if (hasLoadedMappingOptions.value && connectFailure.value?.retryAllowed !== false) realConnectError.value = ''
  if (mode === 'existing' && connectingRate.value) await loadUpstreamKeys(connectingRate.value)
}
const setConnectAccountMode = (mode: 'new' | 'existing') => {
  if (connectFormLocked.value || connectAccountMode.value === mode) return
  connectAccountMode.value = mode
  adminResourceReadGeneration++
  isLoadingAdminResources.value = false
  selectedAdminGroupId.value = ''
  selectedAdminResourceId.value = ''
  adminResources.value = []
  adminResourcesError.value = ''
  replaceAdminCredential.value = false
  if (hasLoadedMappingOptions.value && connectFailure.value?.retryAllowed !== false) realConnectError.value = ''
}

const loadAdminResourcesForGroup = async (groupId: string) => {
  if (connectFormLocked.value) return
  const readGeneration = ++adminResourceReadGeneration
  selectedAdminGroupId.value = groupId
  selectedAdminResourceId.value = ''
  adminResources.value = []
  adminResourcesError.value = ''
  if (!groupId) { isLoadingAdminResources.value = false; return }
  const generation = connectorGeneration
  const workspace = currentAccount.value?.id
  const isCurrent = () => pageIsMounted && generation === connectorGeneration && workspace === currentAccount.value?.id && selectedAdminGroupId.value === groupId && readGeneration === adminResourceReadGeneration && usingExistingAccount.value
  isLoadingAdminResources.value = true
  try {
    const resources = await listAdminResources(groupId)
    if (isCurrent()) adminResources.value = resources
  } catch (error) {
    if (isCurrent()) {
      adminResources.value = []
      adminResourcesError.value = selectionReadErrorText(error, t('admin.groupRates.connect.adminResourcesFailed'))
    }
  } finally {
    if (isCurrent()) isLoadingAdminResources.value = false
  }
}

const handleAdminGroupChange = (event: Event) => {
  void loadAdminResourcesForGroup((event.target as HTMLSelectElement).value)
}

const submitTypeEditor = async () => {
  if (!editingRate.value) return
  await saveType(editingRate.value, editTypeValue.value.trim(), async () => { clearCheckState(); await loadLocalPage() })
  closeTypeEditor()
}

const loadMySiteMappingData = async (force = false, isCurrent: () => boolean = () => true) => {
  if (hasLoadedMappingOptions.value && !force) return
  isActionLoading.value = true
  try {
    const options = await getMySiteMappingOptions()
    if (!isCurrent()) return
    ownGroups.value = options.ownGroups
    mySiteMappings.value = options.mappings ?? []
    connectionCapabilities.value = options.connectionCapabilities ?? null
    hasLoadedMappingOptions.value = true
  } finally {
    if (isCurrent() && !connectSubmitLocked.value) isActionLoading.value = false
  }
}

const toggleOwnGroup = (groupId: string) => {
  if (connectFormLocked.value || !filteredOwnGroups.value.some(group => group.id === groupId && canSelectOwnGroup(group))) return
  const index = connectOwnGroups.value.indexOf(groupId)
  if (index === -1) {
    connectOwnGroups.value = [...connectOwnGroups.value, groupId]
  } else {
    connectOwnGroups.value = connectOwnGroups.value.filter(id => id !== groupId)
  }
}

const submitConnector = async () => {
  if (!connectingRate.value || !canSubmitConnect.value) return

  if (adminPlatform.value !== 'sub2api' && connectMode.value === 'bind') {
    await submitBind()
  } else {
    await submitRealConnect()
  }
}

const realConnectError = ref('')

const managedResourceErrorMessage = (error: unknown, fallbackKey: string, connection?: RealConnection): string => {
  const key = error instanceof Error ? error.message : ''
  let message = te(key) ? t(key) : t(fallbackKey)
  if (['admin.mySites.errors.resourcesPendingVerification', 'admin.mySites.errors.accountCreationPendingVerification', 'admin.mySites.errors.compensationPendingVerification', 'admin.mySites.errors.upstreamKeyCleanupPendingVerification'].includes(key) && error instanceof Error) {
    const retained = error as Error & { reason?: string; groupId?: string; groupName?: string; adminResourceId?: string; upstreamKeyId?: string }
    if (retained.reason && retained.reason !== key && te(retained.reason)) message += ` ${t(retained.reason)}`
    if (retained.groupId || retained.groupName) message += ` ${t('admin.mySites.errors.blockingGroup', { groupName: retained.groupName || '—', groupId: retained.groupId || '—' })}`
    const name = connection && retained.adminResourceId && retained.adminResourceId === connection.adminAccountId ? connection.adminAccountName : undefined
    message += ` ${t('admin.mySites.errors.retainedResources', { accountName: labeledAccountName(name), adminResourceId: retained.adminResourceId || '—', upstreamKeyId: retained.upstreamKeyId || '—' })}`
  }
  return message
}

const refreshAfterMutation = async (isCurrent: () => boolean = () => true, confirmRefresh = false, localOnly = false): Promise<boolean> => {
  if (!isCurrent()) return false
  if (localOnly) { hasLoadedMappingOptions.value = false; mySiteMappings.value = [] }
  if (!localOnly) void loadOwnGroupRates()
  const generation = invalidatePage()
  invalidateAttention()
  try {
    clearCheckState()
    const [connectionsLoaded] = await Promise.all([loadLocalPage({ generation, isCurrent }), localOnly ? Promise.resolve() : loadMySiteMappingData(true, isCurrent), loadAttention(isCurrent)])
    if (!isCurrent()) return false
    // Closing a dialog can resume a search or a new website. That active read
    // owns the page; the deliberately replaced old read has no failure to report.
    if (generation !== pageGeneration) return true
    if (confirmRefresh && (!connectionsLoaded || errorKey.value)) throw new Error('refresh')
    return true
  } catch {
    if (!isCurrent()) return false
    if (generation !== pageGeneration) return true
    errorKey.value = 'admin.groupRates.errors.refreshFailed'
    return false
  }
}

const handlePlatformChange = async (event: Event) => {
  const target = event.target as HTMLSelectElement
  clearRateHighlight()
  platformFilter.value = target.value
  page.value = 1
  await loadLocalPage()
}

const handleSiteChange = async (event: Event) => {
  if (isAnyDialogOpen.value) return
  const target = event.target as HTMLSelectElement
  const previousSite = queryValue(route.query.siteId)
  if (target.value === previousSite) return
  clearRateHighlight()
  const query = { ...route.query }
  if (target.value) query.siteId = target.value
  else delete query.siteId
  delete query.focusGroup
  delete query.focusGroupId
  await router.replace({ query })
}
watch(() => routeScopeKey(), (key) => {
  if (key === consumedFocusRoute) { consumedFocusRoute = ''; return }
  if (isAnyDialogOpen.value) { deferredRouteChange = true; return }
  siteFilter.value = queryValue(route.query.siteId)
  pendingFocusGroup.value = queryValue(route.query.focusGroup)
  pendingFocusGroupId.value = queryValue(route.query.focusGroupId)
  focusedRateKey.value = ''
  focusError.value = ''
  if (pageIsMounted) void enterPage()
})
const goToPage = async (target: number) => {
  const next = Math.min(Math.max(target, 1), totalPages.value || 1)
  if (next === page.value || isAnyDialogOpen.value) return
  page.value = next
  clearRateHighlight()
  await loadLocalPage()
}

const handleStatusChange = async (status: GroupRateStatusFilter) => {
  if (status === statusFilter.value || isLoading.value) return
  clearRateHighlight()
  statusFilter.value = status
  page.value = 1
  await loadLocalPage()
}

const handleSortChange = async (event: Event) => {
  const target = event.target as HTMLSelectElement
  clearRateHighlight()
  sortMode.value = target.value as 'multiplierAsc' | 'multiplierDesc' | 'siteNameAsc' | 'groupNameAsc'
  page.value = 1
  await loadLocalPage()
}

const submitRealConnect = async () => {
  if (!connectingRate.value || !canSubmitConnect.value || connectSubmitLocked.value) return
  const useImportContract = adminPlatform.value === 'sub2api'
  const generation = connectorGeneration
  const workspace = currentAccount.value?.id ?? ''
  const platform = adminPlatform.value
  const target = connectingRate.value
  const isCurrent = () => pageIsMounted && generation === connectorGeneration && workspace === (currentAccount.value?.id ?? '') && platform === adminPlatform.value && connectingRate.value === target
  if (connectOutcome.value === 'failed') connectOperationId.value = globalThis.crypto?.randomUUID?.() ?? `${Date.now()}-${Math.random().toString(36).slice(2)}`
  connectSubmitLocked.value = true
  connectOutcome.value = 'submitting'
  connectFailure.value = null
  connectRefreshError.value = ''
  realConnectError.value = ''
  isActionLoading.value = true
  const payload: RealConnectRequest = {
    upstreamSiteId: connectingRate.value.siteId,
    upstreamGroupId: connectingRate.value.groupId ?? '',
    upstreamGroupName: connectingRate.value.groupName,
    groupType: useImportContract ? (usingExistingAccount.value ? selectedAdminResource.value?.platform.trim().toLowerCase() || '' : connectAccountPlatform.value) : selectedGroupType.value,
    channelType: selectedChannelType.value || undefined,
    ownGroupIds: useImportContract && usingExistingAccount.value ? [] : [...connectOwnGroups.value],
    addToPricingMapping: addToPricingMapping.value,
    operationId: connectOperationId.value,
    ...(verifyByRequest.value ? { verifyByRequest: true } : {}),
    ...(useImportContract && usingExistingKey.value ? { upstreamKeyId: selectedKeyId.value } : {}),
    ...(useImportContract && usingExistingAccount.value ? { adminGroupId: selectedAdminGroupId.value, adminResourceId: selectedAdminResourceId.value, replaceAdminCredential: replaceAdminCredential.value } : {}),
    ...(isC5Import.value ? { accountSettings: {
      priorityMode: connectPriorityMode.value, priority: Number(connectPriority.value), concurrency: Number(connectConcurrency.value),
      passthrough: supportsConnectPassthrough.value && connectPassthrough.value, poolMode: connectPoolMode.value,
      upstreamBillingProbeEnabled: connectProbeEnabled.value,
    } } : {}),
  }
  try {
    const result = useImportContract ? await realConnect(payload, workspace) : await realConnect(payload)
    if (!isCurrent()) return
    if (useImportContract && result.configurationStatus === 'confirmed' && result.configuration?.observation === 'creation' &&
      ['synced', 'not_required'].includes(result.configuration.modelState) && !result.diagnostics?.length && !result.diagnosticsUnavailable) {
      // 本次新建且主站已确认：直接关闭弹窗，列表在后台刷新
      connectSubmitLocked.value = false
      isActionLoading.value = false
      connectOutcome.value = 'editing'
      closeConnector()
      const isCurrentPage = () => pageIsMounted && workspace === (currentAccount.value?.id ?? '') && platform === adminPlatform.value
      if (!await refreshAfterMutation(isCurrentPage, true) && isCurrentPage()) errorKey.value = 'admin.groupRates.connect.importResult.refreshFailed'
    } else if (useImportContract) {
      connectResult.value = result
      connectOutcome.value = 'succeeded'
      if (!await refreshAfterMutation(isCurrent, true) && isCurrent()) connectRefreshError.value = t('admin.groupRates.connect.importResult.refreshFailed')
    } else {
      connectSubmitLocked.value = false
      connectOutcome.value = 'editing'
      closeConnector()
      await refreshAfterMutation()
    }
  } catch (error) {
    if (!isCurrent()) return
    realConnectError.value = managedResourceErrorMessage(error, 'admin.groupRates.connect.realFailed')
    if (useImportContract) {
      const failure = error instanceof Error && error.name === 'ImportApiError' ? error as ImportApiError : null
      connectFailure.value = failure?.trusted ? failure : null
      if (failure?.trusted) {
        const initialDiagnostic = initialImportDiagnostic(failure)
        const message = initialDiagnostic?.message ?? failure.message
        if (failure.message === 'admin.mySites.errors.accountCreationPendingVerification') {
          realConnectError.value = t(failure.message)
        } else if (isExplicitUpstreamPermissionDenial(initialDiagnostic)) {
          realConnectError.value = '上游访问令牌权限不足。'
        } else if (initialDiagnostic?.stage === 'validation' && initialDiagnostic.target === 'upstream') {
          realConnectError.value = '核对已有上游 Key 失败。'
        } else if (message === 'admin.mySites.errors.request') {
          realConnectError.value = '导入检查未通过，请查看具体原因。'
        } else {
          realConnectError.value = te(message) ? t(message) : t('admin.groupRates.connect.realFailed')
        }
      }
      else if (!(error instanceof Error) || !te(error.message)) realConnectError.value = t('admin.mySites.errors.importResponsePending')
      connectOutcome.value = failure?.trusted && ((failure.stage === 'validation' && failure.cleanup === 'not_needed') || (failure.retryAllowed && ['confirmed', 'not_needed'].includes(failure.cleanup))) ? 'failed' : 'pending'
    } else connectOutcome.value = 'editing'
  } finally {
    if (isCurrent() || !useImportContract) {
      connectSubmitLocked.value = false
      isActionLoading.value = false
    }
  }
}

const loadUpstreamKeys = async (rate: GroupRate) => {
  const generation = connectorGeneration
  const workspace = currentAccount.value?.id
  const readGeneration = ++upstreamKeyReadGeneration
  const isCurrent = () => pageIsMounted && generation === connectorGeneration && workspace === currentAccount.value?.id && connectingRate.value === rate && usingExistingKey.value && readGeneration === upstreamKeyReadGeneration
  isLoadingKeys.value = true
  upstreamKeysError.value = ''
  try {
    const keys = await listUpstreamKeys(rate.siteId, rate.groupId ?? '', rate.groupName)
    if (isCurrent()) upstreamKeys.value = keys
  } catch (error) {
    if (isCurrent()) {
      upstreamKeys.value = []
      upstreamKeysError.value = selectionReadErrorText(error, '读取当前上游分组的已有 Key 失败，请核对上游登录及 API 地址后重新选择。')
    }
  } finally {
    if (isCurrent()) isLoadingKeys.value = false
  }
}

const submitBind = async () => {
  if (!connectingRate.value || !canSubmitConnect.value) return
  const selectedKey = upstreamKeys.value.find(k => k.id === selectedKeyId.value)
  if (!selectedKey) return
  const generation = connectorGeneration
  const workspace = currentAccount.value?.id ?? ''
  const platform = adminPlatform.value
  const target = connectingRate.value
  const isCurrent = () => pageIsMounted && generation === connectorGeneration && workspace === (currentAccount.value?.id ?? '') && platform === adminPlatform.value && connectingRate.value === target
  connectSubmitLocked.value = true
  connectOutcome.value = 'submitting'
  realConnectError.value = ''
  isActionLoading.value = true
  try {
    await realBind({
      upstreamSiteId: target.siteId,
      upstreamGroupId: target.groupId ?? '',
      upstreamGroupName: target.groupName,
      upstreamKeyId: selectedKey.id,
      upstreamKey: selectedKey.key,
      ownGroupIds: [selectedAdminGroupId.value],
      groupType: selectedGroupType.value,
      adminGroupId: selectedAdminGroupId.value,
      adminResourceId: selectedAdminResourceId.value,
      addToPricingMapping: addToPricingMapping.value,
      operationId: connectOperationId.value,
    })
    if (!isCurrent()) return
    connectSubmitLocked.value = false
    isActionLoading.value = false
    connectOutcome.value = 'editing'
    closeConnector()
    await refreshAfterMutation(() => pageIsMounted && workspace === (currentAccount.value?.id ?? '') && platform === adminPlatform.value)
  } catch (error) {
    if (!isCurrent()) return
    const key = error instanceof Error ? error.message : ''
    if (platform === 'sub2api' && key === 'admin.mySites.errors.importInProgress') {
      realConnectError.value = t(key)
      connectOutcome.value = 'pending'
    } else {
      realConnectError.value = t(key === 'admin.mySites.errors.connectionExists' ? key : 'admin.groupRates.connect.bindFailed')
      connectOutcome.value = 'editing'
    }
  } finally {
    if (isCurrent()) {
      connectSubmitLocked.value = false
      isActionLoading.value = false
    }
  }
}

const freezeExpectedConnection = (connection: RealConnection, workspace: string): ExpectedRealConnection => ({
  workspaceAdminAccountId: workspace, id: connection.id, upstreamSiteId: connection.upstreamSiteId,
  upstreamGroupId: connection.upstreamGroupId || '', upstreamGroupName: connection.upstreamGroupName,
  upstreamKeyId: connection.upstreamKeyId || '', adminAccountId: connection.adminAccountId || '',
  adminPlatform: connection.adminPlatform || '', upstreamPlatform: connection.upstreamPlatform || '',
  provisioningMode: connection.provisioningMode || '', status: connection.status || '',
  ownGroupIds: [...new Set(connection.ownGroupIds ?? [])].sort(), ownGroupNames: [...new Set(connection.ownGroupNames ?? [])].sort(),
  pricingMappingEnabled: connection.pricingMappingEnabled ?? false,
})
const canEditMainSiteGroups = (rate: GroupRate, connection: RealConnection): boolean => {
  return !rate.deleted && connectionDataKnown.value && Boolean(connection && (!connection.status || connection.status === 'active') && ['managed', 'managed_account'].includes(connection.provisioningMode || '') && connection.adminPlatform === 'sub2api' && connection.adminAccountId?.trim())
}
const resetGroupEditor = () => {
  groupEditorGeneration++
  groupEditorController?.abort()
  groupEditorController = null
  groupEditingRate.value = null
  groupEditorData.value = null
  groupEditorSelected.value = []
  groupEditorRemovePricing.value = true
  groupEditorReadError.value = ''
  groupEditorResultNotice.value = ''
  groupEditorExpected = null
  groupEditorWorkspace = ''
  groupEditorConnectionId = ''
  groupEditorRequestSent = false
  groupEditorState.value = 'loading'
}
const closeGroupEditor = () => {
  if (groupEditorBusy.value) return
  const workspace = groupEditorWorkspace
  const sent = groupEditorRequestSent
  resetGroupEditor()
  if (sent) void refreshAfterMutation(() => pageIsMounted && workspace === (currentAccount.value?.id ?? ''), false, false)
}
const readGroupEditor = async () => {
  if (!groupEditingRate.value || groupEditorBusy.value) return
  const generation = ++groupEditorGeneration
  const workspace = groupEditorWorkspace
  groupEditorController?.abort()
  const controller = new AbortController()
  groupEditorController = controller
  groupEditorState.value = 'loading'
  groupEditorData.value = null
  groupEditorExpected = null
  groupEditorReadError.value = ''
  const isCurrent = () => pageIsMounted && Boolean(groupEditingRate.value) && generation === groupEditorGeneration && workspace === (currentAccount.value?.id ?? '')
  try {
    const data = await readConnectionMainSiteGroups(groupEditorConnectionId, workspace, controller.signal)
    if (!isCurrent()) return
    groupEditorData.value = data
    groupEditorExpected = freezeExpectedConnection(data.connection, workspace)
    groupEditorSelected.value = data.currentGroups.map(group => group.id)
    groupEditorRemovePricing.value = true
    groupEditorState.value = 'ready'
  } catch (error) {
    if (!isCurrent() || error instanceof Error && error.name === 'AbortError') return
    groupEditorReadError.value = t('admin.groupRates.groupEditor.readFailed', { reason: displayCause(error) })
    groupEditorState.value = 'readFailed'
  } finally { if (isCurrent()) groupEditorController = null }
}
const openGroupEditor = (rate: GroupRate, connection: RealConnection) => {
  if (!canEditMainSiteGroups(rate, connection) || connectionOperationBlocked(connection) || isAnyDialogOpen.value) return
  invalidatePage()
  invalidateAttention()
  resetGroupEditor()
  groupEditingRate.value = rate
  groupEditorWorkspace = currentAccount.value?.id ?? ''
  groupEditorConnectionId = connection.id
  void readGroupEditor()
}
const groupEditorResultText = (result: MainSiteGroupMutationResult): string => {
  const fallback: Record<string, string> = {
    unchanged: t('admin.groupRates.groupEditor.unchangedResult'),
    main_changed_hub_not_saved: t('admin.groupRates.groupEditor.mainChangedResult'),
    main_unknown: t('admin.groupRates.groupEditor.mainUnknownResult'),
    hub_unknown: t('admin.groupRates.groupEditor.hubUnknownResult'),
  }
  return [result.message || fallback[result.outcome], result.detail, result.next].filter(Boolean).join('；')
}
const submitGroupEditor = async (sync = false) => {
  const data = groupEditorData.value
  if (!data || !groupEditorExpected || groupEditorState.value !== 'ready' || !sync && (!groupEditorSelected.value.length || groupEditorUnchanged.value) || sync && data.consistent) return
  const workspace = groupEditorWorkspace
  const generation = groupEditorGeneration
  const isCurrent = () => pageIsMounted && Boolean(groupEditingRate.value) && generation === groupEditorGeneration && workspace === (currentAccount.value?.id ?? '')
  const request = { workspaceAdminAccountId: workspace, expectedConnection: groupEditorExpected, expectedMainSiteGroupIds: data.currentGroups.map(group => group.id), removeOldPricingMapping: groupEditorRemovePricing.value }
  groupEditorState.value = sync ? 'syncing' : 'submitting'
  groupEditorResultNotice.value = ''
  groupEditorRequestSent = true
  try {
    const result = sync ? await syncConnectionHubGroups(groupEditorConnectionId, request) : await changeConnectionMainSiteGroups(groupEditorConnectionId, { ...request, targetGroupIds: [...groupEditorSelected.value] })
    if (!isCurrent()) return
    if (result.outcome === 'completed') {
      resetGroupEditor()
      await refreshAfterMutation(() => pageIsMounted && workspace === (currentAccount.value?.id ?? ''), true, false)
      return
    }
    groupEditorResultNotice.value = groupEditorResultText(result)
  } catch (error) {
    if (!isCurrent()) return
    groupEditorResultNotice.value = error instanceof MainSiteGroupsApiError
      ? t('admin.groupRates.groupEditor.' + (error.kind === 'network' ? 'noResponse' : 'invalidResponse'))
      : displayCause(error)
  }
  if (!isCurrent()) return
  groupEditorState.value = 'ready'
  await readGroupEditor()
}
const attentionSiteName = (connection: RealConnection) => connection.siteName || siteOptions.value.find(site => site.id === connection.upstreamSiteId)?.name || connection.upstreamSiteId
const attentionSiteOptions = computed(() => [...upstreamSiteOptions.value].sort((a, b) => a.name.localeCompare(b.name)))
const invalidateAttention = (clear = false) => {
  attentionGeneration++
  attentionController?.abort()
  attentionLoading.value = false
  if (clear) {
    attentionItems.value = []
    attentionTotal.value = 0
    attentionTotalPages.value = 0
    attentionKnown.value = false
    attentionError.value = ''
    attentionCheckSummary.value = ''
  }
}
const loadAttention = async (additionalCurrent: () => boolean = () => true, confirmedMissing: readonly string[] = [], preserveCheckSummary = false): Promise<boolean> => {
  const workspace = currentAccount.value?.id ?? ''
  if (!workspace) { invalidateAttention(true); return false }
  const generation = ++attentionGeneration
  const controller = new AbortController()
  attentionController?.abort()
  attentionController = controller
  const mode = attentionExpanded.value ? 'maintenance' : 'active'
  if (mode === 'active' && !confirmedMissing.length && !preserveCheckSummary) checkSummary.value = ''
  if (attentionSiteFilter.value && !attentionSiteOptions.value.some(site => site.id === attentionSiteFilter.value)) {
    attentionSiteFilter.value = ''
    attentionPage.value = 1
  }
  const siteId = attentionSiteFilter.value
  const requestedPage = attentionPage.value
  const ownsRequest = () => pageIsMounted && !controller.signal.aborted && generation === attentionGeneration
  const isCurrent = () => ownsRequest() && workspace === (currentAccount.value?.id ?? '')
    && attentionExpanded.value === (mode === 'maintenance')
    && attentionSiteFilter.value === siteId && attentionPage.value === requestedPage && additionalCurrent()
  attentionKnown.value = false
  attentionError.value = ''
  attentionLoading.value = true
  try {
    const response = await listConnectionsNeedingAttention({ workspaceAdminAccountId: workspace, siteId, page: requestedPage, mode }, controller.signal)
    if (!isCurrent()) return false
    if (mode === 'active') {
      const previousChangedCount = changedIds.value.size
      revokeChangedPermissions(response.items.map(item => item.connection), confirmedMissing)
      if (changedIds.value.size > previousChangedCount && !preserveCheckSummary) checkSummary.value = ''
    }
    attentionItems.value = response.items
    attentionTotal.value = response.total
    attentionTotalPages.value = response.totalPages
    attentionKnown.value = true
    attentionError.value = ''
    return true
  } catch (error) {
    if (!isCurrent()) return false
    attentionKnown.value = false
    attentionError.value = `已有对接暂时无法读取：${displayCause(error)}。当前不能确认是否有记录需要处理；倍率仍可查看，请重试读取，并检查Hub后端对接读取记录。`
    return false
  } finally {
    if (attentionController === controller && !controller.signal.aborted) attentionController = null
    if (ownsRequest()) attentionLoading.value = false
  }
}
const toggleAttention = () => {
  if (attentionLoading.value || isCheckingConnections.value || isAnyDialogOpen.value) return
  invalidateAttention(true)
  attentionExpanded.value = !attentionExpanded.value
  attentionSiteFilter.value = ''
  attentionPage.value = 1
  void loadAttention()
}
const changeAttentionSite = async () => {
  if (isCheckingConnections.value || isAnyDialogOpen.value) return
  attentionPage.value = 1
  attentionItems.value = []
  attentionKnown.value = false
  attentionCheckSummary.value = ''
  await loadAttention()
}
const goToAttentionPage = async (target: number) => {
  if (attentionLoading.value || isCheckingConnections.value || isAnyDialogOpen.value || target < 1 || target > attentionTotalPages.value) return
  attentionPage.value = target
  attentionItems.value = []
  attentionKnown.value = false
  await loadAttention()
}
const checkAttentionSite = async (connection: RealConnection) => {
  if (isCheckingConnections.value || isAnyDialogOpen.value || !attentionKnown.value || !upstreamSiteOptions.value.some(site => site.id === connection.upstreamSiteId)) return
  const workspace = currentAccount.value?.id ?? ''
  const scope = { workspaceAdminAccountId: workspace, siteId: connection.upstreamSiteId }
  const before = Array.from(new Map([...realConnectionsData.value, ...attentionItems.value.map(item => item.connection)].filter(item => item.upstreamSiteId === scope.siteId).map(item => [item.id, { ...item, ownGroupIds: [...item.ownGroupIds], ownGroupNames: [...(item.ownGroupNames ?? [])] }])).values())
  const generation = invalidatePage(true)
  invalidateAttention()
  const controller = new AbortController()
  checkController = controller
  const isCurrent = () => pageIsMounted && generation === pageGeneration && workspace === (currentAccount.value?.id ?? '') && !controller.signal.aborted && !isAnyDialogOpen.value
  lastCheckScope = scope
  checkIdentities = new Map(before.map(connection => [connection.id, connection]))
  unconfirmedIds.value = new Set(before.filter(applicableConnection).map(connection => connection.id))
  isCheckingConnections.value = true
  attentionCheckingSite.value = scope.siteId
  attentionCheckSummary.value = ''
  let result: ScopedCheckResult | undefined
  let failure = ''
  checkRequestPending.value = true
  try { result = await checkScopedRealConnections({ ...scope, mode: 'manual' }, controller.signal) }
  catch (error) {
    if (!isCurrent()) return
    if (error instanceof ScopedCheckApiError) { result = error.result; failure = [displayCause(error), error.detail, error.next].filter(Boolean).join('；') }
    else failure = `本站账号核对未完成：${displayCause(error)}；请重新读取已有对接，并查看Hub后端账号检查记录后重试。`
  }
  if (!isCurrent()) return
  checkRequestPending.value = false
  const [reread, ratesRead] = await Promise.all([loadAttention(isCurrent), loadLocalPage({ generation, isCurrent })])
  if (!isCurrent()) return
  // Only a before/after public identity and the exact confirmed status can
  // describe a row as checked. This never authorizes remote deletion here.
  const originals = new Map(before.map(item => [item.id, freezeExpectedConnection(item, workspace)]))
  const confirmed = new Set<string>()
  const changed = new Set(result?.changedConnectionIds ?? [])
  if (reread && result) {
    for (const connection of [...attentionItems.value.map(item => item.connection), ...(ratesRead ? realConnectionsData.value : [])]) {
      if (!result.confirmedConnectionIds.includes(connection.id)) continue
      if (result.cleanedConnectionIds?.includes(connection.id)) { changed.add(connection.id); continue }
      const original = originals.get(connection.id)
      const current = freezeExpectedConnection(connection, workspace)
      if (original && current.status === result.confirmedStatuses[current.id] && JSON.stringify({ ...original, status: current.status }) === JSON.stringify(current)) { confirmed.add(current.id); checkIdentities.set(current.id, { ...connection }) }
      else changed.add(current.id)
    }
  }
  for (const id of changed) {
    confirmed.delete(id)
    checkIdentities.delete(id)
  }
  confirmedIds.value = confirmed
  changedIds.value = changed
  skippedIds.value = new Set(result?.skippedConnectionIds ?? [])
  unconfirmedIds.value = new Set([...before.filter(applicableConnection).map(connection => connection.id), ...(result?.unconfirmedConnectionIds ?? [])].filter(id => !confirmed.has(id) && !skippedIds.value.has(id) && !result?.cleanedConnectionIds?.includes(id)))
  const confirmedMissing = confirmedMissingConnectionIds(result?.confirmedStatuses, changed).length
  const attentionConfirmed = attentionItems.value.filter(item => confirmed.has(item.connection.id)).length
  attentionCheckSummary.value = reread
    ? `本站账号核对已结束，本页有${attentionConfirmed}条对接的账号状态已确认；其他记录仍显示上次状态，可重新核对。核对覆盖这个网站全部已有对接，本次没有创建、删除或修改主站账号。`
    : '本站账号核对已结束，但最新已有对接暂时无法读取，当前不能确认本页状态；请重试读取，并查看Hub后端账号检查记录。本次没有创建、删除或修改主站账号。'
  if (result?.cleanedConnectionIds !== undefined) {
    attentionCheckSummary.value = accountInventorySummary(result) + ((!reread || !ratesRead) ? ' 本次结果已返回，但页面未取得最新资料，请刷新。' : '')
    if (result.cleanedConnectionIds.length) { hasLoadedMappingOptions.value = false; mySiteMappings.value = [] }
  } else if (confirmedMissing && reread && ratesRead && !result?.storageUncertain) {
    attentionCheckSummary.value = `${missingCheckSummary(confirmedMissing)} ${attentionCheckSummary.value}`
  }
  const incomplete = (!result && failure) || result?.issues.some(issue => issue.step === 'inventory' || issue.step === 'detail')
  connectionCheckError.value = [
    incomplete ? `未能确认 ${attentionSiteName(connection)} 的部分主站账号是否已删除。本次保留未确认的本地关联，请稍后重新核对。` : '',
    failure,
    ...(result?.issues.map(issue => connectionCheckIssueText(issue, before)) ?? []),
  ].filter(Boolean).join(' ')
  isCheckingConnections.value = false
  attentionCheckingSite.value = ''
}
const usesSharedKey = (connection: RealConnection) => realConnectionsData.value.some(other =>
  other.id !== connection.id && other.upstreamSiteId === connection.upstreamSiteId && other.upstreamKeyId && other.upstreamKeyId === connection.upstreamKeyId)
const canFullDisconnect = computed(() => {
  const connection = disconnectConnection.value
  return Boolean(connection && !disconnectIsMaintenance.value && connection.status !== 'missing' &&
    !usesSharedKey(connection) && connection.canDeleteRemote !== false && !['existing', 'managed_key', 'managed_account'].includes(connection.provisioningMode || ''))
})

const selectDisconnect = (connection: RealConnection, labels: { siteId: string; siteName: string; groupName: string; pricingMapped?: boolean }, maintenance: boolean) => {
  invalidatePage()
  invalidateAttention()
  disconnectGeneration++
  disconnectConnection.value = { ...connection, ownGroupIds: [...connection.ownGroupIds], ownGroupNames: [...(connection.ownGroupNames ?? [])] }
  disconnectWorkspace = currentAccount.value?.id ?? ''
  disconnectingRate.value = labels
  disconnectIsMaintenance.value = maintenance
  disconnectMode.value = 'unlink'
  disconnectRemovePricing.value = maintenance ? false : connection.pricingMappingEnabled ?? Boolean(labels.pricingMapped)
  disconnectError.value = ''
}
const openDisconnect = (rate: GroupRate, selected: RealConnection) => {
  if (connectionOperationBlocked(selected) || isAnyDialogOpen.value) return
  selectDisconnect(selected, { siteId: rate.siteId, siteName: rate.siteName, groupName: rate.groupName, pricingMapped: rate.pricingMapped }, false)
}
const openAttentionDisconnect = (connection: RealConnection) => {
  if (isCheckingConnections.value || !attentionKnown.value || isAnyDialogOpen.value) return
  selectDisconnect(connection, { siteId: connection.upstreamSiteId, siteName: attentionSiteName(connection), groupName: connection.upstreamGroupName }, true)
}
const closeDisconnect = () => {
  disconnectGeneration++
  disconnectingRate.value = null
  disconnectConnection.value = null
  disconnectWorkspace = ''
  disconnectIsMaintenance.value = false
  disconnectMode.value = 'unlink'
  disconnectRemovePricing.value = true
  disconnectError.value = ''
}
const submitDisconnect = async () => {
  const conn = disconnectConnection.value
  if (!disconnectingRate.value || !conn || isDisconnecting.value || (disconnectMode.value === 'full' && !canFullDisconnect.value)) return
  const workspace = disconnectWorkspace
  if (workspace !== (currentAccount.value?.id ?? '')) { disconnectError.value = '工作区已变化，本次没有执行解绑；请关闭窗口后在当前工作区重新打开对应记录。'; return }
  const generation = disconnectGeneration
  const maintenance = disconnectIsMaintenance.value
  const isCurrent = () => pageIsMounted && generation === disconnectGeneration && workspace === (currentAccount.value?.id ?? '')
  isDisconnecting.value = true
  disconnectError.value = ''
  try {
    await realDisconnect({ connectionId: conn.id, mode: maintenance ? 'unlink' : disconnectMode.value, removePricingMapping: disconnectRemovePricing.value,
      ...(maintenance || (conn.adminPlatform === 'sub2api' && disconnectMode.value === 'unlink') ? { expectedConnection: freezeExpectedConnection(conn, workspace) } : {}),
    })
    if (!isCurrent()) return
    closeDisconnect()
    await refreshAfterMutation(() => pageIsMounted && workspace === (currentAccount.value?.id ?? ''), false, maintenance)
  } catch (error) {
    if (!isCurrent()) return
    disconnectError.value = maintenance ? `${labeledAccountName(conn.adminAccountName)}的本地解除未完成：${displayCause(error)}` : managedResourceErrorMessage(error, 'admin.groupRates.disconnect.failed', conn)
  } finally { if (pageIsMounted && workspace === (currentAccount.value?.id ?? '') && (generation === disconnectGeneration || generation + 1 === disconnectGeneration && !disconnectConnection.value)) isDisconnecting.value = false }
}

const staleCleanupCopy = 'admin.groupRates.staleCleanup.'
const resetStaleCleanup = () => {
  staleCleanupCheckController?.abort()
  staleCleanupCheckController = null
  staleCleanup.value = null
}
const openStaleCleanup = () => {
  const account = currentAccount.value
  if (!account?.id || !account.createdAt || adminPlatform.value !== 'sub2api' || isAnyDialogOpen.value || isCheckingConnections.value) return
  staleCleanup.value = { workspace: account.id, workspaceCreatedAt: account.createdAt, phase: 'intro', progress: '', error: '', summary: '' }
}
const dismissStaleCleanup = () => {
  const dialog = staleCleanup.value
  if (!dialog) return
  // An already sent request may have committed rows. Closing cancels this read;
  // refresh the local views without initiating another deletion.
  if (dialog.phase === 'checking') {
    staleCleanupCheckController?.abort()
    dialog.progress = '正在重新读取本地对接；已开始的清理以最新结果为准。'
    return
  }
  resetStaleCleanup()
}
const isCurrentStaleCleanup = (dialog: StaleCleanupDialog) => pageIsMounted && staleCleanup.value === dialog &&
  dialog.workspace === currentAccount.value?.id && dialog.workspaceCreatedAt === currentAccount.value?.createdAt && adminPlatform.value === 'sub2api'
const startStaleCleanup = async () => {
  const dialog = staleCleanup.value
  if (!dialog || dialog.phase !== 'intro' || !isCurrentStaleCleanup(dialog)) return
  const controller = new AbortController()
  staleCleanupCheckController = controller
  dialog.phase = 'checking'
  dialog.progress = '正在核对全部主站账号并清理确认失效的对接，请稍候。'
  dialog.error = ''
  const before = new Map([...realConnectionsData.value, ...attentionItems.value.map(item => item.connection)].map(connection => [connection.id, { ...connection }]))
  let result: ScopedCheckResult | undefined
  let failure = ''
  try {
    result = await checkScopedRealConnections({ workspaceAdminAccountId: dialog.workspace, workspaceCreatedAt: dialog.workspaceCreatedAt, mode: 'inventory', workspaceWide: true }, controller.signal)
  } catch (error) {
    if (!isCurrentStaleCleanup(dialog)) return
    if (controller.signal.aborted) failure = '已取消本次等待；部分清理可能已完成，请以重新读取的记录为准。'
    else if (error instanceof ScopedCheckApiError) {
      result = error.result
      failure = [displayCause(error), error.detail, error.next].filter(Boolean).join('；')
    } else failure = `未能取得清理结果：${displayCause(error)}；请重新读取对接并核查后端记录。`
  }
  if (!isCurrentStaleCleanup(dialog)) return
  if (result) {
    dialog.summary = accountInventorySummary(result)
    failure = [failure, ...new Set(result.issues.map(issue => connectionCheckIssueText(issue, realConnectionsData.value)))].filter(Boolean).join('；')
  }
  dialog.progress = '正在读取最新本地对接和分组倍率。'
  const refreshed = await refreshAfterMutation(() => isCurrentStaleCleanup(dialog), true, true)
  if (!isCurrentStaleCleanup(dialog)) return
  const latest = new Map([...realConnectionsData.value, ...attentionItems.value.map(item => item.connection)].map(connection => [connection.id, connection]))
  const cleaned = new Set(result?.cleanedConnectionIds ?? [])
  // The inventory response authorizes only identities covered by the same
  // request and still matching after reread. Do not unblock an unchanged
  // displayed row merely because cleanup refreshed the list.
  lastCheckScope = { workspaceAdminAccountId: dialog.workspace, workspaceWide: true }
  checkIdentities = before
  confirmedIds.value = new Set()
  skippedIds.value = new Set(result?.skippedConnectionIds ?? [])
  changedIds.value = new Set(result?.changedConnectionIds ?? [])
  unconfirmedIds.value = new Set(result?.unconfirmedConnectionIds ?? [])
  for (const [id, connection] of latest) {
    const original = before.get(id)
    if (cleaned.has(id)) { changedIds.value.add(id); continue }
    if (!applicableConnection(connection)) continue
    if (original && result?.confirmedConnectionIds.includes(id) && sameConnectionIdentity(original, connection) && connection.status === result.confirmedStatuses[id]) {
      confirmedIds.value.add(id)
      checkIdentities.set(id, { ...original, status: connection.status })
    } else if (!skippedIds.value.has(id)) unconfirmedIds.value.add(id)
  }
  if (!refreshed || !attentionKnown.value || [...cleaned].some(id => latest.has(id))) failure = [failure, cleaned.size
    ? '本次清理结果已保存，但页面未取得最新资料，请刷新。'
    : '页面未取得最新对接资料，请刷新。'].filter(Boolean).join('；')
  dialog.error = failure
  dialog.phase = 'complete'
  if (staleCleanupCheckController === controller) staleCleanupCheckController = null
}
let handledStaleCleanupQuery = false
watch([() => queryValue(route.query.cleanup), () => currentAccount.value?.id, adminPlatform, isAnyDialogOpen, isCheckingConnections], ([cleanup]) => {
  if (cleanup !== 'stale') handledStaleCleanupQuery = false
  else if (!handledStaleCleanupQuery) {
    openStaleCleanup()
    handledStaleCleanupQuery = Boolean(staleCleanup.value)
  }
}, { immediate: true })

const historyTitle = computed(() => {
  if (!selectedRate.value) return t('admin.groupRates.history.title')
  return t('admin.groupRates.history.titleWithGroup', {
    site: selectedRate.value.siteName,
    group: selectedRate.value.groupName,
  })
})

const editTypeTitle = computed(() => {
  if (!editingRate.value) return t('admin.groupRates.edit.title')
  return t('admin.groupRates.edit.titleWithGroup', {
    site: editingRate.value.siteName,
    group: editingRate.value.groupName,
  })
})

const historyRowKey = (row: GroupRateHistoryRow, index: number): string => (
  `${row.siteId}-${row.groupId || row.groupName}-${row.platform ?? 'all'}-${row.createdAt ?? index}`
)

</script>

<template>

  <div class="flex flex-col space-y-6" @click.capture="clearRateHighlight">
  <Teleport to="body">
    <div v-if="siteMenuRate" ref="siteMenuRef" role="menu" class="fixed w-72 rounded-xl border border-border/60 bg-surface-elevated shadow-lg py-1 overflow-y-auto z-[60]" :style="{ left: `${siteMenuPosition.left}px`, top: `${siteMenuPosition.top}px`, maxHeight: `${siteMenuPosition.maxHeight}px`, maxWidth: 'calc(100vw - 16px)' }">
      <div class="px-3 py-2.5 border-b border-border/40">
        <p class="text-sm font-medium text-foreground break-words">{{ siteMenuRate.siteName }} · {{ siteMenuRate.groupName }}</p>
        <p class="mt-1 text-xs text-muted-foreground">请选择要查看的主站分组或打开上游网站。</p>
      </div>
      <button v-for="item in siteMenuHealthItems" :key="item.key" type="button" role="menuitem" :disabled="Boolean(item.disabledReason) || siteMenuNavigating" :aria-disabled="item.disabledReason ? 'true' : undefined" class="block w-full px-3 py-2.5 text-left text-sm text-muted-foreground" :class="item.disabledReason ? 'cursor-not-allowed opacity-60' : 'hover:bg-surface-line hover:text-foreground'" @click="goToHealthGroup(item)">
        <span class="block">{{ item.label }}</span>
        <span class="mt-1 block text-xs leading-5">{{ item.disabledReason || `在分组健康选中这个主站分组，并标出对应账号。${adminPlatform === 'sub2api' ? healthNavigationHelp : ''}` }}</span>
      </button>
      <div v-if="siteMenuWebsite.disabledReason" role="menuitem" aria-disabled="true" class="px-3 py-2.5 text-sm text-muted-foreground cursor-not-allowed opacity-60">
        <span class="block">打开上游网站</span><span class="mt-1 block text-xs leading-5">{{ siteMenuWebsite.disabledReason }}</span>
      </div>
      <a v-else role="menuitem" :href="siteMenuWebsite.href" target="_blank" rel="noopener noreferrer" class="block px-3 py-2.5 text-sm text-muted-foreground hover:bg-surface-line hover:text-foreground" @click="closeSiteMenu()">
        <span class="block">打开上游网站</span><span class="mt-1 block text-xs leading-5">在新标签页打开 {{ siteMenuWebsite.host }}；只打开网页，不会修改主站。</span>
      </a>
    </div>
  </Teleport>

    <div class="flex max-w-full w-fit shrink-0 items-center gap-1 overflow-x-auto rounded-lg border border-border/50 bg-surface p-1" role="tablist" :aria-label="t('admin.menu.groupRates')">
      <button
        v-for="tab in (['all', 'mapped', 'unmapped', 'deleted'] as const)"
        :key="tab"
        type="button"
        role="tab"
        :disabled="isCheckingConnections || isAnyDialogOpen"
        :aria-selected="statusFilter === tab"
        aria-controls="group-rates-panel"
        :class="[
          'shrink-0 rounded-md px-4 py-1.5 text-sm font-medium transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary',
          statusFilter === tab
            ? 'bg-primary text-primary-foreground shadow-sm'
            : 'text-muted-foreground hover:text-foreground hover:bg-surface-elevated'
        ]"
        @click="handleStatusChange(tab)"
      >
        <span>{{ t(`admin.groupRates.tabs.${tab}`) }}</span>
        <span
          class="ml-2 rounded bg-background/60 px-1.5 py-0.5 text-[11px] tabular-nums"
          :class="statusFilter === tab ? 'text-primary-foreground' : 'text-muted-foreground'"
        >
          {{ statusCounts[tab] }}
        </span>
      </button>
    </div>

    <div v-if="attentionError" role="alert" class="shrink-0 rounded-xl border border-warning/20 bg-warning/10 p-4 text-sm text-warning">
      <p class="break-words">{{ attentionError }}</p>
      <Button variant="secondary" size="sm" class="mt-3" :disabled="attentionLoading || isCheckingConnections || isAnyDialogOpen" @click="loadAttention()">重试读取已有对接</Button>
    </div>
    <section class="shrink-0 overflow-hidden rounded-xl border border-border/50 bg-card" aria-label="已有对接维护">
      <div class="flex flex-col gap-3 p-4 sm:flex-row sm:items-center sm:justify-between">
        <div class="min-w-0 space-y-1 break-words text-muted-foreground">
          <p v-if="attentionKnown && attentionExpanded" class="text-sm">当前范围有 {{ attentionTotal }} 条维护记录，包含待清理的旧对接和需要核对的登记。各条原因见下方明细。</p>
          <p v-else-if="attentionKnown && attentionTotal > 0" class="text-sm">有{{ attentionTotal }}条已有对接需要查看。上游分组资料目前无法对应这些记录，主站账号和对接仍保留；查看后可核对或解除对接。</p>
          <p v-else-if="attentionLoading && !attentionExpanded" class="text-sm">正在读取已有对接</p>
          <p class="text-xs">只打开本地历史和需核对的登记，可按原方式查看或处理单条。只查看不会修改主站。</p>
        </div>
        <Button variant="secondary" size="sm" class="shrink-0" :disabled="attentionLoading || isCheckingConnections || isAnyDialogOpen" :aria-expanded="attentionExpanded" aria-controls="group-rates-attention" @click="toggleAttention">{{ attentionExpanded ? '收起已有对接' : '查看已有对接' }}</Button>
      </div>
      <div v-if="attentionExpanded" id="group-rates-attention" class="border-t border-border/50">
        <div class="space-y-3 p-4">
          <label class="block text-sm text-muted-foreground">维护网站
            <select v-model="attentionSiteFilter" aria-label="维护网站" class="mt-2 h-10 w-full rounded-lg border border-border/50 bg-surface px-3 text-sm text-foreground sm:max-w-xs" :disabled="attentionLoading || isCheckingConnections || isAnyDialogOpen" @change="changeAttentionSite">
              <option value="">当前工作区全部网站</option>
              <option v-for="site in attentionSiteOptions" :key="site.id" :value="site.id">{{ site.name }}</option>
            </select>
          </label>
          <p class="text-xs text-muted-foreground">网站筛选只改变这里的已有对接；倍率搜索、分类和翻页不会改变此列表。</p>
          <p class="text-xs text-muted-foreground"><template v-if="adminPlatform === 'sub2api'">核对本站账号会检查这个网站全部已有对接的主站账号，确认删除后自动清理旧对接和对应调价来源。使用管理 Key 核对时保留上游 Key。使用管理员令牌登录时，系统创建且确认没有其他对接使用的上游 Key 也会尝试删除。</template>处理对接会打开仅解除本地对接的选项，不会删除主站账号或上游 Key。</p>
          <p v-if="attentionCheckSummary" class="break-words text-sm text-muted-foreground">{{ attentionCheckSummary }}</p>
        </div>
        <div v-if="attentionLoading" class="flex items-center justify-center p-6 text-sm text-muted-foreground"><Loader2 class="mr-2 h-4 w-4 animate-spin" />正在读取已有对接</div>
        <p v-else-if="!attentionKnown" class="p-4 text-sm text-warning">当前无法确认已有对接资料，请重试读取。</p>
        <p v-else-if="attentionItems.length === 0" class="p-4 text-sm text-muted-foreground">当前网站或这一页没有需要查看的已有对接；可调整网站筛选或返回上一页。</p>
        <div v-else class="max-h-96 overflow-auto">
          <table class="w-full min-w-[850px] text-left text-sm">
            <thead class="sticky top-0 border-b border-border/50 bg-surface-elevated"><tr><th class="px-4 py-3">网站 / 上游分组</th><th class="px-4 py-3">主站账号 / 已有对接状态</th><th class="px-4 py-3">站点最后同步</th><th class="px-4 py-3">说明与处理</th></tr></thead>
            <tbody class="divide-y divide-border/50">
              <tr v-for="item in attentionItems" :key="item.connection.id" :data-attention-connection-id="item.connection.id" class="align-top">
                <td class="px-4 py-3"><div class="max-w-56 break-words font-medium">{{ attentionSiteName(item.connection) }}</div><div class="mt-1 max-w-56 break-words text-muted-foreground">{{ item.connection.upstreamGroupName || item.connection.upstreamGroupId || '分组名称暂缺' }}</div></td>
                <td class="px-4 py-3"><div class="max-w-56 break-words font-medium">{{ displayAccountName(item.connection.adminAccountName) }}</div><div class="mt-1 text-xs text-muted-foreground">{{ item.connection.status === 'missing' ? '上次核对时主站账号未找到' : item.connection.status === 'active' ? '已保存对接' : '旧对接状态尚未确认' }}</div><div class="mt-1 text-xs text-muted-foreground">对接编号 {{ item.connection.id }}</div></td>
                <td class="px-4 py-3 text-muted-foreground">{{ formatDateTime(item.lastSyncedAt) }}</td>
                <td class="px-4 py-3">
                  <p class="max-w-md break-words text-xs leading-5 text-muted-foreground">
                    <template v-if="item.reason === 'account_missing'">旧对接尚未清理完成，原记录不会用于日常调度。请稍后重新核对。</template>
                    <template v-else-if="item.reason === 'group_not_found'">Hub保存的上游分组资料里未找到这个分组，不能据此确认上游删除。已有对接仍保留，你可以核对主站账号或解除本地对接。</template>
                    <template v-else>这个对接对应的上游分组资料暂时无法确认：{{ item.detail }}。对接和主站账号未改变，请到上游管理核查网站资料。</template>
                  </p>
                  <div class="mt-3 flex flex-wrap gap-2">
                    <Button variant="secondary" size="sm" :disabled="isCheckingConnections || isAnyDialogOpen || !upstreamSiteOptions.some(site => site.id === item.connection.upstreamSiteId)" :title="adminPlatform === 'sub2api' ? '核对本站全部已有对接；确认主站账号已删除后自动清理旧对接，管理 Key 核对保留上游 Key' : '核对本站全部已有对接'" @click="checkAttentionSite(item.connection)">核对本站账号</Button>
                    <Button variant="secondary" size="sm" :disabled="isCheckingConnections || isDisconnecting || isAnyDialogOpen" title="打开解除本地对接选项，不会删除主站账号或上游Key" @click="openAttentionDisconnect(item.connection)">处理对接</Button>
                  </div>
                  <p v-if="!upstreamSiteOptions.some(site => site.id === item.connection.upstreamSiteId)" class="mt-2 text-xs text-muted-foreground">网站资料不存在或网站选项未读取，当前不能核对本站账号；仍可解除本地对接。</p>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
        <div v-if="attentionKnown && attentionTotalPages > 0" class="flex flex-wrap items-center justify-between gap-3 border-t border-border/50 p-4 text-sm text-muted-foreground">
          <span>共{{ attentionTotal }}条，每页30条，第{{ attentionPage }} / {{ attentionTotalPages }}页</span>
          <div class="flex gap-2"><Button variant="secondary" size="sm" :disabled="attentionPage <= 1 || attentionLoading || isCheckingConnections || isAnyDialogOpen" @click="goToAttentionPage(attentionPage - 1)">上一页已有对接</Button><Button variant="secondary" size="sm" :disabled="attentionPage >= attentionTotalPages || attentionLoading || isCheckingConnections || isAnyDialogOpen" @click="goToAttentionPage(attentionPage + 1)">下一页已有对接</Button></div>
        </div>
      </div>
    </section>

    <div class="flex flex-col sm:flex-row sm:items-center justify-between gap-4 shrink-0">
      <div class="flex w-full flex-1 flex-col gap-3 sm:flex-row sm:flex-wrap lg:flex-nowrap">
        <div class="relative w-full sm:w-80 max-w-sm">
          <Search class="absolute left-3 top-1/2 -translate-y-1/2 w-4 h-4 text-muted-foreground" />
          <input
            v-model="searchQuery"
            name="groupRateSearch"
            :disabled="isCheckingConnections || isAnyDialogOpen"
            type="text"
            :placeholder="t('admin.groupRates.filters.searchPlaceholder')"
            :aria-label="t('admin.groupRates.filters.searchPlaceholder')"
            autocomplete="off"
            spellcheck="false"
            class="h-10 w-full rounded-lg border border-border/50 bg-surface pl-10 pr-4 text-sm text-foreground outline-none transition-[color,background-color,border-color,box-shadow] placeholder:text-muted-foreground focus-visible:border-primary focus-visible:ring-2 focus-visible:ring-primary/30"
          />
        </div>

        <div class="relative w-full sm:w-56 sm:shrink-0">
          <select
            v-model="siteFilter"
            :disabled="isAnyDialogOpen || isCheckingConnections"
            :aria-label="t('admin.groupRates.filters.siteLabel')"
            class="h-10 w-full appearance-none rounded-lg border border-border/50 bg-surface px-3 pr-8 text-sm text-foreground outline-none transition-[color,background-color,border-color,box-shadow] focus-visible:border-primary focus-visible:ring-2 focus-visible:ring-primary/30"
            @change="handleSiteChange"
          >
            <option value="">{{ t('admin.groupRates.common.allSites') }}</option>
            <option v-for="site in siteOptions" :key="site.id" :value="site.id">{{ site.name }}</option>
          </select>
          <ChevronDown class="pointer-events-none absolute right-3 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-muted-foreground" />
        </div>

        <div class="relative w-full sm:w-48 sm:shrink-0">
          <select
            v-model="typeFilter"
            :aria-label="t('admin.groupRates.filters.typeLabel')"
            :disabled="isCheckingConnections || isAnyDialogOpen"
            class="h-10 w-full appearance-none rounded-lg border border-border/50 bg-surface px-3 pr-8 text-sm text-foreground outline-none transition-[color,background-color,border-color,box-shadow] focus-visible:border-primary focus-visible:ring-2 focus-visible:ring-primary/30"
            @change="handleTypeChange"
          >
            <option value="">{{ t('admin.groupRates.common.allTypes') }}</option>
            <option v-for="type in types" :key="type" :value="type">{{ typeLabel(type) }}</option>
          </select>
          <ChevronDown class="pointer-events-none absolute right-3 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-muted-foreground" />
        </div>

        <div class="relative w-full sm:w-44 sm:shrink-0">
          <select
            v-model="platformFilter"
            :disabled="isCheckingConnections || isAnyDialogOpen"
            class="h-10 w-full appearance-none rounded-lg border border-border/50 bg-surface px-3 pr-8 text-sm text-foreground outline-none transition-[color,background-color,border-color,box-shadow] focus-visible:border-primary focus-visible:ring-2 focus-visible:ring-primary/30"
            @change="handlePlatformChange"
          >
            <option value="">{{ t('admin.groupRates.common.allPlatforms') }}</option>
            <option v-for="platform in platforms" :key="platform" :value="platform">{{ platformLabel(platform) }}</option>
          </select>
          <ChevronDown class="pointer-events-none absolute right-3 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-muted-foreground" />
        </div>

        <div class="relative w-full sm:w-52 sm:shrink-0">
          <ArrowUpDown class="absolute left-3 top-1/2 -translate-y-1/2 w-4 h-4 text-muted-foreground pointer-events-none" />
          <select
            v-model="sortMode"
            :disabled="isCheckingConnections || isAnyDialogOpen"
            class="h-10 w-full appearance-none rounded-lg border border-border/50 bg-surface pl-9 pr-8 text-sm text-foreground outline-none transition-[color,background-color,border-color,box-shadow] focus-visible:border-primary focus-visible:ring-2 focus-visible:ring-primary/30"
            @change="handleSortChange"
          >
            <option value="multiplierAsc">{{ t('admin.groupRates.sort.multiplierAsc') }}</option>
            <option value="multiplierDesc">{{ t('admin.groupRates.sort.multiplierDesc') }}</option>
            <option value="siteNameAsc">{{ t('admin.groupRates.sort.siteNameAsc') }}</option>
            <option value="groupNameAsc">{{ t('admin.groupRates.sort.groupNameAsc') }}</option>
          </select>
          <ChevronDown class="pointer-events-none absolute right-3 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-muted-foreground" />
        </div>
      </div>

      <div class="grid w-full shrink-0 grid-cols-1 gap-2 sm:w-auto sm:grid-cols-2">
        <Button variant="secondary" class="h-10 gap-2" @click="router.push('/admin/group-rate-campaigns?action=create')">
          <Megaphone class="h-4 w-4" />
          {{ t('admin.groupRates.actions.createCampaign') }}
        </Button>
        <Button v-if="adminPlatform === 'sub2api'" variant="secondary" class="h-10" :disabled="isCheckingConnections || isAnyDialogOpen || !currentAccount?.createdAt" @click="openStaleCleanup">
          {{ t(staleCleanupCopy + 'title') }}
        </Button>
        <Button class="h-10 gap-2 shadow-sm" :disabled="isLoading || isCheckingConnections || isAnyDialogOpen" @click="checkThenLoadRates">
          <Loader2 v-if="isLoading || isCheckingConnections" class="h-4 w-4 animate-spin" />
          <RefreshCw v-else class="h-4 w-4" />
          {{ t('admin.groupRates.actions.refresh') }}
        </Button>
      </div>
    </div>

    <div class="shrink-0 space-y-1 text-sm text-muted-foreground">
      <p>这里显示上次成功读取的可用分组倍率，并保留它们的倍率变化。要取得新倍率，请到上游管理同步对应网站。<template v-if="adminPlatform === 'sub2api'">刷新会检查对应的主站账号，确认已删除后自动清理旧对接和对应调价来源。使用管理 Key 核对时保留上游 Key。使用管理员令牌登录时，系统创建且确认没有其他对接使用的上游 Key 也会尝试删除。不会删除仍存在的主站账号。</template></p>
      <p>“对接的主站分组”按 Hub 保存的对接记录，显示这个上游分组导入或关联的主站账号所在的分组；在主站后台直接改了账号分组，这里不会跟着变。没有对接的分组这三列留空，只标“已用于调价”的也留空。</p>
      <p>“销售倍率”是这些分组在主站上的默认倍率，可与左边的换算后成本倍率对比；不含单独给用户设置的专属倍率，上游和主站的模型标准价不同时只能粗略对比。进入本页或点“刷新数据”时从主站读取，翻页和筛选不重新读取；自动调价或调价活动改价后，请点“刷新数据”查看。读取只查看，不会修改主站。</p>
      <p>利润率按（销售倍率－换算后成本倍率）÷销售倍率估算，与调价映射的口径相同。销售倍率为0、为负数或资料不全时显示“—”，可结合旁边的销售倍率和页面提示查看原因。只查看不会修改主站；上游改价后请先同步对应网站，主站改价后请点“刷新数据”。</p>
      <p v-if="siteFilter">当前查看{{ siteOptions.find(site => site.id === siteFilter)?.name || siteFilter }}。进入或切换网站时只检查这个网站的关联账号；搜索和翻页不会检查其他网站。</p>
      <p v-else>进入时只检查首批30个分组关联的账号；翻页和筛选显示已保存资料，点击刷新可检查当前页。</p>
      <p v-if="isCheckingConnections">正在检查{{ attentionCheckingSite ? (attentionSiteOptions.find(site => site.id === attentionCheckingSite)?.name || attentionCheckingSite) : siteFilter ? (siteOptions.find(site => site.id === siteFilter)?.name || siteFilter) : '当前页' }}的关联账号，倍率可以先查看；账号检查中的操作暂时不可用。</p>
      <p v-else-if="checkSummary">{{ checkSummary }}</p>
      <p>{{ t('admin.groupRates.listDisplayHint') }}</p>
      <p>{{ t('admin.groupCatalog.savedClassificationHelp') }}</p>
      <p v-if="rates.some(rate => rate.platform === 'newapi')">{{ t('admin.groupCatalog.detectedHelp') }}</p>
    </div>
    <div v-for="notice in [connectionDataError, siteOptionsError, todayConsumption.error.value, totalConsumption.error.value, focusError, ownGroupRatesError].filter(Boolean)" :key="notice" role="alert" class="flex items-start gap-3 rounded-2xl border border-warning/20 bg-warning/10 p-4 text-sm text-warning shrink-0">
      <AlertCircle class="mt-0.5 h-4 w-4 shrink-0" /><span>{{ notice }}</span>
    </div>

    <div v-if="errorKey" class="flex items-start gap-3 rounded-2xl border border-warning/20 bg-warning/10 p-4 text-sm text-warning shrink-0">
      <AlertCircle class="mt-0.5 h-4 w-4 shrink-0" />
      <span>{{ te(errorKey) ? t(errorKey) : errorKey }}</span>
    </div>

    <div v-if="connectionCheckError" class="flex items-start gap-3 rounded-2xl border border-warning/20 bg-warning/10 p-4 text-sm text-warning shrink-0">
      <AlertCircle class="mt-0.5 h-4 w-4 shrink-0" />
      <span class="min-w-0 break-words">{{ connectionCheckError }}</span>
    </div>

    <div id="group-rates-panel" class="flex flex-col overflow-hidden rounded-xl border border-border/50 bg-card shadow-sm" role="tabpanel">
      <div v-if="isLoading" class="flex min-h-48 items-center justify-center text-muted-foreground">
        <Loader2 class="mr-2 h-5 w-5 animate-spin" />
        {{ t('admin.groupRates.status.loading') }}
      </div>

      <div v-else-if="filteredRates.length === 0" class="flex min-h-48 flex-col items-center justify-center px-6 text-center">
        <div class="flex h-12 w-12 items-center justify-center rounded-2xl border border-border/50 bg-surface-elevated text-muted-foreground">
          <History class="h-5 w-5" />
        </div>
        <h3 class="mt-4 font-semibold text-foreground">{{ t(hasActiveRateFilters || hasAnyRateData ? 'admin.groupRates.empty.filteredTitle' : 'admin.groupRates.empty.title') }}</h3>
        <p class="mt-2 max-w-sm text-sm text-muted-foreground">{{ t(hasActiveRateFilters || hasAnyRateData ? 'admin.groupRates.empty.filteredDescription' : 'admin.groupRates.empty.description') }}</p>
      </div>

      <div v-else class="overflow-x-auto">
        <table class="w-full min-w-[980px] text-left text-sm relative">
          <thead class="border-b border-border/50 bg-surface-elevated/90 text-xs leading-5 backdrop-blur-sm">
            <tr>
              <th class="px-6 py-3 font-medium text-muted-foreground">{{ t('admin.groupRates.fields.siteName') }}</th>
              <th class="px-6 py-3 font-medium text-muted-foreground">{{ t('admin.groupRates.fields.groupName') }}</th>
              <th class="px-6 py-3 font-medium text-muted-foreground">{{ t('admin.groupRates.fields.type') }}</th>
              <th class="px-6 py-3 font-medium text-muted-foreground">{{ t('admin.groupRates.fields.platform') }}</th>
              <th class="px-6 py-3 font-medium text-muted-foreground">{{ t('admin.groupRates.fields.effectiveMultiplier') }}</th>
              <th class="px-6 py-3 font-medium text-muted-foreground">{{ t('admin.groupRates.fields.ownGroups') }}</th>
              <th class="px-6 py-3 font-medium text-muted-foreground">{{ t('admin.groupRates.fields.salesMultiplier') }}</th>
              <th class="px-6 py-3 font-medium text-muted-foreground">{{ t('admin.groupRates.fields.profitMargin') }}</th>
              <th class="px-6 py-3 font-medium text-muted-foreground">{{ t('admin.groupRates.fields.delta') }}</th>
              <th class="px-6 py-3 font-medium text-muted-foreground">{{ t('admin.groupRates.fields.updatedAt') }}</th>
              <th class="px-6 py-3 text-right font-medium text-muted-foreground">{{ t('admin.groupRates.fields.actions') }}</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-border/50">
            <tr
              v-for="rate in filteredRates"
              :key="`${rateFocusKey(rate)}\u0000${rate.platform ?? 'all'}`"
              class="transition-colors hover:bg-surface/30"
              :class="focusedRateKey === rateFocusKey(rate) ? 'bg-primary/[0.10] outline outline-1 -outline-offset-1 outline-primary/50' : ''"
              @click="clearRateHighlight"
            >
              <td class="px-4 py-2.5">
                <button type="button" data-site-name-trigger class="font-medium text-foreground hover:text-primary cursor-pointer" aria-haspopup="menu" :aria-expanded="siteMenuRate === rate" :title="siteNameMenuHelp" :aria-label="siteNameMenuHelp" @click="openSiteMenu(rate, $event)">{{ rate.siteName }}</button>
                <div data-account-today-consume class="mt-1 whitespace-nowrap text-xs leading-5 text-muted-foreground tabular-nums" :title="accountConsumptionHint(rate, 'todayConsume')">今日消费：{{ accountConsumptionDisplay(rate, 'todayConsume') }}</div>
                <div data-account-total-consume class="whitespace-nowrap text-xs leading-5 text-muted-foreground tabular-nums" :title="accountConsumptionHint(rate, 'totalConsume')">累计消费：{{ accountConsumptionDisplay(rate, 'totalConsume') }}（已记录合计）</div>
                <div data-account-site-balance class="whitespace-nowrap text-xs leading-5 text-muted-foreground tabular-nums" :title="accountConsumptionHint(rate, 'balance')">整站余额：{{ accountConsumptionDisplay(rate, 'balance') }}</div>
              </td>
              <td class="px-4 py-2.5">
                <div class="flex flex-col items-start gap-1">
                  <span class="break-words font-medium text-foreground">{{ rate.groupName }}</span>
                  <span v-if="!connectionDataKnown" class="text-xs text-muted-foreground">对接状态暂时未知，请刷新读取资料</span>
                  <span v-else-if="isMainAccountMissing(rate)" class="inline-flex rounded-md border border-border/50 px-1.5 py-0.5 text-[10px] font-semibold text-muted-foreground">旧对接待清理</span>
                  <span v-else-if="isRealConnected(rate)" class="inline-flex rounded-md border border-emerald-500/20 bg-emerald-500/10 px-1.5 py-0.5 text-[10px] font-semibold text-emerald-600 dark:text-emerald-300">{{ t('admin.groupRates.status.mapped') }}</span>
                  <span v-if="!rate.deleted && isPricingMapped(rate)" class="inline-flex rounded-md border border-amber-500/20 bg-amber-500/10 px-1.5 py-0.5 text-[10px] font-semibold text-amber-700 dark:text-amber-300">{{ t('admin.groupRates.status.pricingMapped') }}</span>
                </div>
              </td>
              <td class="px-4 py-2.5">
                <div class="flex items-center gap-2">
                  <button type="button" :class="['inline-flex rounded-md border px-2 py-1 text-xs font-semibold uppercase tracking-wider', typeClasses(rate.type)]"
                    :disabled="typeEditBlocked(rate)"
                    :aria-label="typeEditBlocked(rate) ? typeEditBlockedReason : `修改${rate.groupName}的保存分类，仅保存Hub资料，不修改主站`"
                    :title="typeEditBlocked(rate) ? typeEditBlockedReason : '点击修改保存分类，仅保存Hub资料，不修改主站'" @click="openTypeEditor(rate)">
                    {{ typeLabel(rate.type) }}
                  </button>
                  <span v-if="typeEditBlocked(rate)" class="max-w-56 text-xs text-muted-foreground">{{ typeEditBlockedReason }}</span>
                </div>
                <template v-if="rate.platform === 'newapi'">
                  <p class="mt-1 max-w-52 break-words text-xs text-muted-foreground">{{ t('admin.groupCatalog.detected', { value: groupCatalogCategorySummary(readGroupCatalogMetadata(rate)) }) }}</p>
                  <p v-for="notice in groupCatalogNoticeKeys(readGroupCatalogMetadata(rate), adminPlatform === 'sub2api')" :key="notice" class="mt-1 max-w-52 text-xs leading-5 text-muted-foreground">{{ t(notice) }}</p>
                </template>
              </td>
              <td class="px-4 py-2.5">
                <span :class="['inline-flex rounded-md border px-2 py-1 text-xs font-semibold uppercase tracking-wider', platformClasses(rate.platform)]">
                  {{ platformLabel(rate.platform) }}
                </span>
              </td>
              <td class="px-4 py-2.5 tabular-nums">
                <div class="text-[13px] font-semibold text-foreground">{{ formatMultiplier(rate.currentMultiplier) }}</div>
                <div v-if="rate.upstreamMultiplier != null" class="mt-0.5 text-[11px] text-muted-foreground">
                  {{ t('admin.groupRates.fields.multiplierFormula', {
                    upstream: formatMultiplier(rate.upstreamMultiplier),
                    recharge: Number((rate.rechargeRate ?? 1).toFixed(4)).toString(),
                  }) }}
                </div>
              </td>
              <td class="px-4 py-2.5">
                <span v-if="ownGroupCells(rate).kind === 'unknown'" class="text-xs text-muted-foreground">暂时未知</span>
                <div v-for="line in ownGroupCells(rate).lines" :key="line.key" data-own-group-line class="h-5 leading-5 max-w-48 truncate" :title="line.title">{{ line.name }}</div>
              </td>
              <td class="px-4 py-2.5">
                <span v-if="ownGroupCells(rate).kind === 'unknown'" class="text-xs text-muted-foreground">暂时未知</span>
                <div v-for="line in ownGroupCells(rate).lines" :key="line.key" data-sales-line class="h-5 leading-5 whitespace-nowrap tabular-nums" :class="line.valueTone === 'number' ? 'text-[13px] font-semibold text-foreground' : 'text-xs text-muted-foreground'">{{ line.value }}{{ line.suffix }}</div>
              </td>
              <td class="px-4 py-2.5">
                <span v-if="ownGroupCells(rate).kind === 'unknown'" class="text-xs text-muted-foreground">{{ t('admin.groupRates.common.placeholder') }}</span>
                <div v-for="line in ownGroupCells(rate).lines" :key="line.key" data-profit-margin-line class="h-5 leading-5 whitespace-nowrap text-[13px] tabular-nums font-semibold" :class="profitMarginClass(line.profitMargin)">{{ formatProfitMargin(line.profitMargin) }}{{ line.suffix }}</div>
              </td>
              <td class="px-4 py-2.5">
                <button
                  type="button"
                  :class="[
                    'inline-flex rounded-md border px-2.5 py-1 text-xs font-semibold transition-all hover:-translate-y-px hover:shadow-sm focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary focus-visible:ring-offset-2 focus-visible:ring-offset-background',
                    deltaClasses(rate.delta),
                  ]"
                  :title="historyActionLabel(rate)"
                  :aria-label="historyActionLabel(rate)"
                  @click="openHistory(rate)"
                >
                  {{ formatDelta(rate.delta) }}
                </button>
              </td>
              <td class="px-4 py-2.5 text-muted-foreground tabular-nums">{{ formatDateTime(rate.updatedAt) }}</td>
              <td class="px-4 py-2.5 text-right">
                <div v-if="!rate.deleted && connectionDataKnown" class="flex flex-col items-end gap-1">
                  <div v-if="!realConnectionsForRate(rate).length || canAppendAccount(rate)" class="flex flex-wrap justify-end gap-1.5">
                    <Button variant="secondary" size="sm" class="!h-7 gap-1 whitespace-nowrap !px-2.5 !text-xs text-primary" :disabled="isActionLoading || isCheckingConnections || isAnyDialogOpen || realConnectionsForRate(rate).some(connectionOperationBlocked)" @click="openConnector(rate)">
                      <Link2 class="h-3 w-3" />
                      {{ canAppendAccount(rate) ? '添加对接' : t('admin.groupRates.actions.connect') }}
                    </Button>
                    <Button v-if="adminPlatform === 'sub2api'" variant="secondary" size="sm" class="!h-7 whitespace-nowrap !px-2.5 !text-xs" :disabled="isActionLoading || isCheckingConnections || isAnyDialogOpen || realConnectionsForRate(rate).some(connectionOperationBlocked)" @click="openConnector(rate, true)">按请求号登记</Button>
                  </div>
                  <div v-for="conn in realConnectionsForRate(rate)" :key="conn.id" :data-connection-id="conn.id" class="flex w-full max-w-56 flex-col items-stretch gap-1.5 border-b border-border/40 pb-2">
                    <p class="max-w-full break-words text-xs font-medium">{{ conn.adminAccountName || '主站账号' }} · #{{ conn.adminAccountId }}</p>
                    <span v-if="conn.ownGroupNames?.length" class="break-words text-xs text-muted-foreground">{{ conn.ownGroupNames.join('、') }}{{ conn.pricingMappingEnabled ? ' · 已加入调价' : '' }}</span>
                    <span v-if="conn.upstreamKeyId" class="text-xs text-muted-foreground">Key #{{ conn.upstreamKeyId }}{{ usesSharedKey(conn) ? ' · 共用账单' : '' }}</span>
                  <span v-if="conn.status !== 'missing' && connectionOperationBlocked(conn)" class="max-w-56 text-xs text-muted-foreground">{{ operationBlockedReason }}</span>

                  <Button
                    v-if="canEditMainSiteGroups(rate, conn)"
                    variant="secondary"
                    size="sm"
                    class="!h-7 gap-1 whitespace-nowrap !px-2.5 !text-xs"
                    :disabled="isActionLoading || isDisconnecting || connectionOperationBlocked(conn)"
                    :title="connectionOperationBlocked(conn) ? operationBlockedReason : t('admin.groupRates.groupEditor.actionHint')"
                    @click="openGroupEditor(rate, conn)"
                  >{{ t('admin.groupRates.groupEditor.action') }}</Button>
                  <p v-if="conn.status === 'missing'" class="max-w-56 text-xs text-muted-foreground">旧对接尚未清理完成，原记录不会用于日常调度。请稍后重新核对。</p>
                  <Button
                    v-else-if="activeConnection(conn)"
                    variant="destructive"
                    size="sm"
                    class="!h-7 gap-1 whitespace-nowrap !px-2.5 !text-xs"
                    :disabled="isActionLoading || isDisconnecting || connectionOperationBlocked(conn)"
                    :title="connectionOperationBlocked(conn) ? operationBlockedReason : undefined"
                    @click="openDisconnect(rate, conn)"
                  >
                    <X class="h-3 w-3" />
                    {{ t('admin.groupRates.disconnect.action') }}
                  </Button>
                  </div>

                </div>
              </td>
            </tr>
          </tbody>
        </table>
      </div>

      <div class="flex flex-col gap-3 border-t border-border/50 bg-surface-elevated/30 px-4 py-4 text-sm text-muted-foreground sm:flex-row sm:items-center sm:justify-between">
        <div class="flex flex-wrap items-center gap-x-4 gap-y-1">
          <span>{{ t('admin.groupRates.pagination.total', { total }) }}</span>
          <span>{{ t('admin.groupRates.pagination.pageSize', { pageSize }) }}</span>
          <span>{{ t('admin.groupRates.pagination.currentPage', { page, totalPages }) }}</span>
        </div>

        <div class="flex items-center gap-2">
          <Button variant="secondary" size="sm" :disabled="!canGoPrevious || isCheckingConnections || isAnyDialogOpen" @click="goToPage(page - 1)">
            {{ t('admin.groupRates.pagination.previous') }}
          </Button>
          <Button variant="secondary" size="sm" :disabled="!canGoNext || isCheckingConnections || isAnyDialogOpen" @click="goToPage(page + 1)">
            {{ t('admin.groupRates.pagination.next') }}
          </Button>
        </div>
      </div>
    </div>

    <p data-account-consumption-hint class="shrink-0 text-xs leading-5 text-muted-foreground">今日消费和累计消费是该主站账号对应上游 Key 的金额；累计只统计 Hub 按新加坡日期已保存的天数，不是上游账单全部历史；整站余额来自上游管理上次同步。页面不会重新查询上游或修改主站。今日消费、整站余额需要更新时，请先在上游管理同步，再点‘刷新数据’；累计消费需要更新时，请到首页成本区点‘刷新账号统计’，再点‘刷新数据’。</p>
      <p data-site-name-menu-hint class="shrink-0 text-xs leading-5 text-muted-foreground">{{ siteNameMenuHelp }}</p>

    <div v-if="isHistoryOpen" class="fixed inset-0 z-50 flex items-center justify-center bg-background/80 p-4 backdrop-blur-sm">
      <div data-group-rates-dialog role="dialog" aria-modal="true" aria-labelledby="group-rate-history-title" tabindex="-1" class="max-h-[calc(100dvh-2rem)] w-full max-w-4xl overflow-hidden overscroll-contain rounded-xl border border-border/50 bg-card shadow-xl">
        <div class="flex items-start justify-between gap-4 border-b border-border/50 p-6">
          <div>
            <h2 id="group-rate-history-title" class="text-xl font-semibold text-foreground">{{ historyTitle }}</h2>
            <p v-if="selectedRate" class="mt-2 text-sm text-muted-foreground">
              {{ t('admin.groupRates.history.subtitle', { platform: platformLabel(selectedRate.platform) }) }}
            </p>
          </div>
          <button class="rounded-lg p-2 text-muted-foreground transition-colors hover:bg-surface-line hover:text-foreground" @click="closeHistory">
            <X class="h-5 w-5" />
            <span class="sr-only">{{ t('admin.groupRates.actions.closeHistory') }}</span>
          </button>
        </div>

        <div v-if="historyErrorKey" class="m-6 flex items-start gap-3 rounded-xl border border-warning/20 bg-warning/10 p-4 text-sm text-warning">
          <AlertCircle class="mt-0.5 h-4 w-4 shrink-0" />
          <span>{{ t(historyErrorKey) }}</span>
        </div>

        <div v-if="isHistoryLoading" class="flex min-h-[260px] items-center justify-center text-muted-foreground">
          <Loader2 class="mr-2 h-5 w-5 animate-spin" />
          {{ t('admin.groupRates.history.loading') }}
        </div>

        <div v-else-if="history.length === 0" class="flex min-h-[260px] flex-col items-center justify-center px-6 text-center">
          <History class="h-8 w-8 text-muted-foreground" />
          <h3 class="mt-4 font-semibold text-foreground">{{ t('admin.groupRates.history.emptyTitle') }}</h3>
          <p class="mt-2 text-sm text-muted-foreground">{{ t('admin.groupRates.history.emptyDescription') }}</p>
        </div>

        <div v-else class="max-h-[60vh] overflow-auto">
          <table class="w-full min-w-[680px] text-left text-sm">
            <thead class="sticky top-0 border-b border-border/50 bg-surface-elevated">
              <tr>
                <th class="px-6 py-3 font-medium text-muted-foreground">{{ t('admin.groupRates.fields.siteName') }}</th>
                <th class="px-6 py-3 font-medium text-muted-foreground">{{ t('admin.groupRates.fields.groupName') }}</th>
                <th class="px-6 py-3 font-medium text-muted-foreground">{{ t('admin.groupRates.fields.type') }}</th>
                <th class="px-6 py-3 font-medium text-muted-foreground">{{ t('admin.groupRates.fields.platform') }}</th>
                <th class="px-6 py-3 font-medium text-muted-foreground">{{ t('admin.groupRates.history.multiplier') }}</th>
                <th class="px-6 py-3 font-medium text-muted-foreground">{{ t('admin.groupRates.history.delta') }}</th>
                <th class="px-6 py-3 font-medium text-muted-foreground">{{ t('admin.groupRates.history.createdAt') }}</th>
              </tr>
            </thead>
            <tbody class="divide-y divide-border/50">
              <tr v-for="(row, index) in history" :key="historyRowKey(row, index)" class="transition-colors hover:bg-surface/30">
                <td class="px-6 py-4 font-medium text-foreground">{{ row.siteName }}</td>
                <td class="px-6 py-4 text-foreground">
                  <div class="flex items-center gap-1.5">
                    <span>{{ row.groupName }}</span>
                  </div>
                </td>
                <td class="px-6 py-4 text-muted-foreground">{{ typeLabel(row.type) }}</td>
                <td class="px-6 py-4 text-muted-foreground">{{ platformLabel(row.platform) }}</td>
                <td class="px-6 py-4">
                  <span class="font-semibold text-foreground">{{ formatMultiplier(row.currentMultiplier ?? row.multiplier) }}</span>
                  <span v-if="row.currentMultiplier !== null && row.currentMultiplier !== row.multiplier" class="ml-1 text-[10px] text-muted-foreground">{{ formatMultiplier(row.multiplier) }}</span>
                </td>
                <td class="px-6 py-4">
                  <span
                    class="inline-flex items-center rounded-md border px-2 py-0.5 text-xs font-semibold"
                    :class="deltaClasses(row.delta)"
                  >
                    {{ formatDelta(row.delta) }}
                  </span>
                </td>
                <td class="px-6 py-4 text-muted-foreground">{{ formatDateTime(row.createdAt) }}</td>
              </tr>
            </tbody>
          </table>
        </div>
      </div>
    </div>

    <div v-if="editingRate" class="fixed inset-0 z-50 flex items-center justify-center bg-background/80 p-4 backdrop-blur-sm">
      <div data-group-rates-dialog role="dialog" aria-modal="true" aria-labelledby="group-rate-edit-title" tabindex="-1" class="max-h-[calc(100dvh-2rem)] w-full max-w-md overflow-y-auto overscroll-contain rounded-xl border border-border/50 bg-card shadow-xl">
        <div class="flex items-start justify-between gap-4 border-b border-border/50 p-6">
          <div>
            <h2 id="group-rate-edit-title" class="text-xl font-semibold text-foreground">{{ editTypeTitle }}</h2>
            <p class="mt-2 text-sm text-muted-foreground">{{ t('admin.groupRates.edit.description') }}</p>
          </div>
          <button class="rounded-lg p-2 text-muted-foreground transition-colors hover:bg-surface-line hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary" :aria-label="t('admin.groupRates.actions.cancel')" :disabled="isActionLoading" @click="closeTypeEditor">
            <X class="h-5 w-5" />
            <span class="sr-only">{{ t('admin.groupRates.actions.closeEdit') }}</span>
          </button>
        </div>

        <form class="space-y-5 p-6" @submit.prevent="submitTypeEditor">
          <label class="block space-y-2">
            <span class="text-sm font-medium text-foreground">{{ t('admin.groupRates.edit.typeLabel') }}</span>
            <select
              v-model="editTypeValue"
              class="h-11 w-full rounded-xl border border-border/70 bg-surface px-4 text-sm text-foreground outline-none transition focus:border-primary focus:ring-1 focus:ring-primary"
              :disabled="isActionLoading"
            >
              <option value="">{{ t('admin.groupRates.edit.typePlaceholder') }}</option>
              <option v-for="type in editTypeOptions" :key="type" :value="type">{{ typeLabel(type) }}</option>
            </select>
          </label>

          <div class="flex justify-end gap-2">
            <Button type="button" variant="secondary" :disabled="isActionLoading" @click="closeTypeEditor">
              {{ t('admin.groupRates.actions.cancel') }}
            </Button>
            <Button type="submit" class="gap-2" :disabled="isActionLoading">
              <Loader2 v-if="isActionLoading" class="h-4 w-4 animate-spin" />
              {{ t('admin.groupRates.actions.saveType') }}
            </Button>
          </div>
        </form>
      </div>
    </div>

    <div v-if="connectingRate" class="fixed inset-0 z-50 flex items-center justify-center bg-background/80 p-4 backdrop-blur-sm">
      <div data-group-rates-dialog role="dialog" aria-modal="true" aria-labelledby="group-rate-connect-title" tabindex="-1" class="max-h-[calc(100dvh-2rem)] w-full max-w-2xl overflow-y-auto overscroll-contain rounded-lg border border-border/60 bg-card shadow-xl">
        <div class="flex items-start justify-between gap-4 border-b border-border/50 p-6">
          <div class="min-w-0 flex-1">
            <h2 id="group-rate-connect-title" class="break-words text-xl font-semibold text-foreground">
              {{ t('admin.groupRates.connect.titleWithGroup', { site: connectingRate.siteName, group: connectingRate.groupName }) }}
            </h2>
            <p class="mt-2 text-sm text-muted-foreground">
              {{ verifyByRequest ? '选已有主站账号。调度站按最近一次请求号到所选站点查账，确认 Key 属于这个分组后登记。保留主站地址和 Key。' : adminPlatform === 'sub2api' ? '选择新建资源或使用已有资源，按你的选择建立对接。' : connectMode === 'bind' ? t('admin.groupRates.connect.bindDescription') : automaticConnectDescription }}
            </p>
          </div>
          <button class="shrink-0 rounded-lg p-2 text-muted-foreground transition-colors hover:bg-surface-line hover:text-foreground" :disabled="isActionLoading" @click="closeConnector">
            <X class="h-5 w-5" />
            <span class="sr-only">{{ t('admin.groupRates.actions.closeConnect') }}</span>
          </button>
        </div>

        <form class="space-y-5 p-6" @submit.prevent="submitConnector">
          <fieldset class="contents" :disabled="connectFormLocked">
          <div v-if="adminPlatform === 'sub2api' && !verifyByRequest" class="grid gap-3 sm:grid-cols-2">
            <div class="rounded-xl border border-border/60 bg-surface/50 p-3 space-y-2" role="group" aria-label="上游 Key">
              <p class="text-sm font-semibold text-foreground">上游 Key</p>
              <div class="flex flex-wrap gap-2">
                <Button type="button" size="sm" :disabled="connectFormLocked" :variant="connectKeyMode === 'new' ? 'default' : 'secondary'" :aria-pressed="connectKeyMode === 'new'" @click="setConnectKeyMode('new')">新建 Key</Button>
                <Button type="button" size="sm" :disabled="connectFormLocked" :variant="connectKeyMode === 'existing' ? 'default' : 'secondary'" :aria-pressed="connectKeyMode === 'existing'" @click="setConnectKeyMode('existing')">使用已有 Key</Button>
              </div>
              <p class="text-xs leading-5 text-muted-foreground">{{ connectKeyMode === 'existing' ? '从当前上游分组选择已有 Key，提交时需要读取完整 Key。已有资源不会被删除。' : connectingRate.platform === 'newapi' ? '在当前上游分组创建专用 Key，需要创建、查找新 Key 和读取完整 Key 的权限。导入失败时可能需要清理本次新建的 Key。' : '在当前上游分组创建专用 Key，创建时由上游返回完整 Key，需要创建权限。导入失败时可能需要清理本次新建的 Key。' }}</p>
            </div>
            <div class="rounded-xl border border-border/60 bg-surface/50 p-3 space-y-2" role="group" aria-label="主站账号">
              <p class="text-sm font-semibold text-foreground">主站账号</p>
              <div class="flex flex-wrap gap-2">
                <Button type="button" size="sm" :disabled="connectFormLocked" :variant="connectAccountMode === 'new' ? 'default' : 'secondary'" :aria-pressed="connectAccountMode === 'new'" @click="setConnectAccountMode('new')">新建账号</Button>
                <Button type="button" size="sm" :disabled="connectFormLocked" :variant="connectAccountMode === 'existing' ? 'default' : 'secondary'" :aria-pressed="connectAccountMode === 'existing'" @click="setConnectAccountMode('existing')">使用已有账号</Button>
              </div>
              <p class="text-xs leading-5 text-muted-foreground">{{ connectAccountMode === 'new' ? '按下方设置新建主站账号。' : '保留原账号配置；如需换上游，将只修改上游地址与 Key。' }}</p>
            </div>
          </div>
          <p v-if="adminPlatform === 'sub2api' && !verifyByRequest && connectCatalogBlocked" class="text-xs leading-5 text-warning">{{ automaticConnectDescription }}</p>
          <p v-if="adminPlatform === 'sub2api' && !verifyByRequest && (usingExistingKey || usingExistingAccount)" class="text-xs leading-5 text-muted-foreground">已有资源由你管理；解除时仅清除本地关联，不会删除原有账号或 Key。</p>
          <div v-if="adminPlatform !== 'sub2api'" class="grid gap-3 sm:grid-cols-2">
            <button
              type="button"
              :class="[
                'flex min-h-24 items-start gap-3 rounded-lg border p-4 text-left transition-colors',
                connectMode === 'real'
                  ? 'border-primary bg-primary/5 text-foreground'
                  : 'border-border/60 bg-surface text-muted-foreground hover:border-primary/40 hover:text-foreground'
              ]"
              :disabled="connectFormLocked"
              @click="setConnectMode('real')"
            >
              <span class="flex h-9 w-9 shrink-0 items-center justify-center rounded-md bg-primary/10 text-primary">
                <Sparkles class="h-4 w-4" />
              </span>
              <span class="min-w-0">
                <span class="flex items-center gap-2 text-sm font-semibold">
                  {{ t('admin.groupRates.connect.modeReal') }}
                  <Check v-if="connectMode === 'real'" class="h-4 w-4 text-primary" />
                </span>
                <span class="mt-1 block text-xs leading-5 text-muted-foreground">{{ automaticConnectDescription }}</span>
              </span>
            </button>
            <button
              type="button"
              :class="[
                'flex min-h-24 items-start gap-3 rounded-lg border p-4 text-left transition-colors',
                connectMode === 'bind'
                  ? 'border-primary bg-primary/5 text-foreground'
                  : 'border-border/60 bg-surface text-muted-foreground hover:border-primary/40 hover:text-foreground'
              ]"
              :disabled="connectFormLocked"
              @click="setConnectMode('bind')"
            >
              <span class="flex h-9 w-9 shrink-0 items-center justify-center rounded-md bg-primary/10 text-primary">
                <Link2 class="h-4 w-4" />
              </span>
              <span class="min-w-0">
                <span class="flex items-center gap-2 text-sm font-semibold">
                  {{ t('admin.groupRates.connect.modeBind') }}
                  <Check v-if="connectMode === 'bind'" class="h-4 w-4 text-primary" />
                </span>
                <span class="mt-1 block text-xs leading-5 text-muted-foreground">{{ t('admin.groupRates.connect.bindDescription') }}</span>
              </span>
            </button>
          </div>

          <div class="rounded-xl border border-border/50 bg-surface/50 p-4 space-y-3">
            <div class="flex items-center justify-between">
              <span class="text-xs font-medium text-muted-foreground">{{ t('admin.groupRates.connect.upstreamSiteLabel') }}</span>
              <span class="min-w-0 break-words text-right text-sm font-medium text-foreground">{{ connectingRate?.siteName }}</span>
            </div>
            <div class="flex items-center justify-between">
              <span class="text-xs font-medium text-muted-foreground">{{ t('admin.groupRates.connect.upstreamGroupNameLabel') }}</span>
              <span class="min-w-0 break-words text-right text-sm font-medium text-foreground">{{ connectingRate?.groupName }}</span>
            </div>
            <div class="flex items-center justify-between">
              <span class="text-xs font-medium text-muted-foreground">{{ t('admin.groupRates.connect.upstreamMultiplierLabel') }}</span>
              <span class="text-sm font-semibold text-primary">{{ formatMultiplier(connectingRate?.currentMultiplier ?? null) }}</span>
            </div>
            <div class="flex items-center justify-between">
              <span class="text-xs font-medium text-muted-foreground">{{ t('admin.groupRates.connect.upstreamPlatformLabel') }}</span>
              <span :class="['inline-flex rounded-md border px-2 py-0.5 text-xs font-semibold uppercase tracking-wider', platformClasses(connectingRate?.platform ?? null)]">
                {{ platformLabel(connectingRate?.platform ?? null) }}
              </span>
            </div>
            <div v-if="isNewAPICatalogImport" class="space-y-1 text-sm text-muted-foreground" data-import-platforms>
              <p>{{ t('admin.groupCatalog.savedClassification', { value: connectingRate.type?.trim() || t('admin.groupCatalog.unset') }) }}</p>
              <p class="break-words">{{ t('admin.groupCatalog.detected', { value: groupCatalogCategorySummary(connectCatalog) }) }}</p>
              <p v-if="!connectCatalogBlocked">{{ t('admin.groupRates.connect.accountPlatform', { platform: connectAccountPlatform ? importPlatformLabel(connectAccountPlatform) : t('admin.groupCatalog.selectPlatform') }) }}</p>
              <p v-for="notice in groupCatalogNoticeKeys(connectCatalog, true)" :key="notice" class="text-xs leading-5">{{ t(notice) }}</p>
            </div>
          </div>

          <p v-if="adminPlatform === 'sub2api' && !verifyByRequest && connectingRate?.platform === 'newapi' && (usingExistingAccount || !connectCatalogBlocked)" class="text-xs leading-5 text-muted-foreground">
            {{ !usingExistingAccount ? '新建主站账号时会同时登记这个上游 Key 的分组（只在 Key 指定固定分组时），只供主站读取公开倍率和显示，不会修改成本倍率或调度。' : '开启定时登记后，已有账号的上游分组将在下一次任务中核对。' }}
          </p>

          <p v-if="!isAdminReady" class="text-sm text-warning" data-import-admin-unavailable>{{ t('admin.groupRates.connect.adminUnavailable') }}</p>

          <!-- Sub2API 自动创建使用显式账号平台，源分类只初始化默认。 -->
          <div v-if="needsGroupTypeSelection && !connectCatalogBlocked" class="space-y-2">
            <span class="text-sm font-medium text-foreground">{{ t(isC5Import ? 'admin.groupRates.connect.accountPlatformLabel' : 'admin.groupRates.connect.groupTypeLabel') }}</span>
            <div class="relative">
              <select
                v-model="selectedGroupType"
                data-import-platform-select
                class="h-10 w-full rounded-xl border border-border/50 bg-surface px-3 pr-8 text-sm text-foreground outline-none appearance-none transition-all focus:border-primary focus:ring-1 focus:ring-primary"
                :disabled="connectFormLocked"
              >
                <option value="">{{ t('admin.groupRates.connect.groupTypePlaceholder') }}</option>
                <option value="openai">{{ t('admin.groupRates.connect.groupTypeOpenai') }}</option>
                <option value="anthropic">{{ t('admin.groupRates.connect.groupTypeAnthropic') }}</option>
                <option value="gemini">{{ t('admin.groupRates.connect.groupTypeGemini') }}</option>
                <option value="antigravity">{{ t('admin.groupRates.connect.groupTypeAntigravity') }}</option>
                <option v-if="isC5Import" value="grok">{{ t('admin.groupRates.connect.groupTypeGrok') }}</option>
                <option v-if="isC5Import" value="kimi">{{ t('admin.groupRates.connect.groupTypeKimi') }}</option>
                <option v-if="isC5Import" value="zhipu">{{ t('admin.groupRates.connect.groupTypeZhipu') }}</option>
                <option v-if="isC5Import" value="deepseek">{{ t('admin.groupRates.connect.groupTypeDeepseek') }}</option>
                <option v-if="isC5Import" value="minimax">{{ t('admin.groupRates.connect.groupTypeMinimax') }}</option>
              </select>
              <div class="pointer-events-none absolute right-3 top-1/2 -translate-y-1/2 text-muted-foreground">
                <ChevronDown class="h-3.5 w-3.5" />
              </div>
            </div>
            <p v-if="isC5Import" class="text-xs leading-5 text-muted-foreground">账号名将带所选主站账号平台，例如 A-GPT-【站点】-0.15x；平台名称只表示账号平台，不保证实际支持的全部模型。不会改已有账号名称。</p>
            <p v-if="isC5Import" class="text-xs leading-5 text-muted-foreground" data-import-platform-hint>{{ usingExistingKey ? '默认按上游分类或识别结果选择，你可以手动修改。这里只确定新建主站账号的平台，所选上游 Key 不会新建或删除。' : t(isNewAPICatalogImport ? 'admin.groupCatalog.defaultHelp' : 'admin.groupRates.connect.accountPlatformHint') }}</p>
            <p v-if="isNewAPICatalogImport && !defaultConnectPlatform" class="text-xs leading-5 text-muted-foreground">{{ t('admin.groupCatalog.selectManually') }}</p>
            <p v-if="isNewAPICatalogImport && connectCatalogPlatformMismatch" class="text-xs leading-5 text-warning">{{ t('admin.groupCatalog.differentPlatform') }}</p>
            <p v-if="isC5Import && connectAccountPlatform === 'grok'" class="text-xs leading-5 text-muted-foreground">{{ t('admin.groupRates.connect.grokImportHint') }}</p>
          </div>

          <!-- new-api admin：渠道类型选择 -->
          <div v-if="needsChannelTypeSelection && !connectCatalogBlocked" class="space-y-2">
            <span class="text-sm font-medium text-foreground">{{ t('admin.groupRates.connect.channelTypeLabel') }}</span>
            <div class="relative">
              <select
                v-model.number="selectedChannelType"
                class="h-10 w-full rounded-xl border border-border/50 bg-surface px-3 pr-8 text-sm text-foreground outline-none appearance-none transition-all focus:border-primary focus:ring-1 focus:ring-primary"
                :disabled="connectFormLocked"
              >
                <option :value="0">{{ t('admin.groupRates.connect.channelTypePlaceholder') }}</option>
                <option v-for="ct in filteredChannelTypes" :key="ct.id" :value="ct.id">{{ ct.name }}</option>
              </select>
              <div class="pointer-events-none absolute right-3 top-1/2 -translate-y-1/2 text-muted-foreground">
                <ChevronDown class="h-3.5 w-3.5" />
              </div>
            </div>
          </div>

          <div v-if="usingExistingKey" class="space-y-2">
            <span class="text-sm font-medium text-foreground">{{ t('admin.groupRates.connect.bindSelectKey') }}</span>
            <div v-if="isLoadingKeys" class="flex items-center justify-center py-6 text-muted-foreground">
              <Loader2 class="mr-2 h-4 w-4 animate-spin" />
              {{ t('admin.groupRates.connect.bindKeysLoading') }}
            </div>
            <p v-else-if="upstreamKeysError" role="alert" class="text-sm text-warning break-words">{{ upstreamKeysError }}</p>
            <div v-else-if="upstreamKeys.length === 0" class="px-4 py-6 text-center text-sm text-muted-foreground">
              {{ t('admin.groupRates.connect.bindKeysEmpty') }}
            </div>
            <div v-else class="max-h-48 overflow-auto rounded-xl border border-border/50 bg-surface divide-y divide-border/30">
              <label
                v-for="keyItem in upstreamKeys"
                :key="keyItem.id"
                :class="[
                  'flex items-center gap-3 px-4 py-2.5 cursor-pointer transition-colors',
                  selectedKeyId === keyItem.id ? 'bg-primary/5' : 'hover:bg-surface-elevated'
                ]"
              >
                <input
                  type="radio"
                  :value="keyItem.id"
                  :checked="selectedKeyId === keyItem.id"
                  class="h-4 w-4 border-border text-primary focus:ring-primary"
                  :disabled="connectFormLocked"
                  @change="selectedKeyId = keyItem.id"
                />
                <div class="flex-1 min-w-0">
                  <div class="text-sm font-medium text-foreground truncate">{{ keyItem.name }}</div>
                  <div v-if="adminPlatform === 'sub2api'" class="text-xs text-muted-foreground truncate">Key 编号 {{ keyItem.id }}</div>
                  <div v-else-if="keyItem.keyPreview" class="text-xs text-muted-foreground font-mono truncate">{{ keyItem.keyPreview }}</div>
                </div>
                <span v-if="keyItem.groupName" class="inline-flex rounded-md border border-border/50 bg-surface-elevated px-1.5 py-0.5 text-[10px] font-semibold uppercase tracking-wider text-muted-foreground shrink-0">
                  {{ keyItem.groupName }}
                </span>
                <span
                  :class="[
                    'inline-flex rounded-md border px-1.5 py-0.5 text-[10px] font-semibold shrink-0',
                    isActiveResourceStatus(keyItem.status)
                      ? 'border-emerald-400/30 bg-emerald-500/10 text-emerald-600 dark:text-emerald-300'
                      : 'border-border/60 bg-surface-elevated text-muted-foreground'
                  ]"
                >
                  {{ resourceStatusLabel(keyItem.status) }}
                </span>
              </label>
            </div>
          </div>

          <section v-if="isC5Import && !connectCatalogBlocked" class="space-y-4" aria-labelledby="import-account-settings-title">
            <div v-if="!isNewAPICatalogImport" class="space-y-1 text-sm text-muted-foreground" data-import-platforms>
              <p>{{ t('admin.groupRates.connect.upstreamGroupType', { platform: connectUpstreamPlatform ? importPlatformLabel(connectUpstreamPlatform) : t('admin.groupRates.connect.unclassified') }) }}</p>
              <p>{{ t('admin.groupRates.connect.accountPlatform', { platform: connectAccountPlatform ? importPlatformLabel(connectAccountPlatform) : t('admin.groupRates.connect.accountPlatformPending') }) }}</p>
            </div>
            <h3 id="import-account-settings-title" class="text-sm font-semibold text-foreground">{{ t('admin.groupRates.connect.importSettings.title') }}</h3>
            <div class="grid gap-4 sm:grid-cols-2">
              <div class="space-y-2">
                <label for="import-priority" class="text-sm font-medium text-foreground">Priority</label>
                <div class="flex gap-2">
                  <button type="button" :aria-pressed="connectPriorityMode === 'automatic'" :disabled="connectFormLocked" class="rounded-lg border border-border/60 px-3 py-1.5 text-sm" :class="connectPriorityMode === 'automatic' ? 'border-primary bg-primary/5 text-primary' : 'text-muted-foreground'" @click="setConnectPriorityMode('automatic')">{{ t('admin.groupRates.connect.importSettings.automatic') }}</button>
                  <button type="button" :aria-pressed="connectPriorityMode === 'manual'" :disabled="connectFormLocked" class="rounded-lg border border-border/60 px-3 py-1.5 text-sm" :class="connectPriorityMode === 'manual' ? 'border-primary bg-primary/5 text-primary' : 'text-muted-foreground'" @click="setConnectPriorityMode('manual')">{{ t('admin.groupRates.connect.importSettings.manual') }}</button>
                </div>
                <input id="import-priority" v-model="connectPriority" type="number" step="1" :min="connectPriorityMode === 'manual' ? 1 : 10" :max="connectPriorityMode === 'manual' ? 9 : 2147483647" :disabled="connectFormLocked" :aria-invalid="Boolean(connectPriorityError)" aria-describedby="import-priority-help" class="h-10 w-full rounded-xl border border-border/50 bg-surface px-3 text-sm text-foreground outline-none focus:border-primary focus:ring-1 focus:ring-primary" />
                <p id="import-priority-help" class="text-xs leading-5" :class="connectPriorityError ? 'text-warning' : 'text-muted-foreground'">{{ connectPriorityError || t(connectPriorityMode === 'manual' ? 'admin.groupRates.connect.importSettings.manualHint' : 'admin.groupRates.connect.importSettings.automaticHint') }}</p>
              </div>
              <div class="space-y-2">
                <label for="import-concurrency" class="text-sm font-medium text-foreground">{{ t('admin.groupRates.connect.importSettings.concurrency') }}</label>
                <input id="import-concurrency" v-model="connectConcurrency" type="number" min="1" max="1000" step="1" :disabled="connectFormLocked" :aria-invalid="Boolean(connectConcurrencyError)" aria-describedby="import-concurrency-help" class="h-10 w-full rounded-xl border border-border/50 bg-surface px-3 text-sm text-foreground outline-none focus:border-primary focus:ring-1 focus:ring-primary" />
                <p id="import-concurrency-help" class="text-xs leading-5" :class="connectConcurrencyError ? 'text-warning' : 'text-muted-foreground'">{{ connectConcurrencyError || t('admin.groupRates.connect.importSettings.concurrencyHint') }}</p>
              </div>
            </div>
            <div class="space-y-1 text-xs leading-5 text-muted-foreground" data-import-priority-explain>
              <p>{{ t('admin.groupRates.connect.importSettings.priorityModeExplain') }}</p>
              <p>{{ t('admin.groupRates.connect.importSettings.priorityStrategyExplain') }}</p>
            </div>
            <div class="flex items-center justify-between gap-4 rounded-xl border border-border/50 bg-surface px-4 py-3">
              <div class="min-w-0 space-y-1">
                <p class="text-sm font-medium text-foreground">{{ t('admin.groupRates.connect.importSettings.passthrough') }}</p>
                <p v-if="!supportsConnectPassthrough" class="text-xs text-muted-foreground">{{ t('admin.groupRates.connect.importSettings.passthroughUnsupported') }}</p>
                <p v-if="!connectPassthrough" class="text-xs leading-5 text-muted-foreground">{{ t('admin.groupRates.connect.importSettings.modelSyncHint') }}</p>
              </div>
              <button v-if="supportsConnectPassthrough" type="button" role="switch" :aria-label="t('admin.groupRates.connect.importSettings.passthrough')" :aria-checked="connectPassthrough" :disabled="connectFormLocked" class="relative inline-flex h-6 w-11 shrink-0 rounded-full border-2 border-transparent transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary/50 disabled:opacity-50" :class="connectPassthrough ? 'bg-primary' : 'bg-muted'" @click="connectPassthrough = !connectPassthrough"><span class="pointer-events-none inline-block h-5 w-5 rounded-full bg-white shadow-sm transition-transform" :class="connectPassthrough ? 'translate-x-5' : 'translate-x-0'" /></button>
            </div>
            <div class="flex items-center justify-between gap-4 rounded-xl border border-border/50 bg-surface px-4 py-3">
              <span class="text-sm font-medium text-foreground">Pool Mode</span>
              <button type="button" role="switch" aria-label="Pool Mode" :aria-checked="connectPoolMode" :disabled="connectFormLocked" class="relative inline-flex h-6 w-11 shrink-0 rounded-full border-2 border-transparent transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary/50 disabled:opacity-50" :class="connectPoolMode ? 'bg-primary' : 'bg-muted'" @click="connectPoolMode = !connectPoolMode"><span class="pointer-events-none inline-block h-5 w-5 rounded-full bg-white shadow-sm transition-transform" :class="connectPoolMode ? 'translate-x-5' : 'translate-x-0'" /></button>
            </div>
            <div class="flex items-center justify-between gap-4 rounded-xl border border-border/50 bg-surface px-4 py-3">
              <span class="text-sm font-medium text-foreground">{{ t('admin.groupRates.connect.importSettings.probe') }}</span>
              <button type="button" role="switch" :aria-label="t('admin.groupRates.connect.importSettings.probe')" :aria-checked="connectProbeEnabled" :disabled="connectFormLocked" class="relative inline-flex h-6 w-11 shrink-0 rounded-full border-2 border-transparent transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary/50 disabled:opacity-50" :class="connectProbeEnabled ? 'bg-primary' : 'bg-muted'" @click="connectProbeEnabled = !connectProbeEnabled"><span class="pointer-events-none inline-block h-5 w-5 rounded-full bg-white shadow-sm transition-transform" :class="connectProbeEnabled ? 'translate-x-5' : 'translate-x-0'" /></button>
            </div>
          </section>

          <div v-if="usingExistingAccount" class="space-y-2">
            <label for="existing-admin-group" class="flex items-center gap-2 text-sm font-medium text-foreground">
              <ServerCog class="h-4 w-4 text-primary" />
              {{ t('admin.groupRates.connect.bindSelectAdminGroup') }}
            </label>
            <div class="relative">
              <select
                id="existing-admin-group"
                :value="selectedAdminGroupId"
                class="h-11 w-full appearance-none rounded-lg border border-border/60 bg-surface px-3 pr-9 text-sm text-foreground outline-none transition focus:border-primary focus:ring-1 focus:ring-primary"
                :disabled="connectFormLocked"
                @change="handleAdminGroupChange"
              >
                <option value="">{{ t('admin.groupRates.connect.bindAdminGroupPlaceholder') }}</option>
                <option v-for="group in ownGroups" :key="group.id" :value="group.id">
                  {{ group.groupName }}{{ adminPlatform === 'sub2api' && group.platform?.trim().toLowerCase() === 'composite' ? ' · ' + importPlatformLabel('composite') : '' }} · {{ formatMultiplier(group.multiplier) }} · 利润率 {{ formatProfitMargin(connectGroupProfit(group.multiplier).margin) }}
                </option>
              </select>
              <ChevronDown class="pointer-events-none absolute right-3 top-1/2 h-4 w-4 -translate-y-1/2 text-muted-foreground" />
            </div>
            <p v-if="!hasLoadedMappingOptions" class="text-xs leading-5 text-warning">{{ isActionLoading ? '正在读取主站分组…' : '主站分组未能读取，请按具体原因处理后重新打开导入窗口。' }}</p>
            <p data-bind-profit-help class="text-xs leading-5 text-muted-foreground">下拉选项里的利润率，是假设账号放进该分组时的估算：（该分组倍率－上方“上游倍率”）÷该分组倍率，只用于参考，不会修改主站。显示“—”表示该分组倍率不大于零（主站没有返回倍率时也按 0 显示），或上方“上游倍率”缺失；前者请到主站检查分组倍率，后者请到上游管理同步后点‘刷新数据’。</p>
          </div>

          <div v-if="usingExistingAccount && selectedAdminGroupId" class="space-y-2">
            <p v-if="adminPlatform === 'sub2api' && ownGroups.some(group => group.id === selectedAdminGroupId && group.platform?.trim().toLowerCase() === 'composite')" class="text-xs leading-5 text-muted-foreground">{{ t('admin.groupRates.connect.compositeAccountHint') }}</p>
            <span class="flex items-center gap-2 text-sm font-medium text-foreground">
              <ServerCog class="h-4 w-4 text-primary" />
              {{ t('admin.groupRates.connect.bindSelectAdminResource') }}
            </span>
            <div v-if="isLoadingAdminResources" class="flex items-center justify-center py-6 text-muted-foreground">
              <Loader2 class="mr-2 h-4 w-4 animate-spin" />
              {{ t('admin.groupRates.connect.adminResourcesLoading') }}
            </div>
            <p v-else-if="adminResourcesError" role="alert" class="text-sm text-warning break-words">{{ adminResourcesError }}</p>
            <div v-else-if="eligibleAdminResources.length === 0" class="rounded-lg border border-dashed border-border/70 px-4 py-6 text-center text-sm text-muted-foreground">
              {{ adminPlatform === 'sub2api' ? '该分组下没有符合平台的 API Key 类型账号，可改选其他分组或新建账号。' : t('admin.groupRates.connect.adminResourcesEmpty') }}
            </div>
            <div v-else class="max-h-48 divide-y divide-border/30 overflow-auto rounded-lg border border-border/60 bg-surface">
              <label
                v-for="resource in eligibleAdminResources"
                :key="resource.id"
                class="flex cursor-pointer items-center gap-3 px-4 py-3 transition-colors hover:bg-surface-elevated"
                :class="selectedAdminResourceId === resource.id ? 'bg-primary/5' : ''"
              >
                <input
                  v-model="selectedAdminResourceId"
                  type="radio"
                  :value="resource.id"
                  class="h-4 w-4 border-border text-primary focus:ring-primary"
                  :disabled="connectFormLocked"
                />
                <div class="min-w-0 flex-1">
                  <div class="truncate text-sm font-medium text-foreground">{{ resource.name }}</div>
                  <div class="mt-0.5 truncate text-xs text-muted-foreground">{{ adminResourceTypeLabel(resource) }}</div>
                  <div v-if="adminPlatform === 'sub2api'" class="mt-1 text-xs text-muted-foreground break-words">现有分组：{{ (resource.groupIds || []).map(id => ownGroups.find(group => group.id === id)?.groupName || id).join('、') || '未返回' }}</div>
                </div>
                <span :class="['rounded-md border px-2 py-0.5 text-[10px] font-semibold', isActiveResourceStatus(resource.status) ? 'border-emerald-500/20 bg-emerald-500/10 text-emerald-600 dark:text-emerald-300' : 'border-border/60 bg-surface-elevated text-muted-foreground']">
                  {{ resourceStatusLabel(resource.status) }}
                </span>
              </label>
            </div>
          </div>

          <div v-if="!usingExistingAccount && !connectCatalogBlocked" class="space-y-2">
            <span class="text-sm font-medium text-foreground">{{ t('admin.groupRates.connect.ownGroupLabel') }}</span>
            <p v-if="isC5Import" class="text-xs leading-5 text-muted-foreground">{{ t('admin.groupRates.connect.targetGroupsHint') }}</p>
            <p v-if="connectGroupSelectionNotice" class="text-xs text-warning">{{ connectGroupSelectionNotice }}</p>
            <p data-connect-profit-help class="text-xs leading-5 text-muted-foreground">每个分组右侧的利润率，是假设账号放进该分组时的估算：（该分组倍率－上方“上游倍率”）÷该分组倍率，只用于参考，不会修改主站；显示“—”时，下方写明原因。</p>
            <div class="max-h-48 overflow-auto rounded-xl border border-border/50 bg-surface divide-y divide-border/30">
              <label
                v-for="group in filteredOwnGroups"
                :key="group.id"
                class="flex items-center gap-3 px-4 py-2.5 transition-colors"
                :class="canSelectOwnGroup(group) ? 'cursor-pointer hover:bg-surface-elevated' : 'cursor-not-allowed opacity-50'"
              >
                <input
                  type="checkbox"
                  :checked="connectOwnGroups.includes(group.id)"
                  class="h-4 w-4 rounded border-border text-primary focus:ring-primary"
                  :disabled="connectFormLocked || !canSelectOwnGroup(group)"
                  @change="toggleOwnGroup(group.id)"
                />
                <span class="min-w-0 break-words text-sm text-foreground">{{ group.groupName }}</span>
                <span v-if="group.platform" class="inline-flex rounded-md border border-border/50 bg-surface-elevated px-1.5 py-0.5 text-[10px] font-semibold uppercase tracking-wider text-muted-foreground">
                  {{ isC5Import ? importPlatformLabel(group.platform) : group.platform }}
                </span>
                <span data-connect-group-profit class="ml-auto text-right text-xs tabular-nums">
                  <span class="block text-muted-foreground">{{ formatMultiplier(group.multiplier) }}</span>
                  <span class="block" :class="profitMarginClass(connectGroupProfit(group.multiplier).margin)">利润率 {{ formatProfitMargin(connectGroupProfit(group.multiplier).margin) }}</span>
                  <span v-if="connectGroupProfit(group.multiplier).reason" class="block text-muted-foreground">{{ connectGroupProfit(group.multiplier).reason }}</span>
                </span>
              </label>
              <div v-if="filteredOwnGroups.length === 0" class="px-4 py-3 text-sm text-muted-foreground">
                {{ !hasLoadedMappingOptions ? (isActionLoading ? '正在读取主站分组…' : t('admin.groupRates.connect.importSettings.loadFailed')) : t(isC5Import ? (connectAccountPlatform ? 'admin.groupRates.connect.noPlatformGroups' : 'admin.groupRates.connect.selectPlatformFirst') : 'admin.groupRates.connect.ownGroupPlaceholder') }}
              </div>
            </div>
          </div>

          <label v-if="adminPlatform === 'sub2api' && !verifyByRequest && usingExistingAccount && selectedAdminResource" class="flex cursor-pointer items-start gap-3 rounded-lg border border-border/60 bg-surface p-4">
            <input v-model="replaceAdminCredential" type="checkbox" :disabled="connectFormLocked" class="mt-0.5 h-4 w-4 rounded border-border text-primary focus:ring-primary" />
            <span>
              <span class="text-sm font-medium text-foreground">确认必要时更换 {{ selectedAdminResource.name }} 的上游地址与 Key</span>
              <span class="mt-1 block text-xs leading-5 text-muted-foreground">站点：{{ connectingRate.siteName }}。只修改所选主站账号的上游地址和 Key，不改名称、分组、模型设置、Priority 或并发。如果当前凭据一致就不修改。{{ usingExistingKey ? '不勾选时，仅允许凭据一致的绑定。' : '创建新 Key 必须勾选确认。' }}</span>
            </span>
          </label>
          <label v-if="usingExistingAccount || !connectCatalogBlocked" class="flex cursor-pointer items-start gap-3 rounded-lg border border-border/60 bg-surface p-4 transition-colors hover:border-primary/40">
            <input
              v-model="addToPricingMapping"
              type="checkbox"
              class="mt-0.5 h-4 w-4 rounded border-border text-primary focus:ring-primary"
              :disabled="connectFormLocked"
            />
            <span>
              <span class="flex items-center gap-2 text-sm font-medium text-foreground">
                <KeyRound class="h-4 w-4 text-primary" />
                {{ t('admin.groupRates.connect.addToPricingMapping') }}
              </span>
              <span class="mt-1 block text-xs leading-5 text-muted-foreground">{{ t('admin.groupRates.connect.addToPricingMappingHint') }}</span>
            </span>
          </label>

          </fieldset>
          <p v-if="connectOutcome === 'submitting' && verifyByRequest" role="status" class="text-sm text-muted-foreground">正在核对主站请求号和上游账单…</p>
          <p v-else-if="connectOutcome === 'submitting' && adminPlatform === 'sub2api'" role="status" class="text-sm text-muted-foreground">{{ t('admin.groupRates.connect.importResult.submitting') }}</p>
          <div v-if="realConnectError" role="alert" class="flex items-start gap-3 rounded-xl border border-warning/20 bg-warning/10 p-3 text-sm text-warning">
            <AlertCircle class="mt-0.5 h-4 w-4 shrink-0" />
            <div class="min-w-0 space-y-1 break-words">
              <p>{{ verifyByRequest && connectDiagnostics[0]?.detail ? connectDiagnostics[0].detail : realConnectError }}</p>
              <p v-if="credentialMismatch">{{ credentialMismatch }}</p>
            </div>
          </div>

          <div v-if="!verifyByRequest && connectFailure && !credentialMismatch" class="space-y-2 break-words text-sm text-warning" data-import-failure>
            <p v-if="!connectInitialDiagnostic">{{ t('admin.groupRates.connect.importResult.stage') }}：{{ t(`admin.groupRates.connect.importResult.stages.${connectFailure.stage}`) }}</p>
            <p v-if="connectFailure.message === 'admin.mySites.errors.upstreamKeyCleanupPendingVerification' && connectInitialDiagnostic && connectInitialDiagnostic.message !== connectFailure.message">{{ t(connectFailure.message) }}</p>
            <p>{{ t(`admin.groupRates.connect.importResult.cleanup.${connectFailure.cleanup}`) }}<template v-if="usingExistingKey || usingExistingAccount"> 已选择的已有资源不会被删除。</template></p>
            <p v-if="!connectFailure.diagnostics?.length && connectFailure.reason">{{ importReasonLabel(connectFailure.reason) }}</p>
            <p v-if="connectFailure.retryAllowed">{{ t('admin.groupRates.connect.importResult.retry') }}</p>
            <p v-else-if="connectFailure.stage === 'validation' && connectFailure.cleanup === 'not_needed'">{{ connectPreflightGuide }}</p>
            <p v-if="connectFailure.groupId || connectFailure.groupName">{{ t('admin.mySites.errors.blockingGroup', { groupName: connectFailure.groupName || '—', groupId: connectFailure.groupId || '—' }) }}</p>
            <p v-if="connectFailure.adminResourceId || connectFailure.upstreamKeyId || ['retained', 'pending'].includes(connectFailure.cleanup)">{{ t('admin.groupRates.connect.importResult.resourceIds', { accountName: labeledAccountName(usingExistingAccount ? selectedAdminResource?.name : undefined), adminResourceId: connectFailure.adminResourceId || (usingExistingAccount && selectedAdminResourceId) || t('admin.groupRates.connect.importResult.unknownId'), upstreamKeyId: connectFailure.upstreamKeyId || (usingExistingKey && selectedKeyId) || t('admin.groupRates.connect.importResult.unknownId') }) }}</p>
            <p v-if="connectFailure.upstreamResourceName">{{ t('admin.groupRates.connect.importResult.resourceName') }}：{{ connectFailure.upstreamResourceName }}</p>
          </div>
          <p v-if="verifyByRequest && connectOutcome === 'pending'" role="status" class="text-sm text-warning">保存结果还没确认。请关闭窗口，刷新分组倍率后核对所选账号。</p>
          <div v-if="!verifyByRequest && connectOutcome === 'pending'" role="status" class="space-y-2 break-words text-sm text-warning" data-import-pending>
            <p>{{ t('admin.groupRates.connect.importResult.pending') }}</p>
            <p>{{ t('admin.groupRates.connect.importResult.operationId') }}：{{ connectOperationId }}</p>
          </div>
          <section v-if="connectOutcome === 'succeeded'" role="status" class="space-y-3 break-words rounded-xl border border-border/50 bg-surface/50 p-4" data-import-success>
            <h3 v-if="verifyByRequest" class="text-sm font-semibold text-foreground">请求号已核对，已登记到所选分组</h3>
            <h3 v-else class="text-sm font-semibold text-foreground">{{ t(connectHasModelWarning ? 'admin.groupRates.connect.importResult.warningSuccess' : connectResult?.configurationStatus === 'confirmed' ? 'admin.groupRates.connect.importResult.confirmed' : 'admin.groupRates.connect.importResult.unavailable') }}</h3>
            <template v-if="connectHasModelWarning">
              <p class="text-sm">{{ t('admin.groupRates.connect.importResult.warningExplanation') }}</p>
              <p class="text-sm">{{ t('admin.groupRates.connect.importResult.warningNext') }}</p>
            </template>
            <template v-if="connectConfiguration">
              <p class="text-sm">{{ displayAccountName(connectConfiguration.name, connectResult?.connection.adminAccountName) }} · {{ t('admin.groupRates.connect.importResult.accountId') }} {{ connectConfiguration.adminAccountId }}</p>
              <p class="text-xs text-muted-foreground">{{ t(`admin.groupRates.connect.importResult.observation.${connectConfiguration.observation}`) }}</p>
              <dl class="grid grid-cols-1 gap-2 text-sm sm:grid-cols-2">
                <div><dt class="text-muted-foreground">Priority</dt><dd>{{ connectConfiguration.priority }}</dd></div>
                <div><dt class="text-muted-foreground">{{ t('admin.groupRates.connect.importSettings.concurrency') }}</dt><dd>{{ connectConfiguration.concurrency }}</dd></div>
                <div><dt class="text-muted-foreground">{{ t('admin.groupRates.connect.importSettings.passthrough') }}</dt><dd>{{ t(connectConfiguration.passthrough ? 'admin.groupRates.connect.importResult.on' : 'admin.groupRates.connect.importResult.off') }}</dd></div>
                <div><dt class="text-muted-foreground">Pool Mode</dt><dd>{{ t(connectConfiguration.poolMode ? 'admin.groupRates.connect.importResult.on' : 'admin.groupRates.connect.importResult.off') }}</dd></div>
                <div><dt class="text-muted-foreground">{{ t('admin.groupRates.connect.importSettings.probe') }}</dt><dd>{{ t(connectConfiguration.upstreamBillingProbeEnabled ? 'admin.groupRates.connect.importResult.on' : 'admin.groupRates.connect.importResult.off') }}</dd></div>
              </dl>
              <p class="text-sm">{{ t('admin.groupRates.connect.ownGroupLabel') }}：<span v-for="(group, index) in connectConfiguration.ownGroups" :key="group.id">{{ index ? '、' : '' }}{{ group.name }}（{{ group.id }}）</span></p>
              <p class="text-sm">{{ connectModelSummary }}</p>
              <details v-if="connectConfiguration.models.length" class="text-sm"><summary class="cursor-pointer">{{ t('admin.groupRates.connect.importResult.modelList') }}</summary><ul class="mt-2 list-inside list-disc"><li v-for="model in connectConfiguration.models" :key="model">{{ model }}</li></ul></details>
            </template>
            <p v-else-if="verifyByRequest" class="text-sm">{{ connectResult?.connection.adminAccountName }} · Key #{{ connectResult?.connection.upstreamKeyId }}</p>
            <p v-else class="text-sm">{{ displayAccountName(connectResult?.connection.adminAccountName) }} · {{ t('admin.groupRates.connect.importResult.accountId') }} {{ connectResult?.connection.adminAccountId }}</p>
          </section>

          <div v-if="!verifyByRequest && connectDiagnostics.length && !credentialMismatch" class="space-y-3 break-words text-sm text-warning" data-import-diagnostics>
            <div v-for="(diagnostic, index) in connectDiagnostics" :key="index" class="space-y-1">
              <p v-if="diagnostic.stage === 'newapi_group_registration'" class="font-medium">{{ t(diagnostic.message) }}</p>
              <p v-else class="font-medium">{{ t(diagnostic.message === 'admin.mySites.errors.importModelSyncWarning' ? 'admin.groupRates.connect.importResult.modelHint' : ['account_cleanup', 'key_cleanup'].includes(diagnostic.stage) ? 'admin.groupRates.connect.importResult.cleanupHint' : 'admin.groupRates.connect.importResult.stage') }}：{{ t(`admin.groupRates.connect.importResult.stages.${diagnostic.stage}`) }}</p>
              <p>{{ t('admin.groupRates.connect.importResult.target') }}：{{ t(`admin.groupRates.connect.importResult.targets.${diagnostic.target}`) }}<span v-if="diagnostic.stage === 'model_sync' && diagnostic.target === 'main' && diagnostic.httpStatus">；{{ t('admin.groupRates.connect.importResult.modelReturnedByMain') }}</span></p>
              <p v-if="diagnostic.httpStatus">{{ t('admin.groupRates.connect.importResult.httpStatus') }}：{{ diagnostic.httpStatus }}</p>
              <p v-if="diagnostic.reason">{{ importReasonLabel(diagnostic.reason, diagnostic.target) }}</p>
              <p>{{ t('admin.groupRates.connect.importResult.detail') }}：{{ diagnostic.detail || t('admin.groupRates.connect.importResult.unknownDetail', { object: t(`admin.groupRates.connect.importResult.targets.${diagnostic.target}`) }) }}</p>
              <p>{{ t('admin.groupRates.connect.importResult.next') }}：{{ diagnosticGuide(diagnostic) }}</p>
            </div>
          </div>
          <p v-if="connectDiagnosticsUnavailable" class="text-sm text-warning" data-import-diagnostics-unavailable>{{ t('admin.groupRates.connect.importResult.diagnosticsUnavailable') }}</p>
          <p v-if="connectOutcome === 'succeeded' && !verifyByRequest" class="text-xs text-muted-foreground">{{ t('admin.groupRates.connect.importResult.doneHint') }}</p>
          <p v-if="connectRefreshError" role="alert" class="text-sm text-warning" data-import-refresh-error>{{ connectRefreshError }}</p>

          <div class="flex justify-end gap-2">
            <Button type="button" variant="secondary" :disabled="isActionLoading || connectOutcome === 'submitting'" @click="closeConnector">
              {{ t(connectOutcome === 'succeeded' ? 'admin.groupRates.connect.importResult.done' : 'admin.groupRates.actions.cancel') }}
            </Button>
            <Button v-if="connectOutcome !== 'succeeded'" type="submit" class="gap-2" :disabled="isActionLoading || !canSubmitConnect">
              <Loader2 v-if="isActionLoading" class="h-4 w-4 animate-spin" />
              {{ verifyByRequest ? '核对并登记' : adminPlatform === 'sub2api' && usingExistingAccount ? '保存并对接' : t(connectMode === 'real' ? 'admin.groupRates.connect.submitManaged' : 'admin.groupRates.connect.submitExisting') }}
            </Button>
          </div>
        </form>
      </div>
    </div>

    <div v-if="groupEditingRate" class="fixed inset-0 z-50 flex items-center justify-center bg-background/80 p-4 backdrop-blur-sm">
      <div data-group-rates-dialog role="dialog" aria-modal="true" aria-labelledby="group-rate-editor-title" tabindex="-1" class="max-h-[calc(100dvh-2rem)] w-full max-w-lg overflow-y-auto overscroll-contain rounded-xl border border-border/50 bg-card shadow-xl">
        <div class="flex items-start justify-between gap-4 border-b border-border/50 p-6">
          <div>
            <h2 id="group-rate-editor-title" class="text-xl font-semibold text-foreground">{{ t('admin.groupRates.groupEditor.action') }}</h2>
            <p class="mt-2 text-sm text-muted-foreground">{{ t('admin.groupRates.groupEditor.description', { site: groupEditingRate.siteName, group: groupEditingRate.groupName }) }}</p>
          </div>
          <button aria-label="关闭修改主站分组" class="rounded-lg p-2 text-muted-foreground transition-colors hover:bg-surface-line hover:text-foreground" :disabled="groupEditorBusy" @click="closeGroupEditor"><X class="h-5 w-5" /></button>
        </div>
        <div class="space-y-5 p-6">
          <div v-if="groupEditorResultNotice" role="status" class="flex items-start gap-3 rounded-xl border border-warning/20 bg-warning/10 p-3 text-sm text-warning"><AlertCircle class="mt-0.5 h-4 w-4 shrink-0" /><span class="min-w-0 break-words">{{ groupEditorResultNotice }}</span></div>
          <p v-if="groupEditorState === 'loading'" role="status" class="text-sm text-muted-foreground">{{ t('admin.groupRates.groupEditor.loading') }}</p>
          <div v-if="groupEditorState === 'readFailed'" role="alert" class="rounded-xl border border-warning/20 bg-warning/10 p-3 text-sm text-warning">{{ groupEditorReadError }}</div>
          <template v-if="groupEditorData">
            <div class="space-y-2 break-words text-sm">
              <p>{{ t('admin.groupRates.groupEditor.upstream', { site: groupEditingRate.siteName, group: groupEditingRate.groupName }) }}</p>
              <p>{{ t('admin.groupRates.groupEditor.account', { name: displayAccountName(groupEditorData.account.name, groupEditorData.connection.adminAccountName), id: groupEditorData.account.id }) }}</p>
              <p>{{ t('admin.groupRates.groupEditor.platform', { platform: groupEditorData.account.platform }) }}</p>
              <p class="text-xs leading-5 text-muted-foreground">{{ t(groupEditorData?.connection.provisioningMode === 'managed_account' ? 'admin.groupRates.groupEditor.reconfigurePartial' : 'admin.groupRates.groupEditor.reconfigure') }}</p>
            </div>
            <div v-if="!groupEditorData.consistent" class="space-y-3 rounded-xl border border-warning/20 bg-warning/10 p-3 text-sm text-warning">
              <p>{{ t('admin.groupRates.groupEditor.inconsistent', { main: groupEditorData.currentGroups.map(group => group.name || group.id).join('、'), hub: groupEditorData.hubGroups.map(group => group.name || group.id).join('、') || '没有分组' }) }}</p>
              <Button variant="secondary" size="sm" :disabled="groupEditorBusy" @click="submitGroupEditor(true)">{{ t('admin.groupRates.groupEditor.sync') }}</Button>
              <p class="text-xs">{{ t('admin.groupRates.groupEditor.syncHint') }}</p>
            </div>
            <fieldset class="space-y-3" :disabled="groupEditorBusy">
              <legend class="mb-3 text-sm font-medium text-foreground">{{ t('admin.groupRates.groupEditor.groups', { platform: groupEditorData.account.platform }) }}</legend>
              <p v-if="!groupEditorData.groups.length" class="text-sm text-muted-foreground">{{ t('admin.groupRates.groupEditor.noGroups') }}</p>
              <p class="text-xs leading-5 text-muted-foreground">利润率按（该分组倍率－当前成本倍率）÷该分组倍率估算，只用于参考，不会修改主站；选好后仍要点保存才会生效。</p>
              <label v-for="group in groupEditorData.groups" :key="group.id" class="flex items-center gap-3 rounded-lg border border-border/50 p-3 text-sm">
                <input v-model="groupEditorSelected" type="checkbox" :value="group.id" :disabled="groupEditorBusy" class="h-4 w-4 accent-primary" />
                <span>{{ group.name || group.id }}</span>
                <span data-editor-group-profit class="ml-auto text-right text-xs tabular-nums">
                  <span class="block">倍率 {{ groupEditorProfit(group.id).multiplier }}</span>
                  <span class="block" :class="profitMarginClass(groupEditorProfit(group.id).margin)">若移入此分组：利润率 {{ formatProfitMargin(groupEditorProfit(group.id).margin) }}</span>
                  <span v-if="groupEditorProfit(group.id).reason" class="block text-muted-foreground">{{ groupEditorProfit(group.id).reason }}</span>
                </span>
                <span v-if="groupEditorData.currentGroups.some(current => current.id === group.id)" class="text-xs text-muted-foreground">{{ t('admin.groupRates.groupEditor.current') }}</span>
                <span v-if="group.status.trim().toLowerCase() !== 'active'" class="text-xs text-muted-foreground">{{ t('admin.groupRates.groupEditor.inactive') }}</span>
              </label>
              <label v-if="groupEditorData.connection.pricingMappingEnabled" class="flex items-start gap-3 rounded-xl border border-border/50 bg-surface/50 p-4">
                <input v-model="groupEditorRemovePricing" type="checkbox" :disabled="groupEditorBusy" class="mt-0.5 h-4 w-4 accent-primary" />
                <span><span class="text-sm font-medium text-foreground">{{ t('admin.groupRates.groupEditor.removePricing') }}</span><span class="mt-1 block text-xs leading-5 text-muted-foreground">{{ t('admin.groupRates.groupEditor.pricingHint') }}</span></span>
              </label>
            </fieldset>
            <div v-if="groupEditorSelected.length" class="space-y-2 text-xs leading-5 text-muted-foreground">
              <p>{{ t('admin.groupRates.groupEditor.' + (groupEditorSelected.length === 1 ? 'singleImpact' : 'multipleImpact')) }}</p>
              <p>{{ t('admin.groupRates.groupEditor.' + (groupEditorSelected.length === 1 ? 'singlePurchase' : 'multiplePurchase')) }}</p>
            </div>
            <p v-if="!groupEditorSelected.length" class="text-sm text-warning">{{ t('admin.groupRates.groupEditor.required') }}</p>
            <p v-else-if="groupEditorUnchanged" class="text-sm text-muted-foreground">{{ t('admin.groupRates.groupEditor.unchanged') }}</p>
          </template>
          <p v-if="groupEditorBusy" role="status" class="text-sm text-muted-foreground">{{ t('admin.groupRates.groupEditor.' + (groupEditorState === 'syncing' ? 'syncing' : 'submitting')) }}</p>
          <div class="flex flex-wrap justify-end gap-2">
            <Button variant="secondary" :disabled="groupEditorBusy" @click="closeGroupEditor">{{ t('admin.groupRates.actions.cancel') }}</Button>
            <Button v-if="groupEditorState !== 'loading'" variant="secondary" :disabled="groupEditorBusy" @click="readGroupEditor">{{ t('admin.groupRates.groupEditor.reread') }}</Button>
            <Button v-if="groupEditorData" :disabled="groupEditorBusy || !groupEditorSelected.length || groupEditorUnchanged" @click="submitGroupEditor(false)">{{ t('admin.groupRates.groupEditor.save') }}</Button>
          </div>
        </div>
      </div>
    </div>

    <div v-if="staleCleanup" class="fixed inset-0 z-50 flex items-center justify-center bg-background/80 p-4 backdrop-blur-sm">
      <div data-group-rates-dialog role="dialog" aria-modal="true" aria-labelledby="group-rate-stale-cleanup-title" tabindex="-1" class="max-h-[calc(100dvh-2rem)] w-full max-w-lg overflow-y-auto overscroll-contain rounded-xl border border-border/50 bg-card shadow-xl">
        <div class="border-b border-border/50 p-6">
          <h2 id="group-rate-stale-cleanup-title" class="text-xl font-semibold text-foreground">{{ t(staleCleanupCopy + 'title') }}</h2>
          <p class="mt-2 text-sm leading-6 text-muted-foreground">{{ t(staleCleanupCopy + 'description') }}</p>
        </div>
        <div class="space-y-4 p-6">
          <p v-if="staleCleanup.error" role="alert" class="break-words rounded-xl border border-warning/20 bg-warning/10 p-3 text-sm text-warning">{{ staleCleanup.error }}</p>
          <p v-if="staleCleanup.phase === 'checking'" role="status" class="text-sm text-muted-foreground">{{ staleCleanup.progress }}</p>
          <p v-if="staleCleanup.phase === 'complete' && staleCleanup.summary" role="status" class="break-words text-sm text-foreground">{{ staleCleanup.summary }}</p>
          <div class="flex justify-end gap-2">
            <Button variant="secondary" @click="dismissStaleCleanup">{{ t(staleCleanupCopy + (staleCleanup.phase === 'complete' ? 'close' : 'cancel')) }}</Button>
            <Button v-if="staleCleanup.phase === 'intro'" @click="startStaleCleanup">{{ t(staleCleanupCopy + 'start') }}</Button>
          </div>
        </div>
      </div>
    </div>

    <div v-if="disconnectingRate" class="fixed inset-0 z-50 flex items-center justify-center bg-background/80 p-4 backdrop-blur-sm">
      <div data-group-rates-dialog role="dialog" aria-modal="true" aria-labelledby="group-rate-disconnect-title" tabindex="-1" class="max-h-[calc(100dvh-2rem)] w-full max-w-md overflow-y-auto overscroll-contain rounded-xl border border-border/50 bg-card shadow-xl">
        <div class="flex items-start justify-between gap-4 border-b border-border/50 p-6">
          <div>
            <h2 id="group-rate-disconnect-title" class="text-xl font-semibold text-foreground">{{ t(disconnectConnection?.status === 'missing' ? 'admin.groupRates.disconnect.cleanupMissingTitle' : 'admin.groupRates.disconnect.title') }}</h2>
            <p class="mt-2 text-sm text-muted-foreground">
              {{ t('admin.groupRates.disconnect.description', { site: disconnectingRate.siteName, group: disconnectingRate.groupName }) }}
            </p>
          </div>
          <button class="rounded-lg p-2 text-muted-foreground transition-colors hover:bg-surface-line hover:text-foreground" :disabled="isDisconnecting" @click="closeDisconnect">
            <X class="h-5 w-5" />
          </button>
        </div>

        <p v-if="disconnectConnection && usesSharedKey(disconnectConnection)" class="mx-6 mt-4 text-sm text-warning">其他主站账号也在使用这把 Key。解除后保留这把 Key 和主站账号。</p>
        <div v-if="disconnectError" class="mx-6 mt-6 flex items-start gap-3 rounded-xl border border-warning/20 bg-warning/10 p-3 text-sm text-warning">
          <AlertCircle class="mt-0.5 h-4 w-4 shrink-0" />
          <span class="min-w-0 break-words">{{ disconnectError }}</span>
        </div>

        <div class="space-y-4 p-6">
          <div class="space-y-3">
            <label
              v-if="disconnectConnection"
              class="flex cursor-pointer items-start gap-3 rounded-xl border p-4 transition-colors"
              :class="disconnectMode === 'unlink'
                ? 'border-primary bg-primary/5'
                : 'border-border/50 bg-surface hover:bg-surface-elevated'"
            >
              <input
                v-model="disconnectMode"
                type="radio"
                value="unlink"
                class="mt-0.5 h-4 w-4 border-border text-primary focus:ring-primary"
                :disabled="isDisconnecting"
              />
              <div>
                <span v-if="disconnectConnection?.adminPlatform === 'sub2api'" class="mb-1 block text-xs text-muted-foreground">解除后暂停自动登记这个主站账号。需要恢复时可按请求号重新登记。</span>
                <span class="text-sm font-medium text-foreground">{{ disconnectIsMaintenance || adminPlatform === 'sub2api' ? '仅解除本地对接' : t(disconnectConnection?.status === 'missing' ? 'admin.groupRates.disconnect.cleanupLocalOnly' : 'admin.groupRates.disconnect.unlinkOnly') }}</span>
                <p class="mt-1 text-xs text-muted-foreground">{{ disconnectIsMaintenance ? '不会删除主站账号或上游Key，调价映射按你在窗口中的选择处理。' : adminPlatform === 'sub2api' ? '不会删除主站账号或上游 Key，调价映射按你在窗口中的选择处理。' : t(disconnectConnection?.status === 'missing' ? 'admin.groupRates.disconnect.cleanupLocalOnlyHint' : 'admin.groupRates.disconnect.unlinkOnlyHint') }}</p>
              </div>
            </label>

            <label
              v-if="canFullDisconnect"
              class="flex cursor-pointer items-start gap-3 rounded-xl border p-4 transition-colors"
              :class="disconnectMode === 'full'
                ? 'border-red-500/50 bg-red-500/5'
                : 'border-border/50 bg-surface hover:bg-surface-elevated'"
            >
              <input
                v-model="disconnectMode"
                type="radio"
                value="full"
                class="mt-0.5 h-4 w-4 border-border text-red-500 focus:ring-red-500"
                :disabled="isDisconnecting"
              />
              <div>
                <span class="text-sm font-medium text-red-600 dark:text-red-400">{{ t('admin.groupRates.disconnect.deleteAll') }}</span>
                <p class="mt-1 text-xs text-red-500/70">{{ t('admin.groupRates.disconnect.deleteAllHint') }}</p>
              </div>
            </label>
          </div>

          <label
            v-if="disconnectConnection?.pricingMappingEnabled || disconnectingRate?.pricingMapped"
            class="flex cursor-pointer items-start gap-3 rounded-lg border border-border/60 bg-surface p-4"
          >
            <input
              v-model="disconnectRemovePricing"
              type="checkbox"
              class="mt-0.5 h-4 w-4 rounded border-border text-primary focus:ring-primary"
              :disabled="isDisconnecting"
            />
            <span>
              <span class="text-sm font-medium text-foreground">{{ t('admin.groupRates.disconnect.removePricingMapping') }}</span>
              <span class="mt-1 block text-xs text-muted-foreground">{{ t('admin.groupRates.disconnect.removePricingMappingHint') }}</span>
            </span>
          </label>

          <div class="flex justify-end gap-2">
            <Button variant="secondary" :disabled="isDisconnecting" @click="closeDisconnect">
              {{ t('admin.groupRates.actions.cancel') }}
            </Button>
            <Button
              :variant="disconnectMode === 'full' ? 'destructive' : 'default'"
              class="gap-2"
              :disabled="isDisconnecting"
              @click="submitDisconnect"
            >
              <Loader2 v-if="isDisconnecting" class="h-4 w-4 animate-spin" />
              {{ t('admin.groupRates.disconnect.confirm') }}
            </Button>
          </div>
        </div>
      </div>
    </div>
  </div>
</template>
