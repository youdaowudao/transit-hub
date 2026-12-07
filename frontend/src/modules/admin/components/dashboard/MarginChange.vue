<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { ChevronDown, Loader2, RefreshCw } from 'lucide-vue-next'
import { Button } from '@/components/ui/button'
import { t } from '@/locales'
import { authUnauthorizedErrorKey } from '@/modules/auth/api/auth'
import { useAdminAccounts } from '../../composables/useAdminAccounts'
import { getMarginChange, MARGIN_GENERIC_REASON } from '../../api/marginChange'
import { ReadFailure } from '../../api/timedRead'
import { groupProfitDisplayName } from '../../utils/groupProfitBreakdown'
import { formatLastUsedAt } from '../../utils/userLastUsed'
import type { MarginChangeMode, MarginChangeResponse, MarginChangeScope, MarginPeriod } from '../../types/marginChange'

const modes: MarginChangeMode[] = ['today_vs_7d', '7d_vs_prev7d']
const modeLabel = (mode: MarginChangeMode) => t(mode === 'today_vs_7d' ? 'admin.dashboard.margin.modeTodayVs7d' : 'admin.dashboard.margin.mode7dVsPrev7d')

const { currentAccount, isSwitching } = useAdminAccounts()
const scope = computed<MarginChangeScope | null>(() => currentAccount.value
  ? { workspaceAdminAccountId: currentAccount.value.id, workspaceCreatedAt: currentAccount.value.createdAt }
  : null)
const open = ref(false)
const mode = ref<MarginChangeMode>('today_vs_7d')
const loading = ref(false)
const failure = ref('')
const result = ref<MarginChangeResponse | null>(null)
let sequence = 0
let controller: AbortController | null = null
let disposed = false

const unknown = () => t('admin.dashboard.margin.unknown')
const money = (value: number | null | undefined) => value == null || !Number.isFinite(value)
  ? unknown()
  : value.toLocaleString('zh-CN', { minimumFractionDigits: 2, maximumFractionDigits: 2 })
const percent = (value: number | null | undefined) => value == null || !Number.isFinite(value) ? unknown() : `${(value * 100).toFixed(1)}%`
const signed = (text: string, value: number) => (value > 0 ? `+${text}` : text)
const moneyChange = (current: number | null, previous: number | null) =>
  current == null || previous == null ? unknown() : signed(money(current - previous), current - previous)
/** 百分点：两段的小数值相减后乘 100，不带百分号。 */
const points = (value: number | null | undefined) => value == null || !Number.isFinite(value) ? unknown() : signed((value * 100).toFixed(1), value)
const shareChange = (current: number | null, previous: number | null) => current == null || previous == null ? unknown() : points(current - previous)
const time = (value: string | null | undefined) => (value ? formatLastUsedAt(value) || unknown() : unknown())

const mergedDates = (pick: (period: MarginPeriod) => string[] | null | undefined): string[] => {
  const current = result.value
  if (!current) return []
  return [...new Set([...(pick(current.current) ?? []), ...(pick(current.previous) ?? [])])].sort()
}
const notSettledDates = computed(() => mergedDates(period => period.notSettledDates))
const incompleteDates = computed(() => mergedDates(period => period.incompleteDates))
const partialDates = computed(() => mergedDates(period => period.partialDates))
const unavailablePeriods = computed(() => {
  const value = result.value
  if (!value) return []
  const names: string[] = []
  if (value.current.margin == null) names.push(t('admin.dashboard.margin.currentPeriod'))
  if (value.previous.margin == null) names.push(t('admin.dashboard.margin.previousPeriod'))
  return names
})
const groupRows = computed(() => result.value?.groups ?? [])
const groupName = groupProfitDisplayName

const failureText = (error: unknown): string => {
  if (error instanceof ReadFailure && error.kind === 'server' && error.reason !== MARGIN_GENERIC_REASON) return error.reason
  const reason = error instanceof ReadFailure ? error.reason : MARGIN_GENERIC_REASON
  return t('admin.dashboard.margin.readFailed', { reason })
}

