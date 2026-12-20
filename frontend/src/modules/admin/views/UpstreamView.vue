<script setup lang="ts">
import { computed, nextTick, onActivated, onBeforeUnmount, onDeactivated, onMounted, ref, shallowRef, watch } from 'vue'
import { useRouter } from 'vue-router'
import { Percent, Search, Plus, CheckCircle2, XCircle, X, Loader2, AlertCircle, Trash2, Edit2, LayoutGrid, List, RefreshCw, Settings2, ArrowUpDown, ChevronDown, ChevronUp } from 'lucide-vue-next'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Tooltip } from '@/components/ui/tooltip'
import { getStrategySettings } from '../api/settings'
import { getConnectionHealthAdminGroups } from '../api/connectionHealth'
import { listRealConnections } from '../api/mySites'
import { useUpstreamSites } from '../composables/useUpstreamSites'
import { useAdminAccounts } from '../composables/useAdminAccounts'
import { healthNavigationHelp, inventoryHelp, useMainAccountInventoryCheck } from '../composables/useMainAccountInventoryCheck'
import GroupMarginPopover from '../components/upstream/GroupMarginPopover.vue'
import { useGroupMarginToday } from '../composables/useGroupMarginToday'
import { buildMarginPreview, type GroupCardState } from '../utils/groupMargin'
import SiteSettingsModal from '../components/upstream/SiteSettingsModal.vue'
import type { SiteRemovalIssue, SiteRemovalResult, UpstreamFailure, UpstreamGroupInfo, UpstreamSite, UpstreamSiteForm, UpstreamStatus } from '../types/upstream'
import type { AdminGroupHealth } from '../types/connectionHealth'
import type { RealConnection } from '../types/mySites'
import { safeScopedErrorText } from '../utils/scopedErrorText'
import { groupCatalogCategoryLabel, groupCatalogCategorySummary, groupCatalogNoticeKeys, readGroupCatalogMetadata } from '../utils/groupCatalog'
import { amountMetricDisplay, usdMetricDisplay, isVideoSite, groupCostForDisplay, groupCostObservedTime, nextGroupCostDisplayBoundary, costFailureText, singaporeDay, upstreamAuthPauseHelp, upstreamSiteAuthPaused, upstreamSiteAuthUnconfirmed, sortUpstreamSites, parseUpstreamLink, upstreamWebsiteLink, type UpstreamSortDirection, type UpstreamSortField } from '../utils/upstream'

import { t, te, locale } from '@/locales'
const router = useRouter()
const { currentAccount } = useAdminAccounts()
const isSub2APIMain = computed(() => currentAccount.value?.platform === 'sub2api')
const searchQuery = ref('')
const isAddModalOpen = ref(false)
const { sites: upstreamSites, isAdding, isForceSaving, isRefreshing, addErrorKey, addFailure, clearAddFailure, connectedCount, enabledSiteCount, enabledUpdatingIds, enabledErrorKeys, pinnedUpdatingIds, pinnedErrorKeys, siteSyncStates, retryReadErrors, syncingSiteIds, addSite, updateSite, deleteSite, setSiteEnabled, setSitePinned, streamRefreshSites, refreshSingleSite, workspaceId, readSiteSnapshot, pendingSiteOperations, saveSiteSettings, savePriceAdapter } = useUpstreamSites()
const deletingSite = shallowRef<{ id: string; name: string } | null>(null)
const deletePending = ref(false)
const deleteRemoteResult = ref<Partial<SiteRemovalResult> | null>(null)
const deleteNotice = ref<{ name: string; result: SiteRemovalResult } | null>(null)
const removalResourceLabel = (resource: SiteRemovalIssue['resource']) => ({
  main_account: '主站账号',
  upstream_key: '上游 Key',
  local: '旧对接资料',
}[resource])
const deleteErrorKey = ref<string | null>(null)
const deleteFailure = ref<UpstreamFailure | null>(null)
const editingSiteId = ref<string | null>(null)
const refreshIntervalSeconds = ref<number | null>(null)
const remainingSeconds = ref(0)
let countdownTimer: ReturnType<typeof window.setInterval> | null = null
const nextRefreshAtStorageKey = 'transit-hub:upstream-next-refresh-at'

const viewMode = ref<'card' | 'list'>('card')
const sortField = ref<UpstreamSortField>('todayConsume')
const sortDirection = ref<UpstreamSortDirection>('desc')

const countdownDisplay = computed(() => {
  if (!refreshIntervalSeconds.value) return t('admin.upstream.refresh.disabled')
  return t('admin.upstream.refresh.countdown', { seconds: remainingSeconds.value })
})

const readNextRefreshAt = (): number | null => {
  const value = Number.parseInt(window.localStorage.getItem(nextRefreshAtStorageKey) ?? '', 10)
  if (!Number.isFinite(value) || value <= Date.now()) return null
  return value
}

const writeNextRefreshAt = (timestamp: number) => {
  window.localStorage.setItem(nextRefreshAtStorageKey, String(timestamp))
}

const updateRemainingSeconds = () => {
  const nextRefreshAt = readNextRefreshAt()
  remainingSeconds.value = nextRefreshAt ? Math.max(Math.ceil((nextRefreshAt - Date.now()) / 1000), 0) : 0
}

const scheduleNextRefresh = () => {
  if (!refreshIntervalSeconds.value) return
  writeNextRefreshAt(Date.now() + refreshIntervalSeconds.value * 1000)
  updateRemainingSeconds()
}

const runRefresh = async () => {
  if (isRefreshing.value) return
  await streamRefreshSites()
  scheduleNextRefresh()
}

const startCountdown = (seconds: number) => {
  refreshIntervalSeconds.value = seconds
  const nextRefreshAt = readNextRefreshAt()
  if (!nextRefreshAt || nextRefreshAt > Date.now() + seconds * 1000) scheduleNextRefresh()
  updateRemainingSeconds()
  countdownTimer = window.setInterval(() => {
    if (!refreshIntervalSeconds.value || isRefreshing.value) return
    updateRemainingSeconds()
    if (remainingSeconds.value <= 0) void runRefresh()
  }, 1000)
}

const stopCountdown = () => {
  if (countdownTimer) window.clearInterval(countdownTimer)
  countdownTimer = null
}

const loadRefreshSettings = async () => {
  try {
    const settings = await getStrategySettings()
    if (!settings.enableRefreshInterval) return
    startCountdown(Math.max(settings.refreshInterval, 60))
  } catch (error) {
    refreshIntervalSeconds.value = null
  }
}

// 旧的单独网站链接不再出现在表单里，也不随保存提交，已保存的值保持不变。
const createEmptyForm = (): UpstreamSiteForm & { apiUrl: string } => ({
  name: '',
  siteUrl: '',
  apiUrl: '',
  platform: 'auto',
  videoSite: false,
  authMode: 'token',
  account: '',
  password: '',
  accessToken: '',
  refreshToken: '',
  tokenType: 'Bearer',
  userId: '',
  rechargeRate: 1,
  remark: '',
})

