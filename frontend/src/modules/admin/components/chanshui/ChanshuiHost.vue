<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { Minimize2, RotateCw, X } from 'lucide-vue-next'
import { authTokenStorageKey, subscribeAuthSessionChange, getAccessToken } from '@/modules/auth/api/auth'
import { chanshuiOpenEvent } from '../../composables/useChanshuiLauncher'
import { acceptChanshuiCatalog, chanshuiCatalog, chanshuiCatalogSession, clearChanshuiCatalogForSession, clearChanshuiCatalogForWorkspace, restoreChanshuiCatalog } from '../../composables/chanshuiCatalog'
import { openChanshuiSession, requestChanshui, type ChanshuiAccepted, type ChanshuiBatch, type ChanshuiContext, type ChanshuiReport, type ChanshuiTargetInput } from '../../api/chanshui'

const props = defineProps<{ workspaceId: string; isWorkspaceConfirmed: (workspaceId: string) => boolean }>()
const open = ref(false), minimized = ref(false), pageError = ref(''), pageLoading = ref(false), authorized = ref(false)
const frameKey = ref(0), frameReportId = ref(''), target = ref<ChanshuiTargetInput>({})
const groupId = ref(''), targetId = ref(''), model = ref(''), preset = ref('deep'), protocol = ref('')
const context = ref<ChanshuiContext>(), models = ref<{ id: string }[]>([]), accountLoading = ref(false), accountError = ref('')
const catalogLoading = ref(false), catalogError = ref(''), catalogWarning = ref('')
const reports = ref<ChanshuiReport[]>([]), selectedReport = ref(''), reportsError = ref('')
const batch = ref<ChanshuiBatch>(), batchError = ref(''), actionError = ref(''), notice = ref(''), actionBusy = ref(false)
const workspaceReady = () => Boolean(props.workspaceId && props.isWorkspaceConfirmed(props.workspaceId))
const catalog = computed(() => chanshuiCatalog.value?.workspaceId === props.workspaceId ? chanshuiCatalog.value : null)
const groupOptions = computed(() => {
  const groups = catalog.value?.groups ?? []
  if (target.value.groupId === groupId.value && groupId.value && !groups.some(group => group.id === groupId.value)) {
    return [...groups, { id: groupId.value, name: target.value.groupName || groupId.value, accounts: [] }]
  }
  return groups
})
const accountOptions = computed(() => {
  const accounts = catalog.value?.groups.find(group => group.id === groupId.value)?.accounts ?? []
  if (target.value.targetId === targetId.value && targetId.value && !accounts.some(account => account.targetId === targetId.value)) {
    return [...accounts, { targetId: targetId.value, accountName: target.value.accountName || targetId.value }]
  }
  return accounts
})
const accountName = computed(() => accountOptions.value.find(account => account.targetId === targetId.value)?.accountName || '')
const frameSrc = computed(() => frameReportId.value ? `/chanshui/history?id=${encodeURIComponent(frameReportId.value)}` : '/chanshui/')

let catalogSequence = 0, catalogController: AbortController | undefined
let pageController: AbortController | undefined, accountController: AbortController | undefined
let reportRequest = 0
let pollTimer: ReturnType<typeof setTimeout> | undefined, pollController: AbortController | undefined
const cancelCatalog = () => { catalogSequence++; catalogController?.abort(); catalogController = undefined; catalogLoading.value = false }
const cancelPoll = () => { if (pollTimer) clearTimeout(pollTimer); pollTimer = undefined; pollController?.abort(); pollController = undefined }
const message = (e: unknown, fallback: string) => e instanceof Error ? e.message : fallback
const current = (scope: AbortController) => open.value && workspaceReady() && pageController === scope && !scope.signal.aborted
const resetSelection = () => {
  accountController?.abort()
  context.value = undefined; models.value = []; model.value = ''; accountError.value = ''; accountLoading.value = false
}
const resetPage = () => {
  pageController?.abort(); pageController = undefined; reportRequest++
  cancelCatalog(); cancelPoll(); resetSelection()
  authorized.value = false; pageLoading.value = false; actionBusy.value = false
  pageError.value = ''; actionError.value = ''; notice.value = ''; catalogError.value = ''; catalogWarning.value = ''; reportsError.value = ''
  groupId.value = ''; targetId.value = ''; preset.value = 'deep'; protocol.value = ''; reports.value = []; selectedReport.value = ''; frameReportId.value = ''
}
const close = () => { resetPage(); open.value = false; minimized.value = false }
const waitForWorkspace = () => {
  resetPage(); minimized.value = false
  target.value = { reportId: target.value.reportId }
}

