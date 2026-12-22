<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { Bot, Check, CircleAlert } from 'lucide-vue-next'
import { useAdminAccounts } from '../composables/useAdminAccounts'
import { requestJson } from '../api/adminRequest'
import { t } from '@/locales'

type CaddySource = { id: string; name: string; hosts: string[]; runtime: boolean; available: boolean; accessAvailable?: boolean; runtimeEntryAvailable?: boolean; reason?: string }
type CaddyConfig = { accessFile: string; hosts: string[]; runtime: boolean }
type AICallSettings = { workspaceId: string; enabled: boolean; allowedIp: string; ipSource: "direct" | "cloudflare"; directIp: string; cloudflareIp: string; available: boolean; upstreamReadEnabled?: boolean; upstreamReadAvailable?: boolean; mainReadEnabled?: boolean; mainReadDetailsEnabled?: boolean; mainReadAvailable?: boolean; caddyReadEnabled?: boolean; caddyReadAvailable?: boolean; caddyReadReason?: string; caddySources?: CaddySource[] | null; caddyConfig?: CaddyConfig; caddyConfigEditable?: boolean }
const { currentAccount, isSwitching, isCurrentAccountSession } = useAdminAccounts()
const workspaceId = computed(() => currentAccount.value?.id ?? '')
const config = ref<AICallSettings | null>(null)
const loading = ref(false)
const saving = ref(false)
const error = ref('')
const saved = ref(false)
const allowedIp = ref('')
const ipSource = ref<'direct' | 'cloudflare'>('direct')
const caddyFile = ref('')
const caddyHosts = ref('')
const caddyRuntime = ref(false)
const caddyAccessAvailable = computed(() => config.value?.caddySources?.some(source => source.accessAvailable ?? source.available) ?? false)
const currentIP = computed(() => ipSource.value === 'cloudflare' ? config.value?.cloudflareIp : config.value?.directIp)
let generation = 0
const ready = computed(() => !!workspaceId.value && isCurrentAccountSession(workspaceId.value) && !isSwitching.value)
const canChange = computed(() => ready.value && currentAccount.value?.platform === 'sub2api' && config.value?.workspaceId === workspaceId.value && !loading.value && !saving.value)
const message = (err: unknown) => err instanceof Error ? t(err.message) : '操作失败，请刷新页面后重试。'
const applySettings = (result: AICallSettings) => {
  config.value = result
  allowedIp.value = result.allowedIp
  ipSource.value = result.ipSource
  caddyFile.value = result.caddyConfig?.accessFile ?? ''
  caddyHosts.value = result.caddyConfig?.hosts.join('\n') ?? ''
  caddyRuntime.value = result.caddyConfig?.runtime ?? false
}

const load = async () => {
  const current = ++generation
  config.value = null; allowedIp.value = ''; ipSource.value = 'direct'; error.value = ''; saved.value = false; loading.value = false; saving.value = false
  if (!ready.value) return
  loading.value = true
  try {
    const result = await requestJson<AICallSettings>('/settings/ai-call')
    if (current === generation && ready.value && result.workspaceId === workspaceId.value) applySettings(result)
  } catch (err) { if (current === generation) error.value = message(err) }
  finally { if (current === generation) loading.value = false }
}
watch([workspaceId, ready], load, { immediate: true })

