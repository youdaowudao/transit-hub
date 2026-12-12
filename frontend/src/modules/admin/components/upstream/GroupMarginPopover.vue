<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref, watch } from 'vue'
import type { buildMarginPreview } from '../../utils/groupMargin'

const props = defineProps<{
  anchor: HTMLElement
  preview: ReturnType<typeof buildMarginPreview>
  time?: string
  hasIssues?: boolean
}>()
const emit = defineEmits<{ close: []; enter: []; leave: [] }>()
const panel = ref<HTMLElement>()

const reposition = () => {
  const el = panel.value
  if (!el) return
  const anchor = props.anchor.getBoundingClientRect()
  const viewport = window.visualViewport
  const x = (viewport?.offsetLeft ?? 0) + 8
  const y = (viewport?.offsetTop ?? 0) + 8
  const width = (viewport?.width ?? window.innerWidth) - 16
  const height = (viewport?.height ?? window.innerHeight) - 16
  const right = x + width
  const bottom = y + height
  const gap = 8
  const w = Math.min(width, 372)
  let h = Math.min(height, 460)
  let left = anchor.right + gap
  let top = anchor.top
  if (left + w > right) {
    left = anchor.left - gap - w
    if (left < x) {
      left = Math.min(right - w, Math.max(x, anchor.left))
      const above = anchor.top - gap - y
      const below = bottom - anchor.bottom - gap
      h = Math.min(h, Math.max(above, below))
      if (below >= above) top = anchor.bottom + gap
      else top = Math.max(y, anchor.top - gap - Math.min(h, el.scrollHeight + 2))
    }
  }
  el.style.width = w + 'px'
  el.style.maxHeight = Math.max(Math.min(height, 100), h) + 'px'
  el.style.left = Math.min(right - w, Math.max(x, left)) + 'px'
  el.style.top = Math.max(y, Math.min(top, bottom - el.offsetHeight)) + 'px'
}

const outside = (event: Event) => {
  const target = event.target as Node
  if (!panel.value?.contains(target) && !props.anchor.contains(target)) emit('close')
}
let observer: ResizeObserver | undefined
watch(() => props.anchor, (anchor, previous) => {
  observer?.unobserve(previous)
  observer?.observe(anchor)
  if (panel.value) panel.value.scrollTop = 0
  reposition()
}, { flush: 'post' })
onMounted(() => {
  reposition()
  if (typeof ResizeObserver !== 'undefined') {
    observer = new ResizeObserver(reposition)
    observer.observe(props.anchor)
    observer.observe(panel.value!)
  }
  window.addEventListener('scroll', reposition, true)
  window.addEventListener('resize', reposition)
  window.visualViewport?.addEventListener('resize', reposition)
  window.visualViewport?.addEventListener('scroll', reposition)
  document.addEventListener('pointerdown', outside, true)
  document.addEventListener('focusin', outside, true)
})
onBeforeUnmount(() => {
  observer?.disconnect()
  window.removeEventListener('scroll', reposition, true)
  window.removeEventListener('resize', reposition)
  window.visualViewport?.removeEventListener('resize', reposition)
  window.visualViewport?.removeEventListener('scroll', reposition)
  document.removeEventListener('pointerdown', outside, true)
  document.removeEventListener('focusin', outside, true)
})
</script>

<template>
  <aside
    id="group-margin" ref="panel" tabindex="-1" aria-label="分组毛利"
    class="fixed z-10 space-y-2 overflow-y-auto overscroll-contain break-words rounded-xl border border-border bg-card p-4 text-left text-sm text-foreground shadow-xl focus-visible:ring-2 focus-visible:ring-primary"
    @mouseenter="emit('enter')" @mouseleave="emit('leave')" @focus="emit('enter')" @blur="emit('leave')"
  >
    <h5 class="font-semibold">{{ preview.title }}</h5>
    <div v-for="section in preview.sections" :key="section.name">
      <p v-if="section.name" class="text-xs font-semibold text-primary">{{ section.name }}</p>
      <p v-if="!section.rows.length" class="mt-1 text-xs text-muted-foreground">该平台暂无启用的销售组，请检查主站分组。</p>
      <div v-for="row in section.rows" :key="row.id" class="space-y-1 border-t border-border/60 py-2 tabular-nums">
        <div class="flex flex-wrap justify-between gap-x-2">
          <strong class="min-w-0 font-medium">{{ row.name }} <span v-if="row.stopped" class="text-xs text-warning">已停用</span></strong>
          <span class="text-muted-foreground">{{ row.price }}</span>
        </div>
        <div class="flex flex-wrap justify-between gap-x-2">
          <span v-if="row.estimate" class="font-medium" :class="row.estimate.startsWith('预估 -') ? 'text-destructive' : 'text-primary'">{{ row.estimate }}</span>
          <span>{{ row.actual }}</span>
        </div>
      </div>
    </div>
    <div class="space-y-1 border-t border-border/60 pt-2 text-xs leading-5 text-muted-foreground">
      <p v-if="time">今日数据截至 {{ time }}，包含该销售组所有来源。</p>
      <p v-if="hasIssues" class="text-warning">今日分摊有待核实项，请到首页看明细。</p>
      <p>预估按当前标准售价计算，未扣客户折扣和手续费。仅供倍率计价参考。</p>
      <p v-for="note in preview.notes" :key="note">{{ note }}</p>
    </div>
  </aside>
</template>
