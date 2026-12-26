<script setup lang="ts">
import { computed, inject, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { Plus, Save, Loader2, CheckCircle2, ListChecks, MessageSquare, Send, Trash2, Timer, AlertTriangle, TrendingUp, Info, Mail, RefreshCw, RotateCcw, ServerCog, Power, X } from 'lucide-vue-next'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import EmailTemplatesPanel from '../components/settings/EmailTemplatesPanel.vue'
import DailyReportPanel from '../components/settings/DailyReportPanel.vue'
import NewAPIGroupRegistrationSettings from '../components/settings/NewAPIGroupRegistrationSettings.vue'
import MainAccountSyncSettings from '../components/settings/MainAccountSyncSettings.vue'
import MainAccountCheckSettings from '../components/settings/MainAccountCheckSettings.vue'
import { saveStrategyWithDailyReport } from '../api/reports'
import type { DailyReportBot, DailyReportScope } from '../types/reports'
import NotificationTemplateEditor from '../components/settings/NotificationTemplateEditor.vue'
import TestQuestionsPanel from '../components/settings/TestQuestionsPanel.vue'
import RateReportSettings from '../components/settings/RateReportSettings.vue'
import SignupRiskNotificationSettings from '../components/settings/SignupRiskNotificationSettings.vue'
import { useAdminAccounts } from '../composables/useAdminAccounts'
import { NotificationControllerKey } from '../composables/useNotifications'
import { useSystemVersion } from '../composables/useSystemVersion'
import {
  getCredentialsStatus,
  getSystemAutoUpgrade,
  getSystemRestartStatus,
  getSystemRollbackStatus,
  getSystemUpgradeStatus,
  getSystemVersion,
  isRollbackRouteNotFound,
  isTransientSystemApiError,
  setSystemAutoUpgrade,
  startSystemRestart,
  startSystemRollback,
  startSystemUpgrade,
} from '../api/system'
import type {
  CredentialsStatusResponse,
  SystemAutoUpgradeResponse,
  SystemRestartStatusResponse,
  SystemRollbackStatusResponse,
  SystemUpgradeStatusResponse,
} from '../api/system'
import { formatDateTime } from '../utils/dashboard'
import {
  getNotificationChannelSettings,
  getSmtpSettings,
  getStrategySettings,
  saveNotificationChannelSettings,
  saveSmtpSettings,
  saveStrategySettings,
  testNotificationChannel,
  testSmtpEmail,
} from '../api/settings'
import type { NotificationChannel, NotificationChannelSettings, NotificationTemplateFormat, SmtpSettings, SmtpTlsMode, StrategySettings, TestNotificationChannelPayload } from '../types/settings'

import { t } from '@/locales'
// Tab Settings
const activeTab = ref<'strategy' | 'registration' | 'questions' | 'channels' | 'email' | 'system'>('strategy')
const notifications = inject(NotificationControllerKey, null)
const { currentAccount: notificationAccount, isSwitching: notificationSwitching } = useAdminAccounts()
const notificationInterval = ref(String((notifications?.intervalSeconds.value ?? 300) / 60))
const notificationIntervalValid = computed(() => /^\d+$/.test(notificationInterval.value) && Number(notificationInterval.value) >= 1 && Number(notificationInterval.value) <= 60)
if (notifications) {
  watch(notifications.intervalSeconds, seconds => { notificationInterval.value = String(seconds / 60) })
  watch(notifications.workspaceId, () => {
    notificationInterval.value = String(notifications.intervalSeconds.value / 60)
    void notifications.loadPreferences()
  })
}
const saveNotificationInterval = async () => {
  if (!notifications) return
  const success = await notifications.savePreferences(Number(notificationInterval.value))
  if (!success) notificationInterval.value = String(notifications.intervalSeconds.value / 60)
}

// Save loading states
const isSavingStrategy = ref(false)
const showSuccessStrategy = ref(false)
const isLoadingStrategy = ref(false)
const errorStrategy = ref('')
const savedReportStrategy = ref<StrategySettings | null>(null)
const savedReportBots = ref<DailyReportBot[]>([])
const dailyReportPanel = ref<InstanceType<typeof DailyReportPanel> | null>(null)
const reportScope = computed<DailyReportScope | null>(() => notificationAccount.value ? { workspaceAdminAccountId: notificationAccount.value.id, workspaceCreatedAt: notificationAccount.value.createdAt } : null)
const supportsRegistration = computed(() => notificationAccount.value?.platform === 'sub2api')
watch(supportsRegistration, supported => {
  if (!supported && activeTab.value === 'registration') activeTab.value = 'strategy'
})

let strategyGeneration = 0
let strategyReadSequence = 0
let channelsReadSequence = 0
let settingsDisposed = false
let strategyReadController: AbortController | null = null
let strategySaveController: AbortController | null = null
let strategySuccessTimer: ReturnType<typeof setTimeout> | null = null
const currentStrategyGeneration = (generation: number) => !settingsDisposed && generation === strategyGeneration

const isSavingChannels = ref(false)
const showSuccessChannels = ref(false)
const isLoadingChannels = ref(false)
const errorChannels = ref('')
const channelsLoaded = ref(false)
const balanceRecipientsInvalid = ref(false)
const multiplierRecipientsInvalid = ref(false)

// === Tab 1: Strategy ===
const enableRefreshInterval = ref(false)
const refreshInterval = ref('60')
const minimumRefreshInterval = 60

const enableBalanceWarning = ref(false)
const defaultBalanceThreshold = ref('10.00')
const balanceSelectedBots = ref<string[]>([])
const defaultBalanceTemplate = computed(() => t('admin.settings.sections.templates.balanceDefaultTemplate', {
  siteName: '{siteName}',
  balance: '{balance}',
  threshold: '{threshold}',
}))
const defaultMultiplierTemplate = computed(() => t('admin.settings.sections.templates.multiplierDefaultTemplate', {
  siteName: '{siteName}',
  groupName: '{groupName}',
  oldRate: '{oldRate}',
  newRate: '{newRate}',
  changeDirection: '{changeDirection}',
}))
const normalizeBuiltInTemplate = (template?: string) => (template?.trim() ?? '').replace(/>\s+</g, '><')
const legacyMultiplierTemplates = new Set([
  '【倍率变更】{siteName} 的 {groupName} 分组倍率已{changeDirection}：{oldRate}x -> {newRate}x。',
  '[Multiplier change] {siteName} / {groupName} {changeDirection}: {oldRate}x -> {newRate}x.',
  '<div style="border-left:4px solid #3b82f6;background:rgba(59,130,246,0.12);padding:16px;border-radius:6px"><div style="font-size:18px;font-weight:700;color:#3b82f6">🟠 倍率变更预警</div><p style="margin:10px 0 0">上游站点 <strong style="color:#3b82f6">{siteName}</strong> 的分组 <strong style="color:#8b5cf6">{groupName}</strong> 倍率已<strong style="color:#f59e0b">{changeDirection}</strong>。</p><p style="margin:10px 0 0">▫️ 原倍率: <strong>{oldRate}x</strong><br>🔸 新倍率: <strong style="color:#f59e0b">{newRate}x</strong></p><p style="margin:10px 0 0">🔎 请确认成本变化，并检查下游定价策略。</p></div>',
  '<div style="border-left:4px solid #3b82f6;background:rgba(59,130,246,0.12);padding:16px;border-radius:6px"><div style="font-size:18px;font-weight:700;color:#3b82f6">🟠 Multiplier change warning</div><p style="margin:10px 0 0">The <strong style="color:#8b5cf6">{groupName}</strong> multiplier on <strong style="color:#3b82f6">{siteName}</strong> has <strong style="color:#f59e0b">{changeDirection}</strong>.</p><p style="margin:10px 0 0">▫️ Previous rate: <strong>{oldRate}x</strong><br>🔸 New rate: <strong style="color:#f59e0b">{newRate}x</strong></p><p style="margin:10px 0 0">🔎 Review the cost change and confirm whether downstream pricing needs adjustment.</p></div>',
].map(normalizeBuiltInTemplate))
const shouldUseDefaultTemplate = (template: string | undefined, legacyTemplates: ReadonlySet<string>) => {
  const normalized = normalizeBuiltInTemplate(template)
  return normalized === '' || legacyTemplates.has(normalized)
}
const balanceTemplate = ref(defaultBalanceTemplate.value)
const balanceTemplateFormat = ref<NotificationTemplateFormat>('markdown')

const enableMultiplierAlert = ref(false)
const multiplierSelectedBots = ref<string[]>([])
const multiplierTemplate = ref(defaultMultiplierTemplate.value)
const multiplierTemplateFormat = ref<NotificationTemplateFormat>('markdown')

const normalizeTemplateFormat = (format?: string): NotificationTemplateFormat => (
  format === 'markdown' || format === 'html' ? format : 'text'
)

const balanceTemplateVariables = computed(() => [
  { token: '{siteName}', label: t('admin.settings.varSiteName') },
  { token: '{balance}', label: t('admin.settings.varBalance') },
  { token: '{threshold}', label: t('admin.settings.varThreshold') },
])
const balancePreviewValues = computed(() => ({
  '{siteName}': t('admin.settings.templateEditor.samples.siteName'),
  '{balance}': t('admin.settings.templateEditor.samples.balance'),
  '{threshold}': t('admin.settings.templateEditor.samples.threshold'),
}))
const multiplierTemplateVariables = computed(() => [
  { token: '{siteName}', label: t('admin.settings.varSiteName') },
  { token: '{groupName}', label: t('admin.settings.varGroupName') },
  { token: '{oldRate}', label: t('admin.settings.varOldRate') },
  { token: '{newRate}', label: t('admin.settings.varNewRate') },
  { token: '{changeDirection}', label: t('admin.settings.varChangeDirection') },
])
const multiplierPreviewValues = computed(() => ({
  '{siteName}': t('admin.settings.templateEditor.samples.siteName'),
  '{groupName}': t('admin.settings.templateEditor.samples.groupName'),
  '{oldRate}': t('admin.settings.templateEditor.samples.oldRate'),
  '{newRate}': t('admin.settings.templateEditor.samples.newRate'),
  '{changeDirection}': t('admin.settings.templateEditor.samples.changeDirection'),
}))
// === Tab 2: Channels ===
const activeChannelTab = ref<NotificationChannel>('telegram')

type TelegramBotForm = {
  id: string
  name: string
  enabled: boolean
  botToken: string
  chatId: string
  proxyUrl: string
}

const telegramBots = ref<TelegramBotForm[]>([])

const addBot = (type: NotificationChannel) => {
  if (!reportScope.value || !channelsLoaded.value || notificationSwitching.value || settingsDisposed) return
  if (type === 'telegram') telegramBots.value.push({ id: uniqueId(), name: '', enabled: true, botToken: '', chatId: '', proxyUrl: '' })
}

const removeBot = (type: NotificationChannel, index: number) => {
  if (!reportScope.value || !channelsLoaded.value || notificationSwitching.value || settingsDisposed) return
  if (type === 'telegram') {
    telegramBots.value.splice(index, 1)
    reconcileStrategyRecipients()
  }
}

const reconcileStrategyRecipients = () => {
  if (!channelsLoaded.value) return
  const knownIds = new Set(telegramBots.value.map(bot => bot.id))
  const balanceIds = balanceSelectedBots.value.filter(id => knownIds.has(id))
  const multiplierIds = multiplierSelectedBots.value.filter(id => knownIds.has(id))
  balanceRecipientsInvalid.value ||= balanceIds.length !== balanceSelectedBots.value.length
  multiplierRecipientsInvalid.value ||= multiplierIds.length !== multiplierSelectedBots.value.length
  balanceSelectedBots.value = balanceIds
  multiplierSelectedBots.value = multiplierIds
  if (balanceRecipientsInvalid.value && balanceIds.length === 0) enableBalanceWarning.value = false
  if (multiplierRecipientsInvalid.value && multiplierIds.length === 0) enableMultiplierAlert.value = false
}

const saveStrategy = async () => {
  if (isSavingStrategy.value || !reportScope.value || !savedReportStrategy.value || !channelsLoaded.value || notificationSwitching.value || settingsDisposed) return
  const patch = dailyReportPanel.value?.getPatch() ?? {}
  const reportChanged = Object.keys(patch).length > 0
  const captured = reportScope.value ? { ...reportScope.value } : null
  if (reportChanged && !captured) { errorStrategy.value = t('admin.settings.dailyReport.notLoaded'); return }
  const generation = strategyGeneration
  strategyReadSequence++; strategyReadController?.abort(); isLoadingStrategy.value = false
  dailyReportPanel.value?.invalidatePreview()
  const controller = new AbortController(); strategySaveController = controller
  if (strategySuccessTimer) clearTimeout(strategySuccessTimer)
  isSavingStrategy.value = true
  errorStrategy.value = ''
  showSuccessStrategy.value = false
  try {
    reconcileStrategyRecipients()
    const legacy = currentStrategySettings()
    const legacyPatch = Object.fromEntries(Object.entries(legacy).filter(([key, value]) =>
      JSON.stringify(value) !== JSON.stringify(savedReportStrategy.value?.[key as keyof StrategySettings]),
    )) as Partial<StrategySettings>
    const saved = reportChanged && captured
      ? await saveStrategyWithDailyReport(captured, legacyPatch, patch, controller.signal)
      : await saveStrategySettings(legacy)
    if (!currentStrategyGeneration(generation) || strategySaveController !== controller || controller.signal.aborted) return
    applyStrategySettings(saved)
    showSuccessStrategy.value = true
    strategySuccessTimer = setTimeout(() => { if (currentStrategyGeneration(generation)) showSuccessStrategy.value = false }, 3000)
  } catch (error) {
    if (currentStrategyGeneration(generation) && strategySaveController === controller && !controller.signal.aborted) errorStrategy.value = error instanceof Error ? error.message : 'admin.settings.errors.unknown'
  } finally {
    if (currentStrategyGeneration(generation) && strategySaveController === controller) isSavingStrategy.value = false
  }
}

const applyStrategySettings = (settings: StrategySettings) => {
  const knownIds = new Set(telegramBots.value.map(bot => bot.id))
  const originalBalanceIds = settings.balanceNotifyBotIds ?? []
  const originalMultiplierIds = settings.multiplierNotifyBotIds ?? []
  const balanceIds = channelsLoaded.value ? originalBalanceIds.filter(id => knownIds.has(id)) : originalBalanceIds
  const multiplierIds = channelsLoaded.value ? originalMultiplierIds.filter(id => knownIds.has(id)) : originalMultiplierIds
  balanceRecipientsInvalid.value = Boolean(settings.balanceNotifyRecipientsInvalid) || balanceIds.length !== originalBalanceIds.length
  multiplierRecipientsInvalid.value = Boolean(settings.multiplierNotifyRecipientsInvalid) || multiplierIds.length !== originalMultiplierIds.length
  enableRefreshInterval.value = settings.enableRefreshInterval
  refreshInterval.value = String(Math.max(settings.refreshInterval, minimumRefreshInterval))
  enableBalanceWarning.value = settings.enableBalanceWarning && !(balanceRecipientsInvalid.value && balanceIds.length === 0)
  defaultBalanceThreshold.value = String(settings.defaultBalanceThreshold || 10)
  balanceSelectedBots.value = balanceIds
  const usesDefaultBalanceTemplate = settings.balanceTemplate == null || settings.balanceTemplate === ''
  balanceTemplate.value = usesDefaultBalanceTemplate ? defaultBalanceTemplate.value : settings.balanceTemplate
  balanceTemplateFormat.value = usesDefaultBalanceTemplate ? 'markdown' : normalizeTemplateFormat(settings.balanceTemplateFormat)
  enableMultiplierAlert.value = settings.enableMultiplierAlert && !(multiplierRecipientsInvalid.value && multiplierIds.length === 0)
  multiplierSelectedBots.value = multiplierIds
  const usesDefaultMultiplierTemplate = shouldUseDefaultTemplate(settings.multiplierTemplate, legacyMultiplierTemplates)
  multiplierTemplate.value = usesDefaultMultiplierTemplate ? defaultMultiplierTemplate.value : settings.multiplierTemplate
  multiplierTemplateFormat.value = usesDefaultMultiplierTemplate ? 'markdown' : normalizeTemplateFormat(settings.multiplierTemplateFormat)
  savedReportStrategy.value = { ...settings, ...currentStrategySettings() }
}

const currentStrategySettings = (): StrategySettings => ({
  enableRefreshInterval: enableRefreshInterval.value,
  refreshInterval: Math.max(Number.parseInt(refreshInterval.value, 10) || minimumRefreshInterval, minimumRefreshInterval),
  enableBalanceWarning: enableBalanceWarning.value,
  defaultBalanceThreshold: Number.parseFloat(defaultBalanceThreshold.value) || 10,
  balanceNotifyBotIds: [...balanceSelectedBots.value],
  balanceTemplate: balanceTemplate.value,
  balanceTemplateFormat: balanceTemplateFormat.value,
  enableMultiplierAlert: enableMultiplierAlert.value,
  multiplierNotifyBotIds: [...multiplierSelectedBots.value],
  multiplierTemplate: multiplierTemplate.value.trim(),
  multiplierTemplateFormat: multiplierTemplateFormat.value,
})

const loadStrategy = async () => {
  if (isLoadingStrategy.value || isSavingStrategy.value || !reportScope.value || notificationSwitching.value || settingsDisposed) return
  const generation = strategyGeneration; const request = ++strategyReadSequence
  strategyReadController?.abort(); const controller = new AbortController(); strategyReadController = controller
  isLoadingStrategy.value = true
  errorStrategy.value = ''
  try {
    const saved = await getStrategySettings(controller.signal)
    if (currentStrategyGeneration(generation) && request === strategyReadSequence && strategyReadController === controller && !controller.signal.aborted) applyStrategySettings(saved)
  } catch (error) {
    if (currentStrategyGeneration(generation) && request === strategyReadSequence && strategyReadController === controller && !controller.signal.aborted) errorStrategy.value = error instanceof Error ? error.message : 'admin.settings.errors.unknown'
  } finally {
    if (currentStrategyGeneration(generation) && request === strategyReadSequence && strategyReadController === controller) isLoadingStrategy.value = false
  }
}

const saveChannels = async () => {
  if (isSavingChannels.value || !reportScope.value || !channelsLoaded.value || notificationSwitching.value || settingsDisposed) return
  const generation = strategyGeneration
  channelsReadSequence++; isLoadingChannels.value = false
  isSavingChannels.value = true
  errorChannels.value = ''
  showSuccessChannels.value = false
  try {
    const saved = await saveNotificationChannelSettings(currentNotificationChannelSettings())
    if (!currentStrategyGeneration(generation)) return
    applyNotificationChannelSettings(saved)
    channelsLoaded.value = true
    reconcileStrategyRecipients()
    showSuccessChannels.value = true
    setTimeout(() => { if (currentStrategyGeneration(generation)) showSuccessChannels.value = false }, 3000)
  } catch (error) {
    if (currentStrategyGeneration(generation)) errorChannels.value = error instanceof Error ? error.message : 'admin.settings.errors.unknown'
  } finally {
    if (currentStrategyGeneration(generation)) isSavingChannels.value = false
  }
}

const testingBotId = ref<string | null>(null)
const successBotId = ref<string | null>(null)
const errorBotId = ref<string | null>(null)
const errorBotMessage = ref('')

const uniqueId = () => `${Date.now()}-${Math.random().toString(36).slice(2, 8)}`

const applyNotificationChannelSettings = (settings: NotificationChannelSettings) => {
  telegramBots.value = (settings.telegram ?? []).map(bot => ({
    id: bot.id || uniqueId(),
    name: bot.name,
    enabled: bot.enabled,
    botToken: bot.botToken,
    chatId: bot.chatId,
    proxyUrl: bot.proxyUrl,
  }))
  savedReportBots.value = telegramBots.value.map(bot => ({ id: bot.id, name: bot.name, enabled: bot.enabled }))
}

const currentNotificationChannelSettings = (): NotificationChannelSettings => ({
  telegram: telegramBots.value.map(bot => ({
    id: bot.id,
    name: bot.name.trim(),
    enabled: bot.enabled,
    botToken: bot.botToken.trim(),
    chatId: bot.chatId.trim(),
    proxyUrl: bot.proxyUrl.trim(),
  })),
})

const loadChannels = async () => {
  if (isLoadingChannels.value || isSavingChannels.value || !reportScope.value || notificationSwitching.value || settingsDisposed) return
  const generation = strategyGeneration; const request = ++channelsReadSequence
  isLoadingChannels.value = true
  errorChannels.value = ''
  try {
    const saved = await getNotificationChannelSettings()
    if (!currentStrategyGeneration(generation) || request !== channelsReadSequence) return
    applyNotificationChannelSettings(saved)
    channelsLoaded.value = true
  } catch (error) {
    if (currentStrategyGeneration(generation) && request === channelsReadSequence) errorChannels.value = error instanceof Error ? error.message : 'admin.settings.errors.unknown'
  } finally {
    if (currentStrategyGeneration(generation) && request === channelsReadSequence) isLoadingChannels.value = false
  }
}

const testBot = async (channel: NotificationChannel, id: string) => {
  if (testingBotId.value || !reportScope.value || !channelsLoaded.value || notificationSwitching.value || settingsDisposed) return
  const generation = strategyGeneration
  const payload = testPayload(channel, id)
  if (!payload) return
  testingBotId.value = id
  errorBotId.value = null
  errorBotMessage.value = ''
  try {
    await testNotificationChannel(payload)
    if (!currentStrategyGeneration(generation)) return
    successBotId.value = id
    setTimeout(() => { if (currentStrategyGeneration(generation)) successBotId.value = null }, 2000)
  } catch (error) {
    if (currentStrategyGeneration(generation)) {
      errorBotId.value = id
      errorBotMessage.value = error instanceof Error ? error.message : 'admin.settings.errors.unknown'
    }
  } finally {
    if (currentStrategyGeneration(generation)) testingBotId.value = null
  }
}

const testPayload = (channel: NotificationChannel, id: string): TestNotificationChannelPayload | null => {
  const bot = telegramBots.value.find(item => item.id === id)
  if (!bot) return null
  return { channel, telegramBotToken: bot.botToken.trim(), telegramChatId: bot.chatId.trim(), telegramProxyUrl: bot.proxyUrl.trim() }
}

const allBots = computed(() => telegramBots.value.filter(bot => bot.enabled))
const hasBots = computed(() => allBots.value.length > 0)

const toggleBalanceBot = (botId: string) => {
  if (!reportScope.value || !savedReportStrategy.value || !channelsLoaded.value || notificationSwitching.value || settingsDisposed) return
  const idx = balanceSelectedBots.value.indexOf(botId)
  if (idx >= 0) balanceSelectedBots.value.splice(idx, 1)
  else balanceSelectedBots.value.push(botId)
}
const toggleMultiplierBot = (botId: string) => {
  if (!reportScope.value || !savedReportStrategy.value || !channelsLoaded.value || notificationSwitching.value || settingsDisposed) return
  const idx = multiplierSelectedBots.value.indexOf(botId)
  if (idx >= 0) multiplierSelectedBots.value.splice(idx, 1)
  else multiplierSelectedBots.value.push(botId)
}

// === Tab 3: Email (SMTP) ===
const isSavingSmtp = ref(false)
const showSuccessSmtp = ref(false)
const isLoadingSmtp = ref(false)
const errorSmtp = ref('')

const isTestingSmtp = ref(false)
const errorSmtpTest = ref('')
const successSmtpTest = ref(false)

const smtpHost = ref('')
const smtpPort = ref('587')
const smtpUsername = ref('')
const smtpPassword = ref('')
const smtpFromEmail = ref('')
const smtpFromName = ref('')
const smtpTlsMode = ref<SmtpTlsMode>('starttls')
const smtpTestRecipient = ref('')
const smtpPasswordConfigured = ref(false)

type SmtpBaseline = {
  host: string
  port: number
  username: string
  fromEmail: string
  fromName: string
  tlsMode: SmtpTlsMode
}

const smtpBaseline = ref<SmtpBaseline | null>(null)

// smtpPortNumber 严格解析端口原始字符串：必须是纯十进制数字（不含符号、小数点、空白），
// 且落在 1-65535 范围内，否则视为非法（null）。刻意不用 `Number.parseInt(...) || 587` 之类的
// 兜底——那会把空字符串、非法字符串和 0 都静默救回 587，掩盖真实的表单校验缺口。
// 允许形如 "0587" 的前导零输入：按十进制解析为 587，行为确定且在此注明。
const smtpPortNumber = computed<number | null>(() => {
  const raw = smtpPort.value.trim()
  if (!/^\d+$/.test(raw)) return null
  const parsed = Number.parseInt(raw, 10)
  if (parsed < 1 || parsed > 65535) return null
  return parsed
})

const smtpPortInvalid = computed(() => smtpPortNumber.value === null)

const currentSmtpBaseline = (): SmtpBaseline => ({
  host: smtpHost.value.trim(),
  // 非法端口没有合法数值可用于比较；用 -1 这个越界哨兵值确保它永远不等于 baseline 的合法端口，
  // 从而让 smtpDirty 恒为 true（非法输入必须阻止“视为未变更”）。
  port: smtpPortNumber.value ?? -1,
  username: smtpUsername.value.trim(),
  fromEmail: smtpFromEmail.value.trim(),
  fromName: smtpFromName.value.trim(),
  tlsMode: smtpTlsMode.value,
})

const smtpDirty = computed(() => {
  if (smtpPassword.value.trim() !== '') return true
  if (smtpPortInvalid.value) return true
  if (!smtpBaseline.value) return true
  const current = currentSmtpBaseline()
  return (
    current.host !== smtpBaseline.value.host ||
    current.port !== smtpBaseline.value.port ||
    current.username !== smtpBaseline.value.username ||
    current.fromEmail !== smtpBaseline.value.fromEmail ||
    current.fromName !== smtpBaseline.value.fromName ||
    current.tlsMode !== smtpBaseline.value.tlsMode
  )
})

const applySmtpSettings = (settings: SmtpSettings) => {
  smtpHost.value = settings.host
  // 后端 no-record 默认值和已保存记录都保证 port 是合法整数；这里只展示后端返回的值，
  // 不再用 `|| 587` 掩盖 API 合同缺口。
  smtpPort.value = String(settings.port)
  smtpUsername.value = settings.username
  smtpFromEmail.value = settings.fromEmail
  smtpFromName.value = settings.fromName
  smtpTlsMode.value = settings.tlsMode
  smtpPasswordConfigured.value = settings.passwordConfigured
  smtpPassword.value = ''
  smtpBaseline.value = {
    host: settings.host,
    port: settings.port,
    username: settings.username,
    fromEmail: settings.fromEmail,
    fromName: settings.fromName,
    tlsMode: settings.tlsMode,
  }
}

const loadSmtp = async () => {
  if (isLoadingSmtp.value || !reportScope.value || notificationSwitching.value || settingsDisposed) return
  const generation = strategyGeneration
  isLoadingSmtp.value = true
  errorSmtp.value = ''
  try {
    const saved = await getSmtpSettings()
    if (currentStrategyGeneration(generation)) applySmtpSettings(saved)
  } catch (error) {
    if (currentStrategyGeneration(generation)) errorSmtp.value = error instanceof Error ? error.message : 'admin.settings.errors.unknown'
  } finally {
    if (currentStrategyGeneration(generation)) isLoadingSmtp.value = false
  }
}

const resetSmtpWorkspace = () => {
  isLoadingSmtp.value = false
  isSavingSmtp.value = false
  isTestingSmtp.value = false
  showSuccessSmtp.value = false
  successSmtpTest.value = false
  errorSmtp.value = ''
  errorSmtpTest.value = ''
  smtpHost.value = ''
  smtpPort.value = '587'
  smtpUsername.value = ''
  smtpPassword.value = ''
  smtpFromEmail.value = ''
  smtpFromName.value = ''
  smtpTlsMode.value = 'starttls'
  smtpPasswordConfigured.value = false
  smtpBaseline.value = null
  smtpTestRecipient.value = ''
}

const saveSmtp = async () => {
  if (isSavingSmtp.value || !reportScope.value || !smtpBaseline.value || notificationSwitching.value || settingsDisposed) return
  const generation = strategyGeneration
  if (smtpPortInvalid.value) {
    // 防御性兜底：正常情况下保存按钮已经因为 smtpPortInvalid 被禁用，这里避免任何
    // 程序化调用绕过 UI 禁用状态直接把非法端口发给后端。
    errorSmtp.value = 'admin.settings.smtp.errors.invalidPort'
    return
  }
  isSavingSmtp.value = true
  errorSmtp.value = ''
  showSuccessSmtp.value = false
  try {
    // 密码字节保真：非空白密码必须原样发送 smtpPassword.value，不能 trim/归一化，
    // 否则合法密码里的前导/尾随空格会被后端加密前的处理悄悄破坏。
    const rawPassword = smtpPassword.value
    const payload = {
      host: smtpHost.value.trim(),
      port: smtpPortNumber.value as number,
      username: smtpUsername.value.trim(),
      ...(rawPassword.trim() !== '' ? { password: rawPassword } : {}),
      fromEmail: smtpFromEmail.value.trim(),
      fromName: smtpFromName.value.trim(),
      tlsMode: smtpTlsMode.value,
    }
    const saved = await saveSmtpSettings(payload)
    if (!currentStrategyGeneration(generation)) return
    applySmtpSettings(saved)
    showSuccessSmtp.value = true
    setTimeout(() => { if (currentStrategyGeneration(generation)) showSuccessSmtp.value = false }, 3000)
  } catch (error) {
    if (currentStrategyGeneration(generation)) errorSmtp.value = error instanceof Error ? error.message : 'admin.settings.errors.unknown'
  } finally {
    if (currentStrategyGeneration(generation)) isSavingSmtp.value = false
  }
}

const testSmtp = async () => {
  if (isTestingSmtp.value || !reportScope.value || !smtpBaseline.value || smtpDirty.value || notificationSwitching.value || settingsDisposed) return
  const generation = strategyGeneration
  isTestingSmtp.value = true
  errorSmtpTest.value = ''
  successSmtpTest.value = false
  try {
    await testSmtpEmail({ recipientEmail: smtpTestRecipient.value.trim() })
    if (!currentStrategyGeneration(generation)) return
    successSmtpTest.value = true
    setTimeout(() => { if (currentStrategyGeneration(generation)) successSmtpTest.value = false }, 3000)
  } catch (error) {
    if (currentStrategyGeneration(generation)) errorSmtpTest.value = error instanceof Error ? error.message : 'admin.settings.errors.unknown'
  } finally {
    if (currentStrategyGeneration(generation)) isTestingSmtp.value = false
  }
}

// === Tab 4: System upgrade ===
const upgradeStatus = ref<SystemUpgradeStatusResponse>({ state: 'idle' })
const isStartingUpgrade = ref(false)
const upgradeResult = ref<{ state: 'succeeded' | 'failed'; message: string; output: string } | null>(null)
const isUpgradeBusy = computed(() => (
  isStartingUpgrade.value || upgradeStatus.value.state === 'starting' || upgradeStatus.value.state === 'running'
))
const upgradeStatusKey = computed(() => `admin.settings.upgrade.statuses.${upgradeStatus.value.state}`)

let upgradePollTimer: number | undefined
let upgradePollDeadline = 0
let currentUpgradeRequestedAt = ''

const clearUpgradePoll = () => {
  if (upgradePollTimer !== undefined) {
    window.clearTimeout(upgradePollTimer)
    upgradePollTimer = undefined
  }
}

const localizeSystemError = (error: unknown): string => {
  const message = error instanceof Error ? error.message : 'admin.system.errors.request'
  return message.startsWith('admin.') ? t(message) : message
}

const scheduleUpgradePoll = (delay = 2000) => {
  clearUpgradePoll()
  upgradePollTimer = window.setTimeout(() => { void pollUpgradeStatus() }, delay)
}

const statusIsOlderThanRequest = (status: SystemUpgradeStatusResponse): boolean => {
  if (!currentUpgradeRequestedAt || status.state === 'starting' || status.state === 'running') return false
  if (status.state === 'idle' || !status.startedAt) return true
  const requestedAt = Date.parse(currentUpgradeRequestedAt)
  const startedAt = Date.parse(status.startedAt)
  return Number.isFinite(requestedAt) && Number.isFinite(startedAt) && startedAt < requestedAt
}

const showUpgradeFailure = (message: string, output = '') => {
  clearUpgradePoll()
  upgradeResult.value = { state: 'failed', message, output }
}

async function pollUpgradeStatus() {
  try {
    const status = await getSystemUpgradeStatus()
    if (statusIsOlderThanRequest(status)) {
      if (Date.now() < upgradePollDeadline) {
        scheduleUpgradePoll()
      } else {
        showUpgradeFailure(t('admin.settings.upgrade.timeout'))
      }
      return
    }

    upgradeStatus.value = status
    if (status.state === 'starting' || status.state === 'running') {
      scheduleUpgradePoll()
      return
    }
    if (status.state === 'succeeded') {
      clearUpgradePoll()
      upgradeResult.value = {
        state: 'succeeded',
        message: t('admin.settings.upgrade.successMessage'),
        output: '',
      }
      currentUpgradeRequestedAt = ''
      return
    }
    if (status.state === 'failed') {
      showUpgradeFailure(t('admin.settings.upgrade.failedMessage'), status.output ?? '')
      currentUpgradeRequestedAt = ''
      void loadAutoUpgrade()
    }
  } catch (error) {
    if (isTransientSystemApiError(error) && Date.now() < upgradePollDeadline) {
      scheduleUpgradePoll()
      return
    }
    showUpgradeFailure(localizeSystemError(error))
  }
}

const beginUpgradePolling = () => {
  upgradePollDeadline = Date.now() + 20 * 60 * 1000
  scheduleUpgradePoll(500)
}

const startUpgrade = async () => {
  if (isUpgradeBusy.value || isRestartBusy.value || isRollbackBusy.value) return
  isStartingUpgrade.value = true
  upgradeResult.value = null
  try {
    const response = await startSystemUpgrade()
    currentUpgradeRequestedAt = response.requestedAt
    upgradeStatus.value = { state: response.state }
    beginUpgradePolling()
  } catch (error) {
    showUpgradeFailure(localizeSystemError(error))
  } finally {
    isStartingUpgrade.value = false
  }
}

const restoreUpgradeStatus = async () => {
  try {
    const status = await getSystemUpgradeStatus()
    if (settingsDisposed) return
    upgradeStatus.value = status
    if (status.state === 'starting' || status.state === 'running') {
      beginUpgradePolling()
    }
  } catch {
    upgradeStatus.value = { state: 'idle' }
  }
}

const closeUpgradeResult = () => {
  if (upgradeResult.value?.state === 'succeeded') {
    window.location.reload()
    return
  }
  upgradeResult.value = null
}

// === Automatic upgrade switch ===
const autoUpgrade = ref<SystemAutoUpgradeResponse | null>(null)
const isSavingAutoUpgrade = ref(false)
const autoUpgradeError = ref('')
const isNewVersionAttempted = computed(() => (
  autoUpgrade.value?.enabled === true && Boolean(versionInfo.value?.newVersion) &&
  versionInfo.value?.newVersion === autoUpgrade.value.attemptedVersion
))

const loadAutoUpgrade = async () => {
  try {
    autoUpgrade.value = await getSystemAutoUpgrade()
    autoUpgradeError.value = ''
  } catch (error) {
    autoUpgradeError.value = localizeSystemError(error)
  }
}

const toggleAutoUpgrade = async () => {
  if (!autoUpgrade.value || isSavingAutoUpgrade.value) return
  isSavingAutoUpgrade.value = true
  autoUpgradeError.value = ''
  try {
    autoUpgrade.value = await setSystemAutoUpgrade(!autoUpgrade.value.enabled)
  } catch (error) {
    autoUpgradeError.value = localizeSystemError(error)
  } finally {
    isSavingAutoUpgrade.value = false
  }
}

// === Source version rollback ===
const rollbackStatus = ref<SystemRollbackStatusResponse>({ state: 'idle' })
const isStartingRollback = ref(false)
const isRollbackConfirmOpen = ref(false)
const rollbackResult = ref<{ state: 'succeeded' | 'failed'; message: string; output: string } | null>(null)
const isRollbackBusy = computed(() => (
  isStartingRollback.value || rollbackStatus.value.state === 'starting' || rollbackStatus.value.state === 'running'
))
const rollbackStatusKey = computed(() => `admin.settings.rollback.statuses.${rollbackStatus.value.state}`)
const hasRollbackPoint = computed(() => Boolean(rollbackStatus.value.point?.commit))
const rollbackPointLabel = computed(() => {
  const point = rollbackStatus.value.point
  if (!point) return t('admin.settings.rollback.noPoint')
  const captured = formatDateTime(Date.parse(point.capturedAt)) ?? ''
  return [point.version, point.commit.slice(0, 7), captured].filter(Boolean).join(' · ')
})

let rollbackPollTimer: number | undefined
let rollbackPollDeadline = 0
let currentRollbackRequestedAt = ''
// 回滚到不含 /api/system/rollback 路由的旧版本时置 true，改用 version 接口判断是否成功。
let rollbackUseVersionFallback = false

const clearRollbackPoll = () => {
  if (rollbackPollTimer !== undefined) {
    window.clearTimeout(rollbackPollTimer)
    rollbackPollTimer = undefined
  }
}

const scheduleRollbackPoll = (delay = 2000) => {
  clearRollbackPoll()
  rollbackPollTimer = window.setTimeout(() => { void pollRollbackStatus() }, delay)
}

const rollbackStatusIsOlderThanRequest = (status: SystemRollbackStatusResponse): boolean => {
  if (!currentRollbackRequestedAt || status.state === 'starting' || status.state === 'running') return false
  if (status.state === 'idle' || !status.startedAt) return true
  const requestedAt = Date.parse(currentRollbackRequestedAt)
  const startedAt = Date.parse(status.startedAt)
  return Number.isFinite(requestedAt) && Number.isFinite(startedAt) && startedAt < requestedAt
}

const showRollbackFailure = (message: string, output = '') => {
  clearRollbackPoll()
  rollbackResult.value = { state: 'failed', message, output }
}

async function pollRollbackStatus() {
  if (rollbackUseVersionFallback) {
    await pollRollbackStatusViaVersion()
    return
  }
  try {
    const status = await getSystemRollbackStatus()
    if (rollbackStatusIsOlderThanRequest(status)) {
      if (Date.now() < rollbackPollDeadline) {
        scheduleRollbackPoll()
      } else {
        showRollbackFailure(t('admin.settings.rollback.timeout'))
      }
      return
    }

    rollbackStatus.value = status
    if (status.state === 'starting' || status.state === 'running') {
      scheduleRollbackPoll()
      return
    }
    if (status.state === 'succeeded') {
      clearRollbackPoll()
      rollbackResult.value = {
        state: 'succeeded',
        message: t('admin.settings.rollback.successMessage'),
        output: '',
      }
      currentRollbackRequestedAt = ''
      return
    }
    if (status.state === 'failed') {
      showRollbackFailure(t('admin.settings.rollback.failedMessage'), status.output ?? '')
      currentRollbackRequestedAt = ''
    }
  } catch (error) {
    // 回滚到旧版本后该接口不存在（404）：旧版本没有 /api/system/rollback 路由。
    // 切换到 version 接口判断是否已回到还原点版本，而非直接报失败。
    if (isRollbackRouteNotFound(error)) {
      rollbackUseVersionFallback = true
      if (Date.now() < rollbackPollDeadline) {
        scheduleRollbackPoll()
      } else {
        showRollbackFailure(t('admin.settings.rollback.timeout'))
      }
      return
    }
    if (isTransientSystemApiError(error) && Date.now() < rollbackPollDeadline) {
      scheduleRollbackPoll()
      return
    }
    showRollbackFailure(localizeSystemError(error))
  }
}

async function pollRollbackStatusViaVersion() {
  const targetVersion = rollbackStatus.value.point?.version
  if (!targetVersion) {
    showRollbackFailure(t('admin.settings.rollback.failedMessage'))
    return
  }
  try {
    const versionResp = await getSystemVersion()
    if (versionResp.version === targetVersion) {
      clearRollbackPoll()
      rollbackResult.value = {
        state: 'succeeded',
        message: t('admin.settings.rollback.successMessage'),
        output: '',
      }
      currentRollbackRequestedAt = ''
      return
    }
    if (Date.now() < rollbackPollDeadline) {
      scheduleRollbackPoll()
    } else {
      showRollbackFailure(t('admin.settings.rollback.timeout'))
    }
  } catch (error) {
    if (isTransientSystemApiError(error) && Date.now() < rollbackPollDeadline) {
      scheduleRollbackPoll()
      return
    }
    showRollbackFailure(localizeSystemError(error))
  }
}

const beginRollbackPolling = () => {
  rollbackUseVersionFallback = false
  rollbackPollDeadline = Date.now() + 20 * 60 * 1000
  scheduleRollbackPoll(500)
}

const requestRollback = () => {
  if (isRollbackBusy.value || isUpgradeBusy.value || isRestartBusy.value) return
  if (!hasRollbackPoint.value) return
  isRollbackConfirmOpen.value = true
}

const confirmRollback = async () => {
  isRollbackConfirmOpen.value = false
  if (isRollbackBusy.value || isUpgradeBusy.value || isRestartBusy.value) return
  isStartingRollback.value = true
  rollbackResult.value = null
  try {
    const response = await startSystemRollback()
    currentRollbackRequestedAt = response.requestedAt
    rollbackStatus.value = { ...rollbackStatus.value, state: response.state }
    beginRollbackPolling()
  } catch (error) {
    showRollbackFailure(localizeSystemError(error))
  } finally {
    isStartingRollback.value = false
  }
}

const restoreRollbackStatus = async () => {
  try {
    const status = await getSystemRollbackStatus()
    if (settingsDisposed) return
    rollbackStatus.value = status
    if (status.state === 'starting' || status.state === 'running') {
      beginRollbackPolling()
    }
  } catch {
    rollbackStatus.value = { state: 'idle' }
  }
}

const closeRollbackResult = () => {
  if (rollbackResult.value?.state === 'succeeded') {
    window.location.reload()
    return
  }
  rollbackResult.value = null
}

// === Manual backend service restart ===
const restartStatus = ref<SystemRestartStatusResponse>({ state: 'idle' })
const isStartingRestart = ref(false)
const isRestartConfirmOpen = ref(false)
const restartResult = ref<{ state: 'succeeded' | 'failed'; message: string; output: string } | null>(null)
const isRestartBusy = computed(() => (
  isStartingRestart.value || restartStatus.value.state === 'starting' || restartStatus.value.state === 'running'
))
const restartStatusKey = computed(() => `admin.settings.restart.statuses.${restartStatus.value.state}`)

let restartPollTimer: number | undefined
let restartPollDeadline = 0
let currentRestartRequestedAt = ''

const clearRestartPoll = () => {
  if (restartPollTimer !== undefined) {
    window.clearTimeout(restartPollTimer)
    restartPollTimer = undefined
  }
}

const scheduleRestartPoll = (delay = 2000) => {
  clearRestartPoll()
  restartPollTimer = window.setTimeout(() => { void pollRestartStatus() }, delay)
}

const restartStatusIsOlderThanRequest = (status: SystemRestartStatusResponse): boolean => {
  if (!currentRestartRequestedAt || status.state === 'starting' || status.state === 'running') return false
  if (status.state === 'idle' || !status.startedAt) return true
  const requestedAt = Date.parse(currentRestartRequestedAt)
  const startedAt = Date.parse(status.startedAt)
  return Number.isFinite(requestedAt) && Number.isFinite(startedAt) && startedAt < requestedAt
}

const showRestartFailure = (message: string, output = '') => {
  clearRestartPoll()
  restartResult.value = { state: 'failed', message, output }
}

const showRestartClientFailure = (message: string) => {
  restartStatus.value = { state: 'idle' }
  currentRestartRequestedAt = ''
  showRestartFailure(message)
}

async function pollRestartStatus() {
  try {
    const status = await getSystemRestartStatus()
    if (restartStatusIsOlderThanRequest(status)) {
      if (Date.now() < restartPollDeadline) {
        scheduleRestartPoll()
      } else {
        showRestartClientFailure(t('admin.settings.restart.timeout'))
      }
      return
    }

    restartStatus.value = status
    if (status.state === 'starting' || status.state === 'running') {
      scheduleRestartPoll()
      return
    }
    if (status.state === 'succeeded') {
      clearRestartPoll()
      restartResult.value = {
        state: 'succeeded',
        message: t('admin.settings.restart.successMessage'),
        output: '',
      }
      currentRestartRequestedAt = ''
      return
    }
    if (status.state === 'failed') {
      showRestartFailure(t('admin.settings.restart.failedMessage'), status.output ?? '')
      currentRestartRequestedAt = ''
    }
  } catch (error) {
    if (isTransientSystemApiError(error) && Date.now() < restartPollDeadline) {
      scheduleRestartPoll()
      return
    }
    showRestartClientFailure(localizeSystemError(error))
  }
}

const beginRestartPolling = () => {
  restartPollDeadline = Date.now() + 90 * 1000
  scheduleRestartPoll(500)
}

const openRestartConfirm = () => {
  if (isRestartBusy.value || isUpgradeBusy.value || isRollbackBusy.value) return
  isRestartConfirmOpen.value = true
}

const closeRestartConfirm = () => {
  if (isStartingRestart.value) return
  isRestartConfirmOpen.value = false
}

const startRestart = async () => {
  if (isRestartBusy.value || isUpgradeBusy.value || isRollbackBusy.value) return
  isRestartConfirmOpen.value = false
  isStartingRestart.value = true
  restartResult.value = null
  currentRestartRequestedAt = new Date().toISOString()
  restartStatus.value = { state: 'starting' }
  beginRestartPolling()
  try {
    const response = await startSystemRestart()
    currentRestartRequestedAt = response.requestedAt
    restartStatus.value = { state: response.state }
  } catch (error) {
    if (!isTransientSystemApiError(error)) {
      showRestartClientFailure(localizeSystemError(error))
    }
  } finally {
    isStartingRestart.value = false
  }
}

const restoreRestartStatus = async () => {
  try {
    const status = await getSystemRestartStatus()
    if (settingsDisposed) return
    restartStatus.value = status
    if (status.state === 'starting' || status.state === 'running') {
      beginRestartPolling()
    }
  } catch {
    restartStatus.value = { state: 'idle' }
  }
}

const closeRestartResult = () => {
  if (restartResult.value?.state === 'succeeded') {
    window.location.reload()
    return
  }
  restartResult.value = null
}

const credentialsStatus = ref<CredentialsStatusResponse | null>(null)
const credentialsStatusError = ref('')
const loadCredentialsStatus = async () => {
  credentialsStatusError.value = ''
  try {
    credentialsStatus.value = await getCredentialsStatus()
  } catch (error) {
    credentialsStatusError.value = t('admin.settings.credentials.loadError', { reason: localizeSystemError(error) })
  }
}

const versionInfo = useSystemVersion()

const reloadReportSettings = async () => {
  const generation = strategyGeneration
  await loadChannels()
  if (currentStrategyGeneration(generation)) void loadStrategy()
}

watch([
  () => reportScope.value?.workspaceAdminAccountId,
  () => reportScope.value?.workspaceCreatedAt,
  () => notificationSwitching.value,
], () => {
  strategyGeneration++; strategyReadSequence++; channelsReadSequence++
  const generation = strategyGeneration
  strategyReadController?.abort(); strategySaveController?.abort()
  if (strategySuccessTimer) clearTimeout(strategySuccessTimer)
  savedReportStrategy.value = null; savedReportBots.value = []
  isLoadingStrategy.value = false; isSavingStrategy.value = false; showSuccessStrategy.value = false; errorStrategy.value = ''
  isLoadingChannels.value = false; isSavingChannels.value = false; channelsLoaded.value = false
  enableRefreshInterval.value = false
  refreshInterval.value = String(minimumRefreshInterval)
  enableBalanceWarning.value = false
  defaultBalanceThreshold.value = '10.00'
  balanceSelectedBots.value = []
  balanceTemplate.value = defaultBalanceTemplate.value
  balanceTemplateFormat.value = 'markdown'
  enableMultiplierAlert.value = false
  multiplierSelectedBots.value = []
  multiplierTemplate.value = defaultMultiplierTemplate.value
  multiplierTemplateFormat.value = 'markdown'
  balanceRecipientsInvalid.value = false
  multiplierRecipientsInvalid.value = false
  telegramBots.value = []
  showSuccessChannels.value = false
  errorChannels.value = ''
  testingBotId.value = null
  successBotId.value = null
  errorBotId.value = null
  errorBotMessage.value = ''
  resetSmtpWorkspace()
  if (!notificationSwitching.value && reportScope.value) {
    void nextTick().then(() => {
      if (currentStrategyGeneration(generation)) { void reloadReportSettings(); void loadSmtp() }
    })
  }
}, { flush: 'sync' })

onMounted(() => {
  if (notifications) void nextTick().then(() => { if (!settingsDisposed) void notifications.loadPreferences() })
  void reloadReportSettings()
  void loadSmtp()
  void loadCredentialsStatus()
  void restoreUpgradeStatus()
  void loadAutoUpgrade()
  void restoreRestartStatus()
  void restoreRollbackStatus()
})

onBeforeUnmount(() => {
  settingsDisposed = true; strategyGeneration++; strategyReadSequence++; channelsReadSequence++
  strategyReadController?.abort(); strategySaveController?.abort()
  if (strategySuccessTimer) clearTimeout(strategySuccessTimer)
  clearUpgradePoll()
  clearRestartPoll()
  clearRollbackPoll()
})
</script>

<template>
  <div class="mx-auto max-w-6xl space-y-6 pb-12">
    <!-- Tab bar -->
    <div class="sticky top-0 z-10 -mx-3 mb-8 flex justify-start border-b border-border/40 bg-background/90 px-3 py-4 backdrop-blur-xl sm:-mx-6 sm:justify-center sm:px-6">
      <div class="inline-flex max-w-full overflow-x-auto rounded-lg border border-border/50 bg-surface-elevated p-1 shadow-sm" role="tablist" :aria-label="t('admin.menu.settings')">
        <button
          id="settings-tab-strategy"
          type="button"
          role="tab"
          :aria-selected="activeTab === 'strategy'"
          aria-controls="settings-panel-strategy"
          @click="activeTab = 'strategy'"
          class="relative whitespace-nowrap rounded-md px-4 py-2 text-sm font-medium transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary sm:px-6"
          :class="activeTab === 'strategy' ? 'text-foreground shadow-sm' : 'text-muted-foreground hover:text-foreground hover:bg-surface/50'"
        >
          <div v-if="activeTab === 'strategy'" class="absolute inset-0 -z-10 rounded-md border border-border/50 bg-background shadow-sm"></div>
          <div class="flex items-center gap-2">
            <Timer class="w-4 h-4" />
            {{ t('admin.settings.tabs.strategy') }}
          </div>
        </button>
        <button v-if="supportsRegistration"
          id="settings-tab-registration"
          type="button"
          role="tab"
          :aria-selected="activeTab === 'registration'"
          aria-controls="settings-panel-registration"
          @click="activeTab = 'registration'"
          class="relative whitespace-nowrap rounded-md px-4 py-2 text-sm font-medium transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary sm:px-6"
          :class="activeTab === 'registration' ? 'text-foreground shadow-sm' : 'text-muted-foreground hover:text-foreground hover:bg-surface/50'"
        >
          <div v-if="activeTab === 'registration'" class="absolute inset-0 -z-10 rounded-md border border-border/50 bg-background shadow-sm"></div>
          <div class="flex items-center gap-2">
            <Timer class="w-4 h-4" />
            New API 分组登记
          </div>
        </button>
        <button
          id="settings-tab-questions"
          type="button"
          role="tab"
          :aria-selected="activeTab === 'questions'"
          aria-controls="settings-panel-questions"
          @click="activeTab = 'questions'"
          class="relative whitespace-nowrap rounded-md px-4 py-2 text-sm font-medium transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary sm:px-6"
          :class="activeTab === 'questions' ? 'text-foreground shadow-sm' : 'text-muted-foreground hover:text-foreground hover:bg-surface/50'"
        >
          <div v-if="activeTab === 'questions'" class="absolute inset-0 -z-10 rounded-md border border-border/50 bg-background shadow-sm"></div>
          <div class="flex items-center gap-2">
            <ListChecks class="h-4 w-4" />
            {{ t('admin.settings.tabs.questions') }}
          </div>
        </button>
        <button
          id="settings-tab-channels"
          type="button"
          role="tab"
          :aria-selected="activeTab === 'channels'"
          aria-controls="settings-panel-channels"
          @click="activeTab = 'channels'"
          class="relative whitespace-nowrap rounded-md px-4 py-2 text-sm font-medium transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary sm:px-6"
          :class="activeTab === 'channels' ? 'text-foreground shadow-sm' : 'text-muted-foreground hover:text-foreground hover:bg-surface/50'"
        >
          <div v-if="activeTab === 'channels'" class="absolute inset-0 -z-10 rounded-md border border-border/50 bg-background shadow-sm"></div>
          <div class="flex items-center gap-2">
            <MessageSquare class="w-4 h-4" />
            {{ t('admin.settings.tabs.channels') }}
          </div>
        </button>
        <button
          id="settings-tab-email"
          type="button"
          role="tab"
          :aria-selected="activeTab === 'email'"
          aria-controls="settings-panel-email"
          @click="activeTab = 'email'"
          class="relative whitespace-nowrap rounded-md px-4 py-2 text-sm font-medium transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary sm:px-6"
          :class="activeTab === 'email' ? 'text-foreground shadow-sm' : 'text-muted-foreground hover:text-foreground hover:bg-surface/50'"
        >
          <div v-if="activeTab === 'email'" class="absolute inset-0 -z-10 rounded-md border border-border/50 bg-background shadow-sm"></div>
          <div class="flex items-center gap-2">
            <Mail class="w-4 h-4" />
            {{ t('admin.settings.tabs.email') }}
          </div>
        </button>
        <button
          id="settings-tab-system"
          type="button"
          role="tab"
          :aria-selected="activeTab === 'system'"
          aria-controls="settings-panel-system"
          @click="activeTab = 'system'"
          class="relative whitespace-nowrap rounded-md px-4 py-2 text-sm font-medium transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary sm:px-6"
          :class="activeTab === 'system' ? 'text-foreground shadow-sm' : 'text-muted-foreground hover:text-foreground hover:bg-surface/50'"
        >
          <div v-if="activeTab === 'system'" class="absolute inset-0 -z-10 rounded-md border border-border/50 bg-background shadow-sm"></div>
          <div class="flex items-center gap-2">
            <ServerCog class="w-4 h-4" />
            {{ t('admin.settings.tabs.system') }}
          </div>
        </button>
      </div>
    </div>

    <div class="relative">
        <!-- ============================================ -->
        <!-- Strategy Tab                                 -->
        <!-- ============================================ -->
        <div v-show="activeTab === 'strategy'" id="settings-panel-strategy" class="space-y-5" role="tabpanel" aria-labelledby="settings-tab-strategy">
          <section v-if="notifications" class="overflow-hidden rounded-2xl border border-border/50 bg-card shadow-sm" aria-label="站内通知设置">
            <div class="space-y-4 p-5">
              <div><h3 class="text-lg font-semibold text-foreground">站内通知</h3><p class="mt-1 text-sm text-muted-foreground">默认每5分钟读取已保存的通知。只影响网页检查，不改变上游同步和主站。</p></div>
              <div class="flex flex-wrap items-end gap-3"><div class="space-y-2"><label for="notification-check-interval" class="block text-sm font-medium">通知检查间隔（分钟）</label><Input id="notification-check-interval" v-model="notificationInterval" type="number" min="1" max="60" step="1" inputmode="numeric" class="w-32" :disabled="notifications.preferenceLoading.value || notifications.preferenceSaving.value" aria-describedby="notification-interval-help" /></div><Button :disabled="!notificationIntervalValid || notifications.preferenceLoading.value || notifications.preferenceSaving.value" @click="saveNotificationInterval">{{ notifications.preferenceSaving.value ? '正在保存通知检查间隔' : '保存通知检查间隔' }}</Button><Button variant="secondary" :disabled="notifications.preferenceLoading.value || notifications.preferenceSaving.value" @click="notifications.loadPreferences()">重试读取通知设置</Button></div>
              <p id="notification-interval-help" class="text-xs text-muted-foreground">请输入1—60之间的整数分钟。保存后用于当前工作区，其他工作区保持原设置。</p>
              <p v-if="notifications.preferenceLoading.value" role="status" class="text-sm text-muted-foreground">正在读取当前工作区的通知设置；原间隔保留。</p>
              <p v-if="!notifications.preferenceConfirmed.value && !notifications.preferenceLoading.value" class="text-sm text-warning">当前工作区的通知检查间隔尚未确认，暂按5分钟检查；请重试读取通知设置。</p>
              <p v-if="!notificationIntervalValid" class="text-sm text-destructive">请输入1—60之间的整数分钟后保存。</p>
              <p v-if="notifications.displayedPreferenceError.value" role="alert" class="break-words text-sm text-destructive">{{ notifications.displayedPreferenceError.value }}</p>
              <p v-if="notifications.preferenceSaved.value" role="status" aria-live="polite" class="text-sm text-green-500">通知检查间隔已确认保存为{{ notifications.intervalSeconds.value / 60 }}分钟；当前工作区使用新间隔，不会修改主站。</p>
              <RateReportSettings :key="notifications.workspaceId.value" :controller="notifications" />
              <SignupRiskNotificationSettings :workspace-id="notifications.workspaceId.value" :platform="notificationAccount?.platform ?? ''" :switching="notificationSwitching" @settings-changing="notifications.setSignupRiskSettingsSaving($event)" />
            </div>
          </section>
          <!-- Strategy Header + Save button -->
          <div class="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
            <div>
              <h3 class="text-lg font-semibold text-foreground">{{ t('admin.settings.tabs.strategy') }}</h3>
              <p class="text-sm text-muted-foreground mt-0.5">{{ t('admin.settings.strategyDescription') }}</p>
            </div>
            <Button :disabled="isSavingStrategy || !reportScope || !savedReportStrategy || !channelsLoaded || notificationSwitching" @click="saveStrategy" class="min-w-[120px]">
              <Loader2 v-if="isSavingStrategy" class="h-4 w-4 animate-spin mr-2" />
              <CheckCircle2 v-else-if="showSuccessStrategy" class="h-4 w-4 mr-2 text-green-400" />
              <Save v-else class="h-4 w-4 mr-2" />
              {{ showSuccessStrategy ? t('admin.settings.saveSuccess') : (isSavingStrategy ? t('admin.settings.saving') : t('admin.settings.save')) }}
            </Button>
          </div>

          <p v-if="errorStrategy" class="rounded-xl border border-destructive/30 bg-destructive/10 px-4 py-3 text-sm text-destructive">
            {{ t(errorStrategy) }}
          </p>

          <p v-if="errorChannels && !channelsLoaded" role="alert" class="rounded-xl border border-destructive/30 bg-destructive/10 px-4 py-3 text-sm text-destructive">
            通知渠道读取失败：{{ t(errorChannels) }}。请点击下方“{{ t('admin.settings.dailyReport.reloadSettings') }}”；读取成功后才能保存，不会修改主站。
          </p>

          <MainAccountCheckSettings v-if="reportScope && notificationAccount?.platform === 'sub2api'" :scope="reportScope" :switching="notificationSwitching" />
          <MainAccountSyncSettings v-if="reportScope && notificationAccount?.platform === 'sub2api'" :scope="reportScope" :switching="notificationSwitching" />
          <fieldset :disabled="!reportScope || !savedReportStrategy || !channelsLoaded || notificationSwitching" class="space-y-5">
          <!-- Card 1: Data Refresh -->
          <div class="rounded-2xl border border-border/50 bg-card shadow-sm overflow-hidden">
            <div class="p-5 flex items-start justify-between gap-4">
              <div class="flex items-start gap-3">
                <div class="p-2 bg-blue-500/10 text-blue-500 rounded-xl shrink-0 mt-0.5">
                  <Timer class="w-5 h-5" />
                </div>
                <div>
                  <h4 class="text-sm font-semibold text-foreground">{{ t('admin.settings.sections.basic.refreshInterval') }}</h4>
                  <p class="text-xs text-muted-foreground mt-0.5">{{ t('admin.settings.sections.basic.refreshIntervalHelp') }}</p>
                </div>
              </div>
              <label class="relative inline-flex items-center cursor-pointer shrink-0 mt-1">
                <input type="checkbox" v-model="enableRefreshInterval" class="sr-only peer" :aria-label="t('admin.settings.sections.basic.refreshInterval')">
                <div class="peer h-6 w-11 rounded-full bg-surface-elevated peer-checked:bg-primary peer-focus-visible:ring-2 peer-focus-visible:ring-primary peer-focus-visible:ring-offset-2 peer-focus-visible:ring-offset-background after:absolute after:left-[2px] after:top-[2px] after:h-5 after:w-5 after:rounded-full after:border after:border-border after:bg-white after:transition-transform after:content-[''] peer-checked:after:translate-x-full peer-checked:after:border-white"></div>
              </label>
            </div>
            <div v-if="enableRefreshInterval" class="px-5 pb-5 pt-0">
              <div class="animate-in slide-in-from-top-2 fade-in duration-200 sm:pl-12">
                <div class="flex items-center gap-3 max-w-xs">
                  <Input type="number" v-model="refreshInterval" :min="minimumRefreshInterval" step="10" class="w-24" />
                  <span class="text-sm text-muted-foreground whitespace-nowrap">{{ t('admin.settings.sections.basic.seconds') }}</span>
                </div>
              </div>
            </div>
          </div>

          <!-- Card 2: Balance Warning -->
          <div class="rounded-2xl border border-border/50 bg-card shadow-sm overflow-hidden">
            <div class="p-5 flex items-start justify-between gap-4">
              <div class="flex items-start gap-3">
                <div class="p-2 bg-amber-500/10 text-amber-500 rounded-xl shrink-0 mt-0.5">
                  <AlertTriangle class="w-5 h-5" />
                </div>
                <div>
                  <h4 class="text-sm font-semibold text-foreground">{{ t('admin.settings.sections.thresholds.balanceWarning') }}</h4>
                  <p class="text-xs text-muted-foreground mt-0.5">{{ t('admin.settings.sections.thresholds.balanceWarningHelp') }}</p>
                  <div v-if="!enableRefreshInterval" class="flex items-center gap-1.5 mt-1.5">
                    <Info class="w-3.5 h-3.5 text-blue-500 shrink-0" />
                    <span class="text-xs text-blue-500">{{ t('admin.settings.requiresRefresh') }}</span>
                  </div>
                </div>
              </div>
              <label class="relative inline-flex items-center cursor-pointer shrink-0 mt-1">
                <input type="checkbox" v-model="enableBalanceWarning" class="sr-only peer" :aria-label="t('admin.settings.sections.thresholds.balanceWarning')">
                <div class="peer h-6 w-11 rounded-full bg-surface-elevated peer-checked:bg-primary peer-focus-visible:ring-2 peer-focus-visible:ring-primary peer-focus-visible:ring-offset-2 peer-focus-visible:ring-offset-background after:absolute after:left-[2px] after:top-[2px] after:h-5 after:w-5 after:rounded-full after:border after:border-border after:bg-white after:transition-transform after:content-[''] peer-checked:after:translate-x-full peer-checked:after:border-white"></div>
              </label>
            </div>
            <p v-if="balanceRecipientsInvalid" class="px-5 pb-4 text-xs text-warning" role="status">{{ t('admin.settings.recipientsInvalid') }}</p>
            <div v-if="enableBalanceWarning" class="px-5 pb-5 pt-0">
              <div class="space-y-4 animate-in slide-in-from-top-2 fade-in duration-200 sm:pl-12">
                <!-- Threshold amount -->
                <div class="grid gap-1.5">
                  <label class="text-xs font-medium text-muted-foreground">{{ t('admin.settings.balanceWarningAmount') }}</label>
                  <div class="relative max-w-xs">
                    <Input type="number" v-model="defaultBalanceThreshold" min="0" step="0.01" />
                  </div>
                </div>

                <!-- Bot selector -->
                <div class="grid gap-1.5">
                  <label class="text-xs font-medium text-muted-foreground">{{ t('admin.settings.notifyBots') }} <span class="text-destructive">*</span></label>
                  <div class="flex flex-wrap gap-2">
                    <button v-for="bot in allBots" :key="'bal-' + bot.id" type="button" :aria-pressed="balanceSelectedBots.includes(bot.id)" @click="toggleBalanceBot(bot.id)" class="flex select-none items-center gap-2 rounded-lg border px-3 py-1.5 transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary" :class="balanceSelectedBots.includes(bot.id) ? 'border-primary bg-primary/10 text-primary' : 'border-border/50 bg-surface/30 hover:bg-surface/50'">
                      <MessageSquare class="w-3.5 h-3.5" />
                      <span class="text-sm">{{ bot.name || t('admin.settings.unnamedBot') }}</span>
                    </button>
                    <div v-if="!hasBots" class="text-sm text-muted-foreground italic py-1">
                      {{ t('admin.settings.noBotsConfigured') }}
                    </div>
                  </div>
                  <p v-if="balanceSelectedBots.length === 0 && hasBots" class="text-xs text-destructive mt-0.5">{{ t('admin.settings.mustSelectBot') }}</p>
                </div>

                <NotificationTemplateEditor
                  v-model="balanceTemplate"
                  v-model:format="balanceTemplateFormat"
                  :variables="balanceTemplateVariables"
                  :preview-values="balancePreviewValues"
                  :placeholder="t('admin.settings.sections.templates.balanceTemplatePlaceholder', { siteName: '{siteName}', balance: '{balance}', threshold: '{threshold}' })"
                />
              </div>
            </div>
          </div>

          <!-- Card 3: Multiplier Change Alert -->
          <div class="rounded-2xl border border-border/50 bg-card shadow-sm overflow-hidden">
            <div class="p-5 flex items-start justify-between gap-4">
              <div class="flex items-start gap-3">
                <div class="p-2 bg-purple-500/10 text-purple-500 rounded-xl shrink-0 mt-0.5">
                  <TrendingUp class="w-5 h-5" />
                </div>
                <div>
                  <h4 class="text-sm font-semibold text-foreground">{{ t('admin.settings.sections.thresholds.multiplierChangeWarning') }}</h4>
                  <p class="text-xs text-muted-foreground mt-0.5">{{ t('admin.settings.sections.thresholds.multiplierChangeWarningHelp') }}</p>
                  <div v-if="!enableRefreshInterval" class="flex items-center gap-1.5 mt-1.5">
                    <Info class="w-3.5 h-3.5 text-blue-500 shrink-0" />
                    <span class="text-xs text-blue-500">{{ t('admin.settings.requiresRefresh') }}</span>
                  </div>
                </div>
              </div>
              <label class="relative inline-flex items-center cursor-pointer shrink-0 mt-1">
                <input type="checkbox" v-model="enableMultiplierAlert" class="sr-only peer" :aria-label="t('admin.settings.sections.thresholds.multiplierChangeWarning')">
                <div class="peer h-6 w-11 rounded-full bg-surface-elevated peer-checked:bg-primary peer-focus-visible:ring-2 peer-focus-visible:ring-primary peer-focus-visible:ring-offset-2 peer-focus-visible:ring-offset-background after:absolute after:left-[2px] after:top-[2px] after:h-5 after:w-5 after:rounded-full after:border after:border-border after:bg-white after:transition-transform after:content-[''] peer-checked:after:translate-x-full peer-checked:after:border-white"></div>
              </label>
            </div>
            <p v-if="multiplierRecipientsInvalid" class="px-5 pb-4 text-xs text-warning" role="status">{{ t('admin.settings.recipientsInvalid') }}</p>
            <div v-if="enableMultiplierAlert" class="px-5 pb-5 pt-0">
              <div class="space-y-4 animate-in slide-in-from-top-2 fade-in duration-200 sm:pl-12">
                <!-- Bot selector -->
                <div class="grid gap-1.5">
                  <label class="text-xs font-medium text-muted-foreground">{{ t('admin.settings.notifyBots') }} <span class="text-destructive">*</span></label>
                  <div class="flex flex-wrap gap-2">
                    <button v-for="bot in allBots" :key="'mul-' + bot.id" type="button" :aria-pressed="multiplierSelectedBots.includes(bot.id)" @click="toggleMultiplierBot(bot.id)" class="flex select-none items-center gap-2 rounded-lg border px-3 py-1.5 transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary" :class="multiplierSelectedBots.includes(bot.id) ? 'border-primary bg-primary/10 text-primary' : 'border-border/50 bg-surface/30 hover:bg-surface/50'">
                      <MessageSquare class="w-3.5 h-3.5" />
                      <span class="text-sm">{{ bot.name || t('admin.settings.unnamedBot') }}</span>
                    </button>
                    <div v-if="!hasBots" class="text-sm text-muted-foreground italic py-1">
                      {{ t('admin.settings.noBotsConfigured') }}
                    </div>
                  </div>
                  <p v-if="multiplierSelectedBots.length === 0 && hasBots" class="text-xs text-destructive mt-0.5">{{ t('admin.settings.mustSelectBot') }}</p>
                </div>

                <NotificationTemplateEditor
                  v-model="multiplierTemplate"
                  v-model:format="multiplierTemplateFormat"
                  :variables="multiplierTemplateVariables"
                  :preview-values="multiplierPreviewValues"
                  :placeholder="t('admin.settings.sections.templates.multiplierTemplatePlaceholder', { siteName: '{siteName}', groupName: '{groupName}', oldRate: '{oldRate}', newRate: '{newRate}' })"
                />

              </div>
            </div>
          </div>

          </fieldset>

          <DailyReportPanel ref="dailyReportPanel" :strategy="savedReportStrategy" :bots="savedReportBots" :bots-loaded="channelsLoaded" :saving="isSavingStrategy" :loading="isLoadingStrategy || isLoadingChannels" @reload="reloadReportSettings" />
        </div>

      <div v-show="activeTab !== 'strategy'">
        <section v-if="activeTab === 'registration' && supportsRegistration && reportScope"
          id="settings-panel-registration" role="tabpanel" aria-labelledby="settings-tab-registration">
          <NewAPIGroupRegistrationSettings :scope="reportScope" :switching="notificationSwitching" />
        </section>

        <!-- ============================================ -->
        <!-- Test Questions Tab                           -->
        <!-- ============================================ -->
        <div v-if="activeTab === 'questions'" id="settings-panel-questions" role="tabpanel" aria-labelledby="settings-tab-questions">
          <TestQuestionsPanel />
        </div>

        <!-- ============================================ -->
        <!-- Channels Tab                                 -->
        <!-- ============================================ -->
        <section v-else-if="activeTab === 'channels'" id="settings-panel-channels" class="w-full overflow-hidden rounded-xl border border-border/50 bg-card shadow-sm" role="tabpanel" aria-labelledby="settings-tab-channels">
          <div class="p-6 border-b border-border/50 bg-surface/30 flex items-center justify-between">
            <div class="flex items-center gap-3">
              <div class="p-2 bg-blue-500/10 text-blue-500 rounded-xl">
                <MessageSquare class="w-5 h-5" />
              </div>
              <div>
                <h3 class="text-lg font-semibold text-foreground">{{ t('admin.settings.sections.channels.title') }}</h3>
                <p class="text-sm text-muted-foreground">{{ t('admin.settings.sections.channels.description') }}</p>
              </div>
            </div>
            <Button :disabled="isSavingChannels || isLoadingChannels || !reportScope || !channelsLoaded || notificationSwitching" @click="saveChannels" class="min-w-[120px]">
              <Loader2 v-if="isSavingChannels" class="h-4 w-4 animate-spin mr-2" />
              <CheckCircle2 v-else-if="showSuccessChannels" class="h-4 w-4 mr-2 text-green-400" />
              <Save v-else class="h-4 w-4 mr-2" />
              {{ showSuccessChannels ? t('admin.settings.saveSuccess') : (isSavingChannels ? t('admin.settings.saving') : t('admin.settings.save')) }}
            </Button>
          </div>
          <div class="p-6 space-y-6">
            <p v-if="isLoadingChannels" class="text-sm text-muted-foreground">{{ t('admin.settings.sections.channels.loading') }}</p>
            <p v-if="errorChannels" class="text-sm text-destructive">{{ t(errorChannels) }}</p>

            <!-- Channels Sub-tabs -->
            <div class="flex overflow-x-auto border-b border-border/30">
              <button
                @click="activeChannelTab = 'telegram'"
                class="shrink-0 px-6 py-3 text-sm font-medium transition-colors border-b-2"
                :class="activeChannelTab === 'telegram' ? 'border-primary text-foreground' : 'border-transparent text-muted-foreground hover:text-foreground'"
              >
                {{ t('admin.settings.sections.channels.telegram') }} ({{ telegramBots.length }})
              </button>
            </div>

            <!-- Telegram -->
            <div v-if="activeChannelTab === 'telegram'" class="space-y-4">
              <div class="flex items-center justify-between">
                <div>
                  <h4 class="font-medium text-foreground">{{ t('admin.settings.sections.channels.telegram') }}</h4>
                  <p class="text-xs text-muted-foreground mt-0.5">{{ t('admin.settings.sections.channels.telegramHelp') }}</p>
                </div>
                <Button variant="secondary" size="sm" class="h-8" :disabled="!reportScope || !channelsLoaded || notificationSwitching" @click="addBot('telegram')">
                  <Plus class="h-3 w-3 mr-1.5" /> {{ t('admin.settings.addTelegramBot') }}
                </Button>
              </div>
              <fieldset :disabled="!reportScope || !channelsLoaded || notificationSwitching" class="grid md:grid-cols-2 gap-4">
                <div v-for="(bot, idx) in telegramBots" :key="bot.id" class="p-4 rounded-xl border border-border/50 bg-surface/20 relative group">
                  <Button variant="ghost" size="sm" class="absolute top-2 right-2 h-8 w-8 p-0 opacity-0 group-hover:opacity-100 transition-opacity text-red-500 hover:bg-red-500/10" @click="removeBot('telegram', idx)">
                    <Trash2 class="h-4 w-4" />
                  </Button>
                  <div class="grid gap-4 pr-10">
                    <div class="grid gap-2">
                      <label class="text-xs font-medium text-muted-foreground">{{ t('admin.settings.botNameLabel') }}</label>
                      <Input v-model="bot.name" :placeholder="t('admin.settings.botNameTelegramPlaceholder')" class="h-8 text-sm" />
                    </div>
                    <div class="grid gap-2">
                      <label class="text-xs font-medium text-muted-foreground">{{ t('admin.settings.sections.channels.botToken') }}</label>
                      <Input type="password" v-model="bot.botToken" placeholder="123456789:ABCdefGHIjklMNOpqrsTUVwxyz" class="h-8 text-sm" />
                    </div>
                    <div class="grid gap-2">
                      <label class="text-xs font-medium text-muted-foreground">{{ t('admin.settings.sections.channels.chatId') }}</label>
                      <Input type="text" v-model="bot.chatId" placeholder="-1001234567890" class="h-8 text-sm" />
                    </div>
                    <div class="grid gap-2">
                      <label class="text-xs font-medium text-muted-foreground">{{ t('admin.settings.sections.channels.proxyUrl') }}</label>
                      <Input type="url" v-model="bot.proxyUrl" :placeholder="t('admin.settings.sections.channels.proxyUrlPlaceholder')" class="h-8 text-sm" />
                      <p class="text-xs text-muted-foreground">{{ t('admin.settings.sections.channels.proxyUrlHelp') }}</p>
                    </div>
                    <div>
                      <Button variant="secondary" size="sm" class="h-8" :disabled="!reportScope || !channelsLoaded || notificationSwitching || testingBotId === bot.id || !bot.botToken || !bot.chatId" @click="testBot('telegram', bot.id)">
                        <Loader2 v-if="testingBotId === bot.id" class="h-3 w-3 animate-spin mr-1.5" />
                        <CheckCircle2 v-else-if="successBotId === bot.id" class="h-3 w-3 mr-1.5 text-green-500" />
                        <Send v-else class="h-3 w-3 mr-1.5 text-muted-foreground" />
                        <span :class="{ 'text-green-500': successBotId === bot.id }">{{ successBotId === bot.id ? t('admin.settings.sections.channels.testConnectionSuccess') : t('admin.settings.sections.channels.testConnection') }}</span>
                      </Button>
                      <p v-if="errorBotId === bot.id" class="mt-2 text-xs text-destructive">{{ t(errorBotMessage) }}</p>
                    </div>
                  </div>
                </div>
              </fieldset>
              <div v-if="telegramBots.length === 0" class="text-center py-6 text-sm text-muted-foreground border border-dashed border-border/50 rounded-xl">
                {{ t('admin.settings.emptyTelegram') }}
              </div>
            </div>

          </div>
        </section>

        <!-- ============================================ -->
        <!-- Email (SMTP) Tab                              -->
        <!-- ============================================ -->
        <div v-else-if="activeTab === 'email'" id="settings-panel-email" class="space-y-6" role="tabpanel" aria-labelledby="settings-tab-email">
        <section class="rounded-2xl border border-border/50 bg-card shadow-sm overflow-hidden w-full">
          <div class="p-6 border-b border-border/50 bg-surface/30 flex items-center justify-between">
            <div class="flex items-center gap-3">
              <div class="p-2 bg-blue-500/10 text-blue-500 rounded-xl">
                <Mail class="w-5 h-5" />
              </div>
              <div>
                <h3 class="text-lg font-semibold text-foreground">{{ t('admin.settings.smtp.title') }}</h3>
                <p class="text-sm text-muted-foreground">{{ t('admin.settings.smtp.description') }}</p>
              </div>
            </div>
            <Button :disabled="isSavingSmtp || isLoadingSmtp || smtpPortInvalid || !reportScope || !smtpBaseline || notificationSwitching" @click="saveSmtp" class="min-w-[120px]">
              <Loader2 v-if="isSavingSmtp" class="h-4 w-4 animate-spin mr-2" />
              <CheckCircle2 v-else-if="showSuccessSmtp" class="h-4 w-4 mr-2 text-green-400" />
              <Save v-else class="h-4 w-4 mr-2" />
              {{ showSuccessSmtp ? t('admin.settings.smtp.saveSuccess') : (isSavingSmtp ? t('admin.settings.saving') : t('admin.settings.save')) }}
            </Button>
          </div>
          <div class="p-6 space-y-5">
            <p v-if="isLoadingSmtp" class="text-sm text-muted-foreground">{{ t('admin.settings.sections.channels.loading') }}</p>
            <p v-if="errorSmtp" class="rounded-xl border border-destructive/30 bg-destructive/10 px-4 py-3 text-sm text-destructive">{{ t(errorSmtp) }}</p>
            <p v-if="errorSmtp && !smtpBaseline" class="text-sm text-muted-foreground">邮件设置尚未读取，请刷新页面重新读取；读取成功后才能编辑、保存或测试，不会修改主站。</p>

            <fieldset :disabled="!reportScope || !smtpBaseline || notificationSwitching" class="grid md:grid-cols-2 gap-4">
              <div class="grid gap-2">
                <label for="smtp-host" class="text-xs font-medium text-muted-foreground">{{ t('admin.settings.smtp.host') }}</label>
                <Input id="smtp-host" v-model="smtpHost" placeholder="smtp.example.com" class="h-9 text-sm" />
              </div>
              <div class="grid gap-2">
                <label for="smtp-port" class="text-xs font-medium text-muted-foreground">{{ t('admin.settings.smtp.port') }}</label>
                <Input
                  id="smtp-port"
                  type="number"
                  v-model="smtpPort"
                  placeholder="587"
                  class="h-9 text-sm"
                  :class="{ 'border-destructive focus:border-destructive': smtpPortInvalid }"
                />
                <p v-if="smtpPortInvalid" class="text-xs text-destructive">{{ t('admin.settings.smtp.errors.invalidPort') }}</p>
              </div>
              <div class="grid gap-2">
                <label for="smtp-tls-mode" class="text-xs font-medium text-muted-foreground">{{ t('admin.settings.smtp.tlsMode') }}</label>
                <select
                  id="smtp-tls-mode"
                  v-model="smtpTlsMode"
                  class="flex h-9 w-full rounded-lg border border-input bg-background px-3 text-sm ring-offset-background focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-2"
                >
                  <option value="starttls">{{ t('admin.settings.smtp.tlsStarttls') }}</option>
                  <option value="implicit">{{ t('admin.settings.smtp.tlsImplicit') }}</option>
                </select>
              </div>
              <div class="grid gap-2">
                <label for="smtp-username" class="text-xs font-medium text-muted-foreground">{{ t('admin.settings.smtp.username') }}</label>
                <Input id="smtp-username" v-model="smtpUsername" class="h-9 text-sm" />
              </div>
              <div class="grid gap-2">
                <label for="smtp-password" class="text-xs font-medium text-muted-foreground flex items-center gap-2">
                  {{ t('admin.settings.smtp.password') }}
                  <span
                    class="text-[11px] font-normal px-1.5 py-0.5 rounded"
                    :class="smtpPasswordConfigured ? 'bg-green-500/10 text-green-500' : 'bg-surface-elevated text-muted-foreground'"
                  >
                    {{ smtpPasswordConfigured ? t('admin.settings.smtp.passwordConfigured') : t('admin.settings.smtp.passwordNotConfigured') }}
                  </span>
                </label>
                <Input
                  id="smtp-password"
                  type="password"
                  v-model="smtpPassword"
                  :placeholder="smtpPasswordConfigured ? t('admin.settings.smtp.passwordKeepPlaceholder') : t('admin.settings.smtp.passwordNewPlaceholder')"
                  class="h-9 text-sm"
                />
              </div>
              <div class="grid gap-2">
                <label for="smtp-from-email" class="text-xs font-medium text-muted-foreground">{{ t('admin.settings.smtp.fromEmail') }}</label>
                <Input id="smtp-from-email" type="email" v-model="smtpFromEmail" class="h-9 text-sm" />
              </div>
              <div class="grid gap-2">
                <label for="smtp-from-name" class="text-xs font-medium text-muted-foreground">{{ t('admin.settings.smtp.fromName') }}</label>
                <Input id="smtp-from-name" v-model="smtpFromName" class="h-9 text-sm" />
              </div>
            </fieldset>

            <fieldset :disabled="!reportScope || !smtpBaseline || notificationSwitching" class="border-t border-border/40 pt-5 space-y-3">
              <div class="grid gap-2 max-w-sm">
                <label for="smtp-test-recipient" class="text-xs font-medium text-muted-foreground">{{ t('admin.settings.smtp.testRecipient') }}</label>
                <Input id="smtp-test-recipient" type="email" v-model="smtpTestRecipient" class="h-9 text-sm" />
              </div>
              <div class="flex items-center gap-3">
                <Button
                  variant="secondary"
                  :disabled="isTestingSmtp || smtpDirty || !smtpTestRecipient.trim() || !reportScope || !smtpBaseline || notificationSwitching"
                  @click="testSmtp"
                >
                  <Loader2 v-if="isTestingSmtp" class="h-4 w-4 animate-spin mr-2" />
                  <CheckCircle2 v-else-if="successSmtpTest" class="h-4 w-4 mr-2 text-green-400" />
                  <Send v-else class="h-4 w-4 mr-2" />
                  {{ successSmtpTest ? t('admin.settings.smtp.testEmailSuccess') : t('admin.settings.smtp.testEmail') }}
                </Button>
                <p v-if="smtpDirty" class="text-xs text-amber-500 flex items-center gap-1.5">
                  <Info class="w-3.5 h-3.5" />
                  {{ t('admin.settings.smtp.dirtyBeforeTest') }}
                </p>
              </div>
              <p v-if="errorSmtpTest" class="text-xs text-destructive">{{ t(errorSmtpTest) }}</p>
            </fieldset>
          </div>
        </section>
        <EmailTemplatesPanel v-if="reportScope && !notificationSwitching" :key="JSON.stringify([reportScope.workspaceAdminAccountId, reportScope.workspaceCreatedAt])" />
        </div>

        <!-- ============================================ -->
        <!-- System Upgrade Tab                           -->
        <!-- ============================================ -->
        <div v-else-if="activeTab === 'system'" id="settings-panel-system" class="space-y-4" role="tabpanel" aria-labelledby="settings-tab-system">
          <section class="w-full overflow-hidden rounded-xl border border-border/50 bg-card shadow-sm">
            <div class="space-y-2 p-6">
              <h3 class="text-lg font-semibold text-foreground">{{ t('admin.settings.credentials.title') }}</h3>
              <p v-if="credentialsStatusError" class="text-sm text-destructive" role="alert">{{ credentialsStatusError }}</p>
              <p v-else-if="credentialsStatus" class="text-sm text-muted-foreground">{{ credentialsStatus.message }}</p>
              <p v-else class="text-sm text-muted-foreground">{{ t('admin.settings.credentials.loading') }}</p>
            </div>
          </section>
          <section class="w-full overflow-hidden rounded-xl border border-border/50 bg-card shadow-sm">
            <div class="flex flex-col gap-5 p-6 sm:flex-row sm:items-center sm:justify-between">
              <div class="flex min-w-0 items-center gap-3">
                <div class="rounded-lg bg-blue-500/10 p-2 text-blue-500">
                  <ServerCog class="h-5 w-5" />
                </div>
                <div class="min-w-0">
                  <h3 class="text-lg font-semibold text-foreground">{{ t('admin.settings.upgrade.title') }}</h3>
                  <div class="mt-1 flex items-center gap-2 text-sm text-muted-foreground">
                    <span
                      class="h-2 w-2 rounded-full"
                      :class="isUpgradeBusy ? 'animate-pulse bg-blue-500' : (upgradeStatus.state === 'failed' ? 'bg-destructive' : (upgradeStatus.state === 'succeeded' ? 'bg-green-500' : 'bg-muted-foreground/50'))"
                    ></span>
                    <span>{{ t('admin.settings.upgrade.statusLabel') }}：{{ t(upgradeStatusKey) }}</span>
                    <button
                      v-if="upgradeStatus.state === 'failed'"
                      type="button"
                      class="rounded text-xs font-medium text-primary hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary"
                      @click="showUpgradeFailure(t('admin.settings.upgrade.failedMessage'), upgradeStatus.output)"
                    >
                      {{ t('admin.settings.upgrade.viewFailure') }}
                    </button>
                  </div>
                  <div v-if="versionInfo" class="mt-0.5 text-xs text-muted-foreground/60">
                    {{ t('admin.settings.upgrade.currentVersion') }}：{{ versionInfo.version }}
                  </div>
                  <div v-if="versionInfo?.newVersion" class="mt-0.5 text-xs font-medium text-primary" data-testid="settings-new-version">
                    {{ t('admin.settings.upgrade.newVersion') }}：{{ versionInfo.newVersion }}
                  </div>
                </div>
              </div>
              <Button class="min-w-[156px]" :disabled="isUpgradeBusy || isRestartBusy || isRollbackBusy" @click="startUpgrade">
                <Loader2 v-if="isUpgradeBusy" class="mr-2 h-4 w-4 animate-spin" />
                <RefreshCw v-else class="mr-2 h-4 w-4" />
                {{ isUpgradeBusy ? t('admin.settings.upgrade.running') : t('admin.settings.upgrade.action') }}
              </Button>
            </div>
            <div class="flex items-start justify-between gap-4 border-t border-border/50 px-6 py-4" data-testid="settings-auto-upgrade">
              <div class="min-w-0">
                <p class="text-sm font-medium text-foreground">{{ t('admin.settings.upgrade.auto.label') }}</p>
                <p class="mt-0.5 text-xs leading-5 text-muted-foreground">{{ t('admin.settings.upgrade.auto.help') }}</p>
                <p v-if="isNewVersionAttempted" class="mt-1 text-xs leading-5 text-amber-600 dark:text-amber-400" data-testid="settings-auto-upgrade-attempted">
                  {{ t('admin.settings.upgrade.auto.attempted', { version: versionInfo?.newVersion ?? '' }) }}
                </p>
                <p v-if="autoUpgradeError" class="mt-1 text-xs leading-5 text-destructive" role="alert">{{ autoUpgradeError }}</p>
              </div>
              <button
                type="button"
                role="switch"
                :aria-checked="autoUpgrade?.enabled ?? false"
                :aria-label="t('admin.settings.upgrade.auto.label')"
                :disabled="!autoUpgrade || isSavingAutoUpgrade"
                class="relative inline-flex h-6 w-11 shrink-0 rounded-full border-2 border-transparent transition-colors duration-200 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary/50 disabled:cursor-not-allowed disabled:opacity-50"
                :class="autoUpgrade?.enabled ? 'bg-primary' : 'bg-muted-foreground/40'"
                @click="toggleAutoUpgrade"
              >
                <span
                  class="pointer-events-none inline-block h-5 w-5 transform rounded-full bg-white shadow-sm transition duration-200"
                  :class="autoUpgrade?.enabled ? 'translate-x-5' : 'translate-x-0'"
                />
              </button>
            </div>
          </section>

          <section class="w-full overflow-hidden rounded-xl border border-border/50 bg-card shadow-sm">
            <div class="flex flex-col gap-5 p-6 sm:flex-row sm:items-center sm:justify-between">
              <div class="flex min-w-0 items-center gap-3">
                <div class="rounded-lg bg-amber-500/10 p-2 text-amber-500">
                  <RotateCcw class="h-5 w-5" />
                </div>
                <div class="min-w-0">
                  <h3 class="text-lg font-semibold text-foreground">{{ t('admin.settings.rollback.title') }}</h3>
                  <div class="mt-1 flex items-center gap-2 text-sm text-muted-foreground">
                    <span
                      class="h-2 w-2 rounded-full"
                      :class="isRollbackBusy ? 'animate-pulse bg-amber-500' : (rollbackStatus.state === 'failed' ? 'bg-destructive' : (rollbackStatus.state === 'succeeded' ? 'bg-green-500' : 'bg-muted-foreground/50'))"
                    ></span>
                    <span>{{ t('admin.settings.rollback.statusLabel') }}：{{ t(rollbackStatusKey) }}</span>
                  </div>
                  <div class="mt-0.5 text-xs text-muted-foreground/60">
                    {{ t('admin.settings.rollback.pointLabel') }}：{{ rollbackPointLabel }}
                  </div>
                </div>
              </div>
              <Button
                variant="secondary"
                class="min-w-[156px]"
                :disabled="isRollbackBusy || isUpgradeBusy || isRestartBusy || !hasRollbackPoint"
                @click="requestRollback"
              >
                <Loader2 v-if="isRollbackBusy" class="mr-2 h-4 w-4 animate-spin" />
                <RotateCcw v-else class="mr-2 h-4 w-4" />
                {{ isRollbackBusy ? t('admin.settings.rollback.running') : t('admin.settings.rollback.action') }}
              </Button>
            </div>
          </section>

          <section class="w-full overflow-hidden rounded-xl border border-border/50 bg-card shadow-sm">
            <div class="flex flex-col gap-5 p-6 sm:flex-row sm:items-center sm:justify-between">
              <div class="flex min-w-0 items-center gap-3">
                <div class="rounded-lg bg-blue-500/10 p-2 text-blue-500">
                  <Power class="h-5 w-5" />
                </div>
                <div class="min-w-0">
                  <h3 class="text-lg font-semibold text-foreground">{{ t('admin.settings.restart.title') }}</h3>
                  <div class="mt-1 flex items-center gap-2 text-sm text-muted-foreground">
                    <span
                      class="h-2 w-2 rounded-full"
                      :class="isRestartBusy ? 'animate-pulse bg-blue-500' : (restartStatus.state === 'failed' ? 'bg-destructive' : (restartStatus.state === 'succeeded' ? 'bg-green-500' : 'bg-muted-foreground/50'))"
                    ></span>
                    <span>{{ t('admin.settings.restart.statusLabel') }}：{{ t(restartStatusKey) }}</span>
                  </div>
                </div>
              </div>
              <Button class="min-w-[156px]" :disabled="isRestartBusy || isUpgradeBusy || isRollbackBusy" @click="openRestartConfirm">
                <Loader2 v-if="isRestartBusy" class="mr-2 h-4 w-4 animate-spin" />
                <Power v-else class="mr-2 h-4 w-4" />
                {{ isRestartBusy ? t('admin.settings.restart.running') : t('admin.settings.restart.action') }}
              </Button>
            </div>
          </section>
        </div>
      </div>
    </div>

    <Teleport to="body">
      <div v-if="isRestartConfirmOpen" class="fixed inset-0 z-[180] flex items-center justify-center p-4">
        <div class="absolute inset-0 bg-background/80 backdrop-blur-sm"></div>
        <div
          class="relative z-10 w-full max-w-lg overflow-hidden rounded-xl border border-border/60 bg-card shadow-2xl"
          role="alertdialog"
          aria-modal="true"
          aria-labelledby="restart-confirm-title"
        >
          <div class="flex items-start gap-3 border-b border-border/50 px-5 py-4">
            <div class="rounded-lg bg-destructive/10 p-2 text-destructive">
              <AlertTriangle class="h-5 w-5" />
            </div>
            <h3 id="restart-confirm-title" class="pt-1 text-base font-semibold text-foreground">
              {{ t('admin.settings.restart.confirmTitle') }}
            </h3>
          </div>
          <div class="space-y-5 px-5 py-5">
            <p class="text-sm leading-6 text-muted-foreground">{{ t('admin.settings.restart.confirmMessage') }}</p>
            <div class="flex flex-col-reverse gap-2 sm:flex-row sm:justify-end">
              <Button variant="secondary" :disabled="isStartingRestart" @click="closeRestartConfirm">
                {{ t('admin.settings.restart.cancel') }}
              </Button>
              <Button :disabled="isStartingRestart" @click="startRestart">
                <Loader2 v-if="isStartingRestart" class="mr-2 h-4 w-4 animate-spin" />
                <Power v-else class="mr-2 h-4 w-4" />
                {{ t('admin.settings.restart.confirm') }}
              </Button>
            </div>
          </div>
        </div>
      </div>
    </Teleport>

    <Teleport to="body">
      <div v-if="isRollbackConfirmOpen" class="fixed inset-0 z-[180] flex items-center justify-center p-4">
        <div class="absolute inset-0 bg-background/80 backdrop-blur-sm"></div>
        <div
          class="relative z-10 w-full max-w-lg overflow-hidden rounded-xl border border-border/60 bg-card shadow-2xl"
          role="alertdialog"
          aria-modal="true"
          aria-labelledby="rollback-confirm-title"
        >
          <div class="flex items-start gap-3 border-b border-border/50 px-5 py-4">
            <div class="rounded-lg bg-amber-500/10 p-2 text-amber-500">
              <AlertTriangle class="h-5 w-5" />
            </div>
            <h3 id="rollback-confirm-title" class="pt-1 text-base font-semibold text-foreground">
              {{ t('admin.settings.rollback.confirmTitle') }}
            </h3>
          </div>
          <div class="space-y-5 px-5 py-5">
            <p class="text-sm leading-6 text-muted-foreground">{{ t('admin.settings.rollback.confirmMessage') }}</p>
            <div class="rounded-lg border border-border/50 bg-muted/30 px-3 py-2 text-xs leading-5 text-muted-foreground">
              {{ t('admin.settings.rollback.confirmTarget') }}：{{ rollbackPointLabel }}
            </div>
            <p class="text-xs leading-5 text-muted-foreground/80">{{ t('admin.settings.rollback.confirmDatabaseNote') }}</p>
            <div class="flex flex-col-reverse gap-2 sm:flex-row sm:justify-end">
              <Button variant="secondary" :disabled="isStartingRollback" @click="isRollbackConfirmOpen = false">
                {{ t('admin.settings.rollback.cancel') }}
              </Button>
              <Button :disabled="isStartingRollback" @click="confirmRollback">
                <Loader2 v-if="isStartingRollback" class="mr-2 h-4 w-4 animate-spin" />
                <RotateCcw v-else class="mr-2 h-4 w-4" />
                {{ t('admin.settings.rollback.confirm') }}
              </Button>
            </div>
          </div>
        </div>
      </div>
    </Teleport>

    <Teleport to="body">
      <div v-if="upgradeResult" class="fixed inset-0 z-[180] flex items-center justify-center p-4">
        <div class="absolute inset-0 bg-background/80 backdrop-blur-sm"></div>
        <div class="relative z-10 w-full max-w-lg overflow-hidden rounded-xl border border-border/60 bg-card shadow-2xl" role="dialog" aria-modal="true">
          <div class="flex items-start justify-between gap-4 border-b border-border/50 px-5 py-4">
            <div class="flex min-w-0 items-center gap-3">
              <div
                class="rounded-lg p-2"
                :class="upgradeResult.state === 'succeeded' ? 'bg-green-500/10 text-green-500' : 'bg-destructive/10 text-destructive'"
              >
                <CheckCircle2 v-if="upgradeResult.state === 'succeeded'" class="h-5 w-5" />
                <AlertTriangle v-else class="h-5 w-5" />
              </div>
              <h3 class="text-base font-semibold text-foreground">
                {{ upgradeResult.state === 'succeeded' ? t('admin.settings.upgrade.successTitle') : t('admin.settings.upgrade.failedTitle') }}
              </h3>
            </div>
            <button
              type="button"
              class="rounded-md p-1 text-muted-foreground transition-colors hover:bg-surface-elevated hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary"
              :aria-label="t('admin.settings.upgrade.close')"
              @click="closeUpgradeResult"
            >
              <X class="h-5 w-5" />
            </button>
          </div>
          <div class="space-y-4 px-5 py-5">
            <p class="text-sm leading-6 text-muted-foreground">{{ upgradeResult.message }}</p>
            <pre v-if="upgradeResult.output" class="max-h-64 overflow-auto whitespace-pre-wrap break-words rounded-lg border border-destructive/20 bg-destructive/5 p-3 text-xs leading-5 text-foreground">{{ upgradeResult.output }}</pre>
            <div class="flex justify-end">
              <Button @click="closeUpgradeResult">
                {{ upgradeResult.state === 'succeeded' ? t('admin.settings.upgrade.reload') : t('admin.settings.upgrade.close') }}
              </Button>
            </div>
          </div>
        </div>
      </div>
    </Teleport>

    <Teleport to="body">
      <div v-if="restartResult" class="fixed inset-0 z-[180] flex items-center justify-center p-4">
        <div class="absolute inset-0 bg-background/80 backdrop-blur-sm"></div>
        <div class="relative z-10 w-full max-w-lg overflow-hidden rounded-xl border border-border/60 bg-card shadow-2xl" role="dialog" aria-modal="true">
          <div class="flex items-start justify-between gap-4 border-b border-border/50 px-5 py-4">
            <div class="flex min-w-0 items-center gap-3">
              <div
                class="rounded-lg p-2"
                :class="restartResult.state === 'succeeded' ? 'bg-green-500/10 text-green-500' : 'bg-destructive/10 text-destructive'"
              >
                <CheckCircle2 v-if="restartResult.state === 'succeeded'" class="h-5 w-5" />
                <AlertTriangle v-else class="h-5 w-5" />
              </div>
              <h3 class="text-base font-semibold text-foreground">
                {{ restartResult.state === 'succeeded' ? t('admin.settings.restart.successTitle') : t('admin.settings.restart.failedTitle') }}
              </h3>
            </div>
            <button
              type="button"
              class="rounded-md p-1 text-muted-foreground transition-colors hover:bg-surface-elevated hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary"
              :aria-label="t('admin.settings.restart.close')"
              @click="closeRestartResult"
            >
              <X class="h-5 w-5" />
            </button>
          </div>
          <div class="space-y-4 px-5 py-5">
            <p class="text-sm leading-6 text-muted-foreground">{{ restartResult.message }}</p>
            <pre v-if="restartResult.output" class="max-h-64 overflow-auto whitespace-pre-wrap break-words rounded-lg border border-destructive/20 bg-destructive/5 p-3 text-xs leading-5 text-foreground">{{ restartResult.output }}</pre>
            <div class="flex justify-end">
              <Button @click="closeRestartResult">
                {{ restartResult.state === 'succeeded' ? t('admin.settings.restart.reload') : t('admin.settings.restart.close') }}
              </Button>
            </div>
          </div>
        </div>
      </div>
    </Teleport>

    <Teleport to="body">
      <div v-if="rollbackResult" class="fixed inset-0 z-[180] flex items-center justify-center p-4">
        <div class="absolute inset-0 bg-background/80 backdrop-blur-sm"></div>
        <div class="relative z-10 w-full max-w-lg overflow-hidden rounded-xl border border-border/60 bg-card shadow-2xl" role="dialog" aria-modal="true">
          <div class="flex items-start justify-between gap-4 border-b border-border/50 px-5 py-4">
            <div class="flex min-w-0 items-center gap-3">
              <div
                class="rounded-lg p-2"
                :class="rollbackResult.state === 'succeeded' ? 'bg-green-500/10 text-green-500' : 'bg-destructive/10 text-destructive'"
              >
                <CheckCircle2 v-if="rollbackResult.state === 'succeeded'" class="h-5 w-5" />
                <AlertTriangle v-else class="h-5 w-5" />
              </div>
              <h3 class="text-base font-semibold text-foreground">
                {{ rollbackResult.state === 'succeeded' ? t('admin.settings.rollback.successTitle') : t('admin.settings.rollback.failedTitle') }}
              </h3>
            </div>
            <button
              type="button"
              class="rounded-md p-1 text-muted-foreground transition-colors hover:bg-surface-elevated hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary"
              :aria-label="t('admin.settings.rollback.close')"
              @click="closeRollbackResult"
            >
              <X class="h-5 w-5" />
            </button>
          </div>
          <div class="space-y-4 px-5 py-5">
            <p class="text-sm leading-6 text-muted-foreground">{{ rollbackResult.message }}</p>
            <pre v-if="rollbackResult.output" class="max-h-64 overflow-auto whitespace-pre-wrap break-words rounded-lg border border-destructive/20 bg-destructive/5 p-3 text-xs leading-5 text-foreground">{{ rollbackResult.output }}</pre>
            <div class="flex justify-end">
              <Button @click="closeRollbackResult">
                {{ rollbackResult.state === 'succeeded' ? t('admin.settings.rollback.reload') : t('admin.settings.rollback.close') }}
              </Button>
            </div>
          </div>
        </div>
      </div>
    </Teleport>
  </div>
</template>
