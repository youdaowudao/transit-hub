<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { AlertTriangle, ArrowDownWideNarrow, ArrowUpWideNarrow, Loader2, RefreshCw, ShoppingCart, X } from 'lucide-vue-next'
import { authUnauthorizedErrorKey } from '@/modules/auth/api/auth'
import { t, te } from '@/locales'
import { getUpstreamKeyUsageToday, type UpstreamKeyUsageTodayResponse, type UpstreamKeyUsageSnapshotSite } from '../../api/dashboardAdmin'
import { costFailureText, nextSingaporeMidnight, singaporeDay } from '../../utils/upstream'
import { formatAmount, formatDateTime } from '../../utils/dashboard'
import { safeScopedErrorText } from '../../utils/scopedErrorText'

const props = defineProps<{
  open: boolean
}>()

const emit = defineEmits<{
  (event: 'close'): void
}>()

const prefix = 'admin.dashboard.upstreamKeyUsage'
const statisticsPendingReason = '上游还在统计今天各 Key 的费用'
const loading = ref(false)
const error = ref<string | null>(null)
const snapshot = ref<UpstreamKeyUsageTodayResponse | null>(null)
const keys = computed(() => snapshot.value?.keys ?? [])
const failedSites = computed(() => snapshot.value?.failedSites ?? 0)
const totalSites = computed(() => snapshot.value?.totalSites ?? 0)
const autoRefreshEnabled = computed(() => snapshot.value?.autoRefreshEnabled)
const siteStatus = (status: UpstreamKeyUsageSnapshotSite['status']) => ({ ok: '读取完整', retained: '保留', missing: '不可用' }[status])
const successfulSites = computed(() => Math.max(totalSites.value - failedSites.value, 0))
const allMissing = computed(() => totalSites.value > 0 && successfulSites.value === 0)
const total = computed(() => allMissing.value ? null : snapshot.value?.total ?? null)
// 默认按金额从高到低排序；toggle 后按金额从低到高，金额相同时用 key 名排序，均不触发新的请求。
const sortAsc = ref(false)

const siteFailureText = (site: UpstreamKeyUsageSnapshotSite, collectedTime: string | null): string => {
  if (site.status === 'ok') return ''
  const retained = site.status === 'retained'
  if (site.errorKey === statisticsPendingReason) {
    const pending = t(`${prefix}.statisticsPending`, { site: site.siteName })
    if (retained && collectedTime) return pending + t(`${prefix}.pendingRetained`, { time: collectedTime })
    return pending + t(`${prefix}.${retained ? 'retainedWithoutTime' : 'pendingMissing'}`)
  }
  if (!site.errorKey && !retained) return t(`${prefix}.missing`)
  const reason = safeScopedErrorText(costFailureText(site.errorKey ?? undefined)).replace(/[。！？.!?]+$/, '')
  const detail = reason && !/^(?:admin|auth|dashboard)\.[A-Za-z0-9_.]+$/.test(reason) ? reason : t(`${prefix}.siteReasonUnknown`)
  const failed = t(`${prefix}.siteReadFailed`, { site: site.siteName, reason: detail })
  if (retained && collectedTime) return failed + t(`${prefix}.retained`, { time: collectedTime })
  return failed + t(`${prefix}.${retained ? 'retainedWithoutTime' : 'missing'}`)
}
const siteRows = computed(() => (snapshot.value?.sites ?? []).map(site => {
  const collectedTime = site.status === 'missing' ? null : formatDateTime(Date.parse(site.collectedAt ?? ''))
  return {
    ...site,
    collectedTime,
    coverageTime: site.status === 'missing' ? null : formatDateTime(Date.parse(site.coverageEnd ?? '')),
    failure: siteFailureText(site, collectedTime),
  }
}))
const syncHelp = computed(() => t(`${prefix}.${autoRefreshEnabled.value ? 'automaticSyncHelp' : 'manualSyncHelp'}`))

const sortedKeys = computed(() => {
  return [...keys.value].sort((a, b) => {
    const diff = sortAsc.value ? a.todayAmount - b.todayAmount : b.todayAmount - a.todayAmount
    if (diff !== 0) return diff
    return a.keyName.localeCompare(b.keyName)
  })
})

const toggleSort = () => {
  sortAsc.value = !sortAsc.value
}

const platformLabel = (platform: string): string => t(`admin.upstream.modal.form.platforms.${platform}`)

const loadErrorText = (err: unknown): string => {
  if (err instanceof Error) {
    if (err.message === 'admin.dashboard.adminAuth.errors.network') return t(`${prefix}.loadNetworkError`)
    if (err.message === authUnauthorizedErrorKey || (err.message.startsWith(`${prefix}.`) && te(err.message))) return t(err.message)
  }
  return t(`${prefix}.loadError`)
}

