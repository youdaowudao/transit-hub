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

export type AdminErrorPayload = {
  message?: string
  /** 单独客户赠送记录：向主站核对失败时后端给出的脱敏白话原因。 */
  reason?: string
}

/** 带后端原因的请求错误：message 仍是错误 key，reason 为后端给出的白话原因。 */
export type AdminRequestError = Error & { reason?: string }

// 与 mySites.ts 保持一致的请求封装：附带 TransitHub 鉴权头，并把后端返回的
// i18n 错误 key 透传为 Error.message，由调用方用 t() 渲染。
export const requestJson = async <T>(path: string, options: RequestInit = {}): Promise<T> => {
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
    throw new Error('admin.dashboard.adminAuth.errors.network')
  }

  // 响应头已到、下载内容时断网，同样是没连上本站服务，不是“返回了无法识别的内容”。
  let text: string
  try {
    text = await response.text()
  } catch (error) {
    throw new Error('admin.dashboard.adminAuth.errors.network')
  }
  const payload = text ? (JSON.parse(text) as T & AdminErrorPayload) : ({} as T & AdminErrorPayload)

  if (!response.ok) {
    if (isUnauthorizedApiResponse(response.status, payload)) {
      handleAuthExpired()
      throw new Error(authUnauthorizedErrorKey)
    }
    const error: AdminRequestError = new Error(payload.message ?? 'admin.dashboard.adminAuth.errors.request')
    if (typeof payload.reason === 'string' && payload.reason) error.reason = payload.reason
    throw error
  }

  return payload
}