const loadCatalog = async () => {
  if (!open.value || !workspaceReady() || catalogLoading.value) return
  const sequence = ++catalogSequence, workspaceId = props.workspaceId, sourceSession = chanshuiCatalogSession(), token = getAccessToken(), previous = chanshuiCatalog.value
  const controller = new AbortController(); catalogController = controller
  const current = () => sequence === catalogSequence && !controller.signal.aborted && open.value && workspaceId === props.workspaceId && workspaceReady() && token === getAccessToken() && sourceSession === chanshuiCatalogSession()
  catalogLoading.value = true; catalogError.value = ''
  try {
    const value = await requestChanshui<{ catalog: unknown }>('catalog', {}, workspaceId, controller.signal)
    if (!current() || previous !== chanshuiCatalog.value) return
    const accepted = acceptChanshuiCatalog(workspaceId, value?.catalog, sourceSession, current)
    if (accepted) catalogWarning.value = accepted.warning
  } catch (e) {
    if (current() && previous === chanshuiCatalog.value) catalogError.value = `${e instanceof Error ? e.message : '读取分组和账号时中断，原因尚未返回，请检查后端日志'}。${catalog.value ? '已保留上次名单' : '当前仍没有名单'}；没有修改主站或开始检测。处理后请点击“更新分组和账号”重试。`
  } finally {
    if (sequence === catalogSequence) { catalogLoading.value = false; catalogController = undefined }
  }
}

const loadReports = async (scope: AbortController) => {
  const seq = ++reportRequest
  reportsError.value = ''
  try {
    const value = await requestChanshui<{ reports: ChanshuiReport[] }>('reports', {}, props.workspaceId, scope.signal)
    if (current(scope) && seq === reportRequest) {
      if (!Array.isArray(value.reports)) throw new Error('“我的报告”列表无法读取，请检查调度站后端版本后重试。')
      reports.value = value.reports
      if (selectedReport.value && !value.reports.some(report => report.reportId === selectedReport.value)) selectedReport.value = ''
    }
  } catch (e) {
    if (current(scope) && seq === reportRequest) reportsError.value = message(e, '读取“我的报告”失败，请检查调度站后重试；没有提交检测。')
  }
}
const showReport = (id: string) => { frameReportId.value = id; frameKey.value++; pageLoading.value = true }
const changeReport = () => { if (selectedReport.value) showReport(selectedReport.value) }