let initialVideoSite = false
const newSiteForm = ref<ReturnType<typeof createEmptyForm>>(createEmptyForm())
// 新增站点时的置顶选择：只在“确认新增”成功时随新增保存。
const newSitePinned = ref(false)
const editingAuthMode = ref<UpstreamSiteForm['authMode']>('password')
const credentialsRequired = computed(() => !editingSiteId.value || newSiteForm.value.authMode !== editingAuthMode.value)
const editingBaseURL = ref('')
const domainMigrationConfirmed = ref(false)
const domainMigrationConfirmationError = ref(false)
// Keep the backend comparison rules, including case, without URL's automatic
// hostname lowercasing. Validation remains the existing form/backend contract.
const normalizedSiteURL = (value: string): string => {
  const trimmed = value.trim()
  const absolute = trimmed.includes('://') ? trimmed : `https://${trimmed}`
  return absolute.split(/[?#]/, 1)[0]!.replace(/\/+$/, '')
}
const migrationTargetURL = computed(() => normalizedSiteURL(newSiteForm.value.siteUrl))
const siteLink = computed(() => parseUpstreamLink(normalizedSiteURL(newSiteForm.value.siteUrl)))
const domainMigrationRequired = computed(() => Boolean(editingSiteId.value) && migrationTargetURL.value !== normalizedSiteURL(editingBaseURL.value))

watch([() => newSiteForm.value.siteUrl, editingSiteId, isAddModalOpen], () => {
  domainMigrationConfirmed.value = false
  domainMigrationConfirmationError.value = false
}, { flush: 'sync' })
watch(domainMigrationConfirmed, () => { domainMigrationConfirmationError.value = false })

const showEditFailureHelp = computed(() => Boolean(editingSiteId.value) && ['login', 'refresh', 'verify', 'metrics'].includes(addFailure.value?.stage ?? ''))
const isTokenCreate = computed(() => !editingSiteId.value && newSiteForm.value.authMode === 'token' && newSiteForm.value.platform !== 'newapi')
const compactTokenFailure = computed(() => isTokenCreate.value && Boolean(addErrorKey.value) && ['refresh', 'verify', 'metrics'].includes(addFailure.value?.stage ?? '') && !addFailure.value?.fields?.length && !['admin.upstream.errors.invalidFields', 'admin.upstream.errors.identityCheckFailed'].includes(addErrorKey.value ?? ''))
const canForceSave = computed(() => compactTokenFailure.value)
const failureDetailsVersion = ref(0)
watch(addFailure, () => { failureDetailsVersion.value += 1 }, { flush: 'sync' })
const failureAlert = ref<HTMLDivElement | null>(null)
watch(failureDetailsVersion, async (_version, _previous, onCleanup) => {
  if (!isAddModalOpen.value || !compactTokenFailure.value) return
  const expectedFailure = addFailure.value
  const expectedWorkspace = workspaceId.value
  let cancelled = false
  onCleanup(() => { cancelled = true })
  await nextTick()
  if (cancelled || !isAddModalOpen.value || !compactTokenFailure.value || addFailure.value !== expectedFailure || workspaceId.value !== expectedWorkspace) return
  failureAlert.value?.scrollIntoView?.({ block: 'nearest' })
}, { flush: 'post' })
watch([newSiteForm, newSitePinned], () => {
  if (!editingSiteId.value) clearAddFailure()
}, { deep: true, flush: 'sync' })
// These reasons come from concrete transport/response evidence or an explicit
// upstream business refusal. HTTP authentication failures alone prove no cause.
const directFailureReasonKeys = new Set([
  'admin.upstream.errors.networkTimeout',
  'admin.upstream.errors.networkUnreachable',
  'admin.upstream.errors.tlsFailed',
  'admin.upstream.errors.announcementAckRequired',
  'admin.upstream.errors.upstreamInsufficientBalance',
  'admin.upstream.errors.upstreamKeyQuotaExhausted',
  'admin.upstream.errors.upstreamKeyExpired',
  'admin.upstream.errors.invalidResponse',
  'admin.upstream.errors.loginIncomplete',
])
const tokenFailureSummary = computed(() => {
  const stage = addFailure.value?.stage
  const step = t(stage === 'verify' ? 'admin.upstream.failure.readAccountFailed' : stage === 'metrics' ? 'admin.upstream.failure.readDataFailed' : 'admin.upstream.failure.refreshFailed')
  const status = addFailure.value?.httpStatus
  const response = typeof status === 'number' && status > 0 ? String(status) : t('admin.upstream.failure.noResponse')
  const reasonKey = addFailure.value?.errorKey || addErrorKey.value || ''
  const fallbackReason = t(directFailureReasonKeys.has(reasonKey) ? reasonKey : 'admin.upstream.failure.noUpstreamReason')
  const reason = stage === 'refresh' && status === 404 ? t('admin.upstream.failure.refreshRouteMissing') : addFailure.value?.upstreamMessage?.trim() || fallbackReason
  return `${step}（${response}）：${reason}`
})
const savedWithoutVerificationKey = 'admin.upstream.errors.savedWithoutVerification'
const siteNeedsVerification = (site: UpstreamSite): boolean => site.platform === 'sub2api' && site.status === 'error' && site.errorKey === savedWithoutVerificationKey
const usesRefreshToken = computed(() => newSiteForm.value.platform !== 'newapi' && newSiteForm.value.authMode === 'token' && newSiteForm.value.refreshToken.trim() !== '')
// 刷新接口 404 说明这个地址上没有登录接口，Refresh Token 没有被使用，不能提示“可能已被使用”。
const refreshRouteMissing = computed(() => addFailure.value?.stage === 'refresh' && addFailure.value?.httpStatus === 404)
const showRefreshTokenNotUsed = computed(() => usesRefreshToken.value && refreshRouteMissing.value)
const showRefreshTokenWarning = computed(() => usesRefreshToken.value && !refreshRouteMissing.value && ['refresh', 'verify', 'metrics', 'save'].includes(addFailure.value?.stage ?? '') && !addFailure.value?.upstreamMessage?.includes(t('admin.upstream.failure.refreshTokenUsed')))

watch(
  () => newSiteForm.value.platform,
  (platform) => {
    if (platform === 'newapi' && newSiteForm.value.authMode === 'token') {
      newSiteForm.value.authMode = 'user_key'
    } else if (platform !== 'newapi' && newSiteForm.value.authMode === 'user_key') {
      newSiteForm.value.authMode = 'token'
    }
  },
)

const submitSite = async (forceSave = false) => {
  if (isAdding.value) return
  if (domainMigrationRequired.value && !domainMigrationConfirmed.value) {
    domainMigrationConfirmationError.value = true
    return
  }
  const form = { ...newSiteForm.value }
  if (form.platform !== 'newapi' || (editingSiteId.value && form.videoSite === initialVideoSite)) delete form.videoSite
  const success = editingSiteId.value
    ? await updateSite(editingSiteId.value, {
      ...form,
      ...(domainMigrationRequired.value ? { confirmDomainMigration: domainMigrationConfirmed.value } : {}),
    })
    : await addSite(form, newSitePinned.value, forceSave ? { forceSave: true } : undefined)
  if (!success) return
  isAddModalOpen.value = false
  newSiteForm.value = createEmptyForm()
  newSitePinned.value = false
  editingSiteId.value = null
}

const handleAddSite = () => submitSite()
const handleForceSave = () => {
  if (!canForceSave.value || isAdding.value) return
  return submitSite(true)
}

const handleEditSite = (site: UpstreamSite) => {
  clearAddFailure()
  editingSiteId.value = site.id
  editingAuthMode.value = site.authMode ?? 'password'
  editingBaseURL.value = site.baseUrl
  initialVideoSite = isVideoSite(site)
  domainMigrationConfirmed.value = false
  domainMigrationConfirmationError.value = false
  newSiteForm.value = {
    name: site.name,
    siteUrl: site.baseUrl,
    apiUrl: site.apiUrl ?? '',
    platform: site.platform,
    videoSite: initialVideoSite,
    authMode: site.authMode ?? 'password',
    account: site.account,
    password: '',
    accessToken: '',
    refreshToken: '',
    tokenType: 'Bearer',
    userId: site.authMode === 'user_key' ? site.account : '',
    rechargeRate: site.rechargeRate > 0 ? site.rechargeRate : 1,
    remark: site.remark,
  }
  isAddModalOpen.value = true
}

const editingSite = computed(() => {
  if (!editingSiteId.value) return null
  return upstreamSites.value.find(site => site.id === editingSiteId.value) ?? null
})

const openAddSiteModal = () => {
  clearAddFailure()
  newSitePinned.value = false
  isAddModalOpen.value = true
}

const failureFieldLabel = (field: string): string => {
  if (field === 'accessToken' && newSiteForm.value.authMode === 'user_key') return t('admin.upstream.modal.form.userKey')
  const fields: Record<string, string> = { name: 'siteName', siteUrl: 'siteUrl', websiteUrl: 'websiteUrl', apiUrl: 'apiUrl', platform: 'platform', videoSite: 'videoSite', authMode: 'authMode', account: 'account', password: 'password', accessToken: 'accessToken', refreshToken: 'refreshToken', tokenType: 'tokenType', userId: 'userId', rechargeRate: 'rechargeRate', remark: 'remark' }
  return fields[field] ? t(`admin.upstream.modal.form.${fields[field]}`) : t('admin.upstream.errors.invalidFields')
}

const closeSiteModal = () => {
  clearAddFailure()
  isAddModalOpen.value = false
  editingSiteId.value = null
  newSiteForm.value = createEmptyForm()
  newSitePinned.value = false
}

const requestDeleteSite = (id: string) => {
  if (deletePending.value) return
  const site = upstreamSites.value.find(item => item.id === id)
  if (!site) return
  deletingSite.value = { id, name: site.name }
  deleteErrorKey.value = null
  deleteFailure.value = null
  deleteRemoteResult.value = null
  deleteNotice.value = null
}

const cancelDeleteSite = () => {
  if (deletePending.value) return
  deletingSite.value = null
  deleteErrorKey.value = null
  deleteFailure.value = null
  deleteRemoteResult.value = null
}

const confirmDeleteSite = async () => {
  const target = deletingSite.value
  if (!target || deletePending.value) return
  deletePending.value = true
  deleteErrorKey.value = null
  deleteFailure.value = null
  deleteRemoteResult.value = null
  try {
    const result = await deleteSite(target.id)
    if (deletingSite.value !== target) return
    deleteNotice.value = { name: target.name, result }
    deletePending.value = false
    cancelDeleteSite()
  } catch (error) {
    if (deletingSite.value !== target) return
    deleteErrorKey.value = error instanceof Error ? error.message : 'admin.upstream.errors.unknown'
    deleteFailure.value = error instanceof Error && 'failure' in error ? (error.failure as UpstreamFailure | undefined) ?? null : null
    deleteRemoteResult.value = error instanceof Error && 'removal' in error ? (error.removal as Partial<SiteRemovalResult> | undefined) ?? null : null
  } finally {
    if (deletingSite.value === target) deletePending.value = false
  }
}

const filteredSites = computed(() => {
  if (!searchQuery.value) return upstreamSites.value
  return upstreamSites.value.filter(site =>
    site.name.toLowerCase().includes(searchQuery.value.toLowerCase())
    || site.baseUrl.toLowerCase().includes(searchQuery.value.toLowerCase())
  )
})

const sortedSites = computed(() => sortUpstreamSites(filteredSites.value, sortField.value, sortDirection.value))

const toggleSort = (field: UpstreamSortField) => {
  if (sortField.value === field) {
    sortDirection.value = sortDirection.value === 'asc' ? 'desc' : 'asc'
    return
  }
  sortField.value = field
  sortDirection.value = 'desc'
}

const ariaSort = (field: UpstreamSortField): 'ascending' | 'descending' | 'none' => {
  if (sortField.value !== field) return 'none'
  return sortDirection.value === 'asc' ? 'ascending' : 'descending'
}

const statusClasses: Record<UpstreamStatus, string> = {
  connecting: 'bg-primary/10 text-primary border-primary/20',
  syncing: 'bg-warning/10 text-warning border-warning/20',
  connected: 'bg-signal/10 text-signal border-signal/20',
  error: 'bg-warning/10 text-warning border-warning/20',
}

const statusLabel = (status: UpstreamStatus): string => t(`admin.upstream.status.${status}`)
const siteDisplayStatus = (site: UpstreamSite): UpstreamStatus =>
  site.syncRetry?.phase === 'stopped' || upstreamSiteAuthUnconfirmed(site, siteSyncStates.value.get(site.id)) ? 'error' : site.status
const siteStatusLabel = (site: UpstreamSite): string =>
  upstreamSiteAuthUnconfirmed(site, siteSyncStates.value.get(site.id)) ? '连接状态待确认' : statusLabel(siteDisplayStatus(site))

const toggleSiteEnabled = (site: UpstreamSite) => {
  if (siteNeedsVerification(site)) return
  void setSiteEnabled(site.id, !site.enabled)
}

// 修改站点时点一下立即保存；新增站点时只记录选择，随“确认新增”保存。
const pinSwitchOn = computed(() => editingSite.value ? editingSite.value.pinned === true : newSitePinned.value)
const pinHelpText = computed(() => {
  if (!editingSite.value) return t('admin.upstream.pin.createHelp')
  return t(pinSwitchOn.value ? 'admin.upstream.pin.pinnedHelp' : 'admin.upstream.pin.unpinnedHelp')
})
const togglePin = () => {
  if (editingSite.value) {
    void setSitePinned(editingSite.value.id, !pinSwitchOn.value)
    return
  }
  if (!editingSiteId.value) newSitePinned.value = !newSitePinned.value
}
const pinFailureText = (value: string): string => {
  let reason = value
  if (value === 'admin.upstream.errors.siteNotFound' || value === 'auth.errors.unauthorized') reason = t(value)
  else if (value === 'admin.upstream.errors.network') reason = t('admin.upstream.pin.networkReason')
  else if (/^(?:admin|auth)\.[A-Za-z0-9_.]+$/.test(value)) reason = t('admin.upstream.pin.unknownReason')
  return t('admin.upstream.pin.failed', { reason })
}


// Groups Modal Logic
const isGroupsModalOpen = ref(false)
const selectedGroupSiteId = ref<string | null>(null)
const selectedSiteForGroups = computed(() => upstreamSites.value.find(site => site.id === selectedGroupSiteId.value) ?? null)
const isNewAPICatalog = computed(() => selectedSiteForGroups.value?.platform === 'newapi')
const groupSiteDeletedMessage = ref('')
const groupSnapshotError = ref('')
const groupDisplayNow = ref(Date.now())
const groupsPageActive = ref(true)
const groupsPageVisible = ref(document.visibilityState !== 'hidden')
const displayedGroups = computed(() => (selectedSiteForGroups.value?.metrics.groups ?? []).map(group => groupCostForDisplay(group, groupDisplayNow.value)))
let groupReadGeneration = 0
let groupReadController: AbortController | undefined
let groupReadTimer: ReturnType<typeof setTimeout> | undefined
let groupBoundaryTimer: ReturnType<typeof setTimeout> | undefined
let groupReadFailures = 0
const realConnections = ref<RealConnection[]>([])
const adminGroupHealth = ref<AdminGroupHealth[]>([])

const navigationConnectionsReady = ref(false)
const navigationHealthReady = ref(false)
const navigationHealthError = ref('')
const navigationError = ref('')
const navigationClickBusy = ref(false)
let navConnectionSeq = 0
let navHealthSeq = 0
const isSub2APIConnection = (c: RealConnection) => !c.adminPlatform || c.adminPlatform === 'sub2api'
const isOperationalConnection = (c: RealConnection) => isSub2APIConnection(c) && Boolean(c.adminAccountId?.trim()) && (!c.status || c.status === 'active')


// 可用分组弹窗卡片尺寸配置：保持布局流正常，只放大卡片本身和卡片内容间距。
const GROUP_CARD_SCALE = 1.5
const GROUP_CARD_SIZE_STYLE = {
  minHeight: `${Math.round(120 * GROUP_CARD_SCALE)}px`,
  padding: `${Math.round(12 * GROUP_CARD_SCALE)}px`,
}

const connectionMatchesGroup = (connection: RealConnection, siteId: string, group: UpstreamGroupInfo): boolean => (
  connection.upstreamSiteId === siteId &&
  (
    (connection.upstreamGroupId === group.id && (!isSub2APIMain.value || Boolean(connection.upstreamGroupId && group.id))) ||
    ((!connection.upstreamGroupId || !group.id) && connection.upstreamGroupName === group.name)
  )
)

const connectionsForGroup = (siteId: string, group: UpstreamGroupInfo): RealConnection[] => (
  realConnections.value.filter(connection => connectionMatchesGroup(connection, siteId, group))
)

const groupHasEnabledProbePolicy = (group: AdminGroupHealth): boolean => (
  group.hasEnabledProbePolicy ??
  group.hasEnabledPolicy ??
  group.assignedPolicies?.some(policy => policy.enabled) ??
  Boolean(group.hasAssignedPolicy)
)

const connectedAdminGroups = (connections: RealConnection[]): AdminGroupHealth[] => {
  if (isSub2APIMain.value) {
    if (!navigationHealthReady.value) return []
    const ids = new Set(connections.filter(isOperationalConnection).map(c => c.adminAccountId))
    return adminGroupHealth.value.filter(group => !group.accountsError && Array.isArray(group.accounts) && group.accounts.some(account => ids.has(account.id)))
  }
  const ids = new Set(connections.flatMap(connection => connection.ownGroupIds ?? []))
  const names = new Set(connections.flatMap(connection => connection.ownGroupNames ?? []))
  return adminGroupHealth.value.filter(group => ids.has(group.id) || names.has(group.name))
}

const groupCardState = (siteId: string, group: UpstreamGroupInfo): GroupCardState => {
  const connections = connectionsForGroup(siteId, group)
  if (isSub2APIMain.value) {
    if (!navigationConnectionsReady.value) return 'uncertain'
    if (!connections.length) return 'unconnected'
    if (connections.every(c => isSub2APIConnection(c) && c.status === 'missing' && Boolean(c.adminAccountId?.trim()))) return 'missing'
    if (!connections.some(isOperationalConnection)) return 'uncertain'
    const actualGroups = connectedAdminGroups(connections)
    if (!actualGroups.length) return 'uncertain'
    return actualGroups.some(groupHasEnabledProbePolicy) ? 'scheduled' : 'unscheduled'
  }
  if (connections.length === 0) return 'unconnected'
  return connectedAdminGroups(connections).some(groupHasEnabledProbePolicy) ? 'scheduled' : 'unscheduled'
}

const groupCardClasses = (siteId: string, group: UpstreamGroupInfo): string => {
  const state = groupCardState(siteId, group)
  if (state === 'uncertain') return 'border-warning/50 bg-warning/5 hover:border-warning'
  if (state === 'scheduled') return 'border-emerald-500/50 bg-emerald-500/[0.08] hover:border-emerald-500/75 hover:bg-emerald-500/[0.13]'
  if (state === 'unscheduled') return 'border-primary/50 bg-primary/[0.08] hover:border-primary/75 hover:bg-primary/[0.13]'
  return 'border-border/70 bg-white dark:bg-surface-elevated hover:border-border hover:bg-surface-elevated'
}

const groupStatusClasses = (state: GroupCardState): string => {
  if (state === 'unconnected') return ''
  if (state === 'missing') return 'border-border/70 bg-surface-elevated/90 text-muted-foreground'
  if (state === 'uncertain') return 'border-warning/30 bg-warning/10 text-warning'
  return state === 'scheduled'
    ? 'border-emerald-500/35 bg-emerald-500/[0.12] text-emerald-700 dark:text-emerald-300'
    : 'border-primary/30 bg-primary/[0.12] text-primary'
}

const groupMultiplierClasses = (state: GroupCardState): string => {
  if (state === 'scheduled') return 'border-emerald-500/35 bg-emerald-500/[0.10] text-emerald-700 dark:text-emerald-300'
  if (state === 'unscheduled') return 'border-primary/35 bg-primary/[0.10] text-primary'
  return 'border-border/70 bg-surface-elevated/90 text-foreground'
}

const groupStatusLabel = (state: GroupCardState): string => {
  if (state === 'unconnected') return ''
  if (state === 'missing') return '旧对接待清理'
  if (state === 'uncertain') return '暂时无法定位主站账号'
  return t(state === 'scheduled' ? 'admin.upstream.fields.groupScheduling' : 'admin.upstream.fields.groupNotScheduling')
}

const readNavigationConnections = async (owner: () => boolean = () => true): Promise<boolean> => {
  const expectedWorkspace = workspaceId.value, seq = ++navConnectionSeq
  const current = () => seq === navConnectionSeq && expectedWorkspace === workspaceId.value && owner()
  try {
    const result = await listRealConnections()
    if (!current()) return false
    if (!Array.isArray(result)) throw new Error('对接列表格式不完整')
    realConnections.value = result
    navigationConnectionsReady.value = true
    navigationError.value = ''
    return true
  } catch (err) {
    if (current()) {
      navigationConnectionsReady.value = false
      const message = err instanceof Error ? err.message : ''
      navigationError.value = `读取最新账号对接失败：${safeScopedErrorText(te(message) ? t(message) : /^admin\./.test(message) ? '' : message) || '原因无法确认'}；请重新打开或点击核对。`
      if (!isSub2APIMain.value) realConnections.value = []
    }
    return false
  }
}
const loadGroupNavigationData = async () => {
  const expectedWorkspace = workspaceId.value, seq = ++navHealthSeq
  navigationHealthReady.value = false
  navigationHealthError.value = ''
  if (isSub2APIMain.value) navigationConnectionsReady.value = false
  await Promise.all([readNavigationConnections(), (async () => {
    try {
      const result = await getConnectionHealthAdminGroups()
      if (seq !== navHealthSeq || expectedWorkspace !== workspaceId.value) return
      if (!Array.isArray(result)) throw new Error('分组列表格式不完整')
      adminGroupHealth.value = result; navigationHealthReady.value = true
    } catch (caught) {
      if (seq !== navHealthSeq || expectedWorkspace !== workspaceId.value) return
      navigationHealthReady.value = false
      adminGroupHealth.value = []
      const message = caught instanceof Error ? caught.message : ''
      const detail = te(message) ? t(message) : /^admin\./.test(message) ? '' : message
      navigationHealthError.value = safeScopedErrorText(detail) || '原因尚未确认'
    }
  })()])
}
const inventoryCheck = useMainAccountInventoryCheck(() => currentAccount.value, readNavigationConnections)
const { busy: inventoryBusy, site: inventorySite, summary: inventorySummary, error: inventoryError } = inventoryCheck
const checkAllMainAccounts = () => inventoryCheck.run()
const checkSiteMainAccounts = () => {
  const siteId = selectedGroupSiteId.value
  if (siteId) void inventoryCheck.run(siteId, () => isGroupsModalOpen.value && selectedGroupSiteId.value === siteId)
}

const openGroupsModal = (site: UpstreamSite) => {
  groupSiteDeletedMessage.value = ''
  selectedGroupSiteId.value = site.id
  isGroupsModalOpen.value = true
  void loadGroupNavigationData()
}

const closeGroupsModal = () => {
  if (inventorySite.value) inventoryCheck.reset()
  isGroupsModalOpen.value = false
  selectedGroupSiteId.value = null
  groupSnapshotError.value = ''
}

const isSiteSettingsOpen = ref(false)
const selectedSiteForSettings = ref<UpstreamSite | null>(null)

const openSiteSettings = (site: UpstreamSite) => {
  selectedSiteForSettings.value = site
  isSiteSettingsOpen.value = true
}

const closeSiteSettings = () => {
  isSiteSettingsOpen.value = false
  selectedSiteForSettings.value = null
}

const groupedGroups = computed(() => {
  const groups = displayedGroups.value
  if (!isNewAPICatalog.value) {
    const legacyGroups = groups.reduce<Record<string, UpstreamGroupInfo[]>>((acc, group) => {
      const platform = group.platform ?? t('admin.upstream.fields.unknownPlatform')
      if (!acc[platform]) acc[platform] = []
      acc[platform].push(group)
      return acc
    }, Object.create(null))
    return Object.entries(legacyGroups).map(([title, groups]) => ({ key: title, title, groups }))
  }
  const sections = new Map<string, { key: string; title: string; groups: UpstreamGroupInfo[] }>()
  for (const group of groups) {
    const catalog = readGroupCatalogMetadata(group)
    let section = ''
    if (group.name.toLowerCase() === 'auto') section = 'auto'
    else if (catalog.modelAvailability === 'unavailable') section = 'noModels'
    else if (!catalog.categoryConfirmed) section = 'unconfirmed'
    else if (catalog.detectedPlatforms.length > 1) section = 'multiple'

    const category = catalog.detectedPlatforms[0]
    const key = section || `category:${category}`
    let entry = sections.get(key)
    if (!entry) {
      const title = section ? t(`admin.groupCatalog.sections.${section}`) : groupCatalogCategoryLabel(category)
      entry = { key, title, groups: [] }
      sections.set(key, entry)
    }
    entry.groups.push(group)
  }
  return [...sections.values()]
})

const formatMultiplier = (value: number): string => (
  t('admin.groupRates.format.multiplier', { value: Number(value.toFixed(4)).toString() })
)

const convertedMultiplierDisplay = (site: UpstreamSite, group: UpstreamGroupInfo): string => {
  if (group.multiplier === null || !Number.isFinite(group.multiplier) || site.rechargeRate <= 0 || !Number.isFinite(site.rechargeRate)) {
    return group.multiplierDisplay
  }
  return formatMultiplier(group.multiplier * site.rechargeRate)
}

const marginActive = computed(() => isSub2APIMain.value && isGroupsModalOpen.value && groupsPageActive.value)
const { today, pending: marginPending, error: marginError, selectLatest, read: readMargin } = useGroupMarginToday(workspaceId, marginActive, groupDisplayNow)
const marginTarget = shallowRef<{ anchor: HTMLElement; key: string }>()
const marginPreview = computed(() => {
  const site = selectedSiteForGroups.value
  const target = marginTarget.value
  if (!target || !site || !marginActive.value) return
  const group = displayedGroups.value.find(item => (item.id || item.name) === target.key)
  if (!group) return
  const connections = connectionsForGroup(site.id, group)
  const connected = connectedAdminGroups(connections)
  const incomplete = connections.some(c => !isOperationalConnection(c) || !connected.some(g => g.accounts.some(a => a.id === c.adminAccountId)))
  return buildMarginPreview(site, group, groupCardState(site.id, group), adminGroupHealth.value,
    navigationHealthReady.value, connected, incomplete, today.value?.margins, navigationHealthError.value)
})
let marginCloseTimer: ReturnType<typeof setTimeout> | undefined
const keepMargin = () => clearTimeout(marginCloseTimer)
const closeMargin = () => {
  keepMargin()
  marginTarget.value = undefined
}
const leaveMargin = () => {
  if (!marginTarget.value) return
  keepMargin()
  marginCloseTimer = setTimeout(closeMargin, 180)
}
const showMargin = (event: Event, group: UpstreamGroupInfo) => {
  if (!marginActive.value) return
  keepMargin()
  if (singaporeDay(groupDisplayNow.value) !== singaporeDay(Date.now())) groupDisplayNow.value = Date.now()
  selectLatest()
  marginTarget.value = { anchor: event.currentTarget as HTMLElement, key: group.id || group.name }
}
const focusMargin = (event: Event, group: UpstreamGroupInfo) => {
  if (!marginActive.value) return
  event.preventDefault()
  showMargin(event, group)
  void nextTick(() => document.getElementById('group-margin')?.focus({ preventScroll: true }))
}
const onGroupsEscape = (event: KeyboardEvent) => {
  if (event.key !== 'Escape') return
  event.stopPropagation()
  if (marginTarget.value) {
    if (document.activeElement?.id === 'group-margin') marginTarget.value.anchor.focus({ preventScroll: true })
    closeMargin()
  } else closeGroupsModal()
}
watch(marginActive, enabled => {
  if (enabled) document.addEventListener('keydown', onGroupsEscape, true)
  else {
    closeMargin()
    document.removeEventListener('keydown', onGroupsEscape, true)
  }
}, { flush: 'sync' })

const openGroupDestination = async (group: UpstreamGroupInfo) => {
  const site = selectedSiteForGroups.value
  if (!site || navigationClickBusy.value || inventoryBusy.value) return
  const expectedWorkspace = workspaceId.value
  const current = () => expectedWorkspace === workspaceId.value && isGroupsModalOpen.value && selectedGroupSiteId.value === site.id
  if (isSub2APIMain.value) {
    navigationClickBusy.value = true
    try { if (!await readNavigationConnections(current)) return }
    finally { navigationClickBusy.value = false }
    if (!current()) return
  }
  const connections = connectionsForGroup(site.id, group)
  if (isSub2APIMain.value) {
    const valid = connections.filter(isOperationalConnection)
    const groups = connectedAdminGroups(valid)
    let destination: AdminGroupHealth | undefined
    for (const connection of valid) {
      const matching = groups.filter(candidate => candidate.accounts.some(a => a.id === connection.adminAccountId))
      destination = matching.find(candidate => connection.ownGroupIds?.includes(candidate.id) || connection.ownGroupNames?.includes(candidate.name)) ?? matching[0]
      if (destination) break
    }
    if (destination) {
      const accountIds = [...new Set(valid.filter(c => destination!.accounts.some(a => a.id === c.adminAccountId)).map(c => c.adminAccountId))]
      closeGroupsModal()
      void router.push({ name: 'AdminConnectionHealth', query: { focusGroupId: destination.id, focusGroupName: destination.name, focusAccountIds: accountIds.join(','), focusWorkspace: expectedWorkspace } })
      return
    }
    closeGroupsModal()
    void router.push({ name: 'AdminGroupRates', query: { siteId: site.id, focusGroup: group.name, focusGroupId: group.id || undefined } })
    return
  }
  closeGroupsModal()
  if (connections.length === 0) {
    void router.push({ name: 'AdminGroupRates', query: { siteId: site.id, focusGroup: group.name, focusGroupId: group.id || undefined } })
    return
  }
  const connection = connections[0]!
  const ownGroupId = connection.ownGroupIds?.[0] ?? ''
  const ownGroupName = connection.ownGroupNames?.[0] ?? ''
  void router.push({ name: 'AdminConnectionHealth', query: { focusGroupId: ownGroupId || undefined, focusGroupName: ownGroupId ? undefined : ownGroupName || undefined } })
}

const selectedSiteSyncFailed = computed(() => {
  const site = selectedSiteForGroups.value
  return site != null && (siteDisplayStatus(site) === 'error' || siteSyncStates.value.get(site.id)?.phase === 'error')
})

const siteCostStatus = computed(() => {
  const metrics = selectedSiteForGroups.value?.metrics
  if (!metrics) return ''
  const now = groupDisplayNow.value
  const today = singaporeDay(now)
  const net = metrics.todayNetConsume
  const value = metrics.todayConsume.value
  const observed = net ? net.checkedAt ?? NaN : Date.parse(metrics.todayConsumeAt ?? '')
  const observedAt = new Date(observed)
  const validDate = net ? net.date === today : metrics.todayConsumeTimezone === 'Asia/Singapore' && metrics.todayConsumeDate === today
  if (!validDate || value == null || !Number.isFinite(value) || value < 0 ||
    !Number.isFinite(observedAt.getTime()) || observed > now || singaporeDay(observed) !== today ||
    (metrics.todayConsumeStatus !== 'ok' && metrics.todayConsumeStatus !== 'unreadable')) {
    return '今天的站点总费用暂不可用'
  }
  const time = groupCostObservedTime(observedAt.toISOString())
  return metrics.todayConsumeStatus === 'unreadable' || selectedSiteSyncFailed.value
    ? `站点总费用暂用 ${time} 的金额`
    : `站点总费用更新于 ${time}`
})

const groupCostTimeLabel = (group: UpstreamGroupInfo): string => {
  // displayedGroups has already checked the amount and observation time.
  if (group.todayCost == null || !group.costObservedAt) return ''
  const time = groupCostObservedTime(group.costObservedAt)
  if (group.costMode === 'exact') return `更新于 ${time}`
  if (group.costMode === 'retained') return `暂用 ${time} 的金额`
  return ''
}

const sharedGroupCostTimeLabel = computed(() => {
  const first = displayedGroups.value[0]
  const label = first ? groupCostTimeLabel(first) : ''
  if (!first || !label) return ''
  const observed = Date.parse(first.costObservedAt ?? '')
  return displayedGroups.value.every(group =>
    group.todayCost != null && group.costMode === first.costMode && Date.parse(group.costObservedAt ?? '') === observed,
  ) ? `分组费用${label}` : ''
})

const groupCostReasonDisplay = (group: UpstreamGroupInfo): string => {
 const reason = safeScopedErrorText(costFailureText(group.costReason))
 if (group.costMode === 'retained' && !reason) {
  const observed = group.costObservedAt ? new Date(group.costObservedAt) : null
  const time = observed && Number.isFinite(observed.getTime()) ? groupCostObservedTime(group.costObservedAt) : '上次已确认时间'
  return `沿用截至 ${time} 的费用；暂未取得更新记录，可在允许重试后同步这个站点；不会修改主站。`
 }
 return reason || (group.todayCost == null ? '暂无当日费用记录，可同步这个站点重试；不会修改主站。' : '')
}
const hasUnattributedCost = (group: UpstreamGroupInfo): boolean => group.todayCost != null && Number.isFinite(group.todayCost) && group.costComplete === false && group.unattributedCost != null && Number.isFinite(group.unattributedCost) && group.unattributedCost > 0
const unmatchedCostDisplay = (amount?: number | null): string => amount != null && amount > 0 && amount < 0.01 ? '少于0.01' : (amount ?? 0).toFixed(2)
const selectedUnattributedGroup = computed(() => displayedGroups.value.find(hasUnattributedCost))
const sharedGroupCostReasons = computed(() => {
  const counts = new Map<string, number>()
  for (const group of displayedGroups.value) {
    const reason = groupCostReasonDisplay(group)
    if (reason) counts.set(reason, (counts.get(reason) ?? 0) + 1)
  }
  return [...counts].filter(([, count]) => count > 1).map(([reason]) => reason)
})
const groupSnapshotErrorDisplay = computed(() => {
  if (!groupSnapshotError.value) return ''
  const retained = displayedGroups.value.some(group => group.todayCost != null)
    ? '暂时显示各分组仍有效的费用'
    : '当前没有可用的今日分组费用'
  return `读取 Hub 保存的本站费用失败：${groupSnapshotError.value}；${retained}，页面将稍后重试，请检查 Hub 服务连接；也可关闭弹窗后同步这个站点，不会修改主站。`
})

const canReadGroupSnapshot = () => isGroupsModalOpen.value && !!selectedGroupSiteId.value && groupsPageActive.value && groupsPageVisible.value
const stopGroupSnapshotRead = () => {
  groupReadGeneration++
  groupReadController?.abort()
  groupReadController = undefined
  if (groupReadTimer) clearTimeout(groupReadTimer)
  if (groupBoundaryTimer) clearTimeout(groupBoundaryTimer)
  groupReadTimer = undefined; groupBoundaryTimer = undefined
}
const scheduleGroupDisplayBoundary = () => {
  if (groupBoundaryTimer) clearTimeout(groupBoundaryTimer)
  groupBoundaryTimer = undefined
  groupDisplayNow.value = Date.now()
  if (!canReadGroupSnapshot()) return
  const boundary = nextGroupCostDisplayBoundary(selectedSiteForGroups.value?.metrics.groups ?? [], groupDisplayNow.value)
  groupBoundaryTimer = setTimeout(scheduleGroupDisplayBoundary, Math.max(1, boundary - Date.now()))
}
const readGroupSnapshot = async () => {
  const id = selectedGroupSiteId.value
  if (!canReadGroupSnapshot() || !id || pendingSiteOperations.value.has(id) || groupReadController) return
  const generation = groupReadGeneration
  const expectedWorkspace = workspaceId.value
  const controller = new AbortController()
  groupReadController = controller
  try {
    const applied = await readSiteSnapshot(id, controller.signal, expectedWorkspace)
    if (generation !== groupReadGeneration || controller.signal.aborted) return
    if (applied) { groupReadFailures = 0; groupSnapshotError.value = '' }
  } catch (error) {
    if (generation !== groupReadGeneration || controller.signal.aborted || (error instanceof Error && error.name === 'AbortError')) return
    groupReadFailures++
    const detail = error instanceof Error && 'failure' in error ? (error.failure as UpstreamFailure | undefined)?.errorDetail : undefined
    groupSnapshotError.value = safeScopedErrorText(detail) || '本站缓存读取失败，具体原因未返回，请检查 Hub 服务读取日志后重试；页面仅保留仍在今天且未过期的金额，不会修改主站。'
  } finally {
    if (generation === groupReadGeneration && groupReadController === controller) {
      groupReadController = undefined
      scheduleGroupDisplayBoundary()
      if (canReadGroupSnapshot() && !pendingSiteOperations.value.has(id)) groupReadTimer = setTimeout(() => { groupReadTimer = undefined; void readGroupSnapshot() }, groupReadFailures ? Math.min(groupReadFailures * 10_000, 30_000) : 5_000)
    }
  }
}
const restartGroupSnapshotRead = () => {
  stopGroupSnapshotRead()
  scheduleGroupDisplayBoundary()
  if (canReadGroupSnapshot()) void readGroupSnapshot()
}
watch([isGroupsModalOpen, selectedGroupSiteId, groupsPageActive, groupsPageVisible, () => pendingSiteOperations.value.has(selectedGroupSiteId.value ?? '')], () => {
  if (!isGroupsModalOpen.value) { groupReadFailures = 0; groupSnapshotError.value = '' }
  restartGroupSnapshotRead()
}, { flush: 'sync' })
watch(() => selectedSiteForGroups.value?.metrics.groups, scheduleGroupDisplayBoundary)
watch(selectedSiteForGroups, (site) => {
  if (isGroupsModalOpen.value && !site) {
    groupSiteDeletedMessage.value = '这个站点已删除，可返回站点列表查看其他站点；不会修改主站。'
    closeGroupsModal()
  }
})
watch(workspaceId, () => {
  deletePending.value = false
  cancelDeleteSite()
  deleteNotice.value = null
  closeSiteModal()
  closeGroupsModal()
  groupSnapshotError.value = ''; groupSiteDeletedMessage.value = ''
  closeSiteSettings()
  realConnections.value = []; adminGroupHealth.value = []
  navigationConnectionsReady.value = false; navigationHealthReady.value = false; navigationError.value = ''; navConnectionSeq++; navHealthSeq++
  void loadGroupNavigationData()
}, { flush: 'sync' })
const onGroupsVisibilityChanged = () => { groupsPageVisible.value = document.visibilityState !== 'hidden' }
onActivated(() => { groupsPageActive.value = true })
onDeactivated(() => { groupsPageActive.value = false; inventoryCheck.reset(); navConnectionSeq++; navHealthSeq++ })

const lastUpdatedDisplay = (site: UpstreamSite): string => {
  if (!site.lastSyncedAt) return t('admin.upstream.fields.notSynced')
  const value = new Date(site.lastSyncedAt)
  if (Number.isNaN(value.getTime())) return t('admin.upstream.fields.notSynced')
  return new Intl.DateTimeFormat(locale, { dateStyle: 'medium', timeStyle: 'short', timeZone: 'Asia/Singapore' }).format(value)
}

const subscriptionExpireDisplay = (site: UpstreamSite): string | null => {
  const raw = site.metrics.subscriptionExpireAt
  if (!raw) return null
  const value = new Date(raw)
  if (Number.isNaN(value.getTime())) return null
  const time = new Intl.DateTimeFormat(locale, { dateStyle: 'medium', timeStyle: 'short', timeZone: 'Asia/Singapore' }).format(value)
  return t('admin.upstream.fields.subscriptionExpireAt', { time })
}

const siteFailureKey = (site: UpstreamSite): string | null => {
  const syncState = siteSyncStates.value.get(site.id)
  if (syncState?.phase === 'error' && syncState.errorDetail) return syncState.errorDetail
 if (syncState?.phase === 'error' && syncState.errorKey) return syncState.errorKey
  return site.errorKey
}

const siteSyncFailureDisplay = (site: UpstreamSite): string | null => {
  const retry = site.syncRetry
  if (retry && !retryReadErrors.value.get(site.id)?.stopped) {
    const prefix = 'admin.upstream.syncRetry.'
    if (retry.phase === 'stopped') {
      const reason = retry.errorKey ? costFailureText(retry.errorKey) : ''
      return `${t(prefix + 'stopped')} ${retry.errorDetail || [reason, t(prefix + 'checkFailure')].filter(Boolean).join(' ')}`
    }
    const message = t(prefix + retry.phase, { attempted: retry.attempted })
    return [message, retry.errorDetail].filter(Boolean).join(' ')
  }
  const key = siteFailureKey(site)
  return key ? costFailureText(key) : null
}

const manualCostReasons = new Set([
  'admin.upstream.errors.announcementAckRequired',
  'admin.upstream.errors.upstreamInsufficientBalance',
  'admin.upstream.errors.upstreamKeyQuotaExhausted',
  'admin.upstream.errors.upstreamKeyExpired',
])
const costFailureDisplay = (site: UpstreamSite): string | null => {
  const detail = site.metrics.todayConsumeErrorDetail
  if (detail && site.settings.videoSite && site.metrics.todayNetConsume?.checkedAt) {
    return `${site.name} 的今日净消费无法确认，${detail} 余额不受影响。请检查上游账单后点「刷新」重试，不会修改主站。`
  }
  if (detail) return detail
 if (site.metrics.todayConsumeStatus !== 'unreadable') return null
  const key = site.metrics.todayConsumeErrorKey ?? 'admin.upstream.errors.request'
  const code = site.metrics.todayConsumeUpstreamCode ?? ''
  const status = site.metrics.todayConsumeHTTPStatus
  if (!manualCostReasons.has(key) && /^[A-Z0-9_]{1,64}$/.test(code) && Number.isInteger(status) && (status ?? 0) > 0) {
    return `上游拒绝（代码 ${code}，HTTP ${status}）`
  }
  return t(/^admin\.upstream\.errors\.[A-Za-z][A-Za-z0-9]*$/.test(key) ? key : 'admin.upstream.errors.request')
}
const siteCostFailure = computed(() => {
  const site = selectedSiteForGroups.value
  if (!site) return ''
  const date = site.metrics.todayNetConsume?.date ?? site.metrics.todayConsumeDate
  return !date || date === singaporeDay(groupDisplayNow.value) ? safeScopedErrorText(costFailureDisplay(site)) : ''
})

const groupDialogSiteSyncFailure = computed(() => {
  const site = selectedSiteForGroups.value
  if (!site || !selectedSiteSyncFailed.value) return ''
  const state = siteSyncStates.value.get(site.id)
  const directReason = state?.phase === 'error' && (state.errorDetail || state.errorKey)
  const reason = safeScopedErrorText(directReason ? costFailureText(directReason) : siteSyncFailureDisplay(site))
  if (reason && reason === siteCostFailure.value) return ''
  return reason || '这次未读全站点资料，请关闭弹窗后同步本站，或到站点列表查看同步结果。'
})

onMounted(() => {
  document.addEventListener('visibilitychange', onGroupsVisibilityChanged)
  void Promise.all([loadRefreshSettings(), loadGroupNavigationData()])
  void runRefresh()
})

onBeforeUnmount(() => {
  navConnectionSeq++; navHealthSeq++
  closeMargin()
  document.removeEventListener('keydown', onGroupsEscape, true)
  stopGroupSnapshotRead()
  document.removeEventListener('visibilitychange', onGroupsVisibilityChanged)
  stopCountdown()
})
</script>

<template>
  <div class="mx-auto min-w-0 w-full max-w-[1600px] space-y-6">
    <p v-if="groupSiteDeletedMessage" role="status" class="text-sm text-muted-foreground">{{ groupSiteDeletedMessage }}</p>
    <!-- Top Action Bar -->
    <div class="flex flex-col sm:flex-row items-start sm:items-center justify-between gap-4">
      <div class="flex flex-col gap-3 w-full sm:w-auto">
        <div class="relative w-full sm:w-80">
          <Search class="absolute left-3 top-1/2 -translate-y-1/2 w-4 h-4 text-muted-foreground" />
          <input
            v-model="searchQuery"
            name="upstreamSearch"
            type="text"
            :placeholder="t('admin.upstream.searchPlaceholder')"
            :aria-label="t('admin.upstream.searchPlaceholder')"
            autocomplete="off"
            spellcheck="false"
            class="h-10 w-full rounded-lg border border-border/50 bg-surface pl-10 pr-4 text-sm text-foreground outline-none transition-[color,background-color,border-color,box-shadow] placeholder:text-muted-foreground focus-visible:border-primary focus-visible:ring-2 focus-visible:ring-primary/30"
          />
        </div>
        <p class="text-xs text-muted-foreground">
          {{ t('admin.upstream.summary', { connected: connectedCount, total: enabledSiteCount }) }}
        </p>
        <p class="text-xs leading-5 text-muted-foreground">{{ t('admin.upstream.modal.form.websiteLinkHelp') }}</p>
      </div>

      <div class="flex w-full flex-wrap items-center gap-2 sm:w-auto sm:justify-end">
        <div class="flex shrink-0 items-center rounded-lg border border-border/50 bg-surface p-1" role="group" :aria-label="t('admin.upstream.viewMode.list')">
          <button
            type="button"
            @click="viewMode = 'list'"
            :class="{'bg-card shadow-sm text-foreground': viewMode === 'list', 'text-muted-foreground hover:text-foreground': viewMode !== 'list'}"
            class="rounded-md p-1.5 transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary"
            :title="t('admin.upstream.viewMode.list')"
            :aria-label="t('admin.upstream.viewMode.list')"
            :aria-pressed="viewMode === 'list'"
          >
            <List class="w-4 h-4" />
          </button>
          <button
            type="button"
            @click="viewMode = 'card'"
            :class="{'bg-card shadow-sm text-foreground': viewMode === 'card', 'text-muted-foreground hover:text-foreground': viewMode !== 'card'}"
            class="rounded-md p-1.5 transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary"
            :title="t('admin.upstream.viewMode.card')"
            :aria-label="t('admin.upstream.viewMode.card')"
            :aria-pressed="viewMode === 'card'"
          >
            <LayoutGrid class="w-4 h-4" />
          </button>
        </div>
        <div class="hidden md:flex h-10 items-center rounded-xl border border-border/50 bg-surface px-3 text-xs text-muted-foreground whitespace-nowrap">
          {{ countdownDisplay }}
        </div>
        <Button v-if="isSub2APIMain" variant="secondary" class="h-10 flex-1 gap-2 px-4 sm:flex-none" :disabled="inventoryBusy || navigationClickBusy || !currentAccount?.createdAt" data-testid="check-all-main-accounts" @click="checkAllMainAccounts">核对全部主站账号</Button>
        <Button :disabled="isRefreshing" @click="runRefresh" variant="secondary" class="h-10 flex-1 gap-2 px-4 sm:flex-none">
          <Loader2 v-if="isRefreshing" class="w-4 h-4 animate-spin" />
          <RefreshCw v-else class="w-4 h-4" />
          {{ isRefreshing ? t('admin.upstream.refresh.refreshing') : t('admin.upstream.refresh.action') }}
        </Button>
        <Button @click="openAddSiteModal" class="h-10 flex-1 gap-2 px-4 shadow-sm sm:flex-none">
          <Plus class="w-4 h-4" />
          {{ t('admin.upstream.addSite') }}
        </Button>
      </div>
    </div>

    <div v-if="isSub2APIMain" class="text-xs text-muted-foreground space-y-1" aria-live="polite">
      <p>{{ inventoryHelp }}</p>
      <p v-if="inventoryBusy && !inventorySite">正在核对主站账号，请稍候。</p>
      <p v-if="!inventorySite && inventorySummary">{{ inventorySummary }}</p>
      <p v-if="!inventorySite && inventoryError" role="alert" class="text-warning break-words">{{ inventoryError }}</p>
    </div>

    <!-- Cards Grid -->
    <div v-if="viewMode === 'card'" class="grid grid-cols-1 md:grid-cols-2 xl:grid-cols-3 2xl:grid-cols-4 gap-6">
      <div
        v-for="site in sortedSites"
        :key="site.id"
        class="group relative bg-card border border-border/60 rounded-2xl p-5 hover:border-primary/50 transition-colors shadow-sm hover:shadow-md"
        :class="{ 'opacity-60 hover:opacity-80': !site.enabled }"
      >
        <!-- Sync Progress Overlay -->
        <div
          v-if="site.enabled && (siteSyncStates.get(site.id)?.phase === 'syncing' || siteSyncStates.get(site.id)?.phase === 'done')"
          class="absolute inset-0 z-10 flex flex-col items-center justify-center rounded-2xl backdrop-blur-sm transition-all"
          :class="{
            'bg-background/60': siteSyncStates.get(site.id)?.phase === 'syncing',
            'bg-signal/10 dark:bg-signal/5': siteSyncStates.get(site.id)?.phase === 'done',
          }"
        >
          <template v-if="siteSyncStates.get(site.id)?.phase === 'syncing'">
            <Loader2 class="h-6 w-6 animate-spin text-primary" />
            <span class="mt-2 text-sm font-medium text-foreground">{{ t('admin.upstream.syncStream.syncing') }}</span>
          </template>
          <template v-else-if="siteSyncStates.get(site.id)?.phase === 'done'">
            <CheckCircle2 class="h-6 w-6 text-signal" />
            <span class="mt-2 text-sm font-medium text-signal">{{ t('admin.upstream.syncStream.done') }}</span>
          </template>
        </div>

        <!-- Card Header -->
        <div class="flex flex-col gap-4 mb-5 border-b border-border/40 pb-4">
          <div class="flex items-start justify-between gap-2">
            <div class="flex items-center gap-3 min-w-0">
              <div :class="['w-10 h-10 rounded-xl flex items-center justify-center font-bold text-lg shrink-0', site.logoBg]">
                {{ site.logo }}
              </div>
              <div class="flex flex-col min-w-0">
                <a v-if="!upstreamWebsiteLink(site).disabledReason" :href="upstreamWebsiteLink(site).href" target="_blank" rel="noopener noreferrer" class="font-semibold text-lg text-foreground hover:text-primary transition-colors cursor-pointer truncate" :title="site.name">
                  {{ site.name }}
                </a>
                <template v-else><span class="font-semibold text-lg text-foreground truncate">{{ site.name }}</span><p class="text-xs text-muted-foreground">{{ upstreamWebsiteLink(site).disabledReason }}</p></template>
                <span class="px-2 py-0.5 mt-1 rounded-md bg-primary/10 text-primary border border-primary/20 text-[10px] font-bold uppercase tracking-wider w-fit">
                  {{ t(`admin.upstream.modal.form.platforms.${site.platform}`) }}
                </span>
              </div>
            </div>

            <div class="flex shrink-0 items-center gap-1.5">
              <span
                v-if="site.enabled && site.pinned === true"
                data-test="site-pinned-label"
                class="text-[11px] text-muted-foreground"
                :title="t('admin.upstream.pin.badgeTitle')"
              >{{ t('admin.upstream.pin.badge') }}</span>
              <div
                class="flex items-center gap-1.5 px-2 py-1 rounded-md text-[11px] font-medium border shrink-0"
                :class="site.enabled ? statusClasses[siteDisplayStatus(site)] : 'bg-muted text-muted-foreground border-border/60'"
              >
                <Loader2 v-if="site.enabled && (siteDisplayStatus(site) === 'connecting' || siteDisplayStatus(site) === 'syncing')" class="w-3 h-3 animate-spin" />
                <CheckCircle2 v-else-if="site.enabled && siteDisplayStatus(site) === 'connected'" class="w-3 h-3" />
                <XCircle v-else class="w-3 h-3" />
                {{ site.enabled ? siteStatusLabel(site) : t('admin.upstream.status.disabled') }}
              </div>
            </div>
          </div>
        </div>

        <!-- Card Body (Stats) -->
        <div class="space-y-4">
          <div class="grid grid-cols-3 gap-3">
            <div class="flex flex-col items-center justify-center p-3 rounded-xl bg-surface/50 border border-border/40">
              <span class="text-xs text-muted-foreground mb-1">{{ t('admin.upstream.fields.balance') }}</span>
              <span v-if="amountMetricDisplay(site, site.metrics.balance)" class="font-bold text-primary text-sm text-center">
                {{ amountMetricDisplay(site, site.metrics.balance) }}
              </span>
              <span :class="[amountMetricDisplay(site, site.metrics.balance) ? 'text-[10px] font-medium text-primary/70 mt-0.5' : 'font-bold text-primary text-sm', 'text-center']">
                {{ usdMetricDisplay(site.metrics.balance) }}
              </span>
              <span v-if="subscriptionExpireDisplay(site)" class="text-[10px] text-muted-foreground mt-0.5 text-center">
                {{ subscriptionExpireDisplay(site) }}
              </span>
            </div>
            <div class="flex flex-col items-center justify-center p-3 rounded-xl bg-surface/50 border border-border/40">
              <span class="text-xs text-muted-foreground mb-1">{{ t('admin.upstream.fields.todayConsume') }}</span>
              <span v-if="amountMetricDisplay(site, site.metrics.todayConsume)" :class="['font-bold text-sm text-center', site.metrics.todayConsume.value && site.metrics.todayConsume.value > 0 ? 'text-orange-500' : 'text-foreground']">
                {{ amountMetricDisplay(site, site.metrics.todayConsume) }}
              </span>
              <span :class="[amountMetricDisplay(site, site.metrics.todayConsume) ? 'text-[10px] font-medium mt-0.5' : 'font-bold text-sm', site.metrics.todayConsume.value && site.metrics.todayConsume.value > 0 ? (amountMetricDisplay(site, site.metrics.todayConsume) ? 'text-orange-500/70' : 'text-orange-500') : (amountMetricDisplay(site, site.metrics.todayConsume) ? 'text-muted-foreground' : 'text-foreground'), 'text-center']">
                {{ usdMetricDisplay(site.metrics.todayConsume) }}
              </span>
            </div>
            <div class="flex flex-col items-center justify-center p-3 rounded-xl bg-surface/50 border border-border/40">
              <span class="text-xs text-muted-foreground mb-1">{{ t('admin.upstream.fields.historyRecharge') }}</span>
              <span v-if="amountMetricDisplay(site, site.metrics.historyRecharge)" class="font-bold text-foreground text-sm text-center">
                {{ amountMetricDisplay(site, site.metrics.historyRecharge) }}
              </span>
              <span :class="[amountMetricDisplay(site, site.metrics.historyRecharge) ? 'text-[10px] font-medium text-muted-foreground mt-0.5' : 'font-bold text-foreground text-sm', 'text-center']">
                {{ usdMetricDisplay(site.metrics.historyRecharge) }}
              </span>
            </div>
          </div>

          <Button
            v-if="site.metrics.groups.length > 0"
            variant="secondary"
            class="w-full h-9 text-xs font-medium bg-surface hover:bg-surface-elevated border-border/50 border"
            @click="openGroupsModal(site)"
          >
            {{ t('admin.upstream.fields.viewAvailableGroups') }}
          </Button>

          <!-- Card Actions (Edit/Delete) -->
          <div class="flex items-center justify-between gap-3 pt-4 mt-2 border-t border-border/40">
            <div class="min-w-0 text-left text-[11px] leading-5 text-muted-foreground">
              <span class="block truncate">{{ t('admin.upstream.fields.lastUpdated') }}</span>
              <span class="block truncate font-medium text-foreground/80">{{ lastUpdatedDisplay(site) }}</span>
            </div>
            <div class="flex shrink-0 items-center justify-end gap-2">
              <Tooltip :text="syncingSiteIds.has(site.id) ? t('admin.upstream.action.syncing') : t('admin.upstream.action.sync')">
                <button
                  type="button"
                  class="inline-flex h-8 w-8 items-center justify-center rounded-lg border border-border/60 text-muted-foreground transition-colors hover:border-primary/60 hover:bg-primary/10 hover:text-primary"
                  :disabled="!site.enabled || syncingSiteIds.has(site.id)"
                  @click="refreshSingleSite(site.id)"
                >
                  <Loader2 v-if="syncingSiteIds.has(site.id)" class="h-4 w-4 animate-spin" />
                  <RefreshCw v-else class="h-4 w-4" />
                </button>
              </Tooltip>
              <Tooltip :text="t('admin.upstream.action.settings')">
                <button
                  type="button"
                  class="inline-flex h-8 w-8 items-center justify-center rounded-lg border border-border/60 text-muted-foreground transition-colors hover:border-primary/60 hover:bg-primary/10 hover:text-primary"
                  @click="openSiteSettings(site)"
                >
                  <Settings2 class="h-4 w-4" />
                </button>
              </Tooltip>
              <Tooltip :text="t('admin.upstream.action.edit')">
                <button
                  type="button"
                  class="inline-flex h-8 w-8 items-center justify-center rounded-lg border border-border/60 text-muted-foreground transition-colors hover:border-primary/60 hover:bg-primary/10 hover:text-primary"
                  @click="handleEditSite(site)"
                >
                  <Edit2 class="h-4 w-4" />
                </button>
              </Tooltip>
              <Tooltip :text="t('admin.upstream.delete.action')">
                <button
                  type="button"
                  class="inline-flex h-8 w-8 items-center justify-center rounded-lg border border-border/60 text-muted-foreground transition-colors hover:border-red-400/60 hover:bg-red-500/10 hover:text-red-400"
                  @click="requestDeleteSite(site.id)"
                >
                  <Trash2 class="h-4 w-4" />
                </button>
              </Tooltip>
            </div>
          </div>
        </div>

        <p v-if="siteNeedsVerification(site)" class="mt-4 text-xs text-muted-foreground">{{ t('admin.upstream.failure.savedWithoutVerification') }}</p>
        <div v-if="site.enabled && (siteSyncFailureDisplay(site) || costFailureDisplay(site) || retryReadErrors.has(site.id))" class="mt-4 flex items-start gap-2 rounded-xl border border-warning/20 bg-warning/10 px-3 py-2 text-xs text-warning [overflow-wrap:anywhere]" role="alert" aria-live="polite">
          <AlertCircle class="mt-0.5 h-3.5 w-3.5 shrink-0" />
          <span>
            <span class="font-medium">{{ siteSyncFailureDisplay(site) || retryReadErrors.has(site.id) ? t('admin.upstream.syncStream.error') : '今日成本不可读' }}：</span>
            {{ siteSyncFailureDisplay(site) || costFailureDisplay(site) }}
            <span v-if="site.settings.videoSite && siteSyncFailureDisplay(site) && costFailureDisplay(site)" class="block">{{ costFailureDisplay(site) }}</span>
            <span v-if="retryReadErrors.has(site.id)" class="block">{{ t('admin.upstream.syncRetry.readFailed') }} {{ retryReadErrors.get(site.id)?.detail }}</span>
            <span v-if="site.syncRetry?.phase === 'waiting' || site.syncRetry?.phase === 'running'" class="block">{{ t('admin.upstream.syncRetry.effect') }}</span>
            <span v-if="upstreamSiteAuthPaused(site)" class="block">{{ upstreamAuthPauseHelp }}</span>
          </span>
        </div>

      </div>
    </div>

    <!-- Table (List) View -->
    <div v-if="viewMode === 'list'" class="rounded-2xl border border-border/60 bg-card overflow-hidden shadow-sm">
      <div class="overflow-x-auto">
        <table class="w-full text-sm text-left">
          <thead class="bg-surface/50 text-muted-foreground border-b border-border/40">
            <tr>
              <th class="px-6 py-4 font-medium">{{ t('admin.upstream.fields.siteName') }}</th>
              <th class="px-6 py-4 font-medium">{{ t('admin.upstream.fields.platform') }}</th>
              <th class="px-6 py-4 font-medium">{{ t('admin.upstream.status.connected') }}</th>
              <th class="px-6 py-4 font-medium" :aria-sort="ariaSort('balance')">
                <button type="button" class="inline-flex items-center gap-1 font-medium outline-none transition-colors hover:text-foreground focus-visible:ring-2 focus-visible:ring-primary" @click="toggleSort('balance')">
                  {{ t('admin.upstream.fields.balance') }}
                  <ChevronUp v-if="sortField === 'balance' && sortDirection === 'asc'" class="h-3.5 w-3.5" />
                  <ChevronDown v-else-if="sortField === 'balance'" class="h-3.5 w-3.5" />
                  <ArrowUpDown v-else class="h-3.5 w-3.5 opacity-60" />
                </button>
              </th>
              <th class="px-6 py-4 font-medium" :aria-sort="ariaSort('todayConsume')">
                <button type="button" class="inline-flex items-center gap-1 font-medium outline-none transition-colors hover:text-foreground focus-visible:ring-2 focus-visible:ring-primary" @click="toggleSort('todayConsume')">
                  {{ t('admin.upstream.fields.todayConsume') }}
                  <ChevronUp v-if="sortField === 'todayConsume' && sortDirection === 'asc'" class="h-3.5 w-3.5" />
                  <ChevronDown v-else-if="sortField === 'todayConsume'" class="h-3.5 w-3.5" />
                  <ArrowUpDown v-else class="h-3.5 w-3.5 opacity-60" />
                </button>
              </th>
              <th class="px-6 py-4 font-medium" :aria-sort="ariaSort('historyRecharge')">
                <button type="button" class="inline-flex items-center gap-1 font-medium outline-none transition-colors hover:text-foreground focus-visible:ring-2 focus-visible:ring-primary" @click="toggleSort('historyRecharge')">
                  {{ t('admin.upstream.fields.historyRecharge') }}
                  <ChevronUp v-if="sortField === 'historyRecharge' && sortDirection === 'asc'" class="h-3.5 w-3.5" />
                  <ChevronDown v-else-if="sortField === 'historyRecharge'" class="h-3.5 w-3.5" />
                  <ArrowUpDown v-else class="h-3.5 w-3.5 opacity-60" />
                </button>
              </th>
              <th class="px-6 py-4 font-medium text-right">{{ t('admin.upstream.action.actions') }}</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-border/40">
            <tr v-for="site in sortedSites" :key="site.id" class="hover:bg-surface/30 transition-colors" :class="{ 'opacity-60 hover:opacity-80': !site.enabled }">
              <td class="px-6 py-4">
                <div class="flex items-center gap-3">
                  <div :class="['w-8 h-8 rounded-lg flex items-center justify-center font-bold text-sm shrink-0', site.logoBg]">
                    {{ site.logo }}
                  </div>
                  <a v-if="!upstreamWebsiteLink(site).disabledReason" :href="upstreamWebsiteLink(site).href" target="_blank" rel="noopener noreferrer" class="font-medium text-foreground hover:text-primary transition-colors truncate max-w-[150px] inline-block">
                    {{ site.name }}
                  </a>
                  <div v-else class="min-w-0"><span class="font-medium text-foreground">{{ site.name }}</span><p class="text-xs text-muted-foreground">{{ upstreamWebsiteLink(site).disabledReason }}</p></div>
                </div>
              </td>
              <td class="px-6 py-4">
                <span class="px-2 py-1 rounded-md bg-primary/10 text-primary border border-primary/20 text-xs font-semibold uppercase tracking-wider">
                  {{ t(`admin.upstream.modal.form.platforms.${site.platform}`) }}
                </span>
              </td>
              <td class="px-6 py-4">
                <span
                  v-if="site.enabled && site.pinned === true"
                  data-test="site-pinned-label"
                  class="mr-1.5 text-xs text-muted-foreground"
                  :title="t('admin.upstream.pin.badgeTitle')"
                >{{ t('admin.upstream.pin.badge') }}</span>
                <div
                  v-if="site.enabled && (siteSyncStates.get(site.id)?.phase === 'syncing' || siteSyncStates.get(site.id)?.phase === 'done')"
                  class="inline-flex items-center gap-1.5 text-xs font-medium"
                  :class="{
                    'text-primary': siteSyncStates.get(site.id)?.phase === 'syncing',
                    'text-signal': siteSyncStates.get(site.id)?.phase === 'done',
                  }"
                >
                  <Loader2 v-if="siteSyncStates.get(site.id)?.phase === 'syncing'" class="w-3.5 h-3.5 animate-spin" />
                  <CheckCircle2 v-else class="w-3.5 h-3.5" />
                  <template v-if="siteSyncStates.get(site.id)?.phase === 'syncing'">{{ t('admin.upstream.syncStream.syncing') }}</template>
                  <template v-else>{{ t('admin.upstream.syncStream.done') }}</template>
                </div>
                <div
                  v-else
                  class="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md text-xs font-medium border"
                  :class="site.enabled ? statusClasses[siteDisplayStatus(site)] : 'bg-muted text-muted-foreground border-border/60'"
                >
                  <Loader2 v-if="site.enabled && (siteDisplayStatus(site) === 'connecting' || siteDisplayStatus(site) === 'syncing')" class="w-3.5 h-3.5 animate-spin" />
                  <CheckCircle2 v-else-if="site.enabled && siteDisplayStatus(site) === 'connected'" class="w-3.5 h-3.5" />
                  <XCircle v-else class="w-3.5 h-3.5" />
                  {{ site.enabled ? siteStatusLabel(site) : t('admin.upstream.status.disabled') }}
                </div>
                <p v-if="siteNeedsVerification(site)" class="mt-2 max-w-xs text-xs leading-5 text-muted-foreground">{{ t('admin.upstream.failure.savedWithoutVerification') }}</p>
                <div v-if="site.enabled && (siteSyncFailureDisplay(site) || costFailureDisplay(site) || retryReadErrors.has(site.id))" class="mt-2 flex max-w-xs items-start gap-1.5 text-xs leading-5 text-destructive [overflow-wrap:anywhere]" role="alert" aria-live="polite">
                  <AlertCircle class="mt-0.5 h-3.5 w-3.5 shrink-0" />
                  <span>
                    <span class="font-medium">{{ siteSyncFailureDisplay(site) || retryReadErrors.has(site.id) ? t('admin.upstream.syncStream.error') : '今日成本不可读' }}：</span>
                    {{ siteSyncFailureDisplay(site) || costFailureDisplay(site) }}
                    <span v-if="site.settings.videoSite && siteSyncFailureDisplay(site) && costFailureDisplay(site)" class="block">{{ costFailureDisplay(site) }}</span>
                    <span v-if="retryReadErrors.has(site.id)" class="block">{{ t('admin.upstream.syncRetry.readFailed') }} {{ retryReadErrors.get(site.id)?.detail }}</span>
                    <span v-if="site.syncRetry?.phase === 'waiting' || site.syncRetry?.phase === 'running'" class="block">{{ t('admin.upstream.syncRetry.effect') }}</span>
            <span v-if="upstreamSiteAuthPaused(site)" class="block">{{ upstreamAuthPauseHelp }}</span>
                  </span>
                </div>
              </td>
              <td class="px-6 py-4">
                <div class="flex flex-col gap-0.5">
                  <span v-if="amountMetricDisplay(site, site.metrics.balance)" class="font-medium text-primary">
                    {{ amountMetricDisplay(site, site.metrics.balance) }}
                  </span>
                  <span :class="[amountMetricDisplay(site, site.metrics.balance) ? 'text-xs font-medium text-primary/70' : 'font-medium text-primary']">
                    {{ usdMetricDisplay(site.metrics.balance) }}
                  </span>
                  <span v-if="subscriptionExpireDisplay(site)" class="text-xs text-muted-foreground">
                    {{ subscriptionExpireDisplay(site) }}
                  </span>
                </div>
              </td>
              <td class="px-6 py-4">
                <div class="flex flex-col gap-0.5">
                  <span v-if="amountMetricDisplay(site, site.metrics.todayConsume)" :class="['font-medium', site.metrics.todayConsume.value && site.metrics.todayConsume.value > 0 ? 'text-orange-500' : 'text-muted-foreground']">
                    {{ amountMetricDisplay(site, site.metrics.todayConsume) }}
                  </span>
                  <span :class="[amountMetricDisplay(site, site.metrics.todayConsume) ? 'text-xs font-medium' : 'font-medium', site.metrics.todayConsume.value && site.metrics.todayConsume.value > 0 ? (amountMetricDisplay(site, site.metrics.todayConsume) ? 'text-orange-500/70' : 'text-orange-500') : 'text-muted-foreground']">
                    {{ usdMetricDisplay(site.metrics.todayConsume) }}
                  </span>
                </div>
              </td>
              <td class="px-6 py-4">
                <div class="flex flex-col gap-0.5">
                  <span v-if="amountMetricDisplay(site, site.metrics.historyRecharge)" class="font-medium text-muted-foreground">
                    {{ amountMetricDisplay(site, site.metrics.historyRecharge) }}
                  </span>
                  <span :class="[amountMetricDisplay(site, site.metrics.historyRecharge) ? 'text-xs font-medium text-muted-foreground' : 'text-muted-foreground']">
                    {{ usdMetricDisplay(site.metrics.historyRecharge) }}
                  </span>
                </div>
              </td>
              <td class="px-6 py-4 text-right">
                <div class="flex items-center justify-end gap-2">
                  <Button
                    v-if="site.metrics.groups.length > 0"
                    variant="ghost"
                    class="h-8 px-2 text-xs text-primary hover:text-primary hover:bg-primary/10"
                    @click="openGroupsModal(site)"
                  >
                    {{ t('admin.upstream.fields.availableGroups') }}
                  </Button>
                  <Tooltip :text="syncingSiteIds.has(site.id) ? t('admin.upstream.action.syncing') : t('admin.upstream.action.sync')">
                    <button
                      class="p-1.5 rounded-md text-muted-foreground hover:bg-primary/10 hover:text-primary transition-colors"
                      :disabled="!site.enabled || syncingSiteIds.has(site.id)"
                      @click="refreshSingleSite(site.id)"
                    >
                      <Loader2 v-if="syncingSiteIds.has(site.id)" class="w-4 h-4 animate-spin" />
                      <RefreshCw v-else class="w-4 h-4" />
                    </button>
                  </Tooltip>
                  <Tooltip :text="t('admin.upstream.siteSettings.title')">
                    <button
                      class="p-1.5 rounded-md text-muted-foreground hover:bg-primary/10 hover:text-primary transition-colors"
                      @click="openSiteSettings(site)"
                    >
                      <Settings2 class="w-4 h-4" />
                    </button>
                  </Tooltip>
                  <Tooltip :text="t('admin.upstream.action.edit')">
                    <button
                      class="p-1.5 rounded-md text-muted-foreground hover:bg-primary/10 hover:text-primary transition-colors"
                      @click="handleEditSite(site)"
                    >
                      <Edit2 class="w-4 h-4" />
                    </button>
                  </Tooltip>
                  <Tooltip :text="t('admin.upstream.delete.action')">
                    <button
                      class="p-1.5 rounded-md text-muted-foreground hover:bg-red-500/10 hover:text-red-400 transition-colors"
                      @click="requestDeleteSite(site.id)"
                    >
                      <Trash2 class="w-4 h-4" />
                    </button>
                  </Tooltip>
                </div>
              </td>
            </tr>
            <tr v-if="sortedSites.length === 0">
              <td colspan="7" class="px-6 py-12 text-center text-muted-foreground">
                {{ t('admin.upstream.empty.description') }}
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </div>

    <!-- Empty State -->
    <div v-if="sortedSites.length === 0" class="flex flex-col items-center justify-center py-12 text-center border border-dashed border-border/60 rounded-2xl bg-surface/30">
      <div class="w-12 h-12 rounded-full bg-muted/50 flex items-center justify-center mb-4">
        <Search class="w-6 h-6 text-muted-foreground" />
      </div>
      <p class="text-foreground font-medium">{{ t('admin.upstream.empty.title') }}</p>
      <p class="text-sm text-muted-foreground mt-1">{{ t('admin.upstream.empty.description') }}</p>
    </div>

    <div v-if="deleteNotice" role="status" class="fixed bottom-5 right-5 z-40 w-[calc(100%-2.5rem)] max-w-xl rounded-xl border border-border bg-card p-4 shadow-lg">
      <div class="flex items-start justify-between gap-3">
        <p class="text-sm leading-6 text-foreground">
          {{ t(deleteNotice.result.remoteIssues?.length ? 'admin.upstream.delete.partial' : 'admin.upstream.delete.success', { name: deleteNotice.name }) }}
        </p>
        <Button variant="ghost" size="sm" type="button" aria-label="关闭删除结果" @click="deleteNotice = null"><X class="h-4 w-4" /></Button>
      </div>
      <ul v-if="deleteNotice.result.remoteIssues?.length" class="mt-2 max-h-64 space-y-2 overflow-auto text-sm text-warning">
        <li v-for="(issue, index) in deleteNotice.result.remoteIssues" :key="index">
          <p>{{ removalResourceLabel(issue.resource) }} {{ issue.resourceId }} · {{ issue.result }}：{{ issue.reason }}</p>
          <p class="text-muted-foreground">{{ issue.next }}</p>
        </li>
      </ul>
    </div>

    <!-- Delete Confirm Modal -->
    <div v-if="deletingSite" class="fixed inset-0 z-50 flex items-center justify-center p-4">
      <div class="absolute inset-0 bg-background/80 backdrop-blur-sm" @click="cancelDeleteSite" />
      <div role="alertdialog" aria-modal="true" :aria-label="t('admin.upstream.delete.title')" class="relative w-full max-w-md overflow-hidden rounded-xl border border-border/70 border-t-2 border-t-destructive bg-card p-6 shadow-2xl">
        <div class="flex items-start gap-4">
          <div class="flex h-11 w-11 shrink-0 items-center justify-center rounded-xl border border-red-500/30 bg-red-500/10 text-red-400">
            <Trash2 class="h-5 w-5" />
          </div>
          <div class="min-w-0 flex-1">
            <h3 class="text-lg font-semibold text-foreground">{{ t('admin.upstream.delete.title') }}</h3>
            <p class="mt-2 text-sm leading-6 text-muted-foreground">
              {{ t('admin.upstream.delete.description', { name: deletingSite.name }) }}
            </p>
          </div>
        </div>

        <div v-if="deleteErrorKey" class="mt-5 flex items-start gap-2 rounded-xl border border-warning/30 bg-warning/10 px-3 py-2 text-sm text-warning">
          <AlertCircle class="mt-0.5 h-4 w-4 shrink-0" />
          <div class="min-w-0 space-y-1 break-words">
            <template v-if="deleteFailure?.step">
              <p>删除「{{ deletingSite.name }}」时，{{ deleteFailure.step }}失败：{{ deleteFailure.reason }}。{{ deleteFailure.result }}。</p>
              <p>{{ deleteFailure.next }}</p>
            </template>
            <template v-else>
              <p>{{ t(deleteErrorKey) }}</p>
              <p v-if="deleteErrorKey !== 'admin.upstream.errors.siteNotFound'">{{ t('admin.upstream.delete.retry') }}</p>
            </template>
            <p v-if="deleteRemoteResult">本次远端已删除主站账号 {{ deleteRemoteResult.deletedAccounts ?? 0 }} 个、上游 Key {{ deleteRemoteResult.deletedKeys ?? 0 }} 个。</p>
            <ul v-if="deleteRemoteResult?.remoteIssues?.length" class="max-h-48 space-y-2 overflow-auto">
              <li v-for="(issue, index) in deleteRemoteResult.remoteIssues" :key="index">
                <p>{{ removalResourceLabel(issue.resource) }} {{ issue.resourceId }} · {{ issue.result }}：{{ issue.reason }}</p>
                <p>{{ issue.next }}</p>
              </li>
            </ul>
          </div>
        </div>

        <div class="mt-6 flex flex-col-reverse gap-3 sm:flex-row sm:justify-end">
          <Button type="button" variant="secondary" :disabled="deletePending" @click="cancelDeleteSite">
            {{ t('admin.upstream.delete.cancel') }}
          </Button>
          <Button type="button" class="bg-red-500 text-white hover:bg-red-400" :disabled="deletePending" @click="confirmDeleteSite">
            {{ t(deletePending ? 'admin.upstream.delete.deleting' : 'admin.upstream.delete.confirm') }}
          </Button>
        </div>
      </div>
    </div>

    <!-- Groups Modal -->
    <Teleport defer to="body">
      <div v-if="isGroupsModalOpen" class="fixed inset-0 z-[100] flex items-center justify-center p-4 sm:p-0">
        <!-- Backdrop -->
        <div
          class="absolute inset-0 bg-background/80 backdrop-blur-sm"
          @click="closeGroupsModal"
        ></div>

        <!-- Modal Content -->
        <div role="dialog" aria-modal="true" :aria-label="t('admin.upstream.fields.availableGroups')" class="relative flex max-h-[calc(100dvh-2rem)] w-full max-w-3xl flex-col overflow-hidden rounded-xl border border-border/60 border-t-2 border-t-primary bg-card shadow-2xl animate-in fade-in zoom-in-95 duration-200">

          <div class="flex items-center justify-between px-6 py-5 border-b border-border/40">
            <h3 class="text-lg font-semibold text-foreground">
              {{ t('admin.upstream.fields.availableGroups') }}
              <span class="text-muted-foreground ml-2 text-sm font-medium">{{ selectedSiteForGroups?.name }}</span>
            </h3>
            <button type="button" @click="closeGroupsModal" class="rounded-md p-1 text-muted-foreground transition-colors hover:bg-surface-elevated hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary" :aria-label="t('admin.upstream.fields.closeGroupsModal')">
              <X class="w-5 h-5" />
            </button>
          </div>

          <div class="min-h-0 flex-1 space-y-6 overflow-y-auto p-6 overscroll-contain">
            <div v-if="isSub2APIMain" class="space-y-2 text-xs text-muted-foreground">
              <div class="space-y-2 rounded-lg bg-surface px-3 py-2 text-sm">
                <p>悬停分组看毛利。读取今日毛利会一次读取所有组，供这里的卡片共用，不修改主站。</p>
                <p class="text-xs">键盘聚焦后按 ↓ 可进入气泡滚动，按 Esc 收起。触屏请点分组旁的百分号。</p>
                <p v-if="today" role="status">今日数据截至 {{ today.time }}，包含各销售组所有来源。</p>
                <div v-else class="flex flex-wrap items-center gap-2">
                  <span role="status">{{ marginPending ? '正在读取全部销售组…' : '今日尚未读取' }}</span>
                  <Button variant="secondary" size="sm" :disabled="!!marginPending" @click="readMargin">读取今日毛利</Button>
                </div>
                <p v-if="marginError" role="alert" class="break-words text-warning">读取{{ selectedSiteForGroups?.name }}今日毛利失败，{{ marginError }}。仍可看预估，请重试读取。</p>
              </div>
              <Button variant="secondary" size="sm" data-testid="check-site-main-accounts" :disabled="inventoryBusy || navigationClickBusy || !currentAccount?.createdAt" @click="checkSiteMainAccounts">核对本站主站账号</Button>
              <p>仅核对这个上游站点关联的账号。{{ inventoryHelp }}</p>
              <p>对接状态按最近读取结果显示。主站刚有改动，请点击核对；本地定时核对结果在重新打开后显示。</p>
              <p>点击分组若打开分组健康，{{ healthNavigationHelp }}若打开分组倍率，只查看原对接状态，不会自动修改主站。</p>
              <p v-if="inventoryBusy" role="status">正在核对主站账号，请稍候。</p>
              <p v-if="inventorySite === selectedGroupSiteId && inventorySummary" role="status">{{ inventorySummary }}</p>
              <p v-if="inventorySite === selectedGroupSiteId && inventoryError" role="alert" class="text-warning break-words">{{ inventoryError }}</p>
              <p v-if="navigationError" role="alert" class="text-warning break-words">{{ navigationError }}</p>
            </div>
            <p class="text-sm text-muted-foreground">费用按新加坡当天统计，按使用时的上游分组计算；这里只显示费用，不会修改主站。数据暂缺时可关闭弹窗后同步这个站点。</p>
            <div class="space-y-1 text-sm text-muted-foreground">
              <p v-if="selectedSiteForGroups?.platform === 'newapi' && selectedSiteForGroups.metrics.todayNetConsume?.value != null && selectedSiteForGroups.metrics.todayConsume.value != null">站点净消费已扣除匹配退款，分组费用仍按原消费统计；只供查看，不会修改主站。</p>
              <p>{{ siteCostStatus }}</p>
              <p v-if="groupDialogSiteSyncFailure">站点同步失败：{{ groupDialogSiteSyncFailure }}</p>
              <p v-if="siteCostFailure">站点总费用：{{ siteCostFailure }}</p>
              <p v-if="sharedGroupCostTimeLabel">{{ sharedGroupCostTimeLabel }}</p>
              <p>逐 Key 费用和采集时间请在首页“今日成本明细”查看。</p>
            </div>
            <p v-if="isNewAPICatalog" class="text-sm text-muted-foreground">{{ t('admin.groupCatalog.detectedHelp') }}</p>
 <p v-if="groupSnapshotErrorDisplay" role="alert" class="text-sm text-warning">{{ groupSnapshotErrorDisplay }}</p>
 <p v-for="reason in sharedGroupCostReasons" :key="reason" class="text-sm text-muted-foreground">{{ reason }}</p>
 <p v-if="selectedUnattributedGroup" class="text-sm text-warning" :title="String(selectedUnattributedGroup.unattributedCost)">截至 {{ groupCostObservedTime(selectedUnattributedGroup.costObservedAt) }}，该次分组费用读取的站点合计为 {{ (selectedUnattributedGroup.siteReportedCost ?? 0).toFixed(2) }}，可对应当前分组 {{ (selectedUnattributedGroup.groupAttributedCost ?? 0).toFixed(2) }}，另有 {{ unmatchedCostDisplay(selectedUnattributedGroup.unattributedCost) }} 无法对应当前可用分组；请到上游查看当天消费记录。这里不会分配这部分费用或修改主站。</p>
            <p v-if="selectedSiteForGroups?.metrics.groups.length === 0" class="text-sm text-muted-foreground">这个站点目前没有可显示的分组。</p>
            <div v-for="section in groupedGroups" :key="section.key" class="space-y-3">
              <h4 class="flex items-center gap-2 text-sm font-semibold text-muted-foreground tracking-wider" :class="{ uppercase: !isNewAPICatalog }">
                <div class="w-1.5 h-1.5 rounded-full bg-primary"></div>
                {{ section.title }}
              </h4>
              <div class="grid grid-cols-1 gap-4 sm:grid-cols-2 md:grid-cols-3">
                <div v-for="group in section.groups" :key="group.id || group.name" class="relative flex min-w-0">
                <button
                  :style="GROUP_CARD_SIZE_STYLE"
                  class="group flex w-full flex-col items-center justify-center rounded-xl border text-center transition-colors"
                  :class="groupCardClasses(selectedGroupSiteId ?? '', group)"
                  :aria-describedby="marginTarget?.key === (group.id || group.name) ? 'group-margin' : undefined"
                  @mouseenter="showMargin($event, group)" @mouseleave="leaveMargin"
                  @focus="showMargin($event, group)" @blur="leaveMargin"
                  @keydown.down="focusMargin($event, group)"
                  @click="openGroupDestination(group)"
                  :disabled="navigationClickBusy || inventoryBusy"
                >
                  <span class="flex w-full flex-wrap items-center justify-center gap-1.5">
                    <span class="min-w-0 max-w-full whitespace-normal break-words text-center text-[22px] font-medium leading-tight text-foreground transition-colors group-hover:text-primary">{{ group.name }}</span>
                    <span
                      v-if="groupCardState(selectedGroupSiteId ?? '', group) !== 'unconnected'"
                      class="rounded-md border px-1.5 py-0.5 font-semibold leading-tight"
                      :class="[groupStatusClasses(groupCardState(selectedGroupSiteId ?? '', group)), ['missing', 'uncertain'].includes(groupCardState(selectedGroupSiteId ?? '', group)) ? 'max-w-full whitespace-normal break-words text-sm' : 'shrink-0 text-[17px]']"
                    >
                      {{ groupStatusLabel(groupCardState(selectedGroupSiteId ?? '', group)) }}
                    </span>
                  </span>
                  <span v-if="groupCardState(selectedGroupSiteId ?? '', group) === 'missing'" class="mt-1 text-xs leading-5 text-muted-foreground">旧对接尚未清理完成，原记录不会用于日常调度。请稍后重新核对。</span>
                  <span v-else-if="groupCardState(selectedGroupSiteId ?? '', group) === 'unconnected'" class="mt-1 text-xs leading-5 text-muted-foreground">点击到分组倍率配置对接，选择新建或使用已有资源。</span>
                  <span v-else-if="groupCardState(selectedGroupSiteId ?? '', group) === 'uncertain'" class="mt-1 text-xs leading-5 text-muted-foreground">请核对本站主站账号，或到分组倍率查看对接。未确认删除。</span>
                  <template v-if="isNewAPICatalog">
                    <span v-if="section.key === 'multiple'" class="mt-1 max-w-full break-words text-xs text-muted-foreground">{{ groupCatalogCategorySummary(readGroupCatalogMetadata(group)) }}</span>
                    <span v-for="notice in groupCatalogNoticeKeys(readGroupCatalogMetadata(group), isSub2APIMain)" :key="notice" class="mt-1 text-xs leading-5 text-muted-foreground">{{ t(notice) }}</span>
                  </template>
                  <span
                    v-if="group.multiplier !== null && selectedSiteForGroups && selectedSiteForGroups.rechargeRate > 0"
                    class="mt-3 rounded-md border px-3 py-2 text-center"
                    :class="groupMultiplierClasses(groupCardState(selectedGroupSiteId ?? '', group))"
                  >
                    <span class="block text-[22px] font-semibold leading-tight">{{ convertedMultiplierDisplay(selectedSiteForGroups, group) }}</span>
                  </span>
                  <template v-if="group.hasDedicatedMultiplier">
                    <Tooltip :text="t('admin.upstream.fields.dedicatedMultiplierTooltip')" wide>
                      <span class="mt-1 text-[18px] leading-tight text-muted-foreground">
                        {{ group.defaultMultiplierDisplay }} -&gt; {{ group.dedicatedMultiplierDisplay }}
                      </span>
                    </Tooltip>
                    <span class="mt-1 rounded border border-accent/20 bg-accent/10 px-1.5 py-0.5 text-[17px] font-semibold leading-tight text-accent">
                      {{ t('admin.upstream.fields.dedicatedMultiplierBadge') }}
                    </span>
                  </template>
                  <span class="mt-2 text-[16px] leading-tight text-muted-foreground" :title="groupCostReasonDisplay(group)">
                    {{ group.todayCost == null || !Number.isFinite(group.todayCost) ? '今日费用暂无法读取' : '今日费用 ' + group.todayCost.toFixed(2) }}
                    <span v-if="group.costMode === 'retained'" class="ml-1 text-[11px]">(沿用)</span>
                    <span v-if="hasUnattributedCost(group)" class="ml-1 text-[11px] text-warning">(未完全归属)</span>
                  </span>
                  <span v-if="!sharedGroupCostTimeLabel && groupCostTimeLabel(group)" class="mt-1 text-xs text-muted-foreground">{{ groupCostTimeLabel(group) }}</span>
                  <span v-if="groupCostReasonDisplay(group) && !sharedGroupCostReasons.includes(groupCostReasonDisplay(group))" class="mt-2 text-xs leading-relaxed text-muted-foreground">{{ groupCostReasonDisplay(group) }}</span>
                </button>
                <button
                  v-if="isSub2APIMain" type="button" :aria-label="'看毛利 · ' + group.name"
                  class="absolute -right-1 -top-2 hidden size-8 items-center justify-center rounded-full border border-border bg-card text-primary shadow-sm [@media(any-pointer:coarse)]:flex"
                  @click="showMargin($event, group)" @blur="leaveMargin"
                >
                  <Percent class="size-4" />
                </button>
                </div>
              </div>
            </div>
          </div>

          <div class="p-4 border-t border-border/40 flex items-center justify-end">
            <Button variant="ghost" @click="closeGroupsModal">{{ t('admin.upstream.fields.closeGroupsModal') }}</Button>
          </div>
        </div>
        <GroupMarginPopover
          v-if="marginTarget && marginPreview" :anchor="marginTarget.anchor" :preview="marginPreview"
          :time="today?.time" :has-issues="today?.hasIssues"
          @enter="keepMargin" @leave="leaveMargin" @close="closeMargin"
        />
      </div>
    </Teleport>

    <!-- Add Site Modal -->
    <Teleport defer to="body">
      <div v-if="isAddModalOpen" class="fixed inset-0 z-[100] flex items-center justify-center p-4 sm:p-0">
        <!-- Backdrop -->
        <div
          class="absolute inset-0 bg-background/80 backdrop-blur-sm"
          @click="closeSiteModal"
        ></div>

        <!-- Modal Content -->
        <div role="dialog" aria-modal="true" :aria-label="t(editingSiteId ? 'admin.upstream.modal.editTitle' : 'admin.upstream.modal.title')" class="relative max-h-[calc(100dvh-2rem)] w-full max-w-2xl overflow-y-auto overscroll-contain rounded-xl border border-border/60 border-t-2 border-t-primary bg-card shadow-2xl animate-in fade-in zoom-in-95 duration-200">

          <div class="flex items-center justify-between px-6 py-5 border-b border-border/40">
            <h3 class="text-lg font-semibold text-foreground">
              {{ t(editingSiteId ? 'admin.upstream.modal.editTitle' : 'admin.upstream.modal.title') }}
            </h3>
            <button type="button" @click="closeSiteModal" class="rounded-md p-1 text-muted-foreground transition-colors hover:bg-surface-elevated hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary" :aria-label="t('admin.upstream.modal.cancel')">
              <X class="w-5 h-5" />
            </button>
          </div>

          <form @submit.prevent="handleAddSite" class="p-6">
            <p v-if="editingSiteId" class="mb-4 text-sm text-muted-foreground">{{ t('admin.upstream.modal.identityEditHelp') }}</p>
            <p v-if="domainMigrationConfirmationError" role="alert" aria-live="polite" class="mb-4 text-sm text-destructive">{{ t('admin.upstream.modal.domainMigrationRequired') }}</p>
            <div v-if="addErrorKey" ref="failureAlert" class="mb-5 flex items-start gap-2 rounded-lg border border-destructive/20 bg-destructive/10 px-3 py-2 text-sm text-destructive" role="alert" aria-live="polite">
              <AlertCircle class="mt-0.5 h-4 w-4 shrink-0" />
              <div class="min-w-0 space-y-1 break-words">
                <template v-if="compactTokenFailure">
                  <p>{{ tokenFailureSummary }}</p>
                  <p>{{ t('admin.upstream.failure.createNotSaved') }}</p>
                  <details :key="failureDetailsVersion">
                    <summary class="cursor-pointer">{{ t('admin.upstream.failure.details') }}</summary>
                    <div class="mt-2 space-y-1">
                      <p>{{ t('admin.upstream.failure.detailsHelp') }}</p>
                      <p v-if="addFailure?.stage">{{ t('admin.upstream.failure.stage') }}{{ t(`admin.upstream.failure.stages.${addFailure.stage}`) }}</p>
                      <p v-if="addFailure?.upstreamMessage">{{ t('admin.upstream.failure.upstreamMessage') }}{{ addFailure.upstreamMessage }}</p>
                      <p v-if="addErrorKey === 'admin.upstream.errors.invalidResponse'">{{ t('admin.upstream.failure.invalidResponseHelp') }}</p>
                      <p v-if="showRefreshTokenNotUsed">{{ t('admin.upstream.failure.refreshTokenNotUsed') }}</p>
                      <p v-else-if="usesRefreshToken">{{ t('admin.upstream.failure.refreshTokenUnconfirmed') }}</p>
                      <div v-for="(attempt, index) in addFailure?.attempts ?? []" :key="index" class="space-y-1">
                        <p>{{ attempt.platform === 'newapi' ? 'NewAPI' : 'Sub2API' }}：{{ t(attempt.errorKey ?? 'admin.upstream.errors.unknown') }}</p>
                        <p v-if="attempt.stage">{{ t('admin.upstream.failure.stage') }}{{ t(`admin.upstream.failure.stages.${attempt.stage}`) }}</p>
                        <p v-if="attempt.httpStatus !== undefined">{{ t('admin.upstream.failure.httpStatus') }}{{ attempt.httpStatus || t('admin.upstream.failure.noResponse') }}</p>
                        <p v-if="attempt.upstreamMessage">{{ t('admin.upstream.failure.upstreamMessage') }}{{ attempt.upstreamMessage }}</p>
                      </div>
                    </div>
                  </details>
                  <div v-if="canForceSave" class="space-y-1 pt-1">
                    <Button type="button" variant="secondary" :disabled="isAdding" @click="handleForceSave">{{ t('admin.upstream.failure.forceSave') }}</Button>
                    <p>{{ t('admin.upstream.failure.forceSaveHelp') }}</p>
                    <p v-if="usesRefreshToken && ['verify', 'metrics'].includes(addFailure?.stage ?? '')">{{ t('admin.upstream.failure.rotatedTokenHelp') }}</p>
                  </div>
                </template>
                <template v-else>
                <p>{{ t(addFailure?.stage === 'save' ? 'admin.upstream.failure.saveProblem' : addErrorKey) }}</p>
                <p v-if="addErrorKey === 'admin.upstream.errors.invalidResponse'">{{ t('admin.upstream.failure.invalidResponseHelp') }}</p>
                <p v-if="addFailure?.stage">{{ t('admin.upstream.failure.stage') }}{{ t(`admin.upstream.failure.stages.${addFailure.stage}`) }}</p>
                <p v-if="addFailure?.httpStatus !== undefined && addFailure.stage !== 'save' && addFailure.stage !== 'check'">{{ t('admin.upstream.failure.httpStatus') }}{{ addFailure.httpStatus || t('admin.upstream.failure.noResponse') }}</p>
                <p v-if="addFailure?.upstreamMessage">{{ addFailure.stage === 'save' ? '实际结果：' : t(addFailure.stage === 'check' ? 'admin.upstream.failure.checkReason' : 'admin.upstream.failure.upstreamMessage') }}{{ addFailure.upstreamMessage }}</p>
                <p v-if="showEditFailureHelp">{{ t('admin.upstream.failure.editNotSaved') }}</p>
                <p v-if="showRefreshTokenWarning">{{ t('admin.upstream.failure.refreshTokenUsed') }}</p>
                <p v-if="showRefreshTokenNotUsed">{{ t('admin.upstream.failure.refreshTokenNotUsed') }}</p>
                <p v-if="addFailure?.fields?.length">{{ t('admin.upstream.failure.fields') }}{{ addFailure.fields.map(failureFieldLabel).join('、') }}</p>
                <div v-for="(attempt, index) in addFailure?.attempts ?? []" :key="index" class="space-y-1">
                  <p>{{ attempt.platform === 'newapi' ? 'NewAPI' : 'Sub2API' }}：{{ t(attempt.errorKey ?? 'admin.upstream.errors.unknown') }}</p>
                  <p v-if="attempt.errorKey === 'admin.upstream.errors.invalidResponse'">{{ t('admin.upstream.failure.invalidResponseHelp') }}</p>
                  <p v-if="attempt.stage">{{ t('admin.upstream.failure.stage') }}{{ t(`admin.upstream.failure.stages.${attempt.stage}`) }}</p>
                  <p v-if="attempt.httpStatus !== undefined">{{ t('admin.upstream.failure.httpStatus') }}{{ attempt.httpStatus || t('admin.upstream.failure.noResponse') }}</p>
                  <p v-if="attempt.upstreamMessage">{{ t('admin.upstream.failure.upstreamMessage') }}{{ attempt.upstreamMessage }}</p>
                </div>
                </template>
              </div>
            </div>

            <div v-if="editingSite" class="mb-5 flex items-center justify-between gap-4 rounded-xl border border-border/50 bg-surface px-4 py-3">
              <div class="min-w-0">
                <p class="text-sm font-medium text-foreground">{{ t('admin.upstream.lifecycle.label') }}</p>
                <p class="mt-0.5 text-xs text-muted-foreground">
                  {{ siteNeedsVerification(editingSite) ? t('admin.upstream.failure.verifyBeforeEnabling') : editingSite.enabled ? t('admin.upstream.lifecycle.enabledHelp') : t('admin.upstream.lifecycle.disabledHelp') }}
                </p>
                <p v-if="enabledErrorKeys.get(editingSite.id)" class="mt-1 text-xs text-destructive" role="alert" aria-live="polite">
                  {{ t(enabledErrorKeys.get(editingSite.id) ?? 'admin.upstream.errors.unknown') }}
                </p>
              </div>
              <button
                type="button"
                role="switch"
                :aria-checked="editingSite.enabled"
                :aria-label="t('admin.upstream.lifecycle.label')"
                :disabled="enabledUpdatingIds.has(editingSite.id) || siteNeedsVerification(editingSite)"
                class="relative inline-flex h-6 w-11 shrink-0 rounded-full border-2 border-transparent transition-colors duration-200 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary/50 disabled:cursor-wait disabled:opacity-50"
                :class="editingSite.enabled ? 'bg-primary' : 'bg-muted'"
                @click="toggleSiteEnabled(editingSite)"
              >
                <span
                  class="pointer-events-none inline-block h-5 w-5 transform rounded-full bg-white shadow-sm transition duration-200"
                  :class="editingSite.enabled ? 'translate-x-5' : 'translate-x-0'"
                />
              </button>
            </div>

            <div v-if="editingSite || !editingSiteId" class="mb-5 flex items-center justify-between gap-4 rounded-xl border border-border/50 bg-surface px-4 py-3">
              <div class="min-w-0">
                <p class="text-sm font-medium text-foreground">{{ t('admin.upstream.pin.label') }}</p>
                <p class="mt-0.5 text-xs text-muted-foreground">{{ pinHelpText }}</p>
                <p v-if="editingSite && pinnedErrorKeys.get(editingSite.id)" class="mt-1 text-xs text-destructive" role="alert" aria-live="polite">
                  {{ pinFailureText(pinnedErrorKeys.get(editingSite.id) ?? 'admin.upstream.errors.unknown') }}
                </p>
              </div>
              <button
                type="button"
                role="switch"
                :aria-checked="pinSwitchOn"
                :aria-label="t('admin.upstream.pin.label')"
                :disabled="editingSite ? pinnedUpdatingIds.has(editingSite.id) : isAdding"
                class="relative inline-flex h-6 w-11 shrink-0 rounded-full border-2 border-transparent transition-colors duration-200 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary/50 disabled:cursor-wait disabled:opacity-50"
                :class="pinSwitchOn ? 'bg-primary' : 'bg-muted'"
                @click="togglePin"
              >
                <span
                  class="pointer-events-none inline-block h-5 w-5 transform rounded-full bg-white shadow-sm transition duration-200"
                  :class="pinSwitchOn ? 'translate-x-5' : 'translate-x-0'"
                />
              </button>
            </div>

            <div class="grid grid-cols-1 sm:grid-cols-2 gap-5">
              <!-- Site Name -->
              <div class="space-y-2">
                <label for="upstream-site-name" class="h-8 text-sm font-medium text-foreground flex items-center gap-1">
                  <span class="text-red-500">*</span>
                  {{ t('admin.upstream.modal.form.siteName') }}
                </label>
                <Input
                  id="upstream-site-name"
                  v-model="newSiteForm.name"
                  name="siteName"
                  :placeholder="t('admin.upstream.modal.form.siteNamePlaceholder')"
                  :disabled="isAdding"
                  required
                  class="bg-surface border-border/50 focus:border-primary h-10"
                />
              </div>

              <!-- Platform Select -->
              <div class="space-y-2">
                <div class="flex h-8 items-center justify-between gap-2">
                  <label for="upstream-site-platform" class="flex items-center gap-1 text-sm font-medium text-foreground">
                    <span class="text-red-500">*</span>
                    {{ t('admin.upstream.modal.form.platform') }}
                  </label>
                  <button
                    v-if="newSiteForm.platform === 'newapi'" type="button" role="switch"
                    :aria-label="t('admin.upstream.modal.form.videoSite')" :aria-checked="!!newSiteForm.videoSite"
                    aria-describedby="video-site-help" :disabled="isAdding"
                    class="inline-flex h-8 shrink-0 items-center gap-2 rounded-md text-xs font-medium transition-colors hover:text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary disabled:opacity-50"
                    :class="newSiteForm.videoSite ? 'text-primary' : 'text-muted-foreground'"
                    @click="newSiteForm.videoSite = !newSiteForm.videoSite"
                  >
                    {{ t('admin.upstream.modal.form.videoSite') }}
                    <span class="flex h-4 w-7 items-center rounded-full p-0.5 transition-colors" :class="newSiteForm.videoSite ? 'bg-primary' : 'bg-muted-foreground/45'">
                      <span class="size-3 rounded-full bg-white shadow-sm transition-transform duration-200 motion-reduce:transition-none" :class="{ 'translate-x-3': newSiteForm.videoSite }" />
                    </span>
                  </button>
                </div>
                <div class="relative">
                  <select
                    id="upstream-site-platform"
                    v-model="newSiteForm.platform"
                    name="platform"
                    :disabled="isAdding"
                    class="h-10 w-full appearance-none rounded-lg border border-border/50 bg-surface px-3 text-sm text-foreground outline-none transition-[color,background-color,border-color,box-shadow] focus-visible:border-primary focus-visible:ring-2 focus-visible:ring-primary/30"
                  >
                    <option value="auto">{{ t('admin.upstream.modal.form.platforms.auto') }}</option>
                    <option value="sub2api">{{ t('admin.upstream.modal.form.platforms.sub2api') }}</option>
                    <option value="newapi">{{ t('admin.upstream.modal.form.platforms.newapi') }}</option>
                  </select>
                  <!-- Custom arrow since we removed appearance -->
                  <div class="absolute right-3 top-1/2 -translate-y-1/2 pointer-events-none text-muted-foreground">
                    <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="m6 9 6 6 6-6"/></svg>
                  </div>
                </div>
              </div>

              <p v-if="newSiteForm.platform !== 'sub2api'" id="video-site-help" class="-mt-3 text-xs leading-5 text-muted-foreground sm:col-span-2">
                {{ t(newSiteForm.platform === 'newapi' ? 'admin.upstream.modal.form.videoHelp' : 'admin.upstream.modal.form.detectVideoHelp') }}
              </p>

              <!-- Site URL -->
              <div class="space-y-2 sm:col-span-2">
                <label for="upstream-site-url" class="text-sm font-medium text-foreground flex items-center gap-1">
                  <span class="text-red-500">*</span>
                  {{ t('admin.upstream.modal.form.siteUrl') }}
                </label>
                <Input
                  id="upstream-site-url"
                  v-model="newSiteForm.siteUrl"
                  name="siteUrl"
                  type="url"
                  :placeholder="t('admin.upstream.modal.form.siteUrlPlaceholder')"
                  :disabled="isAdding"
                  required
                  class="bg-surface border-border/50 focus:border-primary h-10"
                />
                <p class="text-xs leading-5 text-muted-foreground">{{ t('admin.upstream.modal.form.siteUrlHelp') }}</p>
                <a v-if="!siteLink.disabledReason" :href="siteLink.href" target="_blank" rel="noopener noreferrer" class="text-sm text-primary hover:underline">{{ t('admin.upstream.modal.form.openSite') }}</a>
                <span v-else class="text-sm text-muted-foreground" aria-disabled="true">{{ t('admin.upstream.modal.form.openSite') }}</span>
                <p class="text-xs leading-5 text-muted-foreground">{{ t(siteLink.disabledReason ? 'admin.upstream.modal.form.openSiteDisabled' : 'admin.upstream.modal.form.openSiteHelp') }}</p>
              </div>

              <div v-if="domainMigrationRequired" class="space-y-3 rounded-xl border border-border/50 bg-surface p-4 text-sm sm:col-span-2">
                <p class="break-all text-foreground">{{ editingBaseURL }} → {{ migrationTargetURL }}</p>
                <p class="text-muted-foreground">{{ t('admin.upstream.modal.domainMigrationHelp') }}</p>
                <label class="flex items-start gap-3">
                  <input id="upstream-domain-migration-confirm" v-model="domainMigrationConfirmed" type="checkbox" :disabled="isAdding" class="mt-1" />
                  <span>{{ t('admin.upstream.modal.domainMigrationConfirm') }}</span>
                </label>
                <p class="text-muted-foreground">{{ t('admin.upstream.modal.domainMigrationMainSiteHelp') }}</p>
              </div>

              <div class="space-y-2 sm:col-span-2">
                <label for="upstream-site-api-url" class="text-sm font-medium text-foreground">{{ t('admin.upstream.modal.form.apiUrl') }}</label>
                <Input id="upstream-site-api-url" v-model="newSiteForm.apiUrl" name="apiUrl" type="text" inputmode="url" :placeholder="t('admin.upstream.modal.form.apiUrlPlaceholder')" :disabled="isAdding" class="bg-surface border-border/50 focus:border-primary h-10" />
                <p class="text-xs leading-5 text-muted-foreground">{{ t('admin.upstream.modal.form.apiUrlHelp') }}</p>
              </div>

              <!-- Auth Mode -->
              <div class="space-y-2 sm:col-span-2">
                <span class="text-sm font-medium text-foreground flex items-center gap-1">
                  <span class="text-red-500">*</span>
                  {{ t('admin.upstream.modal.form.authMode') }}
                </span>
                <div class="grid grid-cols-1 sm:grid-cols-2 gap-3" role="radiogroup" :aria-label="t('admin.upstream.modal.form.authMode')">
                  <label class="flex cursor-pointer items-start gap-3 rounded-xl border border-border/50 bg-surface p-3 text-sm transition-colors hover:border-primary/50">
                    <input v-model="newSiteForm.authMode" type="radio" :value="newSiteForm.platform === 'newapi' ? 'user_key' : 'token'" :disabled="isAdding" class="mt-1" />
                    <span class="space-y-1">
                      <span class="block font-medium text-foreground">{{ t(`admin.upstream.modal.form.authModes.${newSiteForm.platform === 'newapi' ? 'userKey' : 'token'}`) }}</span>
                      <span class="block text-xs leading-5 text-muted-foreground">{{ t(`admin.upstream.modal.form.authModes.${newSiteForm.platform === 'newapi' ? 'userKeyHelp' : 'tokenHelp'}`) }}</span>
                    </span>
                  </label>
                  <label class="flex cursor-pointer items-start gap-3 rounded-xl border border-border/50 bg-surface p-3 text-sm transition-colors hover:border-primary/50">
                    <input v-model="newSiteForm.authMode" type="radio" value="password" :disabled="isAdding" class="mt-1" />
                    <span class="space-y-1">
                      <span class="block font-medium text-foreground">{{ t('admin.upstream.modal.form.authModes.password') }}</span>
                      <span class="block text-xs leading-5 text-muted-foreground">{{ t('admin.upstream.modal.form.authModes.passwordHelp') }}</span>
                    </span>
                  </label>
                </div>
              </div>

              <p v-if="editingSiteId && !credentialsRequired && newSiteForm.authMode !== 'password'" class="text-xs leading-5 text-muted-foreground sm:col-span-2">
                {{ t('admin.upstream.modal.form.credentialEditHelp') }}
              </p>

              <!-- Account -->
              <div v-if="newSiteForm.authMode === 'password'" class="space-y-2">
                <label for="upstream-site-account" class="text-sm font-medium text-foreground flex items-center gap-1">
                  <span class="text-red-500">*</span>
                  {{ t('admin.upstream.modal.form.account') }}
                </label>
                <Input
                  id="upstream-site-account"
                  v-model="newSiteForm.account"
                  name="account"
                  :placeholder="t('admin.upstream.modal.form.accountPlaceholder')"
                  :disabled="isAdding"
                  required
                  class="bg-surface border-border/50 focus:border-primary h-10"
                />
              </div>

              <!-- Password -->
              <div v-if="newSiteForm.authMode === 'password'" class="space-y-2">
                <label for="upstream-site-password" class="text-sm font-medium text-foreground flex items-center gap-1">
                  <span v-if="credentialsRequired" class="text-red-500">*</span>
                  {{ t('admin.upstream.modal.form.password') }}
                </label>
                <Input
                  id="upstream-site-password"
                  v-model="newSiteForm.password"
                  name="password"
                  type="password"
                  :placeholder="t(editingSiteId && !credentialsRequired ? 'admin.upstream.modal.form.passwordEditPlaceholder' : 'admin.upstream.modal.form.passwordPlaceholder')"
                  :disabled="isAdding"
                  :required="credentialsRequired"
                  class="bg-surface border-border/50 focus:border-primary h-10"
                />
                <p v-if="editingSiteId && !credentialsRequired" class="text-xs leading-5 text-muted-foreground">
                  {{ t('admin.upstream.modal.form.passwordEditHelp') }}
                </p>
              </div>

              <template v-else-if="newSiteForm.authMode === 'token'">
                <div class="space-y-2 sm:col-span-2">
                  <label for="upstream-site-refresh-token" class="text-sm font-medium text-foreground flex items-center gap-1">
                    {{ t('admin.upstream.modal.form.refreshToken') }}
                  </label>
                  <Input
                    id="upstream-site-refresh-token"
                    v-model="newSiteForm.refreshToken"
                    name="refreshToken"
                    :placeholder="t('admin.upstream.modal.form.refreshTokenPlaceholder')"
                    :disabled="isAdding"
                    :required="credentialsRequired && !newSiteForm.accessToken.trim()"
                    class="bg-surface border-border/50 focus:border-primary h-10"
                  />
                </div>
                <div class="space-y-2">
                  <label for="upstream-site-access-token" class="text-sm font-medium text-foreground flex items-center gap-1">
                    {{ t('admin.upstream.modal.form.accessToken') }}
                  </label>
                  <Input
                    v-model="newSiteForm.accessToken"
                    :placeholder="t('admin.upstream.modal.form.accessTokenPlaceholder')"
                    id="upstream-site-access-token"
                    name="accessToken"
                    :disabled="isAdding"
                    :required="credentialsRequired && !newSiteForm.refreshToken.trim()"
                    class="bg-surface border-border/50 focus:border-primary h-10"
                  />
                </div>
                <div class="space-y-2">
                  <label for="upstream-site-token-type" class="text-sm font-medium text-foreground flex items-center gap-1">
                    {{ t('admin.upstream.modal.form.tokenType') }}
                  </label>
                  <Input
                    id="upstream-site-token-type"
                    v-model="newSiteForm.tokenType"
                    name="tokenType"
                    :placeholder="t('admin.upstream.modal.form.tokenTypePlaceholder')"
                    :disabled="isAdding"
                    class="bg-surface border-border/50 focus:border-primary h-10"
                  />
                  <p class="text-xs leading-5 text-muted-foreground">
                    {{ t('admin.upstream.modal.form.tokenHelp') }}
                  </p>
                </div>
              </template>

              <template v-else>
                <div class="space-y-2">
                  <label for="upstream-site-user-id" class="text-sm font-medium text-foreground flex items-center gap-1">
                    {{ t('admin.upstream.modal.form.userId') }}
                  </label>
                  <Input
                    id="upstream-site-user-id"
                    v-model="newSiteForm.userId"
                    name="userId"
                    :placeholder="t('admin.upstream.modal.form.userIdPlaceholder')"
                    :disabled="isAdding"
                    inputmode="numeric"
                    autocomplete="off"
                    class="bg-surface border-border/50 focus:border-primary h-10"
                  />
                  <p class="text-xs leading-5 text-muted-foreground">
                    {{ t('admin.upstream.modal.form.userIdHelp') }}
                  </p>
                </div>
                <div class="space-y-2">
                  <label for="upstream-site-user-key" class="text-sm font-medium text-foreground flex items-center gap-1">
                    <span v-if="credentialsRequired" class="text-red-500">*</span>
                    {{ t('admin.upstream.modal.form.userKey') }}
                  </label>
                  <Input
                    id="upstream-site-user-key"
                    v-model="newSiteForm.accessToken"
                    name="userKey"
                    type="password"
                    :placeholder="t('admin.upstream.modal.form.userKeyPlaceholder')"
                    :disabled="isAdding"
                    autocomplete="off"
                    :required="credentialsRequired"
                    class="bg-surface border-border/50 focus:border-primary h-10"
                  />
                  <p class="text-xs leading-5 text-muted-foreground">
                    {{ t('admin.upstream.modal.form.userKeyHelp') }}
                  </p>
                </div>
              </template>

              <!-- Recharge Rate -->
              <div class="space-y-2">
                <label for="upstream-site-recharge-rate" class="text-sm font-medium text-foreground flex items-center gap-1">
                  <span class="text-red-500">*</span>
                  {{ t('admin.upstream.modal.form.rechargeRate') }}
                </label>
                <input
                  id="upstream-site-recharge-rate"
                  v-model.number="newSiteForm.rechargeRate"
                  name="rechargeRate"
                  type="number"
                  min="0.000001"
                  step="0.000001"
                  :placeholder="t('admin.upstream.modal.form.rechargeRatePlaceholder')"
                  :disabled="isAdding"
                  required
                  class="h-10 w-full rounded-lg border border-border/50 bg-surface px-3 text-sm text-foreground outline-none transition-[color,background-color,border-color,box-shadow] placeholder:text-muted-foreground focus-visible:border-primary focus-visible:ring-2 focus-visible:ring-primary/30 disabled:cursor-not-allowed disabled:opacity-50"
                />
                <p class="text-xs text-muted-foreground">
                  {{ t('admin.upstream.modal.form.rechargeRateHelp') }}
                </p>
              </div>

              <!-- Remark -->
              <div class="space-y-2">
                <label for="upstream-site-remark" class="ml-2.5 text-sm font-medium text-foreground">
                  {{ t('admin.upstream.modal.form.remark') }}
                </label>
                <Input
                  id="upstream-site-remark"
                  v-model="newSiteForm.remark"
                  name="remark"
                  :placeholder="t('admin.upstream.modal.form.remarkPlaceholder')"
                  :disabled="isAdding"
                  class="bg-surface border-border/50 focus:border-primary h-10"
                />
              </div>
            </div>

            <!-- Actions -->
            <div class="flex items-center justify-end gap-3 pt-4 border-t border-border/40 mt-6">
              <Button type="button" variant="ghost" :disabled="isAdding" @click="closeSiteModal" class="hover:bg-surface-line">
                {{ t('admin.upstream.modal.cancel') }}
              </Button>
              <Button type="submit" :disabled="isAdding || (domainMigrationRequired && !domainMigrationConfirmed)" class="bg-primary text-primary-foreground hover:bg-primary/90">
                <Loader2 v-if="isAdding" class="h-4 w-4 animate-spin" />
              {{ isAdding ? t(isForceSaving ? 'admin.upstream.modal.saving' : 'admin.upstream.modal.submitting') : t(editingSiteId ? 'admin.upstream.modal.updateSubmit' : 'admin.upstream.modal.submit') }}
            </Button>
            </div>
          </form>
        </div>
      </div>
    </Teleport>

    <SiteSettingsModal
      :open="isSiteSettingsOpen"
      :site="selectedSiteForSettings"
      @close="closeSiteSettings"
      :save-settings="saveSiteSettings"
      :save-price-adapter="savePriceAdapter"
    />
  </div>
</template>
