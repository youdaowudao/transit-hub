<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { RefreshCw } from 'lucide-vue-next'
import { Button } from '@/components/ui/button'
import { readMainAccountSync, saveMainAccountSync, type MainAccountCheckScope, type MainAccountSyncSettings } from '../../api/settings'
import { safeScopedErrorText } from '../../utils/scopedErrorText'

const props = defineProps<{ scope: MainAccountCheckScope; switching?: boolean }>()
const saved = ref<MainAccountSyncSettings>()
const enabled = ref(true)
const minutes = ref<number | ''>(30)
const valid = computed(() => typeof minutes.value === 'number' && Number.isInteger(minutes.value) && minutes.value >= 10 && minutes.value <= 360)
const dirty = computed(() => saved.value && (saved.value.enabled !== enabled.value || saved.value.intervalMinutes !== minutes.value))
const error = ref('')
const message = ref('')
const busy = ref(false)
let controller: AbortController | undefined
const stamp = (value?: string) => value && Number.isFinite(Date.parse(value))
  ? new Intl.DateTimeFormat('zh-CN', { timeZone: 'Asia/Singapore', dateStyle: 'short', timeStyle: 'short' }).format(new Date(value))
  : '暂无记录'

async function refresh(save = false) {
  if (busy.value || props.switching || (save && (!saved.value || !valid.value))) return
  busy.value = true
  error.value = ''
  message.value = ''
  const scope = { ...props.scope }
  const request = new AbortController()
  controller = request
  try {
    const data = save
      ? await saveMainAccountSync(scope, enabled.value, Number(minutes.value), request.signal)
      : await readMainAccountSync(scope, request.signal)
    if (request.signal.aborted) return
    if (data.workspaceAdminAccountId !== scope.workspaceAdminAccountId || data.workspaceCreatedAt !== scope.workspaceCreatedAt ||
      typeof data.enabled !== 'boolean' || !Number.isInteger(data.intervalMinutes)) throw new Error('请重新读取当前工作区的同步设置。')
    saved.value = save ? { ...data, latest: saved.value?.latest } : data
    enabled.value = data.enabled
    minutes.value = data.intervalMinutes
    if (save) message.value = data.enabled ? '已保存，将在下一次检查时按新间隔同步。' : '已关闭主站资料同步。'
  } catch (err) {
    if (!request.signal.aborted) {
      error.value = (save ? '保存结果未确认，请重新读取。' : '读取同步设置失败，请重新读取。') + safeScopedErrorText(err instanceof Error ? err.message : '')
      saved.value = undefined
    }
  } finally {
    if (!request.signal.aborted) busy.value = false
  }
}
watch(() => [props.scope.workspaceAdminAccountId, props.scope.workspaceCreatedAt, props.switching], () => {
  controller?.abort()
  saved.value = undefined
  busy.value = false
  error.value = ''
  message.value = ''
  if (!props.switching) void refresh()
}, { immediate: true, flush: 'sync' })
onBeforeUnmount(() => controller?.abort())
</script>

<template>
  <section class="space-y-4 rounded-2xl border border-border/50 bg-card p-5 shadow-sm" data-testid="main-account-sync-settings">
    <div class="flex items-start gap-3">
      <div class="shrink-0 rounded-xl bg-blue-500/10 p-2 text-blue-500"><RefreshCw class="size-5" /></div>
      <div class="space-y-1">
        <h4 class="text-sm font-semibold">主站账号资料同步</h4>
        <p class="text-xs leading-5 text-muted-foreground">定时读取账号名称、分组和调度状态，按请求号核实上游对接。只更新调度站的记录。</p>
      </div>
    </div>
    <p v-if="error || saved?.problem" role="alert" class="text-sm text-warning">{{ error || saved?.problem }}</p>
    <fieldset v-if="saved" :disabled="busy || switching" class="flex flex-wrap items-center gap-4 text-sm">
      <label class="flex items-center gap-2"><input v-model="enabled" type="checkbox" class="accent-primary" />开启自动同步</label>
      <label class="flex items-center gap-2">每 <input v-model.number="minutes" type="number" min="10" max="360" step="1" aria-label="主站账号同步间隔" class="h-9 w-24 rounded-lg border border-border bg-surface px-2" /> 分钟</label>
      <Button :disabled="!valid || !dirty" type="button" @click="refresh(true)">保存同步设置</Button>
      <p v-if="!valid" class="w-full text-xs text-warning">请填写 10 到 360 之间的整数分钟。</p>
    </fieldset>
    <p v-if="saved?.latest" class="text-xs leading-5 text-muted-foreground">最近同步 {{ stamp(saved.latest.startedAt) }}（新加坡时间） · 更新 {{ saved.latest.updated }} 条 · 新登记 {{ saved.latest.registered }} 条 <br />主站资料同步最近成功时间 {{ saved.latest.lastSuccessAt ? stamp(saved.latest.lastSuccessAt) : '从未成功' }}<br />请求号核对失败 {{ saved.latest.verificationFailures ?? 0 }} 个账号<br v-if="saved.latest.error" />{{ saved.latest.error }}</p>
    <p v-else-if="saved" class="text-xs text-muted-foreground">本工作区尚无同步记录。</p>
    <p v-if="message && !dirty" role="status" class="text-sm text-emerald-600">{{ message }}</p>
    <Button type="button" variant="secondary" size="sm" :disabled="busy || switching" @click="refresh()">{{ busy ? '正在处理…' : '重新读取同步设置' }}</Button>
  </section>
</template>
