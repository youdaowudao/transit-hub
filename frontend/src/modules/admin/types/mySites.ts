export interface MySiteGroupRef {
  siteId: string
  groupName: string
}

export type AutoPricingSource = 'primary_upstream' | 'lowest_upstream' | 'highest_upstream' | 'average_upstream'
export type AutoPricingStrategy = 'fixed' | 'percentage'
export type AutoPricingRunStatus = 'applied' | 'skipped' | 'threshold_exceeded' | 'failed'
export type AutoPricingRunTrigger = 'after_sync' | 'manual' | 'connection_cleanup'

export interface AutoPricingRunResult {
  status?: AutoPricingRunStatus
  reason?: string
  trigger?: AutoPricingRunTrigger | string
  ranAt?: string
  oldReference?: number | null
  newReference?: number | null
  targetMultiplier?: number | null
  oldOwnMultiplier?: number | null
  newOwnMultiplier?: number | null
}

export interface MySiteMapping {
  ownGroup: string
  upstreamTargets: MySiteGroupRef[]
  enableAutoPricing?: boolean
  autoPricingSource?: AutoPricingSource
  primaryUpstreamSiteId?: string
  primaryUpstreamGroupName?: string
  autoPricingStrategy?: AutoPricingStrategy
  fixedIncrease?: number
  percentageIncrease?: number
  adjustThresholdPercent?: number
  minMultiplier?: number | null
  maxMultiplier?: number | null
  enableAutoPricingNotify?: boolean
  autoPricingNotifyBotIds?: string[]
  autoPricingNotifyRecipientsInvalid?: boolean
  autoPricingNotifyRecipientsUnavailable?: boolean
  autoPricingNotifyTemplate?: string
  lastAutoPricingRun?: AutoPricingRunResult | null
}

export interface RunAutoPricingRequest {
  ownGroup: string
}

export interface RunAutoPricingResponse {
  result: AutoPricingRunResult
  mapping: MySiteMapping
}

export interface MySiteStatus {
  authenticated: boolean
  baseUrl?: string
  email?: string
  mappings?: MySiteMapping[]
}

export interface MySiteMappingOptionsResponse {
  storedOwnGroupNames?: string[]
  ownGroups: MySiteMappingOwnGroupOption[]
  mappings: MySiteMapping[]
  staleOwnGroups?: string[]
  staleTargets?: MySiteGroupRef[]
  connectionCapabilities?: ConnectionCapabilities
}

export interface ConnectionCapabilities {
  mode: 'account' | 'channel' | string
  requiresGroupType: boolean
  requiresChannelType: boolean
  channelTypes?: NewAPIChannelType[]
  suggestedChannelTypeByGroup?: Record<string, number>
}

export interface MySiteUpstreamTargetOption extends MySiteGroupRef {
  siteName: string
  platform: string
  multiplier: number | null
  multiplierMode?: string
  stale: boolean
}

export interface MySiteMappingOwnGroupOption {
  id: string
  siteName: string
  groupName: string
  multiplier: number
  platform: string
  status: string
  isExclusive: boolean
  subscriptionType: string
}

export interface RealConnectRequest {
  upstreamSiteId: string
  upstreamGroupId: string
  upstreamGroupName: string
  groupType: string
  channelType?: number
  ownGroupIds: string[]
  addToPricingMapping?: boolean
  operationId?: string
  accountSettings?: ImportAccountSettings
  upstreamKeyId?: string
  adminGroupId?: string
  adminResourceId?: string
  replaceAdminCredential?: boolean
}

export interface ImportAccountSettings {
  priorityMode: 'automatic' | 'manual'
  priority: number
  concurrency: number
  passthrough: boolean
  poolMode: boolean
  upstreamBillingProbeEnabled: boolean
}

export type ImportStage = 'validation' | 'upstream_key' | 'model_sync' | 'account_create' | 'configuration_check' | 'persistence'
export type ImportCleanup = 'not_needed' | 'confirmed' | 'retained' | 'pending'

export interface ImportDiagnostic {
  stage: ImportStage | 'account_cleanup' | 'key_cleanup' | 'newapi_group_registration'
  target: 'main' | 'upstream' | 'local'
  message: string
  reason?: string
  httpStatus?: number
  detail?: string
}

export interface ImportFailure {
  message: string
  stage: ImportStage
  cleanup: ImportCleanup
  retryAllowed: boolean
  adminResourceId?: string
  upstreamKeyId?: string
  upstreamResourceName?: string
  reason?: string
  groupId?: string
  groupName?: string
  diagnostics?: ImportDiagnostic[]
  diagnosticsUnavailable?: boolean
}