const load = async () => {
  if (!open.value || !scope.value || isSwitching.value || disposed) return
  const request = ++sequence
  const captured = { ...scope.value }
  controller?.abort()
  const active = new AbortController()
  controller = active
  loading.value = true
  failure.value = ''
  result.value = null
  const current = () => !disposed && open.value && request === sequence && controller === active && !active.signal.aborted
  try {
    const value = await getMarginChange(mode.value, captured, active.signal)
    if (current()) result.value = value
  } catch (error) {
    if (!current()) return
    // 取消不显示；登录过期交给现有的统一处理，这里不另外提示。
    if (error instanceof ReadFailure && error.kind === 'cancelled') return
    if (error instanceof Error && error.message === authUnauthorizedErrorKey) return
    failure.value = failureText(error)
  } finally {
    if (!disposed && request === sequence && controller === active) loading.value = false
  }
}
const close = () => {
  sequence++
  controller?.abort()
  open.value = false
  loading.value = false
  failure.value = ''
  result.value = null
}
const toggle = () => {
  if (open.value) close()
  else {
    open.value = true
    void load()
  }
}
const selectMode = (next: MarginChangeMode) => {
  if (mode.value === next) return
  mode.value = next
  if (open.value) void load()
}
watch(() => [scope.value?.workspaceAdminAccountId, scope.value?.workspaceCreatedAt, isSwitching.value], close, { flush: 'sync' })
onBeforeUnmount(() => {
  disposed = true
  close()
})
</script>

