import { flushPromises } from '@vue/test-utils'
import { vi } from 'vitest'

export async function connectChanshuiFrame() {
  const frame = document.querySelector<HTMLIFrameElement>('iframe[title="账号模型检测"]')
  const source = frame?.contentWindow
  if (!source) throw new Error('fixture detector iframe is missing')
  const post = vi.spyOn(source, 'postMessage').mockImplementation(() => {})
  const dispatch = (data: Record<string, unknown>, origin = window.location.origin, eventSource: Window = source) =>
    window.dispatchEvent(new MessageEvent('message', { data, origin, source: eventSource }))
  dispatch({ kind: 'chanshui.ready' })
  await flushPromises()
  const snapshot = () => post.mock.calls.map(([data]) => data).filter(data => data.kind === 'chanshui.snapshot').at(-1)?.snapshot
  let sequence = 0
  const request = async (op: string, params: Record<string, unknown> = {}) => {
    const id = String(++sequence)
    dispatch({ kind: 'chanshui.request', windowId: snapshot().windowId, id, op, params })
    await flushPromises()
    return post.mock.calls.map(([data]) => data).findLast(data => data.kind === 'chanshui.response' && data.id === id)
  }
  return { frame, source, post, dispatch, snapshot, request }
}