export interface ImportConfiguration {
  observation: 'creation' | 'current'
  adminAccountId: string
  name: string
  platform: string
  priority: number
  concurrency: number
  passthrough: boolean
  poolMode: boolean
  upstreamBillingProbeEnabled: boolean
  ownGroups: { id: string; name: string }[]
  modelState: 'synced' | 'not_synced' | 'not_required' | 'current_whitelist' | 'current_unrestricted'
  models: string[]
}

export interface NewAPIChannelType {
  id: number
  name: string
}

export const NEW_API_CHANNEL_TYPES: NewAPIChannelType[] = [
  { id: 1, name: 'OpenAI' },
  { id: 2, name: 'Midjourney' },
  { id: 3, name: 'Azure' },
  { id: 4, name: 'Ollama' },
  { id: 5, name: 'MidjourneyPlus' },
  { id: 6, name: 'OpenAIMax' },
  { id: 7, name: 'OhMyGPT' },
  { id: 8, name: 'Custom' },
  { id: 9, name: 'AILS' },
  { id: 10, name: 'AIProxy' },
  { id: 11, name: 'PaLM' },
  { id: 12, name: 'API2GPT' },
  { id: 13, name: 'AIGC2D' },
  { id: 14, name: 'Anthropic' },
  { id: 15, name: 'Baidu' },
  { id: 16, name: 'Zhipu' },
  { id: 17, name: 'Ali' },
  { id: 18, name: 'Xunfei' },
  { id: 19, name: '360' },
  { id: 20, name: 'OpenRouter' },
  { id: 21, name: 'AIProxyLibrary' },
  { id: 22, name: 'FastGPT' },
  { id: 23, name: 'Tencent' },
  { id: 24, name: 'Gemini' },
  { id: 25, name: 'Moonshot' },
  { id: 26, name: 'ZhipuV4' },
  { id: 27, name: 'Perplexity' },
  { id: 31, name: 'LingYiWanWu' },
  { id: 33, name: 'AWS' },
  { id: 34, name: 'Cohere' },
  { id: 35, name: 'MiniMax' },
  { id: 36, name: 'SunoAPI' },
  { id: 37, name: 'Dify' },
  { id: 38, name: 'Jina' },
  { id: 39, name: 'Cloudflare' },
  { id: 40, name: 'SiliconFlow' },
  { id: 41, name: 'VertexAI' },
  { id: 42, name: 'Mistral' },
  { id: 43, name: 'DeepSeek' },
  { id: 44, name: 'MokaAI' },
  { id: 45, name: 'VolcEngine' },
  { id: 46, name: 'BaiduV2' },
  { id: 47, name: 'Xinference' },
  { id: 48, name: 'xAI' },
  { id: 49, name: 'Coze' },
  { id: 50, name: 'Kling' },
  { id: 51, name: 'Jimeng' },
  { id: 52, name: 'Vidu' },
  { id: 53, name: 'Submodel' },
  { id: 54, name: 'DoubaoVideo' },
  { id: 55, name: 'Sora' },
  { id: 56, name: 'Replicate' },
  { id: 57, name: 'Codex' },
]

// Used only while a new frontend is temporarily connected to an older backend
// that does not yet return connectionCapabilities.
export const LEGACY_NEW_API_CHANNEL_SUGGESTIONS: Record<string, number> = {
  openai: 1,
  anthropic: 14,
  gemini: 24,
  deepseek: 43,
}

export interface RealConnection {
  id: string
  upstreamSiteId: string
  siteName?: string
  upstreamGroupId: string
  upstreamGroupName: string
  upstreamKeyId: string
  upstreamKey?: string
  keyName?: string
  adminAccountId: string
  adminAccountName: string
  connectionName?: string
  ownGroupIds: string[]
  ownGroupNames?: string[]
  ownGroupName?: string
  groupType: string
  provisioningMode?: 'legacy' | 'managed' | 'existing' | 'managed_key' | 'managed_account' | string
  status?: string
  upstreamPlatform?: string
  adminPlatform?: string
  pricingMappingEnabled?: boolean
  canDeleteRemote?: boolean
  createdAt: string
}

export interface RealBindRequest {
  upstreamSiteId: string
  upstreamGroupId: string
  upstreamGroupName: string
  upstreamKeyId: string
  upstreamKey?: string
  ownGroupIds: string[]
  groupType: string
  adminGroupId?: string
  adminResourceId?: string
  addToPricingMapping?: boolean
  operationId?: string
}