const readAccount = async (resetModel = true) => {
  accountController?.abort()
  context.value = undefined; models.value = []; accountError.value = ''
  if (resetModel) model.value = ''
  if (!groupId.value || !targetId.value || !workspaceReady()) { accountLoading.value = false; return }
  const scope = new AbortController()
  accountController = scope
  const workspace = props.workspaceId, token = getAccessToken(), target = targetId.value, group = groupId.value
  const same = () => accountController === scope && !scope.signal.aborted && open.value && workspaceReady() && workspace === props.workspaceId && token === getAccessToken() && target === targetId.value && group === groupId.value
  accountLoading.value = true
  try {
    const ctx = await requestChanshui<ChanshuiContext>('context', { targetId: target, groupId: group }, workspace, scope.signal)
    if (!same()) return
    context.value = ctx
    if (!ctx.canRun) { accountError.value = ctx.reason || '无法确认所选账号可检测，请到分组健康核查配置后重读。'; return }
    const value = await requestChanshui<{ models: { id: string }[] }>('models', { targetId: target, groupId: group, expectedContext: ctx.expectedContext }, workspace, scope.signal)
    if (!same()) return
    models.value = value.models
    if (!model.value) model.value = value.models[0]?.id ?? ''
  } catch (e) {
    if (same()) accountError.value = message(e, '读取账号或模型时中断，请检查分组健康和后端日志后重读；没有开始检测。')
  } finally { if (same()) accountLoading.value = false }
}
const selectGroup = () => { target.value = {}; targetId.value = ''; resetSelection() }
const selectAccount = () => { target.value = {}; void readAccount() }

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
const preparePage = async () => {
  if (!open.value || !workspaceReady() || pageController) return
  restoreChanshuiCatalog(props.workspaceId)
  if (!catalog.value) void loadCatalog()
  const scope = new AbortController()
  pageController = scope
  pageLoading.value = true
  pageError.value = ''
  try {
    await openChanshuiSession(scope.signal)
    if (!current(scope)) return
    authorized.value = true
    void loadReports(scope)
    schedulePoll()
  } catch (e) {
    if (current(scope)) {
      pageController = undefined; pageLoading.value = false
      pageError.value = message(e, '检测页登录未能确认，请检查网络后重新载入；没有开始检测。')
    }
  }
}
const launch = (event: Event) => {
  const payload = (event as CustomEvent<ChanshuiTargetInput>).detail ?? {}
  open.value = true
  minimized.value = false
  if (!workspaceReady()) { target.value = { reportId: payload.reportId }; waitForWorkspace(); return }
  const prefix = `sub2api:${props.workspaceId}:`
  const valid = typeof payload.targetId === 'string' && payload.targetId.startsWith(prefix) && Boolean(payload.targetId.slice(prefix.length).trim())
  target.value = valid ? payload : { reportId: payload.reportId }
  groupId.value = target.value.groupId ?? ''
  targetId.value = target.value.targetId ?? ''
  void preparePage()
  void readAccount()
  if (target.value.reportId && /^[a-f0-9]{32}$/.test(target.value.reportId)) showReport(target.value.reportId)
}
const restore = () => { if (!workspaceReady()) { waitForWorkspace(); return }; minimized.value = false }
const reload = () => {
  if (!workspaceReady()) { waitForWorkspace(); return }
  if (authorized.value) { frameKey.value++; pageLoading.value = true }
  else void preparePage()
}

