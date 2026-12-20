<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { Minimize2, RotateCw, X } from 'lucide-vue-next'
import { authTokenStorageKey, subscribeAuthSessionChange, getAccessToken } from '@/modules/auth/api/auth'
import { chanshuiOpenEvent } from '../../composables/useChanshuiLauncher'
import { acceptChanshuiCatalog, chanshuiCatalog, chanshuiCatalogSession, clearChanshuiCatalogForSession, clearChanshuiCatalogForWorkspace, restoreChanshuiCatalog } from '../../composables/chanshuiCatalog'
import { openChanshuiSession, requestChanshui, type ChanshuiBatch, type ChanshuiTargetInput } from '../../api/chanshui'

const props = defineProps<{ workspaceId: string; isWorkspaceConfirmed: (workspaceId: string) => boolean }>()
const open = ref(false), minimized = ref(false), pageError = ref(''), pageLoading = ref(false), authorized = ref(false)
const frame = ref<HTMLIFrameElement | null>(null)
const frameKey = ref(0), frameReportId = ref(''), target = ref<ChanshuiTargetInput>({})
const catalogLoading = ref(false), catalogError = ref(''), catalogWarning = ref(''), catalogRevision = ref(0)
const batch = ref<ChanshuiBatch>(), batchError = ref(''), actionBusy = ref(false)
const workspaceReady = () => Boolean(props.workspaceId && props.isWorkspaceConfirmed(props.workspaceId))
const catalog = computed(() => chanshuiCatalog.value?.workspaceId === props.workspaceId ? chanshuiCatalog.value : null)
const frameSrc = computed(() => frameReportId.value ? `/chanshui/history?id=${encodeURIComponent(frameReportId.value)}` : '/chanshui/')

let catalogSequence = 0, catalogController: AbortController | undefined
let pageController: AbortController | undefined
let pageWorkspace = '', pageToken: string | null = null
let pollTimer: ReturnType<typeof setTimeout> | undefined, pollController: AbortController | undefined
const requests = new Map<string, { controller: AbortController; action: boolean }>()
const cancelCatalog = () => { catalogSequence++; catalogController?.abort(); catalogController = undefined; catalogLoading.value = false }
const cancelPoll = () => { if (pollTimer) clearTimeout(pollTimer); pollTimer = undefined; pollController?.abort(); pollController = undefined }
const message = (e: unknown, fallback: string) => e instanceof Error ? e.message : fallback
const current = (scope: AbortController) => open.value && workspaceReady() && pageController === scope && !scope.signal.aborted && pageWorkspace === props.workspaceId && pageToken === getAccessToken()
const cancelRequests = (includeActions: boolean) => {
  for (const [id, request] of requests) {
    if (!includeActions && request.action) continue
    request.controller.abort()
    requests.delete(id)
  }
}
const resetPage = () => {
  pageController?.abort()
  pageController = undefined
  pageWorkspace = ''; pageToken = null
  cancelRequests(true)
  cancelCatalog()
  cancelPoll()
  authorized.value = false; pageLoading.value = false; actionBusy.value = false
  pageError.value = ''; catalogError.value = ''; catalogWarning.value = ''
  frameReportId.value = ''; frameKey.value++
}
const close = () => { resetPage(); open.value = false; minimized.value = false; target.value = {} }
const waitForWorkspace = () => {
  resetPage(); minimized.value = false
  target.value = { reportId: target.value.reportId }
}

const loadCatalog = async () => {
  if (!open.value || !workspaceReady() || catalogLoading.value) return
  const sequence = ++catalogSequence, workspaceId = props.workspaceId, sourceSession = chanshuiCatalogSession(), token = getAccessToken(), previous = chanshuiCatalog.value
  const controller = new AbortController(); catalogController = controller
  const currentRead = () => sequence === catalogSequence && !controller.signal.aborted && open.value && workspaceId === props.workspaceId && workspaceReady() && token === getAccessToken() && sourceSession === chanshuiCatalogSession()
  catalogLoading.value = true; catalogError.value = ''
  try {
    const value = await requestChanshui<{ catalog: unknown }>('catalog', {}, workspaceId, controller.signal)
    if (!currentRead() || previous !== chanshuiCatalog.value) return
    const accepted = acceptChanshuiCatalog(workspaceId, value?.catalog, sourceSession, currentRead)
    if (accepted) catalogWarning.value = accepted.warning
  } catch (e) {
    if (currentRead() && previous === chanshuiCatalog.value) catalogError.value = `${e instanceof Error ? e.message : '读取分组和账号时中断，原因尚未返回，请检查后端日志'}。${catalog.value ? '已保留上次名单' : '当前仍没有名单'}；没有修改主站或开始检测。处理后请点击“更新分组和账号”重试。`
  } finally {
    if (sequence === catalogSequence) { catalogLoading.value = false; catalogController = undefined }
  }
}

