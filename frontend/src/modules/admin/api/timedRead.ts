import { authUnauthorizedErrorKey } from '@/modules/auth/api/auth'

/** 读取失败的四种类型（SPEC 5.1.7 / 5.5）：取消不显示，其余三种分别给出不同的白话提示。 */
export type ReadFailureKind = 'cancelled' | 'timeout' | 'network' | 'server'

/** 读取失败：kind 决定怎么显示，reason 是页面直接显示的一句白话。 */
export class ReadFailure extends Error {
  readonly kind: ReadFailureKind
  readonly reason: string

  constructor(kind: ReadFailureKind, reason: string) {
    super(reason)
    this.name = 'ReadFailure'
    this.kind = kind
    this.reason = reason
  }
}

/** 等待上限：后端最多读 25 秒，前端多等 5 秒。 */
export const READ_TIMEOUT_MS = 30_000

export const TIMEOUT_REASON = '读取超过 30 秒，已停止等待'
export const NETWORK_REASON = '没有连上本站服务'
// 不带结尾的句号和“请点重试”：页面的失败提示（T8c/T8d）自己会接上下一步。
export const GENERIC_SERVER_REASON = '本站服务返回了无法识别的内容'
// 本站返回的是另一个主站账号的数据（另一个标签页切换了当前账号）：不能显示，也要让页面说明白。
export const WORKSPACE_MISMATCH_REASON = '本站当前使用的主站账号已经切换，和这个页面不一致'

const NETWORK_ERROR_KEY = 'admin.dashboard.adminAuth.errors.network'

/**
 * 带 30 秒上限的只读请求。外部 signal 用来取消（切换工作区、发起新的读取）；超时和取消用各自的标记区分，
 * 因为现有请求封装会把中止报成网络错误，所以先看标记，再看封装抛出的错误：
 * 1. 外部 signal 已中止 → cancelled；2. 超时标记为真 → timeout；3. 网络错误 → network；
 * 4. 登录过期 → 原样抛出，由现有的登录过期处理接手；5. 其余 → server，reason 取后端给的原因，没有时用通用提示。
 */
export const timedRead = async <T>(
  run: (signal: AbortSignal) => Promise<T>,
  external?: AbortSignal,
  timeoutMs: number = READ_TIMEOUT_MS,
  genericServerReason: string = GENERIC_SERVER_REASON,
): Promise<T> => {
  const controller = new AbortController()
  let timedOut = false
  const abortFromExternal = () => controller.abort()
  if (external?.aborted) controller.abort()
  external?.addEventListener('abort', abortFromExternal, { once: true })
  const timer = globalThis.setTimeout(() => {
    timedOut = true
    controller.abort()
  }, timeoutMs)
  try {
    return await run(controller.signal)
  } catch (error) {
    if (external?.aborted) throw new ReadFailure('cancelled', '')
    if (timedOut) throw new ReadFailure('timeout', TIMEOUT_REASON)
    const message = error instanceof Error ? error.message : ''
    if (message === NETWORK_ERROR_KEY) throw new ReadFailure('network', NETWORK_REASON)
    if (message === authUnauthorizedErrorKey) throw error
    const reason = (error as { reason?: unknown } | null)?.reason
    throw new ReadFailure('server', typeof reason === 'string' && reason ? reason : genericServerReason)
  } finally {
    globalThis.clearTimeout(timer)
    external?.removeEventListener('abort', abortFromExternal)
  }
}
