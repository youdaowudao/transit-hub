import { parseNewAPIGroupRegistration } from '../utils/newAPIGroupRegistration'
import type { NewAPIGroupRegistration } from '../types/mySites'
import type {
  EmailTemplate,
  NotificationChannelSettings,
  SaveEmailTemplatePayload,
  SaveSmtpSettingsPayload,
  SmtpSettings,
  StrategySettings,
  TestNotificationChannelPayload,
  TestNotificationChannelResponse,
  TestSmtpEmailPayload,
  TestSmtpEmailResponse,
  TestEmailTemplatePayload,
  TestEmailTemplateResponse,
} from '../types/settings'
import {
  authUnauthorizedErrorKey,
  getAccessToken,
  handleAuthExpired,
  isUnauthorizedApiResponse,
} from '@/modules/auth/api/auth'

const apiBaseUrl = import.meta.env.VITE_API_BASE_URL ?? '/api'

const endpoint = (path: string): string => `${apiBaseUrl.replace(/\/$/, '')}${path}`

const authHeaders = (): HeadersInit => {
  const token = getAccessToken()
  if (!token) return {}
  return { Authorization: `Bearer ${token}` }
}

type AdminErrorPayload = {
  message?: string
}

const requestJson = async <T>(path: string, options: RequestInit = {}): Promise<T> => {
  let response: Response
  try {
    response = await fetch(endpoint(path), {
      ...options,
      headers: {
        Accept: 'application/json',
        'Content-Type': 'application/json',
        ...authHeaders(),
        ...(options.headers ?? {}),
      },
    })
  } catch (error) {
    throw new Error('admin.settings.errors.network')
  }

  const text = await response.text()
  const payload = text ? JSON.parse(text) as T & AdminErrorPayload : ({} as T & AdminErrorPayload)

  if (!response.ok) {
    if (isUnauthorizedApiResponse(response.status, payload)) {
      handleAuthExpired()
      throw new Error(authUnauthorizedErrorKey)
    }
    throw new Error(payload.message ?? 'admin.settings.errors.request')
  }

  return payload
}

export const testNotificationChannel = async (
  payload: TestNotificationChannelPayload,
): Promise<TestNotificationChannelResponse> => (
  requestJson<TestNotificationChannelResponse>('/settings/notification-channels/test', {
    method: 'POST',
    body: JSON.stringify(payload),
  })
)

export const getStrategySettings = async (signal?: AbortSignal): Promise<StrategySettings> => (
  requestJson<StrategySettings>('/settings/strategy', { signal })
)

export const saveStrategySettings = async (settings: StrategySettings): Promise<StrategySettings> => (
  requestJson<StrategySettings>('/settings/strategy', {
    method: 'PUT',
    body: JSON.stringify(settings),
  })
)

export const getNotificationChannelSettings = async (): Promise<NotificationChannelSettings> => (
  requestJson<NotificationChannelSettings>('/settings/notification-channels')
)

export const saveNotificationChannelSettings = async (
  settings: NotificationChannelSettings,
): Promise<NotificationChannelSettings> => (
  requestJson<NotificationChannelSettings>('/settings/notification-channels', {
    method: 'PUT',
    body: JSON.stringify(settings),
  })
)

export const getEmailTemplates = async (): Promise<EmailTemplate[]> => (
  requestJson<EmailTemplate[]>('/settings/email-templates')
)

export const createEmailTemplate = async (payload: SaveEmailTemplatePayload): Promise<EmailTemplate> => (
  requestJson<EmailTemplate>('/settings/email-templates', {
    method: 'POST',
    body: JSON.stringify(payload),
  })
)

export const updateEmailTemplate = async (id: string, payload: SaveEmailTemplatePayload): Promise<EmailTemplate> => (
  requestJson<EmailTemplate>(`/settings/email-templates/${encodeURIComponent(id)}`, {
    method: 'PUT',
    body: JSON.stringify(payload),
  })
)

export const deleteEmailTemplate = async (id: string): Promise<Record<string, never>> => (
  requestJson<Record<string, never>>(`/settings/email-templates/${encodeURIComponent(id)}`, {
    method: 'DELETE',
  })
)

export const testEmailTemplate = async (
  id: string,
  payload: TestEmailTemplatePayload,
): Promise<TestEmailTemplateResponse> => (
  requestJson<TestEmailTemplateResponse>(`/settings/email-templates/${encodeURIComponent(id)}/test-email`, {
    method: 'POST',
    body: JSON.stringify(payload),
  })
)

export const getSmtpSettings = async (): Promise<SmtpSettings> => (
  requestJson<SmtpSettings>('/settings/smtp')
)