const schedulePoll = () => {
  if (!open.value || !workspaceReady() || !batch.value || batch.value.done || pollTimer || pollController) return
  pollTimer = setTimeout(async () => {
    pollTimer = undefined
    if (!batch.value || batch.value.done || !open.value || !workspaceReady()) return
    const id = batch.value.id, scope = new AbortController()
    pollController = scope
    try {
      const value = await requestChanshui<ChanshuiBatch>('batch', { batchId: id }, props.workspaceId, scope.signal)
      if (!scope.signal.aborted && batch.value?.id === id) { batch.value = value; batchError.value = '' }
    } catch (e) {
      if (!scope.signal.aborted && batch.value?.id === id) batchError.value = message(e, '没有读到批量进度，请检查调度站；不会重复提交。')
    } finally {
      if (pollController === scope) { pollController = undefined; schedulePoll() }
    }
  }, 3000)
}

const publishSnapshot = () => {
  if (!pageController || !current(pageController) || !authorized.value) return
  // The iframe needs public selection data and batch status only. Auth and
  // account credentials stay with their existing server-side paths.
  const snapshot = {
    windowId: frameKey.value, workspaceId: props.workspaceId, target: target.value,
    catalog: catalog.value, catalogRevision: catalogRevision.value, catalogLoading: catalogLoading.value,
    catalogError: catalogError.value, catalogWarning: catalogWarning.value,
    batch: batch.value, batchError: batchError.value, actionBusy: actionBusy.value,
  }
  frame.value?.contentWindow?.postMessage({ kind: 'chanshui.snapshot', snapshot: JSON.parse(JSON.stringify(snapshot)) }, window.location.origin)
}
watch(catalog, () => { catalogRevision.value++ })
watch([catalogRevision, catalogLoading, catalogError, catalogWarning, authorized, batch, batchError, actionBusy], publishSnapshot, { flush: 'post' })
const onFrameLoad = () => { pageLoading.value = false; publishSnapshot() }

const readOps = new Set(['context', 'models', 'refresh-catalog'])
const actionOps = new Set(['detect', 'ask', 'retry', 'start-batch', 'stop-batch'])
const handleRequest = async (event: MessageEvent) => {
  const scope = pageController
  if (!scope || !current(scope) || !authorized.value || event.origin !== window.location.origin ||
      !frame.value?.contentWindow || event.source !== frame.value.contentWindow) return
  const data = event.data
  if (!data || typeof data !== 'object') return
  if (data.kind === 'chanshui.ready') { publishSnapshot(); return }
  if (data.windowId !== frameKey.value || typeof data.id !== 'string') return
  const requestId = `${data.windowId}:${data.id}`
  if (data.kind === 'chanshui.cancel') {
    const request = requests.get(requestId)
    if (request && !request.action) { request.controller.abort(); requests.delete(requestId) }
    return
  }
  if (data.kind !== 'chanshui.request' || requests.has(requestId)) return
  const action = actionOps.has(data.op)
  if (!action && !readOps.has(data.op)) return
  if (!data.params || typeof data.params !== 'object' || Array.isArray(data.params)) return
  const sameFrame = () => current(scope) && data.windowId === frameKey.value && event.source === frame.value?.contentWindow
  const reply = (ok: boolean, value?: unknown, reason?: string) => {
    if (sameFrame()) frame.value?.contentWindow?.postMessage(
      { kind: 'chanshui.response', windowId: data.windowId, id: data.id, ok, value, message: reason },
      window.location.origin,
    )
  }
  if (action && actionBusy.value) { reply(false, undefined, '已有操作正在提交，请等待结果；本次没有再次发送。'); return }
  if (data.op === 'start-batch' && batch.value && !batch.value.done) {
    reply(false, undefined, '已有批量检测正在运行，请等待结束或停止余下账号；没有提交新批次。')
    return
  }
  if (data.op === 'stop-batch' && (!batch.value || batch.value.id !== data.params.batchId || batch.value.done || batch.value.stopped)) {
    reply(false, undefined, '当前没有可停止的这批检测，请查看最新进度。')
    return
  }
  const controller = new AbortController()
  requests.set(requestId, { controller, action })
  if (action) actionBusy.value = true
  if (data.op === 'stop-batch') cancelPoll()
  try {
    if (data.op === 'refresh-catalog') {
      await loadCatalog()
      reply(true)
      return
    }
    const result = await requestChanshui(data.op, data.params, props.workspaceId, controller.signal)
    if (!current(scope) || controller.signal.aborted) return
    if (data.op === 'start-batch' || data.op === 'stop-batch') {
      batch.value = result as ChanshuiBatch
      batchError.value = ''
      schedulePoll()
    }
    reply(true, result)
  } catch (e) {
    if (!controller.signal.aborted) reply(false, undefined, message(e, '操作没有返回具体结果，请检查调度站后端日志。'))
  } finally {
    requests.delete(requestId)
    if (action && current(scope)) actionBusy.value = false
    if (data.op === 'stop-batch' && current(scope)) schedulePoll()
  }
}

