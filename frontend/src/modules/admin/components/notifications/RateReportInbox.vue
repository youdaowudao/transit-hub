<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { X } from 'lucide-vue-next'
import { Button } from '@/components/ui/button'
import type { NotificationController } from '../../composables/useNotifications'
import type { RateReportItem } from '../../types/notifications'
import { compareTime, singaporeTime } from '../../utils/rateReports'

const props = defineProps<{ controller: NotificationController }>()
const { open, report, selected, load, select, loading, loadError, retry, shownError, retryShown, close, markShown } = props.controller.rateReports
const dialog = ref<HTMLElement | null>(null)
const content = ref<HTMLElement | null>(null)
const clock = (iso: string) => singaporeTime(iso).slice(11, 16)
const format = (iso: string) => singaporeTime(iso).slice(0, 16)
const today = computed(() => report.value ? singaporeTime(report.value.serverTime).slice(0, 10) : '')
const day = computed(() => report.value?.date ?? '')
const range = (from: string, until: string) => (report.value?.items ?? []).filter(item => compareTime(item.createdAt, from) >= 0 && compareTime(item.createdAt, until) < 0)
const stats = (items: RateReportItem[]) => ({
  items, up: items.filter(item => item.direction === 'up').length, down: items.filter(item => item.direction === 'down').length,
  unknown: items.filter(item => item.direction === 'unknown').length,
  sites: new Set(items.map(item => item.subjectId)).size,
})
const periods = computed(() => report.value?.slots.map(item => ({ ...item, ...stats(range(item.from, item.until)) })) ?? [])
const sections = computed(() => {
  const result = []
  const period = periods.value[selected.value]
  if (period) result.push({ ...period, title: '本期涨跌', empty: '本期无涨跌' })
  if (report.value) {
    const from = day.value + 'T00:00:00+08:00'
    const until = period?.until ?? report.value.serverTime
    result.push({ ...stats(range(from, until)), from, until, title: `当天全部 · 截至 ${clock(until)}`, empty: '当天暂无变价记录' })
  }
  return result
})
const amountPair = ({ before, after }: RateReportItem) => {
  if (before === null || after === null) return `${before ?? '未知'} → ${after ?? '未知'}`
  const from = Number(before.toPrecision(15)), to = Number(after.toPrecision(15))
  return before !== after && from === to ? `${before} → ${after}` : `${from} → ${to}`
}
const change = (item: RateReportItem) => {
  if (item.direction === 'up' && item.before === 0 && item.percent === null) return '从零上涨'
  if (item.direction === 'unknown') return '资料不全，请看原通知'
  const label = item.direction === 'up' ? '上涨' : '下降'
  return item.percent == null ? label : label + ' ' + Math.abs(item.percent).toFixed(2) + '%'
}
const adjacentDay = (step: number, first = false) => {
  const date = new Date(Date.parse(day.value) + step * 86_400_000).toISOString().slice(0, 10)
  void load(date, first ? 'first' : 'latest')
}
const previous = () => {
  if (!selected.value || !periods.value.length) adjacentDay(-1)
  else select(selected.value < 0 ? periods.value.length - 1 : selected.value - 1)
}
const next = () => {
  if (selected.value === periods.value.length - 1) adjacentDay(1, true)
  else select(selected.value + 1)
}
const readError = ref('')
const visible = ref(document.visibilityState !== 'hidden')
const visibility = () => { visible.value = document.visibilityState !== 'hidden' }
const rendered = computed(() => visible.value && open.value && !loading.value && !loadError.value && report.value ? sections.value : null)
const completed = new Set<string>()
let readQueue = Promise.resolve()
const readDisplayed = () => {
  const current = rendered.value
  if (!current || !content.value?.isConnected) return
  const ids = [...new Set(current.flatMap(section => section.items.filter(item => item.level === 1 && !item.readAt).map(item => item.id)))]
  const epoch = props.controller.workspaceEpoch
  readError.value = ''
  readQueue = readQueue.then(async () => {
    const pending = ids.filter(id => !completed.has(id))
    for (let i = 0; i < pending.length && epoch === props.controller.workspaceEpoch; i += 50) {
      const batch = pending.slice(i, i + 50)
      const ok = await props.controller.progress('read', batch)
      if (epoch !== props.controller.workspaceEpoch) return
      if (!ok) {
        if (rendered.value === current) readError.value = '普通消息已读状态未保存，请重试。' + props.controller.progressError.value
        return
      }
      for (const id of batch) completed.add(id)
    }
  })
}
watch(rendered, value => {
  if (!value || !content.value?.isConnected) return
  content.value.scrollTop = 0
  void markShown()
  readDisplayed()
}, { flush: 'post' })
let previousFocus: HTMLElement | null = null
let previousOverflow = ''
const restore = () => {
  if (!props.controller.drawerOpen.value && previousOverflow !== 'hidden') document.body.style.overflow = previousOverflow
  const target = props.controller.drawerOpen.value ? document.getElementById('open-rate-report') : previousFocus
  if (target?.isConnected) target.focus()
  previousFocus = null
  completed.clear()
}
watch(open, value => {
  if (!value) { restore(); return }
  previousFocus = document.activeElement as HTMLElement
  previousOverflow = document.body.style.overflow
  document.body.style.overflow = 'hidden'
  dialog.value?.focus()
}, { flush: 'post' })
const keydown = (event: KeyboardEvent) => {
  if (event.key === 'Escape') { event.preventDefault(); event.stopPropagation(); close() }
  if (event.key !== 'Tab' || !dialog.value) return
  const controls = [...dialog.value.querySelectorAll<HTMLElement>('button:not(:disabled),select')].filter(el => el.getClientRects().length)
  const first = controls[0], last = controls.at(-1)
  if (event.shiftKey && (document.activeElement === first || document.activeElement === dialog.value)) { event.preventDefault(); last?.focus() }
  else if (!event.shiftKey && document.activeElement === last) { event.preventDefault(); first?.focus() }
}
onMounted(() => document.addEventListener('visibilitychange', visibility))
onBeforeUnmount(() => {
  document.removeEventListener('visibilitychange', visibility)
  if (open.value || previousFocus) restore()
})
</script>

