<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { Button } from '@/components/ui/button'
import { t, te } from '@/locales'
import {
  readRegistrationSettings, saveRegistrationSettings, validRegistrationTime,
  type MainAccountCheckScope, type RegistrationConfig, type RegistrationSettings,
} from '../../api/settings'
import { safeScopedErrorText as safe } from '../../utils/scopedErrorText'

const props = defineProps<{ scope: MainAccountCheckScope; switching?: boolean }>()
const saved = ref<RegistrationSettings>()
const draft = ref<RegistrationConfig>({ enabled: false, time: '' })
const busy = ref<'read' | 'save' | null>(null)
const error = ref('')
const success = ref('')
const uncertain = ref(false)
let controller: AbortController | undefined
const dirty = computed(() => saved.value && (draft.value.enabled !== saved.value.enabled || draft.value.time !== saved.value.time))
const canSave = computed(() => saved.value && !busy.value && !uncertain.value && !props.switching &&
  (dirty.value || saved.value.configError) && validRegistrationTime(draft.value.time))
const recent = computed(() => saved.value?.recentScheduled)
const summary = computed(() => recent.value?.newAPIGroupRegistration)
const nextStep = computed(() => safe(recent.value?.next) || summary.value?.issues?.[0]?.next)
const status = computed(() => {
  const row = recent.value
  if (!row) return '近两天没有执行记录。'
  if (summary.value === null || (['success', 'partial'].includes(row.status) && !summary.value)) {
    return '登记统计无法确认，请重新读取。'
  }
  switch (row.status) {
    case 'running': return '正在检查分组，稍后重新读取可查看结果。'
    case 'success': return '已全部确认。'
    case 'partial': return '部分账号未确认，其他账号的结果保留。'
    case 'failed': return '登记未完成。'
    case 'skipped': return '本轮没有适用的对接，未发送登记。'
    default: return '上次执行结果未知，请稍后重新读取。'
  }
})
const scheduledAt = computed(() => {
  if (!recent.value) return ''
  const date = new Date(recent.value.scheduledAt)
  return Number.isFinite(date.getTime())
    ? new Intl.DateTimeFormat('zh-CN', { timeZone: 'Asia/Singapore', dateStyle: 'short', timeStyle: 'short' }).format(date)
    : '时间未确认'
})

const request = async (operation: 'read' | 'save') => {
  if (busy.value || props.switching || (operation === 'save' && !canSave.value)) return
  const scope = { ...props.scope }
  const config = { ...draft.value }
  const current = new AbortController()
  controller = current
  busy.value = operation
  error.value = success.value = ''
  const saving = operation === 'save'
  try {
    const data = saving
      ? await saveRegistrationSettings(scope, config, current.signal)
      : await readRegistrationSettings(scope, current.signal)
    if (current.signal.aborted) return
    if (data?.workspaceAdminAccountId !== scope.workspaceAdminAccountId || data.workspaceCreatedAt !== scope.workspaceCreatedAt ||
        typeof data.enabled !== 'boolean' || !validRegistrationTime(data.time) ||
        (saving && (data.enabled !== config.enabled || data.time !== config.time))) {
      throw new Error('返回的工作区或计划与请求不符')
    }
    if (saving) {
      saved.value = { ...saved.value, ...scope, ...config, configError: '' }
      success.value = data.enabled ? '已保存，下次按新设置执行。' : '已关闭定时登记，已有登记保留。'
    } else {
      saved.value = data
      draft.value = { enabled: data.enabled, time: data.time }
    }
    uncertain.value = false
  } catch (err) {
    if (current.signal.aborted) return
    const key = err instanceof Error && !(err instanceof SyntaxError) ? err.message : ''
    const reason = safe(te(key) ? t(key) : key) || '未取得完整的返回内容'
    if (saving) {
      uncertain.value = true
      error.value = reason.includes('未保存') || reason.includes('未修改设置') || reason.includes('未能确认设置是否保存')
        ? reason : '未能确认设置是否保存，请重新读取后再决定是否重试。' + reason
    } else {
      error.value = '登记设置读取失败，' + reason + '。请重新读取。'
    }
  } finally {
    if (controller === current) busy.value = null
  }
}

watch(() => [props.scope.workspaceAdminAccountId, props.scope.workspaceCreatedAt, props.switching] as const, () => {
  controller?.abort()
  busy.value = null
  saved.value = undefined
  draft.value = { enabled: false, time: '' }
  uncertain.value = false
  error.value = success.value = ''
  if (!props.switching) void request('read')
}, { immediate: true, flush: 'sync' })
onBeforeUnmount(() => controller?.abort())
</script>