export interface RealConnectionCheckResponse {
  checked: number
  active: number
  missing: number
}

export interface UpstreamKeyItem {
  id: string
  key?: string
  keyPreview?: string
  name: string
  groupId: string
  groupName: string
  status: string
}

export interface AdminResourceOption {
  id: string
  name: string
  type: string
  status: string
  platform: string
  groupIds: string[]
}

export interface RealConnectResponse {
  connection: RealConnection
  workspaceAdminAccountId?: string
  configurationStatus?: 'confirmed' | 'unavailable' | 'not_applicable'
  configuration?: ImportConfiguration
  message?: string
  diagnostics?: ImportDiagnostic[]
  diagnosticsUnavailable?: boolean
}

export interface RealDisconnectRequest {
  connectionId: string
  mode: 'unlink' | 'full'
  removePricingMapping?: boolean
  expectedConnection?: ExpectedRealConnection
}

export interface ExpectedRealConnection {
  workspaceAdminAccountId: string
  id: string
  upstreamSiteId: string
  upstreamGroupId: string
  upstreamGroupName: string
  upstreamKeyId: string
  adminAccountId: string
  adminPlatform: string
  upstreamPlatform: string
  provisioningMode: string
  status: string
  ownGroupIds: string[]
  ownGroupNames: string[]
  pricingMappingEnabled: boolean
}

export interface ConnectionNeedingAttention {
  connection: RealConnection
  reason: 'group_not_found' | 'source_unconfirmed' | 'account_missing'
  detail: string
  lastSyncedAt: number | null
}

export interface ConnectionsNeedingAttentionResponse {
  workspaceAdminAccountId: string
  total: number
  page: number
  pageSize: number
  totalPages: number
  items: ConnectionNeedingAttention[]
}

export interface ScopedGroupRef { siteId: string; groupId: string; groupName: string }
export interface ScopedCheckRequest {
  workspaceAdminAccountId: string
  mode: 'automatic' | 'manual' | 'inventory'
  workspaceCreatedAt?: string
  workspaceWide?: boolean
  siteId?: string
  groupRefs?: ScopedGroupRef[]
}
export interface ScopedCheckIssue {
  connectionId?: string
  accountId?: string
  accountName?: string
  step: string
  detail: string
  next: string
  retryAllowed: boolean
  httpStatus?: number
}
/** Optional independent outcome of the New API grouping metadata update. */
export interface NewAPIGroupRegistration {
  updated: number
  unchanged: number
  unconfirmed: number
  issues?: { accountId?: string; accountName?: string; detail: string; next: string }[]
}
export interface ScopedCheckResult {
  workspaceAdminAccountId: string
  total: number
  confirmedConnectionIds: string[]
  unconfirmedConnectionIds: string[]
  skippedConnectionIds: string[]
  changedConnectionIds: string[]
  confirmedStatuses: Record<string, 'active' | 'missing'>
  issues: ScopedCheckIssue[]
  storageUncertain: boolean
  /** Both absent in pre-cleanup responses. */
  cleanedConnectionIds?: string[]
  upstreamCleanupFailedCount?: number
  newAPIGroupRegistration?: NewAPIGroupRegistration | null
}

export interface OwnGroupRate {
  id: string
  name: string
  multiplier: number | null
  status: string
}
export interface OwnGroupRatesResponse {
  workspaceAdminAccountId: string
  groups: OwnGroupRate[]
}

export interface MainSiteGroup { id: string; name: string }
export interface ConnectionMainSiteGroups {
  workspaceAdminAccountId: string
  connection: RealConnection
  account: { id: string; name: string; platform: string }
  currentGroups: MainSiteGroup[]
  hubGroups: MainSiteGroup[]
  groups: (MainSiteGroup & { status: string })[]
  consistent: boolean
}
export interface SyncConnectionHubGroupsRequest {
  workspaceAdminAccountId: string
  expectedConnection: ExpectedRealConnection
  expectedMainSiteGroupIds: string[]
  removeOldPricingMapping: boolean
}
export interface ChangeConnectionMainSiteGroupsRequest extends SyncConnectionHubGroupsRequest {
  targetGroupIds: string[]
}
export type MainSiteGroupOutcome = 'completed' | 'unchanged' | 'main_changed_hub_not_saved' | 'main_unknown' | 'hub_unknown'
export interface MainSiteGroupMutationResult {
  workspaceAdminAccountId: string
  outcome: MainSiteGroupOutcome
  message: string
  detail: string
  next: string
  mainSiteGroups: MainSiteGroup[]
  connection?: RealConnection
}