// 仅展示掩码后的 key 名称（后端已保证不会返回真实密钥/token），前端不做额外处理。
let readGeneration = 0
const loadData = async () => {
  const generation = ++readGeneration
  loading.value = true
  error.value = null
  snapshot.value = null
  try {
    const response = await getUpstreamKeyUsageToday()
    if (generation !== readGeneration) return
    if (response.date !== singaporeDay(Date.now())) error.value = t(`${prefix}.dateChanged`)
    else snapshot.value = response
  } catch (err) {
    if (generation === readGeneration) error.value = loadErrorText(err)
  } finally {
    if (generation === readGeneration) loading.value = false
  }
}

watch(() => props.open, (isOpen, _previous, onCleanup) => {
  if (!isOpen) return
  onCleanup(() => {
    readGeneration++
    snapshot.value = null
  })
  void loadData()
}, { immediate: true })

watch(snapshot, (value, _previous, onCleanup) => {
  if (!value) return
  const expire = () => {
    if (snapshot.value !== value || value.date === singaporeDay(Date.now())) return
    snapshot.value = null
    error.value = t(`${prefix}.dateChanged`)
  }
  const now = Date.now()
  expire()
  if (!snapshot.value) return
  const timer = setTimeout(expire, nextSingaporeMidnight(now) - now)
  document.addEventListener('visibilitychange', expire)
  onCleanup(() => {
    clearTimeout(timer)
    document.removeEventListener('visibilitychange', expire)
  })
})
</script>