const runAction = async (run: (scope: AbortController) => Promise<void>) => {
  const scope = pageController
  if (!scope || !current(scope) || !authorized.value || actionBusy.value) return
  actionBusy.value = true; actionError.value = ''; notice.value = ''
  try { await run(scope) }
  catch (e) { if (current(scope)) actionError.value = message(e, '操作没有返回结果，请检查检测服务日志并核查原报告，不要重复提交。') }
  finally { if (current(scope)) actionBusy.value = false }
}
const startDetect = () => {
  const ctx = context.value
  if (!ctx?.canRun || !model.value.trim() || accountLoading.value) return
  const input = { targetId: targetId.value, groupId: groupId.value, model: model.value.trim(), preset: preset.value, protocol: protocol.value, expectedContext: ctx.expectedContext }
  const name = accountName.value
  return runAction(async scope => {
    const result = await requestChanshui<ChanshuiAccepted>('detect', input, props.workspaceId, scope.signal)
    if (!current(scope)) return
    if (!result.reportId) throw new Error('没有收到新报告编号，请先查看下方报告，不要重复提交。')
    showReport(result.reportId)
    selectedReport.value = result.saved ? result.reportId : ''
    if (result.saved) {
      const report = { reportId: result.reportId, accountName: name, model: input.model, createdAt: new Date().toISOString() }
      reports.value = [report, ...reports.value.filter(item => item.reportId !== report.reportId)]
      void loadReports(scope)
    } else {
      reportRequest++ // a delayed initial read must not replace the unchanged list
      notice.value = result.message || `检测已提交（报告编号 ${result.reportId}），但没能记进“我的报告”，不能在这里重试；请不要重复提交。`
    }
  })
}
const retryReport = () => {
  const reportId = selectedReport.value
  if (!reportId) return
  return runAction(async scope => {
    await requestChanshui('retry', { reportId }, props.workspaceId, scope.signal)
    if (current(scope) && selectedReport.value === reportId) showReport(reportId)
  })
}
const startBatch = () => {
  if (!groupId.value || !model.value.trim() || (batch.value && !batch.value.done)) return
  const input = { groupId: groupId.value, model: model.value.trim(), preset: preset.value, protocol: protocol.value }
  return runAction(async scope => {
    const value = await requestChanshui<ChanshuiBatch>('start-batch', input, props.workspaceId, scope.signal)
    if (current(scope)) { batch.value = value; batchError.value = ''; schedulePoll() }
  })
}
const stopBatch = () => {
  const id = batch.value?.id
  if (!id || batch.value?.done || batch.value?.stopped) return
  cancelPoll()
  return runAction(async scope => {
    try {
      const value = await requestChanshui<ChanshuiBatch>('stop-batch', { batchId: id }, props.workspaceId, scope.signal)
      if (current(scope)) batch.value = value
    } finally { if (current(scope)) schedulePoll() }
  })
}
const batchState = { waiting: '等待中', running: '检测中', ended: '已结束', not_submitted: '未提交' }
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
    if (target.value.reportId) showReport(target.value.reportId)
    void preparePage()
  } else if (!open.value) openSharedReport()
})
watch(catalog, value => {
  if (!value || !groupId.value) return
  const found = value.groups.find(group => group.id === groupId.value)
  if (!found || (targetId.value && !found.accounts.some(account => account.targetId === targetId.value))) {
    target.value = {}; targetId.value = ''; if (!found) groupId.value = ''
    resetSelection(); accountError.value = '当前名单没有这个分组或账号，请点击“更新分组和账号”后重新选择；没有开始检测。'
  }
})
watch(() => batch.value?.done, done => { if (done && pageController && current(pageController)) void loadReports(pageController) })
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
  window.addEventListener(chanshuiOpenEvent, launch)
  window.addEventListener('storage', onStorage)
  unsubscribe = subscribeAuthSessionChange(onAuthChange)
})
onBeforeUnmount(() => {
  close(); unsubscribe?.()
  window.removeEventListener(chanshuiOpenEvent, launch)
  window.removeEventListener('storage', onStorage)
})
</script>