<template>
  <section data-testid="newapi-group-registration" class="rounded-xl border border-border/60 bg-card text-sm shadow-sm">
    <div class="space-y-4 p-5 sm:p-6">
      <div class="flex flex-wrap items-center justify-between gap-3">
        <h3 class="text-lg font-semibold">自动登记 New API 分组</h3>
        <label v-if="saved" class="flex cursor-pointer items-center gap-2 font-medium">
          <input v-model="draft.enabled" type="checkbox" :disabled="!!busy || switching || uncertain" class="size-4 accent-primary" />
          启用定时登记
        </label>
      </div>
      <p class="max-w-3xl leading-6 text-muted-foreground">开启后，系统每天检查上游 Key 的实际分组，只有缺少登记或分组变化时才更新主站。关闭后仍保留已有登记，新建账号仍按原规则登记。</p>
      <p v-if="busy === 'read'" role="status">正在读取登记设置…</p>
      <p v-if="error" role="alert" class="break-words text-warning">{{ error }}</p>
      <p v-if="saved?.configError" role="alert" class="text-warning">{{ safe(saved.configError) }}</p>
      <template v-if="saved">
        <label class="flex flex-wrap items-center gap-3 font-medium">
          每天执行时间（新加坡时间）
          <input v-model="draft.time" type="time" :disabled="!!busy || switching || uncertain"
            class="h-10 rounded-md border border-border bg-background px-3 tabular-nums" />
        </label>
        <p v-if="!validRegistrationTime(draft.time)" class="text-warning">请输入 00:00 至 23:59 的时间，设置尚未保存。</p>
        <p class="text-xs leading-5 text-muted-foreground">每天最多执行一次，改时间不会补跑。无需打开分组健康。保存只修改当前工作区的计划。本轮已经开始的任务会继续。</p>
        <div class="flex flex-wrap items-center gap-3">
          <Button data-save-registration type="button" :disabled="!canSave" @click="request('save')">{{ busy === 'save' ? '正在保存…' : '保存登记设置' }}</Button>
          <span v-if="dirty && !uncertain" class="text-muted-foreground">设置尚未保存。</span>
          <span v-else-if="success" class="text-emerald-600" role="status">{{ success }}</span>
        </div>
      </template>
      <p class="max-w-3xl text-xs leading-5 text-muted-foreground">登记用于主站显示公开倍率。主站会关闭 New API 不适用的旧成本和名称同步开关，不修改实际成本倍率、账号名称、备注或调度。</p>
    </div>
    <div class="space-y-3 break-words border-t border-border/60 p-5 sm:p-6">
      <div class="flex flex-wrap items-center justify-between gap-3">
        <h4 class="font-semibold">最近一次定时登记</h4>
        <Button data-read-registration type="button" variant="secondary" size="sm" :disabled="!!busy || switching" @click="request('read')">重新读取</Button>
      </div>
      <p class="text-xs text-muted-foreground">重新读取会载入已保存的设置和最近结果，放弃未保存的修改，不会发送登记。</p>
      <p v-if="saved?.recentReadError" class="text-warning">最近结果读取失败，{{ safe(saved.recentReadError) }}。可重新读取，已保存的设置仍有效。</p>
      <template v-else-if="saved">
        <p v-if="scheduledAt" class="text-xs text-muted-foreground">计划时间（新加坡时间） {{ scheduledAt }}</p>
        <p>{{ status }}</p>
        <p v-if="summary" class="font-medium tabular-nums">已更新 {{ summary.updated }}，无需更新 {{ summary.unchanged }}，未确认 {{ summary.unconfirmed }}</p>
        <p v-if="recent?.reason">{{ safe(recent.reason) }}</p>
        <p v-if="summary?.issues?.length">{{ summary.issues[0]?.detail }}</p>
        <p v-if="summary && summary.unconfirmed > 1" class="text-xs text-muted-foreground">仅显示第一项未确认原因。</p>
        <p v-if="!uncertain && !saved.enabled">计划已关闭，不再自动检查。</p>
        <template v-else-if="!uncertain">
          <p v-if="nextStep && (recent?.status !== 'partial' || nextStep !== '计划开启时，下次执行会重新检查分组。')">{{ nextStep }}</p>
          <p v-if="recent?.status === 'partial' && summary">下次会重新检查，无需到分组健康刷新。</p>
        </template>
      </template>
    </div>
  </section>
</template>