<template>
  <section class="rounded-lg border border-border/60 bg-card p-4 sm:p-5" data-testid="margin-change">
    <div class="flex flex-wrap items-start justify-between gap-3">
      <div>
        <h2 class="text-base font-semibold text-foreground">{{ t('admin.dashboard.margin.title') }}</h2>
        <p class="mt-2 max-w-3xl text-sm text-muted-foreground">{{ t('admin.dashboard.margin.intro') }}</p>
      </div>
      <Button variant="secondary" :disabled="!scope || isSwitching" :aria-expanded="open" aria-controls="margin-change-content" data-testid="margin-toggle" @click="toggle">
        <ChevronDown class="mr-2 h-4 w-4 transition-transform" :class="{ 'rotate-180': open }" />
        {{ open ? t('admin.dashboard.margin.collapse') : t('admin.dashboard.margin.expand') }}
      </Button>
    </div>
    <p v-if="!scope" class="mt-3 text-sm text-muted-foreground" data-testid="margin-no-workspace">{{ t('admin.dashboard.margin.noWorkspace') }}</p>
    <div v-if="open" id="margin-change-content" class="mt-5 space-y-5">
      <div class="flex flex-wrap items-center justify-between gap-3">
        <div class="flex flex-wrap items-center gap-2" role="group" :aria-label="t('admin.dashboard.margin.modeLabel')">
          <span class="text-xs text-muted-foreground">{{ t('admin.dashboard.margin.modeLabel') }}</span>
          <Button
            v-for="item in modes" :key="item" size="sm" :variant="mode === item ? 'default' : 'secondary'"
            :aria-pressed="mode === item" :data-testid="`margin-mode-${item}`" :disabled="!scope || isSwitching" @click="selectMode(item)"
          >{{ modeLabel(item) }}</Button>
        </div>
        <Button variant="secondary" size="sm" :disabled="loading || !scope || isSwitching" data-testid="margin-reread" @click="load">
          <Loader2 v-if="loading" class="mr-2 h-4 w-4 animate-spin" />
          <RefreshCw v-else class="mr-2 h-4 w-4" />
          {{ t('admin.dashboard.margin.reread') }}
        </Button>
      </div>
      <p v-if="loading" role="status" class="text-sm text-muted-foreground" data-testid="margin-loading">{{ t('admin.dashboard.margin.loading') }}</p>
      <p v-if="failure" role="alert" class="rounded-md border border-destructive/30 bg-destructive/5 p-3 text-sm text-destructive" data-testid="margin-failure">{{ failure }}</p>
      <template v-if="result">
        <div class="space-y-1 text-xs text-muted-foreground">
          <p data-testid="margin-range-current">{{ t('admin.dashboard.margin.currentPeriod') }}：{{ result.current.from }} — {{ result.current.to }}</p>
          <p data-testid="margin-range-previous">{{ t('admin.dashboard.margin.previousPeriod') }}：{{ result.previous.from }} — {{ result.previous.to }}</p>
          <p>{{ t('admin.dashboard.margin.readAt') }} {{ time(result.observedAt) }} · Asia/Singapore</p>
        </div>

        <div class="space-y-1 text-sm text-amber-700 dark:text-amber-300" data-testid="margin-notes">
          <p v-if="notSettledDates.length" data-testid="margin-not-settled">{{ t('admin.dashboard.margin.notSettled', { dates: notSettledDates.join('、') }) }}</p>
          <p v-if="incompleteDates.length" data-testid="margin-incomplete">{{ t('admin.dashboard.margin.incomplete', { dates: incompleteDates.join('、') }) }}</p>
          <p v-if="partialDates.length" data-testid="margin-partial">{{ t('admin.dashboard.margin.partial', { dates: partialDates.join('、') }) }}</p>
          <p v-for="name in unavailablePeriods" :key="name" data-testid="margin-period-unavailable">{{ t('admin.dashboard.margin.periodUnavailable', { period: name }) }}</p>
        </div>

        <div class="space-y-3 border-t border-border/50 pt-4">
          <h3 class="text-sm font-semibold">{{ t('admin.dashboard.margin.overallTitle') }}</h3>
          <p class="text-xs text-muted-foreground">{{ t('admin.dashboard.margin.overallHelp') }}</p>
          <div class="overflow-x-auto">
            <table class="w-full min-w-[520px] text-left text-sm" data-testid="margin-overall">
              <thead class="border-y border-border/50 bg-muted/30 text-muted-foreground">
                <tr>
                  <th class="px-3 py-2" />
                  <th class="px-3 py-2 text-right">{{ t('admin.dashboard.margin.columnCurrent') }}</th>
                  <th class="px-3 py-2 text-right">{{ t('admin.dashboard.margin.columnPrevious') }}</th>
                  <th class="px-3 py-2 text-right">{{ t('admin.dashboard.margin.columnChange') }}</th>
                </tr>
              </thead>
              <tbody class="divide-y divide-border/50 tabular-nums">
                <tr data-row="revenue">
                  <td class="px-3 py-2">{{ t('admin.dashboard.margin.rowRevenue') }}</td>
                  <td class="px-3 py-2 text-right">{{ money(result.current.revenue) }}</td>
                  <td class="px-3 py-2 text-right">{{ money(result.previous.revenue) }}</td>
                  <td class="px-3 py-2 text-right">{{ moneyChange(result.current.revenue, result.previous.revenue) }}</td>
                </tr>
                <tr data-row="upstreamShare">
                  <td class="px-3 py-2">{{ t('admin.dashboard.margin.rowUpstreamShare') }}</td>
                  <td class="px-3 py-2 text-right">{{ percent(result.current.upstreamShare) }}</td>
                  <td class="px-3 py-2 text-right">{{ percent(result.previous.upstreamShare) }}</td>
                  <td class="px-3 py-2 text-right">{{ shareChange(result.current.upstreamShare, result.previous.upstreamShare) }}</td>
                </tr>
                <tr data-row="otherShare">
                  <td class="px-3 py-2">{{ t('admin.dashboard.margin.rowOtherShare') }}</td>
                  <td class="px-3 py-2 text-right">{{ percent(result.current.otherShare) }}</td>
                  <td class="px-3 py-2 text-right">{{ percent(result.previous.otherShare) }}</td>
                  <td class="px-3 py-2 text-right">{{ shareChange(result.current.otherShare, result.previous.otherShare) }}</td>
                </tr>
                <tr data-row="discountShare">
                  <td class="px-3 py-2">{{ t('admin.dashboard.margin.rowDiscountShare') }}</td>
                  <td class="px-3 py-2 text-right">{{ percent(result.current.discountShare) }}</td>
                  <td class="px-3 py-2 text-right">{{ percent(result.previous.discountShare) }}</td>
                  <td class="px-3 py-2 text-right">{{ shareChange(result.current.discountShare, result.previous.discountShare) }}</td>
                </tr>
                <tr data-row="margin" class="font-medium">
                  <td class="px-3 py-2">{{ t('admin.dashboard.margin.rowMargin') }}</td>
                  <td class="px-3 py-2 text-right">{{ percent(result.current.margin) }}</td>
                  <td class="px-3 py-2 text-right">{{ percent(result.previous.margin) }}</td>
                  <td class="px-3 py-2 text-right">{{ points(result.effects?.total) }}</td>
                </tr>
                <tr class="bg-muted/20 text-xs text-muted-foreground">
                  <td class="px-3 py-2" colspan="4">{{ t('admin.dashboard.margin.effectsTitle') }}</td>
                </tr>
                <tr data-row="effectUpstream">
                  <td class="px-3 py-2">{{ t('admin.dashboard.margin.effectUpstream') }}</td>
                  <td class="px-3 py-2" /><td class="px-3 py-2" />
                  <td class="px-3 py-2 text-right">{{ points(result.effects?.upstream) }}</td>
                </tr>
                <tr data-row="effectOther">
                  <td class="px-3 py-2">{{ t('admin.dashboard.margin.effectOther') }}</td>
                  <td class="px-3 py-2" /><td class="px-3 py-2" />
                  <td class="px-3 py-2 text-right">{{ points(result.effects?.other) }}</td>
                </tr>
                <tr data-row="effectDiscount">
                  <td class="px-3 py-2">{{ t('admin.dashboard.margin.effectDiscount') }}</td>
                  <td class="px-3 py-2" /><td class="px-3 py-2" />
                  <td class="px-3 py-2 text-right">{{ points(result.effects?.discount) }}</td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>

        <div class="space-y-3 border-t border-border/50 pt-4">
          <h3 class="text-sm font-semibold">{{ t('admin.dashboard.margin.groupsTitle') }}</h3>
          <p class="text-xs text-muted-foreground">{{ t('admin.dashboard.margin.groupsHelp') }}</p>
          <p v-if="notSettledDates.length || incompleteDates.length" class="text-xs text-amber-700 dark:text-amber-300" data-testid="margin-range-note">{{ t('admin.dashboard.margin.groupsRangeNote') }}</p>
          <div class="overflow-x-auto">
            <table class="w-full min-w-[480px] text-left text-sm" data-testid="margin-groups">
              <thead class="border-y border-border/50 bg-muted/30 text-muted-foreground">
                <tr>
                  <th class="px-3 py-2">{{ t('admin.dashboard.margin.groupColumn') }}</th>
                  <th class="px-3 py-2 text-right">{{ t('admin.dashboard.margin.groupCurrentShare') }}</th>
                  <th class="px-3 py-2 text-right">{{ t('admin.dashboard.margin.groupPreviousShare') }}</th>
                  <th class="px-3 py-2 text-right">{{ t('admin.dashboard.margin.groupChange') }}</th>
                </tr>
              </thead>
              <tbody class="divide-y divide-border/50 tabular-nums">
                <tr v-for="group in groupRows" :key="group.groupId" :data-group-id="group.groupId">
                  <td class="px-3 py-2">{{ groupName(group.groupId, group.groupName) }}</td>
                  <td class="px-3 py-2 text-right">{{ percent(group.currentShare) }}</td>
                  <td class="px-3 py-2 text-right">{{ percent(group.previousShare) }}</td>
                  <td class="px-3 py-2 text-right">{{ points(group.change) }}</td>
                </tr>
                <tr v-if="!groupRows.length"><td class="px-3 py-4 text-center text-muted-foreground" colspan="4">{{ t('admin.dashboard.margin.noGroups') }}</td></tr>
              </tbody>
            </table>
          </div>
        </div>
      </template>
    </div>
  </section>
</template>
