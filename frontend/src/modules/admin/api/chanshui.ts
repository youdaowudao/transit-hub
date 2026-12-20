import { clearAccessToken, getAccessToken, handleAuthExpired } from '@/modules/auth/api/auth'

export interface ChanshuiTargetInput { reportId?: string; targetId?: string; groupId?: string; accountName?: string; groupName?: string }
export interface ExpectedContext { workspaceId: string; targetId: string; groupId: string; baseURL: string; protocol: string }
export interface ChanshuiContext { canRun: boolean; reason?: string; expectedContext: ExpectedContext }
export interface ChanshuiReport { reportId: string; accountName: string; model: string; createdAt: string }
export interface ChanshuiAccepted { reportId: string; saved: boolean; message?: string }
export interface ChanshuiBatch {
  id: string
  groupId: string
  model: string
  stopped: boolean
  done: boolean
  items: { targetId: string; accountName: string; state: 'waiting' | 'running' | 'ended' | 'not_submitted'; message?: string; reportId?: string }[]
}
export class ChanshuiError extends Error {
  constructor(message: string, readonly status = 0, readonly details: Record<string, unknown> = {}) { super(message) }
}
type Params = Record<string, unknown>
const record = (value: unknown): value is Params => !!value && typeof value === 'object' && !Array.isArray(value)
const api = String(import.meta.env.VITE_API_BASE_URL ?? '/api').replace(/\/$/, '')
const key = (value: unknown): string => encodeURIComponent(String(value ?? ''))

export function chanshuiRequestSpec(op: string, p: Params = {}): { path: string; method: string; body?: unknown } {
  switch (op) {
    case 'targets': return { path: '/targets', method: 'GET' }
    case 'catalog': return { path: '/targets?catalog=1', method: 'GET' }
    case 'context': return { path: `/targets/${key(p.targetId)}/context${p.groupId ? `?groupId=${key(p.groupId)}` : ''}`, method: 'GET' }
    case 'models': return { path: `/targets/${key(p.targetId)}/models`, method: 'POST', body: { groupId: p.groupId, expectedContext: p.expectedContext } }
    case 'detect': return { path: '/detect', method: 'POST', body: p }
    case 'ask': return { path: '/ask', method: 'POST', body: p }
    case 'reports': return { path: '/reports', method: 'GET' }
    case 'retry': return { path: `/reports/${key(p.reportId)}/retry`, method: 'POST' }
    case 'start-batch': return { path: '/batches', method: 'POST', body: p }
    case 'batch': return { path: `/batches/${key(p.batchId)}`, method: 'GET' }
    case 'stop-batch': return { path: `/batches/${key(p.batchId)}/stop`, method: 'POST' }
    default: throw new ChanshuiError('此页面请求了未开放的操作，请重新打开检测页。')
  }
}