export const saveSmtpSettings = async (payload: SaveSmtpSettingsPayload): Promise<SmtpSettings> => (
  requestJson<SmtpSettings>('/settings/smtp', {
    method: 'PUT',
    body: JSON.stringify(payload),
  })
)

export const testSmtpEmail = async (payload: TestSmtpEmailPayload): Promise<TestSmtpEmailResponse> => (
  requestJson<TestSmtpEmailResponse>('/settings/smtp/test-email', {
    method: 'POST',
    body: JSON.stringify(payload),
  })
)

export interface MainAccountCheckScope { workspaceAdminAccountId: string; workspaceCreatedAt: string }
export interface MainAccountSyncSettings extends MainAccountCheckScope {
  enabled: boolean
  intervalMinutes: number
  problem?: string
  latest?: { startedAt: string; finishedAt?: string; lastSuccessAt?: string; updated: number; registered: number; verified: number; verificationFailures?: number; failures: number; error?: string }
}
const syncSettingsPath = '/settings/main-account-sync'
export const readMainAccountSync = (scope: MainAccountCheckScope, signal: AbortSignal) =>
  requestJson<MainAccountSyncSettings>(syncSettingsPath + '?' + new URLSearchParams({ ...scope }), { signal })
export const saveMainAccountSync = (scope: MainAccountCheckScope, enabled: boolean, intervalMinutes: number, signal: AbortSignal) =>
  requestJson<MainAccountSyncSettings>(syncSettingsPath, { method: 'PUT', body: JSON.stringify({ ...scope, enabled, intervalMinutes }), signal })

export interface MainAccountCheckRecord {
  scheduledAt: string; startedAt: string; finishedAt?: string
  status: 'running' | 'success' | 'partial' | 'failed' | 'skipped' | 'unknown'
  confirmedActive: number; confirmedMissing: number; unconfirmed: number; skipped: number
  cleaned?: number; upstreamCleanupFailed?: number
  reason?: string; next?: string
}
export interface MainAccountCheckSettings extends MainAccountCheckScope {
  enabled: boolean; times: string[]; configError?: string; recentScheduled: MainAccountCheckRecord | null; recentReadError?: string
}
const accountCheckSettingsPath = '/settings/main-account-check'
// Older check records may contain a registration from a different schedule.
const normalizeMainAccountCheckSettings = (data: MainAccountCheckSettings) => {
  if (!data.recentScheduled) return data
  const { newAPIGroupRegistration: _legacy, ...recentScheduled } = data.recentScheduled as MainAccountCheckRecord & { newAPIGroupRegistration?: unknown }
  return { ...data, recentScheduled }
}
export const readMainAccountCheckSettings = (scope: MainAccountCheckScope, signal?: AbortSignal) =>
  requestJson<MainAccountCheckSettings>(`${accountCheckSettingsPath}?${new URLSearchParams({ ...scope })}`, { signal }).then(normalizeMainAccountCheckSettings)
export const saveMainAccountCheckSettings = (scope: MainAccountCheckScope, config: { enabled: boolean; times: string[] }, signal?: AbortSignal) =>
  requestJson<MainAccountCheckSettings>(accountCheckSettingsPath, { method: 'PUT', body: JSON.stringify({ ...scope, ...config }), signal }).then(normalizeMainAccountCheckSettings)

export interface RegistrationConfig { enabled: boolean; time: string }
export interface RegistrationRun {
  scheduledAt: string
  startedAt: string
  finishedAt?: string
  status: 'running' | 'success' | 'partial' | 'failed' | 'skipped' | 'unknown'
  reason?: string
  next?: string
  newAPIGroupRegistration?: NewAPIGroupRegistration | null
}
export interface RegistrationSettings extends MainAccountCheckScope, RegistrationConfig {
  configError?: string
  recentScheduled?: RegistrationRun | null
  recentReadError?: string
}

const registrationPath = '/settings/newapi-group-registration'
export const validRegistrationTime = (value: string) => typeof value === 'string' && /^([01]\d|2[0-3]):[0-5]\d$/.test(value)

export async function readRegistrationSettings(scope: MainAccountCheckScope, signal: AbortSignal) {
  const data = await requestJson<RegistrationSettings>(`${registrationPath}?${new URLSearchParams({ ...scope })}`, { signal })
  const recent = data.recentScheduled
  if (recent) {
    recent.newAPIGroupRegistration = parseNewAPIGroupRegistration(recent.newAPIGroupRegistration)
  }
  return data
}

export const saveRegistrationSettings = (scope: MainAccountCheckScope, config: RegistrationConfig, signal: AbortSignal) =>
  requestJson<RegistrationSettings>(registrationPath, {
    method: 'PUT', signal, body: JSON.stringify({ ...scope, ...config }),
  })
