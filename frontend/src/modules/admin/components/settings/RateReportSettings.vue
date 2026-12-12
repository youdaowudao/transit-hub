<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import type { NotificationController } from '../../composables/useNotifications'
import { rateTimes, sameRateSettings } from '../../utils/rateReports'

const props = defineProps<{ controller: NotificationController }>()
const { schedule, saving, saveError, needsCheck, unavailable, save } = props.controller.rateReports
const draft = ref({ enabled: false, start: '', end: '', interval: '', midnight: false })
const saved = ref(false)
const settings = computed(() => ({
  enabled: draft.value.enabled, start: draft.value.start, end: draft.value.midnight ? '24:00' : draft.value.end,
  intervalHours: Number(draft.value.interval),
}))
const times = computed(() => rateTimes(settings.value))
const dirty = computed(() => !!schedule.value && !sameRateSettings(settings.value, schedule.value))
const disabled = computed(() => !schedule.value || saving.value || props.controller.preferenceLoading.value)
watch(schedule, (value, previous) => {
  if (!value || previous && (sameRateSettings(previous, value) || !sameRateSettings(settings.value, previous))) return
  draft.value = { enabled: value.enabled, start: value.start, end: value.end === '24:00' ? '' : value.end, interval: String(value.intervalHours), midnight: value.end === '24:00' }
}, { immediate: true })
watch(settings, () => { saved.value = false })
const submit = async () => {
  if (disabled.value || !dirty.value || !times.value.length) return
  saved.value = await save(settings.value)
}
</script>

<template>
  <div class="space-y-3 border-t border-border/50 pt-4" aria-label="上游涨跌报表设置">
    <h4 class="text-sm font-semibold">上游涨跌报表 <span class="ml-1 text-xs font-normal text-muted-foreground">新加坡时间</span></h4>
    <p v-if="unavailable" class="text-sm text-warning">{{ unavailable }}</p>
    <template v-if="schedule">
      <label class="inline-flex items-center gap-2 text-sm font-medium">
        <input v-model="draft.enabled" type="checkbox" class="size-4 accent-primary" :disabled="disabled"> 自动弹出涨跌报表
      </label>
      <div class="flex flex-wrap items-end gap-3">
        <div class="space-y-1"><label for="rate-report-start" class="block text-sm">报表开始时间</label><Input id="rate-report-start" v-model="draft.start" type="time" class="w-36" :disabled="disabled" /></div>
        <div class="space-y-1"><label for="rate-report-end" class="block text-sm">报表结束时间</label><Input id="rate-report-end" v-model="draft.end" type="time" class="w-36" :disabled="disabled || draft.midnight" /></div>
        <label class="inline-flex h-11 items-center gap-2 text-sm"><input id="rate-report-midnight" v-model="draft.midnight" type="checkbox" class="size-4 accent-primary" :disabled="disabled"> 24:00 当天结束</label>
        <div class="space-y-1"><label for="rate-report-interval" class="block text-sm">报表间隔（小时）</label><Input id="rate-report-interval" :model-value="draft.interval" @update:model-value="draft.interval = String($event)" type="number" min="1" max="24" step="1" class="w-32" :disabled="disabled" /></div>
      </div>
      <p v-if="times.length" class="text-sm" aria-live="polite">{{ draft.enabled ? '' : '开启后，' }}每天 {{ times.join('、') }} 弹出。只影响这个工作区的报表，已接入分组的紧急消息仍照常提醒。</p>
      <p v-else role="alert" class="text-sm text-destructive">开始时间为 00:00 至 23:59，结束时间须晚于开始且不晚于 24:00，不跨日。请填写 1 至 24 的整数小时后保存。</p>
      <p class="text-xs text-muted-foreground">关闭后仍可从铃铛查看报表。保存不会修改主站。</p>
      <div class="flex flex-wrap items-center gap-3">
        <Button :disabled="disabled || !dirty || !times.length || needsCheck" @click="submit">{{ saving ? '正在保存报表设置' : '保存报表设置' }}</Button>
        <span v-if="dirty" class="text-sm text-warning">报表设置有修改尚未保存。当前{{ schedule.enabled ? '已开启' : '已关闭' }}，{{ schedule.start }} 至 {{ schedule.end }}，每 {{ schedule.intervalHours }} 小时一次。</span>
        <span v-else-if="saved" role="status" class="text-sm text-green-600">报表设置已保存，仅对当前工作区生效。</span>
      </div>
    </template>
    <p v-if="saveError" role="alert" class="break-words text-sm text-destructive">{{ saveError }}</p>
    <Button v-if="needsCheck || unavailable" variant="secondary" :disabled="controller.preferenceLoading.value || controller.preferenceSaving.value || saving" @click="controller.loadPreferences()">重新读取设置</Button>
  </div>
</template>