<template>
  <Teleport to="body">
    <div v-if="open" class="fixed inset-0 z-[110] grid place-items-center bg-black/50 sm:p-5" @click.self="close">
      <section ref="dialog" role="dialog" aria-modal="true" aria-labelledby="rate-report-title" tabindex="-1" class="flex h-dvh w-full min-w-0 max-w-6xl flex-col overflow-hidden bg-card text-sm shadow-2xl sm:h-[90dvh] sm:rounded-2xl" @keydown="keydown">
        <header class="flex items-start justify-between gap-3 border-b border-border/60 p-4 sm:px-6">
          <div>
            <h2 id="rate-report-title" class="text-lg font-semibold">上游涨跌报表 <span class="text-xs font-normal text-muted-foreground">新加坡时间</span></h2>
            <p class="mt-1 text-xs text-muted-foreground">打开报表只将已展示的普通变价标为已读。紧急消息仍要在原通知里点我已知悉。不会修改价格。</p>
          </div>
          <Button variant="ghost" size="sm" class="shrink-0" aria-label="关闭涨跌报表" @click="close"><X class="size-5" /></Button>
        </header>
        <div class="flex min-h-0 flex-1 flex-col tabular-nums md:flex-row">
          <nav v-if="report" aria-label="选择报表日期和期次" class="max-h-[45dvh] shrink-0 space-y-2 overflow-y-auto md:max-h-none border-b border-border/50 bg-surface-elevated p-3 md:w-60 md:border-b-0 md:border-r md:p-4">
            <div class="report-date flex items-center justify-between gap-1 whitespace-nowrap">
              <Button variant="ghost" size="sm" @click="adjacentDay(-1)">前一天</Button>
              <strong>{{ day }}</strong>
              <Button variant="ghost" size="sm" :disabled="day === today" @click="adjacentDay(1)">后一天</Button>
            </div>
            <div class="flex items-center gap-1">
              <Button variant="secondary" size="sm" class="flex-1 px-1" @click="previous">上一期</Button>
              <select class="h-9 min-w-0 rounded-lg border border-border/60 bg-card px-1 md:hidden" aria-label="选择期次" :value="selected" @change="select(Number(($event.target as HTMLSelectElement).value))">
                <option v-if="selected < 0" :value="-1">今天全部</option>
                <option v-for="(item, i) in periods" :key="item.until" :value="i">{{ clock(item.until) }} 涨 {{ item.up }} 降 {{ item.down }}</option>
              </select>
              <Button variant="secondary" size="sm" class="flex-1 px-1" :disabled="day === today && (selected < 0 || selected === periods.length - 1)" @click="next">下一期</Button>
            </div>
            <Button class="w-full" size="sm" :variant="selected === -1 ? 'default' : 'secondary'" @click="day === today ? select(-1) : load(undefined, 'today')">今天全部</Button>
            <div class="hidden space-y-1 md:block">
              <button v-for="(item, i) in periods" :key="item.until" type="button" class="flex w-full items-center justify-between rounded-lg border px-3 py-3 text-left" :class="selected === i ? 'border-primary/50 bg-primary/10' : 'border-transparent hover:bg-card'" :aria-pressed="selected === i" @click="select(i)">
                <strong>{{ clock(item.until) }}</strong>
                <span class="space-x-2 text-xs"><span class="text-red-600 dark:text-red-400">涨 {{ item.up }}</span><span class="text-emerald-700 dark:text-emerald-400">降 {{ item.down }}</span></span>
              </button>
            </div>
          </nav>
          <div ref="content" class="min-h-0 min-w-0 flex-1 space-y-4 overflow-y-auto overscroll-contain p-4 sm:p-6">
            <p v-if="loading" role="status">正在读取涨跌记录，读取完成后再标为已读。</p>
            <div v-else-if="loadError" role="alert" class="space-y-2"><p class="break-words text-destructive">{{ loadError }}</p><Button size="sm" @click="retry">重试读取涨跌记录</Button></div>
            <template v-else-if="report">
              <div v-if="shownError" role="alert" class="space-y-2"><p class="break-words text-destructive">{{ shownError }}</p><Button size="sm" @click="retryShown">重读本期并重试</Button></div>
              <div v-if="readError" role="alert" class="space-y-2"><p class="break-words text-destructive">{{ readError }}</p><Button size="sm" @click="readDisplayed">重试标为已读</Button></div>
              <p class="text-xs leading-relaxed text-muted-foreground">按记录入库时间分期，表内是系统发现时间。前后成本按发现时同一换算标准比较。旧记录缺换算值时显示原倍率并注明。历史按当前时间表重新划分。</p>
              <section v-for="block in sections" :key="block.title" class="space-y-3">
                <div class="flex flex-wrap items-center justify-between gap-2">
                  <h3 class="text-base font-semibold">{{ block.title }}</h3>
                  <div class="flex flex-wrap gap-3 text-sm"><span class="text-red-600 dark:text-red-400">涨 {{ block.up }} 次</span><span class="text-emerald-700 dark:text-emerald-400">降 {{ block.down }} 次</span><span v-if="block.unknown">方向未知 {{ block.unknown }} 次</span><span>{{ block.sites }} 个站点</span></div>
                </div>
                <p class="text-xs text-muted-foreground">{{ format(block.from) }} 至 {{ format(block.until) }}</p>
                <div v-if="block.items.length" class="overflow-x-auto rounded-xl border border-border/60">
                  <table class="w-full min-w-[690px] text-left text-xs leading-relaxed">
                    <thead class="bg-surface-elevated text-muted-foreground">
                      <tr><th>发现时间</th><th>站点</th><th>上游分组</th><th class="text-right">变动前 → 变动后成本</th><th class="text-right">涨跌</th><th>接入判断</th></tr>
                    </thead>
                    <tbody class="divide-y divide-border/50">
                      <tr v-for="item in block.items" :key="item.id">
                        <td>{{ singaporeTime(item.discoveredAt) }}</td><td>{{ item.siteName || '站点未知' }}</td><td>{{ item.groupName || '分组未知' }}</td>
                        <td class="text-right">{{ amountPair(item) }}<span v-if="item.unit === 'raw'" class="block text-muted-foreground">未记录换算成本 · 原倍率</span><span v-else-if="item.unit === 'unknown'" class="block text-muted-foreground">成本未知</span></td>
                        <td class="text-right font-semibold" :class="item.direction === 'up' ? 'text-red-600 dark:text-red-400' : item.direction === 'down' ? 'text-emerald-700 dark:text-emerald-400' : ''">{{ change(item) }}</td>
                        <td>{{ item.basis || '接入待核实' }}</td>
                      </tr>
                    </tbody>
                  </table>
                </div>
                <p v-else class="rounded-xl border border-dashed border-border/60 p-5 text-center text-muted-foreground">{{ block.empty }}</p>
              </section>
            </template>
          </div>
        </div>
      </section>
    </div>
  </Teleport>
</template>

<style scoped>
.report-date button { padding-inline: .25rem; font-size: .8125rem; }
th, td { padding: .7rem .75rem; overflow-wrap: anywhere; }
th { white-space: nowrap; }
td:first-child { width: 7rem; }
td:last-child { width: 24%; }
</style>