export async function requestChanshui<T = unknown>(op: string, params: Params, workspaceId: string, signal?: AbortSignal): Promise<T> {
  if (typeof workspaceId !== 'string' || !workspaceId.trim()) throw new ChanshuiError('检测页面没有绑定工作区，尚未读取或修改任何内容。请重新选择工作区后打开检测页。', 409)
  const spec = chanshuiRequestSpec(op, params)
  const token = getAccessToken()
  if (!token) throw new ChanshuiError('登录已失效，请重新登录后打开检测页。', 401)
  const catalog = op === 'catalog'
  const asking = op === 'ask'
  const changesTask = ['detect', 'ask', 'retry', 'start-batch', 'stop-batch'].includes(op)
  const unknownAsk = '不能确认问题是否已发送或产生费用，请检查网络及后端日志，避免重复发送。'
  const discard = () => {
    if (!signal?.aborted && getAccessToken() === token) return
    if (catalog) throw new ChanshuiError('本次分组账号读取已取消，请在当前工作区重新打开模型检测；没有开始检测。')
    if (asking) throw new ChanshuiError(`页面已关闭或登录已切换，${unknownAsk}`, 0, { operationResult: 'unknown' })
    throw new ChanshuiError(changesTask ? '页面已关闭或登录已切换，无法确认操作结果，请在原报告或批量状态核查；不要重复发送。' : '读取已取消或登录已切换，请重新打开模型检测后重试。', 0, changesTask ? { operationResult: 'unknown' } : {})
  }
  const failTransport = (reason: string, status = 0): never => {
    discard()
    if (catalog) throw new ChanshuiError(`分组账号名单${reason}，请检查网络和后端日志后点击“更新分组和账号”重试；本次没有修改主站或开始检测。`, status)
    if (asking) throw new ChanshuiError(`调度站${reason}，${unknownAsk}`, status, { operationResult: 'unknown' })
    if (changesTask) throw new ChanshuiError(`调度站${reason}，不能确认操作是否受理；请检查网络并查阅原报告或批量状态，不要重复提交。`, status, { operationResult: 'unknown' })
    throw new ChanshuiError(`调度站${reason}，本次没有提交检测；请检查网络和后端日志后重试读取。`, status)
  }
  let response: Response
  try {
    response = await fetch(`${api}/chanshui${spec.path}`, {
      method: spec.method, cache: 'no-store', signal,
      headers: { Authorization: `Bearer ${token}`, 'X-Chanshui-Workspace': workspaceId, Accept: 'application/json', ...(spec.body === undefined ? {} : { 'Content-Type': 'application/json' }) },
      ...(spec.body === undefined ? {} : { body: JSON.stringify(spec.body) }),
    })
  } catch {
    if (catalog) {
      discard()
      throw new ChanshuiError('无法连接调度站，请检查网络后点击“更新分组和账号”重试；本次没有修改主站或开始检测。')
    }
    return failTransport('连接中断')
  }
  discard()
  if (response.status === 401) {
    handleAuthExpired()
    throw new ChanshuiError(catalog ? '调度站登录已失效，请重新登录后读取分组账号；本次没有开始检测。' : asking ? '登录已失效，请重新登录后重新选择问答账号。' : '登录已失效，请重新登录后查看原报告。', 401)
  }
  let text: string
  try { text = await response.text() } catch { return failTransport('传输中断或没有读完', response.status) }
  discard()
  let body: unknown
  try { body = text ? JSON.parse(text) : {} } catch { return failTransport(`回包无法读取（HTTP ${response.status}）`, response.status) }
  if (!record(body)) return failTransport(`回包格式不正确（HTTP ${response.status}）`, response.status)
  if (!response.ok) {
    let message = typeof body.message === 'string' && (!catalog || body.message.trim()) ? body.message : catalog
      ? `读取分组和账号失败（HTTP ${response.status}），原因尚未确认，请检查后端日志后重试；没有开始检测。`
      : asking ? `问答没有返回可用结果（HTTP ${response.status}），${unknownAsk}` : `检测操作没有返回可用结果（HTTP ${response.status}），原因尚未确认；请检查后端日志，并在原报告核查后再决定是否重试。`
    if (catalog && response.status === 409) message += ' 请刷新页面或重新选择工作区后，再更新分组和账号；本次没有替换已有名单或开始检测。'
    if (!catalog && typeof body.detail === 'string' && body.detail.trim() && body.detail !== body.message) message += ` ${body.detail}`
    throw new ChanshuiError(message, response.status, body)
  }
  return body as T
}

async function requestSession(clear: boolean, token: string, signal?: AbortSignal) {
  const response = await fetch(`${api}/chanshui/session${clear ? '/clear' : ''}`, {
    method: 'POST', cache: 'no-store', credentials: 'same-origin', signal, headers: { Authorization: `Bearer ${token}` },
  }).catch(() => { throw new ChanshuiError('无法连接调度站来确认检测页登录，请检查网络后重试；没有开始检测。') })
  if (!response.ok) {
    const problem: unknown = await response.json().catch(() => null)
    const message = record(problem) && typeof problem.message === 'string' ? problem.message : `检测页登录未能确认（HTTP ${response.status}），请重新登录或检查后端日志后重试；没有开始检测。`
    throw new ChanshuiError(message, response.status)
  }
}

export async function openChanshuiSession(signal?: AbortSignal) {
  const token = getAccessToken()
  if (!token) throw new ChanshuiError('登录已失效，请重新登录后打开检测页。', 401)
  await requestSession(false, token, signal)
}

export async function signOutWithChanshui() {
  const token = getAccessToken()
  try {
    if (token) await requestSession(true, token, AbortSignal.timeout(3000))
  } catch {
    // The Hub must still sign out when the detection page cannot clear its cookie.
  } finally {
    if (getAccessToken() === token) clearAccessToken()
  }
}
