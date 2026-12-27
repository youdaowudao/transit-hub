<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { AlertTriangle, ChevronDown, ChevronRight, Loader2, RefreshCw } from 'lucide-vue-next'
import { t, locale } from '@/locales'
import type { GroupProfitTodayResponse } from '../../api/dashboardAdmin'
import { formatAmount, formatDateTime } from '../../utils/dashboard'
import type { GroupProfitView } from '../../utils/groupProfitBreakdown'

const props = defineProps<{
  workspaceId: string
  /** 最近一次成功读到的结果；本次读取失败时仍显示上一次的结果。 */
  response: GroupProfitTodayResponse | null
  view: GroupProfitView | null
  /** 本次读取的失败原因（取消不算失败）；有值时表格上方显示“重试”。 */
  failureReason: string | null
  loading: boolean
}>()
const emit = defineEmits<{ retry: [] }>()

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

const tableSections = computed(() => {
  if (!props.view) return []
  const { rows, ungrouped } = props.view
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
  const value = props.view?.reconciliation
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
  const value = props.view?.reconciliation
  // “这里与首页一致”只在确实一致时才说；不一致时只显示“相差”，不能同时写一致。
  return value?.checkable === true && value.matched === true && (value.costMode === 'retained' || value.costMode === 'fallback')
})

const reconciliationItems = computed(() => {
  const value = props.view?.reconciliation
  if (!value?.checkable) return []
  return [
    { key: 'discount', label: t('admin.dashboard.groups.profit.discountLabel'), help: t('admin.dashboard.groups.profit.discountHelp'), amount: value.discount ?? 0 },
    { key: 'otherCost', label: t('admin.dashboard.groups.profit.otherCostLabel'), help: t('admin.dashboard.groups.profit.otherCostHelp'), amount: value.otherCost ?? 0 },
    { key: 'ungroupedRevenue', label: t('admin.dashboard.groups.profit.ungroupedRevenueLabel'), help: t('admin.dashboard.groups.profit.ungroupedRevenueHelp'), amount: value.ungroupedRevenue ?? 0 },
    { key: 'unassignedCost', label: t('admin.dashboard.groups.profit.unassignedCostLabel'), help: t('admin.dashboard.groups.profit.unassignedCostHelp'), amount: value.unassignedCost ?? 0 },
  ]
})
const groupProfitSum = computed(() => (props.view?.rows ?? []).reduce((sum, row) => sum + row.profit, 0))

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
                        <span v-if="row.pending" class="ml-1 text-xs text-muted-foreground">{{ t('admin.dashboard.groups.profit.pending') }}</span>
                        <span v-else-if="row.estimated" class="ml-1 text-xs text-muted-foreground">{{ t('admin.dashboard.groups.profit.estimated') }}</span>
                        <span v-if="row.flaggedAccountCount" class="block text-xs">{{ t('admin.dashboard.groups.profit.flaggedCount', { count: row.flaggedAccountCount }) }}</span>
                      </span>
                    </button>
                  </td>
                  <td class="px-2 py-2 text-right tabular-nums">{{ formatAmount(row.revenue) }}</td>
                  <td class="px-2 py-2 text-right tabular-nums">{{ formatAmount(row.cost) }}</td>
                  <td class="px-2 py-2 text-right font-semibold tabular-nums" :class="row.pending || row.estimated ? 'text-foreground' : signedClass(row.profit)">{{ formatAmount(row.profit) }}</td>
                  <td class="py-2 pl-2 text-right tabular-nums">{{ percentLabel(row.margin) }}</td>
                </tr>
                <template v-if="isExpanded(row.groupId)">
                  <tr v-for="account in row.accounts" :key="`${row.groupId}-${account.accountId}`" class="border-b border-border/30 text-xs" :class="account.flagged ? 'bg-destructive/5 text-destructive' : 'bg-muted/20'" data-testid="group-profit-account">
                    <td class="break-all py-1.5 pl-6 pr-2" :class="{ 'text-muted-foreground': !account.flagged }">
                      {{ account.accountName }}
                      <span v-if="account.estimated" class="ml-1">{{ t('admin.dashboard.groups.profit.estimated') }}</span>
                    </td>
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

    </template>
  </div>
</template>