const preparePage = async () => {
  if (!open.value || !workspaceReady() || pageController) return
  restoreChanshuiCatalog(props.workspaceId)
  if (!catalog.value) void loadCatalog()
  const scope = new AbortController()
  pageController = scope
  pageWorkspace = props.workspaceId; pageToken = getAccessToken()
  pageLoading.value = true
  pageError.value = ''
  try {
    await openChanshuiSession(scope.signal)
    if (!current(scope)) return
    authorized.value = true
    schedulePoll()
  } catch (e) {
    if (current(scope)) {
      pageController = undefined; pageLoading.value = false
      pageError.value = message(e, '检测页登录未能确认，请检查网络后重新载入；没有开始检测。')
    }
  }
}

const replaceFrame = () => {
  cancelRequests(false)
  frameReportId.value = target.value.reportId && /^[a-f0-9]{32}$/.test(target.value.reportId) ? target.value.reportId : ''
  frameKey.value++
  pageLoading.value = true
}
const launch = (event: Event) => {
  const payload = (event as CustomEvent<ChanshuiTargetInput>).detail ?? {}
  open.value = true
  minimized.value = false
  if (!workspaceReady()) { target.value = { reportId: payload.reportId }; waitForWorkspace(); return }
  const prefix = `sub2api:${props.workspaceId}:`
  const valid = typeof payload.targetId === 'string' && payload.targetId.startsWith(prefix) && Boolean(payload.targetId.slice(prefix.length).trim())
  target.value = valid ? payload : { reportId: payload.reportId }
  replaceFrame()
  void preparePage()
}
const restore = () => { if (!workspaceReady()) { waitForWorkspace(); return }; minimized.value = false }
const reload = () => {
  if (!workspaceReady()) { waitForWorkspace(); return }
  if (authorized.value) replaceFrame()
  else void preparePage()
}
const openSharedReport = () => {
  const reportId = new URLSearchParams(window.location.search).get('detectorReport')
  if (workspaceReady() && reportId && /^[a-f0-9]{32}$/.test(reportId)) launch(new CustomEvent(chanshuiOpenEvent, { detail: { reportId } }))
}
watch([() => props.workspaceId, workspaceReady], ([workspaceId, confirmed], [previousWorkspace]) => {
  if (workspaceId !== previousWorkspace) {
    if (open.value && (authorized.value || pageController)) close()
    batch.value = undefined; batchError.value = ''
    clearChanshuiCatalogForWorkspace(workspaceId)
  }
  if (!confirmed) { if (open.value) waitForWorkspace(); return }
  if (open.value && !pageController) {
    replaceFrame()
    void preparePage()
  } else if (!open.value) openSharedReport()
})
let unsubscribe: (() => void) | undefined
let session: string | null = null
const onAuthChange = () => {
  const next = getAccessToken()
  if (next && session === next) return
  session = next
  close(); batch.value = undefined; batchError.value = ''
  clearChanshuiCatalogForSession()
}
const onStorage = (event: StorageEvent) => { if (event.key === authTokenStorageKey || event.key === null) onAuthChange() }
onMounted(() => {
  session = getAccessToken()
  clearChanshuiCatalogForWorkspace(props.workspaceId)
  openSharedReport()
  window.addEventListener('message', handleRequest)
  window.addEventListener(chanshuiOpenEvent, launch)
  window.addEventListener('storage', onStorage)
  unsubscribe = subscribeAuthSessionChange(onAuthChange)
})
onBeforeUnmount(() => {
  close(); unsubscribe?.()
  window.removeEventListener('message', handleRequest)
  window.removeEventListener(chanshuiOpenEvent, launch)
  window.removeEventListener('storage', onStorage)
})
</script>