const persist = async (fields: Record<string, unknown>) => {
  if (!canChange.value || !config.value) return
  const current = generation
  saving.value = true; error.value = ''; saved.value = false
  try {
    const result = await requestJson<AICallSettings>('/settings/ai-call', {
      method: 'PUT', body: JSON.stringify({ workspaceId: workspaceId.value, ...fields }),
    })
    if (current === generation && ready.value && result.workspaceId === workspaceId.value) { applySettings(result); saved.value = true }
  } catch (err) { if (current === generation) error.value = message(err) }
  finally { if (current === generation) saving.value = false }
}
const save = (enabled: boolean, ip = allowedIp.value, source = ipSource.value, upstreamRead = false, readField?: "mainReadEnabled" | "mainReadDetailsEnabled" | "caddyReadEnabled") => persist({
  [readField ?? (upstreamRead ? 'upstreamReadEnabled' : 'enabled')]: enabled,
  allowedIp: ip.trim(),
  ipSource: source,
})
const saveCaddyConfig = () => persist({ caddyConfig: {
  accessFile: caddyFile.value.trim(), hosts: caddyHosts.value.split(/[\s,，]+/).filter(Boolean), runtime: caddyRuntime.value,
} })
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
                :class="config?.enabled ? 'bg-primary' : 'bg-muted-foreground/40'" @click="config && save(!config.enabled, config.enabled ? config.allowedIp : allowedIp, config.enabled ? config.ipSource : ipSource)">
                <span class="absolute left-0.5 size-5 rounded-full bg-white shadow transition-transform" :class="config?.enabled ? 'translate-x-5' : 'translate-x-0'" />
              </button>
          </div>
          <p class="mt-1 text-sm text-muted-foreground">允许 AI 提交检测、排队执行，查看实时进度、完整报告、报错及按时间查询历史报告。</p>
          <p class="mt-1 text-sm text-muted-foreground">默认深度取证，GPT 和 Claude 优先使用原生接口。AI 可自行选择检测方案、接口格式及高级设置。检测会向所选上游账号发出付费请求，深度取证耗时与消耗较高。关闭权限会停止尚未提交的排队任务，已开始的检测继续完成。</p>
        </div>
      </div>
      <div class="mt-5 border-t border-border pt-5">
        <div class="flex items-center gap-3">
          <h2 class="font-medium">上游数据读取（站点、报价、账单、性能与经营分析）</h2>
          <button type="button" role="switch" aria-label="AI 上游数据读取权限" :aria-checked="config?.upstreamReadEnabled ?? false" :disabled="!canChange || !config?.upstreamReadAvailable" data-testid="ai-upstream-read-switch"
            class="relative inline-flex h-6 w-11 shrink-0 items-center rounded-full transition-colors disabled:cursor-not-allowed disabled:opacity-50"
            :class="config?.upstreamReadEnabled ? 'bg-primary' : 'bg-muted-foreground/40'"
            @click="config && save(!config.upstreamReadEnabled, config.upstreamReadEnabled ? config.allowedIp : allowedIp, config.upstreamReadEnabled ? config.ipSource : ipSource, true)">
            <span class="absolute left-0.5 size-5 rounded-full bg-white shadow transition-transform" :class="config?.upstreamReadEnabled ? 'translate-x-5' : 'translate-x-0'" />
          </button>
        </div>
        <p class="mt-1 text-sm text-muted-foreground">允许此 IP 查询当前工作区上游站点、分组、模型报价、Key 用量、消费与错误退款账单、性能、倍率及费用历史。分组利润同时需要主站运营读取权限。账单支持按条件分页、单笔和请求号查询，具体记录以站方提供为准。Key 仅显示脱敏值。仅查询现有记录，不修改主站或发送模型请求。各功能共用来源 IP。</p>
        <p class="mt-1 text-sm text-muted-foreground">上游站点、报价、账单、性能及经营查询入口 <code>/api/ai/upstream-query</code></p>
        <p v-if="config && !config.upstreamReadAvailable" class="mt-1 text-sm text-muted-foreground">当前服务未提供上游数据读取，请检查服务版本。</p>
        <p v-if="config?.upstreamReadEnabled" class="mt-1 text-sm text-green-600">AI 上游数据读取已开放</p>
      </div>
      <div class="mt-5 border-t border-border pt-5">
        <div class="flex items-center gap-3">
          <h2 class="font-medium">主站运营读取</h2>
          <button type="button" role="switch" aria-label="AI 主站运营读取权限" :aria-checked="config?.mainReadEnabled ?? false" :disabled="!canChange || !config?.mainReadAvailable" data-testid="ai-main-read-switch"
            class="relative inline-flex h-6 w-11 shrink-0 items-center rounded-full transition-colors disabled:cursor-not-allowed disabled:opacity-50"
            :class="config?.mainReadEnabled ? 'bg-primary' : 'bg-muted-foreground/40'"
            @click="config && save(!config.mainReadEnabled, config.mainReadEnabled ? config.allowedIp : allowedIp, config.mainReadEnabled ? config.ipSource : ipSource, false, 'mainReadEnabled')">
            <span class="absolute left-0.5 size-5 rounded-full bg-white shadow transition-transform" :class="config?.mainReadEnabled ? 'translate-x-5' : 'translate-x-0'" />
          </button>
        </div>
        <p class="mt-1 text-sm text-muted-foreground">允许此 IP 查询当前工作区主站的运营统计、用户资料、错误、账号配置、视频任务及可用账单记录，不修改主站或发起模型请求。关闭后停止后续读取。</p>
        <p class="mt-1 text-sm text-muted-foreground">主站查询入口 <code>/api/ai/main-query</code></p>
        <p v-if="config && !config.mainReadAvailable" class="mt-1 text-sm text-muted-foreground">当前服务未提供主站运营读取，请检查服务版本。</p>
        <p v-if="config?.mainReadEnabled" class="mt-1 text-sm text-green-600">AI 主站运营读取已开放</p>
        <div v-if="config?.mainReadEnabled" class="mt-3 pl-3 border-l border-border">
          <div class="flex items-center gap-3">
            <h3 class="text-sm font-medium">主站明细读取</h3>
            <button type="button" role="switch" aria-label="AI 主站明细读取权限" :aria-checked="config?.mainReadDetailsEnabled ?? false" :disabled="!canChange || !config?.mainReadAvailable" data-testid="ai-main-details-switch"
              class="relative inline-flex h-6 w-11 shrink-0 items-center rounded-full transition-colors disabled:cursor-not-allowed disabled:opacity-50"
              :class="config?.mainReadDetailsEnabled ? 'bg-primary' : 'bg-muted-foreground/40'"
              @click="config && save(!config.mainReadDetailsEnabled, config.allowedIp, config.ipSource, false, 'mainReadDetailsEnabled')">
              <span class="absolute left-0.5 size-5 rounded-full bg-white shadow transition-transform" :class="config?.mainReadDetailsEnabled ? 'translate-x-5' : 'translate-x-0'" />
            </button>
          </div>
          <p class="mt-1 text-sm text-muted-foreground">允许读取当前主站的管理员用量明细和用户 Key 业务信息，Hub 仅提供脱敏后的 Key 显示值。未开启时其他运营统计照常查询；更换主站连接后需重新授权。</p>
        </div>
      </div>
      <div class="mt-5 border-t border-border pt-5">
        <div class="flex items-center gap-3">
          <h2 class="font-medium">Caddy 日志读取</h2>
          <button type="button" role="switch" aria-label="AI Caddy 日志读取权限" :aria-checked="config?.caddyReadEnabled ?? false" :disabled="!canChange" data-testid="ai-caddy-read-switch"
            class="relative inline-flex h-6 w-11 shrink-0 items-center rounded-full transition-colors disabled:cursor-not-allowed disabled:opacity-50"
            :class="config?.caddyReadEnabled ? 'bg-primary' : 'bg-muted-foreground/40'"
            @click="config && save(!config.caddyReadEnabled, config.caddyReadEnabled ? config.allowedIp : allowedIp, config.caddyReadEnabled ? config.ipSource : ipSource, false, 'caddyReadEnabled')">
            <span class="absolute left-0.5 size-5 rounded-full bg-white shadow transition-transform" :class="config?.caddyReadEnabled ? 'translate-x-5' : 'translate-x-0'" />
          </button>
        </div>
        <p class="mt-1 text-sm text-muted-foreground">允许此 IP 查询已授权的 Caddy 访问和运行日志，按用户或请求编号排查故障。查询只读取日志，不修改主站或服务器。</p>
        <p class="mt-1 text-sm text-muted-foreground">查询入口 <code>/api/ai/caddy-query</code></p>
        <div v-if="config?.caddyConfigEditable" class="mt-3 max-w-2xl space-y-3 text-sm">
          <label class="block space-y-1"><span>本机访问日志文件</span><input v-model="caddyFile" :disabled="!canChange" class="block w-full rounded-md border border-border bg-background px-3 py-2" aria-label="Caddy 日志文件" /></label>
          <label class="block space-y-1"><span>主站对外域名（每行一个）</span><textarea v-model="caddyHosts" :disabled="!canChange" rows="2" class="block w-full rounded-md border border-border bg-background px-3 py-2" aria-label="Caddy 主站域名" /></label>
          <label class="flex items-center gap-2"><input v-model="caddyRuntime" :disabled="!canChange" type="checkbox" />允许读取本机 Caddy 服务运行日志</label>
          <button type="button" :disabled="!canChange" class="rounded-md bg-primary px-4 py-2 text-primary-foreground disabled:opacity-50" @click="saveCaddyConfig">保存日志配置</button>
        </div>
        <p v-if="config && !config.caddyReadAvailable && !config.caddyReadReason" class="mt-1 text-sm text-muted-foreground">当前工作区没有可用的 Caddy 日志源，请检查日志文件及读取权限。</p>
        <p v-if="config?.caddyReadReason" class="mt-1 text-sm text-muted-foreground">{{ config.caddyReadReason }}</p>
        <ul v-if="config?.caddySources?.length" class="mt-2 space-y-1 text-sm text-muted-foreground">
          <li v-for="source in config.caddySources" :key="source.id">
            {{ source.name }}（{{ source.hosts.join('、') }}）{{ (source.accessAvailable ?? source.available) ? '访问日志可读' : '访问日志暂不可读' }}{{ source.runtime ? (source.runtimeEntryAvailable ?? source.available) ? '，运行日志入口已配置，读取权限以查询结果为准' : '，运行日志入口不可用' : '' }}{{ source.reason ? '，' + source.reason : '' }}
          </li>
        </ul>
        <p v-if="config && (!config.mainReadEnabled || !config.mainReadAvailable)" class="mt-1 text-sm text-muted-foreground">可直接查 Caddy 日志；按用户编号自动关联需要当前工作区的主站读取权限及可用连接。</p>
        <p v-if="config" class="mt-1 text-sm" :class="config.caddyReadEnabled && caddyAccessAvailable && config.allowedIp ? 'text-green-600' : 'text-muted-foreground'">{{ !config.caddyReadEnabled ? 'AI Caddy 日志读取已关闭' : !config.caddyReadAvailable ? 'AI Caddy 日志读取已开启，日志源暂不可用' : !config.allowedIp ? 'AI Caddy 日志读取已开启，请设置允许访问的 AI IP' : !caddyAccessAvailable ? 'AI Caddy 日志读取已开启，访问日志暂不可读，可尝试查询运行日志' : 'AI Caddy 日志读取已开放' }}</p>
      </div>
      <p v-if="loading || saving" class="mt-4 text-sm text-muted-foreground" role="status">{{ saving ? '正在保存权限…' : '正在读取权限…' }}</p>
      <p v-else-if="saved" class="mt-4 flex items-center gap-1 text-sm text-green-600" role="status"><Check class="size-4" />权限已保存</p>
      <p v-if="error" class="mt-4 flex items-center gap-1 text-sm text-destructive" role="alert"><CircleAlert class="size-4" />{{ error }} <button type="button" class="ml-2 underline" @click="load">重新读取</button></p>
      <p v-if="currentAccount?.platform !== 'sub2api'" class="mt-4 text-sm text-muted-foreground">请选择 Sub2API 工作区后开启模型检测。</p>
    </section>
    <section v-if="config" class="space-y-3 rounded-lg border border-border bg-card p-5">
      <h2 class="font-medium">AI 访问设置</h2>
      <div class="flex flex-wrap items-center gap-3 text-sm">
        <label for="ai-ip-source">连接方式</label>
        <select id="ai-ip-source" v-model="ipSource" :disabled="!canChange" class="rounded-md border border-border bg-background px-3 py-2">
          <option value="direct">直接连接</option>
          <option value="cloudflare">Cloudflare Tunnel</option>
        </select>
      </div>
      <p class="text-sm text-muted-foreground">填入 AI 实际使用的来源 IP。启用任一权限后，此 IP 可直接使用当前工作区已开放的功能。</p>
      <div class="flex max-w-lg flex-wrap items-center gap-2">
        <input v-model="allowedIp" :disabled="!canChange" aria-label="允许访问的 AI IP" placeholder="IPv4 或 IPv6" class="min-w-0 flex-1 rounded-md border border-border bg-background px-3 py-2 text-sm" />
        <button type="button" :disabled="!canChange || (allowedIp.trim() === config.allowedIp && ipSource === config.ipSource)" class="rounded-md bg-primary px-4 py-2 text-sm text-primary-foreground disabled:opacity-50" @click="save(config.enabled)">保存设置</button>
      </div>
      <div v-if="currentIP" class="flex flex-wrap items-center gap-2 text-sm text-muted-foreground">当前访问 IP {{ currentIP }} <button type="button" class="underline" :disabled="!canChange" @click="allowedIp = currentIP || ''">使用当前 IP</button></div>
      <p class="text-sm" :class="config.enabled && config.allowedIp && config.available ? 'text-green-600' : 'text-muted-foreground'" role="status">{{ !config.available ? '当前服务不可运行模型检测' : !config.allowedIp ? '尚未设置允许访问的 IP' : config.enabled ? 'AI 模型检测已开放' : 'AI 模型检测已关闭' }}</p>
      <p class="text-sm text-muted-foreground">调用入口 <code>/api/ai/</code>。只有一个已授权工作区时，AI 自动使用该工作区。</p>
    </section>
  </div>
</template>
