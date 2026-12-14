<script setup lang="ts">
import { computed } from 'vue'
import type { UpstreamSite } from '../../types/upstream'
import { amountMetricDisplay, formatUpstreamAmount, isVideoSite, usdMetricDisplay, verifiedCurrency, type UpstreamSortField } from '../../utils/upstream'

const props = defineProps<{ site: UpstreamSite; field: UpstreamSortField; table?: boolean }>()
const metric = computed(() => props.site.metrics[props.field])
const accounting = computed(() => amountMetricDisplay(props.site, metric.value))
const currency = computed(() => verifiedCurrency(props.site.metrics.displayCurrency))
const usd = computed(() => {
  const { value } = metric.value
  if (value == null || !Number.isFinite(value)) return null
  return props.field === 'todayConsume' && isVideoSite(props.site) ? `${value.toFixed(4)} USD` : usdMetricDisplay(metric.value)
})
const color = computed(() => {
  if (props.field === 'balance') return 'text-primary'
  if (props.field === 'todayConsume' && (metric.value.value ?? 0) > 0) return 'text-orange-500'
  return props.table && props.site.platform === 'sub2api' ? 'text-muted-foreground' : 'text-foreground'
})
</script>

<template>
  <div class="flex min-w-0 flex-col gap-0.5 tabular-nums [overflow-wrap:anywhere]" :class="table ? 'text-right' : 'text-center'">
    <template v-if="site.platform === 'newapi'">
      <span class="text-sm font-semibold" :class="color">{{ formatUpstreamAmount(currency, metric.value, usd ?? undefined) }}</span>
      <span v-if="usd" class="amount-notes text-[11px] leading-4 text-muted-foreground">
        <span v-if="accounting" class="block max-w-full">核算 {{ accounting }}</span>
        <span v-if="currency?.mode !== 'USD'" class="block max-w-full">{{ usd }}</span>
      </span>
      <span v-if="table && field === 'historyRecharge'" class="text-[11px] text-muted-foreground">估算</span>
      <span v-if="table && field === 'todayConsume' && isVideoSite(site)" class="text-[11px] text-muted-foreground">当日净额</span>
    </template>
    <template v-else>
      <span v-if="accounting" :class="[color, table ? 'font-medium' : 'text-sm font-bold']">{{ accounting }}</span>
      <span :class="[color, accounting ? (table ? 'text-xs font-medium opacity-70' : 'text-[10px] font-medium opacity-70') : 'font-medium']">
        {{ usdMetricDisplay(metric) }}
      </span>
    </template>
    <slot />
  </div>
</template>

<style scoped>
.amount-notes { container-type: inline-size; }
@container (min-width: 9rem) {
  .amount-notes span { display: inline-block; }
  .amount-notes span + span::before { content: ' · '; white-space: pre; }
}
</style>