<template>
  <Teleport to="body">
    <div v-if="open" v-show="!minimized" class="fixed inset-0 z-[80] flex items-center justify-center bg-background/75 p-2 backdrop-blur-sm" data-testid="chanshui-host">
      <section role="dialog" aria-modal="true" aria-label="模型检测" class="flex h-[calc(100dvh-1rem)] w-[calc(100vw-1rem)] min-w-0 flex-col overflow-hidden rounded-xl border border-border bg-background shadow-xl">
        <header class="flex shrink-0 items-center justify-between gap-3 border-b border-border px-4 py-2">
          <div class="min-w-0"><h2 class="truncate text-sm font-semibold">模型检测</h2><p class="text-xs text-muted-foreground">只检测并保存结果，不会修改主站。已开始的检测不能中途停止。</p></div>
          <div class="flex shrink-0 items-center gap-1"><button type="button" class="rounded-md p-2 text-muted-foreground hover:bg-surface hover:text-foreground" aria-label="收起检测页" title="收起后检测继续；可在底部恢复页面" @click="minimized = true"><Minimize2 class="h-4 w-4" /></button><button type="button" class="rounded-md p-2 text-muted-foreground hover:bg-surface hover:text-foreground" aria-label="关闭检测页" title="关闭窗口不影响已开始的检测" @click="close"><X class="h-4 w-4" /></button></div>
        </header>
        <div v-if="!workspaceReady()" role="status" class="shrink-0 border-b border-border px-4 py-3 text-sm"><p>尚未确认当前工作区。确认后会继续打开；若一直停在这里，请刷新页面或重新选择工作区，再打开模型检测。也可点击「重试打开」检查已有结果，此时没有读取账号或开始检测。</p><button type="button" class="mt-2 rounded-md border border-border px-3 py-1.5" @click="preparePage">重试打开</button></div>
        <template v-else>
          <div v-if="pageError || pageLoading" class="shrink-0 border-b border-border px-4 py-3 text-sm" role="status"><p :class="pageError ? 'text-destructive' : 'text-muted-foreground'">{{ pageError || '正在打开检测页；此时没有提交检测。' }}</p><button v-if="pageError" type="button" class="mt-2 inline-flex items-center gap-2 rounded-md border border-border px-2 py-1.5" @click="reload"><RotateCw class="h-4 w-4" />重新载入页面</button></div>
          <iframe v-if="authorized" ref="frame" :key="frameKey" :src="frameSrc" title="账号模型检测" class="min-h-0 w-full flex-1 border-0" referrerpolicy="same-origin" @load="onFrameLoad" />
        </template>
      </section>
    </div>
    <div v-if="open && minimized" class="fixed bottom-4 right-4 z-[81] flex max-w-[calc(100vw-2rem)] items-center rounded-lg border border-border bg-background shadow-lg" data-testid="chanshui-minimized"><button type="button" class="min-w-0 px-4 py-3 text-left text-sm" @click="restore"><span class="block truncate font-medium">模型检测</span><span class="block text-xs text-muted-foreground">已收起，恢复后查看最新结果。</span></button><button type="button" class="mr-1 rounded-md p-2 text-muted-foreground hover:bg-surface" aria-label="关闭收起的检测页" @click="close"><X class="h-4 w-4" /></button></div>
  </Teleport>
</template>
