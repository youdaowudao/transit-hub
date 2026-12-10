<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useMediaQuery } from '@vueuse/core'
import type { EChartsCoreOption } from 'echarts/core'
import { AlertTriangle, ChevronDown, ChevronRight, CircleCheckBig, Loader2, RefreshCw } from 'lucide-vue-next'
import { t, locale } from '@/locales'
import DashboardEChart from './DashboardEChart.vue'
import { useDashboardChartTheme } from '../../composables/useDashboardChartTheme'
import type { GroupProfitIssue, GroupProfitIssueKind, GroupProfitTodayResponse } from '../../api/dashboardAdmin'
import { formatAmount, formatDateTime } from '../../utils/dashboard'
import { buildGroupProfitView, type GroupProfitBar } from '../../utils/groupProfitBreakdown'

const props = defineProps<{
  workspaceId: string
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
const expandAllByDefault = ref(false)
const expansionOverrides = ref(new Set<string>())
const expansionPreferenceKey = (workspaceId: string) => `transithub.dashboard.group-profit.expand-all.v1:${workspaceId}`
watch(() => props.workspaceId, (workspaceId) => {
  expansionOverrides.value.clear()
  expandAllByDefault.value = false
  if (!workspaceId) return
  try {
    expandAllByDefault.value = window.localStorage.getItem(expansionPreferenceKey(workspaceId)) === 'true'
  } catch { /* 仍可在当前页面展开。 */ }
}, { immediate: true })

const isExpanded = (groupId: string) => expandAllByDefault.value !== expansionOverrides.value.has(groupId)
const toggle = (groupId: string) => {
  if (expansionOverrides.value.has(groupId)) expansionOverrides.value.delete(groupId)
  else expansionOverrides.value.add(groupId)
}

const expandedSmallIssues = ref(new Set<GroupProfitIssueKind>())
watch(
  [() => props.response?.workspaceAdminAccountId, () => props.response?.date],
  () => expandedSmallIssues.value.clear(),
)
const toggleSmallIssues = (kind: GroupProfitIssueKind) => {
  if (expandedSmallIssues.value.has(kind)) expandedSmallIssues.value.delete(kind)
  else expandedSmallIssues.value.add(kind)
}

const issueEntries = computed(() => {
  const smallByKind = new Map<GroupProfitIssueKind, GroupProfitIssue[]>()
  const entries: { issue: GroupProfitIssue; index: number; small?: GroupProfitIssue[] }[] = []
  for (const [index, issue] of (view.value?.issues ?? []).entries()) {
    if (issue.amount == null || issue.amount <= 0 || issue.amount >= 0.01) {
      entries.push({ issue, index })
      continue
    }
    const existing = smallByKind.get(issue.kind)
    if (existing) {
      existing.push(issue)
    } else {
      const small = [issue]
      smallByKind.set(issue.kind, small)
      entries.push({ issue, index, small })
    }
  }
  return entries
})

const issueAmount = (amount: number | undefined): string => {
  if (amount != null && amount > 0 && amount < 0.01) {
    const formatter = new Intl.NumberFormat(locale, { maximumFractionDigits: 8 })
    const formatted = formatter.format(amount)
    return formatted === formatter.format(0)
      ? t('admin.dashboard.groups.profit.belowPrecision', { amount: formatter.format(0.00000001) })
      : formatted
  }
  return formatAmount(amount ?? null)
}

const tableSections = computed(() => {
  if (!view.value) return []
  const { rows, ungrouped } = view.value
  const sections = rows.length > 0
    ? [{ rows, ungrouped: false, title: t('admin.dashboard.groups.profit.tableTitle'), label: undefined as string | undefined }]
    : []
  if (ungrouped) {
    sections.push({
      rows: [ungrouped], ungrouped: true, title: t('admin.dashboard.groups.profit.ungroupedTitle'),
      label: t('admin.dashboard.groups.profit.ungroupedSummary', {
        revenue: formatAmount(ungrouped.revenue), cost: formatAmount(ungrouped.cost), profit: formatAmount(ungrouped.profit),
      }),
    })
  }
  return sections
})
const tableRows = computed(() => tableSections.value.flatMap(section => section.rows))
const allExpanded = computed(() => tableRows.value.length > 0 && tableRows.value.every(row => isExpanded(row.groupId)))
const hasExpandedRows = computed(() => tableRows.value.some(row => isExpanded(row.groupId)))
const toggleAll = () => {
  expandAllByDefault.value = !allExpanded.value
  expansionOverrides.value.clear()
  if (!props.workspaceId) return
  try {
    window.localStorage.setItem(expansionPreferenceKey(props.workspaceId), String(expandAllByDefault.value))
  } catch { /* 仍可在当前页面展开。 */ }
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
    amount: issueAmount(issue.amount),
    count: issue.count ?? 0,
    groups: joinQuoted(issue.upstreamGroups),
    group: (issue.upstreamGroups ?? [])[0] ?? '',
    keys: joinQuoted(issue.keys),
    accounts: joinQuoted(issue.accounts),
    time: issue.basis ?? '',
    reason: issue.reason ?? '',
  }
  if (issue.kind === 'cost_without_usage') {
    switch (issue.requestEvidence) {
      case 'no_requests':
        return t('admin.dashboard.groups.profit.issue.cost_without_usage_no_requests', params)
      case 'has_requests':
        return t('admin.dashboard.groups.profit.issue.cost_without_usage_has_requests', params)
    }
  }
  // 近 7 天记录读取失败时，后端会给出原因：今天的逐 Key 记录已经读到了（合计为 0），所以不能再让用户去“今日成本”明细里找原因，改用单独的一句。
  const key = issue.kind === 'site_unsplittable' && issue.reason ? 'site_unsplittable_history_failed' : issue.kind
  return t(`admin.dashboard.groups.profit.issue.${key}`, params)
}

