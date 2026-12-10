<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { CircleCheckBig } from 'lucide-vue-next'
import { t, locale } from '@/locales'
import type { GroupProfitIssue, GroupProfitIssueKind, GroupProfitTodayResponse } from '../../api/dashboardAdmin'
import { formatAmount, formatDateTime } from '../../utils/dashboard'
import type { GroupProfitView } from '../../utils/groupProfitBreakdown'

const props = defineProps<{
  response: GroupProfitTodayResponse | null
  view: GroupProfitView
  failureReason: string | null
}>()

const timeLabel = (iso: string | null | undefined): string => {
  const parsed = iso ? Date.parse(iso) : NaN
  return formatDateTime(Number.isFinite(parsed) ? parsed : null, locale) ?? t('admin.dashboard.common.unavailable')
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
  for (const [index, issue] of (props.view?.issues ?? []).entries()) {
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
</script>

<template>
  <section class="min-w-0 rounded-lg border border-border/60 bg-card p-3 shadow-sm sm:p-4" data-testid="group-profit-issues">
    <h2 class="text-base font-semibold text-foreground">{{ t('admin.dashboard.groups.profit.issuesTitle', { count: view.issues.length }) }}</h2>
    <p v-if="failureReason" class="mt-2 break-words text-xs text-warning">
      {{ t('admin.dashboard.groups.profit.issuesFailedWithOld', { reason: failureReason, time: timeLabel(response?.collectedAt) }) }}
    </p>
    <p v-if="view.issues.length === 0" class="mt-2 flex items-center gap-2 text-xs text-muted-foreground">
      <CircleCheckBig class="h-4 w-4 text-signal" />
      {{ t('admin.dashboard.groups.profit.noIssues') }}
    </p>
    <template v-else>
      <p class="mt-1 text-xs text-muted-foreground">{{ t('admin.dashboard.groups.profit.issuesScrollHelp') }}</p>
      <div class="mt-2 max-h-[350px] min-w-0 overflow-y-auto focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary" tabindex="0" role="region" :aria-label="t('admin.dashboard.groups.profit.issuesTitle', { count: view.issues.length })" data-testid="group-profit-issues-list">
        <ul class="space-y-2">
          <li
            v-for="entry in issueEntries"
            :key="entry.index"
            class="break-words rounded-md border border-border/60 bg-muted/20 px-3 py-2 text-xs leading-5 text-foreground"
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
      </div>
    </template>
  </section>
</template>
