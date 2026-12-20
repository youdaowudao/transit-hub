<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { Bot, Check, CircleAlert } from 'lucide-vue-next'
import { useAdminAccounts } from '../composables/useAdminAccounts'
import { requestJson } from '../api/adminRequest'
import { t } from '@/locales'

type AICallSettings = { workspaceId: string; userId: string; enabled: boolean; configured: boolean }
const { currentAccount, isSwitching, isCurrentAccountSession } = useAdminAccounts()
const workspaceId = computed(() => currentAccount.value?.id ?? '')
const config = ref<AICallSettings | null>(null)
const loading = ref(false)
const saving = ref(false)
const error = ref('')
const saved = ref(false)
let generation = 0
const ready = computed(() => !!workspaceId.value && isCurrentAccountSession(workspaceId.value) && !isSwitching.value)
const canChange = computed(() => ready.value && currentAccount.value?.platform === 'sub2api' && config.value?.workspaceId === workspaceId.value && !loading.value && !saving.value)
const message = (err: unknown) => err instanceof Error ? t(err.message) : '操作失败，请刷新页面后重试。'

const load = async () => {
  const current = ++generation
  config.value = null; error.value = ''; saved.value = false; loading.value = false; saving.value = false
  if (!ready.value) return
  loading.value = true
  try {
    const result = await requestJson<AICallSettings>('/settings/ai-call')
    if (current === generation && ready.value && result.workspaceId === workspaceId.value) config.value = result
  } catch (err) { if (current === generation) error.value = message(err) }
  finally { if (current === generation) loading.value = false }
}
watch([workspaceId, ready], load, { immediate: true })

const toggle = async () => {
  if (!canChange.value || !config.value) return
  const current = generation
  saving.value = true; error.value = ''; saved.value = false
  try {
    const result = await requestJson<AICallSettings>('/settings/ai-call', {
      method: 'PUT', body: JSON.stringify({ workspaceId: workspaceId.value, enabled: !config.value.enabled }),
    })
    if (current === generation && ready.value && result.workspaceId === workspaceId.value) { config.value = result; saved.value = true }
  } catch (err) { if (current === generation) error.value = message(err) }
  finally { if (current === generation) saving.value = false }
}
</script>

<template>
  <div class="space-y-5 p-4 md:p-6">
    <div>
      <h1 class="text-xl font-semibold">AI 调用</h1>
      <p class="mt-1 text-sm text-muted-foreground">为当前工作区开放 AI 可使用的功能。业务密钥由调度站在服务端使用。</p>
    </div>
    <section class="rounded-lg border border-border bg-card p-5">
      <div class="flex items-start gap-3">
        <Bot class="mt-0.5 size-5 text-muted-foreground" />
        <div>
          <div class="flex items-center gap-3">
              <h2 class="font-medium">模型检测</h2>
              <button type="button" role="switch" aria-label="AI 模型检测权限" :aria-checked="config?.enabled ?? false" :disabled="!canChange" data-testid="ai-detection-switch"
                class="relative inline-flex h-6 w-11 shrink-0 items-center rounded-full transition-colors disabled:cursor-not-allowed disabled:opacity-50"
                :class="config?.enabled ? 'bg-primary' : 'bg-muted-foreground/40'" @click="toggle">
                <span class="absolute left-0.5 size-5 rounded-full bg-white shadow transition-transform" :class="config?.enabled ? 'translate-x-5' : 'translate-x-0'" />
              </button>
          </div>
          <p class="mt-1 text-sm text-muted-foreground">允许 AI 提交检测、排队执行，查看实时进度、完整报告、报错及按时间查询历史报告。</p>
          <p class="mt-1 text-sm text-muted-foreground">检测会向所选上游账号发出付费请求。关闭权限会停止尚未提交的排队任务，已开始的检测继续完成。</p>
        </div>
      </div>
      <p v-if="loading || saving" class="mt-4 text-sm text-muted-foreground" role="status">{{ saving ? '正在保存权限…' : '正在读取权限…' }}</p>
      <p v-else-if="saved" class="mt-4 flex items-center gap-1 text-sm text-green-600" role="status"><Check class="size-4" />权限已保存</p>
      <p v-if="error" class="mt-4 flex items-center gap-1 text-sm text-destructive" role="alert"><CircleAlert class="size-4" />{{ error }} <button type="button" class="ml-2 underline" @click="load">重新读取</button></p>
      <p v-if="currentAccount?.platform !== 'sub2api'" class="mt-4 text-sm text-muted-foreground">请选择 Sub2API 工作区后开启模型检测。</p>
    </section>
    <section v-if="config" class="space-y-3 rounded-lg border border-border bg-card p-5">
      <h2 class="font-medium">连接信息</h2>
      <p class="text-sm" :class="config.configured ? 'text-green-600' : 'text-muted-foreground'">{{ config.configured ? '独立 AI 调用凭证已配置' : '独立 AI 调用凭证尚未配置。请由管理员在服务器端完成一次性配置。' }}</p>
      <p v-if="!config.configured" class="text-xs text-muted-foreground">服务器配置项为 TRANSITHUB_AI_CALL_USER_ID（下方授权用户 ID）和 TRANSITHUB_AI_CALL_TOKEN_SHA256（以 th-ai- 开头的专用随机凭证的 SHA-256 摘要）。调用程序应从受保护的位置使用凭证。</p>
      <dl class="grid gap-2 text-sm md:grid-cols-[120px_1fr]">
        <dt class="text-muted-foreground">工作区 ID</dt><dd class="break-all font-mono">{{ config.workspaceId }}</dd>
        <dt class="text-muted-foreground">授权用户 ID</dt><dd class="break-all font-mono">{{ config.userId }}</dd>
        <dt class="text-muted-foreground">调用入口</dt><dd class="font-mono">/api/ai/</dd>
      </dl>
      <p class="text-sm text-muted-foreground">使用专用调用凭证访问模型检测接口，凭证由受信任的调用程序提供。开启权限后即可使用当前工作区内的账号。</p>
      <div class="space-y-1 overflow-x-auto rounded-md bg-muted p-3 text-xs font-mono">
        <div>GET /api/ai/detection-targets?workspaceId=…</div>
        <div>POST /api/ai/detections</div>
        <div>GET /api/ai/detections/&lt;requestId&gt;?workspaceId=…</div>
        <div>GET /api/ai/reports?workspaceId=…&amp;from=…&amp;to=…</div>
        <div>GET /api/ai/reports/&lt;reportId&gt;?workspaceId=…</div>
        <div>GET /api/ai/reports/&lt;reportId&gt;/vision.png?workspaceId=…</div>
      </div>
      <p class="text-xs text-muted-foreground">提交参数为 workspaceId、requestId、accountId、groupId、model、preset（fast / standard / deep）。重复提交同一 requestId 会返回原任务。历史时间使用含时区的 RFC3339 格式，开始时间包含、结束时间不包含，报告保存 30 天。</p>
    </section>
  </div>
</template>
