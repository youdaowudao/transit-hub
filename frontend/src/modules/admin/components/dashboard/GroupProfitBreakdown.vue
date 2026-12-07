<script setup lang="ts">
import { computed, ref } from 'vue'
import { useMediaQuery } from '@vueuse/core'
import type { EChartsCoreOption } from 'echarts/core'
import { AlertTriangle, ChevronDown, ChevronRight, CircleCheckBig, Loader2, RefreshCw } from 'lucide-vue-next'
import { t, locale } from '@/locales'
import DashboardEChart from './DashboardEChart.vue'
import { useDashboardChartTheme } from '../../composables/useDashboardChartTheme'
import type { GroupProfitIssue, GroupProfitTodayResponse } from '../../api/dashboardAdmin'
import { formatAmount, formatDateTime } from '../../utils/dashboard'
import { buildGroupProfitView, type GroupProfitBar } from '../../utils/groupProfitBreakdown'

const props = defineProps<{
  /** 最近一次成功读到的结果；本次读取失败时仍显示上一次的结果。 */
  response: GroupProfitTodayResponse | null
  /** 本次读取的失败原因（取消不算失败）；有值时表格上方显示“重试”。 */
  failureReason: string | null
  loading: boolean
}>()
const emit = defineEmits<{ retry: [] }>()

const { theme: chartTheme } = useDashboardChartTheme()
const isNarrowScreen = useMediaQuery('(max-width: 639px)')

const view = computed(() => (props.response ? buildGroupProfitView(props.response) : null))
const expanded = ref<Set<string>>(new Set())
const toggle = (groupId: string) => {
  const next = new Set(expanded.value)
  if (next.has(groupId)) next.delete(groupId)
  else next.add(groupId)
  expanded.value = next
}

const timeLabel = (iso: string | null | undefined): string => {
  const parsed = iso ? Date.parse(iso) : NaN
  return formatDateTime(Number.isFinite(parsed) ? parsed : null, locale) ?? t('admin.dashboard.common.unavailable')
}
const percentLabel = (value: number | null): string => (value == null ? '—' : `${(value * 100).toFixed(1)}%`)
const signedClass = (value: number) => (value < 0 ? 'text-destructive' : 'text-foreground')

const failureText = computed(() => {
  if (!props.failureReason) return ''
  if (props.response) {
    return t('admin.dashboard.groups.profit.failedWithOld', { reason: props.failureReason, time: timeLabel(props.response.collectedAt) })
  }
  return t('admin.dashboard.groups.profit.failedFirst', { reason: props.failureReason })
})

const reconciliationText = computed(() => {
  const value = view.value?.reconciliation
  if (!value) return ''
  if (!value.checkable) {
    return t('admin.dashboard.groups.profit.notCheckable', { reason: value.reason || t('admin.dashboard.common.unavailable') })
  }
  const params = {
    total: formatAmount(value.total ?? null),
    net: formatAmount(value.netProfit ?? null),
    time: timeLabel(value.liveObservedAt),
    diff: formatAmount(value.total != null && value.netProfit != null ? value.total - value.netProfit : null),
  }
  return t(value.matched ? 'admin.dashboard.groups.profit.matched' : 'admin.dashboard.groups.profit.mismatched', params)
})
const includesFallback = computed(() => {
  const value = view.value?.reconciliation
  // “这里与首页一致”只在确实一致时才说；不一致时只显示“相差”，不能同时写一致。
  return value?.checkable === true && value.matched === true && (value.costMode === 'retained' || value.costMode === 'fallback')
})

const reconciliationItems = computed(() => {
  const value = view.value?.reconciliation
  if (!value?.checkable) return []
  return [
    { key: 'discount', label: t('admin.dashboard.groups.profit.discountLabel'), help: t('admin.dashboard.groups.profit.discountHelp'), amount: value.discount ?? 0 },
    { key: 'otherCost', label: t('admin.dashboard.groups.profit.otherCostLabel'), help: t('admin.dashboard.groups.profit.otherCostHelp'), amount: value.otherCost ?? 0 },
    { key: 'ungroupedRevenue', label: t('admin.dashboard.groups.profit.ungroupedRevenueLabel'), help: t('admin.dashboard.groups.profit.ungroupedRevenueHelp'), amount: value.ungroupedRevenue ?? 0 },
    { key: 'unassignedCost', label: t('admin.dashboard.groups.profit.unassignedCostLabel'), help: t('admin.dashboard.groups.profit.unassignedCostHelp'), amount: value.unassignedCost ?? 0 },
  ]
})
const groupProfitSum = computed(() => (view.value?.rows ?? []).reduce((sum, row) => sum + row.profit, 0))

