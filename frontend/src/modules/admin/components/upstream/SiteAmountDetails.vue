<script setup lang="ts">
import { computed } from 'vue'
import { ChevronDown } from 'lucide-vue-next'
import { safeScopedErrorText } from '../../utils/scopedErrorText'
import { formatUpstreamAmount, groupCostObservedTime, usdMetricDisplay, verifiedCurrency } from '../../utils/upstream'
import type { UpstreamSite } from '../../types/upstream'

const props = defineProps<{ site: UpstreamSite; expanded?: boolean; editing?: boolean; syncFailed?: boolean }>()
defineEmits<{ toggle: [] }>()
const display = computed(() => props.site.metrics.displayCurrency)
const currency = computed(() => verifiedCurrency(display.value))
const rule = computed(() => {
  const current = currency.value
  if (!current) return ''
  const label = current.mode === 'TOKENS' ? `每美元 ${current.rate} 点` : current.label
  return `上游按 ${label} 显示，核对时间 ${groupCostObservedTime(display.value?.verifiedAt)}（新加坡时间）。`
})
const warning = computed(() => {
  const previous = display.value
  if (!previous) return '尚未核对上游币种，请点「刷新」查看，不会修改主站。'
  if (!previous.error && currency.value) return ''
  const reason = safeScopedErrorText(previous.error) || '上游没有返回具体原因，请查看本站同步日志'
  if (reason.startsWith('上游额度单位已变化')) return `${props.site.name} 的上游金额暂不可用，${reason}`
  if (currency.value) return `${props.site.name} 的上游换算设置读取失败，${reason}。暂用 ${groupCostObservedTime(previous.verifiedAt)} 核对的设置。当天尚未核对成功时，下次刷新会重新核对。不会修改主站。`
  return `${props.site.name} 的上游金额暂不可用，${reason}。请检查上游显示设置后点「刷新」重试。核算仍用原倍率，不会修改主站。`
})
const summary = computed(() => {
  const total = props.site.metrics.totalConsume
  if (total?.value == null || !Number.isFinite(total.value)) return '—'
  return currency.value ? formatUpstreamAmount(currency.value, total.value, usdMetricDisplay(total)) : usdMetricDisplay(total)
})
const net = computed(() => props.site.metrics.todayNetConsume)
const checkedAt = computed(() => net.value?.value != null && net.value.checkedAt ? groupCostObservedTime(net.value.checkedAt) : '')
const breakdown = computed(() => {
  const { gross, value } = net.value ?? {}
  if (value == null || !Number.isFinite(value) || value < 0) return ''
  if (gross == null || !Number.isFinite(gross) || gross < value) return '缺少同次扣费记录，请点『刷新』后查看，不会修改主站。'
  const amount = (usd: number) => currency.value ? formatUpstreamAmount(currency.value, usd) : `${usd.toFixed(4)} USD`
  return `今日扣费 ${amount(gross)}，其中已匹配退款 ${amount(gross - value)}，净消费 ${amount(value)}。只减今天同一任务的退款，跨日或未匹配的退款未扣除。首页和分组仍按原消费统计。`
})
</script>

<template>
  <div class="min-w-0 text-xs leading-5 text-muted-foreground tabular-nums [overflow-wrap:anywhere]">
    <details v-if="!editing" :open="expanded">
      <summary
        class="inline-flex min-h-8 cursor-pointer list-none items-center gap-1 rounded-md font-medium text-primary hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary"
        :aria-expanded="expanded"
        @click.prevent="$emit('toggle')"
      >
        金额说明 · {{ currency?.label ?? '币种待确认' }}
        <ChevronDown class="size-3.5 shrink-0 transition-transform motion-reduce:transition-none" :class="{ 'rotate-180': expanded }" />
      </summary>
      <div v-if="expanded" class="space-y-2 rounded-lg bg-surface px-3 py-2">
        <p>{{ rule }}核算金额按 USD × 充值倍率计算。每天核对成功后，当天刷新沿用结果，不会改充值倍率或主站。</p>
        <p>累计消费 {{ summary }}。累计获得额度按余额加累计消费估算，可能包含赠送或订阅，实际付款请到上游查看。</p>
        <p v-if="breakdown" class="text-foreground">{{ breakdown }}</p>
        <p v-if="checkedAt && !syncFailed">净消费核对时间 {{ checkedAt }}（新加坡时间）。</p>
      </div>
    </details>
    <p v-else-if="rule">{{ rule }}每天核对成功后，当天刷新沿用结果，不会改充值倍率或主站。</p>
    <p v-if="warning" :class="{ 'text-warning': display }">{{ warning }}</p>
    <p v-if="!site.enabled">如需更新，请先启用。</p>
    <p v-if="checkedAt && syncFailed">今日净消费暂用 {{ checkedAt }}（新加坡时间）核对的金额。</p>
  </div>
</template>