<template>
  <Teleport to="body">
    <div v-if="open" v-show="!minimized" class="fixed inset-0 z-[80] flex items-center justify-center bg-background/75 p-2 backdrop-blur-sm" data-testid="chanshui-host">
      <section role="dialog" aria-modal="true" aria-label="模型检测" class="flex h-[calc(100dvh-1rem)] w-[calc(100vw-1rem)] min-w-0 flex-col overflow-hidden rounded-xl border border-border bg-background shadow-xl">
        <header class="flex shrink-0 items-center justify-between gap-3 border-b border-border px-4 py-2">
          <div class="min-w-0"><h2 class="truncate text-sm font-semibold">模型检测<span v-if="target.accountName || accountName"> · {{ target.accountName || accountName }}</span></h2><p class="text-xs text-muted-foreground">只检测并保存结果，不会修改主站。已开始的检测不能中途停止。</p></div>
          <div class="flex shrink-0 items-center gap-1"><button type="button" class="rounded-md p-2 text-muted-foreground hover:bg-surface hover:text-foreground" aria-label="收起检测页" title="收起后检测继续；可在底部恢复页面" @click="minimized = true"><Minimize2 class="h-4 w-4" /></button><button type="button" class="rounded-md p-2 text-muted-foreground hover:bg-surface hover:text-foreground" aria-label="关闭检测页" title="关闭窗口不影响已开始的检测" @click="close"><X class="h-4 w-4" /></button></div>
        </header>
        <div v-if="!workspaceReady()" role="status" class="shrink-0 border-b border-border px-4 py-3 text-sm"><p>尚未确认当前工作区。确认后会继续打开；若一直停在这里，请刷新页面或重新选择工作区，再打开模型检测。也可点击「重试打开」检查已有结果，此时没有读取账号或开始检测。</p><button type="button" class="mt-2 rounded-md border border-border px-3 py-1.5" @click="preparePage">重试打开</button></div>
        <template v-else>
          <div class="max-h-[55dvh] shrink-0 space-y-2 overflow-auto border-b border-border px-4 py-2 text-xs">
            <div class="flex flex-wrap items-center gap-2">
              <button type="button" aria-label="更新分组和账号" class="control" :disabled="catalogLoading" @click="loadCatalog">更新分组和账号</button><p class="text-muted-foreground">优先使用本机上次保存的名单。更新只读取当前分组和账号，不会刷新分组健康、修改主站或开始检测。</p>
            </div>
            <p v-if="catalogLoading" role="status">正在读取分组和账号；已有名单仍可查看，此时没有开始检测。</p>
            <p v-if="catalogError" role="alert" class="text-destructive">{{ catalogError }}</p><p v-if="catalogWarning" role="status" class="text-amber-600">{{ catalogWarning }}</p>
            <div class="flex flex-wrap items-end gap-2">
              <label>分组 <select name="chanshui-group" v-model="groupId" class="control" @change="selectGroup"><option value="">请选择分组</option><option v-for="group in groupOptions" :key="group.id" :value="group.id">{{ group.name }}</option></select></label>
              <label>账号 <select name="chanshui-account" v-model="targetId" class="control" :disabled="!groupId" @change="selectAccount"><option value="">请选择账号</option><option v-for="account in accountOptions" :key="account.targetId" :value="account.targetId">{{ account.accountName }}</option></select></label>
              <label>模型 <input v-model="model" class="control" list="chanshui-model-options" maxlength="256" placeholder="选择或填写模型名称" /><datalist id="chanshui-model-options"><option v-for="item in models" :key="item.id" :value="item.id" /></datalist></label>
              <button type="button" class="control" :disabled="!targetId || accountLoading" title="读取所选账号的模型，不修改主站或开始检测" @click="readAccount(false)">重读模型</button>
              <label>接口格式 <select name="chanshui-protocol" v-model="protocol" class="control"><option value="">按模型优先原生</option><option value="openai">OpenAI 原生 (Responses)</option><option value="anthropic">Anthropic 原生 (Messages)</option><option value="chat">Chat Completions</option><option value="auto">自适应</option></select></label>
              <label>预设 <select name="chanshui-preset" v-model="preset" class="control"><option value="fast">极速验真</option><option value="standard">完整体检</option><option value="deep">深度取证</option></select></label>
            </div>
            <p class="text-muted-foreground">默认 GPT 使用 Responses，Claude 使用 Messages。深度取证包含完整体检和多轮缓存检测，耗时与消耗更高。</p>
            <p v-if="accountLoading" role="status">正在读取所选账号和模型，没有开始检测。</p><p v-if="accountError" role="alert" class="text-destructive">{{ accountError }}</p>
            <div class="flex flex-wrap items-center gap-2"><button type="button" class="control primary" :disabled="!authorized || !context?.canRun || !model.trim() || accountLoading || actionBusy" @click="startDetect">开始检测</button><p>用所选账号的地址和 Key 在本服务器上检测，不修改主站。</p></div>
            <div class="flex flex-wrap items-center gap-2"><label>我的报告 <select name="chanshui-my-report" v-model="selectedReport" class="control" @change="changeReport"><option value="">请选择报告</option><option v-for="report in reports" :key="report.reportId" :value="report.reportId">{{ report.accountName }} · {{ report.model }} · {{ report.reportId.slice(0, 8) }}</option></select></label><p>你在这里提交的报告。重试只对选中的这一份生效；在下方报告页里点到别的报告不会改变它。</p></div>
            <div v-if="reportsError" role="alert" class="text-destructive">{{ reportsError }} <button v-if="pageController" type="button" class="control" @click="loadReports(pageController)">重新读取我的报告</button></div>
            <div class="flex flex-wrap items-center gap-2"><button type="button" class="control" :disabled="!authorized || !selectedReport || actionBusy" @click="retryReport">重试失败项</button><p>只重跑“我的报告”里选中那一份失败的项，用原账号；账号地址或协议变了就不能重试，请新建检测。</p></div>
            <div class="flex flex-wrap items-center gap-2"><button type="button" class="control" :disabled="!authorized || !groupId || !model.trim() || actionBusy || Boolean(batch && !batch.done)" @click="startBatch">批量检测分组</button><p>分组里的账号都测所选模型，一个测完再测下一个，不修改主站。</p></div>
            <div v-if="batch" class="space-y-1">
              <div class="flex flex-wrap items-center gap-2"><button type="button" class="control" :disabled="batch.stopped || batch.done || actionBusy" @click="stopBatch">停止批量</button><p>不再提交还没开始的账号；已经开始的检测会继续到结束。</p></div>
              <ol aria-label="批量检测进度" class="max-h-24 overflow-auto"><li v-for="(item, index) in batch.items" :key="`${item.targetId}-${index}`">第 {{ index + 1 }}/{{ batch.items.length }} 个：{{ batchState[item.state] }}<span v-if="item.state === 'not_submitted' && item.message">（{{ item.message }}）</span> · {{ item.accountName }}<span v-if="item.state !== 'not_submitted' && item.message"> · {{ item.message }}</span></li></ol>
              <p v-if="batchError" role="alert" class="text-destructive">{{ batchError }}</p>
            </div>
            <p v-if="actionError" role="alert" class="text-destructive">{{ actionError }}</p><p v-if="notice" role="status" class="text-amber-600">{{ notice }}</p>
          </div>
          <div v-if="pageError || pageLoading" class="shrink-0 border-b border-border px-4 py-3 text-sm" role="status"><p :class="pageError ? 'text-destructive' : 'text-muted-foreground'">{{ pageError || '正在打开检测页；此时没有提交检测。' }}</p><button v-if="pageError" type="button" class="control mt-2 inline-flex items-center gap-2" @click="reload"><RotateCw class="h-4 w-4" />重新载入页面</button></div>
          <iframe v-if="authorized" :key="frameKey" :src="frameSrc" title="账号模型检测" class="min-h-0 w-full flex-1 border-0" referrerpolicy="same-origin" @load="pageLoading = false" />
        </template>
      </section>
    </div>
    <div v-if="open && minimized" class="fixed bottom-4 right-4 z-[81] flex max-w-[calc(100vw-2rem)] items-center rounded-lg border border-border bg-background shadow-lg" data-testid="chanshui-minimized"><button type="button" class="min-w-0 px-4 py-3 text-left text-sm" @click="restore"><span class="block truncate font-medium">模型检测<span v-if="target.accountName || accountName"> · {{ target.accountName || accountName }}</span></span><span class="block text-xs text-muted-foreground">已收起，恢复后查看最新结果。</span></button><button type="button" class="mr-1 rounded-md p-2 text-muted-foreground hover:bg-surface" aria-label="关闭收起的检测页" @click="close"><X class="h-4 w-4" /></button></div>
  </Teleport>
</template>

<style scoped>
.control { @apply max-w-full rounded-md border border-border bg-background px-2 py-1.5 disabled:opacity-50; }
.primary { @apply border-primary bg-primary text-primary-foreground; }
</style>