const joinQuoted = (values: string[] | undefined) => (values ?? []).map((value) => `“${value}”`).join('、')
const issueText = (issue: GroupProfitIssue): string => {
  const params: Record<string, string | number> = {
    site: issue.siteName ?? '',
    key: issue.keyName ?? '',
    account: issue.accountName ?? '',
    amount: formatAmount(issue.amount ?? null),
    count: issue.count ?? 0,
    groups: joinQuoted(issue.upstreamGroups),
    group: (issue.upstreamGroups ?? [])[0] ?? '',
    sites: joinQuoted(issue.sites),
    keys: joinQuoted(issue.keys),
    accounts: joinQuoted(issue.accounts),
    time: issue.basis ?? '',
    reason: issue.reason ?? '',
  }
  // 近 7 天记录读取失败时，后端会给出原因：今天的逐 Key 记录已经读到了（合计为 0），所以不能再让用户去“今日成本”明细里找原因，改用单独的一句。
  const key = issue.kind === 'site_unsplittable' && issue.reason ? 'site_unsplittable_history_failed' : issue.kind
  return t(`admin.dashboard.groups.profit.issue.${key}`, params)
}

const barColor = (bar: GroupProfitBar): string => {
  const theme = chartTheme.value
  if (bar.kind === 'others') return theme.muted
  if (bar.kind === 'unattributed') return theme.warning
  return bar.value < 0 ? theme.destructive : theme.primary
}
const escapeHtml = (value: string) => value.replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c] ?? c))
const compact = (value: number) => {
  const absolute = Math.abs(value)
  if (absolute >= 1_000_000) return `${(value / 1_000_000).toFixed(1)}M`
  if (absolute >= 1_000) return `${(value / 1_000).toFixed(1)}K`
  return `${Math.round(value * 100) / 100}`
}
const tooltipLine = (label: string, amount: string, muted: string, foreground: string) =>
  `<div style="display:flex;min-width:160px;justify-content:space-between;gap:20px;color:${muted}"><span>${escapeHtml(label)}</span><strong style="color:${foreground}">${escapeHtml(amount)}</strong></div>`

const chartOption = computed<EChartsCoreOption>(() => {
  const theme = chartTheme.value
  const bars = view.value?.bars ?? []
  return {
    animationDuration: 350,
    textStyle: { color: theme.muted, fontFamily: 'Segoe UI Variable, Segoe UI, sans-serif' },
    tooltip: {
      trigger: 'item',
      confine: true,
      backgroundColor: theme.card,
      borderColor: theme.border,
      textStyle: { color: theme.foreground },
      formatter: (params: unknown) => {
        const bar = bars[(params as { dataIndex?: number }).dataIndex ?? -1]
        if (!bar) return ''
        let html = `<div style="margin-bottom:6px;color:${theme.foreground};font-weight:600">${escapeHtml(bar.name)}</div>`
        if (bar.revenue != null && bar.cost != null) {
          html += tooltipLine(t('admin.dashboard.groups.profit.colRevenue'), formatAmount(bar.revenue), theme.muted, theme.foreground)
          html += tooltipLine(t('admin.dashboard.groups.profit.colCost'), formatAmount(bar.cost), theme.muted, theme.foreground)
        }
        html += tooltipLine(t('admin.dashboard.groups.profit.colProfit'), formatAmount(bar.value), theme.muted, theme.foreground)
        return html
      },
    },
    grid: { top: 4, right: 14, bottom: 4, left: 8, containLabel: true },
    xAxis: {
      type: 'value',
      splitNumber: isNarrowScreen.value ? 3 : 5,
      axisLabel: { color: theme.muted, hideOverlap: true, formatter: (value: number) => compact(value) },
      splitLine: { lineStyle: { color: theme.border, type: 'dashed' } },
    },
    yAxis: {
      type: 'category',
      inverse: true,
      data: bars.map((bar) => bar.name),
      axisLine: { show: false },
      axisTick: { show: false },
      axisLabel: { color: theme.muted, width: 112, overflow: 'truncate' },
    },
    series: [{
      name: t('admin.dashboard.groups.profitAmount'),
      type: 'bar',
      data: bars.map((bar) => ({ value: bar.value, itemStyle: { color: barColor(bar), borderRadius: bar.value < 0 ? [4, 0, 0, 4] : [0, 4, 4, 0] } })),
      barMaxWidth: 20,
    }],
  }
})
</script>