<template>
  <Teleport defer to="body">
    <div v-if="open" class="fixed inset-0 z-[100] flex items-center justify-center p-4">
      <div class="absolute inset-0 bg-background/80 backdrop-blur-sm" @click="emit('close')"></div>

      <div
        role="dialog"
        aria-modal="true"
        class="relative w-full max-w-3xl overflow-hidden rounded-[2rem] border border-border/60 bg-card text-card-foreground shadow-2xl shadow-primary/10 animate-in fade-in zoom-in-95 duration-200"
      >
        <div class="absolute left-0 right-0 top-0 h-1 bg-gradient-to-r from-primary via-accent to-primary" />

        <div class="flex flex-col gap-4 px-6 pt-6 sm:flex-row sm:items-start sm:justify-between">
          <div class="flex min-w-0 items-center gap-3">
            <div class="flex h-11 w-11 shrink-0 items-center justify-center rounded-full bg-primary/10 text-primary">
              <ShoppingCart class="h-5 w-5" />
            </div>
            <div class="min-w-0">
              <p class="text-xs text-muted-foreground">费用按新加坡日期统计，使用最近一次同步结果；暂缺的费用不会计作零。</p>
              <h2 class="text-lg font-semibold text-foreground">{{ t('admin.dashboard.upstreamKeyUsage.title') }}</h2>
              <p class="break-words text-sm text-muted-foreground">
                {{ t('admin.dashboard.upstreamKeyUsage.subtitle', { count: keys.length, total: formatAmount(total), successful: successfulSites, failed: failedSites }) }}
              </p>
            </div>
          </div>
          <div class="flex items-center justify-end gap-2 sm:justify-start">
            <button
              type="button"
              :disabled="loading || !!error || keys.length === 0"
              class="inline-flex items-center gap-1.5 whitespace-nowrap rounded-lg border border-border/60 px-3 py-1.5 text-sm font-medium text-muted-foreground transition-colors hover:border-primary/40 hover:text-foreground disabled:opacity-50"
              @click="toggleSort"
            >
              <ArrowUpWideNarrow v-if="sortAsc" class="h-3.5 w-3.5" />
              <ArrowDownWideNarrow v-else class="h-3.5 w-3.5" />
              {{ sortAsc ? t('admin.dashboard.upstreamKeyUsage.sort.asc') : t('admin.dashboard.upstreamKeyUsage.sort.desc') }}
            </button>
            <button
              type="button"
              class="rounded-md p-1 text-muted-foreground transition-colors hover:bg-surface-elevated hover:text-foreground"
              :title="t('admin.dashboard.upstreamKeyUsage.close')"
              @click="emit('close')"
            >
              <X class="h-5 w-5" />
            </button>
          </div>
        </div>

        <div class="px-6 py-6">
          <div v-if="loading" class="flex items-center justify-center py-12">
            <Loader2 class="h-6 w-6 animate-spin text-primary/60" />
          </div>

          <div
            v-else-if="error"
            class="flex flex-col items-center justify-center gap-3 py-12 text-center"
          >
            <p class="text-sm text-muted-foreground">{{ error }}</p>
            <p class="text-xs text-muted-foreground">{{ t(`${prefix}.retryHelp`) }}</p>
            <button
              type="button"
              class="inline-flex items-center gap-1.5 rounded-lg bg-primary px-4 py-2 text-sm font-medium text-primary-foreground transition-colors hover:bg-primary/90"
              @click="loadData"
            >
              <RefreshCw class="h-4 w-4" />
              {{ t('admin.dashboard.upstreamKeyUsage.retry') }}
            </button>
          </div>

          <div
            v-else-if="failedSites > 0"
            class="mb-4 flex items-start gap-2 rounded-lg border border-warning/30 bg-warning/5 px-3 py-2.5 text-sm text-muted-foreground"
          >
            <AlertTriangle class="mt-0.5 h-4 w-4 shrink-0 text-warning" />
            <span>{{ t('admin.dashboard.upstreamKeyUsage.partialWarning', { failed: failedSites, total: totalSites }) }}</span>
          </div>

          <p v-if="!loading && !error && autoRefreshEnabled === false" class="mb-4 text-sm text-muted-foreground">当前未开启自动刷新，数据来自最近一次手动刷新</p>

          <div
            v-if="!loading && !error && sortedKeys.length === 0"
            class="flex flex-col items-center justify-center gap-2 py-12 text-center"
          >
            <ShoppingCart class="h-8 w-8 text-muted-foreground/40" />
            <p class="text-sm text-muted-foreground">{{ allMissing ? '暂无可用的今日逐 Key 用量' : t('admin.dashboard.upstreamKeyUsage.empty') }}</p>
          </div>

          <div v-else-if="!loading && !error" class="max-h-[60vh] overflow-y-auto rounded-xl border border-border/60">
            <table class="w-full text-sm">
              <thead class="sticky top-0 z-10 bg-surface/90 backdrop-blur">
                <tr class="border-b border-border/60 text-left text-xs font-medium text-muted-foreground">
                  <th class="px-4 py-3">{{ t('admin.dashboard.upstreamKeyUsage.columns.siteName') }}</th>
                  <th class="px-4 py-3">{{ t('admin.dashboard.upstreamKeyUsage.columns.keyName') }}</th>
                  <th class="px-4 py-3">{{ t('admin.dashboard.upstreamKeyUsage.columns.groupName') }}</th>
                  <th class="px-4 py-3 text-right">{{ t('admin.dashboard.upstreamKeyUsage.columns.amount') }}</th>
                </tr>
              </thead>
              <tbody>
                <tr
                  v-for="item in sortedKeys"
                  :key="`${item.siteId}-${item.keyId}`"
                  class="border-b border-border/40 last:border-b-0"
                >
                  <td class="px-4 py-3 align-middle text-foreground">
                    <div class="font-medium">{{ item.siteName }}</div>
                    <div class="text-xs text-muted-foreground">{{ platformLabel(item.platform) }}</div>
                  </td>
                  <td class="px-4 py-3 align-middle font-medium text-foreground">{{ item.keyName }}<p v-if="item.merged" class="text-xs font-normal text-muted-foreground">同名 Token 无法拆分</p></td>
                  <td class="px-4 py-3 align-middle text-muted-foreground">{{ item.groupName }}</td>
                  <td class="px-4 py-3 align-middle text-right text-foreground">{{ formatAmount(item.todayAmount) }}</td>
                </tr>
              </tbody>
            </table>
          </div>
          <div v-if="!loading && !error && siteRows.length" class="mt-4 max-h-[25vh] overflow-y-auto rounded-xl border border-border/60">
            <table class="w-full text-sm">
              <thead class="bg-surface/90 text-left text-xs text-muted-foreground">
                <tr><th class="px-4 py-3">上游站点</th><th class="px-4 py-3">读取状态</th><th class="px-4 py-3">采集时间</th></tr>
              </thead>
              <tbody>
                <tr v-for="site in siteRows" :key="site.siteId" class="border-t border-border/40 align-top">
                  <td class="px-4 py-3">{{ site.siteName }}</td>
                  <td class="px-4 py-3">
                    {{ siteStatus(site.status) }}
                    <p v-if="site.failure" class="text-xs text-muted-foreground">{{ site.failure }} {{ syncHelp }}</p>
                  </td>
                  <td class="px-4 py-3 text-muted-foreground">
                    {{ site.collectedTime ?? '暂无今日采集记录' }}
                    <p v-if="site.coverageTime" class="text-xs">{{ t(`${prefix}.coverageEnd`, { time: site.coverageTime }) }}</p>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>
      </div>
    </div>
  </Teleport>
</template>