const barColor = (bar: GroupProfitBar): string => {
  const theme = chartTheme.value
  if (bar.kind === 'others') return theme.muted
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
  <div class="mt-2 space-y-3" data-testid="group-profit-breakdown">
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
      <div v-if="response?.collectedAt || tableRows.length" class="flex flex-wrap items-center gap-x-3 gap-y-1">
        <button
          v-if="tableRows.length"
          type="button"
          class="inline-flex min-h-9 items-center rounded-md border border-border px-2.5 text-xs font-medium hover:bg-muted focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary"
          aria-describedby="group-profit-expand-help"
          data-testid="group-profit-toggle-all"
          @click="toggleAll"
        >
          {{ t(allExpanded ? 'admin.dashboard.groups.profit.collapseAll' : 'admin.dashboard.groups.profit.expandAll') }}
        </button>
        <p v-if="response?.collectedAt" class="text-xs text-muted-foreground">{{ timeLabel(response.collectedAt) }}</p>
        <p v-if="tableRows.length" id="group-profit-expand-help" class="w-full text-xs text-muted-foreground">{{ t('admin.dashboard.groups.profit.expandHelp') }}</p>
      </div>
      <p v-if="tableRows.length" class="text-xs text-muted-foreground">{{ t('admin.dashboard.groups.profit.accountMarginHelp') }}</p>

      <section
        v-for="section in tableSections"
        :key="section.title"
        :aria-label="section.label"
        :data-testid="section.ungrouped ? 'group-profit-ungrouped' : undefined"
      >
        <h3 v-if="section.ungrouped" class="mb-2 text-sm font-semibold text-foreground">{{ section.title }}</h3>
        <div class="overflow-x-auto" tabindex="0" :aria-label="section.title" role="region">
          <table class="w-full min-w-[520px] text-sm" :data-testid="section.ungrouped ? undefined : 'group-profit-table'">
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
              <template v-for="row in section.rows" :key="row.groupId">
                <tr class="border-b border-border/40" :class="{ 'bg-destructive/10': row.flaggedAccountCount }" :data-group-id="row.groupId">
                  <td class="py-2 pr-2">
                    <button
                      type="button"
                      class="flex items-start gap-1 text-left font-medium hover:underline"
                      :class="row.flaggedAccountCount ? 'text-destructive' : 'text-foreground'"
                      :aria-expanded="isExpanded(row.groupId)"
                      :aria-label="[row.groupName, row.flaggedAccountCount ? t('admin.dashboard.groups.profit.flaggedCount', { count: row.flaggedAccountCount }) : '', t(isExpanded(row.groupId) ? 'admin.dashboard.groups.profit.collapse' : 'admin.dashboard.groups.profit.expand')].filter(Boolean).join(' ')"
                      @click="toggle(row.groupId)"
                    >
                      <ChevronDown v-if="isExpanded(row.groupId)" class="mt-0.5 h-4 w-4 shrink-0" />
                      <ChevronRight v-else class="mt-0.5 h-4 w-4 shrink-0" />
                      <span class="break-all">
                        {{ row.groupName }}
                        <span v-if="row.flaggedAccountCount" class="block text-xs">{{ t('admin.dashboard.groups.profit.flaggedCount', { count: row.flaggedAccountCount }) }}</span>
                      </span>
                    </button>
                  </td>
                  <td class="px-2 py-2 text-right tabular-nums">{{ formatAmount(row.revenue) }}</td>
                  <td class="px-2 py-2 text-right tabular-nums">{{ formatAmount(row.cost) }}</td>
                  <td class="px-2 py-2 text-right font-semibold tabular-nums" :class="signedClass(row.profit)">{{ formatAmount(row.profit) }}</td>
                  <td class="py-2 pl-2 text-right tabular-nums">{{ percentLabel(row.margin) }}</td>
                </tr>
                <template v-if="isExpanded(row.groupId)">
                  <tr v-for="account in row.accounts" :key="`${row.groupId}-${account.accountId}`" class="border-b border-border/30 text-xs" :class="account.flagged ? 'bg-destructive/5 text-destructive' : 'bg-muted/20'" data-testid="group-profit-account">
                    <td class="break-all py-1.5 pl-6 pr-2" :class="{ 'text-muted-foreground': !account.flagged }">{{ account.accountName }}</td>
                    <td class="px-2 py-1.5 text-right tabular-nums">{{ formatAmount(account.revenue) }}</td>
                    <td class="px-2 py-1.5 text-right tabular-nums">{{ formatAmount(account.cost) }}</td>
                    <td class="px-2 py-1.5 text-right tabular-nums">{{ formatAmount(account.profit) }}</td>
                    <td class="py-1.5 pl-2 text-right tabular-nums">{{ percentLabel(account.margin) }}</td>
                  </tr>
                  <tr class="border-b border-border/30 bg-muted/20 text-xs" data-testid="group-profit-other-accounts">
                    <td class="py-1.5 pl-6 pr-2 text-muted-foreground" :title="t('admin.dashboard.groups.profit.otherAccountsHelp')">{{ t('admin.dashboard.groups.profit.otherAccounts') }}</td>
                    <td class="px-2 py-1.5 text-right tabular-nums" :class="signedClass(row.otherRevenue)">{{ formatAmount(row.otherRevenue) }}</td>
                    <td class="px-2 py-1.5" />
                    <td class="px-2 py-1.5" />
                    <td class="py-1.5 pl-2" />
                  </tr>
                </template>
              </template>
            </tbody>
          </table>
        </div>
      </section>
      <p v-if="hasExpandedRows" class="text-xs text-muted-foreground">{{ t('admin.dashboard.groups.profit.otherAccountsHelp') }}</p>

      <div v-if="view.bars.length === 0" class="flex min-h-12 items-center justify-center text-sm text-muted-foreground" data-testid="group-profit-no-rows">
        {{ t('admin.dashboard.groups.profit.empty') }}
      </div>
      <div v-else class="h-[280px]">
        <DashboardEChart :option="chartOption" :accessible-label="t('admin.dashboard.groups.chartAriaProfit')" />
      </div>
      <p class="text-xs text-muted-foreground">{{ t('admin.dashboard.groups.profit.chartNote') }}</p>
      <p class="text-xs text-muted-foreground">{{ t('admin.dashboard.groups.subtitleProfit') }}</p>
      <p v-if="view.rows.length" class="text-xs text-muted-foreground">{{ t('admin.dashboard.groups.profit.tableNote') }}</p>

      <section v-if="reconciliationItems.length > 0" class="space-y-1 text-sm" data-testid="group-profit-reconciliation">
        <div class="flex items-center justify-between gap-3">
          <span class="text-muted-foreground">{{ t('admin.dashboard.groups.profit.groupProfitSum') }}</span>
          <span class="font-medium tabular-nums" :class="signedClass(groupProfitSum)">{{ formatAmount(groupProfitSum) }}</span>
        </div>
        <div v-if="view.ungrouped" class="flex items-center justify-between gap-3">
          <span class="text-muted-foreground">{{ t('admin.dashboard.groups.profit.ungroupedProfit') }}</span>
          <span class="font-medium tabular-nums" :class="signedClass(view.ungrouped.profit)">{{ formatAmount(view.ungrouped.profit) }}</span>
        </div>
        <div v-for="item in reconciliationItems" :key="item.key" class="flex items-start justify-between gap-3" :data-reconciliation-item="item.key">
          <span class="min-w-0">
            <span class="text-foreground">{{ item.label }}</span>
            <span class="block text-xs text-muted-foreground">{{ item.help }}</span>
            <span v-if="item.key === 'otherCost' && view.reconciliation.rechargeFee != null" class="block text-xs text-muted-foreground">
              {{ t('admin.dashboard.groups.profit.rechargeFee', { amount: formatAmount(view.reconciliation.rechargeFee) }) }}
            </span>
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
            v-for="entry in issueEntries"
            :key="entry.index"
            class="rounded-md border border-border/60 bg-muted/20 px-3 py-2 text-xs leading-5 text-foreground"
            :data-issue-kind="entry.issue.kind"
          >
            <template v-if="entry.small">
              <p>{{ t('admin.dashboard.groups.profit.smallIssues', { count: entry.small.length, kind: t(`admin.dashboard.groups.profit.smallIssueKinds.${entry.issue.kind}`) }) }}</p>
              <button
                type="button"
                class="mt-1 font-medium text-primary hover:underline"
                :aria-expanded="expandedSmallIssues.has(entry.issue.kind)"
                @click="toggleSmallIssues(entry.issue.kind)"
              >
                {{ t(expandedSmallIssues.has(entry.issue.kind) ? 'admin.dashboard.groups.profit.collapseSmallIssues' : 'admin.dashboard.groups.profit.expandSmallIssues') }}
              </button>
              <ul v-if="expandedSmallIssues.has(entry.issue.kind)" class="mt-2 list-disc space-y-1 pl-4">
                <li v-for="(issue, index) in entry.small" :key="index">{{ issueText(issue) }}</li>
              </ul>
            </template>
            <template v-else>{{ issueText(entry.issue) }}</template>
          </li>
        </ul>
      </section>
    </template>
  </div>
</template>