<template>
  <div class="mt-3 space-y-4" data-testid="group-profit-breakdown">
    <div
      v-if="failureText"
      role="alert"
      data-testid="group-profit-failure"
      class="flex flex-wrap items-center justify-between gap-3 rounded-md border border-warning/40 bg-warning/10 px-3 py-2 text-sm text-foreground"
    >
      <span class="flex min-w-0 items-start gap-2">
        <AlertTriangle class="mt-0.5 h-4 w-4 shrink-0 text-warning" />
        <span class="min-w-0 break-words">{{ failureText }}</span>
      </span>
      <button
        type="button"
        data-testid="group-profit-retry"
        class="inline-flex shrink-0 items-center gap-1.5 rounded-md px-2.5 py-1.5 text-sm font-medium text-primary transition-colors hover:bg-primary/10 disabled:opacity-50"
        :disabled="loading"
        @click="emit('retry')"
      >
        <RefreshCw class="h-4 w-4" :class="{ 'animate-spin': loading }" />
        {{ t('admin.dashboard.retry') }}
      </button>
    </div>

    <div v-if="loading && !view" class="flex h-[280px] items-center justify-center gap-2 text-sm text-muted-foreground" role="status">
      <Loader2 class="h-5 w-5 animate-spin" />
      {{ t('admin.dashboard.groups.profit.loading') }}
    </div>

    <template v-if="view">
      <p v-if="response?.collectedAt" class="text-xs text-muted-foreground">{{ timeLabel(response.collectedAt) }}</p>

      <div v-if="view.rows.length === 0 && view.bars.length === 0" class="flex h-[200px] items-center justify-center text-sm text-muted-foreground">
        {{ t('admin.dashboard.groups.profit.empty') }}
      </div>
      <template v-else>
        <p v-if="view.rows.length === 0" class="text-sm text-muted-foreground" data-testid="group-profit-no-rows">{{ t('admin.dashboard.groups.profit.empty') }}</p>
        <div class="h-[280px]">
          <DashboardEChart :option="chartOption" :accessible-label="t('admin.dashboard.groups.chartAriaProfit')" />
        </div>

        <section v-if="view.rows.length > 0">
          <h3 class="text-sm font-semibold text-foreground">{{ t('admin.dashboard.groups.profit.tableTitle') }}</h3>
          <div class="mt-2 overflow-x-auto">
            <table class="w-full min-w-[520px] text-sm" data-testid="group-profit-table">
              <thead>
                <tr class="border-b border-border/60 text-left text-xs text-muted-foreground">
                  <th class="py-2 pr-2 font-medium">{{ t('admin.dashboard.groups.profit.colGroup') }}</th>
                  <th class="px-2 py-2 text-right font-medium">{{ t('admin.dashboard.groups.profit.colRevenue') }}</th>
                  <th class="px-2 py-2 text-right font-medium">{{ t('admin.dashboard.groups.profit.colCost') }}</th>
                  <th class="px-2 py-2 text-right font-medium">{{ t('admin.dashboard.groups.profit.colProfit') }}</th>
                  <th class="py-2 pl-2 text-right font-medium">{{ t('admin.dashboard.groups.profit.colMargin') }}</th>
                </tr>
              </thead>
              <tbody>
                <template v-for="row in view.rows" :key="row.groupId">
                  <tr class="border-b border-border/40" :data-group-id="row.groupId">
                    <td class="py-2 pr-2">
                      <button
                        type="button"
                        class="flex items-center gap-1 text-left font-medium text-foreground hover:text-primary"
                        :aria-expanded="expanded.has(row.groupId)"
                        :aria-label="`${row.groupName} ${expanded.has(row.groupId) ? t('admin.dashboard.groups.profit.collapse') : t('admin.dashboard.groups.profit.expand')}`"
                        @click="toggle(row.groupId)"
                      >
                        <ChevronDown v-if="expanded.has(row.groupId)" class="h-4 w-4 shrink-0" />
                        <ChevronRight v-else class="h-4 w-4 shrink-0" />
                        <span class="break-all">{{ row.groupName }}</span>
                      </button>
                    </td>
                    <td class="px-2 py-2 text-right tabular-nums">{{ formatAmount(row.revenue) }}</td>
                    <td class="px-2 py-2 text-right tabular-nums">{{ formatAmount(row.cost) }}</td>
                    <td class="px-2 py-2 text-right font-semibold tabular-nums" :class="signedClass(row.profit)">{{ formatAmount(row.profit) }}</td>
                    <td class="py-2 pl-2 text-right tabular-nums">{{ percentLabel(row.margin) }}</td>
                  </tr>
                  <template v-if="expanded.has(row.groupId)">
                    <tr v-for="account in row.accounts" :key="`${row.groupId}-${account.accountId}`" class="border-b border-border/30 bg-muted/20 text-xs" data-testid="group-profit-account">
                      <td class="py-1.5 pl-6 pr-2 text-muted-foreground">{{ account.accountName }}</td>
                      <td class="px-2 py-1.5 text-right tabular-nums">{{ formatAmount(account.revenue) }}</td>
                      <td class="px-2 py-1.5 text-right tabular-nums">{{ formatAmount(account.cost) }}</td>
                      <td class="px-2 py-1.5" />
                      <td class="py-1.5 pl-2" />
                    </tr>
                    <tr class="border-b border-border/30 bg-muted/20 text-xs" data-testid="group-profit-other-accounts">
                      <td class="py-1.5 pl-6 pr-2 text-muted-foreground" :title="t('admin.dashboard.groups.profit.otherAccountsHelp')">{{ t('admin.dashboard.groups.profit.otherAccounts') }}</td>
                      <td class="px-2 py-1.5 text-right tabular-nums" :class="signedClass(row.otherRevenue)">{{ formatAmount(row.otherRevenue) }}</td>
                      <td class="px-2 py-1.5" />
                      <td class="px-2 py-1.5" />
                      <td class="py-1.5 pl-2" />
                    </tr>
                    <tr class="border-b border-border/30 bg-muted/20 text-xs">
                      <td colspan="5" class="py-1.5 pl-6 pr-2 text-muted-foreground">{{ t('admin.dashboard.groups.profit.otherAccountsHelp') }}</td>
                    </tr>
                  </template>
                </template>
              </tbody>
            </table>
          </div>
          <p class="mt-2 text-xs text-muted-foreground">{{ t('admin.dashboard.groups.profit.tableNote') }}</p>
        </section>
      </template>

        <section v-if="reconciliationItems.length > 0" class="space-y-1 text-sm" data-testid="group-profit-reconciliation">
          <div class="flex items-center justify-between gap-3">
            <span class="text-muted-foreground">{{ t('admin.dashboard.groups.profit.groupProfitSum') }}</span>
            <span class="font-medium tabular-nums" :class="signedClass(groupProfitSum)">{{ formatAmount(groupProfitSum) }}</span>
          </div>
          <div v-for="item in reconciliationItems" :key="item.key" class="flex items-start justify-between gap-3" :data-reconciliation-item="item.key">
            <span class="min-w-0">
              <span class="text-foreground">{{ item.label }}</span>
              <span class="block text-xs text-muted-foreground">{{ item.help }}</span>
            </span>
            <span class="shrink-0 font-medium tabular-nums" :class="signedClass(item.amount)">{{ formatAmount(item.amount) }}</span>
          </div>
          <div class="flex items-center justify-between gap-3 border-t border-border/60 pt-2 font-semibold">
            <span>{{ t('admin.dashboard.groups.profit.totalLabel') }}</span>
            <span class="tabular-nums" data-testid="group-profit-total">{{ formatAmount(view.reconciliation.total ?? null) }}</span>
          </div>
        </section>
        <p
          class="text-xs leading-5"
          :class="view.reconciliation.checkable && view.reconciliation.matched === false ? 'text-destructive' : 'text-muted-foreground'"
          data-testid="group-profit-reconciliation-text"
        >
          {{ reconciliationText }}
        </p>
        <p v-if="includesFallback" class="text-xs leading-5 text-muted-foreground">{{ t('admin.dashboard.groups.profit.includesFallback') }}</p>

        <section data-testid="group-profit-issues">
          <h3 class="text-sm font-semibold text-foreground">{{ t('admin.dashboard.groups.profit.issuesTitle', { count: view.issues.length }) }}</h3>
          <p v-if="view.issues.length === 0" class="mt-2 flex items-center gap-2 text-xs text-muted-foreground">
            <CircleCheckBig class="h-4 w-4 text-signal" />
            {{ t('admin.dashboard.groups.profit.noIssues') }}
          </p>
          <ul v-else class="mt-2 space-y-2">
            <li
              v-for="(issue, index) in view.issues"
              :key="`${issue.kind}-${index}`"
              class="rounded-md border border-border/60 bg-muted/20 px-3 py-2 text-xs leading-5 text-foreground"
              :data-issue-kind="issue.kind"
            >
              {{ issueText(issue) }}
            </li>
          </ul>
        </section>
    </template>
  </div>
</template>
