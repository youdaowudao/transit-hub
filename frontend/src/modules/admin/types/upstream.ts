import type { GroupCatalogFields } from '../utils/groupCatalog'

export type UpstreamPlatform = 'auto' | 'newapi' | 'sub2api'

export type ResolvedUpstreamPlatform = Exclude<UpstreamPlatform, 'auto'>

export type UpstreamStatus = 'connecting' | 'syncing' | 'connected' | 'error'

export type UpstreamAuthMode = 'password' | 'token' | 'user_key'

// Only explicit creation can skip upstream verification; edits use the existing form.
export interface CreateUpstreamSiteOptions {
  forceSave?: boolean
}

export interface UpstreamSiteForm {
  confirmDomainMigration?: boolean
  videoSite?: boolean
  name: string
  siteUrl: string
  websiteUrl?: string
  apiUrl?: string
  platform: UpstreamPlatform
  authMode: UpstreamAuthMode
  account: string
  password: string
  accessToken: string
  refreshToken: string
  tokenType: string
  userId: string
  rechargeRate: number
  remark: string
}

export interface UpstreamMetricValue {
  value: number | null
  display: string
}

export interface UpstreamGroupInfo extends GroupCatalogFields {
  id: string
  name: string
  platform: string | null
  multiplier: number | null
  // 后端按站点充值倍率换算后的核算金额今日累计成本；null 表示暂时没有可靠样本。
  todayCost?: number | null
  costMode?: 'exact' | 'retained' | 'unknown' | string
  costSource?: string
  costReason?: string
  costComplete?: boolean
  costObservedAt?: string | null
  siteReportedCost?: number | null
  groupAttributedCost?: number | null
  unattributedCost?: number | null
  multiplierDisplay: string
  multiplierMode?: 'fixed' | 'auto' | 'unknown' | string
  // 以下字段为 sub2api 专属倍率展示新增的可选字段：旧后端/旧缓存数据没有这些字段时，
  // 前端保持原来的单倍率展示。multiplier/multiplierDisplay 始终是最终生效倍率。
  defaultMultiplier?: number | null
  defaultMultiplierDisplay?: string
  dedicatedMultiplier?: number | null
  dedicatedMultiplierDisplay?: string
  hasDedicatedMultiplier?: boolean
}

export interface DisplayCurrency {
  mode?: 'USD' | 'CNY' | 'CUSTOM' | 'TOKENS'
  rate?: number
  symbol?: string
  attemptedAt: number
  verifiedAt?: number
  error?: string
}

export interface UpstreamMetrics {
  displayCurrency?: DisplayCurrency
  balance: UpstreamMetricValue
  todayConsume: UpstreamMetricValue
  todayNetConsume?: { date: string; checkedAt?: number; gross?: number | null; value?: number | null; error?: string }
  totalConsume?: UpstreamMetricValue
  todayConsumeDate?: string
 todayConsumeTimezone?: string
 todayConsumeErrorDetail?: string
  todayConsumeAt?: string
  todayConsumeStatus?: 'ok' | 'unreadable'
  todayConsumeErrorKey?: string
  todayConsumeUpstreamCode?: string
  todayConsumeHTTPStatus?: number
  todayConsumeFailedAt?: string
  historyRecharge: UpstreamMetricValue
  // New API 有效订阅中最近的到期时间；订阅剩余额度已合并进 balance。
  subscriptionExpireAt?: string
  group: UpstreamGroupInfo
  groups: UpstreamGroupInfo[]
  rateNoticeObservation?: { confirmed: boolean; observedAt: string; reason?: string }
}

export interface UpstreamSiteConsumption {
  balance: UpstreamMetricValue
  rechargeRate: number
}

export interface UpstreamSiteOption {
  id: string
  name: string
  baseUrl?: string
  websiteUrl?: string
  consumption?: UpstreamSiteConsumption
}

export interface NewApiSession {
  platform: 'newapi'
  baseUrl: string
}

export interface Sub2ApiSession {
  platform: 'sub2api'
  baseUrl: string
  accessToken: string
  refreshToken: string | null
  tokenType: string
  expiresAt: number | null
}

export type UpstreamSession = NewApiSession | Sub2ApiSession

export type PriceAdapter = "auto" | "off" | "newapi_pricing" | "sub_model_plaza"

export interface SiteSettings {
  priceAdapter?: PriceAdapter
  balanceThreshold: number | null
  videoSite?: boolean
}

export interface GroupRatesWarning {
  message: string
  detail: string
  next: string
}

export interface SiteSyncRetry {
  phase: 'waiting' | 'running' | 'exhausted' | 'stopped'
  attempted: number
  errorKey?: string
  errorDetail?: string
}

export interface UpstreamSite {
  id: string
  name: string
  baseUrl: string
  websiteUrl?: string
  apiUrl?: string
  platform: ResolvedUpstreamPlatform
  requestedPlatform: UpstreamPlatform
  authMode?: UpstreamAuthMode
  account: string
  rechargeRate: number
  enabled: boolean
  /** 置顶只影响上游站点页排列顺序；旧数据没有此字段时视为未置顶。 */
  pinned?: boolean
  remark: string
  logo: string
  logoBg: string
  status: UpstreamStatus
  errorKey: string | null
  metrics: UpstreamMetrics
  settings: SiteSettings
  session?: UpstreamSession | null
  lastSyncedAt: number | null
  groupRatesWarning?: GroupRatesWarning
  syncRetry?: SiteSyncRetry
}

export type UpstreamSiteResponse = Omit<UpstreamSite, 'session' | 'logo' | 'logoBg' | 'enabled'> & { enabled?: boolean }

export interface UpstreamLoginResult {
  platform: ResolvedUpstreamPlatform
  baseUrl: string
  session: UpstreamSession
  metrics: UpstreamMetrics
}

export interface SyncStreamEvent {
  event: 'syncing' | 'done' | 'error' | 'complete'
  siteId: string
  site?: UpstreamSiteResponse
  errorKey?: string
 errorDetail?: string
}

export type SiteSyncPhase = 'idle' | 'syncing' | 'done' | 'error'

export interface SiteSyncState {
  phase: SiteSyncPhase
  errorKey?: string
 errorDetail?: string
}

export interface UpstreamFailureAttempt {
  platform?: ResolvedUpstreamPlatform
  errorKey?: string
 errorDetail?: string
  stage?: 'login' | 'refresh' | 'verify' | 'metrics' | 'save' | 'check'
  httpStatus?: number
  upstreamMessage?: string
}

export interface UpstreamFailure extends UpstreamFailureAttempt {
  step?: string
  reason?: string
  result?: string
  next?: string
  attempts?: UpstreamFailureAttempt[]
  fields?: string[]
}

export interface SiteRemovalIssue {
  resource: 'main_account' | 'upstream_key' | 'local'
  resourceId: string
  reason: string
  result: string
  next: string
}

export interface SiteRemovalResult {
  success: boolean
  remoteIssues: SiteRemovalIssue[]
  deletedAccounts: number
  deletedKeys: number
}
